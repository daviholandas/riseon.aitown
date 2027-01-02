package dispatch

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

// The actions of the Lead. Each one is data: the factory checks it with the rules of the table in
// docs/v2/orchestration.md, and applies it or says why not.

const (
	refusedNoPlan  = "A tarefa não tem um plano de partes."
	refusedNoPart  = "A parte não existe."
	refusedNoText  = "Falta o texto."
	refusedJoined  = "A parte já foi juntada."
	refusedRunning = "A parte está em execução."
)

// applyLeadActions checks each action with the fixed rules, applies it or writes why not in Refused, and records all
// of them in the history. source is "turn" or "coordinator". The caller holds s.mu.
func (s *Service) applyLeadActions(ctx context.Context, c card, r *record, source, runID, summary string, actions []board.LeadAction) ([]board.LeadAction, error) {
	applied := slices.Clone(actions)
	origin := runID
	if origin == "" {
		origin = strings.ToLower(rand.Text())
	}
	changed, asked := false, false
	var refused []string
	for i := range applied {
		a := &applied[i]
		a.Text = strings.ReplaceAll(a.Text, "\x00", "")
		var moved bool
		a.Refused, moved = s.applyLeadAction(ctx, c, r, a, origin+"-"+strconv.Itoa(i))
		if a.Refused != "" {
			refused = append(refused, strings.TrimSpace(a.Action+" "+strings.ToValidUTF8(a.Part, ""))+": "+a.Refused)
			continue
		}
		changed = changed || moved
		asked = asked || a.Action == "ask_owner"
		slog.Info("lead action applied", "repo", c.repo, "issue", c.issue.Number, "source", source, "action", a.Action)
	}
	r.Turns = append(r.Turns, board.LeadTurn{At: utcNow(), Source: source, RunID: runID,
		Summary: cleanOwnerText(summary, 1000), Actions: applied})
	r.Turns = r.Turns[max(len(r.Turns)-maxKeptTurns, 0):]
	if r.Plan != nil && source == "turn" {
		r.Plan.Refused = refused
		if changed {
			r.Plan.Idle = 0
		} else {
			r.Plan.Idle++
		}
	}
	queued := asked && s.notifyQuestionLocked(c, r.Question)
	if err := s.save(); err != nil {
		return applied, err
	}
	if queued {
		s.signalNotify()
	}
	s.flushOutbox(ctx, c, r)
	s.phaseWake = true
	return applied, nil
}

