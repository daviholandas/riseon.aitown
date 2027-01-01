package dispatch

import (
	"context"
	"slices"
	"strings"
	"time"
)

// What a failed run means for its agent (the "When to change" table).
const (
	// failHold: quota, login or provider. Change at once and keep the agent out for a while.
	failHold = "hold"
	// failAgent: it hung, looped or did not deliver. One more try, then change.
	failAgent = "agent"
	// failInfra and failInterrupted: the factory failed. Another agent would not solve it.
	failInfra       = "infra"
	failInterrupted = "interrupted"
	// failOwner: only the owner can go on.
	failOwner = "owner"
	// failPaused is no failure: the run was paused to take an instruction, and the same agent goes on.
	failPaused = "paused"
)

type agentFailure struct {
	Class string
	// Hold and RetryAt are set for failHold.
	Hold    string `json:",omitempty"`
	RetryAt int64  `json:",omitempty"`
	// State and Reason are what the run ends with, FailureKind the recorded cause.
	State       string
	Reason      string
	FailureKind string `json:",omitempty"`
	// Why says the same to the next agent.
	Why string
	// Block is a second cause that stops the item, found while saving the work.
	Block string `json:",omitempty"`
	// Correction asks the same agent to repeat only its answer. It needs the work to be on the branch.
	Correction *formatCorrection `json:",omitempty"`
}

const (
	whyQuota       = "it ran out of quota"
	whyLogin       = "its login was refused"
	whyProvider    = "its provider failed"
	whyAgent       = "it stalled, looped or ended without a usable result"
	whyInfra       = "the factory's infrastructure failed"
	whyInterrupted = "the run was interrupted"
	whyOwner       = "the factory needed the owner"
)

func holdFailure(e AgentEntry, kind, failureKind string, retryAt int64) agentFailure {
	f := agentFailure{Class: failHold, State: "failed", Hold: kind, RetryAt: retryAt, FailureKind: failureKind}
	switch kind {
	case holdQuota:
		f.Why, f.Reason = whyQuota, e.label()+" atingiu a cota ou o limite de uso."
		if reset := time.Unix(retryAt, 0).UTC(); retryAt > 0 && reset.After(utcNow()) {
			f.Reason += " A cota volta em " + reset.Format("02/01 às 15:04 UTC") + "."
		}
	case holdLogin:
		f.Why, f.Reason = whyLogin, e.label()+" precisa de um login válido. Renove o login na tela Agentes."
	default:
		f.Why, f.Reason = whyProvider, e.label()+": o provedor está fora do ar ou recusou o modelo."
	}
	return f
}

func deliveryFailure(e AgentEntry, what string) agentFailure {
	return agentFailure{Class: failAgent, State: "failed", FailureKind: "agent", Why: whyAgent, Reason: e.label() + " " + what + "."}
}

// classifyFailure reads the cause from the receipt only, never from what the agent wrote.
func classifyFailure(e AgentEntry, v result) agentFailure {
	infra := agentFailure{Class: failInfra, State: "failed", Reason: reasonFactory, Why: whyInfra}
	interrupted := agentFailure{Class: failInterrupted, State: "failed", Reason: reasonInterrupted, Why: whyInterrupted}
	if e.CLI == cliHermes {
		// The old runner says it with the launcher's exit code.
		switch {
		case v.Exit == 2 && v.FailureKind == "quota":
			return holdFailure(e, holdQuota, "quota", v.RetryAt)
		case v.Exit == 2 && v.FailureKind == "login":
			return holdFailure(e, holdLogin, "login", 0)
		case v.Exit == 2 && v.FailureKind == "unavailable":
			return holdFailure(e, holdProvider, "unavailable", 0)
		case v.Exit == 2 && v.FailureKind == "unknown_model":
			return holdFailure(e, holdUnknownModel, "unknown_model", 0)
		case v.Exit == 3:
			return agentFailure{Class: failOwner, State: "failed", Reason: reasonInput, Why: whyOwner}
		case v.Exit == 4:
			return infra
		case v.Exit == 130:
			return interrupted
		}
		return deliveryFailure(e, "não concluiu a execução")
	}
	switch v.FailureKind {
	case "quota":
		return holdFailure(e, holdQuota, "quota", v.RetryAt)
	case "login":
		return holdFailure(e, holdLogin, "login", 0)
	case "provider":
		return holdFailure(e, holdProvider, "provider", 0)
	case "infra":
		return infra
	case "cancelled":
		return interrupted
	}
	what := map[string]string{"silent": "ficou sem dar sinal", "loop": "repetiu os mesmos passos",
		"no_delivery": "terminou sem entregar", "timeout": "passou do tempo limite"}[v.StopReason]
	if what == "" {
		what = "não concluiu a execução"
	}
	return deliveryFailure(e, what)
}

// failRun ends a run of the agent runtime that did not deliver. The work of an Engineer is saved first, for every
// kind of failure.
func (s *Service) failRun(ctx context.Context, c card, r *record, f agentFailure) error {
	x := r.Active
	x.Failure = &f
	// The checkout of a conflict holds the markers: it is not work to save.
	if x.Role == "engineer" && x.Parent != "" && x.Join == nil {
		x.Phase = "salvage"
		if err := s.save(); err != nil {
			return err
		}
		s.phaseWake = true
		return nil
	}
	return s.settleFailure(ctx, c, r)
}

// settleFailure records what happens next and ends the run.
func (s *Service) settleFailure(ctx context.Context, c card, r *record) error {
	x := r.Active
	f, w := *x.Failure, *x.Work
	run := &r.Runs[len(r.Runs)-1]
	sameAsBefore := w.From != nil && *w.From == *w.Agent
	next := agentWork{Role: w.Role, Stage: w.Stage, From: w.Agent, FromRun: x.ID, Why: f.Why, Reason: f.Reason,
		Saved: w.Saved, Failed: slices.Clone(w.Failed)}
	block := false
	switch f.Class {
	case failHold:
		s.holdLocked(*w.Agent, f.Hold, f.RetryAt)
		run.NextStep = "change"
	case failAgent:
		tries := 1
		if sameAsBefore {
			tries = w.Tries + 1
		}
		if tries < 2 {
			next.Retry, next.Tries, run.NextStep = true, tries, "retry"
		} else {
			next.Failed, run.NextStep = append(next.Failed, *w.Agent), "change"
		}
	case failPaused:
		next.Retry = true
		if sameAsBefore {
			next.Tries = w.Tries
		}
		run.WorkNote = strings.TrimSpace("Pausada para receber uma instrução. " + run.WorkNote)
	default:
		next.Retry, next.Keep, block = true, f.Class != failOwner, true
		if sameAsBefore {
			next.Tries = w.Tries
		}
	}
	reason := f.Reason
	if f.Block != "" {
		reason, block = f.Block, true
	}
	run.FailureKind = f.FailureKind
	if f.Class == failHold && f.Hold == holdQuota && f.RetryAt > 0 {
		if reset := time.Unix(f.RetryAt, 0).UTC(); reset.After(utcNow()) {
			run.RetryAt = &reset
		}
	}
	if f.Correction != nil {
		r.FormatCorrection = f.Correction
	}
	// The owner's answer to a question is part of the work: it follows it to the run that continues.
	if n := len(r.Runs); x.Role == "engineer" && n >= 2 && r.OwnerAnswerRun == r.Runs[n-2].ID {
		r.OwnerAnswerRun = x.ID
	}
	r.enqueue(next)
	return s.finishRun(ctx, c, r, f.State, reason, block, false)
}
