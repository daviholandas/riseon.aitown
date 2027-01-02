package dispatch

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// What a message does to the item: pause the run that is working, send a delivered change back to the Engineer,
// or send the item back to refinement. None of them is a failure, approves anything or restarts a counter.

const (
	returnAdjust = "adjust"
	returnScope  = "scope"

	refusedAfterMerge   = "O PR desta tarefa já foi mesclado. Crie um item novo para mudar algo."
	refusedNotDelivered = "O ajuste vale depois da entrega. Enquanto o agente trabalha, use orientar ou pausar."

	// scopeReplanNote is the reason the Lead reads when it plans again because the owner changed the scope.
	scopeReplanNote = "The owner changed the scope of this task. Write a revised specification that includes the change given in the instructions at the end of this prompt and keeps what still holds, or ask in readiness.questions what you cannot decide."
)

// pauseLocked asks the run to stop so that the next one starts with the instruction. The caller saves.
func (s *Service) pauseLocked(x *execution, by string) {
	x.Stopped, x.Pause = true, by
	s.tracePhase(x.ID, "info", "Pausa pedida para incluir uma instrução")
}

// pausedRun reports a run stopped by a pause, with nothing else that stops it.
func pausedRun(c card, r *record) bool {
	x := r.Active
	return x.Pause != "" && x.Work != nil && r.HaltReason == "" && c.issue.State == "open" && c.valid && !c.item.Blocked
}

// pauseRun ends a paused run once it stopped. The work of an Engineer is saved first, and the same agent goes on.
func (s *Service) pauseRun(ctx context.Context, c card, r *record) error {
	x := r.Active
	x.Stopped = false
	if x.Role == "reviewer" {
		r.Runs[len(r.Runs)-1].WorkNote = "Revisão interrompida por um pedido de mudança."
		return s.finishRun(ctx, c, r, "stopped", "", false, false)
	}
	who := "the owner"
	if x.Pause == fromLead {
		who = "the Lead"
	}
	return s.failRun(ctx, c, r, agentFailure{Class: failPaused, State: "stopped", Why: who + " paused it to give an instruction"})
}

// adjustLocked checks a request to change a delivered task. A tick moves it, and retries until GitHub took it.
func (s *Service) adjustLocked(ctx context.Context, c card, r *record, from, to string) error {
	switch {
	case from != fromOwner:
		return refuse(http.StatusForbidden, "Só o dono pede ajuste depois da entrega.")
	case to != toEngineer:
		return refuse(http.StatusBadRequest, "O ajuste vai para o Engenheiro.")
	case c.item.Blocked || r.BlockPending:
		return refuse(http.StatusConflict, "O item está bloqueado. Resolva o bloqueio antes de pedir o ajuste.")
	case r.returnKind() == returnScope:
		return refuse(http.StatusConflict, "O item está voltando para o Refinamento.")
	case r.isReturning():
		return refuse(http.StatusConflict, "Já há uma devolução em andamento.")
	case r.Pull == 0 || (c.item.Stage != "review" && c.item.Stage != "pull-request" && c.item.Stage != "staging"):
		return refuse(http.StatusConflict, refusedNotDelivered)
	}
	unread := refuse(http.StatusBadGateway, "Não foi possível verificar o PR no GitHub.")
	base, err := s.g.defaultBranch(ctx, c.repo)
	if err != nil {
		return unread
	}
	p, err := s.findPull(ctx, c.repo, branch(c.issue.Number), base, r)
	switch {
	case err != nil && !errors.Is(err, errUnsafePull):
		return unread
	case p == nil || p.Number != r.Pull:
		return refuse(http.StatusConflict, "O PR desta tarefa não foi encontrado.")
	case p.MergedAt != nil:
		return refuse(http.StatusConflict, refusedAfterMerge)
	case p.State != "open":
		return refuse(http.StatusConflict, "O PR desta tarefa foi fechado.")
	}
	r.Return = returnAdjust
	r.ReturnIntent = &returnIntent{
		Kind:     returnKindAdjust,
		From:     c.item.Stage,
		To:       "in-progress",
		KeepCode: true,
		Actor:    from,
		Source:   sourceDashboard,
		At:       utcNow(),
	}
	// The review would be of a head that is about to change.
	if x := r.Active; x != nil && x.Role == "reviewer" && x.Work != nil && !x.Stopped {
		s.pauseLocked(x, from)
	}
	return nil
}

