package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/housekeeper"
	"github.com/daviholandas/riseon.aitown/internal/readiness"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

func TestBuildOMPChildEnvScrubsSecrets(t *testing.T) {
	botTok := "111222333:" + strings.Repeat("b", 24)
	ghTok := "ghp" + "_" + strings.Repeat("g", 24)
	t.Setenv("TELEGRAM_BOT_TOKEN", botTok)
	t.Setenv("AITOWN_HOUSEKEEPER_TELEGRAM_BOT_TOKEN", botTok)
	t.Setenv("CREDENTIALS_DIRECTORY", "/run/credentials/secret")
	t.Setenv("SOPS_AGE_KEY_FILE", "/home/op/.config/sops/age/keys.txt")
	t.Setenv("AITOWN_HOUSEKEEPER_APPLY_SOCK", "/run/aitown-hk-apply/apply.sock")
	t.Setenv("RANDOM_API_KEY", "should-never-leak")

	env := buildOMPChildEnv(housekeeper.HubRuntimeConfig{
		Creds:          housekeeper.TelegramCreds{BotToken: botTok, ChatID: "123"},
		GHToken:        ghTok,
		GitAuthorName:  "AI Town Housekeeper",
		GitAuthorEmail: "hk@example.invalid",
	}, "/var/lib/aitown-housekeeper", "aitown-hk", "/usr/local/bin:/usr/bin:/bin", "/run/aitown-hk-inspect/inspect.sock")

	joined := strings.Join(env, "\n")
	for _, forbidden := range []string{
		"TELEGRAM_BOT_TOKEN",
		"CREDENTIALS_DIRECTORY",
		"SOPS_AGE_KEY_FILE",
		"RANDOM_API_KEY",
		botTok,
	} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("buildOMPChildEnv leaked %q in:\n%s", forbidden, joined)
		}
	}
	for _, want := range []string{
		"HOME=/var/lib/aitown-housekeeper",
		"AITOWN_HOUSEKEEPER_OPS_SOCK=" + housekeeper.DefaultOpsSockPath,
		"AITOWN_HOUSEKEEPER_APPLY_SOCK=" + housekeeper.DefaultApplySockPath,
		"USER=aitown-hk",
		"AITOWN_HOUSEKEEPER_LOCAL=1",
		"GH_TOKEN=" + ghTok,
		"GIT_TERMINAL_PROMPT=0",
		"GOMAXPROCS=1",
		"CGO_ENABLED=0",
	} {
		if !slices.Contains(env, want) {
			t.Errorf("buildOMPChildEnv missing %q in %v", want, env)
		}
	}
}

func TestPrepareEphemeralWorktreeRoundTrip(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	ctx := context.Background()
	tmp := t.TempDir()
	origin := filepath.Join(tmp, "origin.git")
	seed := filepath.Join(tmp, "seed")
	mirror := filepath.Join(tmp, "mirror")
	wtRoot := filepath.Join(tmp, "worktrees")

	run := func(dir string, args ...string) {
		t.Helper()
		c := exec.Command("git", args...)
		c.Dir = dir
		c.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.invalid",
		)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, string(out))
		}
	}
	run(tmp, "init", "--bare", "--initial-branch=main", origin)
	run(tmp, "clone", origin, seed)
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(seed, "add", "README.md")
	run(seed, "commit", "-m", "init")
	run(seed, "push", "-u", "origin", "main")
	run(tmp, "clone", "--branch", "main", "--single-branch", origin, mirror)

	wt, cleanup, err := prepareEphemeralWorktree(ctx, mirror, wtRoot, "", nil)
	if err != nil {
		t.Fatalf("prepareEphemeralWorktree failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt, "README.md")); err != nil {
		t.Fatalf("expected README.md in worktree: %v", err)
	}
	cleanup()
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Fatalf("expected worktree removed after cleanup, got err=%v", err)
	}
}

