package dispatch

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

func patchEdit(t *testing.T, f *fixture, body map[string]any) (int, board.Item, string) {
	t.Helper()
	raw, _ := json.Marshal(body)
	w := httpFixture(f, "PATCH", "/api/v1/items/"+testRepo+"/12", string(raw), closeLogin(t, f), true)
	var item board.Item
	if w.Code == http.StatusOK || w.Code == http.StatusAccepted {
		if err := json.Unmarshal(w.Body.Bytes(), &item); err != nil {
			t.Fatalf("decode edit item: %v (%s)", err, w.Body.String())
		}
	}
	return w.Code, item, w.Body.String()
}

func countHistoryKind(t *testing.T, f *fixture, kind string) int {
	t.Helper()
	events, err := f.s.state.db.History(context.Background(), key(testRepo, 12), 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, ev := range events {
		if ev.Kind == kind {
			n++
		}
	}
	return n
}

func agentLeadJSONWithReadiness(t *testing.T, specPath, specMD *string, check map[string]any) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(leadJSONWithReadiness(t, specPath, specMD, check, nil)), &m); err != nil {
		t.Fatal(err)
	}
	m["division_reason"] = "A tarefa é pequena e sequencial, então um agente resolve tudo."
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestReadinessSendBackEditRefineAnswerAndResume(t *testing.T) {
	f := newAgentFixture(t)
	f.f.labels([]string{"type:feature", "stage:ready"}, testOwner)
	f.f.i.Body = "## Problem\nExport customer report.\n" + specMarker + "## Specification\nInitial spec.\n\n## Acceptance criteria\n- Export works\n"
	specVer := contentVersion(f.f.i)
	r := f.s.record(testRepo, 12)
	r.LeadDone = true
	r.ReadyDigest = specVer
	r.ReadyAt = utcNow()
	r.Readiness = &readinessState{
		State:         board.ReadinessReady,
		Digest:        specVer,
		Rounds:        1,
		Check:         &board.ReadinessCheck{Goal: "ok", Criteria: "ok", Verification: "ok", AccessAndData: "ok", Dependencies: "ok", Risks: "ok", Size: "ok", Checked: []string{"AGENTS.md"}},
		NotifiedRound: 1,
		CheckedTitle:  f.f.i.Title,
		CheckedBody:   f.f.i.Body,
		UpdatedAt:     utcNow(),
	}
	if err := f.s.save(); err != nil {
		t.Fatal(err)
	}

	engBlocked := `{"role":"engineer","summary":"Need export format","blocked":true,"blocked_reason":"Missing export file format (CSV or JSON).","risks":[],"tests_run":[]}`
	specPath := "specs/export.md"
	specMD := "Implement export using the owner decision."
	leadAsk := agentLeadJSONWithReadiness(t, nil, nil, questionCheckMap(
		map[string]any{"id": "q-format", "topic": "criteria", "question": "Which export format is required?", "options": []string{"CSV", "JSON"}},
	))
	leadPass := agentLeadJSONWithReadiness(t, &specPath, &specMD, readyCheckMap("AGENTS.md", "github_read: issues"))
	f.agents.script(cliClaude, step{summary: engBlocked}, step{summary: engineerOutput})
	f.agents.script(cliHermes, step{summary: leadAsk}, step{summary: leadPass})

	// 1. Engineer runs and blocks for missing information.
	f.until(t, func() bool {
		rec := f.record12()
		return len(f.ran("engineer")) == 1 && rec != nil && rec.Active == nil && f.blocked()
	})

	// 2. Owner sends task back to Refinamento with a reason.
	code, item, body := postReturn(t, f.fixture, map[string]any{
		"from":   "in-progress",
		"to":     "refining",
		"reason": "Define export format before implementing.",
	})
	if code != http.StatusOK || item.Stage != "refining" || !item.OwnerTurn || item.Round != 2 {
		t.Fatalf("return to refining: %d %+v %s", code, item, body)
	}
	r = f.record12()
	if r.Readiness == nil || r.Readiness.State != board.ReadinessChecking || r.Readiness.Rounds != 0 || r.Readiness.NotifiedRound != 0 || !r.Readiness.AutoReady {
		t.Fatalf("expected fresh readiness state after return, got %+v", r.Readiness)
	}
	// Lead must wait while OwnerTurn is true.
	f.ticks(2)
	if len(f.ran("lead")) != 0 {
		t.Fatalf("Lead ran before refine while OwnerTurn=true")
	}

	// 3. Owner edits task text while OwnerTurn is true.
	curVer := contentVersion(f.f.i)
	newDesc := "## Problem\nExport customer report for billing.\n"
	code, _, body = patchEdit(t, f.fixture, map[string]any{
		"content_version": curVer,
		"description":     newDesc,
	})
	if code != http.StatusOK {
		t.Fatalf("edit failed: %d %s", code, body)
	}
	if !f.record12().OwnerTurn {
		t.Fatal("edit in refining should keep OwnerTurn=true")
	}

	// 4. Owner calls refine; Lead runs and asks a readiness question.
	code, item, body = postRefine(t, f.fixture, `{"note":"Prefer small scope."}`)
	if code != http.StatusAccepted || item.OwnerTurn {
		t.Fatalf("refine failed: %d %+v %s", code, item, body)
	}
	f.until(t, func() bool {
		rec := f.record12()
		return len(f.ran("lead")) == 1 && rec != nil && rec.Active == nil && rec.Readiness != nil && rec.Readiness.State == board.ReadinessQuestions
	})
	// Refining while readiness questions are open must be refused.
	r = f.record12()
	r.OwnerTurn = true
	if err := f.s.save(); err != nil {
		t.Fatal(err)
	}
	code, _, body = postRefine(t, f.fixture, `{}`)
	if code != http.StatusConflict || !strings.Contains(body, "perguntas abertas") {
		t.Fatalf("refine with open questions should be refused with 409, got %d %s", code, body)
	}
	r.OwnerTurn = false
	if err := f.s.save(); err != nil {
		t.Fatal(err)
	}

	// Verify NotifiedRound was reset on return so round 2 can notify again.
	if f.record12().Readiness.Rounds != 1 || f.record12().Readiness.NotifiedRound != 0 {
		t.Fatalf("expected readiness round=1 notified=0 before notice, got %+v", f.record12().Readiness)
	}

	// 5. Owner answers the readiness question.
	ansBody, _ := json.Marshal(map[string]any{
		"content_version": contentVersion(f.f.i),
		"answers":         []map[string]string{{"id": "q-format", "answer": "CSV UTF-8 with header row"}},
	})
	w := httpFixture(f.fixture, "POST", "/api/v1/items/"+testRepo+"/12/readiness/answers", string(ansBody), closeLogin(t, f.fixture), true)
	if w.Code != http.StatusOK {
		t.Fatalf("answers failed: %d %s", w.Code, w.Body.String())
	}

	// 6. Lead runs again, passes readiness, and feature waits for owner approval.
	f.until(t, func() bool {
		rec := f.record12()
		return len(f.ran("lead")) == 2 && rec != nil && rec.Active == nil && rec.Readiness != nil && rec.Readiness.State == board.ReadinessReady
	})
	if !f.current("refining") {
		t.Fatalf("feature must wait for owner approval in refining, labels=%v", f.f.i.Labels)
	}
	if !strings.Contains(f.f.i.Body, "CSV UTF-8 with header row") {
		t.Fatalf("published spec missing owner decision:\n%s", f.f.i.Body)
	}

	// Verify history events appeared exactly once each.
	for _, kind := range []string{"readiness_questions", "readiness_answered", "readiness_ready"} {
		if got := countHistoryKind(t, f.fixture, kind); got != 1 {
			t.Errorf("history event %q count = %d, want 1", kind, got)
		}
	}

	// 7. Owner approves and moves to ready; Engineer runs with updated text and owner answer.
	moveBody, _ := json.Marshal(map[string]any{
		"from":            "refining",
		"to":              "ready",
		"content_version": contentVersion(f.f.i),
	})
	w = httpFixture(f.fixture, "POST", "/api/v1/items/"+testRepo+"/12/move", string(moveBody), closeLogin(t, f.fixture), true)
	if w.Code != http.StatusOK {
		t.Fatalf("approve move failed: %d %s", w.Code, w.Body.String())
	}
	f.until(t, func() bool {
		return len(f.ran("engineer")) == 2
	})
	engPrompt := f.lastPrompt("engineer")
	for _, want := range []string{"Export customer report for billing", "CSV UTF-8 with header row"} {
		if !strings.Contains(engPrompt, want) {
			t.Errorf("second Engineer prompt missing %q:\n%s", want, engPrompt)
		}
	}
}

