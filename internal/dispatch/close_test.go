package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

func postClose(t *testing.T, f *fixture, number string, body map[string]any) (int, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/items/"+testRepo+"/"+number+"/close", bytes.NewReader(raw))
	req.Host = "factory.example.com"
	req.Header.Set("Origin", "https://factory.example.com")
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(closeLogin(t, f))
	rec := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(rec, req)
	resp := rec.Result()
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(data, &out)
	return resp.StatusCode, out
}

func closeLogin(t *testing.T, f *fixture) *http.Cookie {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/login", strings.NewReader(`{"password":"test dashboard passphrase"}`))
	req.Host = "factory.example.com"
	req.Header.Set("Origin", "https://factory.example.com")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(rec, req)
	if rec.Code != 204 {
		t.Fatalf("login returned %d: %s", rec.Code, rec.Body.String())
	}
	return rec.Result().Cookies()[0]
}

func TestCloseTaskFromBacklogAndKeepCancelledClosed(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"stage:backlog", "type:bug"}, testOwner)
	f.s.Tick(context.Background())

	code, body := postClose(t, f, "12", map[string]any{"outcome": "cancelled"})
	if code != 200 {
		t.Fatalf("close cancelled returned %d: %v", code, body)
	}
	if f.f.i.State != "closed" {
		t.Fatalf("expected issue closed on GitHub, got %q", f.f.i.State)
	}
	if f.f.i.StateReason != "not_planned" {
		t.Fatalf("expected state_reason not_planned, got %q", f.f.i.StateReason)
	}
	if f.f.hasLabel(12, "stage:done") {
		t.Fatalf("cancelled issue must not gain stage:done: %+v", f.f.i.Labels)
	}
	// Reconciliation must keep the ended card closed and unblocked.
	f.s.Tick(context.Background())
	item := f.s.view.Items[0]
	if item.Closed == nil || item.Closed.Outcome != "cancelled" {
		t.Fatalf("expected closed outcome cancelled, got %+v", item.Closed)
	}
	if item.Blocked || item.NeedsOwner || len(item.AllowedMoves) != 0 {
		t.Fatalf("closed card must not block, nag owner, or offer moves: %+v", item)
	}
	if item.WorkStatus == nil || item.WorkStatus.State != "closed" {
		t.Fatalf("expected work_status closed, got %+v", item.WorkStatus)
	}
}

func TestCloseTaskCompletedSetsDoneAndPreservesSensitive(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"stage:refining", "type:feature", "sensitive"}, testOwner)
	f.s.Tick(context.Background())

	code, body := postClose(t, f, "12", map[string]any{"outcome": "completed"})
	if code != 200 {
		t.Fatalf("close completed returned %d: %v", code, body)
	}
	if f.f.i.State != "closed" || f.f.i.StateReason != "completed" {
		t.Fatalf("unexpected GitHub issue state: %q %q", f.f.i.State, f.f.i.StateReason)
	}
	if !f.f.hasLabel(12, "stage:done") {
		t.Fatalf("completed issue missing stage:done: %+v", f.f.i.Labels)
	}
	if !f.f.hasLabel(12, "sensitive") {
		t.Fatalf("closing a sensitive issue must preserve sensitive label: %+v", f.f.i.Labels)
	}
	f.s.Tick(context.Background())
	item := f.s.view.Items[0]
	if !item.Sensitive {
		t.Fatalf("sensitive flag must stay true after closing")
	}
	if item.Closed == nil || item.Closed.Outcome != "completed" {
		t.Fatalf("expected closed outcome completed, got %+v", item.Closed)
	}
}

func TestCloseTaskPRHandlingLeavesOrClosesOnlyWhenRequested(t *testing.T) {
	for _, closePR := range []bool{false, true} {
		name := "keep_pr_open"
		if closePR {
			name = "close_pr"
		}
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			ready(f, "bug", testOwner)
			f.until(t, func() bool { return f.f.prCreated == 1 })
			f.s.Tick(context.Background())
			head := f.f.head()
			if head == "" {
				t.Fatal("expected pushed factory/12 branch")
			}

			code, body := postClose(t, f, "12", map[string]any{
				"outcome":  "cancelled",
				"close_pr": closePR,
			})
			if code != 200 {
				t.Fatalf("close returned %d: %v", code, body)
			}
			if f.f.prClosed != closePR || f.f.prMerged {
				t.Fatalf("prClosed=%v prMerged=%v, want prClosed=%v prMerged=false", f.f.prClosed, f.f.prMerged, closePR)
			}
			if f.f.head() != head {
				t.Fatalf("branch factory/12 must never be deleted or modified")
			}
			// Reconciliation must keep the ended task unblocked and linked.
			f.s.Tick(context.Background())
			item := f.s.view.Items[0]
			if item.Blocked {
				t.Fatalf("ended task with PR must not be blocked on tick: %v", item.BlockedReason)
			}
			if item.Closed == nil || item.Closed.PRClosed != closePR {
				t.Fatalf("expected PRClosed=%v, got %+v", closePR, item.Closed)
			}
			if item.BranchURL == "" {
				t.Fatalf("expected BranchURL to keep unmerged work linked")
			}
		})
	}
}

