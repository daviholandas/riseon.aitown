package dispatch

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

var agyEntry = AgentEntry{cliAGY, "google", ""}

func readySensitive(f *fixture, issueType string) {
	f.f.labels([]string{"type:" + issueType, "sensitive", "stage:ready"}, testOwner)
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	r := f.s.record(testRepo, 12)
	r.Readiness = &readinessState{
		State:        board.ReadinessReady,
		Digest:       contentVersion(f.f.i),
		CheckedTitle: f.f.i.Title,
		CheckedBody:  f.f.i.Body,
		UpdatedAt:    utcNow(),
	}
	_ = f.s.save()
}

func reviewerAnswer(approved bool, summary string, findings ...string) string {
	var list []map[string]any
	for _, msg := range findings {
		sev := "medium"
		if !approved {
			sev = "high"
		}
		list = append(list, map[string]any{"file": "main.go", "line": 1, "severity": sev, "message": msg, "fix": "Fix it"})
	}
	if list == nil {
		list = []map[string]any{}
	}
	raw, _ := json.Marshal(map[string]any{"role": "reviewer", "summary": summary, "approved": approved, "findings": list})
	return string(raw)
}

func reviewerRuns(runs []board.Run) []board.Run {
	var out []board.Run
	for _, run := range runs {
		if run.Role == "reviewer" {
			out = append(out, run)
		}
	}
	return out
}

func countReviewMarker(reviews []ghReview, runID string) int {
	marker := "<!-- aitown:review:" + runID + " -->"
	n := 0
	for _, v := range reviews {
		if strings.HasPrefix(v.Body, marker) {
			n++
		}
	}
	return n
}

func TestTeamsConfigMigrationAndAPI(t *testing.T) {
	f := newAgentFixture(t)
	// A saved choice without good_at loads unchanged and becomes the team.
	old := `{"roles":{"engineer":{"entries":[{"cli":"claude","provider":"anthropic","model":"claude-sonnet-5-6"},{"cli":"codex","provider":"openai","model":"gpt-6.2-sol"}],"version":2}}}`
	saveDocumentText(t, f.s, agentsDocument, old)
	f.restart(t)

	p := f.payload(t)
	eng := p.role("engineer")
	if eng.Version != 2 || len(eng.Entries) != 2 || eng.Entries[0].AgentEntry != claudeEntry {
		t.Fatalf("migrated engineer team: %+v", eng)
	}
	// Team member sizes: 8 for engineer and reviewer, 4 for lead and housekeeper.
	eightEng := []AgentEntry{
		{cliClaude, "anthropic", "claude-sonnet-5-6"},
		{cliClaude, "anthropic", "claude-opus-5-6"},
		{cliCodex, "openai", "gpt-6.2-sol"},
		{cliCodex, "openai", "gpt-6.3-astra"},
		{cliPi, "zai", "zai/glm-5.4"},
		{cliPi, "zai", "zai/glm-5.3"},
		{cliPi, "minimax", "minimax/MiniMax-M4"},
		{cliAGY, "google", ""},
	}
	if err := ValidateAgentChain("engineer", eightEng); err != nil {
		t.Fatalf("engineer with 8 members rejected: %v", err)
	}
	if err := ValidateAgentChain("reviewer", eightEng); err != nil {
		t.Fatalf("reviewer with 8 members rejected: %v", err)
	}
	nineEng := append(slices.Clone(eightEng), AgentEntry{cliPi, "kilo", "kilo/qwen/qwen3.8-flash"})
	if err := ValidateAgentChain("engineer", nineEng); err == nil {
		t.Fatal("engineer with 9 members should fail")
	}
	fiveLead := []AgentEntry{
		{cliHermes, "zai", "glm-5.4"},
		{cliHermes, "zai", "glm-5.3"},
		{cliHermes, "minimax", "MiniMax-M4"},
		{cliHermes, "openai-codex", "gpt-6.2-sol"},
		{cliHermes, "openai-codex", "gpt-6.3-astra"},
	}
	if err := ValidateAgentChain("lead", fiveLead); err == nil {
		t.Fatal("lead with 5 members should fail")
	}
	if err := ValidateAgentChain(roleHousekeeper, []AgentEntry{
		{cliPi, "zai", "zai/glm-5.4"},
		{cliPi, "zai", "zai/glm-5.3"},
		{cliPi, "minimax", "minimax/MiniMax-M4"},
		{cliCodex, "openai", "gpt-6.2-sol"},
		{cliCodex, "openai", "gpt-6.3-astra"},
	}); err == nil {
		t.Fatal("housekeeper with 5 members should fail")
	}

	// good_at validation.
	for name, labels := range map[string][]string{
		"too many": {"a", "b", "c", "d", "e", "f"},
		"empty":    {"  "},
		"too long": {"abcdefghijklmnopqrstuvwxyz"},
		"bad char": {"back_end!"},
		"dup":      {"Backend", "backend"},
	} {
		raw, _ := json.Marshal(map[string]any{
			"entries": []map[string]any{{"cli": "claude", "provider": "anthropic", "model": "claude-sonnet-5-6", "good_at": labels}},
			"version": 2,
		})
		if code := f.api(t, "PUT", "/api/v1/clis/roles/engineer", string(raw), nil); code != 400 {
			t.Errorf("good_at %s: got %d, want 400", name, code)
		}
	}

	// Save good_at, including Unicode letters, digits, space and hyphen.
	putWithGoodAt := `{"entries":[
		{"cli":"claude","provider":"anthropic","model":"claude-sonnet-5-6","good_at":["back-end","APIs 2"]},
		{"cli":"codex","provider":"openai","model":"gpt-6.2-sol","good_at":["testes","lógica"]}
	],"version":2}`
	if code := f.api(t, "PUT", "/api/v1/clis/roles/engineer", putWithGoodAt, nil); code != 200 {
		t.Fatalf("put good_at: %d", code)
	}
	eng = f.payload(t).role("engineer")
	if !slices.Equal(eng.Entries[0].GoodAt, []string{"back-end", "APIs 2"}) || !slices.Equal(eng.Entries[1].GoodAt, []string{"testes", "lógica"}) {
		t.Fatalf("saved good_at: %+v", eng.Entries)
	}

	// PUT without good_at preserves saved labels for the same entry.
	putWithoutGoodAt := `{"entries":[
		{"cli":"codex","provider":"openai","model":"gpt-6.2-sol"},
		{"cli":"claude","provider":"anthropic","model":"claude-sonnet-5-6"}
	],"version":3}`
	if code := f.api(t, "PUT", "/api/v1/clis/roles/engineer", putWithoutGoodAt, nil); code != 200 {
		t.Fatalf("put without good_at: %d", code)
	}
	eng = f.payload(t).role("engineer")
	if !slices.Equal(eng.Entries[0].GoodAt, []string{"testes", "lógica"}) || !slices.Equal(eng.Entries[1].GoodAt, []string{"back-end", "APIs 2"}) {
		t.Fatalf("preserved good_at after omitting field: %+v", eng.Entries)
	}

	// Persisted across restart.
	f.restart(t)
	eng = f.payload(t).role("engineer")
	if !slices.Equal(eng.Entries[0].GoodAt, []string{"testes", "lógica"}) {
		t.Fatalf("good_at lost after restart: %+v", eng.Entries)
	}

	// Explicit empty list clears good_at.
	putClear := `{"entries":[
		{"cli":"codex","provider":"openai","model":"gpt-6.2-sol","good_at":[]},
		{"cli":"claude","provider":"anthropic","model":"claude-sonnet-5-6"}
	],"version":4}`
	if code := f.api(t, "PUT", "/api/v1/clis/roles/engineer", putClear, nil); code != 200 {
		t.Fatalf("put clear good_at: %d", code)
	}
	eng = f.payload(t).role("engineer")
	if len(eng.Entries[0].GoodAt) != 0 || !slices.Equal(eng.Entries[1].GoodAt, []string{"back-end", "APIs 2"}) {
		t.Fatalf("cleared good_at mismatch: %+v", eng.Entries)
	}

	// review_warning appears on engineer and reviewer naming the conflicting company.
	f.choose(t, "reviewer", codexEntry, piEntry)
	p = f.payload(t)
	engWarn := p.role("engineer").ReviewWarning
	revWarn := p.role("reviewer").ReviewWarning
	if engWarn == "" || engWarn != revWarn || !strings.Contains(strings.ToLower(engWarn), "openai") {
		t.Fatalf("expected review_warning naming openai on both roles: eng=%q rev=%q", engWarn, revWarn)
	}
	if p.role("lead").ReviewWarning != "" || p.role(roleHousekeeper).ReviewWarning != "" {
		t.Fatalf("unexpected review_warning on non-team roles: lead=%q hk=%q", p.role("lead").ReviewWarning, p.role(roleHousekeeper).ReviewWarning)
	}
}

