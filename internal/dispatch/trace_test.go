package dispatch

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

func loginCookie(t *testing.T, h http.Handler) *http.Cookie {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "https://factory.example.com/api/v1/login",
		strings.NewReader(`{"password":"test dashboard passphrase"}`))
	req.Host = "factory.example.com"
	req.Header.Set("Origin", "https://factory.example.com")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("login failed: %d %s", w.Code, w.Body.String())
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookie {
			return c
		}
	}
	t.Fatal("missing session cookie")
	return nil
}

func getTrace(h http.Handler, cookie *http.Cookie, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "https://factory.example.com"+path, nil)
	req.Host = "factory.example.com"
	if cookie != nil {
		req.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestRunTraceAuthMismatchAndUnavailable(t *testing.T) {
	f := newFixture(t)
	h := f.s.Handler()
	f.until(t, func() bool { return strings.Contains(f.f.i.Body, "## Acceptance criteria") })
	rec := f.s.state.data.Items[key(testRepo, 12)]
	runID := rec.Runs[0].ID

	// Unauthorized without session cookie.
	w := getTrace(h, nil, fmt.Sprintf("/api/v1/items/%s/12/runs/%s", testRepo, runID))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without session, got %d", w.Code)
	}
	cookie := loginCookie(t, h)

	// 404 when run does not belong to item, invalid run ID, or unknown item.
	for _, bad := range []string{
		fmt.Sprintf("/api/v1/items/%s/12/runs/%s", testRepo, "zzzzzzzzzzzzzzzzzzzzzzzzzz"),
		fmt.Sprintf("/api/v1/items/%s/99/runs/%s", testRepo, runID),
		fmt.Sprintf("/api/v1/items/%s/12/runs/bad..id", testRepo),
		fmt.Sprintf("/api/v1/items/other/repo/12/runs/%s", runID),
	} {
		w := getTrace(h, cookie, bad)
		if w.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for %s, got %d", bad, w.Code)
		}
	}

	// Simulate an old run with no local trace and runner unavailable -> available:false, steps:[]
	oldID := "aaaaaaaaaaaaaaaaaaaaaaaaaa"
	oldTime := utcNow().Add(-35 * 24 * time.Hour)
	f.s.viewMu.Lock()
	d := f.s.details[key(testRepo, 12)]
	d.Runs = append(d.Runs, board.Run{ID: oldID, Role: "lead", State: "succeeded", StartedAt: oldTime, FinishedAt: &oldTime})
	f.s.details[key(testRepo, 12)] = d
	f.s.viewMu.Unlock()

	w = getTrace(h, cookie, fmt.Sprintf("/api/v1/items/%s/12/runs/%s", testRepo, oldID))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for old run, got %d: %s", w.Code, w.Body.String())
	}
	var got RunTraceResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Available || got.Live || len(got.Steps) != 0 {
		t.Fatalf("expected unavailable empty trace for expired run, got %+v", got)
	}
}

