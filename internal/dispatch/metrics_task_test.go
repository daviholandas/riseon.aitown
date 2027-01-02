package dispatch

import (
	"context"
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

// clock reads "19:35:06" as a time of one fixed day.
func clock(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := time.Parse("2006-01-02 15:04:05", "2026-03-02 "+s)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func history(t *testing.T, steps ...string) []board.StageChange {
	var out []board.StageChange
	for n := 0; n < len(steps); n += 2 {
		out = append(out, board.StageChange{Stage: steps[n], At: clock(t, steps[n+1])})
	}
	return out
}

func testRun(t *testing.T, id, role, from, to string, input, cached, output int64) board.Run {
	run := board.Run{ID: id, Role: role, State: "succeeded", StartedAt: clock(t, from), FinishedAt: ptr(clock(t, to)),
		InputTokens: input, CachedInputTokens: cached, FreshInputTokens: input - cached, OutputTokens: output}
	return run
}

// deliveredFacts is a task with one return for a failed check, merged by the Owner.
func deliveredFacts(t *testing.T) board.TaskFacts {
	reviewer := testRun(t, "c", "reviewer", "20:12:20", "20:27:26", 2_000_000, 1_960_000, 10_000)
	reviewer.Review = &board.RunReview{Decision: "approved", Findings: map[string]int{"low": 2}}
	return board.TaskFacts{
		History: history(t, "ready", "19:35:06", "in-progress", "19:35:13", "review", "19:49:45", "in-progress", "19:54:46",
			"review", "20:12:18", "pull-request", "20:34:57", "staging", "22:05:15", "done", "22:28:00"),
		Runs: []board.Run{
			testRun(t, "a", "engineer", "19:35:13", "19:49:45", 3_500_000, 3_430_000, 10_000),
			testRun(t, "b", "engineer", "19:54:46", "20:12:13", 4_000_000, 3_920_000, 10_000),
			reviewer,
		},
		Merged: true, PullOpenedAt: clock(t, "19:49:40"), ClosedAt: ptr(clock(t, "22:28:00")),
	}
}

func near(got *float64, want time.Duration) bool {
	return got != nil && math.Abs(*got-want.Hours()) < 1.0/60
}

func TestTaskMetrics(t *testing.T) {
	now := clock(t, "23:00:00")
	merged := clock(t, "22:05:05")
	cases := []struct {
		name  string
		facts func() board.TaskFacts
		check func(t *testing.T, m board.TaskMetrics)
	}{
		{"delivered with one CI correction", func() board.TaskFacts {
			f := deliveredFacts(t)
			f.MergedAt = &merged
			return f
		}, func(t *testing.T, m board.TaskMetrics) {
			if !near(m.LeadTimeHours, 2*time.Hour+30*time.Minute) || !near(m.AgentHours, 47*time.Minute) || !near(m.OwnerWaitHours, 90*time.Minute) {
				t.Errorf("times: lead %v agents %v owner %v", *m.LeadTimeHours, *m.AgentHours, *m.OwnerWaitHours)
			}
			if m.Runs != 3 || m.FailedRuns != 0 || m.AgentChanges != 0 || m.Corrections != (board.Corrections{Total: 1, CI: 1}) {
				t.Errorf("counts: %+v", m)
			}
			if m.FirstPassChecks == nil || *m.FirstPassChecks || m.WithoutOwnerFix == nil || !*m.WithoutOwnerFix {
				t.Errorf("first pass %v, without fix %v", m.FirstPassChecks, m.WithoutOwnerFix)
			}
			if m.Tokens.Total != 9_530_000 || math.Round(*m.Tokens.CachedPct) != 98 || m.Findings["low"] != 2 {
				t.Errorf("tokens %+v findings %v", m.Tokens, m.Findings)
			}
			b := m.Breakdown
			if sum := b.AgentsHours + b.CIHours + b.OwnerHours + b.OtherHours; math.Abs(sum-*m.LeadTimeHours) > 1e-9 {
				t.Errorf("breakdown does not add up: %+v", b)
			}
			// Review without an agent: 5 min of the failed check and 7.5 min before and after the Reviewer.
			if ci := b.CIHours * 60; ci < 12 || ci > 13 {
				t.Errorf("CI minutes %v", ci)
			}
			for _, s := range m.Stages {
				if s.Stage == "in-progress" && (s.Entries != 2 || math.Abs(s.Hours*60-32.05) > 0.1) {
					t.Errorf("in-progress %+v", s)
				}
				if s.Stage == "done" {
					t.Error("done has no duration")
				}
			}
		}},
		{"older record takes the entry into staging", func() board.TaskFacts { return deliveredFacts(t) },
			func(t *testing.T, m board.TaskMetrics) {
				if m.MergedAt == nil || !m.MergedAt.Equal(clock(t, "22:05:15")) || !near(m.LeadTimeHours, 150*time.Minute) {
					t.Errorf("merged %v", m.MergedAt)
				}
			}},
		{"guidance is not the cause of a failed check", func() board.TaskFacts {
			f := deliveredFacts(t)
			f.OwnerMessaged, f.LeadMessages = true, []time.Time{clock(t, "19:52:00")}
			return f
		}, func(t *testing.T, m board.TaskMetrics) {
			if m.Corrections != (board.Corrections{Total: 1, CI: 1}) || *m.WithoutOwnerFix {
				t.Errorf("%+v", m.Corrections)
			}
		}},
		{"closed without run or merge", func() board.TaskFacts {
			return board.TaskFacts{History: history(t, "ready", "19:00:00", "done", "19:05:00"), ClosedAt: ptr(clock(t, "19:05:00"))}
		}, func(t *testing.T, m board.TaskMetrics) {
			if m.LeadTimeHours != nil || m.FirstPassChecks != nil || m.WithoutOwnerFix != nil || m.Tokens != nil || m.AgentHours != nil {
				t.Errorf("invented numbers: %+v", m)
			}
		}},
		{"running task", func() board.TaskFacts {
			return board.TaskFacts{History: history(t, "in-progress", "22:00:00"), Runs: []board.Run{
				{ID: "a", State: "running", StartedAt: clock(t, "22:30:00")}, {ID: "q", State: "queued", StartedAt: clock(t, "22:00:00")}}}
		}, func(t *testing.T, m board.TaskMetrics) {
			if m.StartedAt == nil || !m.StartedAt.Equal(clock(t, "22:30:00")) || m.Runs != 1 || !near(m.AgentHours, 30*time.Minute) ||
				m.LeadTimeHours != nil || m.FirstPassChecks != nil || m.Tokens.CachedPct != nil {
				t.Errorf("%+v", m)
			}
		}},
		{"parallel runs add up", func() board.TaskFacts {
			return board.TaskFacts{History: history(t, "ready", "20:00:00"), Runs: []board.Run{
				testRun(t, "a", "engineer", "20:00:00", "21:00:00", 1, 0, 1), testRun(t, "b", "engineer", "20:00:00", "21:00:00", 1, 0, 1)}}
		}, func(t *testing.T, m board.TaskMetrics) {
			if !near(m.AgentHours, 2*time.Hour) || math.Abs(m.Breakdown.AgentsHours-1) > 1e-9 {
				t.Errorf("sum %v, wall clock %v", *m.AgentHours, m.Breakdown.AgentsHours)
			}
		}},
		{"returns asked by the Reviewer and the Owner, agent change and blocks", func() board.TaskFacts {
			f := deliveredFacts(t)
			f.History = history(t, "ready", "19:00:00", "in-progress", "19:01:00", "review", "19:10:00", "in-progress", "19:20:00",
				"review", "19:30:00", "pull-request", "19:40:00", "in-progress", "19:50:00", "review", "20:00:00", "pull-request", "20:10:00")
			review := testRun(t, "r", "reviewer", "19:11:00", "19:19:00", 0, 0, 0)
			review.Review = &board.RunReview{Decision: "changes_requested"}
			second := testRun(t, "s", "engineer", "19:20:00", "19:29:00", 0, 0, 0)
			second.TookOverFrom, second.State = "agent one", "failed"
			f.Runs = []board.Run{review, second}
			f.OwnerMessaged, f.Adjustments = true, []time.Time{clock(t, "19:49:00")}
			f.Blocks = []board.TimeSpan{{From: clock(t, "19:02:00"), To: clock(t, "19:03:00")}, {From: clock(t, "19:05:00"), To: clock(t, "19:09:00")}}
			f.AutoContinues, f.Merged, f.ClosedAt = 1, false, nil
			return f
		}, func(t *testing.T, m board.TaskMetrics) {
			if m.Corrections != (board.Corrections{Total: 2, Review: 1, Owner: 1}) || m.AgentChanges != 1 || m.FailedRuns != 1 || m.Blocked != 2 {
				t.Errorf("%+v", m)
			}
			// Checks never failed; the block the factory lifted is not waiting for the Owner.
			// Pull request: 10 min and 19:10 to 23:00 after it came back; plus the 4 minute block.
			if m.FirstPassChecks == nil || !*m.FirstPassChecks || !near(m.OwnerWaitHours, (10+170+4)*time.Minute) {
				t.Errorf("first pass %v, waited %v", m.FirstPassChecks, *m.OwnerWaitHours)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { tc.check(t, taskMetrics(tc.facts(), now)) })
	}
}

func TestUniqueRuns(t *testing.T) {
	r := &record{Runs: []board.Run{{ID: "a"}}, PastRuns: []board.Run{{ID: "b"}, {ID: "a"}}}
	if got := uniqueRuns(r.allRuns()); len(got) != 2 {
		t.Fatalf("%+v", got)
	}
}

// Only the Owner and the dispatcher move a metric.
func TestTaskFactsIgnoreOtherActors(t *testing.T) {
	f := newFixture(t)
	f.s.Tick(context.Background())
	i := issue{Number: 12}
	at := utcNow()
	entry := func(event, name, actor string) timelineEntry {
		var e timelineEntry
		if err := json.Unmarshal([]byte(`{"event":"`+event+`","label":{"name":"`+name+`"},"actor":{"login":"`+actor+`"}}`), &e); err != nil {
			t.Fatal(err)
		}
		e.Created = at
		return e
	}
	a := f.s.audit(i, []timelineEntry{
		entry("labeled", "stage:ready", testOwner), entry("labeled", "stage:done", "outsider"), entry("labeled", "blocked", "outsider"),
		entry("labeled", "stage:in-progress", testBot), entry("unlabeled", "stage:ready", testBot),
		entry("labeled", "blocked", testBot), entry("unlabeled", "blocked", testOwner),
	})
	if len(a.history) != 2 || a.history[1].Stage != "in-progress" || !a.history[0].ByOwner || a.history[1].ByOwner {
		t.Fatalf("history %+v", a.history)
	}
	// The stranger's block tightens the control, and is not in the numbers.
	if len(a.blocks) != 1 || a.blocks[0].To.IsZero() {
		t.Fatalf("blocks %+v", a.blocks)
	}
}

func TestMetricsEndpoint(t *testing.T) {
	f := newFixture(t)
	cookie := loginFixture(t, f)
	f.s.Tick(context.Background())
	get := func(query string) (int, metricsReport) {
		res := httpFixture(f, "GET", "/api/v1/metrics"+query, "", cookie, true)
		var out metricsReport
		_ = json.Unmarshal(res.Body.Bytes(), &out)
		return res.Code, out
	}
	for query, want := range map[string]int{"?days=8": 400, "?days=abc": 400, "?repo=nope": 400, "?repo=owner/unknown": 404, "?days=90&repo=" + testRepo: 200} {
		if code, _ := get(query); code != want {
			t.Errorf("%s: %d, want %d", query, code, want)
		}
	}
	// No sample: null, never 0.
	code, out := get("")
	o := out.Operations
	if code != 200 || out.WindowDays != 30 || o.MedianLeadTimeHours != nil || o.FirstPassChecksPct != nil || o.WithoutOwnerFixPct != nil ||
		o.ProviderSwitches != nil || o.DeploysFailed != nil || out.Usage.CachedPct != nil || len(out.Tasks) != 0 {
		t.Fatalf("empty: %d %+v", code, out)
	}

	now := utcNow()
	run := board.Run{ID: "one", Role: "engineer", CLI: "cli", Provider: "p", Model: "m", State: "succeeded",
		StartedAt: now.Add(-2 * time.Hour), FinishedAt: ptr(now.Add(-time.Hour)), InputTokens: 90, CachedInputTokens: 45, FreshInputTokens: 45, OutputTokens: 10}
	f.s.mu.Lock()
	f.s.record(testRepo, 99).Runs = []board.Run{run}
	f.s.mu.Unlock()
	f.s.viewMu.Lock()
	f.s.details[key(testRepo, 99)] = board.Detail{Item: board.Item{Repo: testRepo, Number: 99, Title: "Task", Stage: "done"}, Facts: &board.TaskFacts{
		History: []board.StageChange{{Stage: "ready", At: now.Add(-3 * time.Hour)}, {Stage: "pull-request", At: now.Add(-time.Hour)}, {Stage: "done", At: now}},
		Runs:    []board.Run{run}, Merged: true, MergedAt: ptr(now.Add(-30 * time.Minute)),
	}}
	f.s.viewMu.Unlock()
	_, out = get("?days=7")
	o = out.Operations
	if o.Done != 1 || o.LeadTimeSample != 1 || !near(o.MedianLeadTimeHours, 150*time.Minute) || *o.FirstPassChecksPct != 100 || o.FirstPassChecksSample != 1 ||
		*o.WithoutOwnerFixPct != 100 || *o.ProviderSwitches != 0 || o.StageHours["ready"] == nil || o.StageHours["done"] != nil {
		t.Fatalf("operations: %+v", o)
	}
	u := out.Usage
	if u.Runs != 1 || u.Total != 100 || *u.CachedPct != 50 || len(u.ByAgent) != 1 || u.ByAgent[0].CLI != "cli" || u.ByRole[0].Role != "engineer" || len(u.Daily) < 7 || u.DailyLimits.Tokens == 0 {
		t.Fatalf("usage: %+v", u)
	}
	if len(out.Tasks) != 1 || out.Tasks[0].Number != 99 {
		t.Fatalf("tasks: %+v", out.Tasks)
	}
	res := httpFixture(f, "GET", "/api/v1/items/"+testRepo+"/99", "", cookie, true)
	var d board.Detail
	if json.Unmarshal(res.Body.Bytes(), &d) != nil || d.Metrics == nil || d.Metrics.Runs != 1 {
		t.Fatalf("detail: %d %s", res.Code, res.Body)
	}
}