func TestCloseTaskWaitsForConfirmedRunStopAndSurvivesRestart(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.worker.hold = true
	f.worker.stopWait = true
	f.until(t, func() bool { return len(f.worker.req) == 1 })

	code, body := postClose(t, f, "12", map[string]any{"outcome": "cancelled"})
	if code != 409 {
		t.Fatalf("expected 409 when run stop not confirmed, got %d: %v", code, body)
	}
	if f.f.i.State != "open" {
		t.Fatalf("issue must stay open while run stop is unconfirmed, got %q", f.f.i.State)
	}
	f.s.viewMu.RLock()
	item := f.s.view.Items[0]
	f.s.viewMu.RUnlock()
	if item.Closing == nil || item.Closing.StopConfirmed || item.Closing.Error == "" {
		t.Fatalf("expected unconfirmed closing state with error, got %+v", item.Closing)
	}
	if item.WorkStatus == nil || item.WorkStatus.State != "waiting" || item.WorkStatus.WaitKind != "stop" {
		t.Fatalf("expected work_status waiting/stop, got %+v", item.WorkStatus)
	}

	// Simulate dispatcher restart: close state lock and reopen a fresh Service.
	_ = f.s.Close()
	f.start(t)

	// Now allow the runner to confirm stop.
	f.worker.stopWait = false
	f.s.Tick(context.Background())

	if f.f.i.State != "closed" || f.f.i.StateReason != "not_planned" {
		t.Fatalf("expected restarted dispatcher to finish close, got state=%q reason=%q", f.f.i.State, f.f.i.StateReason)
	}
	f.s.mu.Lock()
	rec := f.s.state.data.Items[key(testRepo, 12)]
	f.s.mu.Unlock()
	if rec.Active != nil || rec.Closing != nil || rec.Closed == nil || rec.Closed.Outcome != "cancelled" {
		t.Fatalf("expected active=nil closing=nil closed=cancelled after restart, got active=%v closing=%v closed=%+v", rec.Active, rec.Closing, rec.Closed)
	}
}

func TestFinishWithoutStaging(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.until(t, func() bool { return f.f.prCreated == 1 })
	f.f.prMerged = true
	f.s.mu.Lock()
	proj := f.s.projects[testRepo]
	proj.DeployActor = ""
	f.s.projects[testRepo] = proj
	f.s.mu.Unlock()
	f.s.Tick(context.Background())
	f.s.Tick(context.Background())

	// Cancelled with without_staging must be refused.
	if code, _ := postClose(t, f, "12", map[string]any{"outcome": "cancelled", "without_staging": true}); code != 400 {
		t.Fatalf("expected 400 for cancelled+without_staging, got %d", code)
	}
	// Completed with without_staging succeeds.
	code, body := postClose(t, f, "12", map[string]any{"outcome": "completed", "without_staging": true})
	if code != 200 {
		t.Fatalf("finish without staging returned %d: %v", code, body)
	}
	if f.f.i.State != "closed" || f.f.i.StateReason != "completed" {
		t.Fatalf("expected closed/completed, got %q/%q", f.f.i.State, f.f.i.StateReason)
	}
	if !slices.ContainsFunc(f.f.i.Labels, func(l label) bool { return l.Name == "stage:done" }) {
		t.Fatalf("expected stage:done label, got %+v", f.f.i.Labels)
	}
	f.s.Tick(context.Background())
	item := f.s.view.Items[0]
	if item.Closed == nil || !item.Closed.WithoutStaging || item.Closed.Outcome != "completed" {
		t.Fatalf("expected Closed.WithoutStaging=true, got %+v", item.Closed)
	}
}

func TestFinishWithoutStagingRefusedWhenDeployConfigured(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.until(t, func() bool { return f.f.prCreated == 1 })
	f.f.prMerged = true
	f.s.Tick(context.Background())

	code, _ := postClose(t, f, "12", map[string]any{"outcome": "completed", "without_staging": true})
	if code != 409 {
		t.Fatalf("expected 409 when deploy_actor is configured, got %d", code)
	}
}

