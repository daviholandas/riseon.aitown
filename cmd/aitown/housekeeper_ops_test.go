package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/housekeeper"
	"github.com/daviholandas/riseon.aitown/internal/readiness"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

func TestHousekeeperOpsDefectsWorkAndNotify(t *testing.T) {
	orig := hkOps
	defer func() { hkOps = orig }()

	var (
		sentMsgs []housekeeper.NotifyMessage
		ompArgs  []string
		ompTask  string
	)
	hkOps = hkOpsDeps{
		loadClient: func() (*sshx.Client, string, error) { return &sshx.Client{}, "", nil },
		runDoctor: func(_ context.Context, _ *sshx.Client, _ string) readiness.Report {
			return readiness.Report{Healthy: true, Probes: []readiness.Probe{{Target: "hub", Name: "hub-compose", Critical: true, OK: true, Detail: "Verified"}}}
		},
		fetchDefects: func(context.Context, *sshx.Client, bool) ([]housekeeper.Defect, error) {
			return []housekeeper.Defect{{ID: "t_2a5edaea", Status: "triage", Priority: 2, Title: "DF — writable_workspace"}}, nil
		},
		fetchDefect: func(_ context.Context, _ *sshx.Client, id string) (housekeeper.Defect, error) {
			return housekeeper.Defect{ID: id, Status: "triage", Priority: 2, Title: "DF — writable_workspace", Body: "unsafe workdir"}, nil
		},
		fetchHubPs: func(context.Context, *sshx.Client) ([]housekeeper.ContainerStatus, error) {
			return []housekeeper.ContainerStatus{
				{Name: "aitown-caddy", State: "running", Status: "Up 2h"},
				{Name: "aitown-hermes", State: "exited", Status: "Exited (1)"},
			}, nil
		},
		resolveCreds: func(context.Context, string) (housekeeper.TelegramCreds, error) {
			return housekeeper.TelegramCreds{BotToken: "111222:fakeTokenValueABCDEFGH", ChatID: "-1001", Source: "spoke-alertmanager"}, nil
		},
		resolveAllowedUsers: func(housekeeper.TelegramCreds) (map[int64]struct{}, error) {
			return map[int64]struct{}{424242: {}}, nil
		},
		sendTelegram: func(_ context.Context, _ housekeeper.TelegramCreds, msg housekeeper.NotifyMessage) error {
			sentMsgs = append(sentMsgs, msg)
			return nil
		},
		lookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
		runOMP: func(_ context.Context, _ string, _ string, args []string) error {
			ompArgs = append([]string(nil), args...)
			for _, a := range args {
				if strings.HasPrefix(a, "@") {
					raw, _ := os.ReadFile(strings.TrimPrefix(a, "@"))
					ompTask = string(raw)
				}
			}
			return nil
		},
		runOMPCapture: func(context.Context, string, string, []string) (string, error) {
			return "ok", nil
		},
		runBot: func(context.Context, *housekeeper.Bot) error {
			return nil
		},
		readSkillText: func() (string, error) { return "# Skill\nnever approve or merge", nil },
	}

	// 1. defects table surfaces unhealthy container and defect card.
	var buf bytes.Buffer
	cmd := housekeeperOpsCommand()
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{"defects"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("defects failed: %v", err)
	}
	if !strings.Contains(buf.String(), "aitown-hermes") || !strings.Contains(buf.String(), "t_2a5edaea") {
		t.Fatalf("unexpected defects output:\n%s", buf.String())
	}

	// 2. work --auto launches omp -p --no-session and sends start notification.
	repo := t.TempDir()
	origRepo := flagRepoDir
	flagRepoDir = repo
	defer func() { flagRepoDir = origRepo }()
	sentMsgs = nil
	cmd = housekeeperOpsCommand()
	cmd.SetArgs([]string{"work", "--problem", "container hermes parou", "--auto", "--model", "zai/glm-5.4"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("work failed: %v", err)
	}
	if !slices.Contains(ompArgs, "-p") || !slices.Contains(ompArgs, "--no-session") || !slices.Contains(ompArgs, "--model") {
		t.Fatalf("unexpected omp args: %v", ompArgs)
	}
	if !strings.Contains(ompTask, "container hermes parou") || !strings.Contains(ompTask, "aitown-hermes") {
		t.Fatalf("task prompt missing context:\n%s", ompTask)
	}
	if len(sentMsgs) != 1 || sentMsgs[0].Event != housekeeper.EventStart {
		t.Fatalf("expected start notification, got %+v", sentMsgs)
	}

	// 3. work error emits problem notification.
	sentMsgs = nil
	hkOps.runOMP = func(context.Context, string, string, []string) error { return errors.New("exit 1") }
	cmd = housekeeperOpsCommand()
	cmd.SetArgs([]string{"work"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("expected omp failure propagated")
	}
	if len(sentMsgs) != 2 || sentMsgs[0].Event != housekeeper.EventStart || sentMsgs[1].Event != housekeeper.EventProblem {
		t.Fatalf("expected start+problem notifications, got %+v", sentMsgs)
	}

	// 4. notify --dry-run validates creds without sending or leaking tokens.
	sentMsgs = nil
	buf.Reset()
	cmd = housekeeperOpsCommand()
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{"notify", "--event", "pr", "--title", "fix caddy", "--body", "Bearer abcdefghijklmnop", "--pr", "https://github.com/org/repo/pull/9", "--dry-run"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("notify dry-run failed: %v", err)
	}
	if len(sentMsgs) != 0 {
		t.Fatalf("dry-run must not send Telegram message: %+v", sentMsgs)
	}
	if strings.Contains(buf.String(), "fakeTokenValue") || strings.Contains(buf.String(), "abcdefghijklmnop") || !strings.Contains(buf.String(), "não aprova nem faz merge") {
		t.Fatalf("bad notify dry-run output:\n%s", buf.String())
	}

	// 5. notify --json sends and prints clean JSON.
	oldJSON := flagJSON
	flagJSON = true
	defer func() { flagJSON = oldJSON }()
	origStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	cmd = housekeeperOpsCommand()
	cmd.SetArgs([]string{"notify", "--event", "solution", "--title", "fixed"})
	err := cmd.Execute()
	_ = w.Close()
	os.Stdout = origStdout
	if err != nil {
		t.Fatalf("notify send failed: %v", err)
	}
	var out map[string]any
	if derr := json.NewDecoder(r).Decode(&out); derr != nil || out["status"] != "sent" {
		t.Fatalf("unexpected notify JSON: %+v err=%v", out, derr)
	}
	// Ensure no temp skill/prompt dirs were left behind in repo.
	if ents, _ := os.ReadDir(repo); len(ents) != 0 {
		t.Fatalf("unexpected files written in repo %s: %v", filepath.Base(repo), ents)
	}
}

func TestHousekeeperOpsStatusAndBotDryRun(t *testing.T) {
	orig := hkOps
	origJSON := flagJSON
	defer func() {
		hkOps = orig
		flagJSON = origJSON
	}()

	hkOps = hkOpsDeps{
		loadClient: func() (*sshx.Client, string, error) { return &sshx.Client{}, "", nil },
		runDoctor: func(_ context.Context, _ *sshx.Client, _ string) readiness.Report {
			return readiness.Report{
				Healthy: false,
				Probes: []readiness.Probe{
					{Target: "hub", Name: "hub-compose", Critical: true, OK: false, Detail: "Remote check failed"},
				},
			}
		},
		fetchHubPs: func(context.Context, *sshx.Client) ([]housekeeper.ContainerStatus, error) {
			return []housekeeper.ContainerStatus{
				{Name: "aitown-caddy", State: "exited", Status: "Exited (255)"},
			}, nil
		},
		resolveCreds: func(context.Context, string) (housekeeper.TelegramCreds, error) {
			return housekeeper.TelegramCreds{BotToken: "999888:secretBotTokenNeverPrint", ChatID: "-1001234567890", Source: "spoke-alertmanager"}, nil
		},
		resolveAllowedUsers: func(housekeeper.TelegramCreds) (map[int64]struct{}, error) {
			return map[int64]struct{}{424242: {}}, nil
		},
		lookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
		runBot:   func(context.Context, *housekeeper.Bot) error { t.Fatal("dry-run must not call runBot"); return nil },
	}

	// 1. status human output + --strict failure when degraded.
	flagJSON = false
	var buf bytes.Buffer
	cmd := housekeeperOpsCommand()
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{"status", "--target", "hub"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("status failed: %v", err)
	}
	if !strings.Contains(buf.String(), "aitown-caddy") || !strings.Contains(buf.String(), "hub-compose") {
		t.Fatalf("unexpected status output:\n%s", buf.String())
	}

	cmd = housekeeperOpsCommand()
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{"status", "--strict"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("expected status --strict to fail when degraded")
	}

	// 2. status --json output.
	flagJSON = true
	origStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	cmd = housekeeperOpsCommand()
	cmd.SetArgs([]string{"status", "--target", "hub"})
	err := cmd.Execute()
	_ = w.Close()
	os.Stdout = origStdout
	if err != nil {
		t.Fatalf("status --json failed: %v", err)
	}
	var stOut map[string]any
	if derr := json.NewDecoder(r).Decode(&stOut); derr != nil || stOut["healthy"] != false {
		t.Fatalf("unexpected status JSON: %+v err=%v", stOut, derr)
	}

	// 3. bot --dry-run human output never leaks token, chat_id, or user ID.
	flagJSON = false
	buf.Reset()
	cmd = housekeeperOpsCommand()
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{"bot", "--dry-run"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("bot --dry-run failed: %v", err)
	}
	for _, leak := range []string{"secretBotTokenNeverPrint", "-1001234567890", "424242"} {
		if strings.Contains(buf.String(), leak) {
			t.Fatalf("bot --dry-run leaked %q:\n%s", leak, buf.String())
		}
	}
	for _, want := range []string{"allowed_users=1", "omp_available=true", "/status", "/defects", "/work", "/cancel", "/notify", "/help"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("bot --dry-run missing %q:\n%s", want, buf.String())
		}
	}

	// 4. bot --dry-run --json output.
	flagJSON = true
	r, w, _ = os.Pipe()
	os.Stdout = w
	cmd = housekeeperOpsCommand()
	cmd.SetArgs([]string{"bot", "--dry-run"})
	err = cmd.Execute()
	_ = w.Close()
	os.Stdout = origStdout
	if err != nil {
		t.Fatalf("bot --dry-run --json failed: %v", err)
	}
	var rawBuf bytes.Buffer
	_, _ = rawBuf.ReadFrom(r)
	for _, leak := range []string{"secretBotTokenNeverPrint", "-1001234567890", "424242"} {
		if strings.Contains(rawBuf.String(), leak) {
			t.Fatalf("bot --dry-run --json leaked %q:\n%s", leak, rawBuf.String())
		}
	}
	var botOut map[string]any
	if derr := json.Unmarshal(rawBuf.Bytes(), &botOut); derr != nil || botOut["status"] != "dry-run" || botOut["allowed_users_count"] != float64(1) {
		t.Fatalf("unexpected bot --dry-run JSON: %+v err=%v", botOut, derr)
	}

	// 5. Fail closed when allowlist resolution fails.
	hkOps.resolveAllowedUsers = func(housekeeper.TelegramCreds) (map[int64]struct{}, error) {
		return nil, errors.New("chat_id is a group/channel")
	}
	flagJSON = false
	cmd = housekeeperOpsCommand()
	cmd.SetArgs([]string{"bot", "--dry-run"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("expected bot --dry-run to fail closed without allowlist")
	}
}
