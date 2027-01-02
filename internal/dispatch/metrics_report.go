package dispatch

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

// The metrics of a window (docs/v2/metrics.md), shared by the dashboard and Telegram. It reads the state and the
// view of the dispatcher and never GitHub.

const reportTasks = 20

type metricsReport struct {
	WindowDays int               `json:"window_days"`
	Repo       string            `json:"repo,omitempty"`
	Operations metricsOperations `json:"operations"`
	Usage      metricsUsageData  `json:"usage"`
	Tasks      []metricsTask     `json:"tasks"`
	Nodes      []nodeMetrics     `json:"nodes"`
}

type metricsOperations struct {
	Done                  int                 `json:"done"`
	WithoutOwnerFixPct    *float64            `json:"without_owner_fix_pct"`
	WithoutOwnerFixSample int                 `json:"without_owner_fix_sample"`
	FirstPassChecksPct    *float64            `json:"first_pass_checks_pct"`
	FirstPassChecksSample int                 `json:"first_pass_checks_sample"`
	MedianLeadTimeHours   *float64            `json:"median_lead_time_hours"`
	LeadTimeSample        int                 `json:"lead_time_sample"`
	MedianOwnerWaitHours  *float64            `json:"median_owner_wait_hours"`
	StageHours            map[string]*float64 `json:"stage_hours"`
	DeploysFailed         *int                `json:"deploys_failed"` // the factory has no deployment data
	OwnerInterventions    int                 `json:"owner_interventions"`
	Returns               int                 `json:"returns"`
	ReturnsByFrom         map[string]int      `json:"returns_by_from,omitempty"`
	ProviderSwitches      *int                `json:"provider_switches"`
}

type usageGroup struct {
	Runs   int     `json:"runs"`
	Failed int     `json:"failed"`
	Hours  float64 `json:"hours"`
	board.TokenTotals
	splitInput int64
}

