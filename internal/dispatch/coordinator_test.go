package dispatch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

const coordinatorTestKey = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

func coordinatorTestHandler(t *testing.T, s *Service) *coordinatorAPI {
	t.Helper()
	h, err := s.CoordinatorHandler(coordinatorTestKey)
	if err != nil {
		t.Fatal(err)
	}
	return h.(*coordinatorAPI)
}
func coordinatorCall(t *testing.T, h http.Handler, method, path string, v any) *httptest.ResponseRecorder {
	t.Helper()
	var b bytes.Buffer
	if v != nil {
		if err := json.NewEncoder(&b).Encode(v); err != nil {
			t.Fatal(err)
		}
	}
	r := httptest.NewRequest(method, path, &b)
	r.Header.Set("Authorization", "Bearer "+coordinatorTestKey)
	if v != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
func coordinatorAction(t *testing.T, h *coordinatorAPI, req coordinatorRequest) coordinatorReply {
	t.Helper()
	h.window = time.Time{}
	w := coordinatorCall(t, h, "POST", "/v1/actions", req)
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	var out coordinatorReply
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}
func TestCoordinatorCreateAndRestartDeduplicate(t *testing.T) {
	f := newFixture(t)
	h := coordinatorTestHandler(t, f.s)
	req := coordinatorRequest{ID: "create-1", Action: "create_item", Repo: testRepo, Title: "Build a feature", Body: "Acceptance criteria", Type: "feature", Priority: "medium"}
	out := coordinatorAction(t, h, req)
	if out.Status != "applied" || out.Number != 99 || !f.f.hasLabel(99, "stage:backlog") {
		t.Fatalf("create: %+v", out)
	}
	if len(f.s.state.data.Items[key(testRepo, 99)].CoordinatorEvents) != 2 {
		t.Fatal("missing creation events")
	}
	f.f.created = nil
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	f.start(t)
	h = coordinatorTestHandler(t, f.s)
	if again := coordinatorAction(t, h, req); again != out || f.f.created != nil {
		t.Fatalf("duplicate: %+v", again)
	}
}
func TestCoordinatorRefineAndLeadSeam(t *testing.T) {
	f := newFixture(t)
	f.f.labelStage("backlog", testOwner)
	f.s.mu.Lock()
	rec := f.s.record(testRepo, 12)
	rec.TokenBase = 10
	rec.AgentChanges = map[string]int{"in-progress": 2}
	rec.AgentChains = map[string][]AgentEntry{"engineer": {{CLI: "claude", Provider: "anthropic"}}}
	rec.Revision = 2
	f.s.agentRuntime = runner{client: &http.Client{}}
	f.s.mu.Unlock()
	h := coordinatorTestHandler(t, f.s)
	req := coordinatorRequest{ID: "refine-1", Action: "refine", Repo: testRepo, Number: 12}
	if out := coordinatorAction(t, h, req); out.Status != "applied" || !f.current("refining") {
		t.Fatalf("refine: %+v", out)
	}
	f.s.mu.Lock()
	if rec.TokenBase != 10 || rec.AgentChanges["in-progress"] != 2 || len(rec.AgentChains["engineer"]) != 1 || rec.Revision != 2 {
		t.Fatalf("refine reset limits: %+v", rec)
	}
	f.s.mu.Unlock()
	called := 0
	h.apply = func(_ context.Context, _ card, _ *record, source, runID, summary string, actions []board.LeadAction) ([]board.LeadAction, error) {
		called++
		if source != "coordinator" || runID != fmt.Sprintf("%x", sha256.Sum256([]byte("message-1"))) || len(actions) != 1 || actions[0].Text != "hello" {
			t.Fatal("wrong action source")
		}
		return actions, nil
	}
	out := coordinatorAction(t, h, coordinatorRequest{ID: "message-1", Action: "message", Repo: testRepo, Number: 12, Part: "engineer", Text: "hello"})
	if out.Status != "applied" || called != 1 {
		t.Fatalf("lead action %+v, calls %d", out, called)
	}
	events := f.s.state.data.Items[key(testRepo, 12)].CoordinatorEvents
	if !strings.Contains(events[len(events)-2].Text, `"part":"engineer"`) || !strings.Contains(events[len(events)-2].Text, `"text":"hello"`) {
		t.Fatalf("request details missing: %+v", events)
	}
}
func TestCoordinatorRejectsRestrictedAndCapsHistory(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"type:security", "stage:backlog"}, testOwner)
	h := coordinatorTestHandler(t, f.s)
	for i := range 30 {
		out := coordinatorAction(t, h, coordinatorRequest{ID: fmt.Sprintf("no-%d", i), Action: "refine", Repo: testRepo, Number: 12})
		if out.Status != "refused" {
			t.Fatalf("restricted: %+v", out)
		}
	}
	events := f.s.state.data.Items[key(testRepo, 12)].CoordinatorEvents
	if len(events) != 2*coordinatorRefusalsPerDay {
		t.Fatalf("events %d", len(events))
	}
	for _, e := range events {
		if !strings.HasPrefix(e.Text, "Hermes:") {
			t.Fatalf("author: %+v", e)
		}
	}
	// Old events may leave the visible history, but the daily refusal cap survives.
	f.s.mu.Lock()
	rec := f.s.record(testRepo, 12)
	rec.CoordinatorEvents = nil
	if err := f.s.save(); err != nil {
		t.Fatal(err)
	}
	f.s.mu.Unlock()
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	f.start(t)
	h = coordinatorTestHandler(t, f.s)
	coordinatorAction(t, h, coordinatorRequest{ID: "after-restart", Action: "refine", Repo: testRepo, Number: 12})
	if got := len(f.s.state.data.Items[key(testRepo, 12)].CoordinatorEvents); got != 0 {
		t.Fatalf("refusal cap reset: %d", got)
	}
}

