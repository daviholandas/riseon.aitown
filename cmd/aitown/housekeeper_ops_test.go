package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	hkTestPoller = "poller-secret-token-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hkTestAgent  = "agent-secret-token-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

type hkSeen struct {
	Method, Path, Auth string
	Body               map[string]any
}

// hkFixture fakes the defect API, ssh (openAPI), the runner's python module and omp.
type hkFixture struct {
	t        *testing.T
	mu       sync.Mutex
	seen     []hkSeen
	events   []string // ordered: "api POST ...", "run brief", "launch"
	runs     []hkOpsRun
	launches []hkOpsRun
	closed   int
	repo     string
	checkout string
	failRun  string // substring of the python subcommand that must fail
	status   map[string]int
	ompSaw   func() // inspected at launch
}

func newHkFixture(t *testing.T) *hkFixture {
	t.Helper()
	f := &hkFixture{t: t, repo: t.TempDir(), checkout: t.TempDir(), status: map[string]int{}}
	if err := os.MkdirAll(filepath.Join(f.repo, "factory", "housekeeper", "runner", "housekeeper_runner"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &body)
		}
		f.mu.Lock()
		f.seen = append(f.seen, hkSeen{r.Method, r.URL.Path, r.Header.Get("Authorization"), body})
		f.events = append(f.events, "api "+r.Method+" "+r.URL.Path)
		code := f.status[r.Method+" "+r.URL.Path]
		f.mu.Unlock()
		if code != 0 {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"error":"` + hkTestAgent + `"}`)) // a hostile error body must not leak a token
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/defects":
			_, _ = w.Write([]byte(`{"paused":true,"snapshot_taken_at":0,"defects":[
{"id":"d-2","title":"second","status":"open","category":"transient","attempts":1,"attempt_cap":3,"lease":null,"handoff":true,"deferred":null,"apply_state":"synced"},
{"id":"d-1","title":"first","status":"open","category":"needs_capability","attempts":0,"attempt_cap":3,"lease":{"run_id":"r"},"handoff":false,"deferred":null,"apply_state":"pending_apply"}]}`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/defects/"):
			_, _ = w.Write([]byte(`{"id":"d-1","title":"first","category":"needs_capability","body":"redacted"}`))
		case r.URL.Path == "/v1/control":
			_, _ = w.Write([]byte(`{"paused":` + map[bool]string{true: "true", false: "false"}[body["action"] == "pause"] + `,"update_id":1}`))
		default:
			_, _ = w.Write([]byte(`{"recorded":true,"action":"` + str(body["action"]) + `","lease_revoked":true}`))
		}
	}))
	t.Cleanup(srv.Close)

	old, oldRepo, oldJSON := hkOps, flagRepoDir, flagJSON
	flagRepoDir, flagJSON = f.repo, false
	t.Cleanup(func() { hkOps, flagRepoDir, flagJSON = old, oldRepo, oldJSON })
	hkOps = hkOpsDeps{
		credentials: func(_ context.Context, _, userID string, needAgent bool) (hkOpsCreds, error) {
			c := hkOpsCreds{PollerToken: hkTestPoller, UserID: "424242"}
			if userID != "" {
				c.UserID = userID
			}
			if needAgent {
				c.AgentToken = hkTestAgent
			}
			return c, nil
		},
		openAPI: func(context.Context) (string, func(), error) {
			return srv.URL, func() { f.mu.Lock(); f.closed++; f.events = append(f.events, "tunnel closed"); f.mu.Unlock() }, nil
		},
		lookPath: func(name string) (string, error) { return "/fake/bin/" + name, nil },
		run: func(_ context.Context, spec hkOpsRun) (string, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.runs = append(f.runs, spec)
			sub := spec.Args[2]
			f.events = append(f.events, "run "+sub)
			if f.failRun != "" && sub == f.failRun {
				return "", errors.New("renderer refused")
			}
			if sub == "brief" {
				for i, a := range spec.Args {
					if a == "--out" {
						_ = os.WriteFile(spec.Args[i+1], []byte("# task from "+string(spec.Stdin)), 0o600)
					}
				}
				return "", nil
			}
			return "workstation: overlay\n", nil
		},
		launch: func(_ context.Context, spec hkOpsRun) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.launches = append(f.launches, spec)
			f.events = append(f.events, "launch")
			if f.ompSaw != nil {
				f.ompSaw()
			}
			return nil
		},
		now: func() time.Time { return time.Unix(1_800_000_000, 0) },
	}
	return f
}

func str(v any) string { s, _ := v.(string); return s }

func (f *hkFixture) exec(args ...string) (string, string, error) {
	f.t.Helper()
	var out, errOut bytes.Buffer
	cmd := housekeeperOpsCommand()
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), errOut.String(), err
}

func (f *hkFixture) index(event string) int {
	for i, e := range f.events {
		if e == event {
			return i
		}
	}
	return -1
}

func TestWorkProtectsTheDefectBeforeOmpAndRendersWithTheRunnerModule(t *testing.T) {
	f := newHkFixture(t)
	f.ompSaw = func() {
		// Everything omp needs exists when it starts, and the defect is already handed off.
		for _, a := range f.launches[0].Args {
			if strings.HasPrefix(a, "@") {
				if b, err := os.ReadFile(strings.TrimPrefix(a, "@")); err != nil || !strings.Contains(string(b), `"id":"d-1"`) {
					t.Errorf("task.md is not rendered from the fetched brief: %v %q", err, b)
				}
			}
		}
		if f.index("api POST /v1/defects/d-1/operator-input") < 0 {
			t.Error("omp started before the defect was handed off")
		}
	}
	stdout, stderr, err := f.exec("work", "d-1", "--repo-dir", f.checkout, "--model", "zai/glm-5.4", "--fallback-model", "minimax-code/MiniMax-M4")
	if err != nil {
		t.Fatal(err)
	}

	// Order: fetch brief -> render (runner module) -> hand off -> tunnel closed -> omp.
	order := []string{"api GET /v1/defects/d-1", "run brief", "run omp-config", "api POST /v1/defects/d-1/operator-input", "tunnel closed", "launch"}
	last := -1
	for _, e := range order {
		i := f.index(e)
		if i <= last {
			t.Fatalf("event %q out of order in %v", e, f.events)
		}
		last = i
	}

	// Rendering goes through the runner's own module, never through duplicated logic.
	brief, overlay := f.runs[0], f.runs[1]
	if brief.Name != "/fake/bin/python3" || strings.Join(brief.Args[:4], " ") != "-m housekeeper_runner brief --repo-dir" {
		t.Fatalf("brief is not rendered by `python3 -m housekeeper_runner brief`: %v", brief.Args)
	}
	if !strings.Contains(string(brief.Stdin), `"id":"d-1"`) || brief.Env[0] != "PYTHONPATH="+filepath.Join(f.repo, "factory", "housekeeper", "runner") {
		t.Fatalf("the brief must be piped on stdin with the runner on PYTHONPATH: %v", brief.Env)
	}
	if got := strings.Join(overlay.Args, " "); got != "-m housekeeper_runner omp-config --mode workstation --primary zai/glm-5.4 --fallback minimax-code/MiniMax-M4" {
		t.Fatalf("unexpected overlay command: %s", got)
	}

	// omp: interactive, the operator's own login, overlay + task file, started in the checkout.
	l := f.launches[0]
	if l.Name != "/fake/bin/omp" || l.Dir != f.checkout || len(l.Args) != 3 || l.Args[0] != "--config" || !strings.HasPrefix(l.Args[2], "@") {
		t.Fatalf("unexpected omp launch: %+v", l)
	}
	for _, banned := range []string{"-p", "--print", "--offline", "--no-tools", "--tools", "--api-key"} {
		for _, a := range l.Args {
			if a == banned {
				t.Fatalf("workstation omp must not carry the sandbox flag %s", banned)
			}
		}
	}
	if _, err := os.Stat(strings.TrimPrefix(l.Args[2], "@")); !os.IsNotExist(err) {
		t.Fatal("the task file must be removed after the session")
	}

	// Auth scopes: only the brief uses the agent token; the hand-off is a poller call as source=workstation.
	for _, s := range f.seen {
		want := "Bearer " + hkTestPoller
		if s.Method == http.MethodGet {
			want = "Bearer " + hkTestAgent
		}
		if s.Auth != want {
			t.Errorf("%s %s used the wrong token scope", s.Method, s.Path)
		}
	}
	h := f.seen[1].Body
	if h["action"] != "handoff" || h["source"] != "workstation" || h["telegram_user_id"] != float64(424242) || h["update_id"].(float64) < float64(int64(1)<<40) {
		t.Fatalf("unexpected hand-off body: %v", h)
	}
	if !strings.Contains(stderr, "Handed off d-1") || !strings.Contains(stderr, "aitown housekeeper retry d-1") {
		t.Fatalf("the hand-off must be announced with how to release it:\n%s", stderr)
	}

	// No token anywhere a human or a process listing could see it.
	all := stdout + stderr
	for _, r := range append(f.runs, f.launches...) {
		all += strings.Join(append(append([]string{r.Name}, r.Args...), r.Env...), "\x00") + string(r.Stdin)
	}
	for _, tok := range []string{hkTestPoller, hkTestAgent} {
		if strings.Contains(all, tok) {
			t.Fatal("a token reached argv, env, stdin or output")
		}
	}
}

func TestWorkNoClaimSkipsTheHandoffAndWarns(t *testing.T) {
	f := newHkFixture(t)
	_, stderr, err := f.exec("work", "d-1", "--repo-dir", f.checkout, "--no-claim")
	if err != nil {
		t.Fatal(err)
	}
	if f.index("api POST /v1/defects/d-1/operator-input") >= 0 || len(f.launches) != 1 {
		t.Fatalf("--no-claim must not hand off: %v", f.events)
	}
	if !strings.Contains(stderr, "NOT protected") {
		t.Fatalf("expected a warning:\n%s", stderr)
	}
}

func TestWorkNeverClaimsOrLaunchesWhenTheBriefCannotBeRendered(t *testing.T) {
	f := newHkFixture(t)
	f.failRun = "brief"
	if _, _, err := f.exec("work", "d-1", "--repo-dir", f.checkout); err == nil || !strings.Contains(err.Error(), "renderer refused") {
		t.Fatalf("expected the renderer failure, got %v", err)
	}
	if f.index("api POST /v1/defects/d-1/operator-input") >= 0 || len(f.launches) != 0 || f.closed != 1 {
		t.Fatalf("a failed render must leave the defect untouched and close the tunnel: %v", f.events)
	}
}

func TestWorkDoesNotStartOmpWhenTheHandoffFails(t *testing.T) {
	f := newHkFixture(t)
	f.status["POST /v1/defects/d-1/operator-input"] = http.StatusForbidden
	_, _, err := f.exec("work", "d-1", "--repo-dir", f.checkout)
	if err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("expected the 403, got %v", err)
	}
	if strings.Contains(err.Error(), hkTestAgent) || len(f.launches) != 0 {
		t.Fatalf("omp must not start unprotected and the error must not echo a token: %v", err)
	}
}

func TestWorkFailsBeforeTouchingAnythingWhenOmpIsMissing(t *testing.T) {
	f := newHkFixture(t)
	hkOps.lookPath = func(name string) (string, error) {
		if name == "omp" {
			return "", errors.New("not found")
		}
		return "/fake/bin/" + name, nil
	}
	if _, _, err := f.exec("work", "d-1", "--repo-dir", f.checkout); err == nil || !strings.Contains(err.Error(), "omp not found") {
		t.Fatalf("got %v", err)
	}
	if len(f.events) != 0 {
		t.Fatalf("nothing may be contacted before the local tools are known to exist: %v", f.events)
	}
}

func TestControlAndInputCommandsIdentifyAsTheWorkstationOperator(t *testing.T) {
	f := newHkFixture(t)
	for _, args := range [][]string{{"pause"}, {"resume"}, {"handoff", "d-1"}, {"retry", "d-1"}, {"applied", "d-1"}} {
		if _, _, err := f.exec(append(args, "--operator-user-id", "99")...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	want := []struct{ path, action string }{
		{"/v1/control", "pause"}, {"/v1/control", "resume"},
		{"/v1/defects/d-1/operator-input", "handoff"}, {"/v1/defects/d-1/operator-input", "retry"}, {"/v1/defects/d-1/operator-input", "applied"},
	}
	var prev float64
	for i, w := range want {
		s := f.seen[i]
		if s.Method != http.MethodPost || s.Path != w.path || s.Body["action"] != w.action || s.Auth != "Bearer "+hkTestPoller {
			t.Fatalf("call %d: %+v", i, s)
		}
		if s.Body["source"] != "workstation" || s.Body["telegram_user_id"] != float64(99) {
			t.Fatalf("call %d identity: %v", i, s.Body)
		}
		id := s.Body["update_id"].(float64)
		if id < float64(int64(1)<<40) || id <= prev {
			t.Fatalf("update ids must be in the workstation space and strictly increasing: %v after %v", id, prev)
		}
		prev = id
	}
	if f.closed != 5 {
		t.Fatalf("every command must close its tunnel, closed %d", f.closed)
	}
}

func TestStatusAndDefectsReadTheListWithThePollerToken(t *testing.T) {
	f := newHkFixture(t)
	out, _, err := f.exec("status")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "PAUSED") || !strings.Contains(out, "leased 1, handed off 1") || !strings.Contains(out, "1 waiting") {
		t.Fatalf("unexpected status:\n%s", out)
	}
	out, _, err = f.exec("defects")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Index(out, "d-1") > strings.Index(out, "d-2") || !strings.Contains(out, "needs_capability") || !strings.Contains(out, "handoff") {
		t.Fatalf("unexpected defects table:\n%s", out)
	}
	for _, s := range f.seen {
		if s.Auth != "Bearer "+hkTestPoller {
			t.Fatalf("list calls use the poller scope, got %+v", s)
		}
	}
	flagJSON = true
	out, _, err = f.exec("status")
	var doc map[string]any
	if err != nil || json.Unmarshal([]byte(out), &doc) != nil || doc["paused"] != true {
		t.Fatalf("--json must emit one document: %v %q", err, out)
	}
}

func TestAPIErrorsNeverEchoTokens(t *testing.T) {
	f := newHkFixture(t)
	f.status["GET /v1/defects"] = http.StatusForbidden
	_, stderr, err := f.exec("status")
	if err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error()+stderr, hkTestAgent) {
		t.Fatal("the API error body leaked a token")
	}
}

func TestLoadCredsDecryptsOnlyTheNeededProfilesAndKeepsTokensOutOfArgv(t *testing.T) {
	repo := t.TempDir()
	dir := filepath.Join(repo, "secrets")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	poller := strings.Repeat("a", 64)
	agent := strings.Repeat("b", 64)
	plain := map[string]string{
		"hub-housekeeper-poller.sops.yaml": "stringData:\n  TELEGRAM_BOT_TOKEN: \"123456789:AAabcdefghijklmnopqrstuvwxyz012345\"\n  TELEGRAM_OPERATOR_CHAT_ID: \"1001\"\n  TELEGRAM_OPERATOR_USER_IDS: \"111,222\"\n  HOUSEKEEPER_POLLER_TOKEN: \"" + poller + "\"\n",
		"hub-housekeeper-agent.sops.yaml":  "stringData:\n  HOUSEKEEPER_AGENT_TOKEN: \"" + agent + "\"\n  HOUSEKEEPER_FORGE_TOKEN: \"forge-token-do-not-read-0123456789\"\n",
		"hub-core.sops.yaml":               "stringData:\n  HOUSEKEEPER_MODEL: \"zai/glm-5.4\"\n  HOUSEKEEPER_FALLBACK_MODEL: \"minimax-code/MiniMax-M4\"\n  OTHER: x\n",
	}
	for name := range plain {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("encrypted"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var decrypted []string
	run := func(_ context.Context, name string, args []string, _ io.Reader) (string, string, error) {
		if name != "sops" || len(args) != 2 || args[0] != "-d" {
			t.Fatalf("unexpected command %s %v", name, args)
		}
		base := filepath.Base(args[1])
		decrypted = append(decrypted, base)
		return plain[base], "", nil
	}

	c, err := loadHkOpsCredsWith(context.Background(), run, repo, "", false)
	if err != nil || c.PollerToken != poller || c.UserID != "111" || c.AgentToken != "" || len(decrypted) != 1 {
		t.Fatalf("control calls need only the poller profile: %+v %v %v", c, err, decrypted)
	}
	c, err = loadHkOpsCredsWith(context.Background(), run, repo, "222", true)
	if err != nil || c.AgentToken != agent || c.UserID != "222" || c.Model != "zai/glm-5.4" || c.Fallback != "minimax-code/MiniMax-M4" {
		t.Fatalf("work needs the agent token and the model selection: %+v %v", c, err)
	}
	if _, err := loadHkOpsCredsWith(context.Background(), run, repo, "333", false); err == nil {
		t.Fatal("an id outside TELEGRAM_OPERATOR_USER_IDS must be rejected")
	}
	if strings.Contains(c.String(), agent) || strings.Contains(c.String(), poller) {
		t.Fatal("creds must not print their tokens")
	}
}
