package dispatch

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
	"github.com/daviholandas/riseon.aitown/internal/store"
)

const (
	closeOutcomeCompleted  = "completed"
	closeOutcomeCancelled  = "cancelled"
	reasonEndedByOwner     = "A tarefa foi encerrada pelo dono."
	reasonStopNotConfirmed = "A execução ainda não confirmou a parada. O item não foi encerrado."
)

type closeRequest struct {
	Outcome        string `json:"outcome"`
	ClosePR        bool   `json:"close_pr"`
	WithoutStaging bool   `json:"without_staging"`
}

// closeItem handles POST /api/v1/items/{owner}/{repo}/{number}/close.
// It journals the closing intention before stopping any active run or mutating
// GitHub, confirms the run is stopped outside s.mu, never merges/publishes/deletes
// branches, preserves sensitive labels, and closes an open PR only when asked.
func (s *Service) closeItem(w http.ResponseWriter, r *http.Request) {
	var req closeRequest
	if !readJSON(w, r, &req) {
		return
	}
	outcome := strings.TrimSpace(strings.ToLower(req.Outcome))
	if outcome != closeOutcomeCompleted && outcome != closeOutcomeCancelled {
		fail(w, 400, "Escolha concluída ou cancelada para encerrar a tarefa.")
		return
	}
	if req.WithoutStaging && outcome != closeOutcomeCompleted {
		fail(w, 400, "Concluir sem homologação só pode encerrar como concluída.")
		return
	}

	repo, n, ok := s.reference(w, r)
	if !ok {
		return
	}

	s.mu.Lock()
	if s.fatal != nil {
		s.mu.Unlock()
		fail(w, 503, "Despachante indisponível.")
		return
	}
	c, err := s.readCard(r.Context(), repo, n)
	if err != nil {
		s.mu.Unlock()
		if err == statusError(http.StatusNotFound) {
			fail(w, 404, "Issue não encontrada.")
		} else {
			fail(w, 502, "Não foi possível ler a issue no GitHub.")
		}
		return
	}
	rec := s.record(repo, n)
	if c.issue.State == "closed" && rec.Closing == nil {
		item, _ := s.entry(c)
		s.mu.Unlock()
		reply(w, 409, map[string]any{"error": "Esta tarefa já está encerrada.", "item": item})
		return
	}

	if req.WithoutStaging {
		proj := s.projects[repo]
		if proj.DeployActor != "" {
			item, _ := s.entry(c)
			s.mu.Unlock()
			reply(w, 409, map[string]any{"error": "Este projeto possui ambiente de homologação configurado.", "item": item})
			return
		}
		merged := rec.PullMerged
		if !merged && (rec.Head != "" || rec.Pull != 0 || c.item.Stage == "staging") {
			if base, berr := s.g.defaultBranch(r.Context(), repo); berr == nil {
				if p, perr := s.findPull(r.Context(), repo, branch(n), base, rec); perr == nil && p != nil && p.MergedAt != nil {
					merged = true
					if !rec.PullMerged {
						s.tellLocked(r.Context(), store.Event{Task: key(repo, n), Kind: "pull_merged", Detail: eventDetail(map[string]int{"pull": p.Number})})
					}
					rec.PullMerged = true
				}
			}
		}
		if !merged {
			item, _ := s.entry(c)
			s.mu.Unlock()
			reply(w, 409, map[string]any{"error": "Concluir sem homologação exige um PR já mesclado.", "item": item})
			return
		}
	}

	// Journal the owner's closing intent before stopping the run or writing to GitHub.
	if rec.Closing == nil {
		rec.Closing = &itemClosing{
			Outcome:        outcome,
			WithoutStaging: req.WithoutStaging,
			ClosePR:        req.ClosePR,
			RequestedAt:    utcNow(),
			StopConfirmed:  !rec.busy(),
		}
	} else {
		rec.Closing.Outcome = outcome
		rec.Closing.WithoutStaging = req.WithoutStaging
		rec.Closing.ClosePR = req.ClosePR
		rec.Closing.Error = ""
		if !rec.busy() {
			rec.Closing.StopConfirmed = true
		}
	}
	activeID := ""
	needRunnerStop := false
	if rec.Active != nil {
		activeID = rec.Active.ID
		rec.Active.Stopped = true
		rec.HaltReason = reasonEndedByOwner
		rec.HaltWithoutBlock = true
		needRunnerStop = rec.Active.Phase == "running" || rec.Active.Phase == "submit"
		s.tracePhase(activeID, "info", "Parada solicitada para encerrar a tarefa")
		slog.Info("run stop requested for close", "repo", repo, "issue", n, "run_id", activeID, "role", rec.Active.Role, "outcome", outcome)
	}
	if s.save() != nil {
		s.mu.Unlock()
		fail(w, 503, "Não foi possível registrar o encerramento.")
		return
	}
	s.bumpItemEpochLocked(key(repo, n))
	item := s.publishItem(c)
	s.mu.Unlock()

	if activeID != "" {
		var receipt result
		var stopErr error
		if needRunnerStop {
			// Call runner DELETE outside s.mu so stop grace does not stall dashboard traffic.
			receipt, stopErr = s.runnerFor(activeID).call(r.Context(), "DELETE", activeID, nil)
		}
		s.mu.Lock()
		if s.fatal != nil {
			s.mu.Unlock()
			fail(w, 503, "Não foi possível persistir o encerramento.")
			return
		}
		rec = s.record(repo, n)
		if rec.Closing == nil {
			item, _ := s.entry(c)
			s.mu.Unlock()
			reply(w, 200, item)
			return
		}
		if rec.Active != nil && rec.Active.ID == activeID {
			if needRunnerStop && ((stopErr != nil && !errors.Is(stopErr, errRunnerMissing)) || receipt.State == "queued" || receipt.State == "running") {
				rec.Closing.StopConfirmed = false
				rec.Closing.Error = reasonStopNotConfirmed
				_ = s.save()
				s.bumpItemEpochLocked(key(repo, n))
				item = s.publishItem(c)
				s.mu.Unlock()
				s.signalWake()
				reply(w, 409, map[string]any{"error": reasonStopNotConfirmed, "item": item})
				return
			}
			if rec.Active.Phase == "publish" {
				if err := s.reconcilePublishBeforeCloseLocked(r.Context(), c, rec); err != nil {
					rec.Closing.Error = "Não foi possível confirmar o que já foi publicado no GitHub. A tentativa continuará automaticamente."
					_ = s.save()
					s.bumpItemEpochLocked(key(repo, n))
					item = s.publishItem(c)
					s.mu.Unlock()
					s.signalWake()
					reply(w, 502, map[string]any{"error": rec.Closing.Error, "item": item})
					return
				}
			}
			if err := s.finalizeClosedStopLocked(r.Context(), c, rec, receipt, stopErr, needRunnerStop); err != nil {
				s.mu.Unlock()
				fail(w, 503, "Não foi possível concluir a parada da execução.")
				return
			}
		}
		rec.Closing.StopConfirmed = true
		rec.Closing.Error = ""
		if s.save() != nil {
			s.mu.Unlock()
			fail(w, 503, "Não foi possível persistir o encerramento.")
			return
		}
		s.mu.Unlock()
	}

	s.mu.Lock()
	if s.fatal != nil {
		s.mu.Unlock()
		fail(w, 503, "Despachante indisponível.")
		return
	}
	rec = s.record(repo, n)
	if rec.Closing == nil {
		item = s.refreshItem(r.Context(), repo, n, c)
		s.mu.Unlock()
		reply(w, 200, item)
		return
	}
	// Re-read the card from GitHub after waiting for the runner stop so labels,
	// state, PR, and without_staging checks reflect the latest state.
	fresh, readErr := s.readCard(r.Context(), repo, n)
	if readErr != nil {
		rec.Closing.Error = "Não foi possível reler a issue no GitHub antes de encerrar. A tentativa continuará automaticamente."
		_ = s.save()
		s.bumpItemEpochLocked(key(repo, n))
		item = s.publishItem(c)
		s.mu.Unlock()
		s.signalWake()
		reply(w, 502, map[string]any{"error": rec.Closing.Error, "item": item})
		return
	}
	c = fresh
	if stopped, err := s.closeUnitsLocked(r.Context(), c, rec); err != nil || !stopped {
		rec.Closing.StopConfirmed, rec.Closing.Error = false, reasonStopNotConfirmed
		_ = s.save()
		s.bumpItemEpochLocked(key(repo, n))
		item = s.publishItem(c)
		s.mu.Unlock()
		s.signalWake()
		reply(w, 409, map[string]any{"error": reasonStopNotConfirmed, "item": item})
		return
	}
	if rec.Closing.WithoutStaging {
		proj := s.projects[repo]
		if proj.DeployActor != "" {
			rec.Closing = nil
			_ = s.save()
			s.bumpItemEpochLocked(key(repo, n))
			item = s.publishItem(c)
			s.mu.Unlock()
			reply(w, 409, map[string]any{"error": "Este projeto agora possui ambiente de homologação configurado.", "item": item})
			return
		}
		merged := rec.PullMerged
		if !merged && (rec.Head != "" || rec.Pull != 0 || c.item.Stage == "staging") {
			if base, berr := s.g.defaultBranch(r.Context(), repo); berr == nil {
				if p, perr := s.findPull(r.Context(), repo, branch(n), base, rec); perr == nil && p != nil && p.MergedAt != nil {
					merged = true
					if !rec.PullMerged {
						s.tellLocked(r.Context(), store.Event{Task: key(repo, n), Kind: "pull_merged", Detail: eventDetail(map[string]int{"pull": p.Number})})
					}
					rec.PullMerged = true
				}
			}
		}
		if !merged {
			rec.Closing = nil
			_ = s.save()
			s.bumpItemEpochLocked(key(repo, n))
			item = s.publishItem(c)
			s.mu.Unlock()
			reply(w, 409, map[string]any{"error": "Concluir sem homologação exige um PR já mesclado.", "item": item})
			return
		}
	}
	if err := s.finishCloseLocked(r.Context(), c, rec); err != nil {
		rec.Closing.Error = "Não foi possível concluir o encerramento no GitHub. A tentativa continuará automaticamente."
		_ = s.save()
		s.bumpItemEpochLocked(key(repo, n))
		item = s.publishItem(c)
		s.mu.Unlock()
		s.signalWake()
		reply(w, 502, map[string]any{"error": err.Error(), "item": item})
		return
	}
	c.issue.State = "closed"
	if rec.Closed != nil && rec.Closed.Outcome == closeOutcomeCompleted {
		c.item.Stage = "done"
		c.issue.StateReason = "completed"
	} else {
		c.issue.StateReason = "not_planned"
	}
	c.item.Blocked = false
	c.issue.Labels = slices.DeleteFunc(c.issue.Labels, func(l label) bool { return l.Name == "blocked" })
	s.bumpItemEpochLocked(key(repo, n))
	item = s.refreshItem(r.Context(), repo, n, c)
	s.mu.Unlock()
	s.signalWake()
	reply(w, 200, item)
}