func TestHousekeeperOpsDelegationLogsAndLocalWork(t *testing.T) {
	orig := hkOps
	origRepo := flagRepoDir
	origJSON := flagJSON
	defer func() {
		hkOps = orig
		flagRepoDir = origRepo
		flagJSON = origJSON
	}()

	var (
		interactiveCmds []string
		streamCmds      []string
		ompArgs         []string
		ompEnv          []string
		ompTask         string
		ompDir          string
		sentMsgs        []housekeeper.NotifyMessage
	)
	repo := t.TempDir()
	overlay := filepath.Join(repo, housekeeper.DefaultOMPConfigRelPath)
	if err := os.MkdirAll(filepath.Dir(overlay), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(overlay, []byte("modelRoles:\n  default: minimax-code/MiniMax-M4:high\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wtDir := t.TempDir()
	flagRepoDir = repo

	hkOps = hkOpsDeps{
		loadClient: func() (*sshx.Client, string, error) { return &sshx.Client{}, "", nil },
		runDoctor: func(_ context.Context, _ *sshx.Client, _ string) readiness.Report {
			return readiness.Report{Healthy: true, Probes: []readiness.Probe{{Target: "hub", Name: "hub-compose", Critical: true, OK: true, Detail: "Verified"}}}
		},
		fetchDefects: func(context.Context, *sshx.Client, bool) ([]housekeeper.Defect, error) {
			return []housekeeper.Defect{{ID: "t_2a5edaea", Status: "triage", Priority: 2, Title: "DF — writable_workspace"}}, nil
		},
		fetchHubPs: func(context.Context, *sshx.Client) ([]housekeeper.ContainerStatus, error) {
			return []housekeeper.ContainerStatus{{Name: "aitown-hermes", State: "exited", Status: "Exited (1)"}}, nil
		},
		fetchHubLogs: func(_ context.Context, _ *sshx.Client, name string, tail int) (string, error) {
			return "log for " + name + "\n", nil
		},
		fetchLocalStatus: func(_ context.Context, _, target string) (readiness.Report, error) {
			return readiness.Report{Healthy: true, Probes: []readiness.Probe{{Target: target, Name: "hub-compose", Critical: true, OK: true, Detail: "Verified"}}}, nil
		},
		fetchLocalContainers: func(context.Context, string) ([]housekeeper.ContainerStatus, error) {
			return []housekeeper.ContainerStatus{{Name: "aitown-hermes", State: "exited", Status: "Exited (1)"}}, nil
		},
		fetchLocalDefects: func(context.Context, string, bool) ([]housekeeper.Defect, error) {
			return []housekeeper.Defect{{ID: "t_2a5edaea", Status: "triage", Priority: 2, Title: "DF — writable_workspace"}}, nil
		},
		fetchLocalDefect: func(_ context.Context, _, id string) (housekeeper.Defect, error) {
			return housekeeper.Defect{ID: id, Status: "triage", Priority: 2, Title: "DF — writable_workspace"}, nil
		},
		fetchLocalLogs: func(_ context.Context, _, name string, _ int) (string, error) {
			return "local log " + name + "\n", nil
		},
		fetchRemoteApply: func(_ context.Context, _ *sshx.Client, execute bool) (housekeeper.ApplyPlan, error) {
			if !execute {
				return housekeeper.ApplyPlan{Status: "planned", CurrentRevision: "479f285983cc56ebbf6e0658f7703e3afe04951d", TargetRevision: "32559fce4227c4f78f3c79ad98c6ee625bb3c8b6"}, nil
			}
			return housekeeper.ApplyPlan{Status: "blocked", Detail: "Tier D blocked"}, nil
		},
		fetchLocalApply: func(_ context.Context, _, action string) (housekeeper.ApplyPlan, error) {
			if action == "apply" {
				return housekeeper.ApplyPlan{Status: "applied", HealthOK: true, Detail: "Applied ok"}, nil
			}
			return housekeeper.ApplyPlan{Status: "planned"}, nil
		},
		resolveCreds: func(context.Context, string) (housekeeper.TelegramCreds, error) {
			return housekeeper.TelegramCreds{BotToken: "111222:fakeTokenValueABCDEFGH", ChatID: "-1001", Source: "hub-housekeeper"}, nil
		},
		loadHubConfig: func(string) (housekeeper.HubRuntimeConfig, error) {
			return housekeeper.HubRuntimeConfig{
				Creds:   housekeeper.TelegramCreds{BotToken: "111222:fakeTokenValueABCDEFGH", ChatID: "-1001", Source: "hub-credential"},
				GHToken: "ghp" + "_" + strings.Repeat("t", 24),
			}, nil
		},
		resolveAllowedUsers: func(housekeeper.TelegramCreds) (map[int64]struct{}, error) {
			return map[int64]struct{}{424242: {}}, nil
		},
		sendTelegram: func(_ context.Context, _ housekeeper.TelegramCreds, msg housekeeper.NotifyMessage) error {
			sentMsgs = append(sentMsgs, msg)
			return nil
		},
		lookPath: func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		runOMP: func(_ context.Context, dir, _ string, args, env []string) error {
			ompDir = dir
			ompArgs = append([]string(nil), args...)
			ompEnv = append([]string(nil), env...)
			for _, a := range args {
				if strings.HasPrefix(a, "@") {
					raw, _ := os.ReadFile(strings.TrimPrefix(a, "@"))
					ompTask = string(raw)
				}
			}
			return nil
		},
		readSkillText: func() (string, error) { return "# Skill\nnever approve or merge", nil },
		execInteractiveSSH: func(_ context.Context, _ *sshx.Client, remote string) error {
			interactiveCmds = append(interactiveCmds, remote)
			return nil
		},
		streamSSH: func(_ context.Context, _ *sshx.Client, out, _ io.Writer, remote string) error {
			streamCmds = append(streamCmds, remote)
			_, _ = io.WriteString(out, "models ok\n")
			return nil
		},
		prepareWorktree: func(context.Context, string, string, string, []string) (string, func(), error) {
			return wtDir, func() {}, nil
		},
		getenv: func(string) string { return "" },
	}

	// 1. shell, login, models, and workstation work delegate to Hub over SSH.
	var buf bytes.Buffer
	for _, tc := range [][]string{
		{"shell"},
		{"login", "anthropic"},
		{"models", "find", "minimax"},
		{"work", "t_2a5edaea", "--model", "zai/glm-5.4"},
	} {
		cmd := housekeeperOpsCommand()
		cmd.SetOut(&buf)
		cmd.SetArgs(tc)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("%v failed: %v", tc, err)
		}
	}
	if len(interactiveCmds) != 3 || interactiveCmds[0] != hubHousekeeperShellCmd || !strings.Contains(interactiveCmds[1], "login 'anthropic'") || !strings.Contains(interactiveCmds[2], "work 't_2a5edaea' --model 'zai/glm-5.4'") {
		t.Fatalf("unexpected SSH interactive commands: %v", interactiveCmds)
	}
	if len(streamCmds) != 1 || !strings.Contains(streamCmds[0], "models 'find' 'minimax'") {
		t.Fatalf("unexpected SSH stream commands: %v", streamCmds)
	}

	// Invalid provider name rejected before SSH.
	cmd := housekeeperOpsCommand()
	cmd.SetArgs([]string{"login", "bad;id"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("expected invalid provider rejected")
	}

	// 2. logs works both remotely and locally.
	buf.Reset()
	cmd = housekeeperOpsCommand()
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{"logs", "aitown-hermes", "--tail", "40"})
	if err := cmd.Execute(); err != nil || !strings.Contains(buf.String(), "log for aitown-hermes") {
		t.Fatalf("logs failed: %q err=%v", buf.String(), err)
	}
	buf.Reset()
	cmd = housekeeperOpsCommand()
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{"logs", "aitown-hermes", "--local"})
	if err := cmd.Execute(); err != nil || !strings.Contains(buf.String(), "local log aitown-hermes") {
		t.Fatalf("logs --local failed: %q err=%v", buf.String(), err)
	}

	// 3. work --local runs omp inside ephemeral worktree with scrubbed env and LocalHub prompt.
	hkOps.getenv = func(k string) string {
		if k == envHousekeeperRepoDir {
			return repo
		}
		if k == "CREDENTIALS_DIRECTORY" {
			return "/run/credentials/hk"
		}
		return ""
	}
	cmd = housekeeperOpsCommand()
	cmd.SetArgs([]string{"work", "--problem", "container hermes parou", "--auto", "--local", "--model", "zai/glm-5.4"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("work --local failed: %v", err)
	}
	if ompDir != wtDir {
		t.Fatalf("expected omp cwd %q, got %q", wtDir, ompDir)
	}
	if !slices.Contains(ompArgs, "--config") || !slices.Contains(ompArgs, "--no-skills") || !strings.Contains(ompTask, "Hub-hosted non-interactive") || !strings.Contains(ompTask, "status --local --json") {
		t.Fatalf("unexpected local work args/task: %v\n%s", ompArgs, ompTask)
	}
	joinedArgs := strings.Join(ompArgs, " ")
	for _, sk := range []string{"factory-triage", "factory-fix-and-verify", "hub-incident-recovery"} {
		if !strings.Contains(joinedArgs, sk) {
			t.Fatalf("expected --skill %s in omp args: %v", sk, ompArgs)
		}
	}
	if strings.Contains(strings.Join(ompEnv, "\n"), "TELEGRAM_BOT_TOKEN") || strings.Contains(strings.Join(ompEnv, "\n"), "CREDENTIALS_DIRECTORY") || strings.Contains(strings.Join(ompEnv, "\n"), "SOPS_AGE_KEY_FILE") {
		t.Fatalf("omp env leaked secret vars: %v", ompEnv)
	}

	// 3b. apply command (remote dry-run, remote blocked error, local apply).
	hkOps.getenv = func(string) string { return "" }
	buf.Reset()
	cmd = housekeeperOpsCommand()
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{"apply", "--dry-run"})
	if err := cmd.Execute(); err != nil || !strings.Contains(buf.String(), "status: planned") {
		t.Fatalf("apply --dry-run failed: %q err=%v", buf.String(), err)
	}
	buf.Reset()
	cmd = housekeeperOpsCommand()
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{"apply"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("expected blocked apply without --dry-run to exit non-zero")
	}
	buf.Reset()
	cmd = housekeeperOpsCommand()
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{"apply", "--local"})
	if err := cmd.Execute(); err != nil || !strings.Contains(buf.String(), "status: applied") {
		t.Fatalf("apply --local failed: %q err=%v", buf.String(), err)
	}

	// 4. notify --dry-run redacts and never sends.
	sentMsgs = nil
	buf.Reset()
	cmd = housekeeperOpsCommand()
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{"notify", "--event", "pr", "--title", "fix caddy", "--body", "Bearer abcdefghijklmnop", "--pr", "https://github.com/org/repo/pull/9", "--dry-run"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("notify dry-run failed: %v", err)
	}
	if len(sentMsgs) != 0 || strings.Contains(buf.String(), "fakeTokenValue") || strings.Contains(buf.String(), "abcdefghijklmnop") {
		t.Fatalf("bad notify dry-run: %q", buf.String())
	}
}

