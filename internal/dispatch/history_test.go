package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
	"github.com/daviholandas/riseon.aitown/internal/store"
)

func historyOf(t *testing.T, s *Service, task string) []store.Event {
	t.Helper()
	events, err := s.state.db.History(context.Background(), task, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func versionsOf(t *testing.T, s *Service, task string) []store.Version {
	t.Helper()
	versions, err := s.state.db.Versions(context.Background(), task, 50)
	if err != nil {
		t.Fatal(err)
	}
	return versions
}

func findEvent(events []store.Event, kind string) (store.Event, bool) {
	for _, e := range events {
		if e.Kind == kind {
			return e, true
		}
	}
	return store.Event{}, false
}

func TestHistoryOriginsAndTaskActions(t *testing.T) {
	f := newAgentFixture(t)
	f.f.labelStage("backlog", "owner")

	// Dashboard origin: create item with division.
	res := httpFixture(f.fixture, "POST", "/api/v1/items",
		`{"repo":"octo-org/example","title":"Nova task","body":"Detalhes","type":"feature","priority":"medium","division":{"mode":"lead"}}`,
		f.cookie, true)
	if res.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", res.Code, res.Body.String())
	}
	var created board.Item
	if err := json.Unmarshal(res.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	k := key(created.Repo, created.Number)
	events := historyOf(t, f.s, k)
	ev, ok := findEvent(events, "created")
	if !ok || ev.Actor != actorOwner || ev.Source != sourceDashboard || ev.To != "backlog" {
		t.Fatalf("created event = %+v (found=%v)", ev, ok)
	}
	ev, ok = findEvent(events, "division_chosen")
	if !ok || ev.Actor != actorOwner || ev.Source != sourceDashboard {
		t.Fatalf("division_chosen event = %+v (found=%v)", ev, ok)
	}

	// Update division via dashboard.
	res = apiRaw(f, "PUT", fmt.Sprintf("/api/v1/items/%s/%d/division", created.Repo, created.Number), `{"mode":"single"}`)
	if res.Code != http.StatusOK {
		t.Fatalf("putDivision = %d %s", res.Code, res.Body.String())
	}
	events = historyOf(t, f.s, k)
	if events[0].Kind != "division_chosen" || events[0].Actor != actorOwner || events[0].Source != sourceDashboard {
		t.Fatalf("latest event after putDivision = %+v", events[0])
	}

	// Move from backlog to refining via dashboard.
	res = apiRaw(f, "POST", fmt.Sprintf("/api/v1/items/%s/%d/move", created.Repo, created.Number),
		`{"from":"backlog","to":"refining"}`)
	if res.Code != http.StatusOK {
		t.Fatalf("move = %d %s", res.Code, res.Body.String())
	}
	ev, ok = findEvent(historyOf(t, f.s, k), "moved")
	if !ok || ev.Actor != actorOwner || ev.Source != sourceDashboard || ev.From != "backlog" || ev.To != "refining" {
		t.Fatalf("moved event = %+v (found=%v)", ev, ok)
	}

	// Message sent via dashboard must record kind and target, never the text.
	const secretNote = "texto-privado-nao-deve-ir-ao-historico"
	res = apiRaw(f, "POST", fmt.Sprintf("/api/v1/items/%s/%d/messages", created.Repo, created.Number),
		fmt.Sprintf(`{"id":"msg-hist-1","to":"lead","mode":"guide","text":%q}`, secretNote))
	if res.Code != http.StatusAccepted {
		t.Fatalf("postMessage = %d %s", res.Code, res.Body.String())
	}
	ev, ok = findEvent(historyOf(t, f.s, k), "message_sent")
	if !ok || ev.Actor != actorOwner || ev.Source != sourceDashboard {
		t.Fatalf("message_sent event = %+v (found=%v)", ev, ok)
	}
	if strings.Contains(string(ev.Detail), secretNote) || !strings.Contains(string(ev.Detail), `"kind":"guide"`) || !strings.Contains(string(ev.Detail), `"to":"lead"`) {
		t.Fatalf("message_sent detail = %s", ev.Detail)
	}
}

func TestHistoryTelegramAndCoordinatorOrigins(t *testing.T) {
	f := newFixture(t)
	f.s.cfg.NotifyURL = "http://notify.local/notify/send"
	f.s.cfg.NotifyKey = strings.Repeat("a", 64)
	tgSecret := strings.Repeat("b", 64)
	tgHandler, err := f.s.TelegramHandler(123, tgSecret)
	if err != nil {
		t.Fatal(err)
	}
	coordSecret := strings.Repeat("c", 64)
	coordHandler, err := f.s.CoordinatorHandler(coordSecret)
	if err != nil {
		t.Fatal(err)
	}

	// Telegram command origin: /mover triggers backlog -> refining.
	f.f.labelStage("backlog", "owner")
	f.f.i.Labels = []label{{"stage:backlog"}, {"type:bug"}, {"priority:medium"}}
	f.f.appendEvent(12, timelineEntry{Event: "labeled", Actor: &identity{"owner"}, Label: label{"type:bug"}, Created: utcNow()})
	tgCall := func(cmd, args string, update int64) telegramReply {
		body, _ := json.Marshal(telegramRequest{Owner: 123, Update: update, Command: cmd, Args: args})
		req := httptest.NewRequest("POST", "/v1/command", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tgSecret)
		w := httptest.NewRecorder()
		tgHandler.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("telegram %s = %d %s", cmd, w.Code, w.Body.String())
		}
		var out telegramReply
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	prep := tgCall("mover", "octo-org/example 12 refinamento", 1)
	if len(prep.Rows) == 0 || len(prep.Rows[0]) == 0 || prep.Rows[0][0].Token == "" {
		t.Fatalf("expected confirm button: %+v", prep)
	}
	tgCall("token", prep.Rows[0][0].Token, 2)
	k := key("octo-org/example", 12)
	ev, ok := findEvent(historyOf(t, f.s, k), "moved")
	if !ok || ev.Actor != actorOwner || ev.Source != sourceTelegram || ev.From != "backlog" || ev.To != "refining" {
		t.Fatalf("telegram moved event = %+v (found=%v)", ev, ok)
	}

	// Coordinator origin: actor "lead", source "telegram".
	coordBody, _ := json.Marshal(coordinatorRequest{
		ID:       "coord-create-1",
		Action:   "create_item",
		Repo:     "octo-org/example",
		Title:    "Task do coordenador",
		Body:     "Corpo",
		Type:     "bug",
		Priority: "low",
	})
	req := httptest.NewRequest("POST", "/v1/actions", strings.NewReader(string(coordBody)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+coordSecret)
	w := httptest.NewRecorder()
	coordHandler.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("coordinator = %d %s", w.Code, w.Body.String())
	}
	var cReply coordinatorReply
	if err := json.Unmarshal(w.Body.Bytes(), &cReply); err != nil {
		t.Fatal(err)
	}
	if cReply.Status != "applied" {
		t.Fatalf("coordinator reply = %+v", cReply)
	}
	ck := key(cReply.Repo, cReply.Number)
	ev, ok = findEvent(historyOf(t, f.s, ck), "created")
	if !ok || ev.Actor != actorLead || ev.Source != sourceTelegram {
		t.Fatalf("coordinator created event = %+v (found=%v)", ev, ok)
	}
}

func TestHistoryApprovalVersionsAndMove(t *testing.T) {
	f := newFixture(t)
	cookie := loginFixture(t, f)
	specBody := "Descrição" + specMarker + "## Specification\nSpec\n\n## Acceptance criteria\n- ok\n"
	f.f.i.Body = specBody
	f.f.i.Labels = []label{{"stage:refining"}, {"type:feature"}, {"priority:medium"}}
	f.f.timeline = []timelineEntry{
		{ID: 1, Event: "labeled", Actor: &identity{"owner"}, Label: label{"stage:refining"}, Created: utcNow()},
		{ID: 2, Event: "labeled", Actor: &identity{"owner"}, Label: label{"type:feature"}, Created: utcNow()},
	}
	cv := contentVersion(f.f.i)
	f.s.mu.Lock()
	f.s.record(testRepo, 12).Readiness = &readinessState{
		State:     board.ReadinessReady,
		Digest:    cv,
		UpdatedAt: utcNow(),
	}
	if err := f.s.save(); err != nil {
		f.s.mu.Unlock()
		t.Fatal(err)
	}
	f.s.mu.Unlock()
	res := httpFixture(f, "POST", "/api/v1/items/octo-org/example/12/move",
		fmt.Sprintf(`{"from":"refining","to":"ready","content_version":%q}`, cv),
		cookie, true)
	if res.Code != http.StatusOK {
		t.Fatalf("approve = %d %s", res.Code, res.Body.String())
	}
	k := key("octo-org/example", 12)
	events := historyOf(t, f.s, k)
	approved, ok := findEvent(events, "approved")
	if !ok || approved.Actor != actorOwner || approved.Source != sourceDashboard || !strings.Contains(string(approved.Detail), cv) {
		t.Fatalf("approved event = %+v (found=%v)", approved, ok)
	}
	moved, ok := findEvent(events, "moved")
	if !ok || moved.From != "refining" || moved.To != "ready" {
		t.Fatalf("moved event = %+v (found=%v)", moved, ok)
	}
	versions := versionsOf(t, f.s, k)
	if len(versions) != 1 || versions[0].Digest != cv || versions[0].Title != f.f.i.Title || versions[0].Body != specBody || versions[0].Actor != actorOwner || versions[0].Source != sourceDashboard {
		t.Fatalf("versions = %+v", versions)
	}
}

func TestHistoryRunBlockUnblockAnswerRetryAndClose(t *testing.T) {
	f := newFixture(t)
	cookie := loginFixture(t, f)
	f.f.i.Labels = []label{{"stage:ready"}, {"type:bug"}, {"priority:medium"}}
	f.f.timeline = []timelineEntry{
		{ID: 1, Event: "labeled", Actor: &identity{"owner"}, Label: label{"stage:ready"}, Created: utcNow()},
		{ID: 2, Event: "labeled", Actor: &identity{"owner"}, Label: label{"type:bug"}, Created: utcNow()},
	}
	k := key("octo-org/example", 12)

	f.s.mu.Lock()
	c, err := f.s.readCard(context.Background(), "octo-org/example", 12)
	if err != nil {
		f.s.mu.Unlock()
		t.Fatal(err)
	}
	rec := f.s.record("octo-org/example", 12)
	// Start run with an owner context: actor must still be factory.
	ownerCtx := withOrigin(context.Background(), actorOwner, sourceDashboard)
	if err := f.s.startRun(ownerCtx, c, rec, "engineer", "", contentVersion(c.issue), "main", "prompt", nil, nil); err != nil {
		f.s.mu.Unlock()
		t.Fatal(err)
	}
	runID := rec.Active.ID
	if err := f.s.finishRun(ownerCtx, c, rec, "failed", "preciso de resposta", true, false); err != nil {
		f.s.mu.Unlock()
		t.Fatal(err)
	}
	// Retry block while BlockPending=true must not emit a second blocked event.
	rec.BlockPending = true
	if err := f.s.block(context.Background(), c, rec, "preciso de resposta"); err != nil {
		f.s.mu.Unlock()
		t.Fatal(err)
	}
	rec.Runs[len(rec.Runs)-1].BlockedReason = "preciso de resposta"
	f.s.mu.Unlock()

	events := historyOf(t, f.s, k)
	rs, ok := findEvent(events, "run_started")
	if !ok || rs.Actor != actorFactory || rs.Source != sourceFactory || !strings.Contains(string(rs.Detail), runID) || !strings.Contains(string(rs.Detail), `"role":"engineer"`) {
		t.Fatalf("run_started = %+v (found=%v)", rs, ok)
	}
	rf, ok := findEvent(events, "run_finished")
	if !ok || rf.Actor != actorFactory || rf.Source != sourceFactory || !strings.Contains(string(rf.Detail), `"state":"failed"`) {
		t.Fatalf("run_finished = %+v (found=%v)", rf, ok)
	}
	blockedCount := 0
	for _, e := range events {
		if e.Kind == "blocked" {
			blockedCount++
			if e.Reason != "preciso de resposta" {
				t.Fatalf("blocked reason = %q", e.Reason)
			}
		}
	}
	if blockedCount != 1 {
		t.Fatalf("expected 1 blocked event, got %d: %+v", blockedCount, events)
	}
	if len(versionsOf(t, f.s, k)) != 1 {
		t.Fatalf("expected version recorded on run start, got %+v", versionsOf(t, f.s, k))
	}

	// Answer + unblock + retry from dashboard.
	res := httpFixture(f, "POST", "/api/v1/items/octo-org/example/12/answer",
		fmt.Sprintf(`{"run_id":%q,"answer":"Use a tabela nova"}`, runID),
		cookie, true)
	if res.Code != http.StatusAccepted {
		t.Fatalf("answer = %d %s", res.Code, res.Body.String())
	}
	events = historyOf(t, f.s, k)
	ans, ok := findEvent(events, "answered")
	if !ok || ans.Actor != actorOwner || ans.Source != sourceDashboard || strings.Contains(string(ans.Detail), "tabela nova") {
		t.Fatalf("answered = %+v (found=%v)", ans, ok)
	}
	unb, ok := findEvent(events, "unblocked")
	if !ok || unb.Reason != "preciso de resposta" {
		t.Fatalf("unblocked = %+v (found=%v)", unb, ok)
	}
	ret, ok := findEvent(events, "retried")
	if !ok || ret.Actor != actorOwner || ret.Source != sourceDashboard {
		t.Fatalf("retried = %+v (found=%v)", ret, ok)
	}

	// Close item from dashboard.
	res = httpFixture(f, "POST", "/api/v1/items/octo-org/example/12/close",
		`{"outcome":"cancelled","close_pr":false}`,
		cookie, true)
	if res.Code != http.StatusOK {
		t.Fatalf("close = %d %s", res.Code, res.Body.String())
	}
	cl, ok := findEvent(historyOf(t, f.s, k), "closed")
	if !ok || cl.Actor != actorOwner || cl.Source != sourceDashboard || !strings.Contains(string(cl.Detail), `"outcome":"cancelled"`) {
		t.Fatalf("closed = %+v (found=%v)", cl, ok)
	}
}

func TestHistoryPartAgentChanged(t *testing.T) {
	f := newAgentFixture(t)
	plan := planSpec{Contract: "c", Parts: []board.PartSpec{testPart("a"), testPart("b")}}
	body := "Desc" + specMarker + "## Specification\nSpec\n\n## Acceptance criteria\n- ok\n" + plan.section()
	f.f.i.Body = body
	f.f.i.Labels = []label{{"stage:refining"}, {"type:feature"}, {"priority:medium"}}
	f.f.timeline = []timelineEntry{
		{ID: 1, Event: "labeled", Actor: &identity{"owner"}, Label: label{"stage:refining"}, Created: utcNow()},
		{ID: 2, Event: "labeled", Actor: &identity{"owner"}, Label: label{"type:feature"}, Created: utcNow()},
	}
	f.s.mu.Lock()
	r := f.s.record("octo-org/example", 12)
	r.PlanDigest = planBlockDigest(body)
	r.LeadDone = true
	if err := f.s.save(); err != nil {
		f.s.mu.Unlock()
		t.Fatal(err)
	}
	f.s.mu.Unlock()

	res := apiRaw(f, "PUT", "/api/v1/items/octo-org/example/12/parts/a/agent", `{"cli":"codex","provider":"openai","model":"gpt-6.2-sol"}`)
	if res.Code != http.StatusOK {
		t.Fatalf("putPartAgent = %d %s", res.Code, res.Body.String())
	}
	ev, ok := findEvent(historyOf(t, f.s, key("octo-org/example", 12)), "part_agent_changed")
	if !ok || ev.Actor != actorOwner || ev.Source != sourceDashboard || !strings.Contains(string(ev.Detail), `"part":"a"`) {
		t.Fatalf("part_agent_changed = %+v (found=%v)", ev, ok)
	}
}

func TestHistoryGitHubTimelineSyncOnceAcrossRestart(t *testing.T) {
	f := newFixture(t)
	t0 := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	f.f.i.Labels = []label{{"stage:refining"}, {"type:bug"}, {"priority:medium"}}
	f.f.timeline = []timelineEntry{
		{ID: 10, Event: "labeled", Actor: &identity{"owner"}, Label: label{"stage:backlog"}, Created: t0},
		{ID: 11, Event: "labeled", Actor: &identity{"owner"}, Label: label{"type:bug"}, Created: t0.Add(time.Second)},
		{ID: 12, Event: "labeled", Actor: &identity{f.s.cfg.AppBot}, Label: label{"stage:in-progress"}, Created: t0.Add(2 * time.Second)},
		{ID: 13, Event: "labeled", Actor: &identity{"owner"}, Label: label{"stage:refining"}, Created: t0.Add(3 * time.Second)},
	}
	f.s.Tick(context.Background())

	k := key("octo-org/example", 12)
	countGHMoves := func(s *Service) int {
		n := 0
		for _, e := range historyOf(t, s, k) {
			if e.Kind == "moved" && e.Source == sourceGitHub {
				n++
			}
		}
		return n
	}
	events := historyOf(t, f.s, k)
	// App bot move (id=12) must not be emitted as sourceGitHub; only owner move (in-progress -> refining).
	if got := countGHMoves(f.s); got != 1 {
		t.Fatalf("expected 1 github move, got %d: %+v", got, events)
	}
	ev, _ := findEvent(events, "moved")
	if ev.Actor != "github:owner" || ev.Source != sourceGitHub || ev.From != "in-progress" || ev.To != "refining" {
		t.Fatalf("github moved event = %+v", ev)
	}

	// Simulate restart: close and reopen Service on the same state directory.
	cfg := f.s.cfg
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := New(cfg, f.s.g)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	f.s = reopened
	f.s.Tick(context.Background())
	if got := countGHMoves(f.s); got != 1 {
		t.Fatalf("expected still 1 github move after restart, got %d: %+v", got, historyOf(t, f.s, k))
	}
}

func TestHistoryPullOpenedAndMerged(t *testing.T) {
	f := newFixture(t)
	f.f.i.Labels = []label{{"stage:in-progress"}, {"type:bug"}, {"priority:medium"}}
	f.f.timeline = []timelineEntry{
		{ID: 1, Event: "labeled", Actor: &identity{"owner"}, Label: label{"stage:in-progress"}, Created: utcNow()},
		{ID: 2, Event: "labeled", Actor: &identity{"owner"}, Label: label{"type:bug"}, Created: utcNow()},
	}
	now := utcNow()
	mainSHA := testGit(t, f.f.dir, "rev-parse", "refs/heads/main")
	testGit(t, f.f.dir, "update-ref", "refs/heads/"+branch(12), mainSHA)
	f.f.prCreated = 13
	head := f.f.head()

	f.s.mu.Lock()
	c, err := f.s.readCard(context.Background(), "octo-org/example", 12)
	if err != nil {
		f.s.mu.Unlock()
		t.Fatal(err)
	}
	rec := f.s.record("octo-org/example", 12)
	rec.Head = head
	rec.Active = &execution{ID: "run1", Role: "engineer", Phase: "publish", Commit: head}
	rec.Runs = []board.Run{{ID: "run1", Role: "engineer", State: "running", StartedAt: now}}
	if err := f.s.reconcilePublishBeforeCloseLocked(context.Background(), c, rec); err != nil {
		f.s.mu.Unlock()
		t.Fatal(err)
	}
	// Mark merged and handle twice: pull_merged must be emitted once.
	f.f.prMerged = true
	rec.Active = &execution{ID: "run2", Role: "reviewer", Phase: "running"}
	rec.Runs = append(rec.Runs, board.Run{ID: "run2", Role: "reviewer", State: "running", StartedAt: now})
	if _, err := f.s.handleMergedDuringReview(context.Background(), &c, rec); err != nil {
		f.s.mu.Unlock()
		t.Fatal(err)
	}
	rec.PullMergedAt = nil // force the save branch again
	rec.Active = &execution{ID: "run3", Role: "reviewer", Phase: "running"}
	rec.Runs = append(rec.Runs, board.Run{ID: "run3", Role: "reviewer", State: "running", StartedAt: now})
	if _, err := f.s.handleMergedDuringReview(context.Background(), &c, rec); err != nil {
		f.s.mu.Unlock()
		t.Fatal(err)
	}
	f.s.mu.Unlock()

	k := key("octo-org/example", 12)
	events := historyOf(t, f.s, k)
	if ev, ok := findEvent(events, "pull_opened"); !ok || !strings.Contains(string(ev.Detail), `"pull":13`) {
		t.Fatalf("pull_opened = %+v (found=%v)", ev, ok)
	}
	mergedCount := 0
	for _, e := range events {
		if e.Kind == "pull_merged" {
			mergedCount++
		}
	}
	if mergedCount != 1 {
		t.Fatalf("expected 1 pull_merged event, got %d: %+v", mergedCount, events)
	}
}

func TestHistorySettingsEventsAndAtomicity(t *testing.T) {
	f := newFixture(t)
	cookie := loginFixture(t, f)

	// Pause, resume, disconnect via dashboard HTTP routes.
	res := httpFixture(f, "POST", "/api/v1/projects/octo-org/example/pause", `{"active_run_action":"finish"}`, cookie, true)
	if res.Code != http.StatusOK {
		t.Fatalf("pause = %d %s", res.Code, res.Body.String())
	}
	res = httpFixture(f, "POST", "/api/v1/projects/octo-org/example/resume", `{}`, cookie, true)
	if res.Code != http.StatusOK {
		t.Fatalf("resume = %d %s", res.Code, res.Body.String())
	}
	res = httpFixture(f, "PUT", "/api/v1/models/engineer",
		`{"models":[{"provider":"openai-codex","model":"gpt-6.2-sol"}],"version":0}`,
		cookie, true)
	if res.Code != http.StatusOK {
		t.Fatalf("putRoleModels = %d %s", res.Code, res.Body.String())
	}
	res = httpFixture(f, "POST", "/api/v1/projects/octo-org/example/disconnect", `{"confirm":true}`, cookie, true)
	if res.Code != http.StatusOK {
		t.Fatalf("disconnect = %d %s", res.Code, res.Body.String())
	}

	events := historyOf(t, f.s, "")
	for _, want := range []string{"project_paused", "project_resumed", "models_changed", "project_disconnected"} {
		ev, ok := findEvent(events, want)
		if !ok || ev.Actor != actorOwner || ev.Source != sourceDashboard || ev.Task != "" {
			t.Fatalf("missing or wrong settings event %s: %+v (found=%v)", want, ev, ok)
		}
	}

	// Atomicity of saveDocument: invalid event aborts saving the document too.
	badEvent := store.Event{Kind: "project_connected"} // missing Actor and Source
	if err := f.s.projectStore.add(StoredProject{Repo: "octo-org/second", Source: "dashboard"}, badEvent); err == nil {
		t.Fatal("expected saveDocument to fail on invalid event")
	}
	if _, found := f.s.projectStore.get("octo-org/second"); found {
		t.Fatal("project should not have been added when event write failed")
	}

	// Agents changed on an agent-runtime fixture.
	af := newAgentFixture(t)
	res = apiRaw(af, "PUT", "/api/v1/clis/roles/engineer",
		`{"entries":[{"cli":"claude","provider":"anthropic","model":"claude-sonnet-5-6"}],"version":0}`)
	if res.Code != http.StatusOK {
		t.Fatalf("putRoleAgents = %d %s", res.Code, res.Body.String())
	}
	if ev, ok := findEvent(historyOf(t, af.s, ""), "agents_changed"); !ok || ev.Actor != actorOwner || ev.Source != sourceDashboard {
		t.Fatalf("agents_changed = %+v (found=%v)", ev, ok)
	}

	// Preparation started / cancelled via direct store events.
	ctx := withOrigin(context.Background(), actorOwner, sourceDashboard)
	af.s.prepareStore.mu.Lock()
	af.s.prepareStore.data.Records = append(af.s.prepareStore.data.Records, &PrepareRecord{ID: "p1", Repo: "octo-org/newrepo", State: PrepareStateDiagnosing})
	err := af.s.prepareStore.saveLocked(eventFromContext(ctx, store.Event{Kind: "preparation_started"}))
	af.s.prepareStore.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if ev, ok := findEvent(historyOf(t, af.s, ""), "preparation_started"); !ok || ev.Actor != actorOwner || ev.Source != sourceDashboard {
		t.Fatalf("preparation_started = %+v (found=%v)", ev, ok)
	}
	af.s.prepareStore.mu.Lock()
	af.s.prepareStore.data.Records[0].State = PrepareStateCancelled
	err = af.s.prepareStore.saveLocked(eventFromContext(ctx, store.Event{Kind: "preparation_cancelled"}))
	af.s.prepareStore.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if ev, ok := findEvent(historyOf(t, af.s, ""), "preparation_cancelled"); !ok || ev.Actor != actorOwner || ev.Source != sourceDashboard {
		t.Fatalf("preparation_cancelled = %+v (found=%v)", ev, ok)
	}
}

func TestHistoryAndVersionsHTTPPaginationAndErrors(t *testing.T) {
	f := newFixture(t)
	cookie := loginFixture(t, f)
	k := key("octo-org/example", 1)

	// Add 55 task events and 25 versions.
	f.s.mu.Lock()
	for i := range 55 {
		f.s.tellLocked(withOrigin(context.Background(), actorOwner, sourceDashboard), store.Event{
			Task:   k,
			Kind:   "moved",
			From:   "backlog",
			To:     "refining",
			Reason: fmt.Sprintf("ev-%d", i),
		})
	}
	for i := range 25 {
		f.s.keepVersionLocked(withOrigin(context.Background(), actorOwner, sourceDashboard), "octo-org/example",
			issue{Number: 1, Title: fmt.Sprintf("t-%d", i), Body: fmt.Sprintf("b-%d", i)}, "")
	}
	// Duplicate last version must be ignored by store.
	f.s.keepVersionLocked(withOrigin(context.Background(), actorOwner, sourceDashboard), "octo-org/example",
		issue{Number: 1, Title: "t-24", Body: "b-24"}, "")
	if err := f.s.save(); err != nil {
		f.s.mu.Unlock()
		t.Fatal(err)
	}
	f.s.mu.Unlock()

	// Unauthenticated request refused with 401.
	if res := httpFixture(f, "GET", "/api/v1/history", "", nil, false); res.Code != http.StatusUnauthorized {
		t.Fatalf("no session = %d", res.Code)
	}
	// Unknown project or bad number matches detail (404).
	for _, path := range []string{
		"/api/v1/items/octo-org/unknown/1/history",
		"/api/v1/items/octo-org/example/0/history",
		"/api/v1/items/octo-org/example/abc/history",
		"/api/v1/items/octo-org/unknown/1/versions",
		"/api/v1/items/octo-org/example/0/versions",
	} {
		if res := httpFixture(f, "GET", path, "", cookie, false); res.Code != http.StatusNotFound {
			t.Fatalf("%s = %d", path, res.Code)
		}
	}
	// Bad before parameter -> 400.
	if res := httpFixture(f, "GET", "/api/v1/history?before=nope", "", cookie, false); res.Code != http.StatusBadRequest {
		t.Fatalf("bad before = %d", res.Code)
	}

	// Page 1: 50 events, non-zero next.
	res := httpFixture(f, "GET", "/api/v1/items/octo-org/example/1/history", "", cookie, false)
	if res.Code != http.StatusOK {
		t.Fatalf("history page 1 = %d %s", res.Code, res.Body.String())
	}
	var page1 struct {
		Events []store.Event `json:"events"`
		Next   int64         `json:"next"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &page1); err != nil {
		t.Fatal(err)
	}
	if len(page1.Events) != 50 || page1.Next == 0 || page1.Next != page1.Events[49].ID {
		t.Fatalf("page1 len=%d next=%d", len(page1.Events), page1.Next)
	}

	// Page 2: remaining 5 events, next == 0.
	res = httpFixture(f, "GET", fmt.Sprintf("/api/v1/items/octo-org/example/1/history?before=%d", page1.Next), "", cookie, false)
	if res.Code != http.StatusOK {
		t.Fatalf("history page 2 = %d %s", res.Code, res.Body.String())
	}
	var page2 struct {
		Events []store.Event `json:"events"`
		Next   int64         `json:"next"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &page2); err != nil {
		t.Fatal(err)
	}
	if len(page2.Events) != 5 || page2.Next != 0 {
		t.Fatalf("page2 len=%d next=%d", len(page2.Events), page2.Next)
	}

	// Versions: last 20 newest-first, deduplicated.
	res = httpFixture(f, "GET", "/api/v1/items/octo-org/example/1/versions", "", cookie, false)
	if res.Code != http.StatusOK {
		t.Fatalf("versions = %d %s", res.Code, res.Body.String())
	}
	var vResp struct {
		Versions []store.Version `json:"versions"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &vResp); err != nil {
		t.Fatal(err)
	}
	if len(vResp.Versions) != 20 || vResp.Versions[0].Number != 25 || vResp.Versions[0].Title != "t-24" || vResp.Versions[19].Number != 6 {
		t.Fatalf("versions len=%d first=%+v", len(vResp.Versions), vResp.Versions[0])
	}
}

func TestHistoryDroppedOnFailedSave(t *testing.T) {
	f := newFixture(t)
	k := key("octo-org/example", 1)

	f.s.mu.Lock()
	// Append an invalid event (missing Kind) so db.Save fails and rolls back the transaction.
	f.s.state.events = append(f.s.state.events, store.Event{Task: k, Actor: actorOwner, Source: sourceDashboard})
	f.s.tellLocked(withOrigin(context.Background(), actorOwner, sourceDashboard), store.Event{Task: k, Kind: "division_chosen"})
	f.s.keepVersionLocked(withOrigin(context.Background(), actorOwner, sourceDashboard), "octo-org/example",
		issue{Number: 1, Title: "aborted", Body: "body"}, "")
	if err := f.s.save(); err == nil {
		f.s.mu.Unlock()
		t.Fatal("expected save to fail on invalid event")
	}
	if len(f.s.state.events) != 0 || len(f.s.state.versions) != 0 {
		f.s.mu.Unlock()
		t.Fatalf("pending history not cleared on failed save: events=%d versions=%d", len(f.s.state.events), len(f.s.state.versions))
	}
	// After recovering from the failure, the aborted event and version must not appear.
	f.s.fatal = nil
	f.s.tellLocked(context.Background(), store.Event{Task: k, Kind: "blocked", Reason: "after"})
	if err := f.s.save(); err != nil {
		f.s.mu.Unlock()
		t.Fatal(err)
	}
	f.s.mu.Unlock()

	events := historyOf(t, f.s, k)
	if _, ok := findEvent(events, "division_chosen"); ok {
		t.Fatalf("aborted division_chosen leaked into later save: %+v", events)
	}
	if _, ok := findEvent(events, "blocked"); !ok {
		t.Fatalf("expected subsequent event to persist: %+v", events)
	}
	if got := versionsOf(t, f.s, k); len(got) != 0 {
		t.Fatalf("aborted version leaked into later save: %+v", got)
	}
}