func TestCoordinatorSensitiveAndBlockedRules(t *testing.T) {
	for _, labels := range [][]string{{"type:bug", "stage:backlog", "sensitive"}, {"type:bug", "stage:backlog", "blocked"}, {"type:security", "stage:backlog"}} {
		t.Run(strings.Join(labels, "+"), func(t *testing.T) {
			f := newFixture(t)
			f.f.labels(labels, testOwner)
			h := coordinatorTestHandler(t, f.s)
			calls := 0
			h.apply = func(_ context.Context, _ card, _ *record, source, _, _ string, actions []board.LeadAction) ([]board.LeadAction, error) {
				calls++
				return actions, nil
			}
			if out := coordinatorAction(t, h, coordinatorRequest{ID: "restricted", Action: "refine", Repo: testRepo, Number: 12}); out.Status != "refused" {
				t.Fatal(out)
			}
			for _, action := range []string{"message", "stop", "ask_owner"} {
				if out := coordinatorAction(t, h, coordinatorRequest{ID: action, Action: action, Repo: testRepo, Number: 12}); out.Status != "applied" {
					t.Fatal(out)
				}
			}
			if calls != 3 {
				t.Fatalf("lead seam calls: %d", calls)
			}
		})
	}
}

func TestCoordinatorWaitingForOwnerOnlyAcceptsSafeActions(t *testing.T) {
	f := newFixture(t)
	f.f.i.Body += specMarker + "## Specification\nDo the work.\n## Acceptance criteria\nPass the checks."
	h := coordinatorTestHandler(t, f.s)
	f.s.mu.Lock()
	f.s.record(testRepo, 12).Readiness = &readinessState{
		State: board.ReadinessReady, Digest: contentVersion(f.f.i), CheckedTitle: f.f.i.Title, CheckedBody: f.f.i.Body, UpdatedAt: utcNow(),
	}
	c, err := f.s.readCard(context.Background(), testRepo, 12)
	if err != nil {
		t.Fatal(err)
	}
	i, _ := f.s.entry(c)
	f.s.mu.Unlock()
	if !i.NeedsOwner || i.Blocked || i.Sensitive {
		t.Fatalf("fixture does not wait only for owner: %+v", i)
	}
	h.apply = func(_ context.Context, _ card, _ *record, source, _, _ string, actions []board.LeadAction) ([]board.LeadAction, error) {
		return actions, nil
	}
	if out := coordinatorAction(t, h, coordinatorRequest{ID: "owner-replan", Action: "replan", Repo: testRepo, Number: 12}); out.Status != "refused" {
		t.Fatal(out)
	}
	if out := coordinatorAction(t, h, coordinatorRequest{ID: "owner-message", Action: "message", Repo: testRepo, Number: 12}); out.Status != "applied" {
		t.Fatal(out)
	}
}