func TestHousekeeperOpsStatusBotGuardsAndSetup(t *testing.T) {
	orig := hkOps
	origJSON := flagJSON
	origRepo := flagRepoDir
	defer func() {
		hkOps = orig
		flagJSON = origJSON
		flagRepoDir = origRepo
	}()

	repo := t.TempDir()
	flagRepoDir = repo
	tok := "123456789:" + strings.Repeat("s", 24)
	ghTok := "github" + "_pat_" + strings.Repeat("p", 24)
	var (
		saved    bool
		cmdReg   bool
		testSent bool
		applied  bool
	)

	hkOps = hkOpsDeps{
		loadClient: func() (*sshx.Client, string, error) { return &sshx.Client{}, "", nil },
		runDoctor: func(_ context.Context, _ *sshx.Client, _ string) readiness.Report {
			return readiness.Report{Healthy: false, Probes: []readiness.Probe{{Target: "hub", Name: "hub-compose", Critical: true, OK: false, Detail: "Remote check failed"}}}
		},
		fetchHubPs: func(context.Context, *sshx.Client) ([]housekeeper.ContainerStatus, error) {
			return []housekeeper.ContainerStatus{{Name: "aitown-caddy", State: "exited", Status: "Exited (255)"}}, nil
		},
		fetchLocalStatus: func(_ context.Context, _, _ string) (readiness.Report, error) {
			return readiness.Report{Healthy: true, Probes: []readiness.Probe{{Target: "hub", Name: "hub-compose", Critical: true, OK: true, Detail: "Verified"}}}, nil
		},
		fetchLocalContainers: func(context.Context, string) ([]housekeeper.ContainerStatus, error) {
			return []housekeeper.ContainerStatus{{Name: "aitown-caddy", State: "running", Status: "Up 1h"}}, nil
		},
		resolveCreds: func(context.Context, string) (housekeeper.TelegramCreds, error) {
			return housekeeper.TelegramCreds{BotToken: tok, ChatID: "-1001234567890", Source: "hub-housekeeper"}, nil
		},
		resolveAllowedUsers: func(housekeeper.TelegramCreds) (map[int64]struct{}, error) {
			return map[int64]struct{}{424242: {}}, nil
		},
		lookPath: func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		runBot:   func(context.Context, *housekeeper.Bot) error { t.Fatal("must not start bot"); return nil },
		checkNotHermes: func(context.Context, string, string) error {
			return nil
		},
		verifyBotToken: func(_ context.Context, got string) (housekeeper.BotIdentity, error) {
			if got != tok {
				t.Fatalf("unexpected bot token")
			}
			return housekeeper.BotIdentity{ID: 123, Username: "hk_ops_bot"}, nil
		},
		verifyGHToken: func(_ context.Context, _, got string) error {
			if got != ghTok {
				t.Fatalf("unexpected gh token")
			}
			return nil
		},
		discoverChat: func(context.Context, string, time.Duration) (housekeeper.DiscoveredChat, error) {
			return housekeeper.DiscoveredChat{ChatID: 777888, ChatType: "private", UserID: 777888}, nil
		},
		resolveAgeRecip: func(string) (string, error) { return "age1" + strings.Repeat("q", 58), nil },
		saveHubSecret: func(_ context.Context, r, _ string, in housekeeper.HubSecretInput) (string, error) {
			saved = true
			if in.BotToken != tok || in.ChatID != "777888" || in.RepoURL != "https://github.com/org/repo.git" {
				t.Fatalf("unexpected HubSecretInput: %+v", in)
			}
			return filepath.Join(r, housekeeper.HubSecretRelPath), nil
		},
		applyHubSecret: func(context.Context, *sshx.Client, string) error {
			applied = true
			return nil
		},
		registerBotCmds: func(context.Context, string) error {
			cmdReg = true
			return nil
		},
		sendTelegram: func(context.Context, housekeeper.TelegramCreds, housekeeper.NotifyMessage) error {
			testSent = true
			return nil
		},
		readTokenPrompt: func(label string) (string, error) {
			if strings.Contains(label, "GitHub") {
				return ghTok, nil
			}
			return tok, nil
		},
		getenv: func(string) string { return "" },
	}

	// 1. bot without --local refuses to poll on workstation.
	cmd := housekeeperOpsCommand()
	cmd.SetArgs([]string{"bot"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("expected bot without --local to fail closed on workstation")
	}

	// 2. bot --dry-run succeeds without leaking secrets.
	flagJSON = true
	origStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	cmd = housekeeperOpsCommand()
	cmd.SetArgs([]string{"bot", "--dry-run"})
	err := cmd.Execute()
	_ = w.Close()
	os.Stdout = origStdout
	if err != nil {
		t.Fatalf("bot --dry-run failed: %v", err)
	}
	var rawBuf bytes.Buffer
	_, _ = rawBuf.ReadFrom(r)
	for _, leak := range []string{tok, "-1001234567890", "424242"} {
		if strings.Contains(rawBuf.String(), leak) {
			t.Fatalf("bot --dry-run leaked %q", leak)
		}
	}
	var botOut map[string]any
	if derr := json.Unmarshal(rawBuf.Bytes(), &botOut); derr != nil || botOut["status"] != "dry-run" {
		t.Fatalf("unexpected bot --dry-run JSON: %+v err=%v", botOut, derr)
	}

	// 3. status --local succeeds cleanly.
	flagJSON = false
	var buf bytes.Buffer
	cmd = housekeeperOpsCommand()
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{"status", "--local"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("status --local failed: %v", err)
	}

	// 4. status --strict fails when degraded.
	cmd = housekeeperOpsCommand()
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{"status", "--strict"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("expected status --strict failure")
	}

	// 5. setup --dry-run has zero side effects.
	buf.Reset()
	cmd = housekeeperOpsCommand()
	cmd.SetOut(&buf)
	cmd.SetIn(strings.NewReader(tok + "\n"))
	cmd.SetArgs([]string{"setup", "--token-stdin", "--no-gh-token", "--repo-url", "https://github.com/org/repo.git", "--dry-run"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("setup --dry-run failed: %v", err)
	}
	if saved || cmdReg || testSent || applied {
		t.Fatalf("dry-run performed side effects")
	}

	// 6. setup --apply encrypts, registers, sends test msg, and applies to Hub.
	flagJSON = true
	r, w, _ = os.Pipe()
	os.Stdout = w
	cmd = housekeeperOpsCommand()
	cmd.SetIn(strings.NewReader(tok + "\n"))
	cmd.SetArgs([]string{"setup", "--token-stdin", "--no-gh-token", "--repo-url", "https://github.com/org/repo.git", "--apply"})
	err = cmd.Execute()
	_ = w.Close()
	os.Stdout = origStdout
	if err != nil {
		t.Fatalf("setup --apply failed: %v", err)
	}
	rawBuf.Reset()
	_, _ = rawBuf.ReadFrom(r)
	if strings.Contains(rawBuf.String(), tok) || strings.Contains(rawBuf.String(), "777888") {
		t.Fatalf("setup --apply leaked secret: %s", rawBuf.String())
	}
	var setupOut map[string]any
	if derr := json.Unmarshal(rawBuf.Bytes(), &setupOut); derr != nil || setupOut["applied_to_hub"] != true || setupOut["status"] != "configured" {
		t.Fatalf("unexpected setup JSON: %+v err=%v", setupOut, derr)
	}
	if !saved || !cmdReg || !testSent || !applied {
		t.Fatalf("expected all setup actions completed: saved=%t cmdReg=%t testSent=%t applied=%t", saved, cmdReg, testSent, applied)
	}

	// 7. Reusing Hermes bot token fails closed.
	hkOps.checkNotHermes = func(context.Context, string, string) error {
		return errors.New("token matches the Hermes Factory bot")
	}
	cmd = housekeeperOpsCommand()
	cmd.SetIn(strings.NewReader(tok + "\n"))
	cmd.SetArgs([]string{"setup", "--token-stdin", "--no-gh-token"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("expected Hermes bot token reuse rejected")
	}
}

func TestHousekeeperOMPShellInspectAndOpsCommands(t *testing.T) {
	saved := hkOps
	t.Cleanup(func() { hkOps = saved })
	var interactive []string
	var remoteOps, remoteInspect [][]string
	hkOps = hkOpsDeps{
		loadClient: func() (*sshx.Client, string, error) { return &sshx.Client{}, "", nil },
		execInteractiveSSH: func(_ context.Context, _ *sshx.Client, remote string) error {
			interactive = append(interactive, remote)
			return nil
		},
		fetchRemoteOps: func(_ context.Context, _ *sshx.Client, args []string) (string, error) {
			remoteOps = append(remoteOps, args)
			return `{"status":"ok"}`, nil
		},
		fetchRemoteInspect: func(_ context.Context, _ *sshx.Client, args []string) (string, error) {
			remoteInspect = append(remoteInspect, args)
			return "[]", nil
		},
		getenv: func(string) string { return "" },
	}
	run := func(args ...string) error {
		cmd := housekeeperOpsCommand()
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs(args)
		return cmd.Execute()
	}
	for _, args := range [][]string{
		{"shell"}, {"shell", "--direct"}, {"shell", "--tui"}, {"omp", "--", "-p", "it's broken"},
		{"ops", "kanban-action", "factory", "t_1", "unblock", "go ahead"}, {"inspect", "cards", "factory"},
		{"ops", "spoke-rollout-restart", "ci", "deployments", "woodpecker-server"},
	} {
		if err := run(args...); err != nil {
			t.Fatalf("%q: %v", args, err)
		}
	}
	want := []string{
		hubHousekeeperShellCmd,
		hubHousekeeperShellCmd + " omp",
		hubHousekeeperShellCmd + " herdr",
		hubHousekeeperShellCmd + ` omp '-p' 'it'\''s broken'`,
	}
	if strings.Join(interactive, "\n") != strings.Join(want, "\n") {
		t.Fatalf("interactive commands:\n%q\nwant:\n%q", interactive, want)
	}
	if len(remoteOps) != 2 || remoteOps[1][0] != "spoke-rollout-restart" || remoteOps[0][4] != "Z28gYWhlYWQ=" {
		t.Fatalf("expected base64 note, got %q", remoteOps)
	}
	if len(remoteInspect) != 1 {
		t.Fatalf("unexpected inspect calls %q", remoteInspect)
	}
	for _, args := range [][]string{
		{"shell", "--direct", "--tui"}, {"omp", "--", "a\nb"}, {"ops", "restart-service", "headscale"},
		{"inspect", "spoke-k8s", "secrets"},
		{"ops", "spoke-prune-failed-pods", "kube-system"},
	} {
		if err := run(args...); err == nil {
			t.Errorf("expected %q rejected", args)
		}
	}
}

func TestBotApplyExecReplans(t *testing.T) {
	prev := hkOps.fetchLocalApply
	t.Cleanup(func() { hkOps.fetchLocalApply = prev })
	var actions []string
	plan := housekeeper.ApplyPlan{Status: "planned", TargetRevision: "32559fce4227c4f78f3c79ad98c6ee625bb3c8b6"}
	hkOps.fetchLocalApply = func(_ context.Context, _, action string) (housekeeper.ApplyPlan, error) {
		actions = append(actions, action)
		return plan, nil
	}
	if _, err := botApplyExec(context.Background(), "sock", "aaaaaaa"); err == nil || !slices.Equal(actions, []string{"plan"}) {
		t.Fatalf("a moved origin/main must not be applied: err=%v actions=%v", err, actions)
	}
	actions = nil
	if _, err := botApplyExec(context.Background(), "sock", "32559fc"); err != nil || !slices.Equal(actions, []string{"plan", "apply"}) {
		t.Fatalf("confirmed commit must apply: err=%v actions=%v", err, actions)
	}
	actions, plan.RequiresOperatorApproval = nil, true
	res, err := botApplyExec(context.Background(), "sock", "32559fc")
	if err != nil || res.Status != "approval_required" || !slices.Equal(actions, []string{"plan"}) {
		t.Fatalf("Tier D must not be applied by the bot: %+v err=%v actions=%v", res, err, actions)
	}
}

func TestBotApplyWithApprovalReplans(t *testing.T) {
	prevPlan, prevReq := hkOps.fetchLocalApply, applyWithApproval
	t.Cleanup(func() { hkOps.fetchLocalApply, applyWithApproval = prevPlan, prevReq })
	rev := "32559fce4227c4f78f3c79ad98c6ee625bb3c8b6"
	hkOps.fetchLocalApply = func(context.Context, string, string) (housekeeper.ApplyPlan, error) {
		return housekeeper.ApplyPlan{Status: "planned", TargetRevision: rev, RequiresOperatorApproval: true}, nil
	}
	var asked []string
	applyWithApproval = func(_ context.Context, _, target string) (housekeeper.ApplyPlan, error) {
		asked = append(asked, target)
		return housekeeper.ApplyPlan{Status: "applied"}, nil
	}
	if _, err := botApplyWithApproval(context.Background(), "sock", "aaaaaaa"); err == nil || len(asked) != 0 {
		t.Fatalf("moved origin/main must not be requested: err=%v asked=%v", err, asked)
	}
	res, err := botApplyWithApproval(context.Background(), "sock", "32559fc")
	if err != nil || res.Status != "applied" || !slices.Equal(asked, []string{rev}) {
		t.Fatalf("unexpected request: %+v err=%v asked=%v", res, err, asked)
	}
}