// applyLeadAction applies one action, or returns why not. moved says that something about the task changed.
func (s *Service) applyLeadAction(ctx context.Context, c card, r *record, a *board.LeadAction, id string) (refused string, moved bool) {
	switch a.Action {
	case "ask_owner":
		if !r.planning() {
			return refusedNoPlan, false
		}
		question := cleanOwnerText(a.Text, 1000)
		if question == "" {
			return refusedNoText, false
		}
		r.Question = question
		return "", true
	case "message":
		return s.leadMessage(ctx, c, r, a, id)
	}
	if !r.planning() {
		return refusedNoPlan, false
	}
	switch a.Action {
	case "add":
		return s.addParts(r, nil, a.Parts), true
	case "replan":
		switch {
		case a.Text == "":
			return refusedNoText, false
		case r.Replans >= maxReplans:
			return "O limite de novos planos foi atingido.", false
		}
		r.Plan.Replan = a.Text
		return "", true
	}
	p := r.part(a.Part)
	if p == nil {
		return refusedNoPart, false
	}
	switch a.Action {
	case "accept":
		if p.State != board.PartDelivered {
			return "Só uma parte entregue pode ser aceita.", false
		}
		p.set(board.PartAccepted)
		p.Decision = "Aceita pelo Lead."
	case "return":
		switch {
		case p.State != board.PartDelivered && p.State != board.PartFailed:
			return "Só uma parte entregue ou que falhou pode voltar.", false
		case a.Text == "":
			return refusedNoText, false
		case p.Returns >= maxPartReturns:
			if p.State != board.PartFailed {
				p.set(board.PartFailed)
				p.Problem = "A parte voltou 3 vezes."
			}
			return "A parte já voltou 3 vezes.", false
		}
		p.Returns++
		p.set(board.PartReturned)
		p.Note, p.Problem = a.Text, ""
		p.Decision = "Devolvida pelo Lead: " + cleanOwnerText(a.Text, 300)
		// A new round: the agents given up on in the last one may work again.
		p.Work.AgentQueue, p.Work.AgentChanges, p.Work.FormatCorrection = nil, nil, nil
	case "split":
		if p.finished() {
			return refusedJoined, false
		}
		if len(a.Parts) == 0 {
			return "Faltam as partes novas.", false
		}
		if why := s.addParts(r, p, a.Parts); why != "" {
			return why, false
		}
		stopPartRun(p)
		p.set(board.PartCancelled)
		p.Decision = "Dividida pelo Lead."
	case "assign":
		switch {
		case p.finished():
			return refusedJoined, false
		case p.Work.Active != nil || p.State == board.PartRunning:
			return refusedRunning, false
		case a.Agent == nil:
			return "Falta o agente.", false
		}
		entry, err := partAgent(*a.Agent)
		if err != nil {
			return "Agente não permitido para o Engineer.", false
		}
		entry, ok := s.resolveAllowedAgentLocked(r, entry)
		if !ok {
			return "Agente fora da lista de agentes escolhidos pelo dono.", false
		}
		agent := board.Agent{CLI: entry.CLI, Provider: entry.Provider, Model: entry.Model}
		if p.Agent != nil && *p.Agent == agent {
			return "A parte já é desse agente.", false
		}
		sensitive := r.isSensitive()
		if problems := s.checkReviewersLocked(r, s.teamAuthorsLocked(r, nil, p, &agent, nil, sensitive), sensitive); len(problems) > 0 {
			return problems[0].Problem, false
		}
		p.prefer(agent, s.chainFor(r, "engineer"))
		p.Work.AgentQueue = nil
		p.Decision = "Agente trocado pelo Lead."
	case "stop":
		if p.finished() {
			return refusedJoined, false
		}
		if p.State == board.PartFailed {
			return "A parte já está parada.", false
		}
		stopPartRun(p)
		p.set(board.PartFailed)
		p.Problem = "Parada pelo Lead."
		p.Decision = "Parada pelo Lead: " + cleanOwnerText(a.Text, 300)
	case "cancel":
		if p.State == board.PartJoined {
			return refusedJoined, false
		}
		if slices.ContainsFunc(r.Plan.Parts, func(other *planPart) bool {
			return other.State != board.PartCancelled && slices.Contains(other.DependsOn, p.ID)
		}) {
			return "Outra parte depende dela.", false
		}
		stopPartRun(p)
		p.set(board.PartCancelled)
		p.Decision = "Cancelada pelo Lead: " + cleanOwnerText(a.Text, 300)
	default:
		return "Ação desconhecida.", false
	}
	return "", true
}

// stopPartRun asks the run of a part to end. The next tick ends it and saves its work.
func stopPartRun(p *planPart) {
	// A stop wins over a pause.
	if x := p.Work.Active; x != nil {
		x.Stopped, x.Pause, p.Work.HaltReason = true, "", reasonStopped
	}
}

// addParts adds parts to a plan, in the place of one when the Lead divides it. It returns why not.
func (s *Service) addParts(r *record, replaced *planPart, specs []board.PartSpec) string {
	if len(specs) == 0 {
		return "Faltam as partes novas."
	}
	var names []string
	for _, spec := range specs {
		if r.part(spec.ID) != nil {
			return "Um id novo repete o de outra parte."
		}
		names = append(names, spec.ID)
	}
	// What the parts that depend on the divided one will wait for.
	depends := func(p *planPart) []string {
		if replaced == nil || !slices.Contains(p.DependsOn, replaced.ID) {
			return p.DependsOn
		}
		out := slices.DeleteFunc(slices.Clone(p.DependsOn), func(id string) bool { return id == replaced.ID })
		return append(out, names...)
	}
	var whole []board.PartSpec
	var budgets []int64
	for _, p := range r.Plan.Parts {
		if p == replaced || p.State == board.PartCancelled {
			continue
		}
		spec := p.PartSpec
		spec.DependsOn = depends(p)
		if p.finished() {
			// A joined part no longer runs beside any other.
			spec.Files = nil
		} else {
			budgets = append(budgets, max(p.TokenBudget-p.Work.taskTokens(s.cfg.RunTokenReserve), 0))
		}
		whole = append(whole, spec)
	}
	for _, spec := range specs {
		whole = append(whole, spec)
		budgets = append(budgets, spec.TokenBudget)
	}
	if problems := checkParts(whole); len(problems) > 0 {
		return "As partes novas não seguem as regras do plano: " + problems[0].Field + " " + problems[0].Problem + "."
	}
	if problems := s.checkPartsAllowedLocked(r, whole[len(whole)-len(specs):]); len(problems) > 0 {
		return "As partes novas não seguem as regras do plano: " + problems[0].Field + " " + problems[0].Problem + "."
	}
	if problems := checkBudgets(budgets, s.cfg.TaskTokenLimit-r.taskTokens(s.cfg.RunTokenReserve)); len(problems) > 0 {
		return "As partes novas não cabem nos tokens que restam à tarefa."
	}
	sensitive := r.isSensitive()
	if problems := s.checkReviewersLocked(r, s.teamAuthorsLocked(r, replaced, nil, nil, whole[len(whole)-len(specs):], sensitive), sensitive); len(problems) > 0 {
		return problems[0].Problem
	}
	checked := whole[len(whole)-len(specs):]
	for _, p := range r.Plan.Parts {
		if p != replaced {
			p.DependsOn = depends(p)
		}
	}
	for _, spec := range checked {
		p := &planPart{PartSpec: spec, Work: &record{AgentChains: map[string][]AgentEntry{}}}
		p.set(board.PartWaiting)
		if spec.Agent != nil {
			p.prefer(*spec.Agent, s.chainFor(r, "engineer"))
		}
		r.Plan.Parts = append(r.Plan.Parts, p)
	}
	r.link()
	r.Plan.Warnings = planWarnings(partSpecs(r.Plan.Parts))
	return ""
}

