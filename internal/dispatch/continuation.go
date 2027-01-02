package dispatch

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
)

// A task stopped by the infrastructure goes on by itself once the dispatcher has verified that the cause is gone
// (docs/v2/dispatcher.md). The count is per task and consumes no attempt.

const (
	infraAutoContinueMax      = 2
	infraAutoContinueCooldown = 30 * time.Second
	infraHealthCheckTimeout   = 3 * time.Second
	// After this long without the cause being verified as gone, the dashboard asks the owner. The factory
	// still continues if it later is.
	infraVerifyPatience = 15 * time.Minute

	noteCheckoutRedone = "As alterações não publicadas desta execução não puderam ser recuperadas. A Factory recomeçou a partir da branch publicada."
)

func autoContinueVerifiable(reasonID string) bool {
	switch reasonID {
	case "interrupted", "factory", "checkout_lost", "sandbox_memory":
		return true
	}
	return false
}

// runnerHealthy probes the runner HTTP server on its private Unix socket using
// the same lightweight request as healthcheck.py (GET /runs/ returns 404).
func (s *Service) runnerHealthy(ctx context.Context) bool {
	tctx, cancel := context.WithTimeout(ctx, infraHealthCheckTimeout)
	defer cancel()
	_, err := s.runner.call(tctx, http.MethodGet, "", nil)
	if !errors.Is(err, errRunnerMissing) && err != nil {
		return false
	}
	// With the agent runtime both servers must answer: either may hold the next run.
	return !s.agentMode() || s.agentRuntime.healthy(tctx)
}

func (s *Service) needsInfraHealthProbeLocked() bool {
	for _, r := range s.state.data.Items {
		if s.autoContinueReason(r) != "" {
			return true
		}
	}
	return false
}

func (r *record) lastRunID() string {
	if len(r.Runs) == 0 {
		return ""
	}
	return r.Runs[len(r.Runs)-1].ID
}

// autoContinueReason is the reason of a stop the factory may still end by itself, or "".
func (s *Service) autoContinueReason(r *record) string {
	if r == nil || r.Active != nil || r.Closing != nil || r.Closed != nil || r.tamperOpen() || r.BlockedReason == "" ||
		r.InfraAutoContinues >= infraAutoContinueMax || (r.InfraHeld != "" && r.InfraHeld == r.lastRunID()) {
		return ""
	}
	info := classifyProblem(r.BlockedReason, "", "", false)
	if info.Type != ProblemInfrastructure || !autoContinueVerifiable(info.ReasonID) {
		return ""
	}
	// The same run with the same memory would fail the same way.
	if info.ReasonID == "sandbox_memory" && s.moreSandboxMemory(r) == 0 {
		return ""
	}
	return info.ReasonID
}

// continuationPending says whether the owner is still told that nothing is asked of them.
func (s *Service) continuationPending(r *record, now time.Time) bool {
	if s.autoContinueReason(r) == "" {
		return false
	}
	if len(r.Runs) == 0 {
		return true
	}
	finished := r.Runs[len(r.Runs)-1].FinishedAt
	return finished == nil || now.Sub(*finished) < infraVerifyPatience
}

// moreSandboxMemory is the memory of the next run of a task whose sandbox ran out of it: twice as much, up to
// what the broker gives one sandbox. 0 means that nothing can change. Only the agent runtime takes a size, and a
// run without one already gets the most there is.
func (s *Service) moreSandboxMemory(r *record) int {
	used := max(r.SandboxMemoryMB, s.cfg.RunMemoryMB)
	if !s.agentMode() || used == 0 || used >= s.cfg.SandboxMaxMB {
		return 0
	}
	sized := func(w agentWork) bool { return w.Keep && w.From != nil && w.From.CLI != cliHermes }
	if !slices.ContainsFunc(r.AgentQueue, sized) {
		return 0
	}
	return min(2*used, s.cfg.SandboxMaxMB)
}

// openProblem names a problem of the health feed that a run of this CLI would meet again, or "".
func openProblem(feed healthFeed, cli string) string {
	needed := []string{"sandbox-broker", "sandbox-egress-proxy", "credential-gateway", "dispatcher-egress-proxy"}
	if cli == "" || cli == cliHermes {
		needed = append(needed, "hermes", "hermes-runner", "hermes-egress-proxy")
	} else {
		needed = append(needed, "agent-runtime", "agent-"+cli, "agent-"+cli+"-egress", "agent-"+cli+"-gateway")
	}
	for _, p := range feed.Problems {
		// An OOM kill is not listed here: the sandbox that ran out of memory is one.
		server := p.Code == "docker" || p.Code == "disk" || p.Code == "memory"
		if p.State == healthStateOpen && (server || slices.Contains(needed, p.Target)) {
			return p.ID
		}
	}
	return ""
}

