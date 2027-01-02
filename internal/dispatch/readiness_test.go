package dispatch

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

func leadRequests(f *fixture) []runRequest {
	var out []runRequest
	for _, r := range f.worker.req {
		if r.Role == "lead" {
			out = append(out, r)
		}
	}
	return out
}

func engineerRequests(f *fixture) []runRequest {
	var out []runRequest
	for _, r := range f.worker.req {
		if r.Role == "engineer" {
			out = append(out, r)
		}
	}
	return out
}

func detailOf(f *fixture) board.Detail {
	f.s.viewMu.RLock()
	defer f.s.viewMu.RUnlock()
	return f.s.details[key(testRepo, 12)]
}

func leadJSONWithReadiness(t *testing.T, specPath, specMD *string, check map[string]any, legacyQuestions []string) string {
	t.Helper()
	if legacyQuestions == nil {
		legacyQuestions = []string{}
	}
	m := map[string]any{
		"role":                "architect-lead",
		"summary":             "Checked task readiness.",
		"spec_path":           specPath,
		"spec_markdown":       specMD,
		"acceptance_criteria": []string{"Given input, when processed, then expected output (sandbox)."},
		"owner_questions":     legacyQuestions,
		"readiness":           check,
		"sensitive":           false,
		"sensitive_reasons":   []string{},
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func readyCheckMap(checked ...string) map[string]any {
	if len(checked) == 0 {
		checked = []string{"AGENTS.md", "github_read: issues"}
	}
	return map[string]any{
		"goal":            "ok",
		"criteria":        "ok",
		"verification":    "ok",
		"access_and_data": "ok",
		"dependencies":    "ok",
		"risks":           "ok",
		"size":            "ok",
		"checked":         checked,
		"questions":       []map[string]any{},
	}
}

func questionCheckMap(questions ...map[string]any) map[string]any {
	m := readyCheckMap("AGENTS.md", "github_read: pull requests")
	for _, q := range questions {
		if topic, ok := q["topic"].(string); ok && topic != "other" {
			m[topic] = "missing"
		}
	}
	m["questions"] = questions
	return m
}

func TestReadinessBugAlwaysRunsLeadAndAutoMovesToReady(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"type:bug", "stage:refining"}, testOwner)
	shortBug := leadJSONWithReadiness(t, nil, nil, readyCheckMap("README.md", "github_read: issues"), nil)
	f.worker.serveOverride = func(req runRequest) result {
		if req.Role == "lead" {
			if !strings.Contains(req.Prompt, "not a feature") || !strings.Contains(req.Prompt, "readiness.checked") {
				t.Errorf("lead prompt missing short-form readiness instructions: %s", req.Prompt)
			}
			return result{State: "succeeded", Provider: "anthropic", Model: "fixture", UsageKnown: true, Input: 100, Output: 50, Summary: shortBug}
		}
		return result{State: "succeeded", Provider: "openai-codex", Model: "fixture", UsageKnown: true, Input: 100, Output: 50, Summary: engineerOutput}
	}
	f.until(t, func() bool {
		return f.current("ready") || f.current("in-progress") || f.current("review")
	})
	if len(leadRequests(f)) != 1 {
		t.Fatalf("expected Lead to run for bug in Refinamento, got %d", len(leadRequests(f)))
	}
	r := f.record12()
	if r.Readiness == nil || r.Readiness.State != board.ReadinessReady || r.Readiness.Rounds != 0 {
		t.Fatalf("unexpected readiness state: %+v", r.Readiness)
	}
	d := detailOf(f)
	if d.Item.Readiness == nil || d.Item.Readiness.State != board.ReadinessReady || d.Item.Readiness.OpenQuestions != 0 {
		t.Fatalf("unexpected board.Item readiness summary: %+v", d.Item.Readiness)
	}
	if d.Readiness == nil || len(d.Readiness.Check.Checked) != 2 {
		t.Fatalf("unexpected board.Detail readiness: %+v", d.Readiness)
	}
}

