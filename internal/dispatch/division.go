package dispatch

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
	"github.com/daviholandas/riseon.aitown/internal/store"
)

// Division of a task (docs/v2/orchestration.md, issue #145): the Lead always explains why it divided the task or
// not, the owner may choose the mode and the allowed engineering agents until the first Engineer run starts, and
// the owner may change the agent of a planned part before approving the specification.

const (
	divisionOpen  = "<!-- aitown:division -->"
	divisionClose = "<!-- /aitown:division -->"

	divisionReplanPrefix = "The owner changed how this task should be divided."
	maxDivisionEvents    = 50
)

func hasSpecBlockMarker(text string) bool {
	return hasPlanMarker(text) || strings.Contains(text, divisionOpen) || strings.Contains(text, divisionClose)
}

func divisionSection(reason string) string {
	return "\n" + divisionOpen + "\n## Division\n\n" + strings.TrimSpace(reason) + "\n" + divisionClose + "\n"
}

// divisionReasonFromBody reads the Lead's division reason from the specification section of the issue. Older
// issues written without the block return "".
func divisionReasonFromBody(body string) string {
	_, spec, ok := strings.Cut(strings.ReplaceAll(body, "\r\n", "\n"), specMarker)
	if !ok {
		return ""
	}
	start := strings.LastIndex(spec, divisionOpen+"\n")
	if start < 0 {
		return ""
	}
	rest := spec[start+len(divisionOpen)+1:]
	end := strings.Index(rest, divisionClose)
	if end < 0 {
		return ""
	}
	block := strings.TrimSpace(rest[:end])
	block = strings.TrimSpace(strings.TrimPrefix(block, "## Division"))
	return cleanOwnerText(block, 400)
}

func isDivisionReplan(note string) bool {
	return strings.HasPrefix(note, divisionReplanPrefix)
}

func divisionReplanNote(choice board.DivisionChoice, why string) string {
	var b strings.Builder
	b.WriteString(divisionReplanPrefix)
	b.WriteString(" Write the specification again to match the owner's choice.")
	if why != "" {
		b.WriteString(" Reason: " + why)
	}
	if len(choice.Agents) > 0 {
		var names []string
		for _, a := range choice.Agents {
			names = append(names, agentEntryOf(a).label())
		}
		b.WriteString(" Allowed agents: " + strings.Join(names, ", ") + ".")
	}
	return b.String()
}

func agentEntryOf(a board.Agent) AgentEntry {
	return AgentEntry{CLI: a.CLI, Provider: a.Provider, Model: a.Model}
}

func sameAgentEntry(a, b AgentEntry) bool {
	return a.CLI == b.CLI && a.Provider == b.Provider && strings.EqualFold(a.Model, b.Model)
}

func normalizeDivisionMode(mode string) (string, bool) {
	switch mode {
	case "", board.DivisionLead:
		return board.DivisionLead, true
	case board.DivisionDivide, board.DivisionSingle:
		return mode, true
	default:
		return "", false
	}
}

func (r *record) divisionMode() string {
	if r == nil || r.Division == nil || r.Division.Mode == "" {
		return board.DivisionLead
	}
	return r.Division.Mode
}

// fullEngineerTeamLocked reads the engineering team of the item without the owner's division filter. The caller
// holds s.mu.
func (s *Service) fullEngineerTeamLocked(r *record) []TeamMember {
	if r == nil {
		return s.teamFor(nil, "engineer")
	}
	base := *r
	base.Division = nil
	return s.teamFor(&base, "engineer")
}

// filterChainByDivision returns the owner's chosen agents that belong to chain, in the owner's chosen order.
func filterChainByDivision(chain []AgentEntry, chosen []board.Agent) []AgentEntry {
	var out []AgentEntry
	for _, a := range chosen {
		want := agentEntryOf(a)
		for _, e := range chain {
			if sameAgentEntry(e, want) {
				if !slices.Contains(out, e) {
					out = append(out, e)
				}
				break
			}
		}
	}
	return out
}

func cloneDivisionChoice(d *board.DivisionChoice) *board.DivisionChoice {
	mode := board.DivisionLead
	var agents []board.Agent
	if d != nil {
		if m, ok := normalizeDivisionMode(d.Mode); ok {
			mode = m
		}
		if len(d.Agents) > 0 {
			agents = slices.Clone(d.Agents)
		}
	}
	return &board.DivisionChoice{Mode: mode, Agents: agents}
}