func (s *Service) reconcilePublishBeforeCloseLocked(ctx context.Context, c card, r *record) error {
	x := r.Active
	if x == nil || x.Phase != "publish" || x.Role != "engineer" || x.Commit == "" {
		return nil
	}
	base, err := s.g.defaultBranch(ctx, c.repo)
	if err != nil {
		return err
	}
	p, err := s.findPull(ctx, c.repo, branch(c.issue.Number), base, r)
	if err != nil && !errors.Is(err, errUnsafePull) {
		return err
	}
	if p != nil && (p.Head.SHA == x.Commit || p.Head.SHA == r.Head || p.Head.SHA == r.UnpublishedHead) {
		if r.Pull != p.Number {
			s.tellLocked(ctx, store.Event{Task: key(c.repo, c.issue.Number), Kind: "pull_opened", Detail: eventDetail(map[string]int{"pull": p.Number})})
		}
		r.Pull = p.Number
		r.PullOpenedAt = p.Created.UTC()
		r.Head = p.Head.SHA
		if r.UnpublishedHead == r.Head {
			r.UnpublishedHead = ""
		}
		if p.MergedAt != nil {
			if !r.PullMerged {
				s.tellLocked(ctx, store.Event{Task: key(c.repo, c.issue.Number), Kind: "pull_merged", Detail: eventDetail(map[string]int{"pull": p.Number})})
			}
			r.PullMerged = true
		}
		return s.save()
	}
	token, err := s.g.token(ctx, c.repo)
	if err != nil {
		return err
	}
	ck := s.checkout(c, x.ID)
	remote, err := ck.remote(ctx, token, branch(c.issue.Number))
	if err != nil {
		return err
	}
	if remote == x.Commit {
		r.UnpublishedHead = x.Commit
		return s.save()
	}
	return nil
}