func TestCoordinatorRefusesActionsWhilePullRequestWaitsForOwner(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"type:bug", "stage:pull-request"}, testOwner)
	f.s.mu.Lock()
	f.s.record(testRepo, 12).Pull = 13
	c, err := f.s.readCard(context.Background(), testRepo, 12)
	if err != nil {
		t.Fatal(err)
	}
	i, _ := f.s.entry(c)
	f.s.mu.Unlock()
	if i.NeedsOwner || i.WorkStatus == nil || i.WorkStatus.WaitKind != "owner" {
		t.Fatalf("fixture does not wait for merge: %+v", i)
	}
	h := coordinatorTestHandler(t, f.s)
	h.apply = func(_ context.Context, _ card, _ *record, _, _, _ string, actions []board.LeadAction) ([]board.LeadAction, error) {
		return actions, nil
	}
	if out := coordinatorAction(t, h, coordinatorRequest{ID: "waiting-merge", Action: "replan", Repo: testRepo, Number: 12}); out.Status != "refused" {
		t.Fatal(out)
	}
}

func TestCoordinatorRestrictsDecisionFailures(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"type:bug", "stage:in-progress"}, testOwner)
	f.s.mu.Lock()
	f.s.record(testRepo, 12).Runs = []board.Run{{State: "failed", Error: ptr(reasonNoAgentLeft)}}
	f.s.mu.Unlock()
	h := coordinatorTestHandler(t, f.s)
	h.apply = func(_ context.Context, _ card, _ *record, _, _, _ string, actions []board.LeadAction) ([]board.LeadAction, error) {
		return actions, nil
	}
	if out := coordinatorAction(t, h, coordinatorRequest{ID: "decision", Action: "replan", Repo: testRepo, Number: 12}); out.Status != "refused" {
		t.Fatal(out)
	}
}
func TestCoordinatorLimitsAndValidation(t *testing.T) {
	f := newFixture(t)
	h := coordinatorTestHandler(t, f.s)
	f.s.state.data.Coordinator = &coordinatorState{Day: utcNow().Format(time.DateOnly), Created: 20, Actions: 0, Results: map[string]coordinatorResult{}}
	if r := coordinatorAction(t, h, coordinatorRequest{ID: "limited-create", Action: "create_item", Repo: testRepo, Title: "New", Type: "feature", Priority: "medium"}); r.Status != "refused" || !strings.Contains(r.Reason, "Limite") {
		t.Fatal(r)
	}
	f.s.state.data.Coordinator.Actions = 200
	if r := coordinatorAction(t, h, coordinatorRequest{ID: "limited-action", Action: "message"}); r.Status != "refused" {
		t.Fatal(r)
	}
	for _, body := range []string{`{"id":"x","action":"message","owner":true}`, `{"id":"x","action":"message"} {}`, strings.Repeat("a", 33<<10)} {
		h.window = time.Time{}
		r := httptest.NewRequest("POST", "/v1/actions", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+coordinatorTestKey)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 400 {
			t.Fatalf("strict JSON: %d", w.Code)
		}
	}
}

// A retry really releases an item stopped by a failure of the server or of a provider, and only that.
func TestCoordinatorRetryOnlyReleasesFailures(t *testing.T) {
	for name, test := range map[string]struct {
		labels []string
		reason string
		want   string
	}{
		"infrastructure": {[]string{"type:bug", "stage:in-progress", "blocked"}, reasonFactory, "applied"},
		"decision":       {[]string{"type:bug", "stage:in-progress", "blocked"}, reasonNoAgentLeft, "refused"},
		"revisions":      {[]string{"type:bug", "stage:in-progress", "blocked"}, reasonRevisions, "refused"},
		"sensitive":      {[]string{"type:bug", "stage:in-progress", "blocked", "sensitive"}, reasonFactory, "refused"},
		"owner's block":  {[]string{"type:bug", "stage:in-progress", "blocked"}, "", "refused"},
		"not stopped":    {[]string{"type:bug", "stage:in-progress"}, "", "refused"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.f.labels(test.labels, testOwner)
			f.s.mu.Lock()
			rec := f.s.record(testRepo, 12)
			rec.BlockedReason = test.reason
			rec.Runs = []board.Run{{ID: "old", State: "failed", Error: ptr(test.reason), InputTokens: 50}}
			rec.TokenBase = 10
			rec.AgentChanges = map[string]int{"in-progress": 2}
			f.s.mu.Unlock()
			h := coordinatorTestHandler(t, f.s)
			out := coordinatorAction(t, h, coordinatorRequest{ID: "retry", Action: "retry", Repo: testRepo, Number: 12})
			if out.Status != test.want {
				t.Fatalf("got %+v", out)
			}
			if want := slices.Contains(test.labels, "blocked") && test.want != "applied"; f.f.hasLabel(12, "blocked") != want {
				t.Fatalf("blocked label: want %v", want)
			}
			if rec.TokenBase != 10 || rec.AgentChanges["in-progress"] != 2 {
				t.Fatalf("retry reset limits: %+v", rec)
			}
		})
	}
}

