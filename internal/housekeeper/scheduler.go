package housekeeper

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/sandboxbroker"
)

// Outcome is the result of one admission tick.
type Outcome string

const (
	// OutcomeStarted: one runner container was created.
	OutcomeStarted Outcome = "started"
	// OutcomeDeferred: admission refused; no container was created. A normal outcome, not an error to retry in a loop.
	OutcomeDeferred Outcome = "deferred"
	// OutcomeIdle: nothing to do (no eligible defect).
	OutcomeIdle Outcome = "idle"
)

// Reasons of a deferral or idle tick. Stable strings: they are metric labels and API deferral reasons.
const (
	ReasonPaused            = "paused"
	ReasonAPIUnavailable    = "api_unavailable"
	ReasonSnapshotStale     = "snapshot_stale"
	ReasonBrokerUnavailable = "broker_unavailable"
	ReasonProductActive     = "product_sandbox_active"
	ReasonConcurrency       = "concurrency_limit"
	ReasonDailyCap          = "daily_cap"
	ReasonHeadroomMemory    = "headroom_memory"
	ReasonHeadroomLoad      = "headroom_load"
	ReasonHeadroomDisk      = "headroom_disk"
	ReasonHeadroomUnknown   = "headroom_unavailable"
	ReasonBrokerRefused     = "broker_refused"
	ReasonStartFailed       = "start_failed"
	ReasonNoCandidate       = "no_eligible_defect"
)

// Decision is what a tick did.
type Decision struct {
	Outcome  Outcome
	Reason   string
	DefectID string
	RunID    string
}

