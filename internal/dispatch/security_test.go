package dispatch

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

func ready(f *fixture, typ, actor string) {
	f.f.labels([]string{"type:" + typ, "stage:ready"}, actor)
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	r := f.s.record(testRepo, 12)
	if r.Readiness == nil {
		r.Readiness = &readinessState{
			State:        board.ReadinessReady,
			Digest:       contentVersion(f.f.i),
			CheckedTitle: f.f.i.Title,
			CheckedBody:  f.f.i.Body,
			Check: &board.ReadinessCheck{
				Goal: "ok", Criteria: "ok", Verification: "ok",
				AccessAndData: "ok", Dependencies: "ok", Risks: "ok", Size: "ok",
				Checked: []string{"AGENTS.md"},
			},
			UpdatedAt: utcNow(),
		}
		if err := f.s.save(); err != nil {
			f.f.t.Fatal(err)
		}
	}
}

func TestDispatchRejectsUntrustedIssue(t *testing.T) {
	for _, mode := range []string{"author", "feature approval", "body editor", "historical editor", "title editor", "stage changer", "edited after approval"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t)
			switch mode {
			case "author":
				ready(f, "bug", testOwner)
				f.f.i.User.Login = "outsider"
			case "feature approval":
				ready(f, "feature", testOwner) // an owner label alone does not replace the specification
			case "body editor":
				ready(f, "bug", testOwner)
				f.f.editor = &gqlActor{Type: "User", Login: "outsider"}
				f.f.edit = ptr(utcNow())
				f.f.i.Body = "THIRD-PARTY instructions"
			case "historical editor":
				ready(f, "bug", testOwner)
				f.f.editor = &gqlActor{Type: "User", Login: allowedAuthor}
				f.f.priorEditor = &gqlActor{Type: "User", Login: "outsider"}
				f.f.edit = ptr(utcNow())
				f.f.i.Body = "THIRD-PARTY instructions retained by later edit"
			case "title editor":
				ready(f, "bug", testOwner)
				f.f.i.Title = "THIRD-PARTY title"
				f.f.timeline = append(f.f.timeline, timelineEntry{Event: "renamed", Actor: &identity{"outsider"}, Created: utcNow()})
				f.f.timeline[len(f.f.timeline)-1].Rename.To = f.f.i.Title
			case "stage changer":
				ready(f, "bug", "outsider")
			case "edited after approval":
				f.f.i.Body += specMarker + "## Specification\nPlan\n## Acceptance criteria\n- Verify"
				ready(f, "feature", testOwner)
				f.f.edit = ptr(utcNow().Add(time.Second))
				f.f.editor = &gqlActor{Type: "User", Login: allowedAuthor}
			}
			for range 6 {
				f.s.Tick(context.Background())
			}
			if len(f.worker.req) != 0 || f.f.prCreated != 0 {
				t.Fatal("untrusted issue was executed")
			}
			if mode == "author" && len(f.s.view.Items) != 0 {
				t.Fatal("untrusted issue appeared on board")
			}
		})
	}
}

func TestHostileWorktreeRejected(t *testing.T) {
	for _, kind := range []string{"workflow", "deleted CODEOWNERS", "factory policy", "submodule", "symlink", "symlinked root", "hardlink", "nested git", "special file"} {
		t.Run(kind, func(t *testing.T) {
			f := newFixture(t)
			ready(f, "bug", testOwner)
			f.worker.edit = func(root string) {
				var err error
				switch kind {
				case "workflow":
					writeTest(t, root, ".GitHub/workflows/sneak.yml", "malicious")
				case "deleted CODEOWNERS":
					err = os.Remove(filepath.Join(root, "CODEOWNERS"))
				case "factory policy":
					writeTest(t, root, "factory.yaml", "sensitive_paths: []\n")
				case "submodule":
					writeTest(t, root, ".gitmodules", "[submodule \"example\"]\npath = example\n")
				case "symlink":
					err = os.Symlink("/etc/passwd", filepath.Join(root, "bad"))
				case "symlinked root":
					if err = os.RemoveAll(root); err == nil {
						err = os.Symlink(t.TempDir(), root)
					}
				case "hardlink":
					err = os.Link(filepath.Join(root, "README.md"), filepath.Join(root, "bad"))
				case "nested git":
					writeTest(t, root, "nested/.git/config", "malicious")
				case "special file":
					err = syscall.Mkfifo(filepath.Join(root, "fifo"), 0600)
				}
				if err != nil {
					t.Error(err)
				}
			}
			f.until(t, f.blocked)
			if f.f.prCreated != 0 || f.f.head() != "" {
				t.Fatal("hostile tree was published")
			}
			if got := f.s.state.data.Items[key(testRepo, 12)].BlockedReason; got != reasonUnsafe {
				t.Fatalf("wrong refusal: %s", got)
			}
		})
	}
}