// Reads and requests above the daily limit leave no trace, so a loop cannot push real actions out of the history.
func TestCoordinatorLoopsDoNotFillTheState(t *testing.T) {
	f := newFixture(t)
	h := coordinatorTestHandler(t, f.s)
	for range 5 {
		coordinatorCall(t, h, "GET", "/v1/items/"+testRepo+"/12", nil)
	}
	old := utcNow().Add(-8 * 24 * time.Hour)
	f.s.state.data.Coordinator = &coordinatorState{Day: "2020-01-01", Actions: 200, Results: map[string]coordinatorResult{"old": {At: old}}}
	coordinatorAction(t, h, coordinatorRequest{ID: "first", Action: "unknown", Repo: testRepo, Number: 12})
	st := f.s.state.data.Coordinator
	if _, kept := st.Results["old"]; kept || st.Actions != 1 {
		t.Fatalf("new day: %+v", st)
	}
	st.Actions = coordinatorActionsPerDay
	for i := range 5 {
		coordinatorAction(t, h, coordinatorRequest{ID: fmt.Sprintf("over-%d", i), Action: "refine", Repo: testRepo, Number: 12})
	}
	if events := f.s.state.data.Items[key(testRepo, 12)].CoordinatorEvents; len(st.Results) != 1 || len(events) != 2 {
		t.Fatalf("results %d, events %d", len(st.Results), len(events))
	}
}

func TestCoordinatorRefusesWhileItemIsClosing(t *testing.T) {
	f := newFixture(t)
	f.f.labelStage("backlog", testOwner)
	f.s.mu.Lock()
	f.s.record(testRepo, 12).Closing = &itemClosing{Outcome: "cancelled", RequestedAt: utcNow()}
	f.s.mu.Unlock()
	h := coordinatorTestHandler(t, f.s)
	if out := coordinatorAction(t, h, coordinatorRequest{ID: "closing", Action: "refine", Repo: testRepo, Number: 12}); out.Status != "refused" || f.current("refining") {
		t.Fatalf("closing item: %+v", out)
	}
}
func TestCoordinatorReadAndAuth(t *testing.T) {
	f := newFixture(t)
	h := coordinatorTestHandler(t, f.s)
	f.s.mu.Lock()
	c, err := f.s.readCard(context.Background(), testRepo, 12)
	if err != nil {
		t.Fatal(err)
	}
	f.s.publishItem(c)
	f.s.mu.Unlock()
	for _, path := range []string{"/v1/board", "/v1/items/" + testRepo + "/12", "/v1/capacity"} {
		w := coordinatorCall(t, h, "GET", path, nil)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	for _, path := range []string{"/v1/command", "/api/v1/board", "/v1/items/other/project/12", "/v1/board?x=1"} {
		w := coordinatorCall(t, h, "GET", path, nil)
		if w.Code != 404 {
			t.Fatalf("%s: %d", path, w.Code)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/board", nil))
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
}

func TestCoordinatorCapacityReportsUnavailableRunner(t *testing.T) {
	f := newFixture(t)
	h := coordinatorTestHandler(t, f.s)
	f.runnerServer.Close()
	w := coordinatorCall(t, h, "GET", "/v1/capacity", nil)
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	var payload struct {
		CLIs []struct {
			CLI   string `json:"cli"`
			Ready bool   `json:"ready"`
			Why   string `json:"why"`
			Runs  int    `json:"runs"`
		} `json:"clis"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.CLIs) != len(runtimeCLIs)+1 {
		t.Fatalf("missing CLIs: %+v", payload.CLIs)
	}
	for _, c := range payload.CLIs {
		if c.CLI == cliHermes && (c.Ready || c.Why == "" || c.Runs != 0) {
			t.Fatalf("unavailable runner: %+v", c)
		}
	}
}