func TestTeamsCommonTaskHasOneReview(t *testing.T) {
	f := newAgentFixture(t)
	f.f.checksPass = true
	ready(f.fixture, "bug", testOwner)
	f.until(t, func() bool { return f.current("pull-request") })

	rev := reviewerRuns(f.detail(t).Runs)
	if len(rev) != 1 || rev[0].ReviewKind != reviewKindFull {
		t.Fatalf("expected one full review run, got %+v", rev)
	}
	d := f.detail(t)
	if len(d.Reviews) != 1 || d.Reviews[0].Kind != reviewKindFull || d.Reviews[0].State != "approved" ||
		d.Reviews[0].RunID != rev[0].ID || d.Reviews[0].Tokens != rev[0].InputTokens+rev[0].OutputTokens || d.Reviews[0].Agent == "" {
		t.Fatalf("unexpected item.reviews: %+v", d.Reviews)
	}
}

func TestTeamsSensitiveTaskTwoReviewsAndNoLeak(t *testing.T) {
	f := newAgentFixture(t)
	f.f.checksPass = true
	const secretNote = "UNIQUE_FIRST_REVIEW_FINDING_928374"
	f.agents.script(cliAGY, step{summary: reviewerAnswer(true, "Behavior OK "+secretNote)})
	f.agents.script(cliPi, step{summary: reviewerAnswer(true, "Security OK")})
	readySensitive(f.fixture, "bug")
	f.until(t, func() bool { return f.current("pull-request") })
	f.ticks(1)

	var prompts []seenRun
	for _, r := range f.agents.seen() {
		if r.role == "reviewer" {
			prompts = append(prompts, r)
		}
	}
	if len(prompts) != 2 {
		t.Fatalf("expected 2 reviewer runs, got %d: %+v", len(prompts), prompts)
	}
	if prompts[0].cli != cliAGY || prompts[1].cli != cliPi {
		t.Fatalf("expected distinct independent reviewers agy then pi, got %s then %s", prompts[0].cli, prompts[1].cli)
	}
	if strings.Contains(prompts[1].prompt, secretNote) || strings.Contains(strings.ToLower(prompts[1].prompt), "first review") ||
		strings.Contains(strings.ToLower(prompts[1].prompt), "behavior review") || strings.Contains(strings.ToLower(prompts[1].prompt), "previous review") {
		t.Fatalf("second reviewer prompt leaked first review:\n%s", prompts[1].prompt)
	}
	if !strings.Contains(strings.ToLower(prompts[1].prompt), "only the security") {
		t.Fatalf("second prompt is not security-only:\n%s", prompts[1].prompt)
	}
	if !strings.Contains(strings.ToLower(prompts[0].prompt), "behavior") {
		t.Fatalf("first prompt is not behavior review:\n%s", prompts[0].prompt)
	}

	d := f.detail(t)
	revs := reviewerRuns(d.Runs)
	if len(revs) != 2 || revs[0].ReviewKind != reviewKindBehavior || revs[1].ReviewKind != reviewKindSecurity {
		t.Fatalf("run review kinds mismatch: %+v", revs)
	}
	if len(d.Reviews) != 2 ||
		d.Reviews[0].Kind != reviewKindBehavior || d.Reviews[0].State != "approved" || d.Reviews[0].RunID != revs[0].ID || d.Reviews[0].Tokens == 0 ||
		d.Reviews[1].Kind != reviewKindSecurity || d.Reviews[1].State != "approved" || d.Reviews[1].RunID != revs[1].ID || d.Reviews[1].Tokens == 0 {
		t.Fatalf("item.reviews mismatch: %+v", d.Reviews)
	}
	if d.PR == nil || d.PR.Review != "approved" {
		t.Fatalf("expected combined PR review approved, got %+v", d.PR)
	}
}