// Event is one structured log line (JSON, one per line on the scheduler's output).
type Event struct {
	Time     string `json:"ts"`
	Event    string `json:"event"`
	Outcome  string `json:"outcome,omitempty"`
	Reason   string `json:"reason,omitempty"`
	DefectID string `json:"defect_id,omitempty"`
	RunID    string `json:"run_id,omitempty"`
	ExitCode *int   `json:"exit_code,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

// Scheduler is the trusted admission and lifecycle loop. All inputs are injected so admission is testable without a
// Docker daemon.
type Scheduler struct {
	Cfg    Config
	API    DefectSource
	Broker Broker
	Host   HostMetrics
	State  *State
	Now    func() time.Time
	// NewRunID returns a fresh, policy-valid run id.
	NewRunID func() string
	// Log receives structured events; nil discards.
	Log func(Event)
}

// NewScheduler wires production dependencies around cfg.
func NewScheduler(cfg Config, api DefectSource, broker Broker, host HostMetrics, state *State, out io.Writer) *Scheduler {
	enc := json.NewEncoder(out)
	return &Scheduler{
		Cfg: cfg, API: api, Broker: broker, Host: host, State: state,
		Now:      time.Now,
		NewRunID: randomRunID,
		Log:      func(e Event) { _ = enc.Encode(e) },
	}
}

func randomRunID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "hk-" + time.Now().UTC().Format("20060102t150405") + "-" + hex.EncodeToString(b[:])
}

func (s *Scheduler) log(e Event) {
	if s.Log == nil {
		return
	}
	e.Time = s.Now().UTC().Format(time.RFC3339)
	s.Log(e)
}

// Tick reaps finished runs, then makes at most ONE admission decision. Defer-by-default: every unreadable input
// refuses the run and creates no container.
func (s *Scheduler) Tick(ctx context.Context) Decision {
	now := s.Now()
	s.State.rollDay(now)
	s.State.pruneAccounted(now)
	s.reconcile(ctx)
	d := s.admit(ctx)
	switch d.Outcome {
	case OutcomeDeferred:
		s.State.Deferred[d.Reason]++
	case OutcomeStarted:
		s.State.Started++
	}
	s.State.LastTickUnix = s.Now().Unix()
	s.State.LastOutcome, s.State.LastReason = string(d.Outcome), d.Reason
	s.log(Event{Event: "tick", Outcome: string(d.Outcome), Reason: d.Reason, DefectID: d.DefectID, RunID: d.RunID})
	return d
}

// reconcile accounts every finished run once (from the container's own exit state, never from the agent) and removes
// it, so a finished container never lingers beyond one tick. Runs past their deadline are removed by the broker's own
// reaper; a leak is visible as an active run in the broker status.
func (s *Scheduler) reconcile(ctx context.Context) {
	runs, err := s.Broker.Runs(ctx)
	if err != nil {
		s.log(Event{Event: "reconcile_failed", Detail: err.Error()})
		return
	}
	for _, r := range runs {
		if r.Active() {
			continue
		}
		if _, done := s.State.Accounted[r.RunID]; !done {
			outcome := runOutcome(r)
			s.State.Accounted[r.RunID] = s.Now().Unix()
			s.State.Finished[outcome]++
			if !r.StartedAt.IsZero() && !r.FinishedAt.IsZero() && r.FinishedAt.After(r.StartedAt) {
				secs := r.FinishedAt.Sub(r.StartedAt).Seconds()
				s.State.LastRunSeconds = secs
				s.State.RunSecondsTotal += secs
			}
			code := r.ExitCode
			s.log(Event{Event: "run_finished", Outcome: outcome, DefectID: r.DefectID, RunID: r.RunID, ExitCode: &code})
		}
		if err := s.Broker.Remove(ctx, r.RunID); err != nil {
			s.log(Event{Event: "reap_failed", RunID: r.RunID, Detail: err.Error()})
			continue
		}
		s.State.Reaped++
		s.log(Event{Event: "reaped", RunID: r.RunID, DefectID: r.DefectID})
	}
}

// runOutcome classifies a finished run for the metrics. The authoritative outcome of a defect lives in the API; this
// only says how the container ended (omp exit codes: 3 max-cost reached, 4 output-schema violation).
func runOutcome(r sandboxbroker.HousekeeperRun) string {
	switch {
	case r.OOMKilled:
		return "oom_killed"
	case r.ExitCode == 0:
		return "exit_ok"
	case r.ExitCode == 3:
		return "max_cost"
	case r.ExitCode == 4:
		return "schema_violation"
	case r.ExitCode == 124 || r.ExitCode == 137 || r.ExitCode == 143:
		return "killed"
	default:
		return "exit_error"
	}
}

func (s *Scheduler) admit(ctx context.Context) Decision {
	now := s.Now()

	list, err := s.API.Defects(ctx)
	if err != nil {
		s.log(Event{Event: "api_error", Detail: err.Error()})
		return deferred(ReasonAPIUnavailable, "")
	}
	if list.Paused {
		return deferred(ReasonPaused, "")
	}
	if max := s.Cfg.MaxSnapshotAgeSeconds; max > 0 && (list.SnapshotTakenAt <= 0 || now.Unix()-list.SnapshotTakenAt > int64(max)) {
		return deferred(ReasonSnapshotStale, "")
	}
	status, err := s.Broker.Status(ctx)
	if err != nil {
		s.log(Event{Event: "broker_error", Detail: err.Error()})
		return deferred(ReasonBrokerUnavailable, "")
	}
	runs, err := s.Broker.Runs(ctx)
	if err != nil {
		s.log(Event{Event: "broker_error", Detail: err.Error()})
		return deferred(ReasonBrokerUnavailable, "")
	}

	inflight := map[string]bool{}
	for _, r := range runs {
		if r.Active() {
			inflight[r.DefectID] = true
		}
	}
	cand, ok := s.pickCandidate(list, inflight, now)
	if !ok {
		return Decision{Outcome: OutcomeIdle, Reason: ReasonNoCandidate}
	}

	if reason := s.refusal(status); reason != "" {
		return s.deferCandidate(ctx, cand, reason)
	}

	runID := s.NewRunID()
	run, err := s.Broker.Start(ctx, sandboxbroker.HousekeeperRunRequest{
		RunID:    runID,
		DefectID: cand.ID,
		Env:      s.runEnv(),
	})
	if err != nil {
		switch brokerCode(err) {
		case 423:
			return s.deferCandidate(ctx, cand, ReasonProductActive)
		case 429:
			return s.deferCandidate(ctx, cand, ReasonConcurrency)
		case 400, 409:
			s.log(Event{Event: "start_refused", DefectID: cand.ID, RunID: runID, Detail: err.Error()})
			return s.deferCandidate(ctx, cand, ReasonBrokerRefused)
		}
		s.log(Event{Event: "start_failed", DefectID: cand.ID, RunID: runID, Detail: err.Error()})
		return s.deferCandidate(ctx, cand, ReasonStartFailed)
	}
	s.State.DayStarts++
	s.State.FingerprintStarts[cand.Fingerprint]++
	s.State.LastStartUnix = now.Unix()
	return Decision{Outcome: OutcomeStarted, DefectID: cand.ID, RunID: run.RunID}
}

func deferred(reason, defectID string) Decision {
	return Decision{Outcome: OutcomeDeferred, Reason: reason, DefectID: defectID}
}

// refusal returns the first admission check that fails ("" = admitted), in a fixed order: worker priority first, then
// concurrency, caps and finally the host headroom. The run's own limits come from the broker status, never from a
// request.
func (s *Scheduler) refusal(st sandboxbroker.HousekeeperStatus) string {
	if st.ProductActive > 0 {
		return ReasonProductActive
	}
	limit := s.Cfg.MaxConcurrent
	if st.MaxConcurrent > 0 && st.MaxConcurrent < limit {
		limit = st.MaxConcurrent
	}
	if st.Active >= limit {
		return ReasonConcurrency
	}
	if s.State.DayStarts >= s.Cfg.MaxStartsPerDay {
		return ReasonDailyCap
	}

	h := s.Cfg.Headroom
	avail, err := s.Host.AvailableMemoryMB()
	if err != nil {
		return ReasonHeadroomUnknown
	}
	need := st.MemoryBytes/(1024*1024) + int64(h.MinAvailableMemoryMB)
	if avail < need {
		return ReasonHeadroomMemory
	}
	load, err := s.Host.Load1()
	cpus := s.Host.CPUs()
	if err != nil || cpus <= 0 {
		return ReasonHeadroomUnknown
	}
	if load/float64(cpus) > h.MaxLoadPerCPU {
		return ReasonHeadroomLoad
	}
	free, err := s.Host.FreeDiskMB(h.DiskPath)
	if err != nil {
		return ReasonHeadroomUnknown
	}
	if free < int64(h.MinFreeDiskMB) {
		return ReasonHeadroomDisk
	}
	return ""
}

// pickCandidate returns the oldest eligible defect (the API lists newest first): open, no live lease, not handed
// off, under its attempt cap and the scheduler's own per-fingerprint cap, its next_check_after elapsed, no closure
// waiting to be applied, and not already being worked on by a live run.
func (s *Scheduler) pickCandidate(list DefectList, inflight map[string]bool, now time.Time) (Defect, bool) {
	for i := len(list.Defects) - 1; i >= 0; i-- {
		d := list.Defects[i]
		if d.ID == "" || inflight[d.ID] {
			continue
		}
		switch strings.ToLower(d.Status) {
		case "done", "archived", "closed":
			continue
		}
		if d.Lease != nil && d.Lease.ExpiresAt > now.Unix() {
			continue
		}
		if d.Handoff || d.ApplyState == "pending_apply" {
			continue
		}
		if d.ClosureRequest != nil && d.ClosureRequest.State == "pending_apply" {
			continue
		}
		if d.AttemptCap > 0 && d.Attempts >= d.AttemptCap {
			continue
		}
		if d.NextCheckAfter != nil && *d.NextCheckAfter > now.Unix() {
			continue
		}
		if s.State.FingerprintStarts[d.Fingerprint] >= s.Cfg.MaxStartsPerFingerprint {
			continue
		}
		return d, true
	}
	return Defect{}, false
}

// deferCandidate records a deferral for the candidate defect and returns the deferred decision. The API call is
// best effort: whether or not it succeeds, no container exists.
func (s *Scheduler) deferCandidate(ctx context.Context, d Defect, reason string) Decision {
	next := s.Now().Add(time.Duration(s.Cfg.DeferBackoffSeconds) * time.Second).Unix()
	key := fmt.Sprintf("hk-defer-%s-%d", sanitizeKey(d.ID), s.Now().Unix())
	if err := s.API.Defer(ctx, d.ID, reason, next, key); err != nil {
		s.log(Event{Event: "defer_report_failed", DefectID: d.ID, Reason: reason, Detail: err.Error()})
	}
	return deferred(reason, d.ID)
}

func sanitizeKey(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		}
	}
	return b.String()
}

// runEnv is the allowlisted environment the broker accepts for a run; values come from the scheduler's own
// configuration and secret file, never from the defect or the agent.
func (s *Scheduler) runEnv() map[string]string {
	env := map[string]string{
		"HOUSEKEEPER_API_URL":          s.Cfg.Run.APIURL,
		"HOUSEKEEPER_AGENT_TOKEN":      s.Cfg.AgentToken,
		"HOUSEKEEPER_MINIMAX_BASE_URL": s.Cfg.Run.MinimaxBaseURL,
		"HOUSEKEEPER_ZAI_BASE_URL":     s.Cfg.Run.ZaiBaseURL,
	}
	for k, v := range map[string]string{
		"HOUSEKEEPER_MODEL":          s.Cfg.Run.Model,
		"HOUSEKEEPER_FALLBACK_MODEL": s.Cfg.Run.FallbackModel,
		"HOUSEKEEPER_FORGE_REPO":     s.Cfg.Run.ForgeRepo,
		"HOUSEKEEPER_FORGE_TOKEN":    s.Cfg.ForgeToken,
	} {
		if v != "" {
			env[k] = v
		}
	}
	return env
}