// changeScopeLocked stops what works on the old scope. A tick sends the item back to refinement afterwards.
func (s *Service) changeScopeLocked(c card, r *record) error {
	switch {
	case c.item.Blocked || r.BlockPending:
		return refuse(http.StatusConflict, "O item está bloqueado. Resolva o bloqueio antes de mudar o escopo.")
	case r.isReturning() && r.returnKind() == returnKindOwner:
		return refuse(http.StatusConflict, "Já há uma devolução em andamento.")
	case c.item.Stage == "backlog":
		return refuse(http.StatusConflict, "O item ainda está no Backlog. Mude o texto dele direto.")
	}
	r.Return = returnScope
	r.ReturnIntent = &returnIntent{
		Kind:     returnKindScope,
		From:     c.item.Stage,
		To:       "refining",
		KeepCode: true,
		Actor:    actorOwner,
		Source:   sourceDashboard,
		At:       utcNow(),
	}
	x := r.Active
	if x == nil || x.Work == nil || x.Stopped {
		return nil
	}
	if target, _ := messageTarget(r, x.Role); target != nil || x.Role == "reviewer" {
		s.pauseLocked(x, fromOwner)
	}
	return nil
}

// returnItem moves an item a message sent back, once no run is left on it.
func (s *Service) returnItem(ctx context.Context, c card, r *record, p *pull) error {
	delivered := c.item.Stage == "review" || c.item.Stage == "pull-request" || c.item.Stage == "staging"
	switch {
	case r.Return == returnAdjust && delivered:
		s.discardCorrection(c, r)
		if err := s.ensureDraft(ctx, c.repo, p, r); err != nil {
			return err
		}
		if err := s.labels(ctx, c, "in-progress", nil, nil); err != nil {
			return err
		}
	case r.Return == returnScope:
		s.discardCorrection(c, r)
		r.ReadyDigest, r.ReadyAt, r.TelegramReady = "", time.Time{}, ""
		r.LeadDone, r.ReplanNote, r.Question = false, scopeReplanNote, ""
		if !needsApproval(c) {
			ensureReadiness(r).AutoReady = true
		}
		// Work saved by the paused run is the head of the branch from now on.
		if r.Head != "" && r.UnpublishedHead != "" && p != nil && p.Head.SHA == r.UnpublishedHead {
			r.Head, r.UnpublishedHead = r.UnpublishedHead, ""
			r.clearReviews()
			r.PullChecks = "pending"
		}
		if err := s.save(); err != nil {
			return err
		}
		if c.item.Stage != "backlog" && c.item.Stage != "refining" {
			if err := s.ensureDraft(ctx, c.repo, p, r); err != nil {
				return err
			}
			if err := s.labels(ctx, c, "refining", nil, nil); err != nil {
				return err
			}
			// The rest of this tick still has the old stage of the item.
			s.bumpItemEpochLocked(key(c.repo, c.issue.Number))
		}
	}
	r.Return, r.ReturnIntent = "", nil
	s.phaseWake = true
	return s.save()
}

// planNote is why the Lead plans again, as its prompt says it.
func (r *record) planNote() string {
	switch {
	case r.ReplanNote == "" || r.ReplanNote == scopeReplanNote || r.ReplanNote == returnReplanNote || r.ReplanNote == editReplanNote || isDivisionReplan(r.ReplanNote):
		return r.ReplanNote
	}
	return replanPrompt + r.ReplanNote
}