func (s *Service) finalizeClosedStopLocked(ctx context.Context, c card, r *record, receipt result, receiptErr error, hadReceipt bool) error {
	x := r.Active
	if x == nil {
		return nil
	}
	run := &r.Runs[len(r.Runs)-1]
	if hadReceipt && receiptErr == nil {
		x.Result = receipt
		s.accountReserve(run, receipt, s.reserveOf(x))
	}
	reason := reasonEndedByOwner
	run.Error = &reason
	return s.finish(ctx, c, r, "stopped", "")
}

// processClosingLocked drives an in-progress owner close on Tick, ensuring
// full durability across dispatcher restarts.
func (s *Service) processClosingLocked(ctx context.Context, c *card, r *record) error {
	if r == nil || r.Closing == nil {
		return nil
	}
	if r.Active != nil {
		x := r.Active
		needRunnerStop := x.Phase == "running" || x.Phase == "submit"
		if !x.Stopped || r.HaltReason != reasonEndedByOwner || !r.HaltWithoutBlock {
			x.Stopped = true
			r.HaltReason = reasonEndedByOwner
			r.HaltWithoutBlock = true
			if err := s.save(); err != nil {
				return err
			}
		}
		var receipt result
		var err error
		if needRunnerStop {
			receipt, err = s.runnerFor(x.ID).call(ctx, "DELETE", x.ID, nil)
			if (err != nil && !errors.Is(err, errRunnerMissing)) || receipt.State == "queued" || receipt.State == "running" {
				if r.Closing.Error != reasonStopNotConfirmed || r.Closing.StopConfirmed {
					r.Closing.StopConfirmed = false
					r.Closing.Error = reasonStopNotConfirmed
					_ = s.save()
				}
				return nil
			}
		}
		if x.Phase == "publish" {
			if err := s.reconcilePublishBeforeCloseLocked(ctx, *c, r); err != nil {
				return err
			}
		}
		if err := s.finalizeClosedStopLocked(ctx, *c, r, receipt, err, needRunnerStop); err != nil {
			return err
		}
	}
	if stopped, err := s.closeUnitsLocked(ctx, *c, r); err != nil || !stopped {
		if r.Closing.Error != reasonStopNotConfirmed || r.Closing.StopConfirmed {
			r.Closing.StopConfirmed, r.Closing.Error = false, reasonStopNotConfirmed
			_ = s.save()
		}
		return err
	}
	r.Closing.StopConfirmed = true
	r.Closing.Error = ""
	if err := s.save(); err != nil {
		return err
	}
	return s.finishCloseLocked(ctx, *c, r)
}