func sameDivisionChoice(a, b *board.DivisionChoice) bool {
	ca, cb := cloneDivisionChoice(a), cloneDivisionChoice(b)
	if ca.Mode != cb.Mode || len(ca.Agents) != len(cb.Agents) {
		return false
	}
	for i := range ca.Agents {
		if !sameAgentEntry(agentEntryOf(ca.Agents[i]), agentEntryOf(cb.Agents[i])) {
			return false
		}
	}
	return true
}

// reconcilePendingPlanDigest accepts a plan digest saved by putPartAgent right before PATCHing GitHub, or clears
// it if GitHub still holds the previous digest. It reports true when r changed and should be saved.
func (s *Service) reconcilePendingPlanDigest(body string, r *record) bool {
	if r == nil || r.PendingPlanDigest == "" {
		return false
	}
	got := planBlockDigest(body)
	switch got {
	case r.PendingPlanDigest:
		r.PlanDigest = r.PendingPlanDigest
		r.PendingPlanDigest = ""
		if r.Readiness != nil && r.Readiness.State == board.ReadinessReady {
			r.Readiness.Digest = contentVersion(issue{Title: r.Readiness.CheckedTitle, Body: body})
			r.Readiness.CheckedBody = body
		}
		return true
	case r.PlanDigest:
		r.PendingPlanDigest = ""
		return true
	default:
		return false
	}
}

// filterEntriesByDivision applies the task's division agent filter when role is engineer. When r is a part with
// a named agent in the allowed list, that agent stays first and the rest follow in the owner's chosen order.
func (s *Service) filterEntriesByDivision(r *record, role string, entries []AgentEntry) []AgentEntry {
	if role != "engineer" || r == nil {
		return entries
	}
	task := r.task()
	if task.Division == nil || len(task.Division.Agents) == 0 {
		return entries
	}
	out := filterChainByDivision(entries, task.Division.Agents)
	if r.own != nil && r.own.Agent != nil {
		named := agentEntryOf(*r.own.Agent)
		if idx := slices.IndexFunc(out, func(e AgentEntry) bool { return sameAgentEntry(e, named) }); idx > 0 {
			reordered := make([]AgentEntry, 0, len(out))
			reordered = append(reordered, out[idx])
			reordered = append(reordered, out[:idx]...)
			reordered = append(reordered, out[idx+1:]...)
			out = reordered
		}
	}
	return out
}

// checkDivisionReviewers refuses a chosen agent list only when no single agent in it leaves enough independent
// reviewers; chooseLocked stops the other agents if they would violate the reviewer rule.
func checkDivisionReviewers(entries []AgentEntry, sensitive bool, check func([]AgentEntry, bool) []board.RunProblem) []board.RunProblem {
	if len(entries) == 0 {
		return nil
	}
	var first []board.RunProblem
	for _, e := range entries {
		probs := check([]AgentEntry{e}, sensitive)
		if len(probs) == 0 {
			return nil
		}
		if len(first) == 0 {
			first = probs
		}
	}
	return first
}

// divisionAnswerNeedsRerunLocked reports whether a Lead answer produced under an older division choice does not
// satisfy the owner's new choice and should be planned again without counting a failure or format correction.
func (s *Service) divisionAnswerNeedsRerunLocked(r *record, o leadOutput) bool {
	if !o.HasDivisionReason {
		return false
	}
	switch r.divisionMode() {
	case board.DivisionSingle:
		if o.Plan != nil {
			return true
		}
	case board.DivisionDivide:
		if !dividesWork(o.Plan) {
			return true
		}
	}
	if dividesWork(o.Plan) {
		for _, p := range o.Plan.Parts {
			if p.Agent == nil {
				continue
			}
			entry, err := partAgent(*p.Agent)
			if err != nil {
				return false
			}
			if _, ok := s.resolveAllowedAgentLocked(r, entry); !ok {
				return true
			}
		}
	}
	return false
}