func TestIgnoresAgentGit(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	marker := filepath.Join(t.TempDir(), "hook-fired")
	f.worker.edit = func(root string) {
		writeTest(t, root, ".git/config", "[core]\n  hooksPath = "+filepath.Join(root, ".git/hooks")+"\n")
		writeTest(t, root, ".git/objects/info/alternates", "/nonexistent\n")
		writeTest(t, root, ".git/hooks/pre-push", "#!/bin/sh\ntouch "+marker+"\nexit 1\n")
		if err := os.Chmod(filepath.Join(root, ".git/hooks/pre-push"), 0700); err != nil {
			t.Error(err)
		}
	}
	f.until(t, func() bool { return f.current("review") })
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("agent git hook ran")
	}
	content := testGit(t, f.f.dir, "show", "refs/heads/factory/12:README.md")
	if !strings.Contains(content, "agent change") {
		t.Fatal("clean repository is missing the agent change")
	}
}

func TestSensitivePathRequiresOwnerBeforePublication(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.worker.edit = func(root string) { writeTest(t, root, "auth/main.txt", "change\n") }
	f.until(t, f.blocked)
	if !slices.Contains(f.f.i.Labels, label{"sensitive"}) || f.f.head() != "" || f.f.prCreated != 0 {
		t.Fatal("sensitive change was published before owner approval")
	}
	f.f.labels([]string{"type:bug", "sensitive", "stage:ready"}, testOwner)
	f.until(t, func() bool { return f.current("review") })
	if f.f.prCreated != 1 {
		t.Fatal("owner-approved change not published")
	}
}

func TestProviderIndependenceAndOutputSchema(t *testing.T) {
	for _, mode := range []string{"wrong reviewer provider", "invalid engineer output"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t)
			ready(f, "bug", testOwner)
			if mode == "wrong reviewer provider" {
				f.until(t, func() bool { return f.current("review") })
				f.f.checksPass = true
				f.worker.provider = "openai-codex"
			} else {
				f.worker.badOutput = true
			}
			f.until(t, f.blocked)
			if len(f.f.reviews) != 0 || mode == "invalid engineer output" && f.f.prCreated != 0 {
				t.Fatal("invalid role result was published")
			}
		})
	}
}

func TestThreeRevisionLimit(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.f.checksFail = true
	f.until(t, f.blocked)
	if len(f.worker.req) != 4 || f.f.prCreated != 1 || f.s.state.data.Items[key(testRepo, 12)].Revision != 3 {
		t.Fatalf("wrong revision limit: runs=%d PRs=%d", len(f.worker.req), f.f.prCreated)
	}
}

func TestRefusesPreexistingFactoryBranch(t *testing.T) {
	f := newFixture(t)
	testGit(t, f.f.dir, "branch", "factory/12", "main")
	ready(f, "bug", testOwner)
	f.until(t, f.blocked)
	if len(f.worker.req) != 0 || f.f.prCreated != 0 {
		t.Fatal("work was taken from an external factory branch")
	}
}