func TestRunTraceLiveMergeAndFinalSnapshotSurvivesRunnerDown(t *testing.T) {
	f := newFixture(t)
	h := f.s.Handler()
	cookie := loginCookie(t, h)
	f.worker.hold = true

	var buf bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prevLogger)

	f.until(t, func() bool { return len(f.worker.req) == 1 })
	runID := f.worker.req[0].ID

	// Serve a runner trace with a provider_switch, a tool with explicit exit_code 0, and one without exit_code.
	zero := 0
	runnerPayload := runnerTracePayload{
		Live:      true,
		Available: true,
		Steps: []TraceStep{
			{At: utcNow().Add(-5 * time.Second).Format(time.RFC3339Nano), Kind: "provider_switch", Status: "info", Title: "Troca de provedor", Provider: "openai-codex", Model: "gpt-6.2-sol", Output: "HTTP 429 rate limit"},
			{At: utcNow().Add(-4 * time.Second).Format(time.RFC3339Nano), Kind: "tool", Status: "ok", Title: "Comando no terminal", Tool: "terminal", Command: "echo ok", Output: "ok", ExitCode: &zero},
			{At: utcNow().Add(-3 * time.Second).Format(time.RFC3339Nano), Kind: "tool", Status: "ok", Title: "Leitura de arquivo", Tool: "read_file", Command: "README.md", Output: "hello"},
		},
		Diagnostics: "stderr notice",
	}
	f.s.runner = runner{&http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/runs/"+runID+"/trace" {
			b, _ := json.Marshal(runnerPayload)
			w := httptest.NewRecorder()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(200)
			_, _ = w.Write(b)
			return w.Result(), nil
		}
		return f.runnerServer.Client().Transport.RoundTrip(rewriteToFake(r, f.runnerServer.URL))
	})}}

	// Live GET merges local dispatcher phases with runner steps.
	w := getTrace(h, cookie, fmt.Sprintf("/api/v1/items/%s/12/runs/%s", testRepo, runID))
	if w.Code != http.StatusOK {
		t.Fatalf("live trace returned %d: %s", w.Code, w.Body.String())
	}
	var live RunTraceResponse
	if err := json.Unmarshal(w.Body.Bytes(), &live); err != nil {
		t.Fatal(err)
	}
	if !live.Live || !live.Available {
		t.Fatalf("expected live and available trace, got %+v", live)
	}
	rawJSON := w.Body.String()
	if !strings.Contains(rawJSON, `"exit_code":0`) {
		t.Fatalf("expected explicit exit_code 0 to be present: %s", rawJSON)
	}
	var foundReadWithoutExit, foundSwitch, foundPhase bool
	for i, s := range live.Steps {
		if s.Seq != i+1 {
			t.Fatalf("expected sequential seq %d, got %d", i+1, s.Seq)
		}
		if s.Kind == "provider_switch" && strings.Contains(s.Output, "429") {
			foundSwitch = true
		}
		if s.Kind == "phase" {
			foundPhase = true
		}
		if s.Tool == "read_file" && s.ExitCode == nil {
			foundReadWithoutExit = true
		}
	}
	if !foundSwitch || !foundPhase || !foundReadWithoutExit {
		t.Fatalf("missing expected merged steps: switch=%v phase=%v readNoExit=%v", foundSwitch, foundPhase, foundReadWithoutExit)
	}

	// Finish the run so the dispatcher snapshots the trace to disk.
	runnerPayload.Live = false
	res := f.worker.results[runID]
	res.State = "succeeded"
	f.worker.results[runID] = res
	f.worker.hold = false
	f.until(t, func() bool { return strings.Contains(f.f.i.Body, "## Acceptance criteria") })

	// Now take the runner completely down; trace MUST still be served from dispatcher disk!
	f.s.runner = runner{&http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("runner offline")
	})}}
	w = getTrace(h, cookie, fmt.Sprintf("/api/v1/items/%s/12/runs/%s", testRepo, runID))
	if w.Code != http.StatusOK {
		t.Fatalf("final trace with runner down returned %d: %s", w.Code, w.Body.String())
	}
	var done RunTraceResponse
	if err := json.Unmarshal(w.Body.Bytes(), &done); err != nil {
		t.Fatal(err)
	}
	if done.Live || !done.Available || done.Diagnostics != "stderr notice" {
		t.Fatalf("unexpected persisted final trace: %+v", done)
	}

	// Structured logs must contain transitions and must NOT contain the issue body.
	logText := buf.String()
	for _, want := range []string{"run started", "run phase", "run finished"} {
		if !strings.Contains(logText, want) {
			t.Fatalf("missing structured log %q in:\n%s", want, logText)
		}
	}
	if strings.Contains(logText, "Authorized acceptance request") {
		t.Fatalf("issue body text leaked into logs:\n%s", logText)
	}
}

func TestRunTraceRunnerDownDoesNotDelayRun(t *testing.T) {
	f := newFixture(t)
	// Point trace requests at a hanging transport cancelled by context deadline.
	f.s.runner = runner{&http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/trace") {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		return f.runnerServer.Client().Transport.RoundTrip(rewriteToFake(r, f.runnerServer.URL))
	})}}
	start := time.Now()
	f.until(t, func() bool { return strings.Contains(f.f.i.Body, "## Acceptance criteria") })
	elapsed := time.Since(start)
	if elapsed > 4*time.Second {
		t.Fatalf("trace timeout delayed run too long: %v", elapsed)
	}
}

