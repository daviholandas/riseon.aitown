package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

func doAuthedJSON(t *testing.T, f *fixture, method, path string, body any) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Host = "factory.example.com"
	req.Header.Set("Origin", "https://factory.example.com")
	if method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(closeLogin(t, f))
	rec := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(rec, req)
	resp := rec.Result()
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data
}

func withCrashAt(t *testing.T, target string, hit *bool) {
	t.Helper()
	prev := crashPoint
	t.Cleanup(func() { crashPoint = prev })
	crashPoint = func(name string) {
		if name == target && !*hit {
			*hit = true
			panic("simulated crash at " + name)
		}
	}
}

func callExpectPanic(t *testing.T, fn func()) (panicked bool) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			panicked = true
		}
	}()
	fn()
	return false
}

func historyKinds(t *testing.T, f *fixture, n int) []string {
	t.Helper()
	events, err := f.s.state.db.History(context.Background(), key(testRepo, n), 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	kinds := make([]string, len(events))
	for i, e := range events {
		kinds[i] = e.Kind
	}
	return kinds
}

func TestAllowedActionsByStageAndState(t *testing.T) {
	open := func(stage string) card {
		return card{
			repo:  testRepo,
			valid: true,
			issue: issue{Number: 12, State: "open"},
			item:  board.Item{Stage: stage},
		}
	}
	if got := allowedActions(open("backlog"), nil); !slices.Equal(got, []string{"edit", "archive", "delete"}) {
		t.Fatalf("backlog actions = %v", got)
	}
	if got := allowedActions(open("refining"), &record{Runs: []board.Run{{ID: "r1", Role: "lead"}}}); !slices.Equal(got, []string{"edit", "archive"}) {
		t.Fatalf("refining with lead run actions = %v", got)
	}
	if got := allowedActions(open("ready"), &record{Runs: []board.Run{{ID: "r1", Role: "lead"}}}); !slices.Equal(got, []string{"edit", "archive"}) {
		t.Fatalf("ready before engineer work actions = %v", got)
	}
	if got := allowedActions(open("ready"), &record{Runs: []board.Run{{ID: "r1", Role: "engineer"}}}); !slices.Equal(got, []string{"archive"}) {
		t.Fatalf("ready after engineer run actions = %v", got)
	}
	if got := allowedActions(open("in-progress"), &record{Head: "abc"}); !slices.Equal(got, []string{"archive"}) {
		t.Fatalf("in-progress actions = %v", got)
	}
	done := card{
		repo:  testRepo,
		valid: true,
		issue: issue{Number: 12, State: "closed", StateReason: "completed"},
		item:  board.Item{Stage: "done"},
	}
	if got := allowedActions(done, &record{Runs: []board.Run{{ID: "r1"}}, Closed: &itemClosure{Outcome: closeOutcomeCompleted}}); !slices.Equal(got, []string{"archive", "follow_up"}) {
		t.Fatalf("done actions = %v", got)
	}
	if got := allowedActions(open("backlog"), &record{Archived: &itemArchive{}}); len(got) != 0 {
		t.Fatalf("archived actions = %v", got)
	}
}

func TestEditTaskBacklogRefiningReadyAndConflicts(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"stage:backlog", "type:feature"}, testOwner)
	plan := planSpec{
		Contract: "API",
		Parts: []board.PartSpec{
			{ID: "api", Title: "API", Task: "Build API", Files: []string{"api.go"}, Acceptance: []string{"works"}, TokenBudget: 100},
			{ID: "ui", Title: "UI", Task: "Build UI", Files: []string{"ui.go"}, Acceptance: []string{"renders"}, TokenBudget: 100},
		},
	}
	f.f.i.Title = "Initial"
	f.f.i.Body = "Old description" + specMarker + "## Specification\nOld spec\n" + divisionSection("Two parts") + plan.section()
	oldPlanDigest := planBlockDigest(f.f.i.Body)
	f.s.Tick(context.Background())

	ver := contentVersion(f.f.i)
	code, raw := doAuthedJSON(t, f, http.MethodPatch, "/api/v1/items/"+testRepo+"/12", map[string]any{
		"content_version": "stale-version",
		"title":           "Should fail",
	})
	if code != 409 {
		t.Fatalf("stale version returned %d: %s", code, raw)
	}
	var conflict map[string]any
	_ = json.Unmarshal(raw, &conflict)
	if conflict["item"] == nil {
		t.Fatalf("409 conflict must include current item: %s", raw)
	}

	// Reject editing plan marker by hand.
	code, _ = doAuthedJSON(t, f, http.MethodPatch, "/api/v1/items/"+testRepo+"/12", map[string]any{
		"content_version": ver,
		"specification":   "New spec\n" + planOpen + "\nfake",
	})
	if code != 400 {
		t.Fatalf("plan marker injection returned %d, want 400", code)
	}

	// Edit title, description, and specification while preserving division and plan blocks verbatim.
	code, raw = doAuthedJSON(t, f, http.MethodPatch, "/api/v1/items/"+testRepo+"/12", map[string]any{
		"content_version": ver,
		"title":           "Updated title",
		"description":     "New description",
		"specification":   "## Specification\nNew spec\n",
	})
	if code != 200 {
		t.Fatalf("edit returned %d: %s", code, raw)
	}
	if f.f.i.Title != "Updated title" || !strings.HasPrefix(f.f.i.Body, "New description"+specMarker+"## Specification\nNew spec\n") {
		t.Fatalf("unexpected edited issue: %q %q", f.f.i.Title, f.f.i.Body)
	}
	if planBlockDigest(f.f.i.Body) != oldPlanDigest {
		t.Fatalf("plan block digest changed after edit")
	}
	if !strings.Contains(f.f.i.Body, divisionOpen) {
		t.Fatalf("division block was lost after edit")
	}

	versions, err := f.s.state.db.Versions(context.Background(), key(testRepo, 12), 10)
	if err != nil || len(versions) < 2 {
		t.Fatalf("expected before and after versions, got %d (%v)", len(versions), err)
	}
	if !slices.Contains(historyKinds(t, f, 12), "edited") {
		t.Fatalf("expected edited event in history: %v", historyKinds(t, f, 12))
	}

	// Trust rules: App edit is trusted by instructions(), stranger edit is still refused.
	f.s.Tick(context.Background())
	f.s.mu.Lock()
	c, err := f.s.readCard(context.Background(), testRepo, 12)
	if err != nil {
		f.s.mu.Unlock()
		t.Fatal(err)
	}
	if _, _, err := f.s.instructions(context.Background(), c); err != nil {
		f.s.mu.Unlock()
		t.Fatalf("App edit should be trusted: %v", err)
	}
	f.f.priorEditor = &gqlActor{Type: "User", Login: "stranger"}
	if _, _, err := f.s.instructions(context.Background(), c); err == nil {
		f.s.mu.Unlock()
		t.Fatalf("stranger edit in history must still be refused")
	}
	f.f.priorEditor = nil
	f.s.mu.Unlock()

	// Edit in Pronto before work starts removes approval and moves to Refinamento.
	f.f.labels([]string{"stage:ready", "type:feature"}, testOwner)
	f.s.mu.Lock()
	rec := f.s.record(testRepo, 12)
	rec.ReadyDigest = "approved-digest"
	rec.ReadyAt = utcNow()
	_ = f.s.save()
	f.s.mu.Unlock()
	code, raw = doAuthedJSON(t, f, http.MethodPatch, "/api/v1/items/"+testRepo+"/12", map[string]any{
		"content_version": contentVersion(f.f.i),
		"description":     "Edited in ready",
	})
	if code != 200 {
		t.Fatalf("edit in ready returned %d: %s", code, raw)
	}
	if !f.f.hasLabel(12, "stage:refining") {
		t.Fatalf("expected move to refining after edit in ready, labels=%+v", f.f.i.Labels)
	}
	f.s.mu.Lock()
	rec = f.s.record(testRepo, 12)
	f.s.mu.Unlock()
	if rec.ReadyDigest != "" || !rec.ReadyAt.IsZero() {
		t.Fatalf("expected approval cleared after edit in ready, got %q %v", rec.ReadyDigest, rec.ReadyAt)
	}

	// Edit in later stage returns 409 "Devolva a task para editar".
	f.f.labels([]string{"stage:in-progress", "type:feature"}, testOwner)
	code, raw = doAuthedJSON(t, f, http.MethodPatch, "/api/v1/items/"+testRepo+"/12", map[string]any{
		"content_version": contentVersion(f.f.i),
		"title":           "Too late",
	})
	if code != 409 || !strings.Contains(string(raw), "Devolva a task para editar") {
		t.Fatalf("expected 409 return-to-edit message, got %d: %s", code, raw)
	}
}