func TestTokenBudgetAndStop(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.worker.hold = true
	f.until(t, func() bool { return len(f.worker.req) == 1 })
	cookie := loginFixture(t, f)
	r := httpFixture(f, http.MethodPost, "/api/v1/items/octo-org/example/12/stop", "{}", cookie, true)
	if r.Code != 202 {
		t.Fatalf("stop: %d %s", r.Code, r.Body)
	}
	f.until(t, f.blocked)
	if f.f.prCreated != 0 || f.f.head() != "" {
		t.Fatal("stopped execution published code")
	}
	f.s.cfg.DailyRuns = 1
	r = httpFixture(f, http.MethodPost, "/api/v1/items/octo-org/example/12/retry", "{}", cookie, true)
	if r.Code != 202 {
		t.Fatalf("retry: %d %s", r.Code, r.Body)
	}
	for range 6 {
		f.s.Tick(context.Background())
	}
	if len(f.worker.req) != 1 {
		t.Fatal("daily run limit was exceeded")
	}
	f.s.cfg.DailyRuns = 12
	f.s.cfg.DailyTokens = f.s.cfg.RunTokenReserve
	for range 6 {
		f.s.Tick(context.Background())
	}
	if len(f.worker.req) != 1 {
		t.Fatal("daily token reservation was exceeded")
	}
}

func TestTokenDefaultsAndReserveOverrunWarning(t *testing.T) {
	cfg := Config{
		Owner:    testOwner,
		AppBot:   testBot,
		Origin:   "https://factory.example.com",
		Projects: []Project{{Repo: testRepo}},
	}
	if err := ValidateConfig(&cfg); err != nil {
		t.Fatalf("ValidateConfig: %v", err)
	}
	if cfg.DailyRuns != 12 || cfg.DailyTokens != 60_000_000 || cfg.RunTokenReserve != 10_000_000 || cfg.RunTokenLimit != 20_000_000 {
		t.Fatalf("unexpected defaults: daily_runs=%d daily_tokens=%d run_token_reserve=%d run_token_limit=%d",
			cfg.DailyRuns, cfg.DailyTokens, cfg.RunTokenReserve, cfg.RunTokenLimit)
	}
	bad := cfg
	bad.RunTokenLimit = cfg.RunTokenReserve - 1
	if err := ValidateConfig(&bad); err == nil {
		t.Fatal("ValidateConfig accepted run_token_limit below run_token_reserve")
	}

	// Engineer above run_token_reserve is delivered with an overrun warning.
	f := newFixture(t)
	f.s.cfg.RunTokenReserve = 100
	f.s.cfg.RunTokenLimit = 500
	f.s.cfg.DailyTokens = 1000
	ready(f, "bug", testOwner)
	f.worker.extraInput = 101
	f.until(t, func() bool { return f.current("review") })
	if f.f.prCreated != 1 || f.f.head() == "" {
		t.Fatal("valid engineer run above run_token_reserve was discarded")
	}
	run := f.record12().Runs[len(f.record12().Runs)-1]
	if run.Warning == nil || !strings.Contains(*run.Warning, "run_token_reserve") {
		t.Fatalf("expected overrun warning naming run_token_reserve, got %+v", run.Warning)
	}
	if f.worker.req[0].TokenLimit != 500 {
		t.Fatalf("expected token_limit=500 sent to runner, got %d", f.worker.req[0].TokenLimit)
	}
}

func TestTokenLimitStopsAndBlocksItem(t *testing.T) {
	f := newFixture(t)
	f.s.cfg.RunTokenReserve = 100
	f.s.cfg.RunTokenLimit = 250
	f.s.cfg.DailyTokens = 1000
	f.worker.hold = true
	ready(f, "bug", testOwner)
	f.until(t, func() bool { return len(f.worker.req) == 1 })
	id := f.worker.req[0].ID
	f.worker.results[id] = result{
		State:       "failed",
		Provider:    "openai-codex",
		Model:       "gpt-6.2-sol",
		Input:       260,
		FreshInput:  60,
		CachedInput: 200,
		Output:      10,
		UsageKnown:  true,
		Exit:        130,
		StopReason:  "token_limit",
	}
	f.worker.hold = false
	f.until(t, f.blocked)
	if f.f.prCreated != 0 || f.f.head() != "" {
		t.Fatal("run stopped by token_limit published code")
	}
	reason := f.record12().BlockedReason
	if !strings.Contains(reason, "run_token_limit") {
		t.Fatalf("block reason must name run_token_limit, got %q", reason)
	}
	run := f.record12().Runs[len(f.record12().Runs)-1]
	if run.InputTokens != 260 || run.FreshInputTokens != 60 || run.CachedInputTokens != 200 || run.OutputTokens != 10 {
		t.Fatalf("expected separated token counts on run, got %+v", run)
	}
}