func TestTeamsSensitiveDisagreementsGoBackWithBothFindings(t *testing.T) {
	cases := []struct {
		name           string
		firstApproved  bool
		secondApproved bool
	}{
		{"approve then refuse", true, false},
		{"refuse then approve", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAgentFixture(t)
			f.f.checksPass = true
			firstMsg := "BEHAVIOR_NOTE_ONE"
			secondMsg := "SECURITY_NOTE_TWO"
			f.agents.script(cliAGY,
				step{summary: reviewerAnswer(tc.firstApproved, firstMsg, firstMsg)},
				step{summary: reviewerAnswer(true, "Behavior fixed")},
			)
			f.agents.script(cliPi,
				step{summary: reviewerAnswer(tc.secondApproved, secondMsg, secondMsg)},
				step{summary: reviewerAnswer(true, "Security fixed")},
			)
			readySensitive(f.fixture, "bug")
			f.until(t, func() bool { return len(f.ran("engineer")) == 2 })

			if f.current("pull-request") {
				t.Fatal("disagreement reached pull-request")
			}
			// Second prompt still did not see first answer even when first refused.
			var firstRevPrompts []seenRun
			for _, run := range f.agents.seen() {
				if run.role == "reviewer" {
					firstRevPrompts = append(firstRevPrompts, run)
				}
			}
			if len(firstRevPrompts) != 2 {
				t.Fatalf("expected both reviews before revision, got %d", len(firstRevPrompts))
			}
			if strings.Contains(firstRevPrompts[1].prompt, firstMsg) {
				t.Fatalf("second reviewer prompt leaked first finding: %s", firstRevPrompts[1].prompt)
			}
			engPrompt := f.lastPrompt("engineer")
			for _, want := range []string{"[behavior - ", firstMsg, "[security - ", secondMsg} {
				if !strings.Contains(engPrompt, want) {
					t.Errorf("engineer feedback missing %q:\n%s", want, engPrompt)
				}
			}
			// New head clears both reviews and needs both again before advancing.
			f.until(t, func() bool { return f.current("pull-request") })
			if got := len(f.ran("reviewer")); got != 4 {
				t.Fatalf("expected 4 reviewer runs total (2 per head), got %d", got)
			}
			if r := f.record12(); r.ReviewedHead != f.f.head() || r.Review != "approved" {
				t.Fatalf("final combined review mismatch: head=%s reviewed=%s review=%s", f.f.head(), r.ReviewedHead, r.Review)
			}
		})
	}
}