func TestWorkStatusDistinguishesRunningWaitingAndBlocked(t *testing.T) {
	f := newFixture(t)
	now := time.Now().UTC().Add(-10 * time.Minute)
	f.s.projects[testRepo] = Project{Repo: testRepo, DeployActor: ""}

	cases := []struct {
		name      string
		stage     string
		item      board.Item
		rec       *record
		wantState string
		wantKind  string
	}{
		{
			name:      "running agent",
			stage:     "in-progress",
			item:      board.Item{Repo: testRepo, Stage: "in-progress", StageSince: now, Run: &board.Run{State: "running", StartedAt: now}},
			wantState: "running",
		},
		{
			name:      "queued is waiting not running",
			stage:     "in-progress",
			item:      board.Item{Repo: testRepo, Stage: "in-progress", StageSince: now, Run: &board.Run{State: "queued", StartedAt: now}},
			wantState: "waiting",
			wantKind:  "queued",
		},
		{
			name:      "waiting for owner approval",
			stage:     "refining",
			item:      board.Item{Repo: testRepo, Stage: "refining", StageSince: now, OwnerAction: ptr("approve_spec")},
			wantState: "waiting",
			wantKind:  "owner",
		},
		{
			name:      "waiting for owner merge",
			stage:     "pull-request",
			item:      board.Item{Repo: testRepo, Stage: "pull-request", StageSince: now, PR: &board.PR{Number: 12, Checks: "passing"}},
			wantState: "waiting",
			wantKind:  "owner",
		},
		{
			name:      "waiting for CI",
			stage:     "review",
			item:      board.Item{Repo: testRepo, Stage: "review", StageSince: now, PR: &board.PR{Number: 12, Checks: "pending"}},
			wantState: "waiting",
			wantKind:  "ci",
		},
		{
			name:      "waiting for the owner: no staging environment to publish to",
			stage:     "staging",
			item:      board.Item{Repo: testRepo, Stage: "staging", StageSince: now, Merged: true},
			wantState: "waiting",
			wantKind:  "owner",
		},
		{
			name:      "waiting for slot",
			stage:     "ready",
			item:      board.Item{Repo: testRepo, Stage: "ready", StageSince: now},
			rec:       &record{Waiting: now},
			wantState: "waiting",
			wantKind:  "slot",
		},
		{
			name:      "blocked",
			stage:     "in-progress",
			item:      board.Item{Repo: testRepo, Stage: "in-progress", StageSince: now, Blocked: true},
			wantState: "blocked",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ws := f.s.computeWorkStatus(card{repo: testRepo, issue: issue{State: "open", Updated: now}}, tc.rec, tc.item)
			if ws.State != tc.wantState || ws.WaitKind != tc.wantKind {
				t.Fatalf("got state=%q kind=%q, want state=%q kind=%q (label=%q)", ws.State, ws.WaitKind, tc.wantState, tc.wantKind, ws.Label)
			}
			if ws.Since.IsZero() {
				t.Fatalf("expected non-zero Since for %+v", ws)
			}
		})
	}
}

func TestReopenedIssueClearsClosedAndRequiresNewApproval(t *testing.T) {
	f := newFixture(t)
	// Approve feature in ready, then close it as cancelled, then reopen it on GitHub.
	f.f.labels([]string{"stage:ready", "type:feature"}, testOwner)
	f.f.i.Body = "Spec body" + specMarker + "## Specification\nPlan\n## Acceptance criteria\n- Done\n"
	f.s.mu.Lock()
	f.s.record(testRepo, 12).Readiness = &readinessState{
		State: board.ReadinessReady, Digest: contentVersion(f.f.i), CheckedTitle: f.f.i.Title, CheckedBody: f.f.i.Body, UpdatedAt: utcNow(),
	}
	_ = f.s.save()
	f.s.mu.Unlock()
	f.s.Tick(context.Background())

	code, body := postClose(t, f, "12", map[string]any{"outcome": "cancelled"})
	if code != 200 {
		t.Fatalf("close returned %d: %v", code, body)
	}
	// Simulate owner reopening the issue on GitHub without re-approving.
	f.f.i.State = "open"
	f.f.i.StateReason = ""
	f.f.i.Updated = utcNow()

	f.s.Tick(context.Background())
	// Re-read after block label write so board view reflects GitHub's blocked label.
	f.s.Tick(context.Background())

	item := f.s.view.Items[0]
	if item.Closed != nil {
		t.Fatalf("reopened issue must clear Closed, got %+v", item.Closed)
	}
	if item.WorkStatus != nil && item.WorkStatus.State == "closed" {
		t.Fatalf("reopened issue must not appear closed, got %+v", item.WorkStatus)
	}
	if len(f.worker.req) != 0 {
		t.Fatalf("reopened feature must not start an agent under its old approval: %+v", f.worker.req)
	}
	if !item.Blocked {
		t.Fatalf("expected reopened feature in ready without fresh approval to block for approval")
	}
}

