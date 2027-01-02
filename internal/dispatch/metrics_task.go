package dispatch

import (
	"slices"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

// The delivery metrics of one task (docs/v2/metrics.md). taskFacts gathers them from the card and the record;
// taskMetrics computes them and has no other input, so the numbers of any moment can be tested.

func taskFacts(c card, r *record) *board.TaskFacts {
	f := &board.TaskFacts{History: c.history, Blocks: c.blocks}
	if c.issue.State == "closed" {
		f.ClosedAt = ptr(c.issue.Updated.UTC())
	}
	if r == nil {
		return f
	}
	f.Runs = uniqueRuns(r.allRuns())
	f.Merged, f.MergedAt, f.PullOpenedAt = r.PullMerged, r.PullMergedAt, r.PullOpenedAt
	f.AutoContinues, f.OwnerReviewed = r.InfraAutoContinues, r.OwnerReview > 0
	for _, m := range r.Messages {
		if m.From != fromOwner {
			continue
		}
		f.OwnerMessaged = true
		switch {
		case m.Mode == modeAdjust:
			f.Adjustments = append(f.Adjustments, m.At)
		case m.To == toLead:
			f.LeadMessages = append(f.LeadMessages, m.At)
		}
	}
	if r.Closed != nil && c.issue.State == "closed" {
		f.ClosedAt, f.Cancelled = ptr(r.Closed.At), r.Closed.Outcome == closeOutcomeCancelled
	}
	if r.Readiness != nil {
		f.ReadinessRounds = r.Readiness.Rounds
	}
	for _, round := range r.Rounds {
		if round.Origin != nil {
			f.Returns = append(f.Returns, board.ReturnFact{From: round.Origin.From, At: round.StartedAt})
		}
	}
	return f
}

func uniqueRuns(runs []board.Run) []board.Run {
	seen := map[string]bool{}
	return slices.DeleteFunc(runs, func(run board.Run) bool {
		if run.ID == "" {
			return false
		}
		again := seen[run.ID]
		seen[run.ID] = true
		return again
	})
}

// runSpan is when a run was at work. A queued run has not worked; a running one works until now.
func runSpan(run board.Run, now time.Time) (board.TimeSpan, bool) {
	end := now
	if run.FinishedAt != nil {
		end = *run.FinishedAt
	}
	if run.State == "queued" || run.StartedAt.IsZero() || !end.After(run.StartedAt) {
		return board.TimeSpan{}, false
	}
	return board.TimeSpan{From: run.StartedAt, To: end}, true
}

// mergedAt is when the task was merged. Older records have no time: the entry into staging or done that followed
// the pull request stands for it.
func mergedAt(f board.TaskFacts) *time.Time {
	if f.MergedAt != nil {
		return ptr(f.MergedAt.UTC())
	}
	if !f.Merged {
		return nil
	}
	after := f.PullOpenedAt
	if n := slices.IndexFunc(f.History, func(h board.StageChange) bool { return h.Stage == "pull-request" }); n >= 0 {
		after = f.History[n].At
	}
	for _, h := range f.History {
		if (h.Stage == "staging" || h.Stage == "done") && !h.At.Before(after) {
			return ptr(h.At)
		}
	}
	return nil
}

// doneAt is when the task reached done, if it is still there.
func doneAt(f board.TaskFacts) *time.Time {
	if n := len(f.History); n > 0 && f.History[n-1].Stage == "done" {
		return ptr(f.History[n-1].At)
	}
	return nil
}

func isMissingInfoStop(run board.Run) bool {
	if run.Role != "engineer" || run.ProblemType != ProblemDecision {
		return false
	}
	return run.ProblemReasonID == "engineer_blocked" || run.ProblemReasonID == "human_input" || run.BlockedReason != ""
}

func taskMetrics(f board.TaskFacts, now time.Time) board.TaskMetrics {
	m := board.TaskMetrics{Stages: []board.StageTime{}, Blocked: len(f.Blocks), ReadinessRounds: f.ReadinessRounds, Returns: len(f.Returns), MergedAt: mergedAt(f)}
	if len(f.Returns) > 0 {
		m.ReturnsByFrom = map[string]int{}
		for _, ret := range f.Returns {
			m.ReturnsByFrom[ret.From]++
		}
	}
	var agents []board.TimeSpan
	var agentTime time.Duration
	var tokens board.TokenTotals
	var splitInput int64
	for _, run := range f.Runs {
		if run.State == "queued" {
			continue
		}
		m.Runs++
		if run.State == "failed" {
			m.FailedRuns++
		}
		if run.TookOverFrom != "" {
			m.AgentChanges++
		}
		if isMissingInfoStop(run) {
			m.MissingInfoStops++
		}
		if span, ok := runSpan(run, now); ok {
			agents = append(agents, span)
			agentTime += span.To.Sub(span.From)
		}
		addTokens(&tokens, &splitInput, run)
		if run.Review != nil {
			for severity, n := range run.Review.Findings {
				if m.Findings == nil {
					m.Findings = map[string]int{}
				}
				m.Findings[severity] += n
			}
		}
	}
	if m.Runs > 0 {
		m.AgentHours = ptr(agentTime.Hours())
		tokens.CachedPct = percent(tokens.CachedInput, splitInput)
		m.Tokens = &tokens
	}

	// The time of the task stops where it ended.
	end := now
	for _, at := range []*time.Time{doneAt(f), f.ClosedAt} {
		if at != nil && at.Before(end) {
			end = *at
		}
	}
	byStage := map[string]*board.StageTime{}
	stays := map[string][]board.TimeSpan{}
	for n, h := range f.History {
		if h.Stage == "" || h.Stage == "done" {
			continue
		}
		to := end
		if n+1 < len(f.History) {
			to = f.History[n+1].At
		}
		if to.Before(h.At) {
			to = h.At
		}
		if byStage[h.Stage] == nil {
			byStage[h.Stage] = &board.StageTime{Stage: h.Stage}
		}
		byStage[h.Stage].Hours += to.Sub(h.At).Hours()
		byStage[h.Stage].Entries++
		stays[h.Stage] = append(stays[h.Stage], board.TimeSpan{From: h.At, To: to})
	}
	for _, stage := range stages {
		if t := byStage[stage]; t != nil {
			m.Stages = append(m.Stages, *t)
		}
	}

	if n := slices.IndexFunc(f.History, func(h board.StageChange) bool { return h.Stage == "ready" }); n >= 0 {
		m.StartedAt = ptr(f.History[n].At)
	} else {
		for _, run := range f.Runs {
			if run.State != "queued" && !run.StartedAt.IsZero() && (m.StartedAt == nil || run.StartedAt.Before(*m.StartedAt)) {
				m.StartedAt = ptr(run.StartedAt.UTC())
			}
		}
	}

	var ownerFix bool
	m.Corrections, ownerFix = corrections(f, m.StartedAt)
	waited := waitingBlocks(f, end)
	ownerFix = ownerFix || len(waited) > 0 || f.OwnerMessaged || f.OwnerReviewed

	if m.MergedAt != nil && m.Runs > 0 {
		m.WithoutOwnerFix = ptr(!ownerFix)
	}
	reviewed := m.MergedAt != nil || len(stays["pull-request"]) > 0
	switch {
	case m.Corrections.CI > 0:
		m.FirstPassChecks = ptr(false)
	case reviewed && m.Runs > 0 && m.Corrections.Unknown == 0:
		m.FirstPassChecks = ptr(true)
	}

	if m.StartedAt == nil {
		return m
	}
	until := end
	if m.MergedAt != nil {
		until = *m.MergedAt
		if !until.Before(*m.StartedAt) {
			m.LeadTimeHours = ptr(until.Sub(*m.StartedAt).Hours())
		}
	}
	window := board.TimeSpan{From: *m.StartedAt, To: until}
	owner := append(slices.Clone(stays["pull-request"]), waited...)
	work := covered(window, agents)
	waiting := covered(window, agents, owner) - work
	ci := covered(window, agents, owner, stays["review"]) - work - waiting
	total := max(until.Sub(*m.StartedAt), 0)
	m.OwnerWaitHours = ptr(covered(window, owner).Hours())
	m.Breakdown = &board.TimeBreakdown{AgentsHours: work.Hours(), CIHours: ci.Hours(), OwnerHours: waiting.Hours(),
		OtherHours: (total - work - waiting - ci).Hours()}
	return m
}

// corrections counts the times the work went back from Review or later, and why. It also reports whether the
// Owner asked for one of them.
func corrections(f board.TaskFacts, started *time.Time) (board.Corrections, bool) {
	var c board.Corrections
	ownerFix := false
	var since time.Time // when the work that is now going back was begun
	for n := 1; n < len(f.History); n++ {
		from, to := f.History[n-1].Stage, f.History[n].Stage
		at := f.History[n].At
		byOwner := f.History[n].ByOwner && stageRank(to) < stageRank(from) && started != nil && at.After(*started)
		ownerFix = ownerFix || byOwner
		back := (from == "review" || from == "pull-request" || from == "staging") && (to == "in-progress" || to == "refining")
		if back {
			within := func(t time.Time) bool { return !t.Before(since) && !t.After(at) }
			c.Total++
			switch {
			case slices.ContainsFunc(f.Runs, func(run board.Run) bool {
				return run.Review != nil && run.Review.Decision == "changes_requested" && run.FinishedAt != nil && within(*run.FinishedAt)
			}):
				c.Review++
			case byOwner || slices.ContainsFunc(f.Adjustments, within) || to == "refining" && slices.ContainsFunc(f.LeadMessages, within):
				c.Owner++
				ownerFix = true
			case f.OwnerReviewed:
				// The review of the Owner has no time on record: this return may be it.
				c.Unknown++
			default:
				c.CI++
			}
		}
		if to == "in-progress" {
			since = at
		}
	}
	return c, ownerFix
}

// waitingBlocks are the blocks that waited for the Owner. The timeline does not say who asked the dispatcher to
// lift a block, so as many of the shortest ones as the factory lifted by itself are left out.
func waitingBlocks(f board.TaskFacts, end time.Time) []board.TimeSpan {
	var lifted, open []board.TimeSpan
	for _, b := range f.Blocks {
		if b.To.IsZero() {
			b.To = end
			open = append(open, b)
		} else {
			lifted = append(lifted, b)
		}
	}
	slices.SortStableFunc(lifted, func(a, b board.TimeSpan) int { return int(a.To.Sub(a.From) - b.To.Sub(b.From)) })
	return append(lifted[min(f.AutoContinues, len(lifted)):], open...)
}

// covered is how much of the window at least one span covers.
func covered(window board.TimeSpan, groups ...[]board.TimeSpan) time.Duration {
	all := slices.Concat(groups...)
	slices.SortFunc(all, func(a, b board.TimeSpan) int { return a.From.Compare(b.From) })
	var total time.Duration
	from := window.From
	for _, span := range all {
		start, to := span.From, span.To
		if start.Before(from) {
			start = from
		}
		if to.After(window.To) {
			to = window.To
		}
		if to.After(start) {
			total += to.Sub(start)
			from = to
		}
	}
	return total
}

// addTokens adds one run. splitInput is the input of the runs that say how much of it came from the cache.
func addTokens(t *board.TokenTotals, splitInput *int64, run board.Run) {
	t.Input += run.InputTokens
	t.FreshInput += run.FreshInputTokens
	t.CachedInput += run.CachedInputTokens
	t.Output += run.OutputTokens
	t.Total += run.InputTokens + run.OutputTokens
	if run.FreshInputTokens+run.CachedInputTokens > 0 {
		*splitInput += run.InputTokens
	}
}

func percent(part, whole int64) *float64 {
	if whole <= 0 {
		return nil
	}
	return ptr(float64(part) / float64(whole) * 100)
}