func TestTeamsRestartBetweenAndDuringReviews(t *testing.T) {
	f := newAgentFixture(t)
	f.f.checksPass = true
	// Hold review 1 while running so we can restart mid-review.
	f.agents.script(cliAGY, step{running: true, summary: reviewerAnswer(true, "Behavior ok")})
	f.agents.script(cliPi, step{running: true, summary: reviewerAnswer(true, "Security ok")})
	readySensitive(f.fixture, "bug")
	f.until(t, func() bool {
		r := f.record12()
		return r != nil && r.Active != nil && r.Active.Role == "reviewer" && r.Active.ReviewKind == reviewKindBehavior && r.Active.Phase == "running"
	})
	firstRunID := f.record12().Active.ID

	// Restart in the middle of review 1.
	f.restart(t)
	f.agents.end(firstRunID)
	// Stop right after review 1 finishes, before review 2 starts.
	f.until(t, func() bool { r := f.record12(); return len(r.HeadReviews) == 1 && r.Active == nil })
	// Simulate crash after posting GitHub review 1 before saving? Check idempotent marker by re-running review() manually too.
	if got := countReviewMarker(f.f.reviews, firstRunID); got != 1 {
		t.Fatalf("expected 1 GitHub marker for review 1, got %d", got)
	}
	if r := f.record12(); r.ReviewedHead != "" || r.Review != "" {
		t.Fatalf("combined review set prematurely after review 1: %+v %+v", r.ReviewedHead, r.Review)
	}

	// Restart between the two reviews.
	f.restart(t)
	f.until(t, func() bool {
		r := f.record12()
		return r.Active != nil && r.Active.Role == "reviewer" && r.Active.ReviewKind == reviewKindSecurity && r.Active.Phase == "running"
	})
	secondRunID := f.record12().Active.ID

	// Restart in the middle of review 2.
	f.restart(t)
	f.agents.end(secondRunID)
	f.until(t, func() bool { return f.current("pull-request") })

	if got := len(f.ran("reviewer")); got != 2 {
		t.Fatalf("expected exactly 2 reviewer runs across restarts, got %d", got)
	}
	if got := countReviewMarker(f.f.reviews, firstRunID); got != 1 {
		t.Fatalf("review 1 marker duplicated: %d", got)
	}
	if got := countReviewMarker(f.f.reviews, secondRunID); got != 1 {
		t.Fatalf("review 2 marker duplicated: %d", got)
	}

	// Verify marker idempotency when review() is called again for an already-posted review.
	f.s.mu.Lock()
	r := f.record12()
	c := card{repo: testRepo, issue: f.f.i, item: board.Item{Sensitive: true}}
	r.Active = &execution{ID: secondRunID, Role: "reviewer", ReviewKind: reviewKindSecurity, Base: "main", Parent: f.f.head(),
		Work: &agentWork{Role: "reviewer", Stage: "review", Agent: &piEntry}, Result: result{State: "succeeded", Provider: "zai", Model: "zai/glm-5.4", CLI: cliPi}}
	r.Runs = append(r.Runs, board.Run{ID: secondRunID, Role: "reviewer", State: "running"})
	if err := f.s.review(context.Background(), c, r, roleOutput{approved: true, summary: "Security ok"}); err != nil {
		f.s.mu.Unlock()
		t.Fatalf("replay review failed: %v", err)
	}
	f.s.mu.Unlock()
	if got := countReviewMarker(f.f.reviews, secondRunID); got != 1 {
		t.Fatalf("replayed review posted duplicate marker: %d", got)
	}
}

func TestTeamsBecomesSensitiveAfterFirstApprovalAndLegacyPRKept(t *testing.T) {
	t.Run("becomes sensitive after full approval", func(t *testing.T) {
		f := newAgentFixture(t)
		// Checks pending while first review? In review stage, reviews start when checks pass.
		// Simulate first full approval recorded on current head, then item becomes sensitive before advancing.
		ready(f.fixture, "bug", testOwner)
		f.until(t, func() bool { return f.current("review") })
		f.s.mu.Lock()
		r := f.record12()
		head := f.f.head()
		r.recordHeadReview(headReview{Head: head, Kind: reviewKindFull, Decision: "approved", RunID: "r1", CLI: cliAGY, Provider: "google"})
		r.ReviewedHead, r.Review = head, "approved"
		r.Runs = append(r.Runs, board.Run{ID: "r1", Role: "reviewer", ReviewKind: reviewKindFull, State: "succeeded", CLI: cliAGY, Provider: "google", InputTokens: 100, OutputTokens: 20})
		_ = f.s.save()
		f.s.mu.Unlock()

		f.f.labels([]string{"type:bug", "sensitive", "stage:review"}, testOwner)
		f.f.checksPass = true
		f.until(t, f.blocked)
		// Owner approves the newly sensitive item while staying on the same head in review.
		fresh, err := f.s.readCard(context.Background(), testRepo, 12)
		if err != nil {
			t.Fatal(err)
		}
		digest, _, err := f.s.instructions(context.Background(), fresh)
		if err != nil {
			t.Fatal(err)
		}
		f.s.mu.Lock()
		f.record12().ReadyDigest = approvalDigest(digest, fresh)
		f.record12().BlockPending, f.record12().BlockedReason = false, ""
		_ = f.s.save()
		f.s.mu.Unlock()
		f.f.labels([]string{"type:bug", "sensitive", "stage:review"}, testOwner)
		f.until(t, func() bool { return f.current("pull-request") })

		revs := reviewerRuns(f.detail(t).Runs)
		if len(revs) != 2 || revs[0].ReviewKind != reviewKindFull || revs[1].ReviewKind != reviewKindSecurity {
			t.Fatalf("expected full then security review, got %+v", revs)
		}
		// Security reviewer must not share company with full reviewer (google) or author (anthropic).
		if revs[1].CLI != cliPi {
			t.Fatalf("expected independent security reviewer pi, got %s", revs[1].CLI)
		}
	})

	t.Run("legacy PR already in pull-request is not sent back", func(t *testing.T) {
		f := newAgentFixture(t)
		readySensitive(f.fixture, "bug")
		f.f.checksPass = true
		// Fast-forward state to a PR already promoted and reviewed before this version (no HeadReviews).
		f.until(t, func() bool { return f.current("review") })
		f.s.mu.Lock()
		r := f.record12()
		r.ReviewedHead, r.Review, r.HeadReviews = f.f.head(), "approved", nil
		_ = f.s.save()
		f.s.mu.Unlock()
		f.f.labelStage("pull-request", testOwner)
		f.ticks(4)
		if !f.current("pull-request") || len(f.ran("reviewer")) != 0 {
			t.Fatalf("legacy reviewed PR was sent back or re-reviewed: labels=%+v reviewers=%v", f.f.i.Labels, f.ran("reviewer"))
		}
	})
}