func TestReadinessLegacyRecordSentBackRunsCheck(t *testing.T) {
	for _, dest := range []string{"refining", "backlog"} {
		t.Run(dest, func(t *testing.T) {
			f := newFixture(t)
			f.f.labels([]string{"type:bug", "stage:in-progress"}, testOwner)
			f.f.i.Body = "## Problem\nLegacy bug fix.\n"
			rec := f.s.record(testRepo, 12)
			rec.ReadyDigest = contentVersion(f.f.i)
			rec.Runs = []board.Run{{ID: "old-eng", Role: "engineer", State: "failed", StartedAt: utcNow().Add(-time.Hour)}}
			if !isLegacyExempt(rec) {
				t.Fatal("precondition: old record without Readiness should be legacy exempt")
			}
			if err := f.s.save(); err != nil {
				t.Fatal(err)
			}

			var leadCalls atomic.Int32
			shortBug := leadJSONWithReadiness(t, nil, nil, readyCheckMap("README.md"), nil)
			f.worker.serveOverride = func(req runRequest) result {
				if req.Role == "lead" {
					leadCalls.Add(1)
					return result{State: "succeeded", Provider: "anthropic", Model: "fixture", UsageKnown: true, Input: 100, Output: 50, Summary: shortBug}
				}
				return result{State: "succeeded", Provider: "openai-codex", Model: "fixture", UsageKnown: true, Input: 100, Output: 50, Summary: engineerOutput}
			}

			code, item, body := postReturn(t, f, map[string]any{
				"from":   "in-progress",
				"to":     dest,
				"reason": "Needs a fresh check before retrying.",
			})
			if code != http.StatusOK || item.Stage != dest {
				t.Fatalf("return to %s: %d %+v %s", dest, code, item, body)
			}
			rec = f.record12()
			if rec.Readiness == nil || rec.Readiness.State != board.ReadinessChecking || !rec.Readiness.AutoReady {
				t.Fatalf("expected fresh checking Readiness after return to %s, got %+v", dest, rec.Readiness)
			}
			if isLegacyExempt(rec) {
				t.Fatalf("returned legacy task must no longer be exempt from readiness check")
			}

			if dest == "refining" {
				code, _, body = postRefine(t, f, `{}`)
				if code != http.StatusAccepted {
					t.Fatalf("refine failed: %d %s", code, body)
				}
			} else {
				f.f.labels([]string{"type:bug", "stage:refining"}, testOwner)
			}

			f.until(t, func() bool {
				return leadCalls.Load() == 1 && (f.current("ready") || f.current("in-progress") || f.current("review"))
			})
			if f.record12().Readiness.State != board.ReadinessReady {
				t.Fatalf("expected readiness=ready after Lead ran, got %+v", f.record12().Readiness)
			}
		})
	}
}