// causeGone verifies what can be verified about the cause, beyond the runners answering.
func (s *Service) causeGone(ctx context.Context, c card, r *record, reasonID string) bool {
	if reasonID == "interrupted" {
		return true
	}
	cli := ""
	if len(r.Runs) > 0 {
		cli = r.Runs[len(r.Runs)-1].CLI
	}
	if feed, ok := s.readHealth(utcNow()); ok && openProblem(feed, cli) != "" {
		return false
	}
	return reasonID != "checkout_lost" || s.newCheckoutPossible(ctx, c, r)
}

// newCheckoutPossible makes the checkout the next run needs, from the published branch, and removes it. A branch
// that no longer holds what the factory saved there stays with the owner: continuing would drop that work.
func (s *Service) newCheckoutPossible(ctx context.Context, c card, r *record) bool {
	id := strings.ToLower(rand.Text())
	defer s.removeCheckoutDirs(c, id)
	base, err := s.g.defaultBranch(ctx, c.repo)
	var token string
	if err == nil {
		token, err = s.g.token(ctx, c.repo)
	}
	if err == nil {
		_, err = s.checkout(c, id).prepare(ctx, token, base, branch(c.issue.Number), r.Head, r.UnpublishedHead)
	}
	if err == nil {
		return true
	}
	slog.Warn("a new checkout is not possible yet", "repo", c.repo, "issue", c.issue.Number, "error", err)
	if errors.Is(err, errBranchChanged) {
		r.InfraHeld = r.lastRunID()
	}
	// The next try waits for the cooldown.
	r.InfraLastContinueAt = utcNow()
	if err := s.save(); err != nil {
		slog.Warn("could not save the state", "error", err)
	}
	return false
}

func (s *Service) tryAutoContinueInfraLocked(ctx context.Context, c *card, r *record, runnerOK bool) (bool, error) {
	if !runnerOK {
		return false, nil
	}
	reasonID := s.autoContinueReason(r)
	if reasonID == "" || !c.item.Blocked || c.issue.State != "open" || !c.valid || s.isProjectPausedLocked(c.repo) {
		return false, nil
	}
	if len(c.undetermined) > 0 || len(unackedTampers(c.tampers, r.TamperAcks)) > 0 {
		return false, nil
	}
	if !s.dispatcherSetBlocked(*c) {
		return false, nil
	}
	now := utcNow()
	if !r.InfraLastContinueAt.IsZero() && now.Sub(r.InfraLastContinueAt) < infraAutoContinueCooldown {
		return false, nil
	}
	if len(r.Runs) > 0 {
		if fin := r.Runs[len(r.Runs)-1].FinishedAt; fin != nil && now.Sub(*fin) < infraAutoContinueCooldown {
			return false, nil
		}
	}
	if !s.causeGone(ctx, *c, r, reasonID) {
		return false, nil
	}
	if slices.ContainsFunc(c.issue.Labels, func(l label) bool { return l.Name == "blocked" }) {
		if err := s.labels(ctx, *c, "", nil, []string{"blocked"}); err != nil {
			return false, err
		}
		c.issue.Labels = slices.DeleteFunc(c.issue.Labels, func(l label) bool { return l.Name == "blocked" })
	}
	switch reasonID {
	case "sandbox_memory":
		r.SandboxMemoryMB = s.moreSandboxMemory(r)
	case "checkout_lost":
		if len(r.Runs) > 0 {
			r.Runs[len(r.Runs)-1].Warning = ptr(noteCheckoutRedone)
		}
	}
	r.InfraAutoContinues++
	r.InfraLastContinueAt = now
	r.BlockedReason = ""
	r.BlockPending = false
	c.item.Blocked = false
	slog.Info("infrastructure stop auto-continued after verification", "repo", c.repo, "issue", c.issue.Number,
		"cause", reasonID, "sandbox_memory_mb", r.SandboxMemoryMB, "attempt", r.InfraAutoContinues, "max", infraAutoContinueMax)
	if err := s.save(); err != nil {
		return false, err
	}
	s.phaseWake = true
	return true, nil
}