func TestReadinessGateBlocksMovesAndGitHubReadyLabel(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"type:bug", "stage:ready"}, testOwner)
	f.worker.serveOverride = func(req runRequest) result {
		if req.Role == "lead" {
			return result{
				State: "succeeded", Provider: "anthropic", Model: "fixture", UsageKnown: true, Input: 100, Output: 50,
				Summary: leadJSONWithReadiness(t, nil, nil, questionCheckMap(map[string]any{
					"id": "goal-1", "topic": "goal", "question": "Qual resultado esperado?", "options": []string{"Erro 400", "Erro 404"},
				}), nil),
			}
		}
		t.Errorf("engineer must not run before readiness passes")
		return result{State: "failed"}
	}
	f.until(t, func() bool {
		r := f.record12()
		return f.current("refining") && r != nil && r.Readiness != nil && r.Readiness.State == board.ReadinessQuestions
	})
	if len(engineerRequests(f)) != 0 {
		t.Fatalf("engineer ran before readiness check passed")
	}
	if strings.Contains(f.f.i.Body, "## Questions for the owner") {
		t.Fatalf("questions must be stored as state, not written in issue body: %s", f.f.i.Body)
	}
	d := detailOf(f)
	if slices.Contains(d.Item.AllowedMoves, "ready") {
		t.Fatalf("moves() must not offer ready while questions are open: %v", d.Item.AllowedMoves)
	}
	if d.Item.Readiness == nil || d.Item.Readiness.State != board.ReadinessQuestions || d.Item.Readiness.OpenQuestions != 1 {
		t.Fatalf("card readiness summary mismatch: %+v", d.Item.Readiness)
	}
	if d.Item.Problem == nil || !strings.Contains(d.Item.Problem.Reason, "objetivo") {
		t.Fatalf("card problem should name missing topic, got %+v", d.Item.Problem)
	}
	if d.Item.Blocked {
		t.Fatalf("readiness questions should not block with approval needed")
	}
	// HTTP move to ready must be refused.
	cookie := loginFixture(t, f)
	resp := httpFixture(f, "POST", "/api/v1/items/"+testRepo+"/12/move",
		`{"from":"refining","to":"ready","content_version":"`+contentVersion(f.f.i)+`"}`, cookie, true)
	if resp.Code != http.StatusConflict {
		t.Fatalf("expected 409 refusing move to ready, got %d: %s", resp.Code, resp.Body.String())
	}
}

func TestReadinessAnswersFlowAndTwoRoundCap(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"type:bug", "stage:refining"}, testOwner)
	cookie := loginFixture(t, f)
	leadCalls := 0
	f.worker.serveOverride = func(req runRequest) result {
		if req.Role != "lead" {
			return result{State: "succeeded", Provider: "openai-codex", Model: "fixture", UsageKnown: true, Input: 100, Output: 50, Summary: engineerOutput}
		}
		leadCalls++
		switch leadCalls {
		case 1:
			return result{State: "succeeded", Provider: "anthropic", Model: "fixture", UsageKnown: true, Input: 100, Output: 50,
				Summary: leadJSONWithReadiness(t, nil, nil, questionCheckMap(
					map[string]any{"id": "q-goal", "topic": "goal", "question": "What should happen?"},
					map[string]any{"id": "q-data", "topic": "access_and_data", "question": "Need sample fixture?"},
				), nil)}
		case 2:
			if !strings.Contains(req.Prompt, "Retornar 422") || !strings.Contains(req.Prompt, "Não se aplica") {
				t.Errorf("second Lead run missing owner answers: %s", req.Prompt)
			}
			return result{State: "succeeded", Provider: "anthropic", Model: "fixture", UsageKnown: true, Input: 100, Output: 50,
				Summary: leadJSONWithReadiness(t, nil, nil, questionCheckMap(
					map[string]any{"id": "q-risks", "topic": "risks", "question": "Accept breaking change?"},
				), nil)}
		default:
			if !strings.Contains(req.Prompt, "FINAL ROUND") {
				t.Errorf("third Lead run must instruct FINAL ROUND: %s", req.Prompt)
			}
			// Third run tries to return a question: automatic correction prevents loop.
			if leadCalls == 3 {
				return result{State: "succeeded", Provider: "anthropic", Model: "fixture", UsageKnown: true, Input: 100, Output: 50,
					Summary: leadJSONWithReadiness(t, nil, nil, questionCheckMap(
						map[string]any{"id": "q-still", "topic": "risks", "question": "Still unsure"},
					), nil)}
			}
			spec := "specs/bug-risks.md"
			md := "# Risks\nMissing breaking-change decision listed as risk."
			return result{State: "succeeded", Provider: "anthropic", Model: "fixture", UsageKnown: true, Input: 100, Output: 50,
				Summary: leadJSONWithReadiness(t, &spec, &md, readyCheckMap("AGENTS.md"), nil)}
		}
	}
	f.until(t, func() bool {
		r := f.record12()
		return r != nil && r.Readiness != nil && r.Readiness.State == board.ReadinessQuestions
	})

	// Partial answer must fail with 400.
	cv := contentVersion(f.f.i)
	bad := httpFixture(f, "POST", "/api/v1/items/"+testRepo+"/12/readiness/answers",
		`{"content_version":"`+cv+`","answers":[{"id":"q-goal","answer":"Retornar 422"}]}`, cookie, true)
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for partial round answers, got %d: %s", bad.Code, bad.Body.String())
	}
	// Stale content_version must fail with 409.
	stale := httpFixture(f, "POST", "/api/v1/items/"+testRepo+"/12/readiness/answers",
		`{"content_version":"stale","answers":[{"id":"q-goal","answer":"Retornar 422"},{"id":"q-data","answer":"Não se aplica"}]}`, cookie, true)
	if stale.Code != http.StatusConflict {
		t.Fatalf("expected 409 for stale content_version, got %d: %s", stale.Code, stale.Body.String())
	}
	// Answering round 1 together succeeds (including "Não se aplica").
	ok1 := httpFixture(f, "POST", "/api/v1/items/"+testRepo+"/12/readiness/answers",
		`{"content_version":"`+cv+`","answers":[{"id":"q-goal","answer":"Retornar 422"},{"id":"q-data","answer":"Não se aplica"}]}`, cookie, true)
	if ok1.Code != http.StatusOK {
		t.Fatalf("expected 200 answering round 1, got %d: %s", ok1.Code, ok1.Body.String())
	}

	// Round 2 questions.
	f.until(t, func() bool {
		r := f.record12()
		return r.Readiness != nil && r.Readiness.Rounds == 2 && r.Readiness.State == board.ReadinessQuestions
	})
	ok2 := httpFixture(f, "POST", "/api/v1/items/"+testRepo+"/12/readiness/answers",
		`{"content_version":"`+cv+`","answers":[{"id":"q-risks","answer":"Sim, aceitar"}]}`, cookie, true)
	if ok2.Code != http.StatusOK {
		t.Fatalf("expected 200 answering round 2, got %d: %s", ok2.Code, ok2.Body.String())
	}

	// Round 3 forces spec with answers included and waits for owner approval even for a bug!
	f.until(t, func() bool { r := f.record12(); return r.Readiness != nil && r.Readiness.State == board.ReadinessReady })
	// Next tick reads the patched issue body so detail reflects approve_spec.
	f.s.Tick(context.Background())
	if !f.current("refining") {
		t.Fatalf("bug that hit 2-round question cap must wait for owner approval in refining, got labels=%v", f.f.i.Labels)
	}
	if !strings.Contains(f.f.i.Body, "Retornar 422") || !strings.Contains(f.f.i.Body, "Não se aplica") {
		t.Fatalf("owner answers must become part of specification: %s", f.f.i.Body)
	}
	d := detailOf(f)
	if d.Item.OwnerAction == nil || *d.Item.OwnerAction != "approve_spec" {
		t.Fatalf("expected approve_spec for forced bug spec, got %+v", d.Item.OwnerAction)
	}
}