func TestReadinessEditClosesQuestionsAndInvalidatesOnce(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"type:bug", "stage:refining"}, testOwner)
	f.f.i.Body = "## Problem\nInitial bug text.\n"
	ver := contentVersion(f.f.i)
	rec := f.s.record(testRepo, 12)
	rec.Readiness = &readinessState{
		State:        board.ReadinessQuestions,
		Digest:       ver,
		Rounds:       1,
		Questions:    []board.ReadinessQuestion{{ID: "q-goal", Topic: "goal", Question: "What is the expected behavior?"}},
		CheckedTitle: f.f.i.Title,
		CheckedBody:  f.f.i.Body,
		UpdatedAt:    utcNow(),
	}
	if err := f.s.save(); err != nil {
		t.Fatal(err)
	}

	// Owner edits via PATCH while questions are open; hold Lead by pausing project so we can inspect intermediate state.
	f.s.mu.Lock()
	_, _, err := f.s.projectStore.setPaused(testRepo, true)
	f.s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	code, item, body := patchEdit(t, f, map[string]any{
		"content_version": ver,
		"description":     "## Problem\nUpdated bug text with expected behavior.\n",
	})
	if code != http.StatusOK {
		t.Fatalf("edit failed: %d %s", code, body)
	}
	if item.Readiness == nil || item.Readiness.State != board.ReadinessChecking || item.Readiness.OpenQuestions != 0 {
		t.Fatalf("expected open questions closed after edit, got %+v", item.Readiness)
	}
	// Run extra ticks: readiness_invalidated must NOT be emitted a second time.
	for range 3 {
		f.s.Tick(context.Background())
	}
	if got := countHistoryKind(t, f, "readiness_invalidated"); got != 1 {
		t.Fatalf("readiness_invalidated count = %d, want 1", got)
	}
	if f.record12().Readiness.ChangedDiff == "" {
		t.Fatal("expected ChangedDiff to be recorded for next Lead run")
	}
}

func TestReadinessAnswersRefusedForTerminalOrReturningStates(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*record)
	}{
		{"archived", func(r *record) { r.Archived = &itemArchive{At: utcNow()} }},
		{"deleting", func(r *record) { r.Deleting = &pendingDelete{At: utcNow()} }},
		{"closing", func(r *record) { r.Closing = &itemClosing{Outcome: closeOutcomeCancelled} }},
		{"closed", func(r *record) { r.Closed = &itemClosure{Outcome: closeOutcomeCancelled} }},
		{"returning", func(r *record) {
			r.ReturnIntent = &returnIntent{Kind: returnKindOwner, From: "refining", To: "backlog"}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.f.labels([]string{"type:bug", "stage:refining"}, testOwner)
			ver := contentVersion(f.f.i)
			rec := f.s.record(testRepo, 12)
			rec.Readiness = &readinessState{
				State:     board.ReadinessQuestions,
				Digest:    ver,
				Rounds:    1,
				Questions: []board.ReadinessQuestion{{ID: "q-goal", Topic: "goal", Question: "What?"}},
			}
			tc.setup(rec)
			if err := f.s.save(); err != nil {
				t.Fatal(err)
			}
			c := card{valid: true, repo: testRepo, issue: f.f.i, item: board.Item{Repo: testRepo, Number: 12, Stage: "refining"}}
			item, _ := f.s.entry(c)
			if item.OwnerAction != nil && *item.OwnerAction == "answer_readiness" {
				t.Fatalf("%s: OwnerAction must not be answer_readiness", tc.name)
			}
			_, err := f.s.submitReadinessAnswersLocked(context.Background(), c, rec, ver, []readinessAnswerInput{{ID: "q-goal", Answer: "ok"}}, sourceDashboard)
			if err == nil || err.status != http.StatusConflict {
				t.Fatalf("%s: expected 409 refusing answers, got %+v", tc.name, err)
			}
		})
	}
}