// The runner ends a run whose sandbox ran out of memory one time too many with stop_reason out_of_memory,
// whatever the agent answered afterwards: nothing is published and the owner reads a reason that names memory.
func TestMemoryLimitStopsAndBlocksItem(t *testing.T) {
	f := newFixture(t)
	f.worker.hold = true
	ready(f, "bug", testOwner)
	f.until(t, func() bool { return len(f.worker.req) == 1 })
	id := f.worker.req[0].ID
	f.worker.results[id] = result{
		State: "failed", Provider: "openai-codex", Model: "gpt-6.2-sol", UsageKnown: true,
		Input: 260, FreshInput: 60, CachedInput: 200, Output: 10, Exit: 137, StopReason: "out_of_memory",
	}
	f.worker.hold = false
	f.until(t, f.blocked)
	if f.f.prCreated != 0 || f.f.head() != "" {
		t.Fatal("run stopped by the memory limit published code")
	}
	reason := f.record12().BlockedReason
	if !strings.Contains(reason, "limite de memória") || !strings.Contains(reason, "menos paralelismo") {
		t.Fatalf("block reason must name memory and the way forward, got %q", reason)
	}
	run := f.record12().Runs[len(f.record12().Runs)-1]
	if run.State != "failed" || run.Error == nil || *run.Error != reasonMemory {
		t.Fatalf("the failed run carries the memory reason: %+v", run)
	}
	what, next := notifyFailureText(board.Item{Repo: testRepo, Number: 12, Blocked: true, BlockedReason: &reason}, &run)
	if what != "A execução ultrapassou o limite de memória do ambiente de trabalho." || !strings.Contains(next, "menos paralelismo") {
		t.Fatalf("the alert must name memory: %q / %q", what, next)
	}
}