// validateDivisionLocked checks the owner's division choice against the engineering team and the reviewer
// independence rule. The caller holds s.mu.
func (s *Service) validateDivisionLocked(r *record, req board.DivisionChoice, sensitive bool) (board.DivisionChoice, int, string) {
	mode, ok := normalizeDivisionMode(req.Mode)
	if !ok {
		return board.DivisionChoice{}, http.StatusBadRequest, "Modo de divisão inválido. Use lead, divide ou single."
	}
	if len(req.Agents) == 0 {
		return board.DivisionChoice{Mode: mode}, 0, ""
	}
	team := s.fullEngineerTeamLocked(r)
	var chosen []board.Agent
	var entries []AgentEntry
	seen := make([]AgentEntry, 0, len(req.Agents))
	for _, a := range req.Agents {
		e, err := partAgent(a)
		if err != nil {
			return board.DivisionChoice{}, http.StatusBadRequest, "Agente inválido para a equipe de engenharia."
		}
		idx := slices.IndexFunc(team, func(m TeamMember) bool { return sameAgentEntry(m.AgentEntry, e) })
		if idx < 0 {
			return board.DivisionChoice{}, http.StatusBadRequest, "O agente " + e.label() + " não faz parte da equipe de engenharia."
		}
		member := team[idx].AgentEntry
		if slices.ContainsFunc(seen, func(s AgentEntry) bool { return sameAgentEntry(s, member) }) {
			return board.DivisionChoice{}, http.StatusBadRequest, "Não repita o mesmo agente na lista da divisão."
		}
		seen = append(seen, member)
		entries = append(entries, member)
		chosen = append(chosen, board.Agent{CLI: member.CLI, Provider: member.Provider, Model: member.Model})
	}
	if probs := checkDivisionReviewers(entries, sensitive, func(authors []AgentEntry, sens bool) []board.RunProblem {
		return s.checkReviewersLocked(r, authors, sens)
	}); len(probs) > 0 {
		return board.DivisionChoice{}, http.StatusConflict, probs[0].Problem
	}
	return board.DivisionChoice{Mode: mode, Agents: chosen}, 0, ""
}

// resolveAllowedAgentLocked checks an agent named by the Lead against the owner's chosen list, or the item's
// engineering team when the list is empty. An empty model resolves to the unique matching entry. The caller holds
// s.mu.
func (s *Service) resolveAllowedAgentLocked(r *record, entry AgentEntry) (AgentEntry, bool) {
	var allowed []AgentEntry
	task := r
	if r != nil {
		task = r.task()
	}
	if task != nil && task.Division != nil && len(task.Division.Agents) > 0 {
		allowed = make([]AgentEntry, len(task.Division.Agents))
		for i, a := range task.Division.Agents {
			allowed[i] = agentEntryOf(a)
		}
	} else {
		team := s.teamFor(task, "engineer")
		allowed = make([]AgentEntry, len(team))
		for i, m := range team {
			allowed[i] = m.AgentEntry
		}
	}
	var match *AgentEntry
	matches := 0
	for _, candidate := range allowed {
		if sameAgentEntry(candidate, entry) {
			return candidate, true
		}
		if entry.Model == "" && candidate.CLI == entry.CLI && candidate.Provider == entry.Provider {
			tmp := candidate
			match = &tmp
			matches++
		}
	}
	if matches == 1 {
		return *match, true
	}
	return entry, false
}

// checkPartsAllowedLocked verifies that every part agent is in the owner's chosen list (when restricted).
func (s *Service) checkPartsAllowedLocked(r *record, parts []board.PartSpec) []board.RunProblem {
	var problems problemList
	for i := range parts {
		p := &parts[i]
		if p.Agent == nil {
			continue
		}
		entry, err := partAgent(*p.Agent)
		if err != nil {
			problems.add(fmt.Sprintf("plan.parts[%d].agent", i), "não é permitido para o Engineer")
			continue
		}
		resolved, ok := s.resolveAllowedAgentLocked(r, entry)
		if !ok {
			problems.add(fmt.Sprintf("plan.parts[%d].agent", i), "não está na lista de agentes escolhidos pelo dono")
			continue
		}
		p.Agent = &board.Agent{CLI: resolved.CLI, Provider: resolved.Provider, Model: resolved.Model}
	}
	return problems
}

// engineerStarted reports whether the first Engineer run (or plan execution) of the task has started.
func engineerStarted(r *record) bool {
	if r == nil {
		return false
	}
	if r.Plan != nil {
		return true
	}
	if r.Active != nil && r.Active.Role == "engineer" {
		return true
	}
	return slices.ContainsFunc(r.allRuns(), func(run board.Run) bool { return run.Role == "engineer" })
}