func (s *Service) finishCloseLocked(ctx context.Context, c card, r *record) error {
	cl := r.Closing
	if cl == nil {
		return nil
	}
	if r.busy() {
		return errors.New(reasonStopNotConfirmed)
	}
	// Close an open unmerged pull request only when the owner explicitly ticked it.
	// Never merge, publish or delete the branch.
	if cl.ClosePR && !cl.PRClosed && (r.Pull != 0 || r.Head != "" || r.UnpublishedHead != "") {
		base, err := s.g.defaultBranch(ctx, c.repo)
		if err != nil {
			return errors.New("não foi possível consultar a branch padrão no GitHub")
		}
		p, err := s.findPull(ctx, c.repo, branch(c.issue.Number), base, r)
		if err != nil && !errors.Is(err, errUnsafePull) {
			return errors.New("não foi possível consultar o PR no GitHub")
		}
		if p != nil && p.State == "open" && p.MergedAt == nil {
			if err := s.g.call(ctx, c.repo, "PATCH", pullPath(p.Number), map[string]string{"state": "closed"}, nil); err != nil {
				return errors.New("o GitHub não confirmou o fechamento do PR")
			}
			cl.PRClosed = true
			if err := s.save(); err != nil {
				return err
			}
		} else if p != nil && p.State == "closed" && p.MergedAt == nil {
			cl.PRClosed = true
			if err := s.save(); err != nil {
				return err
			}
		}
	}

	s.discardCorrection(c, r)

	// Keep GitHub labels matching the closure outcome. Never remove "sensitive".
	var remove []string
	if slices.ContainsFunc(c.issue.Labels, func(l label) bool { return l.Name == "blocked" }) {
		remove = append(remove, "blocked")
	}
	toStage := ""
	if cl.Outcome == closeOutcomeCompleted && c.item.Stage != "done" {
		toStage = "done"
	}
	if toStage != "" || len(remove) > 0 {
		if err := s.labels(ctx, c, toStage, nil, remove); err != nil {
			return errors.New("o GitHub não confirmou a atualização das labels")
		}
	}

	stateReason := "not_planned"
	if cl.Outcome == closeOutcomeCompleted {
		stateReason = "completed"
	}
	if c.issue.State != "closed" || (c.issue.StateReason != "" && c.issue.StateReason != stateReason) {
		if err := s.g.call(ctx, c.repo, "PATCH", issuePath(c.issue.Number), map[string]string{
			"state":        "closed",
			"state_reason": stateReason,
		}, nil); err != nil {
			return errors.New("o GitHub não confirmou o encerramento da issue")
		}
	}

	now := utcNow()
	r.Closed = &itemClosure{
		Outcome:        cl.Outcome,
		WithoutStaging: cl.WithoutStaging,
		PRClosed:       cl.PRClosed,
		At:             now,
		ByOwner:        true,
	}
	r.Closing = nil
	r.BlockPending = false
	r.BlockedReason = ""
	r.Waiting = time.Time{}
	r.HaltReason = ""
	r.HaltWithoutBlock = false
	slog.Info("item closed by owner", "repo", c.repo, "issue", c.issue.Number, "outcome", r.Closed.Outcome, "without_staging", r.Closed.WithoutStaging, "pr_closed", r.Closed.PRClosed)
	s.tellLocked(ctx, store.Event{
		Task:   key(c.repo, c.issue.Number),
		Kind:   "closed",
		Detail: eventDetail(map[string]string{"outcome": r.Closed.Outcome}),
	})
	if err := s.save(); err != nil {
		return err
	}
	s.phaseWake = true
	return nil
}