func TestEditCrashRecovery(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"stage:backlog", "type:bug"}, testOwner)
	f.s.Tick(context.Background())
	// Move to ready without ticking so no engineer run starts before the owner edits.
	f.f.labels([]string{"stage:ready", "type:bug"}, testOwner)
	f.s.mu.Lock()
	f.s.record(testRepo, 12).ReadyDigest = "old-approval"
	f.s.record(testRepo, 12).ReadyAt = utcNow()
	_ = f.s.save()
	f.s.mu.Unlock()

	hit := false
	withCrashAt(t, "edit-patched", &hit)
	panicked := callExpectPanic(t, func() {
		doAuthedJSON(t, f, http.MethodPatch, "/api/v1/items/"+testRepo+"/12", map[string]any{
			"content_version": contentVersion(f.f.i),
			"title":           "Recovered title",
		})
	})
	if !panicked || !hit {
		t.Fatalf("expected crash at edit-patched (panicked=%v hit=%v)", panicked, hit)
	}

	_ = f.s.Close()
	f.start(t)
	f.s.Tick(context.Background())

	if f.f.i.Title != "Recovered title" || !f.f.hasLabel(12, "stage:refining") {
		t.Fatalf("expected edit recovered to refining, title=%q labels=%+v", f.f.i.Title, f.f.i.Labels)
	}
	f.s.mu.Lock()
	rec := f.s.record(testRepo, 12)
	f.s.mu.Unlock()
	if rec.PendingEdit != nil || rec.ReadyDigest != "" || !rec.ReadyAt.IsZero() {
		t.Fatalf("expected PendingEdit and approval cleared after recovery, got pending=%v digest=%q at=%v", rec.PendingEdit, rec.ReadyDigest, rec.ReadyAt)
	}
	if !slices.Contains(historyKinds(t, f, 12), "edited") {
		t.Fatalf("expected edited event after recovery: %v", historyKinds(t, f, 12))
	}
}

