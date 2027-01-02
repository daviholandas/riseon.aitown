package dispatch

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
	"github.com/daviholandas/riseon.aitown/internal/fsx"
)

// This file starts and submits the runs the agent runtime is configured for. A Hermes choice still goes to the
// old runner, with its one model.

const (
	queuedNoRoom   = "Na fila: o servidor não tem espaço para mais um agente agora."
	waitingForRoom = "O servidor não tem espaço para mais um agente agora."
	noRoomBackoff  = 30 * time.Second
)

var noRoomWait = noRoomBackoff

// assignAgentLocked puts the planned agent on a new run: what the owner sees of it, the counters, the pinned
// configuration and the note for the agent that takes over.
func (s *Service) assignAgentLocked(c card, r *record, x *execution, run *board.Run, w agentWork) (changed bool) {
	entry := *w.Agent
	if r.AgentChains == nil {
		r.AgentChains = map[string][]AgentEntry{}
	}
	if chain := s.chainFor(r, w.Role); len(r.AgentChains[w.Role]) == 0 || !slices.Contains(chain, entry) {
		// Taken from the current configuration: the item had none yet, or it waited and took a new one.
		r.AgentChains[w.Role] = s.choices.current(w.Role, s.models).Entries
	}
	// The review belongs to the development: an order saved while the Engineer works is for the next item.
	if w.Role == "engineer" && len(r.AgentChains["reviewer"]) == 0 {
		r.AgentChains["reviewer"] = s.choices.current("reviewer", s.models).Entries
	}
	// Notified stays: a run that never starts goes back to the same wait, which was already reported.
	w.Waiting, w.WaitingSince, w.NotBefore = "", time.Time{}, time.Time{}
	w.TokenLimit, w.TaskCapped, w.PartCapped = s.cfg.RunTokenLimit, false, false
	if left := s.taskLeftLocked(r); left < w.TokenLimit {
		w.TokenLimit, w.TaskCapped = left, true
	}
	if r.own != nil {
		if left := r.own.TokenBudget - r.taskTokens(s.cfg.RunTokenReserve); left < w.TokenLimit {
			w.TokenLimit, w.TaskCapped, w.PartCapped = left, false, true
		}
	}
	w.MemoryMB = r.SandboxMemoryMB
	x.Work = &w
	if entry.CLI == cliHermes {
		x.Models = []ModelEntry{{Provider: entry.Provider, Model: entry.Model}}
	} else {
		x.Models = nil
		s.routes.add(x.ID)
	}
	run.CLI, run.Provider, run.Model = entry.CLI, entry.Provider, entry.Model
	if w.From != nil {
		run.TookOverFrom, run.TakeoverReason = w.From.label(), w.Reason
		if *w.From != entry {
			changed = w.Told == nil || *w.Told != entry
			w.Told = &entry
			if r.AgentChanges == nil {
				r.AgentChanges = map[string]int{}
			}
			r.AgentChanges[w.Stage]++
			slog.Info("agent changed", "repo", c.repo, "issue", c.issue.Number, "run_id", x.ID, "from", w.From.label(), "to", entry.label(), "reason", w.Why)
		}
		x.Work.Told = w.Told
		x.Prompt = s.withTakeoverNote(x.Prompt, r, w)
	}
	r.dequeue(w.Role)
	return changed
}

// submitRun sends the run to the server of its agent.
func (s *Service) submitRun(ctx context.Context, x *execution) (result, error) {
	if x.Work == nil {
		return s.runner.call(ctx, "POST", "", &runRequest{Role: x.Role, ID: x.ID, Prompt: x.Prompt, Models: x.Models, TokenLimit: s.cfg.RunTokenLimit})
	}
	return s.sendAgentRun(ctx, *x.Work.Agent, x.Role, x.ID, x.Prompt, x.Models, x.Work.TokenLimit, max(s.cfg.RunMemoryMB, x.Work.MemoryMB))
}

func (s *Service) sendAgentRun(ctx context.Context, e AgentEntry, role, id, prompt string, models []ModelEntry, tokenLimit int64, memoryMB int) (result, error) {
	if e.CLI == cliHermes {
		return s.runner.call(ctx, "POST", "", &runRequest{Role: role, ID: id, Prompt: prompt, Models: models, TokenLimit: tokenLimit})
	}
	return s.agentRuntime.startAgentRun(ctx, agentRunRequest{ID: id, Role: role, CLI: e.CLI, Model: e.Model, Prompt: prompt,
		TokenLimit: tokenLimit, TimeoutSeconds: s.cfg.RunTimeoutSeconds, MemoryMB: memoryMB})
}

// stillUsable checks the choice again before the run is sent: it may have waited for room while its CLI ran out
// of quota or lost its login.
func (s *Service) stillUsable(x *execution) bool {
	return x.Work == nil || s.unusableLocked(*x.Work.Agent) == ""
}