func TestReadinessTextChangeInvalidatesAndPassesDiff(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"type:feature", "stage:refining"}, testOwner)
	spec := "specs/feat.md"
	md := "# Feature\nInitial plan."
	leadCalls := 0
	var secondPrompt string
	f.worker.serveOverride = func(req runRequest) result {
		leadCalls++
		if leadCalls == 2 {
			secondPrompt = req.Prompt
		}
		return result{State: "succeeded", Provider: "anthropic", Model: "fixture", UsageKnown: true, Input: 100, Output: 50,
			Summary: leadJSONWithReadiness(t, &spec, &md, readyCheckMap("AGENTS.md"), nil)}
	}
	f.until(t, func() bool {
		r := f.record12()
		return r != nil && r.Readiness != nil && r.Readiness.State == board.ReadinessReady
	})

	// Owner edits issue body after readiness check.
	f.f.i.Body = "Original description\nNew export requirement added."
	f.f.edit = ptr(utcNow().Add(time.Second))
	f.f.editor = &gqlActor{Type: "User", Login: testOwner}
	f.until(t, func() bool { return leadCalls == 2 })
	if !strings.Contains(secondPrompt, "New export requirement added.") || !strings.Contains(secondPrompt, "Only ask about what changed") {
		t.Fatalf("second Lead run did not receive diff summary: %s", secondPrompt)
	}
}