func TestArchiveUnarchivePaginationMetricsAndNoGitHubPoll(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"stage:done", "type:bug"}, testOwner)
	f.f.i.State = "closed"
	f.f.i.StateReason = "completed"
	now := utcNow()
	f.s.mu.Lock()
	rec := f.s.record(testRepo, 12)
	rec.Closed = &itemClosure{Outcome: closeOutcomeCompleted, At: now, ByOwner: true}
	rec.Runs = []board.Run{{ID: "r1", Role: "engineer", State: "succeeded", StartedAt: now.Add(-time.Hour), FinishedAt: ptr(now), InputTokens: 100, OutputTokens: 50}}
	_ = f.s.save()
	f.s.mu.Unlock()
	f.s.Tick(context.Background())

	// Capture metrics before archiving.
	code, raw := doAuthedJSON(t, f, http.MethodGet, "/api/v1/metrics?days=30", nil)
	if code != 200 {
		t.Fatalf("metrics before returned %d: %s", code, raw)
	}
	var before metricsReport
	_ = json.Unmarshal(raw, &before)

	code, raw = doAuthedJSON(t, f, http.MethodPost, "/api/v1/items/"+testRepo+"/12/archive", map[string]any{"reason": "Done for now"})
	if code != 200 {
		t.Fatalf("archive returned %d: %s", code, raw)
	}
	// Board and details must not carry archived task.
	if len(f.s.view.Items) != 0 {
		t.Fatalf("archived task leaked onto board: %+v", f.s.view.Items)
	}
	code, raw = doAuthedJSON(t, f, http.MethodGet, "/api/v1/items/"+testRepo+"/12", nil)
	if code != 404 {
		t.Fatalf("archived detail should be 404, got %d", code)
	}

	// Next tick must not fetch timeline for archived task.
	beforeTimeline := len(f.f.timeline)
	f.f.timeline = append(f.f.timeline, timelineEntry{Event: "commented", Created: utcNow()})
	f.s.Tick(context.Background())
	if len(f.s.view.Items) != 0 {
		t.Fatalf("archived task returned on tick: %+v", f.s.view.Items)
	}
	// Verify no timeline cached or read for archived item.
	f.s.timelineMu.Lock()
	_, cached := f.s.timelineByIssue[key(testRepo, 12)]
	f.s.timelineMu.Unlock()
	if cached {
		t.Fatalf("archived task timeline should not be cached/read")
	}
	_ = beforeTimeline

	// Metrics must keep the archived task.
	code, raw = doAuthedJSON(t, f, http.MethodGet, "/api/v1/metrics?days=30", nil)
	if code != 200 {
		t.Fatalf("metrics after returned %d: %s", code, raw)
	}
	var after metricsReport
	_ = json.Unmarshal(raw, &after)
	if after.Operations.Done != before.Operations.Done || after.Usage.Runs != before.Usage.Runs {
		t.Fatalf("metrics lost archived task: before=%+v after=%+v", before.Operations, after.Operations)
	}

	// Archive pagination (50 per page).
	f.s.mu.Lock()
	for i := 100; i < 160; i++ {
		k := key(testRepo, i)
		f.s.state.data.Items[k] = &record{
			Archived: &itemArchive{
				At:      now.Add(-time.Duration(i) * time.Minute),
				Outcome: closeOutcomeCompleted,
				Item:    board.Item{Repo: testRepo, Number: i, Title: "Archived " + strconv.Itoa(i), Stage: "done"},
			},
		}
	}
	_ = f.s.save()
	f.s.mu.Unlock()
	code, raw = doAuthedJSON(t, f, http.MethodGet, "/api/v1/archive?project="+testRepo, nil)
	if code != 200 {
		t.Fatalf("archive list returned %d: %s", code, raw)
	}
	var page1 struct {
		Items      []archivedItemView `json:"items"`
		NextBefore string             `json:"next_before"`
	}
	_ = json.Unmarshal(raw, &page1)
	if len(page1.Items) != 50 || page1.NextBefore == "" {
		t.Fatalf("expected 50 items and cursor, got %d %q", len(page1.Items), page1.NextBefore)
	}
	code, raw = doAuthedJSON(t, f, http.MethodGet, "/api/v1/archive?project="+testRepo+"&before="+page1.NextBefore, nil)
	if code != 200 {
		t.Fatalf("archive page 2 returned %d: %s", code, raw)
	}
	var page2 struct {
		Items []archivedItemView `json:"items"`
	}
	_ = json.Unmarshal(raw, &page2)
	if len(page2.Items) != 11 {
		t.Fatalf("expected 11 remaining archived items, got %d", len(page2.Items))
	}

	// Unarchive restores finished task in Concluído without reopening issue.
	code, raw = doAuthedJSON(t, f, http.MethodPost, "/api/v1/items/"+testRepo+"/12/unarchive", nil)
	if code != 200 {
		t.Fatalf("unarchive returned %d: %s", code, raw)
	}
	if f.f.i.State != "closed" {
		t.Fatalf("unarchive must not reopen issue on GitHub")
	}
	if len(f.s.view.Items) != 1 || f.s.view.Items[0].Stage != "done" {
		t.Fatalf("expected restored item in done, got %+v", f.s.view.Items)
	}
	kinds := historyKinds(t, f, 12)
	if !slices.Contains(kinds, "archived") || !slices.Contains(kinds, "unarchived") {
		t.Fatalf("expected archived and unarchived events, got %v", kinds)
	}
}