type metricsAgent struct {
	CLI      string `json:"cli,omitempty"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	usageGroup
}

type metricsRole struct {
	Role string `json:"role"`
	usageGroup
}

type metricsDay struct {
	Date   string `json:"date"`
	Runs   int    `json:"runs"`
	Tokens int64  `json:"tokens"`
}

type metricsUsageData struct {
	Runs       int     `json:"runs"`
	FailedRuns int     `json:"failed_runs"`
	AgentHours float64 `json:"agent_hours"`
	board.TokenTotals
	AverageRunHours *float64       `json:"average_run_hours"`
	ByAgent         []metricsAgent `json:"by_agent"`
	ByRole          []metricsRole  `json:"by_role"`
	Daily           []metricsDay   `json:"daily"`
	DailyLimits     struct {
		Runs   *int  `json:"runs"` // nil with the agent runtime, which has no daily number of runs
		Tokens int64 `json:"tokens"`
	} `json:"daily_limits"`
}

type metricsTask struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Title  string `json:"title"`
	Stage  string `json:"stage"`
	board.TaskMetrics
	activity time.Time
}

func (g *usageGroup) add(run board.Run, worked time.Duration) {
	g.Runs++
	if run.State == "failed" {
		g.Failed++
	}
	g.Hours += worked.Hours()
	addTokens(&g.TokenTotals, &g.splitInput, run)
	g.CachedPct = percent(g.CachedInput, g.splitInput)
}

func (s *Service) report(since, now time.Time, repo string) metricsReport {
	out := metricsReport{Tasks: []metricsTask{}}
	sameRepo := func(other string) bool { return repo == "" || strings.EqualFold(other, repo) }

	s.mu.Lock()
	var runs []board.Run
	archivedByKey := map[string]board.Detail{}
	for k, r := range s.state.data.Items {
		if owner, _ := splitKey(k); sameRepo(owner) {
			runs = append(runs, uniqueRuns(r.allRuns())...)
			if r.Archived != nil && r.Archived.Facts != nil {
				archivedByKey[k] = board.Detail{Item: r.Archived.Item, Facts: r.Archived.Facts}
			}
		}
	}
	budgets := map[string]budget{}
	for day, b := range s.state.data.Days {
		budgets[day] = b
	}
	out.Usage.DailyLimits.Tokens = s.cfg.DailyTokens
	if !s.agentMode() {
		out.Usage.DailyLimits.Runs = ptr(s.cfg.DailyRuns)
	}
	s.mu.Unlock()

	s.viewMu.RLock()
	var details []board.Detail
	seen := map[string]bool{}
	for k, d := range s.details {
		if d.Facts != nil && sameRepo(d.Repo) {
			details = append(details, d)
			seen[k] = true
		}
	}
	s.viewMu.RUnlock()
	for k, d := range archivedByKey {
		if !seen[k] {
			details = append(details, d)
		}
	}

	usage(&out, runs, budgets, since, now, repo == "")
	delivery(&out, details, since, now)
	return out
}

func usage(out *metricsReport, runs []board.Run, budgets map[string]budget, since, now time.Time, factory bool) {
	u := &out.Usage
	var total usageGroup
	agents := map[[3]string]*usageGroup{}
	roles := map[string]*usageGroup{}
	days := map[string]*metricsDay{}
	switches, finished := 0, 0
	var finishedTime time.Duration
	for _, run := range runs {
		if run.State == "queued" || run.StartedAt.Before(since) || run.StartedAt.After(now) {
			continue
		}
		var worked time.Duration
		if span, ok := runSpan(run, now); ok {
			worked = span.To.Sub(span.From)
			if run.FinishedAt != nil {
				finished++
				finishedTime += worked
			}
		}
		total.add(run, worked)
		agent := [3]string{run.CLI, run.Provider, run.Model}
		if agents[agent] == nil {
			agents[agent] = &usageGroup{}
		}
		agents[agent].add(run, worked)
		if roles[run.Role] == nil {
			roles[run.Role] = &usageGroup{}
		}
		roles[run.Role].add(run, worked)
		date := run.StartedAt.UTC().Format(time.DateOnly)
		if days[date] == nil {
			days[date] = &metricsDay{Date: date}
		}
		days[date].Runs++
		days[date].Tokens += run.InputTokens + run.OutputTokens
		if run.TookOverFrom != "" {
			switches++
		}
	}
	u.Runs, u.FailedRuns, u.AgentHours, u.TokenTotals = total.Runs, total.Failed, total.Hours, total.TokenTotals
	if finished > 0 {
		u.AverageRunHours = ptr(finishedTime.Hours() / float64(finished))
	}
	if total.Runs > 0 {
		out.Operations.ProviderSwitches = ptr(switches)
	}
	u.ByAgent, u.ByRole, u.Daily = []metricsAgent{}, []metricsRole{}, []metricsDay{}
	for k, g := range agents {
		u.ByAgent = append(u.ByAgent, metricsAgent{CLI: k[0], Provider: k[1], Model: k[2], usageGroup: *g})
	}
	slices.SortFunc(u.ByAgent, func(a, b metricsAgent) int {
		return cmp.Or(cmp.Compare(b.Total, a.Total), cmp.Compare(b.Runs, a.Runs), cmp.Compare(a.CLI+a.Provider+a.Model, b.CLI+b.Provider+b.Model))
	})
	for role, g := range roles {
		u.ByRole = append(u.ByRole, metricsRole{Role: role, usageGroup: *g})
	}
	slices.SortFunc(u.ByRole, func(a, b metricsRole) int { return cmp.Compare(a.Role, b.Role) })
	for day := since.UTC().Truncate(24 * time.Hour); !day.After(now); day = day.AddDate(0, 0, 1) {
		date := day.Format(time.DateOnly)
		d := metricsDay{Date: date}
		if v := days[date]; v != nil {
			d = *v
		}
		// For the whole factory, what counts against the limits is the budget of the day.
		if b, ok := budgets[date]; ok && factory {
			d.Runs, d.Tokens = b.Runs, b.Tokens
		}
		u.Daily = append(u.Daily, d)
	}
}

func delivery(out *metricsReport, details []board.Detail, since, now time.Time) {
	o := &out.Operations
	var leads, waits []float64
	var firstPass, withoutFix int
	stageSum, stageTasks := map[string]float64{}, map[string]int{}
	for _, d := range details {
		f := *d.Facts
		m := taskMetrics(f, now)
		for _, b := range f.Blocks {
			if !b.From.Before(since) {
				o.OwnerInterventions++
			}
		}
		for _, ret := range f.Returns {
			if !ret.At.Before(since) {
				o.Returns++
				if o.ReturnsByFrom == nil {
					o.ReturnsByFrom = map[string]int{}
				}
				o.ReturnsByFrom[ret.From]++
			}
		}
		var activity time.Time
		for _, run := range f.Runs {
			if run.StartedAt.After(activity) {
				activity = run.StartedAt
			}
		}
		// A task is delivered when agents worked on it and it was merged or reached done. One the Owner closed
		// without that does not count.
		done := doneAt(f)
		delivered := m.MergedAt
		if delivered == nil {
			delivered = done
		}
		counts := m.Runs > 0 && !f.Cancelled
		if delivered != nil && delivered.After(activity) {
			activity = *delivered
		}
		if counts && done != nil && !done.Before(since) {
			o.Done++
		}
		if counts && delivered != nil && !delivered.Before(since) {
			for _, t := range m.Stages {
				stageSum[t.Stage] += t.Hours
				stageTasks[t.Stage]++
			}
		}
		if counts && m.MergedAt != nil && !m.MergedAt.Before(since) {
			if m.LeadTimeHours != nil {
				leads = append(leads, *m.LeadTimeHours)
				waits = append(waits, *m.OwnerWaitHours)
			}
			if m.FirstPassChecks != nil {
				o.FirstPassChecksSample++
				if *m.FirstPassChecks {
					firstPass++
				}
			}
			if m.WithoutOwnerFix != nil {
				o.WithoutOwnerFixSample++
				if *m.WithoutOwnerFix {
					withoutFix++
				}
			}
		}
		if (m.Runs > 0 || m.MergedAt != nil) && !activity.Before(since) {
			out.Tasks = append(out.Tasks, metricsTask{Repo: d.Repo, Number: d.Number, Title: d.Title, Stage: d.Stage, TaskMetrics: m, activity: activity})
		}
	}
	o.FirstPassChecksPct = percent(int64(firstPass), int64(o.FirstPassChecksSample))
	o.WithoutOwnerFixPct = percent(int64(withoutFix), int64(o.WithoutOwnerFixSample))
	o.LeadTimeSample = len(leads)
	o.MedianLeadTimeHours, o.MedianOwnerWaitHours = median(leads), median(waits)
	o.StageHours = map[string]*float64{}
	for _, stage := range stages {
		o.StageHours[stage] = nil
		if n := stageTasks[stage]; n > 0 {
			o.StageHours[stage] = ptr(stageSum[stage] / float64(n))
		}
	}
	slices.SortFunc(out.Tasks, func(a, b metricsTask) int {
		return cmp.Or(b.activity.Compare(a.activity), cmp.Compare(a.Repo, b.Repo), b.Number-a.Number)
	})
	out.Tasks = out.Tasks[:min(len(out.Tasks), reportTasks)]
}

func median(values []float64) *float64 {
	n := len(values)
	if n == 0 {
		return nil
	}
	slices.Sort(values)
	return ptr((values[(n-1)/2] + values[n/2]) / 2)
}