// partSpecs are the parts that still run, as the rules of the plan read them.
func partSpecs(parts []*planPart) []board.PartSpec {
	var out []board.PartSpec
	for _, p := range parts {
		if !p.finished() {
			spec := p.PartSpec
			spec.DependsOn = slices.DeleteFunc(slices.Clone(spec.DependsOn), func(id string) bool {
				return slices.ContainsFunc(parts, func(other *planPart) bool { return other.ID == id && other.finished() })
			})
			out = append(out, spec)
		}
	}
	return out
}

// leadMessage records an instruction of the Lead. It is never refused for the state of the part: without a run it
// waits for the next one.
func (s *Service) leadMessage(ctx context.Context, c card, r *record, a *board.LeadAction, id string) (string, bool) {
	to := a.Part
	if to == "" {
		to = toLead
	}
	p := r.part(to)
	if p == nil && to != toEngineer && to != toLead {
		return refusedNoPart, false
	}
	if p != nil && p.finished() {
		return refusedFinished, false
	}
	text := cleanOwnerText(a.Text, 4000)
	if text == "" {
		return refusedNoText, false
	}
	m := board.Message{ID: id, At: utcNow(), From: fromLead, To: to, Mode: modeGuide, Text: text}
	running := p != nil && p.Work.Active != nil
	if r.Plan == nil {
		var refused *messageError
		if err := s.addMessageLocked(ctx, c, r, m); errors.As(err, &refused) {
			return refused.text, false
		} else if err != nil {
			return "A mensagem não foi registrada.", false
		}
		return "", true
	}
	r.Plan.Outbox = append(r.Plan.Outbox, m)
	return "", running
}

// flushOutbox records the messages of the Lead. One that could not be saved is tried again on a later tick, and
// its id keeps it from being recorded twice. One that was refused is dropped, and the Lead reads why.
func (s *Service) flushOutbox(ctx context.Context, c card, r *record) {
	for r.Plan != nil && len(r.Plan.Outbox) > 0 {
		m := r.Plan.Outbox[0]
		var refused *messageError
		if err := s.addMessageLocked(ctx, c, r, m); errors.As(err, &refused) {
			r.Plan.Refused = append(r.Plan.Refused, "message "+m.To+": "+refused.text)
		} else if err != nil {
			slog.Debug("dispatcher could not record a message of the Lead", "repo", c.repo, "issue", c.issue.Number, "error", err)
			return
		}
		r.Plan.Outbox = r.Plan.Outbox[1:]
		if err := s.save(); err != nil {
			return
		}
	}
}

// notifyQuestionLocked tells the owner that the Lead waits for a decision.
func (s *Service) notifyQuestionLocked(c card, question string) bool {
	if !s.notifyBaselineReadyLocked(c.repo) {
		return false
	}
	n := s.itemNotice(c.repo, c.issue.Number, c.issue.Title, c.item.Stage)
	n.icon, n.headline = "❓", "O Lead precisa de uma decisão"
	n.note, n.action = question, "Responda ao Lead nas mensagens do item."
	return s.enqueueNoticeLocked("needs_owner", n, false, utcNow())
}
