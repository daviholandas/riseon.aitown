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

func TestFullFlowBlockedEngineerReturnEditRefineApproveRerun(t *testing.T) {
	f := newAgentFixture(t)
	f.until(t, func() bool { return f.record12() != nil && f.record12().LeadDone && f.record12().Active == nil })
	f.f.labelStage("ready", testOwner)
	f.agents.script(cliClaude, step{summary: `{"role":"engineer","blocked":true,"blocked_reason":"Missing CSV delimiter","summary":"Stopped awaiting delimiter.","risks":[],"tests_run":[]}`})
	f.until(t, func() bool { return f.blocked() && f.current("in-progress") })

	// 1. Send back to Refinamento: Lead must wait (OwnerTurn).
	code, retItem, body := postReturn(t, f.fixture, map[string]any{
		"from":   "in-progress",
		"to":     "refining",
		"reason": "Specify CSV delimiter before implementing.",
	})
	if code != 200 || retItem.Stage != "refining" || !retItem.OwnerTurn || retItem.Blocked || retItem.Round != 2 {
		t.Fatalf("return: %d %+v %s", code, retItem, body)
	}
	leadBefore := len(f.ran("lead"))
	f.ticks(2)
	if len(f.ran("lead")) != leadBefore {
		t.Fatalf("Lead ran before refine: %d -> %d", leadBefore, len(f.ran("lead")))
	}

	// 2. Edit while OwnerTurn: succeeds and keeps OwnerTurn=true so owner can finish editing first.
	newDesc := "Export report as CSV using semicolon delimiter."
	w := httpFixture(f.fixture, http.MethodPatch, "/api/v1/items/"+testRepo+"/12", mustJSON(t, map[string]any{
		"content_version": retItem.ContentVersion,
		"title":           "Export CSV (semicolon)",
		"description":     newDesc,
	}), closeLogin(t, f.fixture), true)
	if w.Code != 200 {
		t.Fatalf("edit during OwnerTurn: %d %s", w.Code, w.Body.String())
	}
	var edited board.Item
	if err := json.Unmarshal(w.Body.Bytes(), &edited); err != nil {
		t.Fatal(err)
	}
	if !edited.OwnerTurn {
		t.Fatalf("expected OwnerTurn to remain true after edit in refining: %+v", edited)
	}
	f.ticks(2)
	if len(f.ran("lead")) != leadBefore {
		t.Fatalf("Lead ran after edit before refine: %d -> %d", leadBefore, len(f.ran("lead")))
	}

	// 3. Refine releases the Lead with the edited text, return reason, summary, and optional note.
	code, refItem, rbody := postRefine(t, f.fixture, `{"note":"Include header row."}`)
	if code != 202 || refItem.OwnerTurn {
		t.Fatalf("refine: %d %+v %s", code, refItem, rbody)
	}
	updatedSpec := strings.Replace(agentSpecOutput, "Plan the change", "Export CSV using semicolon delimiter with header row", 1)
	f.agents.script(cliHermes, step{summary: updatedSpec})
	f.until(t, func() bool { return len(f.ran("lead")) == leadBefore+1 && f.record12().LeadDone })
	leadPrompt := f.lastPrompt("lead")
	for _, want := range []string{"Export report as CSV using semicolon delimiter.", "Specify CSV delimiter before implementing.", "Include header row.", "Missing CSV delimiter"} {
		if !strings.Contains(leadPrompt, want) {
			t.Errorf("lead prompt missing %q:\n%s", want, leadPrompt)
		}
	}

	// 4. Approve the updated specification and run Engineer again with the new text.
	curVersion := contentVersion(f.f.i)
	mw := httpFixture(f.fixture, http.MethodPost, "/api/v1/items/"+testRepo+"/12/move", mustJSON(t, map[string]any{
		"from":            "refining",
		"to":              "ready",
		"content_version": curVersion,
	}), closeLogin(t, f.fixture), true)
	if mw.Code != 200 {
		t.Fatalf("approve move: %d %s", mw.Code, mw.Body.String())
	}
	f.agents.script(cliClaude, step{summary: `{"role":"engineer","summary":"Done with semicolon CSV.","risks":[],"tests_run":[]}`})
	engBefore := len(f.ran("engineer"))
	f.until(t, func() bool { return len(f.ran("engineer")) >= engBefore+1 && f.current("review") })
	if !strings.Contains(f.lastPrompt("engineer"), "semicolon delimiter") {
		t.Fatalf("Engineer prompt did not include updated text:\n%s", f.lastPrompt("engineer"))
	}
	// History has one returned event (no duplicate moved/unblocked for the return step), one edited, one refine_requested.
	events, err := f.s.state.db.History(context.Background(), key(testRepo, 12), 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	var returnedCount, editedCount, refineCount, dupMovedReturn int
	for _, e := range events {
		switch e.Kind {
		case "returned":
			returnedCount++
		case "edited":
			editedCount++
		case "refine_requested":
			refineCount++
		case "moved":
			if e.From == "in-progress" && e.To == "refining" {
				dupMovedReturn++
			}
		}
	}
	if returnedCount != 1 || editedCount != 1 || refineCount != 1 || dupMovedReturn != 0 {
		t.Fatalf("unexpected history counts: returned=%d edited=%d refine=%d dupMovedReturn=%d", returnedCount, editedCount, refineCount, dupMovedReturn)
	}
}

func TestEditInProntoAutoRunsLeadWithoutWaitingAndNoDuplicateMove(t *testing.T) {
	f := newAgentFixture(t)
	f.until(t, func() bool { return f.record12() != nil && f.record12().LeadDone && f.record12().Active == nil })
	// Pause project before approving into Pronto so the Engineer does not start before editing.
	f.s.mu.Lock()
	f.s.projectStore.data.Projects[0].Paused = true
	f.s.mu.Unlock()
	mw := httpFixture(f.fixture, http.MethodPost, "/api/v1/items/"+testRepo+"/12/move", mustJSON(t, map[string]any{
		"from":            "refining",
		"to":              "ready",
		"content_version": contentVersion(f.f.i),
	}), closeLogin(t, f.fixture), true)
	if mw.Code != 200 {
		t.Fatalf("move to ready: %d %s", mw.Code, mw.Body.String())
	}

	leadBefore := len(f.ran("lead"))
	w := httpFixture(f.fixture, http.MethodPatch, "/api/v1/items/"+testRepo+"/12", mustJSON(t, map[string]any{
		"content_version": contentVersion(f.f.i),
		"description":     "Edited description while in Pronto.",
	}), closeLogin(t, f.fixture), true)
	if w.Code != 200 {
		t.Fatalf("edit in ready: %d %s", w.Code, w.Body.String())
	}
	var item board.Item
	_ = json.Unmarshal(w.Body.Bytes(), &item)
	if item.Stage != "refining" || item.OwnerTurn {
		t.Fatalf("expected refining with OwnerTurn=false after edit in Pronto: %+v", item)
	}
	// Unpause project: Lead must run automatically on the edited text without waiting for POST .../refine.
	f.s.mu.Lock()
	f.s.projectStore.data.Projects[0].Paused = false
	f.s.mu.Unlock()
	f.agents.script(cliHermes, step{summary: agentSpecOutput})
	f.until(t, func() bool { return len(f.ran("lead")) == leadBefore+1 && f.record12().LeadDone })
	if !strings.Contains(f.lastPrompt("lead"), "Edited description while in Pronto.") {
		t.Fatalf("Lead did not receive edited description:\n%s", f.lastPrompt("lead"))
	}
	events, err := f.s.state.db.History(context.Background(), key(testRepo, 12), 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	var editedCount, dupMoved int
	for _, e := range events {
		if e.Kind == "edited" && e.From == "ready" && e.To == "refining" {
			editedCount++
		}
		if e.Kind == "moved" && e.From == "ready" && e.To == "refining" {
			dupMoved++
		}
	}
	if editedCount != 1 || dupMoved != 0 {
		t.Fatalf("expected 1 edited and 0 moved for ready->refining edit, got edited=%d moved=%d", editedCount, dupMoved)
	}
}

func TestReturnExcludesArchiveDeleteCloseEditAndViceVersa(t *testing.T) {
	f := newFixture(t)
	f.f.labelStage("review", testOwner)
	f.s.Tick(context.Background())

	// While returning, archive/delete/close/edit must all be refused with 409, and allowed lists are empty.
	f.s.mu.Lock()
	rec := f.s.record(testRepo, 12)
	rec.ReturnIntent = &returnIntent{Kind: returnKindOwner, From: "review", To: "refining", Reason: "in flight", At: utcNow()}
	rec.Return = returnKindOwner
	f.s.mu.Unlock()

	c := card{valid: true, issue: f.f.i, item: board.Item{Stage: "review"}}
	if got := allowedReturns(c, rec); len(got) != 0 {
		t.Fatalf("expected no allowed returns while returning, got %v", got)
	}
	if got := allowedActions(c, rec); len(got) != 0 {
		t.Fatalf("expected no allowed actions while returning, got %v", got)
	}

	cookie := closeLogin(t, f)
	if w := httpFixture(f, http.MethodPost, "/api/v1/items/"+testRepo+"/12/archive", `{}`, cookie, true); w.Code != 409 {
		t.Fatalf("archive while returning: %d %s", w.Code, w.Body.String())
	}
	if w := httpFixture(f, http.MethodDelete, "/api/v1/items/"+testRepo+"/12", mustJSON(t, map[string]any{"content_version": contentVersion(f.f.i), "confirm": "12"}), cookie, true); w.Code != 409 {
		t.Fatalf("delete while returning: %d %s", w.Code, w.Body.String())
	}
	if code, _ := postClose(t, f, "12", map[string]any{"outcome": "cancelled"}); code != 409 {
		t.Fatalf("close while returning: %d", code)
	}
	if w := httpFixture(f, http.MethodPatch, "/api/v1/items/"+testRepo+"/12", mustJSON(t, map[string]any{"content_version": contentVersion(f.f.i), "title": "New"}), cookie, true); w.Code != 409 {
		t.Fatalf("edit while returning: %d %s", w.Code, w.Body.String())
	}

	// While archived, deleting, or closing, return must be refused and AllowedReturns/AllowedActions empty.
	for name, set := range map[string]func(*record){
		"archived": func(r *record) { r.Archived = &itemArchive{At: utcNow(), Item: board.Item{Repo: testRepo, Number: 12}} },
		"deleting": func(r *record) { r.Deleting = &pendingDelete{At: utcNow(), Stage: "review"} },
		"closing":  func(r *record) { r.Closing = &itemClosing{Outcome: closeOutcomeCancelled, RequestedAt: utcNow()} },
	} {
		t.Run(name, func(t *testing.T) {
			f.s.mu.Lock()
			r := f.s.record(testRepo, 12)
			r.ReturnIntent, r.Return = nil, ""
			r.Archived, r.Deleting, r.Closing = nil, nil, nil
			set(r)
			f.s.mu.Unlock()
			if got := allowedReturns(c, f.s.record(testRepo, 12)); len(got) != 0 {
				t.Fatalf("%s: allowedReturns should be empty, got %v", name, got)
			}
			if got := allowedActions(c, f.s.record(testRepo, 12)); len(got) != 0 {
				t.Fatalf("%s: allowedActions should be empty, got %v", name, got)
			}
			if code, _, body := postReturn(t, f, map[string]any{"from": "review", "to": "refining", "reason": "nope"}); code != 409 {
				t.Fatalf("%s: return should be 409, got %d %s", name, code, body)
			}
		})
	}
}

func TestDeleteRefusesTaskWithMultipleRoundsOrPastRuns(t *testing.T) {
	f := newFixture(t)
	f.f.labelStage("backlog", testOwner)
	f.s.Tick(context.Background())

	f.s.mu.Lock()
	rec := f.s.record(testRepo, 12)
	rec.Rounds = []taskRound{
		{Number: 1, StartedAt: utcNow().Add(-time.Hour), Outcome: "returned"},
		{Number: 2, StartedAt: utcNow(), Origin: &board.RoundOrigin{Reason: "second round", From: "refining", To: "backlog", KeepCode: true}},
	}
	f.s.mu.Unlock()
	if rec.hasEverExecuted() {
		// expected
	} else {
		t.Fatal("task with 2 rounds must report hasEverExecuted() == true")
	}
	if slices.Contains(allowedActions(card{valid: true, issue: f.f.i, item: board.Item{Stage: "backlog"}}, rec), actionDelete) {
		t.Fatal("task with 2 rounds must not allow delete")
	}
	w := httpFixture(f, http.MethodDelete, "/api/v1/items/"+testRepo+"/12", mustJSON(t, map[string]any{
		"content_version": contentVersion(f.f.i),
		"confirm":         "12",
	}), closeLogin(t, f), true)
	if w.Code != 409 {
		t.Fatalf("delete with 2 rounds should return 409, got %d %s", w.Code, w.Body.String())
	}
}

func TestTelegramCombinedButtonsRespectKeyboardLimitsAndNoDuplicates(t *testing.T) {
	s, _, h, api, _ := newTelegramTestService(t)
	s.agentRuntime = unixRunner("/nonexistent")
	p := &panel{t: t, s: s, h: h, api: api, update: 900}
	p.fill("review", 1, func(_ int, item *board.Item) {
		item.AllowedMoves = []string{"refining"}
		item.AllowedReturns = []string{"refining", "in-progress", "backlog"}
		item.AllowedActions = []string{actionEdit, actionArchive}
	})
	ref := itemRef(testRepo, 1)
	screen := p.view("item:" + ref)
	if err := screen.Rows.Validate(); err != nil {
		t.Fatalf("keyboard invalid: %v", err)
	}
	seen := map[string]bool{}
	for _, row := range screen.Rows {
		if len(row) > 2 {
			// Check only action rows (footer may have 3: Voltar, Atualizar, Home).
			isFooter := false
			for _, b := range row {
				if b.View == "home" {
					isFooter = true
				}
			}
			if !isFooter {
				t.Fatalf("action row exceeds 2 buttons: %+v", row)
			}
		}
		for _, b := range row {
			key := b.View + "|" + b.Token + "|" + b.URL
			if b.View != "" || b.Token != "" {
				if seen[key] {
					t.Fatalf("duplicate button callback: %+v", b)
				}
				seen[key] = true
			}
		}
	}
	// Verify all expected controls appear on the combined screen.
	for _, label := range []string{"Mover", "Orientar", "Devolver", "Editar", "Arquivar"} {
		_ = button(t, screen, label)
	}
	// Archive on Telegram must be refused while a return is in progress.
	s.mu.Lock()
	s.record(testRepo, 1).ReturnIntent = &returnIntent{Kind: returnKindOwner, From: "review", To: "refining", Reason: "busy"}
	s.record(testRepo, 1).Return = returnKindOwner
	s.mu.Unlock()
	if reply := s.telegramArchiveAllowed(card{repo: testRepo, issue: issue{Number: 1}}, s.record(testRepo, 1)); reply == nil || !strings.Contains(reply.Text, "devolvida") {
		t.Fatalf("expected telegram archive refusal while returning, got %+v", reply)
	}
}

func TestArchivedTaskWithMultipleRoundsKeepsReturnMetrics(t *testing.T) {
	f := newFixture(t)
	now := utcNow()
	rec := f.s.record(testRepo, 12)
	rec.Rounds = []taskRound{
		{Number: 1, StartedAt: now.Add(-2 * time.Hour), EndedAt: ptr(now.Add(-time.Hour)), Outcome: "returned"},
		{Number: 2, StartedAt: now.Add(-time.Hour), Origin: &board.RoundOrigin{Reason: "second round", From: "review", To: "in-progress", KeepCode: true, Actor: actorOwner, Source: sourceDashboard}},
	}
	rec.Runs = []board.Run{
		{ID: "r1", Role: "engineer", State: "succeeded", Round: 1, StartedAt: now.Add(-90 * time.Minute), FinishedAt: ptr(now.Add(-80 * time.Minute)), InputTokens: 100, OutputTokens: 50},
		{ID: "r2", Role: "engineer", State: "succeeded", Round: 2, StartedAt: now.Add(-40 * time.Minute), FinishedAt: ptr(now.Add(-30 * time.Minute)), InputTokens: 200, OutputTokens: 75},
	}
	f.f.labelStage("done", testOwner)
	f.f.i.State = "closed"
	f.f.i.StateReason = "completed"
	f.s.Tick(context.Background())

	w := httpFixture(f, http.MethodPost, "/api/v1/items/"+testRepo+"/12/archive", `{"reason":"done"}`, closeLogin(t, f), true)
	if w.Code != 200 {
		t.Fatalf("archive: %d %s", w.Code, w.Body.String())
	}
	rep := f.s.report(now.Add(-24*time.Hour), now.Add(time.Hour), testRepo)
	if rep.Operations.Returns != 1 || rep.Operations.ReturnsByFrom["review"] != 1 {
		t.Fatalf("archived task lost return metrics: %+v", rep.Operations)
	}
	if rep.Usage.Runs != 2 || rep.Usage.Total != 425 {
		t.Fatalf("archived task lost run/token metrics: %+v", rep.Usage)
	}
}