func TestTraceTruncationAndRetention(t *testing.T) {
	// 1. 500-step limit keeps first 100 and last 400.
	var steps []TraceStep
	for i := range 620 {
		steps = append(steps, TraceStep{
			At:     utcNow().Add(time.Duration(i) * time.Millisecond).Format(time.RFC3339Nano),
			Kind:   "tool",
			Status: "ok",
			Title:  fmt.Sprintf("step-%d", i),
		})
	}
	bounded, truncated := mergeAndBoundTraceSteps(nil, steps, false)
	if !truncated {
		t.Fatal("expected truncated=true")
	}
	if len(bounded) != traceMaxSteps {
		t.Fatalf("expected %d steps, got %d", traceMaxSteps, len(bounded))
	}
	if bounded[0].Title != "step-0" || bounded[99].Title != "step-99" || bounded[100].Title != "step-220" || bounded[499].Title != "step-619" {
		t.Fatalf("wrong head/tail preserved: %s %s %s %s", bounded[0].Title, bounded[99].Title, bounded[100].Title, bounded[499].Title)
	}

	// 2. Per-field command (8 KiB) and output (16 KiB) middle truncation preserves valid UTF-8.
	bigCmd := strings.Repeat("á", traceMaxCommandBytes)
	bigOut := strings.Repeat("b", traceMaxOutputBytes+500)
	fieldBounded, fieldTrunc := mergeAndBoundTraceSteps(nil, []TraceStep{{
		At:      utcNow().Format(time.RFC3339Nano),
		Kind:    "tool",
		Status:  "ok",
		Title:   "big-step",
		Command: bigCmd,
		Output:  bigOut,
	}}, false)
	if !fieldTrunc || len(fieldBounded) != 1 || !fieldBounded[0].Truncated {
		t.Fatalf("expected field truncation, got trunc=%v step=%+v", fieldTrunc, fieldBounded[0])
	}
	if len(fieldBounded[0].Command) > traceMaxCommandBytes || len(fieldBounded[0].Output) > traceMaxOutputBytes {
		t.Fatalf("command/output bounds violated: cmd=%d out=%d", len(fieldBounded[0].Command), len(fieldBounded[0].Output))
	}

	// 3. 2 MiB total run limit trims middle steps even when count <= 500.
	var heavy []TraceStep
	for i := range 200 {
		heavy = append(heavy, TraceStep{
			At:      utcNow().Add(time.Duration(i) * time.Millisecond).Format(time.RFC3339Nano),
			Kind:    "tool",
			Status:  "ok",
			Title:   fmt.Sprintf("heavy-%d", i),
			Command: bigCmd,
			Output:  bigOut,
		})
	}
	heavyBounded, heavyTrunc := mergeAndBoundTraceSteps(nil, heavy, false)
	if !heavyTrunc || encodedStepsSize(heavyBounded) > traceMaxRunBytes {
		t.Fatalf("2 MiB cap failed: trunc=%v bytes=%d", heavyTrunc, encodedStepsSize(heavyBounded))
	}

	// 4. Test 30-day expiry pruning.
	dir := t.TempDir()
	now := time.Now().UTC()
	expired := filepath.Join(dir, "expired.json")
	fresh := filepath.Join(dir, "fresh.json")
	_ = os.WriteFile(expired, []byte("{}"), 0600)
	_ = os.WriteFile(fresh, []byte("{}"), 0600)
	oldTime := now.Add(-31 * 24 * time.Hour)
	_ = os.Chtimes(expired, oldTime, oldTime)
	_ = os.Chtimes(fresh, now, now)
	if removed := pruneTraces(dir, now); removed != 1 {
		t.Fatalf("expected 1 expired file removed, got %d", removed)
	}
	if _, err := os.Stat(expired); !os.IsNotExist(err) {
		t.Fatal("expired file still exists")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("fresh file should remain")
	}
}

func rewriteToFake(r *http.Request, host string) *http.Request {
	c := r.Clone(r.Context())
	c.URL.Scheme = "http"
	c.URL.Host = strings.TrimPrefix(host, "http://")
	return c
}