func divisionEditable(c card, r *record) bool {
	if c.issue.State != "open" || c.item.Removed {
		return false
	}
	if r != nil && (r.Closed != nil || r.Closing != nil || r.PullMerged || engineerStarted(r)) {
		return false
	}
	return true
}

func (s *Service) divisionView(c card, r *record) *board.DivisionView {
	mode := board.DivisionLead
	agents := []board.Agent{}
	if r != nil && r.Division != nil {
		mode, _ = normalizeDivisionMode(r.Division.Mode)
		if len(r.Division.Agents) > 0 {
			agents = slices.Clone(r.Division.Agents)
		}
	}
	return &board.DivisionView{
		Mode:     mode,
		Agents:   agents,
		Reason:   divisionReasonFromBody(c.issue.Body),
		Editable: divisionEditable(c, r),
	}
}

func divisionModeLabelPT(mode string) string {
	switch mode {
	case board.DivisionDivide:
		return "dividir em partes"
	case board.DivisionSingle:
		return "um agente só"
	default:
		return "Lead decide"
	}
}

func divisionEventText(choice board.DivisionChoice) string {
	who := "toda a equipe"
	if len(choice.Agents) > 0 {
		names := make([]string, len(choice.Agents))
		for i, a := range choice.Agents {
			names[i] = agentEntryOf(a).label()
		}
		who = strings.Join(names, ", ")
	}
	return fmt.Sprintf("Dono escolheu divisão: %s (%s).", divisionModeLabelPT(choice.Mode), who)
}

func recordDivisionEvent(r *record, text string) {
	r.DivisionEvents = append(r.DivisionEvents, board.Event{At: utcNow(), Kind: "division", Text: text})
	if len(r.DivisionEvents) > maxDivisionEvents {
		r.DivisionEvents = slices.Clone(r.DivisionEvents[len(r.DivisionEvents)-maxDivisionEvents:])
	}
}

// divisionMismatch reports why the existing specification does not match the owner's division choice, or "".
// modeChanged is true only when the owner changed the mode itself, so changing only agents on an already
// answered divide task with no plan does not force a useless replan.
func divisionMismatch(choice board.DivisionChoice, plan *planSpec, modeChanged bool) string {
	if modeChanged {
		switch {
		case choice.Mode == board.DivisionSingle && dividesWork(plan):
			return "the specification has a multi-part plan, but the owner asked for a single agent"
		case choice.Mode == board.DivisionDivide && !dividesWork(plan):
			return "the specification has no plan, but the owner asked to divide the task"
		}
	}
	if len(choice.Agents) > 0 && plan != nil {
		for _, p := range plan.Parts {
			if p.Agent == nil {
				continue
			}
			e, err := partAgent(*p.Agent)
			if err != nil {
				return fmt.Sprintf("part %s names an invalid agent", p.ID)
			}
			matched := false
			for _, a := range choice.Agents {
				allowed := agentEntryOf(a)
				if sameAgentEntry(allowed, e) || (e.Model == "" && allowed.CLI == e.CLI && allowed.Provider == e.Provider) {
					matched = true
					break
				}
			}
			if !matched {
				return fmt.Sprintf("part %s names an agent outside the owner's list", p.ID)
			}
		}
	}
	return ""
}

// divisionPrompt renders the owner's division choice from fixed values only, never free text. The caller holds s.mu.
func (s *Service) divisionPrompt(r *record) string {
	var b strings.Builder
	switch r.divisionMode() {
	case board.DivisionDivide:
		b.WriteString("Owner choice (fixed rule): divide this task into independent parts when possible. If it genuinely cannot be divided, leave \"plan\" null and explain why in \"division_reason\" instead of inventing parts.\n")
	case board.DivisionSingle:
		b.WriteString("Owner choice (fixed rule): do NOT divide this task. Leave \"plan\" null and explain in \"division_reason\" that a single agent was requested.\n")
	default:
		b.WriteString("Owner choice (fixed rule): you decide whether to divide this task into parts or keep a single agent.\n")
	}
	if r != nil && r.Division != nil && len(r.Division.Agents) > 0 {
		names := make([]string, len(r.Division.Agents))
		for i, a := range r.Division.Agents {
			names[i] = agentEntryOf(a).label()
		}
		fmt.Fprintf(&b, "Allowed agents chosen by the owner: %s. Choose only from this list.\n", strings.Join(names, ", "))
	}
	return b.String()
}