func TestArchiveOpenTaskCrashRecovery(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"stage:backlog", "type:bug"}, testOwner)
	f.s.Tick(context.Background())

	hit := false
	withCrashAt(t, "archive-closed", &hit)
	panicked := callExpectPanic(t, func() {
		doAuthedJSON(t, f, http.MethodPost, "/api/v1/items/"+testRepo+"/12/archive", map[string]any{"reason": "No longer needed"})
	})
	if !panicked || !hit {
		t.Fatalf("expected crash at archive-closed")
	}
	if f.f.i.State != "closed" || f.f.i.StateReason != "not_planned" {
		t.Fatalf("expected issue cancelled on GitHub before crash, got %q/%q", f.f.i.State, f.f.i.StateReason)
	}

	_ = f.s.Close()
	f.start(t)
	f.s.Tick(context.Background())

	if len(f.s.view.Items) != 0 {
		t.Fatalf("archived task should be off board after recovery, got %+v", f.s.view.Items)
	}
	f.s.mu.Lock()
	rec := f.s.record(testRepo, 12)
	f.s.mu.Unlock()
	if rec.Archived == nil || rec.Closing != nil {
		t.Fatalf("expected archived and closing cleared, got archived=%v closing=%v", rec.Archived, rec.Closing)
	}
	if !slices.Contains(historyKinds(t, f, 12), "archived") {
		t.Fatalf("expected archived event after recovery: %v", historyKinds(t, f, 12))
	}
}