func TestTeamsOnlyOneIndependentReviewerWaitsAndQuotaFallback(t *testing.T) {
	t.Run("only one independent reviewer waits and is never relaxed", func(t *testing.T) {
		f := newAgentFixture(t)
		f.f.checksPass = true
		f.choose(t, "reviewer", agyEntry)
		readySensitive(f.fixture, "bug")
		// Choose engineer directly with codex unavailable so engineer would normally start,
		// and verify chooseLocked refuses because only 1 reviewer exists for a sensitive task.
		f.ticks(4)
		d := f.detail(t)
		if d.Stage != "ready" || d.WorkStatus.WaitKind != "agent" || !strings.Contains(d.WorkStatus.Label, "2 provedores diferentes") || !strings.Contains(d.WorkStatus.Label, "google") {
			t.Fatalf("expected sensitive task to wait without relaxing rule: stage=%s status=%+v", d.Stage, d.WorkStatus)
		}
		if len(f.ran("engineer")) != 0 {
			t.Fatalf("engineer started without 2 independent reviewers: %v", f.ran("engineer"))
		}
	})

	t.Run("quota on second reviewer uses another independent member", func(t *testing.T) {
		f := newAgentFixture(t)
		f.f.checksPass = true
		f.choose(t, "engineer", claudeEntry)
		f.choose(t, "reviewer", agyEntry, piEntry, codexEntry)
		f.agents.script(cliPi, step{failure: "quota"})
		readySensitive(f.fixture, "bug")
		f.until(t, func() bool { return f.current("pull-request") })

		if got := f.ran("reviewer"); !slices.Equal(got, []string{cliAGY, cliPi, cliCodex}) {
			t.Fatalf("expected agy -> pi (quota) -> codex, got %v", got)
		}
	})
}

func TestTeamsPlanAndActionsRefuseTooFewReviewers(t *testing.T) {
	f := newAgentFixture(t)
	// Keep only agy and pi as reviewers; codex is available for engineering.
	f.choose(t, "reviewer", agyEntry, piEntry)

	// checkLeadPlanLocked: sensitive plan using pi leaves only agy (1 < 2).
	piPart := testPart("a")
	piPart.Agent = &board.Agent{CLI: cliPi, Provider: "zai", Model: "zai/glm-5.4"}
	claudePart := testPart("b")
	claudePart.Agent = &board.Agent{CLI: cliClaude, Provider: "anthropic", Model: "claude-sonnet-5-6"}
	f.s.mu.Lock()
	probs := f.s.checkLeadPlanLocked(&record{}, leadOutput{
		Sensitive: true, HasDivisionReason: true, DivisionReason: "Partes independentes.",
		Plan: &planSpec{Contract: "c", Parts: []board.PartSpec{piPart, claudePart}},
	})
	f.s.mu.Unlock()
	if len(probs) != 1 || !strings.Contains(strings.ToLower(probs[0].Problem), "zai") {
		t.Fatalf("expected plan refused naming zai, got %+v", probs)
	}

	// Null agent skips pi (which would break the reservation) and uses claude, so the plan is accepted.
	f.choose(t, "engineer", piEntry, claudeEntry)
	nullA, nullB := testPart("a"), testPart("b")
	f.s.mu.Lock()
	probs = f.s.checkLeadPlanLocked(&record{}, leadOutput{
		Sensitive: true, HasDivisionReason: true, DivisionReason: "Partes independentes.",
		Plan: &planSpec{Contract: "c", Parts: []board.PartSpec{nullA, nullB}},
	})
	f.s.mu.Unlock()
	if len(probs) != 0 {
		t.Fatalf("expected null-agent plan to skip pi and use claude, got %+v", probs)
	}

	// lead_turn_actions: add, split, assign refuse when leaving too few reviewers.
	f.choose(t, "engineer", claudeEntry, codexEntry, piEntry)
	makeTask := func(sensitive bool) *record {
		pA := &planPart{PartSpec: testPart("a"), State: board.PartWaiting, Work: &record{}}
		pB := &planPart{PartSpec: testPart("b"), State: board.PartWaiting, Work: &record{}}
		r := &record{
			LastItem: &board.Item{Sensitive: sensitive},
			Plan:     &taskPlan{Parts: []*planPart{pA, pB}},
		}
		r.link()
		return r
	}
	r := makeTask(true)
	piAgent := &board.Agent{CLI: cliPi, Provider: "zai", Model: "zai/glm-5.4"}
	badPart := testPart("c")
	badPart.Agent = piAgent
	f.s.mu.Lock()
	if why, _ := f.s.applyLeadAction(context.Background(), card{repo: testRepo}, r, &board.LeadAction{Action: "add", Parts: []board.PartSpec{badPart}}, "id1"); !strings.Contains(strings.ToLower(why), "zai") {
		t.Fatalf("add should refuse naming zai, got %q", why)
	}
	if why, _ := f.s.applyLeadAction(context.Background(), card{repo: testRepo}, r, &board.LeadAction{Action: "split", Part: "b", Parts: []board.PartSpec{badPart}}, "id2"); !strings.Contains(strings.ToLower(why), "zai") {
		t.Fatalf("split should refuse naming zai, got %q", why)
	}
	if why, _ := f.s.applyLeadAction(context.Background(), card{repo: testRepo}, r, &board.LeadAction{Action: "assign", Part: "b", Agent: piAgent}, "id3"); !strings.Contains(strings.ToLower(why), "zai") {
		t.Fatalf("assign should refuse naming zai, got %q", why)
	}
	// Quota on a reviewer does NOT disqualify it from reservation.
	f.s.holdLocked(piEntry, holdQuota, time.Now().Add(time.Hour).Unix())
	if got := f.s.checkReviewersLocked(r, []AgentEntry{claudeEntry}, true); len(got) != 0 {
		t.Fatalf("reviewer held by quota should still count in checkReviewersLocked: %+v", got)
	}
	// Unsigned reviewer DOES disqualify it.
	f.agents.set(cliPi, func(c *cliStatus) { c.SignedIn = false })
	f.s.mu.Unlock()
	f.s.refreshCLIs(context.Background())
	f.s.mu.Lock()
	if got := f.s.checkReviewersLocked(r, []AgentEntry{claudeEntry}, true); len(got) == 0 {
		t.Fatal("unsigned reviewer should not count in checkReviewersLocked")
	}
	f.s.mu.Unlock()
}