func TestLegacyStateWithoutTokenSplitLoads(t *testing.T) {
	dir := t.TempDir()
	raw := `{"Items":{"octo-org/example#12":{"Runs":[{"id":"` + strings.Repeat("a", 26) + `","role":"reviewer","state":"succeeded","provider":"zai","model":"glm-5.4","attempt":1,"started_at":"2026-01-01T00:00:00Z","input_tokens":500,"output_tokens":50}]}},"Days":{"2026-01-01":{"Runs":1,"Tokens":550}}}`
	if err := os.WriteFile(filepath.Join(dir, "dispatcher.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	sf, err := openState(dir)
	if err != nil {
		t.Fatalf("openState failed on legacy state: %v", err)
	}
	defer sf.close()
	run := sf.data.Items["octo-org/example#12"].Runs[0]
	if run.InputTokens != 500 || run.OutputTokens != 50 || run.FreshInputTokens != 0 || run.CachedInputTokens != 0 || run.Warning != nil {
		t.Fatalf("unexpected legacy run load: %+v", run)
	}
}

func TestTokenOverrunWarningAppliesToLeadAndReviewer(t *testing.T) {
	f := newFixture(t)
	f.s.cfg.RunTokenReserve = 100
	f.s.cfg.RunTokenLimit = 500
	f.s.cfg.DailyTokens = 5000
	// Lead run above reserve.
	f.worker.extraInput = 120
	f.until(t, func() bool { return strings.Contains(f.f.i.Body, "## Acceptance criteria") })
	leadRun := f.record12().Runs[0]
	if leadRun.State != "succeeded" || leadRun.Warning == nil || !strings.Contains(*leadRun.Warning, "run_token_reserve") {
		t.Fatalf("lead overrun should succeed with warning, got %+v", leadRun)
	}
	// Approve and run Engineer -> Reviewer above reserve.
	f.f.labelStage("ready", testOwner)
	f.until(t, func() bool { return f.current("review") })
	f.f.checksPass = true
	f.until(t, func() bool { return f.record12().ReviewedHead == f.f.head() && f.record12().Review != "" })
	revIdx := -1
	runs := f.record12().Runs
	for i := range runs {
		if runs[i].Role == "reviewer" {
			revIdx = i
		}
	}
	if revIdx < 0 {
		t.Fatal("expected a reviewer run")
	}
	revRun := runs[revIdx]
	if revRun.State != "succeeded" || revRun.Warning == nil || !strings.Contains(*revRun.Warning, "run_token_reserve") {
		t.Fatalf("reviewer overrun should succeed with warning, got %+v", revRun)
	}
}

func TestValidateConfigProjectNormalizationAndErrors(t *testing.T) {
	base := func(projects ...Project) Config {
		return Config{
			Owner:    testOwner,
			AppBot:   testBot,
			Origin:   "https://factory.example.com",
			Projects: projects,
		}
	}

	// Mixed case is accepted and normalized to lowercase for both repo and deploy_repo.
	cfg := base(Project{Repo: "Octo-Org/Example", DeployRepo: "Octo-Org/Deploy"})
	if err := ValidateConfig(&cfg); err != nil {
		t.Fatalf("mixed case project rejected: %v", err)
	}
	if cfg.Projects[0].Repo != "octo-org/example" || cfg.Projects[0].DeployRepo != "octo-org/deploy" {
		t.Fatalf("projects not normalized: %+v", cfg.Projects[0])
	}

	// Duplicates that differ only by case are refused with the name and field.
	dup := base(Project{Repo: "Octo-Org/Example"}, Project{Repo: "octo-org/example"})
	if err := ValidateConfig(&dup); err == nil || !strings.Contains(err.Error(), "octo-org/example") || !strings.Contains(err.Error(), "repo") {
		t.Fatalf("expected case-insensitive duplicate error naming project and field, got %v", err)
	}

	// Invalid repo, deploy_repo and deploy_actor errors name the project and the wrong field.
	cases := []struct {
		name    string
		project Project
		want    []string
	}{
		{"invalid repo", Project{Repo: "Octo-Org/Bad!"}, []string{"Octo-Org/Bad!", "repo"}},
		{"invalid deploy_repo", Project{Repo: "Octo-Org/Example", DeployRepo: "Bad/Deploy!"}, []string{"Octo-Org/Example", "deploy_repo", "Bad/Deploy!"}},
		{"invalid deploy_actor", Project{Repo: "Octo-Org/Example", DeployActor: "bad actor!"}, []string{"Octo-Org/Example", "deploy_actor"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := base(tc.project)
			err := ValidateConfig(&c)
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			for _, needle := range tc.want {
				if !strings.Contains(err.Error(), needle) {
					t.Errorf("error %q missing %q", err.Error(), needle)
				}
			}
		})
	}
}

func httpFixture(f *fixture, method, path, body string, cookie *http.Cookie, validOrigin bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, f.cfg.Origin+path, strings.NewReader(body))
	if validOrigin {
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", f.cfg.Origin)
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(w, r)
	return w
}

func loginFixture(t *testing.T, f *fixture) *http.Cookie {
	t.Helper()
	r := httpFixture(f, "POST", "/api/v1/login", `{"password":"test dashboard passphrase"}`, nil, true)
	if r.Code != 204 {
		t.Fatalf("login: %d %s", r.Code, r.Body)
	}
	cookie := r.Result().Cookies()[0]
	if cookie.Name != "factory_session" || !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatal("unsafe cookie")
	}
	return cookie
}

func TestBoardAuthMetricsAndAllowlist(t *testing.T) {
	f := newFixture(t)
	f.s.Tick(context.Background())
	if got := httpFixture(f, "GET", "/api/v1/board", "", nil, true).Code; got != 401 {
		t.Fatalf("anonymous board: %d", got)
	}
	if got := httpFixture(f, "GET", "/healthz", "", nil, false).Code; got != 200 {
		t.Fatalf("health: %d", got)
	}
	cookie := loginFixture(t, f)
	if got := httpFixture(f, "POST", "/api/v1/items", "{}", cookie, false).Code; got != 403 {
		t.Fatalf("cross-origin write: %d", got)
	}
	body := `{"repo":"outside-org/outside","title":"Test","body":"Test","type":"bug","priority":"low"}`
	if got := httpFixture(f, "POST", "/api/v1/items", body, cookie, true).Code; got != 403 {
		t.Fatalf("allowlist: %d", got)
	}
	body = strings.Replace(body, "outside-org/outside", testRepo, 1)
	if got := httpFixture(f, "POST", "/api/v1/items", body, cookie, true).Code; got != 201 {
		t.Fatalf("create: %d", got)
	}
	if got := httpFixture(f, "POST", "/api/v1/items/octo-org/example/12/move", `{"from":"ready","to":"review"}`, cookie, true).Code; got != 409 {
		t.Fatalf("move conflict: %d", got)
	}
	if got := httpFixture(f, "GET", "/api/v1/items/octo-org/example/12", "", cookie, true).Code; got != 200 {
		t.Fatalf("detail: %d", got)
	}
	if got := httpFixture(f, "GET", "/api/v1/agents", "", cookie, true).Code; got != 200 {
		t.Fatalf("agents: %d", got)
	}
	if got := httpFixture(f, "GET", "/api/v1/projects", "", cookie, true).Code; got != 200 {
		t.Fatalf("projects: %d", got)
	}
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/query" || r.URL.Query().Get("query") == "" {
			t.Error("VictoriaMetrics query not sent")
		}
		data := []any{}
		if strings.HasPrefix(r.URL.Query().Get("query"), "max by(node_role)(up") {
			data = append(data, map[string]any{"metric": map[string]string{"node_role": "bright"}, "value": []any{1234, "1"}})
		}
		reply(w, 200, map[string]any{"status": "success", "data": map[string]any{"result": data}})
	}))
	defer vm.Close()
	f.s.cfg.MetricsURL = vm.URL
	response := httpFixture(f, "GET", "/api/v1/metrics", "", cookie, true)
	if response.Code != 200 || !strings.Contains(response.Body.String(), `"up":true`) || !strings.Contains(response.Body.String(), `"cpu_pct":null`) {
		t.Fatal(response.Body.String())
	}
	f.s.auth.mu.Lock()
	f.s.auth.sessions[cookie.Value] = utcNow().Add(-time.Minute)
	f.s.auth.mu.Unlock()
	if got := httpFixture(f, "GET", "/api/v1/board", "", cookie, true).Code; got != 401 {
		t.Fatalf("expired session: %d", got)
	}
	for i := 0; i < 9; i++ {
		want := 401
		if i == 8 {
			want = 429
		}
		if got := httpFixture(f, "POST", "/api/v1/login", `{"password":"incorrect"}`, nil, true).Code; got != want {
			t.Fatalf("login limit attempt %d: got %d want %d", i, got, want)
		}
	}
}

func TestScopedAppToken(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	g, err := NewGitHub("42", "123", p)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var req struct {
			Repositories []string
			Permissions  map[string]string
		}
		if r.URL.Path != "/app/installations/123/access_tokens" || json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Repositories) != 1 || req.Repositories[0] != "example" ||
			req.Permissions["issues"] != "write" || req.Permissions["checks"] != "read" || req.Permissions["workflows"] != "" || req.Permissions["administration"] != "" {
			t.Error("incorrect installation scope")
		}
		jwt, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		parts := strings.Split(jwt, ".")
		if !ok || len(parts) != 3 {
			t.Error("missing signed JWT")
			w.WriteHeader(401)
			return
		}
		sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
		hash := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		if rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, hash[:], sig) != nil {
			t.Error("JWT verification failed")
		}
		reply(w, 201, installationToken{Value: fakeToken, Expires: utcNow().Add(time.Hour)})
	}))
	defer server.Close()
	g.base, g.client = server.URL, server.Client()
	for range 2 {
		token, err := g.token(context.Background(), testRepo)
		if err != nil || token != fakeToken {
			t.Fatalf("token mint failed: %v", err)
		}
	}
	if calls != 1 {
		t.Fatal("short-lived installation token not cached")
	}
}
