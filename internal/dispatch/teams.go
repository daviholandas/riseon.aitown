package dispatch

import (
	"fmt"
	"slices"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

// The teams of the factory (issue #171): one Lead, an engineering team and a review team. A role says what may be
// done, and its team says who does it. The order of a team is the order of preference.

// TeamMember is an agent of a team and what the owner says it does best.
type TeamMember struct {
	AgentEntry
	GoodAt []string `json:"good_at,omitempty"`
}

// teamFor is the team of a role for an item: the one the item started with, or the agents that the owner chose from
// it. The caller holds s.mu.
func (s *Service) teamFor(r *record, role string) []TeamMember {
	var chain []AgentEntry
	var goodAt map[string][]string
	if r != nil && len(r.AgentChains[role]) > 0 {
		chain = r.AgentChains[role]
		goodAt = r.AgentGoodAt[role]
	} else {
		choice := s.choices.current(role, s.models)
		chain = choice.Entries
		goodAt = choice.GoodAt
	}
	chain = s.filterEntriesByDivision(r, role, chain)
	team := make([]TeamMember, len(chain))
	for i, e := range chain {
		team[i] = TeamMember{AgentEntry: e, GoodAt: slices.Clone(goodAt[entryKey(e)])}
	}
	return team
}

// pinRoleLocked keeps the current team order and good_at labels on the item so later changes do not affect it.
func (s *Service) pinRoleLocked(r *record, role string) {
	if r.AgentChains == nil {
		r.AgentChains = map[string][]AgentEntry{}
	}
	if r.AgentGoodAt == nil {
		r.AgentGoodAt = map[string]map[string][]string{}
	}
	choice := s.choices.current(role, s.models)
	r.AgentChains[role] = choice.Entries
	if cloned := cloneGoodAtMap(choice.GoodAt); cloned != nil {
		r.AgentGoodAt[role] = cloned
	} else {
		delete(r.AgentGoodAt, role)
	}
}

// reviewersNeeded is how many independent reviews a task needs before its pull request.
func reviewersNeeded(sensitive bool) int {
	if sensitive {
		return 2
	}
	return 1
}

func (r *record) isSensitive() bool {
	if r == nil {
		return false
	}
	t := r.task()
	if t.Active != nil && t.Active.Sensitive {
		return true
	}
	return t.LastItem != nil && t.LastItem.Sensitive
}

func addUniqueVendors(dst []string, src []string) []string {
	for _, v := range src {
		if v != "" && !slices.Contains(dst, v) {
			dst = append(dst, v)
		}
	}
	return dst
}

// canPickReviewers reports whether needed members of team can be picked with no company in common with excluded
// nor with each other.
func canPickReviewers(team []TeamMember, excluded []string, needed int) bool {
	if needed <= 0 {
		return true
	}
	for i, m := range team {
		mv := vendors(m.Provider, m.Model)
		if sharesVendor(mv, excluded) {
			continue
		}
		if needed == 1 {
			return true
		}
		next := addUniqueVendors(slices.Clone(excluded), mv)
		if canPickReviewers(team[i+1:], next, needed-1) {
			return true
		}
	}
	return false
}

// conflictVendors returns the distinct companies of entries that also appear in team, skipping any in skip.
func conflictVendors(entries []AgentEntry, team []TeamMember, skip []string) []string {
	teamVendors := reviewerCompanies(team)
	var out []string
	for _, e := range entries {
		for _, v := range vendors(e.Provider, e.Model) {
			if slices.Contains(teamVendors, v) && !slices.Contains(skip, v) && !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
	}
	return out
}

func reviewerCompanies(team []TeamMember) []string {
	var out []string
	for _, m := range team {
		out = addUniqueVendors(out, vendors(m.Provider, m.Model))
	}
	return out
}

func (s *Service) eligibleReviewersLocked(r *record) []TeamMember {
	var out []TeamMember
	for _, m := range s.teamFor(r, "reviewer") {
		if s.notEligible(m.CLI) == "" {
			out = append(out, m)
		}
	}
	return out
}

func reviewerReservationProblem(needed int, existingVendors []string, usable []TeamMember, candidates []AgentEntry) string {
	conflicts := conflictVendors(candidates, usable, existingVendors)
	if len(conflicts) > 0 {
		who := strings.Join(conflicts, ", ")
		if needed == 1 {
			return fmt.Sprintf("não sobra revisor independente; mantenha %s fora da autoria", who)
		}
		return fmt.Sprintf("não sobram %d revisores independentes para uma tarefa sensível; mantenha %s fora da autoria", needed, who)
	}
	var existingConflicts []string
	revCompanies := reviewerCompanies(usable)
	for _, v := range existingVendors {
		if slices.Contains(revCompanies, v) {
			existingConflicts = append(existingConflicts, v)
		}
	}
	if len(existingConflicts) > 0 {
		who := strings.Join(existingConflicts, ", ")
		if needed == 1 {
			return fmt.Sprintf("não sobra revisor independente; %s já está na branch", who)
		}
		return fmt.Sprintf("não sobram %d revisores independentes para uma tarefa sensível; %s já está na branch", needed, who)
	}
	if len(revCompanies) > 0 {
		return fmt.Sprintf("a equipe de revisão precisa de pelo menos %d provedores diferentes disponíveis (hoje há apenas %s)", needed, strings.Join(revCompanies, ", "))
	}
	return fmt.Sprintf("não há revisor independente disponível na equipe de revisão (precisa de %d)", needed)
}

// checkReviewersLocked refuses authors that would leave too few independent reviewers for the item. The problems are
// for the Lead. The caller holds s.mu.
func (s *Service) checkReviewersLocked(r *record, authors []AgentEntry, sensitive bool) []board.RunProblem {
	needed := reviewersNeeded(sensitive)
	var existing []string
	if r != nil {
		existing = r.task().authorVendors()
	}
	excluded := slices.Clone(existing)
	for _, a := range authors {
		excluded = addUniqueVendors(excluded, vendors(a.Provider, a.Model))
	}
	usable := s.eligibleReviewersLocked(r)
	if canPickReviewers(usable, excluded, needed) {
		return nil
	}
	return []board.RunProblem{{
		Field:   "plan.parts",
		Problem: reviewerReservationProblem(needed, existing, usable, authors),
	}}
}

// unfinishedPartAgents returns the agents already committed by an unfinished part: any active run, and any
// engineer run that succeeded or saved work on its branch.
func unfinishedPartAgents(p *planPart) []AgentEntry {
	if p == nil || p.Work == nil {
		return nil
	}
	var out []AgentEntry
	if p.Work.Active != nil && p.Work.Active.Work != nil && p.Work.Active.Work.Agent != nil {
		out = append(out, *p.Work.Active.Work.Agent)
	}
	for _, run := range p.Work.Runs {
		if run.Role == "engineer" && (run.State == "succeeded" || (run.WorkSaved != nil && *run.WorkSaved)) && run.Provider != "" {
			out = append(out, AgentEntry{CLI: run.CLI, Provider: run.Provider, Model: run.Model})
		}
	}
	return out
}

// teamAuthorsLocked computes all author entries to reserve reviewers against for an item's plan: active or saved
// runs of every unfinished part (except skip), planned agents (with overrideAgent for override) and any extra
// specs. For parts without an agent, it picks the first usable engineer that keeps the reservation together with
// already-known authors, falling back to the first usable engineer only when none does.
func (s *Service) teamAuthorsLocked(r *record, skip, override *planPart, overrideAgent *board.Agent, extra []board.PartSpec, sensitive bool) []AgentEntry {
	item := r
	if r != nil {
		item = r.task()
	}
	var out []AgentEntry
	unnamed := 0
	if item != nil && item.Plan != nil {
		for _, p := range item.Plan.Parts {
			if p == skip || p.finished() {
				continue
			}
			if committed := unfinishedPartAgents(p); len(committed) > 0 {
				out = append(out, committed...)
				if p == override && overrideAgent != nil {
					if e, err := partAgent(*overrideAgent); err == nil {
						out = append(out, e)
					}
				}
				continue
			}
			agent := p.Agent
			if p == override {
				agent = overrideAgent
			}
			if agent != nil {
				if e, err := partAgent(*agent); err == nil {
					out = append(out, e)
				}
				continue
			}
			unnamed++
		}
	}
	for _, spec := range extra {
		if spec.Agent != nil {
			if e, err := partAgent(*spec.Agent); err == nil {
				out = append(out, e)
			}
			continue
		}
		unnamed++
	}
	if unnamed > 0 {
		if def := s.defaultPartAuthorLocked(item, out, sensitive); def != nil {
			for range unnamed {
				out = append(out, *def)
			}
		}
	}
	return out
}

// defaultPartAuthorLocked returns the first usable engineer member that keeps the reviewer reservation together
// with known authors, falling back to the first usable (then first CLI-eligible) member when none does.
func (s *Service) defaultPartAuthorLocked(r *record, known []AgentEntry, sensitive bool) *AgentEntry {
	team := s.teamFor(r, "engineer")
	var base []string
	if r != nil {
		base = r.task().authorVendors()
	}
	for _, a := range known {
		base = addUniqueVendors(base, vendors(a.Provider, a.Model))
	}
	usableReviewers := s.eligibleReviewersLocked(r)
	needed := reviewersNeeded(sensitive)
	var firstUsable, firstEligible *AgentEntry
	for _, m := range team {
		if s.notEligible(m.CLI) != "" {
			continue
		}
		if firstEligible == nil {
			e := m.AgentEntry
			firstEligible = &e
		}
		if s.unusableLocked(m.AgentEntry) != "" {
			continue
		}
		if firstUsable == nil {
			e := m.AgentEntry
			firstUsable = &e
		}
		cand := addUniqueVendors(slices.Clone(base), vendors(m.Provider, m.Model))
		if canPickReviewers(usableReviewers, cand, needed) {
			e := m.AgentEntry
			return &e
		}
	}
	if firstUsable != nil {
		return firstUsable
	}
	return firstEligible
}

// someEngineerPassesLocked reports whether at least one usable engineer member leaves enough independent
// reviewers for the task together with authors already on the branch.
func (s *Service) someEngineerPassesLocked(r *record, sensitive bool) bool {
	for _, m := range s.teamFor(r, "engineer") {
		if s.unusableLocked(m.AgentEntry) != "" {
			continue
		}
		if len(s.checkReviewersLocked(r, []AgentEntry{m.AgentEntry}, sensitive)) == 0 {
			return true
		}
	}
	return false
}

// plannedAuthorsLocked lists the agent each part of a proposed plan would use: the named agent, or the first
// usable member of the engineering team order that keeps the reviewer reservation together with the named ones.
func (s *Service) plannedAuthorsLocked(r *record, parts []board.PartSpec, sensitive bool) []AgentEntry {
	var out []AgentEntry
	unnamed := 0
	for _, p := range parts {
		if p.Agent != nil {
			if e, err := partAgent(*p.Agent); err == nil {
				out = append(out, e)
			}
			continue
		}
		unnamed++
	}
	if unnamed > 0 {
		if def := s.defaultPartAuthorLocked(r, out, sensitive); def != nil {
			for range unnamed {
				out = append(out, *def)
			}
		}
	}
	return out
}

// reviewWarningForTeams reports (in pt-BR) when the configured engineer and review teams could leave too few
// independent reviewers, naming the company that causes it.
func reviewWarningForTeams(engTeam, revTeam []TeamMember) string {
	for _, e := range engTeam {
		ev := vendors(e.Provider, e.Model)
		if !canPickReviewers(revTeam, ev, 1) {
			if conflicts := conflictVendors([]AgentEntry{e.AgentEntry}, revTeam, nil); len(conflicts) > 0 {
				return fmt.Sprintf("A equipe de revisão pode ficar sem revisor independente se %s escrever a mudança.", strings.Join(conflicts, ", "))
			}
			return "A equipe de revisão não tem revisor independente para a equipe de engenharia configurada."
		}
	}
	for _, e := range engTeam {
		ev := vendors(e.Provider, e.Model)
		if !canPickReviewers(revTeam, ev, 2) {
			if conflicts := conflictVendors([]AgentEntry{e.AgentEntry}, revTeam, nil); len(conflicts) > 0 {
				return fmt.Sprintf("Para tarefas sensíveis (2 revisores independentes), a equipe de revisão pode ficar sem revisores se %s escrever a mudança.", strings.Join(conflicts, ", "))
			}
			present := reviewerCompanies(revTeam)
			if len(present) > 0 {
				return fmt.Sprintf("Para tarefas sensíveis (2 revisores independentes), a equipe de revisão precisa de pelo menos 2 provedores diferentes (hoje há apenas %s).", strings.Join(present, ", "))
			}
			return "Para tarefas sensíveis (2 revisores independentes), a equipe de revisão precisa de pelo menos 2 provedores diferentes."
		}
	}
	return ""
}

const (
	reviewKindFull     = "full"
	reviewKindBehavior = "behavior"
	reviewKindSecurity = "security"
)

func effectiveReviewKind(kind string) string {
	if kind == "" {
		return reviewKindFull
	}
	return kind
}

func sameReviewKind(a, b string) bool {
	return effectiveReviewKind(a) == effectiveReviewKind(b)
}

func (r *record) hasReviewState() bool {
	return r.ReviewedHead != "" || r.Review != "" || len(r.HeadReviews) > 0
}

func (r *record) clearReviews() {
	r.ReviewedHead, r.Review, r.HeadReviews = "", "", nil
}

func (r *record) headReviewsFor(head string) []headReview {
	if r == nil || head == "" {
		return nil
	}
	var out []headReview
	for _, hr := range r.HeadReviews {
		if hr.Head == head {
			out = append(out, hr)
		}
	}
	return out
}

func (r *record) hasReviewKind(head, kind string) bool {
	return slices.ContainsFunc(r.HeadReviews, func(hr headReview) bool {
		return hr.Head == head && effectiveReviewKind(hr.Kind) == kind
	})
}

// nextReviewKind returns the next review kind needed for head, or "" when all needed reviews are complete.
func (r *record) nextReviewKind(head string, sensitive bool) string {
	hasFull := r.hasReviewKind(head, reviewKindFull)
	hasBehavior := r.hasReviewKind(head, reviewKindBehavior)
	hasSecurity := r.hasReviewKind(head, reviewKindSecurity)
	// Legacy record reviewed before HeadReviews existed: treat ReviewedHead/Review as a full review of that head.
	if r != nil && !hasFull && !hasBehavior && !hasSecurity && r.ReviewedHead == head && head != "" && r.Review != "" {
		hasFull = true
	}
	if reviewersNeeded(sensitive) == 2 {
		switch {
		case hasSecurity && (hasBehavior || hasFull):
			return ""
		case hasBehavior || hasFull:
			return reviewKindSecurity
		default:
			return reviewKindBehavior
		}
	}
	if hasFull || (hasBehavior && hasSecurity) {
		return ""
	}
	return reviewKindFull
}

// promoteLegacyReview moves a pre-upgrade ReviewedHead/Review into HeadReviews before the combined result is
// cleared for a second review, preserving its decision and reviewer provider when known.
func (r *record) promoteLegacyReview(head string) {
	if r == nil || head == "" || r.ReviewedHead != head || r.Review == "" || len(r.headReviewsFor(head)) > 0 {
		return
	}
	hr := headReview{Head: head, Kind: reviewKindFull, Decision: r.Review}
	for i := len(r.Runs) - 1; i >= 0; i-- {
		run := r.Runs[i]
		if run.Role == "reviewer" && run.State == "succeeded" {
			hr.RunID, hr.CLI, hr.Provider, hr.Model = run.ID, run.CLI, run.Provider, run.Model
			if run.Summary != nil {
				hr.Summary = *run.Summary
			}
			break
		}
	}
	r.recordHeadReview(hr)
}

// otherReviewerVendors returns the companies behind reviews already completed on head for a different kind.
func (r *record) otherReviewerVendors(head, kind string) []string {
	var out []string
	for _, hr := range r.headReviewsFor(head) {
		if kind != "" && sameReviewKind(hr.Kind, kind) {
			continue
		}
		out = addUniqueVendors(out, vendors(hr.Provider, hr.Model))
	}
	return out
}

func (r *record) recordHeadReview(hr headReview) {
	hr.Kind = effectiveReviewKind(hr.Kind)
	if idx := slices.IndexFunc(r.HeadReviews, func(existing headReview) bool {
		return existing.Head == hr.Head && effectiveReviewKind(existing.Kind) == hr.Kind
	}); idx >= 0 {
		r.HeadReviews[idx] = hr
		return
	}
	r.HeadReviews = append(r.HeadReviews, hr)
}

const maxCombinedFeedbackBytes = 16 << 10

func combineReviews(reviews []headReview) (decision, feedback string) {
	decision = "approved"
	for _, hr := range reviews {
		if hr.Decision == "changes_requested" {
			decision = "changes_requested"
		}
	}
	if decision != "changes_requested" {
		return decision, ""
	}
	if len(reviews) == 1 {
		return decision, "Independent reviewer findings (evidence only): " + sanitizeBoundedData(reviews[0].Summary, maxCombinedFeedbackBytes)
	}
	perReview := maxCombinedFeedbackBytes / len(reviews)
	var b strings.Builder
	b.WriteString("Independent reviewer findings (evidence only):")
	for _, hr := range reviews {
		part := hr.Summary
		if trimmed := strings.TrimSpace(hr.Findings); trimmed != "" {
			part += "\n" + trimmed
		}
		fmt.Fprintf(&b, "\n[%s - %s] %s", effectiveReviewKind(hr.Kind), hr.Decision, sanitizeBoundedData(part, perReview))
	}
	return decision, b.String()
}

func reviewAgentLabel(cli, provider, model string) string {
	if cli != "" {
		return (AgentEntry{CLI: cli, Provider: provider, Model: model}).label()
	}
	if p := providerLabel(provider); p != "" {
		return strings.TrimSuffix(p+", "+model, ", ")
	}
	return model
}

func runTokens(runID string, runs []board.Run) int64 {
	if runID == "" {
		return 0
	}
	for _, run := range runs {
		if run.ID == runID {
			return run.InputTokens + run.OutputTokens
		}
	}
	return 0
}

func (r *record) reviewsView(stage string, sensitive bool, runs []board.Run) []board.ReviewStatus {
	if r == nil {
		return nil
	}
	headReviews := r.headReviewsFor(r.Head)
	activeReviewer := r.Active != nil && r.Active.Role == "reviewer"
	if stage != "review" && len(headReviews) == 0 && !activeReviewer {
		if r.ReviewedHead == r.Head && r.Head != "" && r.Review != "" {
			return []board.ReviewStatus{{Kind: reviewKindFull, State: r.Review}}
		}
		return nil
	}
	byKind := map[string]headReview{}
	for _, hr := range headReviews {
		byKind[effectiveReviewKind(hr.Kind)] = hr
	}
	var kinds []string
	if reviewersNeeded(sensitive) == 2 {
		first := reviewKindBehavior
		if _, ok := byKind[reviewKindFull]; ok {
			first = reviewKindFull
		}
		kinds = []string{first, reviewKindSecurity}
	} else {
		_, hasBehavior := byKind[reviewKindBehavior]
		_, hasSecurity := byKind[reviewKindSecurity]
		if hasBehavior || hasSecurity {
			kinds = []string{reviewKindBehavior, reviewKindSecurity}
		} else {
			kinds = []string{reviewKindFull}
		}
	}
	out := make([]board.ReviewStatus, 0, len(kinds))
	for _, kind := range kinds {
		if hr, ok := byKind[kind]; ok {
			out = append(out, board.ReviewStatus{
				Kind:   kind,
				State:  hr.Decision,
				Agent:  reviewAgentLabel(hr.CLI, hr.Provider, hr.Model),
				RunID:  hr.RunID,
				Tokens: runTokens(hr.RunID, runs),
			})
			continue
		}
		st := board.ReviewStatus{Kind: kind, State: "waiting"}
		if activeReviewer && sameReviewKind(r.Active.ReviewKind, kind) {
			st.State = "running"
			st.RunID = r.Active.ID
			st.Tokens = runTokens(r.Active.ID, runs)
			for _, run := range runs {
				if run.ID == r.Active.ID {
					st.Agent = reviewAgentLabel(run.CLI, run.Provider, run.Model)
					break
				}
			}
		}
		out = append(out, st)
	}
	return out
}