func TestDeleteNeverExecutedCrashAndReopen(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"stage:backlog", "type:bug"}, testOwner)
	f.s.Tick(context.Background())

	// Wrong confirm rejected.
	code, _ := doAuthedJSON(t, f, http.MethodDelete, "/api/v1/items/"+testRepo+"/12", map[string]any{
		"content_version": contentVersion(f.f.i),
		"confirm":         "99",
	})
	if code != 400 {
		t.Fatalf("wrong confirm returned %d, want 400", code)
	}

	hit := false
	withCrashAt(t, "delete-closed", &hit)
	panicked := callExpectPanic(t, func() {
		doAuthedJSON(t, f, http.MethodDelete, "/api/v1/items/"+testRepo+"/12", map[string]any{
			"content_version": contentVersion(f.f.i),
			"confirm":         "12",
		})
	})
	if !panicked || !hit {
		t.Fatalf("expected crash at delete-closed")
	}

	_ = f.s.Close()
	f.start(t)
	f.s.Tick(context.Background())

	if f.f.i.State != "closed" || f.f.i.StateReason != "not_planned" {
		t.Fatalf("expected deleted issue closed not_planned, got %q/%q", f.f.i.State, f.f.i.StateReason)
	}
	if len(f.s.view.Items) != 0 {
		t.Fatalf("deleted task must stay off board: %+v", f.s.view.Items)
	}
	f.s.mu.Lock()
	_, hasRec := f.s.state.data.Items[key(testRepo, 12)]
	f.s.mu.Unlock()
	if hasRec {
		t.Fatalf("deleted task record must be removed from tasks table")
	}
	if !slices.Contains(historyKinds(t, f, 12), "deleted") {
		t.Fatalf("expected deleted event in history: %v", historyKinds(t, f, 12))
	}
	versions, err := f.s.state.db.Versions(context.Background(), key(testRepo, 12), 10)
	if err != nil || len(versions) == 0 {
		t.Fatalf("expected last text kept in versions, got %d (%v)", len(versions), err)
	}

	// Next tick stays off the board.
	f.s.Tick(context.Background())
	if len(f.s.view.Items) != 0 {
		t.Fatalf("deleted task came back on next tick")
	}

	// Reopening the issue on GitHub (even with an old refining label) enters as a new task in Backlog with history event.
	f.f.i.State = "open"
	f.f.i.StateReason = ""
	f.f.labels([]string{"stage:refining", "type:bug"}, testOwner)
	f.s.Tick(context.Background())
	f.s.Tick(context.Background())
	if !f.f.hasLabel(12, "stage:backlog") {
		t.Fatalf("reopened deleted task must be moved to backlog, labels=%+v", f.f.i.Labels)
	}
	if len(f.s.view.Items) != 1 || f.s.view.Items[0].Stage != "backlog" {
		t.Fatalf("expected reopened deleted task in backlog, got %+v", f.s.view.Items)
	}
	if !slices.Contains(historyKinds(t, f, 12), "reopened_after_delete") {
		t.Fatalf("expected reopened_after_delete event in history: %v", historyKinds(t, f, 12))
	}
}

func TestDeleteExecutedTaskRefused(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"stage:backlog", "type:bug"}, testOwner)
	f.s.mu.Lock()
	f.s.record(testRepo, 12).Runs = []board.Run{{ID: "r1", Role: "lead", State: "succeeded"}}
	_ = f.s.save()
	f.s.mu.Unlock()
	f.s.Tick(context.Background())

	code, raw := doAuthedJSON(t, f, http.MethodDelete, "/api/v1/items/"+testRepo+"/12", map[string]any{
		"content_version": contentVersion(f.f.i),
		"confirm":         "12",
	})
	if code != 409 || !strings.Contains(string(raw), msgDeleteRan) {
		t.Fatalf("expected 409 delete-ran refusal, got %d: %s", code, raw)
	}
}