// waitForRoom keeps a run the server had no room for in the queue. It is not a failure, and not a reason to
// change the agent.
func (s *Service) waitForRoom(run *board.Run) error {
	s.yieldHousekeeperLocked()
	if run.QueueNote == queuedNoRoom {
		return nil
	}
	run.QueueNote = queuedNoRoom
	s.tracePhase(run.ID, "info", "Sem espaço no servidor agora: na fila")
	return s.save()
}

// requeue takes back a run that never started: the work returns to the queue as it was, and nothing is counted.
func (s *Service) requeue(c card, r *record, delay time.Duration) error {
	x := r.Active
	w := *x.Work
	// The change was counted when the run was created and did not happen.
	if w.From != nil && w.Agent != nil && *w.From != *w.Agent && r.AgentChanges[w.Stage] > 0 {
		r.AgentChanges[w.Stage]--
	}
	if w.From == nil && w.Agent != nil {
		w.Retry = false
	}
	w.NotBefore = utcNow().Add(delay)
	if delay > 0 {
		w.Waiting, w.WaitingSince = waitingForRoom, utcNow()
	}
	r.enqueue(w)
	// The correction and the refunded revision round were taken by a run that did not happen.
	keepCheckout := false
	if fc := x.Correction; fc != nil {
		if fc.CheckoutID != "" {
			fc.CheckoutID, keepCheckout = x.ID, true
		}
		r.FormatCorrection = fc
	}
	if x.Refunded {
		r.Revision, r.RevisionRefunded = r.Revision-1, true
	}
	run := r.Runs[len(r.Runs)-1]
	day := run.StartedAt.Format(time.DateOnly)
	if b, ok := s.state.data.Days[day]; ok {
		b.Runs, b.Tokens = b.Runs-1, b.Tokens-s.reserveOf(x)
		s.state.data.Days[day] = b
	}
	r.Runs = r.Runs[:len(r.Runs)-1]
	r.Active = nil
	r.task().releaseInstructions(x.ID)
	slog.Info("run returned to the queue", "repo", c.repo, "issue", c.issue.Number, "run_id", x.ID, "role", x.Role)
	if err := s.save(); err != nil {
		return err
	}
	if !keepCheckout {
		s.removeCheckoutDirs(c, x.ID)
	}
	if path, err := s.traceFilePath(x.ID); err == nil {
		if err := fsx.RemoveTree(path); err != nil {
			slog.Warn("could not remove the history of a run that did not start", "run_id", x.ID, "error", err)
		}
	}
	return nil
}

// acceptResult says whether a receipt names the agent that was asked for.
func acceptResult(x *execution, v result) bool {
	if x.Work == nil {
		return validProvider(x.Role, v.Provider, v.Model)
	}
	e := x.Work.Agent
	if v.Model != "" && !publishedModel.MatchString(v.Model) {
		return false
	}
	if v.CLI != "" && v.CLI != e.CLI {
		return false
	}
	// A CLI may leave the provider out. One that names another company than the choice is not what was asked.
	return v.Provider == "" || sharesVendor(vendors(v.Provider, ""), vendors(e.Provider, e.Model))
}

// resultProvider is who answered: what the receipt says, or the choice when the CLI does not say.
func resultProvider(x *execution) string {
	if x.Result.Provider == "" && x.Work != nil {
		return x.Work.Agent.Provider
	}
	return x.Result.Provider
}

func sentPhase(x *execution) string {
	if x.Work == nil {
		return "Enviado ao Hermes"
	}
	return "Enviado a " + x.Work.Agent.label()
}

func receivedPhase(x *execution) string {
	if x.Work == nil {
		return "Resposta recebida do Hermes"
	}
	return "Resposta recebida de " + x.Work.Agent.label()
}

// agentRunFailure reads the receipt of a run that did not deliver.
func (s *Service) agentRunFailure(x *execution) (agentFailure, bool) {
	v, e := x.Result, *x.Work.Agent
	switch {
	case v.StopReason == "token_limit":
		// The same work would spend the same again, with this agent or another: the owner decides.
		reason := tokenLimitReason(x.Work.TokenLimit)
		if x.Work.TaskCapped {
			reason = s.taskTokensReason()
		}
		if x.Work.PartCapped {
			reason = reasonPartTokens
		}
		return agentFailure{Class: failOwner, State: "failed", Reason: reason, Why: "it reached the token limit"}, true
	case v.StopReason == "out_of_memory":
		return agentFailure{Class: failInfra, State: "failed", Reason: reasonMemory, Why: "its sandbox ran out of memory"}, true
	case v.State == "stopped":
		return agentFailure{Class: failInterrupted, State: "stopped", Reason: reasonStopped, Why: whyInterrupted}, true
	// A CLI may not report usage; the run then counts as the token reserve.
	case v.State != "succeeded" || (!v.UsageKnown && e.CLI == cliHermes):
		return classifyFailure(e, v), true
	}
	return agentFailure{}, false
}