func TestTeamsOneAgentPerRoleCommonTaskWorks(t *testing.T) {
	f := newAgentFixture(t)
	f.f.checksPass = true
	f.choose(t, "engineer", claudeEntry)
	f.choose(t, "reviewer", codexEntry)
	ready(f.fixture, "bug", testOwner)
	f.until(t, func() bool { return f.current("pull-request") })
	if got := f.ran("engineer"); !slices.Equal(got, []string{cliClaude}) {
		t.Fatalf("engineer: %v", got)
	}
	if got := f.ran("reviewer"); !slices.Equal(got, []string{cliCodex}) {
		t.Fatalf("reviewer: %v", got)
	}
	if w := f.payload(t).role("engineer").ReviewWarning; !strings.Contains(w, "2 revisores") {
		t.Fatalf("expected warning about sensitive tasks, got %q", w)
	}
}

func TestTeamsOlderStateFileLoads(t *testing.T) {
	dir := t.TempDir()
	raw := `{"Days":{},"Items":{"octo-org/example#12":{"Head":"abc","Provider":"anthropic","Pull":5,"ReviewedHead":"abc","Review":"approved","Runs":[{"id":"r1","role":"reviewer","state":"succeeded","provider":"google"}]}}}`
	if err := os.WriteFile(filepath.Join(dir, "dispatcher.json"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	st, err := openState(dir)
	if err != nil {
		t.Fatalf("openState failed on older state file: %v", err)
	}
	defer st.close()
	r := st.data.Items["octo-org/example#12"]
	if r == nil || r.ReviewedHead != "abc" || r.Review != "approved" || len(r.HeadReviews) != 0 {
		t.Fatalf("unexpected loaded record: %+v", r)
	}
	view := r.reviewsView("pull-request", true, r.Runs)
	if len(view) != 1 || view[0].Kind != reviewKindFull || view[0].State != "approved" {
		t.Fatalf("unexpected legacy reviewsView: %+v", view)
	}
}

func TestTeamsTwoReviewsSendOneCombinedNotification(t *testing.T) {
	base, _, _ := newNotifyFixture(t, nil)
	f := withAgents(t, base)
	f.ticks(0)
	baselineRepo(f.s, testRepo)
	f.f.checksPass = true
	f.agents.script(cliAGY, step{summary: reviewerAnswer(true, "Behavior ok")})
	f.agents.script(cliPi, step{summary: reviewerAnswer(true, "Security ok")})
	readySensitive(f.fixture, "bug")
	f.until(t, func() bool { return f.current("pull-request") })
	f.ticks(1)

	var prReady []queuedMessage
	for _, msg := range drainedQueue(f.s) {
		if strings.Contains(msg.Text, "pronto para o seu merge") {
			prReady = append(prReady, msg)
		}
	}
	if len(prReady) != 1 {
		t.Fatalf("expected exactly 1 combined notification for PR ready, got %d: %+v", len(prReady), prReady)
	}
	if got := len(f.ran("reviewer")); got != 2 {
		t.Fatalf("expected 2 reviewer runs, got %d", got)
	}
}

// Verify that running tasks keep the team and good_at labels they started with.
func TestTeamsRunningTaskKeepsStartedGoodAt(t *testing.T) {
	f := newAgentFixture(t)
	putEng := `{"entries":[{"cli":"claude","provider":"anthropic","model":"claude-sonnet-5-6","good_at":["backend"]}],"version":0}`
	if code := f.api(t, "PUT", "/api/v1/clis/roles/engineer", putEng, nil); code != 200 {
		t.Fatalf("put engineer: %d", code)
	}
	f.agents.script(cliClaude, step{running: true})
	ready(f.fixture, "bug", testOwner)
	f.until(t, func() bool { return len(f.ran("engineer")) == 1 })

	putEng2 := `{"entries":[{"cli":"codex","provider":"openai","model":"gpt-6.2-sol","good_at":["telas"]}],"version":1}`
	if code := f.api(t, "PUT", "/api/v1/clis/roles/engineer", putEng2, nil); code != 200 {
		t.Fatalf("put engineer 2: %d", code)
	}
	f.s.mu.Lock()
	team := f.s.teamFor(f.record12(), "engineer")
	f.s.mu.Unlock()
	if len(team) != 1 || team[0].CLI != cliClaude || !slices.Equal(team[0].GoodAt, []string{"backend"}) {
		t.Fatalf("running task lost its started team: %+v", team)
	}
}

func TestTeamsIndependentReviewRejectsFirstReviewerCompany(t *testing.T) {
	r := &record{
		Head:     "abc123",
		Provider: "anthropic",
		Authors:  []string{"anthropic"},
		HeadReviews: []headReview{{
			Head:     "abc123",
			Kind:     reviewKindBehavior,
			Decision: "approved",
			CLI:      cliAGY,
			Provider: "google",
		}},
	}
	sameAsFirst := &execution{
		Parent:     "abc123",
		ReviewKind: reviewKindSecurity,
		Work:       &agentWork{Agent: &agyEntry},
		Result:     result{CLI: cliAGY, Provider: "google", Model: "gemini-3"},
	}
	if r.independentReview(sameAsFirst) {
		t.Fatal("second review from first reviewer company was accepted")
	}
	otherCompany := &execution{
		Parent:     "abc123",
		ReviewKind: reviewKindSecurity,
		Work:       &agentWork{Agent: &piEntry},
		Result:     result{CLI: cliPi, Provider: "zai", Model: "zai/glm-5.4"},
	}
	if !r.independentReview(otherCompany) {
		t.Fatal("second review from independent company was rejected")
	}
}

func TestTeamsParallelPartsReserveReviewersAndAssignChecksActiveRun(t *testing.T) {
	f := newAgentFixture(t)
	f.choose(t, "engineer", claudeEntry, codexEntry, piEntry)
	f.choose(t, "reviewer", claudeEntry, codexEntry, piEntry)

	pA := &planPart{PartSpec: testPart("a"), State: board.PartRunning, Work: &record{
		Active: &execution{Role: "engineer", Work: &agentWork{Role: "engineer", Agent: &claudeEntry}},
	}}
	// Part A's PartSpec says pi, but its active run is on claude.
	pA.Agent = &board.Agent{CLI: cliPi, Provider: "zai", Model: "zai/glm-5.4"}
	pB := &planPart{PartSpec: testPart("b"), State: board.PartDelivered, Work: &record{
		Runs: []board.Run{{ID: "rb", Role: "engineer", State: "succeeded", CLI: cliCodex, Provider: "openai", Model: "gpt-6.2-sol"}},
	}}
	pC := &planPart{PartSpec: testPart("c"), State: board.PartQueued, Work: &record{}}
	pCancelled := &planPart{PartSpec: testPart("d"), State: board.PartCancelled, Work: &record{
		Active: &execution{Role: "engineer", Work: &agentWork{Role: "engineer", Agent: &piEntry}},
	}}
	r := &record{Plan: &taskPlan{Parts: []*planPart{pA, pB, pC, pCancelled}}}
	r.link()

	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	// Part C cannot take pi because A (active claude) + B (delivered codex) + C (pi) leaves 0 reviewers.
	choice := f.s.chooseForLocked(pC.Work, agentWork{Role: "engineer", Stage: "in-progress"}, []AgentEntry{piEntry}, false, "")
	if choice.ok || !strings.Contains(strings.ToLower(strings.Join(choice.reasons, "; ")), "zai") {
		t.Fatalf("expected pi refused for part C while A (claude) and B (codex) are unfinished: %+v", choice)
	}
	// assign must also check A's active run (claude), not its PartSpec (pi).
	piAgent := &board.Agent{CLI: cliPi, Provider: "zai", Model: "zai/glm-5.4"}
	why, _ := f.s.applyLeadAction(context.Background(), card{repo: testRepo}, r, &board.LeadAction{Action: "assign", Part: "c", Agent: piAgent}, "assign-c")
	if why == "" || !strings.Contains(strings.ToLower(why), "zai") {
		t.Fatalf("expected assign of part C to pi refused naming zai, got %q", why)
	}
	// Cancelling part B frees codex so C may take pi again.
	pB.State = board.PartCancelled
	if again := f.s.chooseForLocked(pC.Work, agentWork{Role: "engineer", Stage: "in-progress"}, []AgentEntry{piEntry}, false, ""); !again.ok {
		t.Fatalf("expected pi allowed once part B is cancelled: %+v", again)
	}
}

func TestTeamsPlanSkipsReservingBreakingDefaultEngineer(t *testing.T) {
	f := newAgentFixture(t)
	f.choose(t, "engineer", codexEntry, claudeEntry)
	f.choose(t, "reviewer", codexEntry)

	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	probs := f.s.checkLeadPlanLocked(&record{}, leadOutput{
		HasDivisionReason: true, DivisionReason: "Partes independentes.",
		Plan: &planSpec{Contract: "c", Parts: []board.PartSpec{testPart("a"), testPart("b")}},
	})
	if len(probs) != 0 {
		t.Fatalf("plan should skip codex and use claude to keep codex for review, got %+v", probs)
	}
}

func TestTeamsPlanAcceptedWhenNoReviewerAvailableThenWaitsAndContinues(t *testing.T) {
	f := &partsFixture{agentFixture: newAgentFixture(t)}
	f.answers()
	f.choose(t, "engineer", claudeEntry, codexEntry)
	f.choose(t, "reviewer", agyEntry, piEntry)
	// agy loses its login so no engineer choice can leave 2 independent reviewers.
	f.agents.set(cliAGY, func(c *cliStatus) { c.SignedIn = false })
	f.s.refreshCLIs(context.Background())

	f.f.labels([]string{"type:feature", "sensitive", "stage:refining"}, testOwner)
	f.agents.script(cliHermes, step{summary: planSummary(testPart("a"), testPart("b"))})
	f.until(t, func() bool { return hasSpec(card{issue: f.f.i}) })
	// Lead plan was accepted in one run (no wasted correction run).
	if got := f.ran("lead"); len(got) != 1 {
		t.Fatalf("expected plan accepted without burning a correction, lead runs=%v", got)
	}
	if code := f.api(t, "POST", "/api/v1/items/"+testRepo+"/12/move", approvePayload(f.fixture), nil); code != 200 {
		t.Fatalf("approve: %d", code)
	}
	// Parts wait with the reason and never start while agy is signed out.
	f.until(t, func() bool {
		r := f.record12()
		return r != nil && r.Plan != nil && len(r.Plan.Parts) == 2 && strings.Contains(r.Plan.Parts[0].WaitReason, "2 provedores diferentes")
	})
	if got := f.ran("engineer"); len(got) != 0 {
		t.Fatalf("engineer started without 2 independent reviewers: %v", got)
	}
	// Login returns: work continues by itself.
	f.agents.set(cliAGY, func(c *cliStatus) { c.SignedIn = true })
	f.s.refreshCLIs(context.Background())
	f.until(t, func() bool { return len(f.ran("engineer")) >= 1 })
}

func TestTeamsHermesOnlyBlocksWhenNoSecondReviewerModel(t *testing.T) {
	f := newFixture(t)
	// Save models with only zai for reviewer (no second provider).
	models := `{"roles":{"reviewer":{"models":[{"provider":"zai","model":"glm-5.4"}],"version":1}}}`
	saveDocumentText(t, f.s, modelsDocument, models)
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	f.start(t)
	readySensitive(f, "bug")
	f.until(t, func() bool { return f.current("review") })
	f.f.checksPass = true
	f.until(t, f.blocked)
	r := f.record12()
	if r.BlockedReason != reasonSecondReviewer {
		t.Fatalf("expected block reason %q, got %q", reasonSecondReviewer, r.BlockedReason)
	}
}

func TestTeamsLegacyReviewInReviewStage(t *testing.T) {
	t.Run("common task advances without re-review", func(t *testing.T) {
		f := newAgentFixture(t)
		ready(f.fixture, "bug", testOwner)
		f.until(t, func() bool { return f.current("review") })
		f.s.mu.Lock()
		r := f.record12()
		r.ReviewedHead, r.Review, r.HeadReviews = f.f.head(), "approved", nil
		_ = f.s.save()
		f.s.mu.Unlock()
		f.f.checksPass = true
		f.until(t, func() bool { return f.current("pull-request") })
		if got := f.ran("reviewer"); len(got) != 0 {
			t.Fatalf("legacy approved common task was reviewed again: %v", got)
		}
	})

	t.Run("sensitive task gets only security review excluding legacy reviewer", func(t *testing.T) {
		f := newAgentFixture(t)
		readySensitive(f.fixture, "bug")
		f.until(t, func() bool { return f.current("review") })
		f.s.mu.Lock()
		r := f.record12()
		r.ReviewedHead, r.Review, r.HeadReviews = f.f.head(), "approved", nil
		r.Runs = append(r.Runs, board.Run{ID: "legacy-rev", Role: "reviewer", State: "succeeded", CLI: cliAGY, Provider: "google"})
		_ = f.s.save()
		f.s.mu.Unlock()
		f.f.checksPass = true
		f.until(t, func() bool { return f.current("pull-request") })
		revs := reviewerRuns(f.detail(t).Runs)
		if len(revs) != 2 || revs[1].ReviewKind != reviewKindSecurity || revs[1].CLI != cliPi {
			t.Fatalf("expected only security review on pi (excluding legacy google), got %+v", revs)
		}
	})
}

func TestTeamsCombineReviewsBoundsEachReviewSeparately(t *testing.T) {
	huge := strings.Repeat("B", maxCombinedFeedbackBytes*3)
	decision, feedback := combineReviews([]headReview{
		{Head: "h", Kind: reviewKindBehavior, Decision: "approved", Summary: huge},
		{Head: "h", Kind: reviewKindSecurity, Decision: "changes_requested", Summary: "SQL_INJECTION_FINDING", Findings: "- db.go:9 (high): unsanitized query"},
	})
	if decision != "changes_requested" {
		t.Fatalf("decision = %q, want changes_requested", decision)
	}
	for _, want := range []string{"[behavior - approved]", "[security - changes_requested]", "SQL_INJECTION_FINDING", "unsanitized query", previousAnswerCut} {
		if !strings.Contains(feedback, want) {
			t.Fatalf("combined feedback missing %q (len=%d)", want, len(feedback))
		}
	}
	if len(feedback) > maxCombinedFeedbackBytes+512 {
		t.Fatalf("combined feedback too large: %d", len(feedback))
	}
}