func TestFollowUpFromDoneLinksBothTasks(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"stage:backlog", "type:bug"}, testOwner)
	f.s.Tick(context.Background())

	code, _ := doAuthedJSON(t, f, http.MethodPost, "/api/v1/items/"+testRepo+"/12/follow-up", map[string]any{
		"title": "Too early", "body": "x", "type": "bug", "priority": "medium",
	})
	if code != 409 {
		t.Fatalf("follow-up outside done returned %d, want 409", code)
	}

	f.f.labels([]string{"stage:done", "type:bug"}, testOwner)
	f.f.i.State = "closed"
	f.f.i.StateReason = "completed"
	f.s.Tick(context.Background())

	code, raw := doAuthedJSON(t, f, http.MethodPost, "/api/v1/items/"+testRepo+"/12/follow-up", map[string]any{
		"title": "Follow up work", "body": "More details", "type": "improvement", "priority": "high",
	})
	if code != 201 {
		t.Fatalf("follow-up returned %d: %s", code, raw)
	}
	if f.f.created == nil || !strings.Contains(f.f.created.Body, "#12") {
		t.Fatalf("expected follow-up body linking origin issue #12, got %+v", f.f.created)
	}
	f.s.viewMu.RLock()
	originDetail := f.s.details[key(testRepo, 12)]
	newDetail := f.s.details[key(testRepo, 99)]
	f.s.viewMu.RUnlock()
	if len(originDetail.Related) != 1 || originDetail.Related[0].Number != 99 || originDetail.Related[0].Relation != "follow_up" {
		t.Fatalf("unexpected origin related: %+v", originDetail.Related)
	}
	if len(newDetail.Related) != 1 || newDetail.Related[0].Number != 12 || newDetail.Related[0].Relation != "origin" {
		t.Fatalf("unexpected new related: %+v", newDetail.Related)
	}
	if !slices.Contains(historyKinds(t, f, 12), "follow_up_created") {
		t.Fatalf("expected follow_up_created event: %v", historyKinds(t, f, 12))
	}
}

func TestTelegramArchiveAndEditButtons(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"stage:backlog", "type:bug"}, testOwner)
	f.s.Tick(context.Background())
	api := &telegramAPI{
		service: f.s,
		owner:   1,
		pending: map[string]telegramConfirmation{},
		choices: map[string]telegramChoice{},
		drafts:  map[string]*telegramDraft{},
	}
	now := utcNow()
	ref := itemRef(testRepo, 12)
	rep := api.view(context.Background(), "item:"+ref, now)
	hasArchive, hasEdit := false, false
	for _, row := range rep.Rows {
		for _, btn := range row {
			if btn.View == "archive:"+ref {
				hasArchive = true
			}
			if strings.Contains(btn.Label, "Editar") && btn.URL != "" {
				hasEdit = true
			}
		}
	}
	if !hasArchive || !hasEdit {
		t.Fatalf("expected archive button and edit link on task, rows=%+v", rep.Rows)
	}

	// Archive confirmation flow.
	prep := api.view(context.Background(), "archive:"+ref, now)
	var token string
	for _, row := range prep.Rows {
		for _, btn := range row {
			if btn.Label == "Confirmar" {
				token = btn.Token
			}
		}
	}
	if token == "" {
		t.Fatalf("expected confirm button for archive, rows=%+v", prep.Rows)
	}
	done := api.command(context.Background(), telegramRequest{Owner: 1, Update: 2, Command: "token", Args: token}, now)
	if !strings.Contains(done.Text, "arquivada") || len(f.s.view.Items) != 0 {
		t.Fatalf("expected task archived via telegram, text=%q items=%d", done.Text, len(f.s.view.Items))
	}

	// Sensitive task gets link only, no archive button.
	f.s.mu.Lock()
	f.s.record(testRepo, 12).Archived = nil
	f.s.mu.Unlock()
	f.f.i.State = "open"
	f.f.labels([]string{"stage:backlog", "type:bug", "sensitive"}, testOwner)
	f.s.Tick(context.Background())
	sens := api.view(context.Background(), "item:"+ref, now)
	for _, row := range sens.Rows {
		for _, btn := range row {
			if btn.View == "archive:"+ref {
				t.Fatalf("sensitive task must not expose archive button in Telegram: %+v", sens.Rows)
			}
		}
	}
}