// replacePlanBlock rewrites the plan table and JSON block in the specification section of body.
func replacePlanBlock(body string, p planSpec) (string, bool) {
	norm := strings.ReplaceAll(body, "\r\n", "\n")
	head, spec, ok := strings.Cut(norm, specMarker)
	if !ok {
		return "", false
	}
	start := strings.LastIndex(spec, planOpen+"\n")
	if start < 0 {
		return "", false
	}
	end := strings.Index(spec[start:], planClose)
	if end < 0 {
		return "", false
	}
	closeEnd := start + end + len(planClose)
	section := strings.TrimSuffix(strings.TrimPrefix(p.section(), "\n"), "\n")
	return head + specMarker + spec[:start] + section + spec[closeEnd:], true
}

// putDivision handles PUT /api/v1/items/{owner}/{repo}/{number}/division.
func (s *Service) putDivision(w http.ResponseWriter, r *http.Request) {
	var req board.DivisionChoice
	if !readJSON(w, r, &req) {
		return
	}
	s.edit(w, r, func(c card, rec *record) {
		if !s.agentMode() {
			fail(w, http.StatusConflict, "A escolha de divisão precisa do runtime de agentes.")
			return
		}
		if c.issue.State != "open" || rec.Closed != nil || rec.Closing != nil || rec.PullMerged {
			item, _ := s.entry(c)
			reply(w, http.StatusConflict, map[string]any{"error": "Esta tarefa já foi encerrada ou mesclada.", "item": item})
			return
		}
		if engineerStarted(rec) {
			item, _ := s.entry(c)
			reply(w, http.StatusConflict, map[string]any{"error": "A escolha de divisão não pode mudar depois que o primeiro Engineer começou.", "item": item})
			return
		}
		choice, status, msg := s.validateDivisionLocked(rec, req, c.item.Sensitive)
		if status != 0 {
			fail(w, status, msg)
			return
		}
		ctx := r.Context()
		reconciled := s.reconcilePendingPlanDigest(c.issue.Body, rec)
		prevMode := rec.divisionMode()
		modeChanged := choice.Mode != prevMode

		// Determine whether the existing specification contradicts the new choice before mutating anything.
		why := ""
		if hasSpec(c) {
			plan, err := approvedPlan(c.issue.Body, rec.PlanDigest)
			if err != nil {
				why = "the existing plan block is invalid"
			} else {
				why = divisionMismatch(choice, plan, modeChanged)
			}
		}
		needMove := why != "" && (c.item.Stage == "ready" || c.item.Stage == "in-progress")
		var remove []string
		if needMove && c.item.Blocked && rec.BlockedReason == reasonPlanInvalid {
			remove = []string{"blocked"}
		}
		if needMove {
			if err := s.labels(ctx, c, "refining", nil, remove); err != nil {
				if reconciled {
					_ = s.save()
				}
				fail(w, http.StatusBadGateway, "O GitHub não confirmou a volta para Refinamento.")
				return
			}
		}

		// Snapshot record fields so a failed save leaves nothing half-changed in memory.
		prevDivision := rec.Division
		prevEvents := rec.DivisionEvents
		prevReadyDigest := rec.ReadyDigest
		prevReadyAt := rec.ReadyAt
		prevTelegramReady := rec.TelegramReady
		prevLeadDone := rec.LeadDone
		prevReplanNote := rec.ReplanNote
		prevBlockPending := rec.BlockPending
		prevBlockedReason := rec.BlockedReason
		prevFC := rec.FormatCorrection

		rec.Division = &choice
		recordDivisionEvent(rec, divisionEventText(choice))
		s.tellLocked(ctx, store.Event{
			Task:   key(c.repo, c.issue.Number),
			Kind:   "division_chosen",
			Detail: eventDetail(map[string]any{"mode": choice.Mode, "agents": choice.Agents}),
		})
		if why != "" {
			rec.FormatCorrection = nil
			rec.ReadyDigest, rec.ReadyAt, rec.TelegramReady = "", time.Time{}, ""
			rec.LeadDone = false
			rec.ReplanNote = divisionReplanNote(choice, why)
			if len(remove) > 0 {
				rec.BlockPending, rec.BlockedReason = false, ""
			}
		}
		if err := s.save(); err != nil {
			rec.Division = prevDivision
			rec.DivisionEvents = prevEvents
			rec.ReadyDigest = prevReadyDigest
			rec.ReadyAt = prevReadyAt
			rec.TelegramReady = prevTelegramReady
			rec.LeadDone = prevLeadDone
			rec.ReplanNote = prevReplanNote
			rec.BlockPending = prevBlockPending
			rec.BlockedReason = prevBlockedReason
			rec.FormatCorrection = prevFC
			fail(w, http.StatusServiceUnavailable, "Despachante indisponível.")
			return
		}
		if why != "" && prevFC != nil {
			s.removeCheckoutDirs(c, prevFC.CheckoutID)
		}
		if needMove {
			if len(remove) > 0 {
				c.item.Blocked = false
			}
			c.item.Stage, c.item.StageSince = "refining", utcNow()
			c.item.AllowedMoves = moves(c, rec)
		}
		s.bumpItemEpochLocked(key(c.repo, c.issue.Number))
		item := s.refreshItem(ctx, c.repo, c.issue.Number, c)
		s.signalWake()
		reply(w, http.StatusOK, item)
	})
}