func TestCloseDuringPublishRecordsPublishedPRBeforeClosing(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.worker.hold = true
	f.until(t, func() bool { return len(f.worker.req) == 1 })

	// Simulate an Engineer run that already pushed a commit and opened PR #13 during phase "publish".
	runID := f.worker.req[0].ID
	ck := f.s.checkout(card{repo: testRepo}, runID)
	testGit(t, ck.private, "init")
	testGit(t, ck.private, "commit", "--allow-empty", "-m", "work")
	commit := testGit(t, ck.private, "rev-parse", "HEAD")
	testGit(t, f.f.dir, "fetch", ck.private, "HEAD:refs/heads/factory/12")
	f.f.prCreated = 1
	f.f.prDraft = true

	f.s.mu.Lock()
	r := f.s.state.data.Items[key(testRepo, 12)]
	r.Active.Phase = "publish"
	r.Active.Commit = commit
	_ = f.s.save()
	f.s.mu.Unlock()

	code, body := postClose(t, f, "12", map[string]any{"outcome": "cancelled", "close_pr": false})
	if code != 200 {
		t.Fatalf("close during publish returned %d: %v", code, body)
	}
	f.s.mu.Lock()
	r = f.s.state.data.Items[key(testRepo, 12)]
	f.s.mu.Unlock()
	if r.Pull != 13 || r.Head != commit {
		t.Fatalf("expected published PR #13 and head %s to be recorded before closing, got pull=%d head=%s", commit, r.Pull, r.Head)
	}
	f.s.Tick(context.Background())
	item := f.s.view.Items[0]
	if item.PR == nil || item.PR.Number != 13 {
		t.Fatalf("expected closed item to link PR #13, got %+v", item.PR)
	}
}

func TestCloseDuringReturnedDropsCleanly(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.worker.hold = true
	f.until(t, func() bool { return len(f.worker.req) == 1 })

	f.s.mu.Lock()
	r := f.s.state.data.Items[key(testRepo, 12)]
	r.Active.Phase = "returned"
	_ = f.s.save()
	f.s.mu.Unlock()

	code, body := postClose(t, f, "12", map[string]any{"outcome": "cancelled"})
	if code != 200 {
		t.Fatalf("close during returned failed: %d %v", code, body)
	}
	if f.f.i.State != "closed" {
		t.Fatalf("expected issue closed, got %q", f.f.i.State)
	}
}

func TestCloseWithoutStagingRevalidatesAfterRunnerStop(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.until(t, func() bool { return f.f.prCreated == 1 })
	f.f.prMerged = true
	f.s.mu.Lock()
	proj := f.s.projects[testRepo]
	proj.DeployActor = ""
	f.s.projects[testRepo] = proj
	f.s.mu.Unlock()
	f.s.Tick(context.Background())
	f.s.Tick(context.Background())

	// Put a synthetic active run whose DELETE configures deploy_actor during the wait.
	f.s.mu.Lock()
	r := f.s.state.data.Items[key(testRepo, 12)]
	r.Active = &execution{ID: "runrecheck0000000000000001", Role: "engineer", Phase: "running"}
	r.Runs = append(r.Runs, board.Run{ID: r.Active.ID, Role: "engineer", State: "running", StartedAt: utcNow()})
	_ = f.s.save()
	f.s.mu.Unlock()
	f.worker.results["runrecheck0000000000000001"] = result{State: "running"}
	origHook := f.worker.onDelete
	f.worker.onDelete = func() {
		f.s.mu.Lock()
		p := f.s.projects[testRepo]
		p.DeployActor = "deploy[bot]"
		f.s.projects[testRepo] = p
		f.s.mu.Unlock()
	}
	t.Cleanup(func() { f.worker.onDelete = origHook })

	code, _ := postClose(t, f, "12", map[string]any{"outcome": "completed", "without_staging": true})
	if code != 409 {
		t.Fatalf("expected 409 when deploy_actor appears during runner stop, got %d", code)
	}
	if f.f.i.State != "open" {
		t.Fatalf("issue must stay open when without_staging becomes invalid, got %q", f.f.i.State)
	}
}