func TestReadinessLegacyExemptAndReCheck(t *testing.T) {
	// Legacy with recorded approval stays ready.
	f1 := newFixture(t)
	f1.f.labels([]string{"type:bug", "stage:ready"}, testOwner)
	f1.s.mu.Lock()
	r1 := f1.s.record(testRepo, 12)
	r1.ReadyDigest = contentVersion(f1.f.i)
	f1.s.mu.Unlock()
	if !readinessPassed(card{repo: testRepo, issue: f1.f.i}, r1) {
		t.Fatal("legacy approved task must be exempt")
	}

	// Legacy with Engineer already started stays ready.
	f2 := newFixture(t)
	f2.f.labels([]string{"type:bug", "stage:in-progress"}, testOwner)
	f2.s.mu.Lock()
	r2 := f2.s.record(testRepo, 12)
	r2.Runs = []board.Run{{ID: "run-1", Role: "engineer", State: "succeeded"}}
	f2.s.mu.Unlock()
	if !readinessPassed(card{repo: testRepo, issue: f2.f.i}, r2) {
		t.Fatal("legacy task with started engineer must be exempt")
	}

	// Legacy task in refining with LeadDone=true but NO approval and NO engineer MUST go through readiness check!
	f3 := newFixture(t)
	f3.f.labels([]string{"type:bug", "stage:refining"}, testOwner)
	f3.s.mu.Lock()
	r3 := f3.s.record(testRepo, 12)
	r3.LeadDone = true
	f3.s.mu.Unlock()
	if !f3.s.leadShouldRun(card{repo: testRepo, issue: f3.f.i, item: board.Item{Stage: "refining"}}, r3, contentVersion(f3.f.i)) {
		t.Fatal("unapproved legacy task without engineer must run readiness check")
	}
}

func TestReadinessLeadUnavailableWaitsInRefining(t *testing.T) {
	f := newAgentFixture(t)
	f.f.labels([]string{"type:bug", "stage:refining"}, testOwner)
	f.choose(t, "lead",
		AgentEntry{CLI: cliClaude, Provider: "anthropic", Model: "claude-sonnet-5-6"},
		AgentEntry{CLI: cliCodex, Provider: "openai", Model: "gpt-6.2-sol"},
	)
	f.agents.set(cliClaude, func(c *cliStatus) { c.Available = false })
	f.agents.set(cliCodex, func(c *cliStatus) { c.Available = false })
	f.ticks(2)
	if !f.current("refining") {
		t.Fatalf("task must stay in refining when Lead is unavailable, got %v", f.f.i.Labels)
	}
	r := f.record12()
	if r.Readiness == nil || r.Readiness.State != board.ReadinessChecking {
		t.Fatalf("expected checking state while Lead unavailable, got %+v", r.Readiness)
	}
	if r.Readiness.WaitReason != reasonReadinessLeadUnavailable {
		t.Fatalf("expected unavailable wait reason, got %q", r.Readiness.WaitReason)
	}
	d := f.detail(t)
	if d.Item.Problem == nil || d.Item.Problem.ReasonID != "readiness_lead_unavailable" {
		t.Fatalf("expected readiness_lead_unavailable problem on card, got %+v", d.Item.Problem)
	}
	if slices.Contains(d.Item.AllowedMoves, "ready") {
		t.Fatalf("must not allow move to ready while Lead is unavailable: %v", d.Item.AllowedMoves)
	}
}

func TestReadinessGateCrashRecovery(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"type:bug", "stage:ready"}, testOwner)
	previous := crashPoint
	t.Cleanup(func() { crashPoint = previous })
	fired := false
	crashPoint = func(name string) {
		if name == "readiness-gate-saved" && !fired {
			fired = true
			panic("simulated crash")
		}
	}
	func() {
		defer func() { _ = recover() }()
		f.s.Tick(context.Background())
	}()
	if !fired {
		t.Fatal("crashPoint did not fire")
	}
	crashPoint = previous
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	f.start(t)
	f.until(t, func() bool { return f.current("refining") && len(leadRequests(f)) == 1 })
	events, err := f.s.state.db.History(context.Background(), key(testRepo, 12), 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range events {
		if e.Kind == "readiness_gate" && e.From == "ready" && e.To == "refining" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected readiness_gate history event, got %+v", events)
	}
}

func TestTaskMetricsCountsMissingInfoStopsAndReadinessRounds(t *testing.T) {
	f := board.TaskFacts{
		ReadinessRounds: 2,
		Runs: []board.Run{
			{ID: "e1", Role: "engineer", State: "failed", ProblemType: ProblemDecision, ProblemReasonID: "engineer_blocked", BlockedReason: "Missing API URL"},
			{ID: "e2", Role: "engineer", State: "failed", ProblemType: ProblemDecision, ProblemReasonID: "human_input"},
			{ID: "e3", Role: "engineer", State: "failed", ProblemType: ProblemDecision, ProblemReasonID: "task_tokens"},
			{ID: "l1", Role: "lead", State: "failed", ProblemType: ProblemDecision, ProblemReasonID: "approval"},
			{ID: "e4", Role: "engineer", State: "succeeded"},
		},
	}
	m := taskMetrics(f, time.Now().UTC())
	if m.MissingInfoStops != 2 || m.ReadinessRounds != 2 {
		t.Fatalf("expected MissingInfoStops=2 and ReadinessRounds=2, got %d and %d", m.MissingInfoStops, m.ReadinessRounds)
	}
}