func (s *Service) closedBranchURL(repo string, n int, r *record) string {
	if r == nil || (r.Head == "" && r.UnpublishedHead == "") || r.PullMerged {
		return ""
	}
	return "https://github.com/" + repo + "/tree/" + branch(n)
}

func (s *Service) computeWorkStatus(c card, r *record, i board.Item) *board.WorkStatus {
	if i.Closing != nil && !i.Closing.StopConfirmed {
		return &board.WorkStatus{
			State:    "waiting",
			WaitKind: "stop",
			Label:    "Confirmando parada da execução",
			Since:    i.Closing.RequestedAt,
		}
	}
	if i.Returning != nil {
		label := "Confirmando devolução da task"
		if i.Returning.Error != "" {
			label = i.Returning.Error
		}
		return &board.WorkStatus{
			State:    "waiting",
			WaitKind: "stop",
			Label:    label,
			Since:    i.Returning.At,
		}
	}
	if (i.Closed != nil && c.issue.State == "closed") || (c.issue.State == "closed" && i.Closing == nil) {
		label := "Concluída"
		since := c.issue.Updated.UTC()
		if i.Closed != nil {
			since = i.Closed.At
			if i.Closed.Outcome == closeOutcomeCancelled {
				label = "Cancelada"
			}
		} else if c.issue.StateReason == "not_planned" {
			label = "Cancelada"
		}
		return &board.WorkStatus{
			State: "closed",
			Label: label,
			Since: since,
		}
	}
	if i.Run != nil && i.Run.State == "running" {
		return &board.WorkStatus{
			State: "running",
			Label: "Agente trabalhando",
			Since: i.Run.StartedAt,
		}
	}
	if i.Blocked {
		since := i.StageSince
		if i.Run != nil && i.Run.FinishedAt != nil {
			since = *i.Run.FinishedAt
		}
		return &board.WorkStatus{
			State: "blocked",
			Label: "Bloqueado",
			Since: since,
		}
	}
	if i.Run != nil && i.Run.State == "queued" {
		label := "Aguardando início da execução"
		if i.Run.QueueNote != "" {
			label = i.Run.QueueNote
		}
		return &board.WorkStatus{
			State:    "waiting",
			WaitKind: "queued",
			Label:    label,
			Since:    i.Run.StartedAt,
		}
	}
	if i.OwnerAction != nil && (*i.OwnerAction == "approve_spec" || *i.OwnerAction == "approve_production") {
		label := "Aguardando você (aprovação)"
		if *i.OwnerAction == "approve_production" {
			label = "Aguardando você (PR de produção)"
		}
		return &board.WorkStatus{
			State:    "waiting",
			WaitKind: "owner",
			Label:    label,
			Since:    i.StageSince,
		}
	}
	if i.OwnerTurn {
		return &board.WorkStatus{
			State:    "waiting",
			WaitKind: "owner",
			Label:    "Aguardando você (editar e refinar)",
			Since:    i.StageSince,
		}
	}
	if i.Stage == "pull-request" && i.PR != nil && !i.Removed {
		return &board.WorkStatus{
			State:    "waiting",
			WaitKind: "owner",
			Label:    "Aguardando você (merge do PR)",
			Since:    i.StageSince,
		}
	}
	if i.Stage == "staging" {
		label, kind := "Aguardando ambiente de homologação", "environment"
		if s.projects[i.Repo].DeployActor == "" {
			// Nothing publishes it: only the owner can take the card further.
			label, kind = "Aguardando você (homologação não configurada)", "owner"
		}
		return &board.WorkStatus{
			State:    "waiting",
			WaitKind: kind,
			Label:    label,
			Since:    i.StageSince,
		}
	}
	if i.Stage == "review" && i.PR != nil && i.PR.Checks == "pending" {
		return &board.WorkStatus{
			State:    "waiting",
			WaitKind: "ci",
			Label:    "Aguardando CI",
			Since:    i.StageSince,
		}
	}
	if w, ok := r.agentWait(i.Stage); ok {
		return &board.WorkStatus{
			State:    "waiting",
			WaitKind: "agent",
			Label:    "Aguardando um agente. " + w.Waiting,
			Since:    w.WaitingSince,
		}
	}
	if r != nil && !r.Waiting.IsZero() {
		return &board.WorkStatus{
			State:    "waiting",
			WaitKind: "slot",
			Label:    "Aguardando vaga ou cota diária",
			Since:    r.Waiting,
		}
	}
	if s.isProjectPausedLocked(i.Repo) && slices.Contains([]string{"refining", "ready", "in-progress", "review"}, i.Stage) {
		return &board.WorkStatus{
			State:    "waiting",
			WaitKind: "paused",
			Label:    "Aguardando retomada do projeto",
			Since:    i.StageSince,
		}
	}
	if i.Stage == "done" {
		return &board.WorkStatus{
			State: "closed",
			Label: "Concluída",
			Since: i.StageSince,
		}
	}
	if c.suggestBy != "" {
		return &board.WorkStatus{
			State:    "waiting",
			WaitKind: "owner",
			Label:    "Aguardando você (classificação)",
			Since:    c.issue.Updated.UTC(),
		}
	}
	return &board.WorkStatus{
		State: "idle",
		Label: "Na fila do Backlog",
		Since: i.StageSince,
	}
}