func TestTracePhaseClosingRestartAndQueueWait(t *testing.T) {
	f := newFixture(t)
	// No wait: "Na fila do despachante" must NOT be invented.
	f.until(t, func() bool { return strings.Contains(f.f.i.Body, "## Acceptance criteria") })
	rec := f.s.state.data.Items[key(testRepo, 12)]
	okRunID := rec.Runs[0].ID
	storedOk := f.s.readStoredTrace(okRunID)
	if storedOk == nil {
		t.Fatal("missing stored trace for succeeded run")
	}
	for _, step := range storedOk.LocalSteps {
		if step.Title == "Na fila do despachante" {
			t.Fatalf("unexpected queue wait phase when run did not wait: %+v", storedOk.LocalSteps)
		}
		if step.Kind == "phase" && step.Status == "running" {
			t.Fatalf("phase left running on disk after succeeded run: %+v", step)
		}
	}
	var closedPrepare bool
	for _, step := range storedOk.LocalSteps {
		if step.Title == "Preparando checkout" && step.Status == "ok" && step.DurationMs != nil {
			closedPrepare = true
		}
	}
	if !closedPrepare {
		t.Fatalf("expected Preparando checkout closed as ok with duration_ms: %+v", storedOk.LocalSteps)
	}

	// Failed run closes its active phase as failed on disk and survives restart, plus lists problems.
	failID := "bbbbbbbbbbbbbbbbbbbbbbbbbb"
	f.s.traceQueuedAt(failID, utcNow().Add(-5*time.Second), utcNow())
	f.s.tracePhase(failID, "running", "Preparando checkout")
	f.s.tracePhase(failID, "running", "Validando resposta")
	f.s.traceFinishLocal(failID, "failed", "A resposta foi rejeitada.", formatRunProblems(&board.Run{Problems: []board.RunProblem{{Field: "acceptance_criteria[0]", Problem: "muito longo"}}}))

	// Restart dispatcher service on same state dir.
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	f.start(t)
	storedFail := f.s.readStoredTrace(failID)
	if storedFail == nil {
		t.Fatal("missing failed trace after restart")
	}
	if storedFail.LocalSteps[0].Title != "Na fila do despachante" || storedFail.LocalSteps[0].Status != "ok" || storedFail.LocalSteps[0].DurationMs == nil {
		t.Fatalf("expected Na fila do despachante as first closed phase, got %+v", storedFail.LocalSteps[0])
	}
	var foundFailedPhase, foundProblems bool
	for _, step := range storedFail.LocalSteps {
		if step.Kind == "phase" && step.Status == "running" {
			t.Fatalf("phase left running on disk after failed run: %+v", step)
		}
		if step.Kind == "phase" && step.Title == "Validando resposta" && step.Status == "failed" && step.DurationMs != nil {
			foundFailedPhase = true
		}
		if step.Kind == "error" && strings.Contains(step.Output, "acceptance_criteria[0]: muito longo") {
			foundProblems = true
		}
	}
	if !foundFailedPhase || !foundProblems {
		t.Fatalf("missing failed phase or problems in error step: %+v", storedFail.LocalSteps)
	}

	// Stopped run closes its active phase as info with duration.
	stopID := "cccccccccccccccccccccccccc"
	f.s.tracePhase(stopID, "running", "Enviado ao Hermes")
	f.s.traceFinishLocal(stopID, "stopped", reasonStopped, "")
	storedStop := f.s.readStoredTrace(stopID)
	if storedStop == nil {
		t.Fatal("missing stopped trace")
	}
	var foundStoppedPhase bool
	for _, step := range storedStop.LocalSteps {
		if step.Kind == "phase" && step.Title == "Enviado ao Hermes" && step.Status == "info" && step.DurationMs != nil {
			foundStoppedPhase = true
		}
	}
	if !foundStoppedPhase {
		t.Fatalf("expected Enviado ao Hermes closed as info with duration_ms: %+v", storedStop.LocalSteps)
	}
}