// putPartAgent handles PUT /api/v1/items/{owner}/{repo}/{number}/parts/{id}/agent. The body is an agent object
// or null for the configured order.
func (s *Service) putPartAgent(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<10))
	if err != nil {
		fail(w, http.StatusBadRequest, "JSON inválido.")
		return
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		fail(w, http.StatusBadRequest, "JSON inválido.")
		return
	}
	var req *board.Agent
	if !bytes.Equal(trimmed, []byte("null")) {
		var a board.Agent
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.DisallowUnknownFields()
		if dec.Decode(&a) != nil || dec.Decode(new(any)) != io.EOF || a.CLI == "" {
			fail(w, http.StatusBadRequest, "JSON inválido.")
			return
		}
		req = &a
	}
	partID := r.PathValue("id")
	s.edit(w, r, func(c card, rec *record) {
		if !s.agentMode() {
			fail(w, http.StatusConflict, "Trocar o agente de uma parte precisa do runtime de agentes.")
			return
		}
		if c.issue.State != "open" || rec.Closed != nil || rec.Closing != nil || c.item.Blocked ||
			c.item.Stage != "refining" || rec.ReadyDigest != "" || rec.Plan != nil || engineerStarted(rec) ||
			!hasSpec(c) || rec.PlanDigest == "" {
			item, _ := s.entry(c)
			reply(w, http.StatusConflict, map[string]any{"error": "O agente de uma parte só pode ser alterado enquanto o plano aguarda aprovação.", "item": item})
			return
		}
		if s.reconcilePendingPlanDigest(c.issue.Body, rec) {
			if err := s.save(); err != nil {
				fail(w, http.StatusServiceUnavailable, "Despachante indisponível.")
				return
			}
		}
		plan, err := approvedPlan(c.issue.Body, rec.PlanDigest)
		if err != nil || plan == nil {
			item, _ := s.entry(c)
			reply(w, http.StatusConflict, map[string]any{"error": "O plano da especificação foi alterado ou não é válido.", "item": item})
			return
		}
		idx := slices.IndexFunc(plan.Parts, func(p board.PartSpec) bool { return p.ID == partID })
		if idx < 0 {
			fail(w, http.StatusNotFound, "Parte não encontrada.")
			return
		}
		var eventText string
		if req == nil {
			plan.Parts[idx].Agent = nil
			eventText = fmt.Sprintf("Dono deixou a parte %s na ordem configurada.", partID)
		} else {
			entry, err := partAgent(*req)
			if err != nil {
				fail(w, http.StatusBadRequest, "Agente não permitido para o Engineer.")
				return
			}
			team := s.teamFor(rec, "engineer")
			matched := slices.IndexFunc(team, func(m TeamMember) bool { return sameAgentEntry(m.AgentEntry, entry) })
			if matched < 0 {
				fail(w, http.StatusBadRequest, "O agente "+entry.label()+" não está na lista permitida para esta tarefa.")
				return
			}
			chosen := team[matched].AgentEntry
			plan.Parts[idx].Agent = &board.Agent{CLI: chosen.CLI, Provider: chosen.Provider, Model: chosen.Model}
			if probs := s.checkReviewersLocked(rec, s.plannedAuthorsLocked(rec, plan.Parts, c.item.Sensitive), c.item.Sensitive); len(probs) > 0 {
				fail(w, http.StatusConflict, probs[0].Problem)
				return
			}
			eventText = fmt.Sprintf("Dono mudou o agente da parte %s para %s.", partID, chosen.label())
		}
		newBody, ok := replacePlanBlock(c.issue.Body, *plan)
		if !ok {
			fail(w, http.StatusConflict, "Não foi possível atualizar o bloco do plano na especificação.")
			return
		}
		if len(newBody) > 48000 {
			fail(w, http.StatusConflict, reasonSpecSize)
			return
		}
		newDigest := planBlockDigest(newBody)
		if newDigest == "" {
			fail(w, http.StatusConflict, "Não foi possível calcular o digest do plano.")
			return
		}
		ctx := r.Context()
		beforeVersion := contentVersion(c.issue)
		beforeBody := c.issue.Body
		fresh, err := s.readCard(ctx, c.repo, c.issue.Number)
		if err != nil {
			fail(w, http.StatusBadGateway, "Não foi possível confirmar o estado atual da issue no GitHub.")
			return
		}
		if contentVersion(fresh.issue) != beforeVersion || fresh.issue.Body != beforeBody ||
			fresh.item.Stage != "refining" || fresh.item.Blocked {
			s.bumpItemEpochLocked(key(c.repo, c.issue.Number))
			item := s.publishItem(fresh)
			reply(w, http.StatusConflict, map[string]any{"error": "A issue foi alterada ao mesmo tempo. Atualize a página e tente novamente.", "item": item})
			return
		}
		// Persist PendingPlanDigest before PATCH so a crash between PATCH and save accepts the new plan after restart.
		prevPending := rec.PendingPlanDigest
		rec.PendingPlanDigest = newDigest
		if err := s.save(); err != nil {
			rec.PendingPlanDigest = prevPending
			fail(w, http.StatusServiceUnavailable, "Despachante indisponível.")
			return
		}
		var updated issue
		if err := s.g.call(ctx, c.repo, "PATCH", issuePath(c.issue.Number), map[string]any{"body": newBody}, &updated); err != nil {
			// GitHub may have applied the change before the answer was lost: the pending digest stays, and the next
			// read of the issue says which of the two versions is there.
			fail(w, http.StatusBadGateway, "O GitHub não confirmou a atualização do plano.")
			return
		}
		if updated.Body != "" && planBlockDigest(updated.Body) != newDigest {
			rec.PendingPlanDigest = prevPending
			_ = s.save()
			s.bumpItemEpochLocked(key(c.repo, c.issue.Number))
			fresh.issue = updated
			item := s.publishItem(fresh)
			reply(w, http.StatusConflict, map[string]any{"error": "A issue foi alterada ao mesmo tempo. Atualize a página e tente novamente.", "item": item})
			return
		}
		crashPoint("part-agent-patched")
		prevPlanDigest, prevPendingDigest, prevEvents := rec.PlanDigest, rec.PendingPlanDigest, rec.DivisionEvents
		rec.PlanDigest = newDigest
		rec.PendingPlanDigest = ""
		if rec.Readiness != nil && rec.Readiness.State == board.ReadinessReady {
			bodyNow := newBody
			if updated.Body != "" {
				bodyNow = updated.Body
			}
			rec.Readiness.Digest = contentVersion(issue{Title: c.issue.Title, Body: bodyNow})
			rec.Readiness.CheckedTitle = c.issue.Title
			rec.Readiness.CheckedBody = bodyNow
		}
		recordDivisionEvent(rec, eventText)
		s.tellLocked(ctx, store.Event{
			Task:   key(c.repo, c.issue.Number),
			Kind:   "part_agent_changed",
			Detail: eventDetail(map[string]any{"part": partID, "agent": plan.Parts[idx].Agent}),
		})
		if err := s.save(); err != nil {
			rec.PlanDigest, rec.PendingPlanDigest, rec.DivisionEvents = prevPlanDigest, prevPendingDigest, prevEvents
			fail(w, http.StatusServiceUnavailable, "Despachante indisponível.")
			return
		}
		c.issue.Body = newBody
		if updated.Body != "" {
			c.issue.Body = updated.Body
		}
		s.bumpItemEpochLocked(key(c.repo, c.issue.Number))
		item := s.refreshItem(ctx, c.repo, c.issue.Number, c)
		s.signalWake()
		reply(w, http.StatusOK, item)
	})
}