func TestRunSummaryActivityAndReviewExposure(t *testing.T) {
	// 1. parseRoleOutput counts reviewer findings by severity.
	revRaw := `{"role":"reviewer","approved":false,"summary":"Found issues.","findings":[
		{"file":"a.go","line":1,"severity":"critical","message":"m1","fix":"f1"},
		{"file":"b.go","line":2,"severity":"high","message":"m2","fix":"f2"},
		{"file":"c.go","line":3,"severity":"high","message":"m3","fix":"f3"},
		{"file":"d.go","line":4,"severity":"low","message":"m4","fix":"f4"}
	]}`
	out, probs := parseRoleOutput("reviewer", revRaw)
	if len(probs) != 0 {
		t.Fatalf("unexpected problems: %+v", probs)
	}
	if out.findingCounts["critical"] != 1 || out.findingCounts["high"] != 2 || out.findingCounts["low"] != 1 || out.findingCounts["medium"] != 0 {
		t.Fatalf("unexpected findingCounts: %+v", out.findingCounts)
	}
	outEmpty, probs := parseRoleOutput("reviewer", `{"role":"reviewer","approved":true,"summary":"LGTM","findings":[]}`)
	if len(probs) != 0 || len(outEmpty.findingCounts) != 0 {
		t.Fatalf("expected empty findingCounts for 0 findings, got %+v probs=%+v", outEmpty.findingCounts, probs)
	}

	// 2. sanitizeTraceText redacts secrets before truncation.
	secret := "sk-ant-1234567890abcdef"
	clean := sanitizeTraceText("Summary with "+secret+" and API_KEY=supersecretvalue and https://user:pass@example.com/path", traceMaxOutputBytes)
	if strings.Contains(clean, secret) || strings.Contains(clean, "supersecretvalue") || strings.Contains(clean, ":pass@") {
		t.Fatalf("secret leaked in sanitized summary: %q", clean)
	}
	if !strings.Contains(clean, "[REDACTED]") {
		t.Fatalf("expected redaction marker, got %q", clean)
	}

	// 3. entry() sets Activity for active runs, sanitizes Summary without mutating disk record, and keeps Review.
	f := newFixture(t)
	runIDActive := "dddddddddddddddddddddddddd"
	runIDDone := "eeeeeeeeeeeeeeeeeeeeeeeeee"
	rawSummary := "Done; leaked " + secret
	f.s.tracePhase(runIDActive, "running", "Enviado ao Hermes")
	f.s.tracePhase(runIDDone, "ok", "Publicado no GitHub")
	c := card{
		repo:  "octo-org/example",
		issue: issue{Number: 55, Title: "Test summary", State: "open", User: identity{Login: "owner"}},
		item:  board.Item{Repo: "octo-org/example", Number: 55, Title: "Test summary", Stage: "review"},
	}
	f.s.state.data.Items[key(c.repo, c.issue.Number)] = &record{
		Runs: []board.Run{
			{
				ID:      runIDDone,
				Role:    "reviewer",
				State:   "succeeded",
				Summary: ptr(rawSummary),
				Review:  &board.RunReview{Decision: "changes_requested", Findings: map[string]int{"critical": 1, "low": 2}},
			},
			{
				ID:    runIDActive,
				Role:  "engineer",
				State: "running",
			},
		},
	}
	item, detail := f.s.entry(c)
	if item.Run == nil || item.Run.Activity != "Enviado ao Hermes" {
		t.Fatalf("expected active run activity, got %+v", item.Run)
	}
	if len(detail.Runs) != 2 {
		t.Fatalf("expected 2 runs, got %d", len(detail.Runs))
	}
	if detail.Runs[0].Activity != "" {
		t.Fatalf("finished run should not carry activity, got %q", detail.Runs[0].Activity)
	}
	if detail.Runs[0].Summary == nil || strings.Contains(*detail.Runs[0].Summary, secret) {
		t.Fatalf("expected sanitized summary in view, got %v", detail.Runs[0].Summary)
	}
	if *f.s.state.data.Items[key(c.repo, c.issue.Number)].Runs[0].Summary != rawSummary {
		t.Fatal("entry() must not mutate persisted record summary")
	}
	if detail.Runs[0].Review == nil || detail.Runs[0].Review.Decision != "changes_requested" || detail.Runs[0].Review.Findings["critical"] != 1 {
		t.Fatalf("expected review metadata preserved, got %+v", detail.Runs[0].Review)
	}

	// 4. Old run JSON without activity/review still decodes cleanly.
	var legacy board.Run
	if err := json.Unmarshal([]byte(`{"id":"r1","role":"engineer","state":"succeeded","attempt":1}`), &legacy); err != nil {
		t.Fatalf("legacy run failed to unmarshal: %v", err)
	}
	if legacy.Activity != "" || legacy.Review != nil {
		t.Fatalf("unexpected fields on legacy run: %+v", legacy)
	}
}

func TestProjectListReportsDeployConfigured(t *testing.T) {
	f := newFixture(t)
	h := f.s.Handler()
	cookie := loginCookie(t, h)

	check := func(deployActor string, want bool) {
		t.Helper()
		f.s.cfg.Projects[0].DeployActor = deployActor
		req := httptest.NewRequest(http.MethodGet, "https://factory.example.com/api/v1/projects", nil)
		req.Host = "factory.example.com"
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/projects: %d %s", w.Code, w.Body.String())
		}
		var body struct {
			Projects []struct {
				Repo             string `json:"repo"`
				DeployConfigured bool   `json:"deploy_configured"`
			} `json:"projects"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode projects: %v", err)
		}
		if len(body.Projects) == 0 || body.Projects[0].DeployConfigured != want {
			t.Fatalf("deploy_actor=%q: expected deploy_configured=%v, got %+v", deployActor, want, body.Projects)
		}
	}

	check("deploy[bot]", true)
	check("", false)
}
