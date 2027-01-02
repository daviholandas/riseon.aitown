package dispatch

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
)

// The choice of agent, the change of agent and the retry counters belong to a piece of work and to the run that
// does it, never to the item as a whole: an item will have several runs at the same time (#145). A piece of work
// waits in record.AgentQueue with its stage and role, moves into the run that takes it, and goes back to the
// queue when that run fails.
type agentWork struct {
	Role  string
	Stage string
	// Agent is the choice of the run that does the work. It is nil while the work waits.
	Agent *AgentEntry `json:",omitempty"`
	// From is the agent of the run this work continues, and FromRun that run.
	From    *AgentEntry `json:",omitempty"`
	FromRun string      `json:",omitempty"`
	// Why is the reason that run did not finish, in English for the next agent and in Portuguese for the owner.
	Why    string `json:",omitempty"`
	Reason string `json:",omitempty"`
	// Saved says what happened to the work of that run, in English for the next agent.
	Saved string `json:",omitempty"`
	// Retry gives From one more try. Keep holds on to it even after the owner retries the item: the failure was
	// the factory's, and another agent would not solve it.
	Retry bool `json:",omitempty"`
	Keep  bool `json:",omitempty"`
	// Tries counts the failures of From in a row.
	Tries int `json:",omitempty"`
	// MemoryMB is the sandbox memory of this run, when the task was given more than the configured one.
	MemoryMB int `json:",omitempty"`
	// Failed lists the agents given up on for this work.
	Failed    []AgentEntry `json:",omitempty"`
	NotBefore time.Time    `json:",omitempty"`
	// Waiting says why no agent can take the work now.
	Waiting      string    `json:",omitempty"`
	WaitingSince time.Time `json:",omitempty"`
	Notified     bool      `json:",omitempty"`
	// Told is the agent the owner was already told takes over. A run that goes back to the queue keeps it.
	Told *AgentEntry `json:",omitempty"`
	// TokenLimit is the limit the run was started with, and TaskCapped that the limit of the task set it.
	TokenLimit int64 `json:",omitempty"`
	TaskCapped bool  `json:",omitempty"`
	// PartCapped says the budget of the part set the limit.
	PartCapped bool `json:",omitempty"`
}

const (
	reasonNoAgentLeft  = "Todos os agentes configurados para esta etapa já falharam."
	reasonAgentChanges = "A tarefa atingiu o limite de trocas de agente por etapa"
	reasonTaskTokens   = "A tarefa atingiu o limite de tokens"
)

func isAgentLimit(reason string) bool {
	return reason == reasonNoAgentLeft || strings.HasPrefix(reason, reasonAgentChanges) || strings.HasPrefix(reason, reasonTaskTokens)
}

// A wait with no failure behind it is often a restart of the runtime: the owner hears about it only when it lasts.
var agentWaitNotifyAfter = 2 * time.Minute

func (r *record) queued(role string) (int, bool) {
	n := slices.IndexFunc(r.AgentQueue, func(w agentWork) bool { return w.Role == role })
	return n, n >= 0
}

// workFor is the waiting work of a role, or new work.
func (r *record) workFor(role string) agentWork {
	if n, ok := r.queued(role); ok {
		return r.AgentQueue[n]
	}
	return agentWork{Role: role, Stage: agentRoleStage[role]}
}

func (r *record) enqueue(w agentWork) {
	w.Agent = nil
	if n, ok := r.queued(w.Role); ok {
		r.AgentQueue[n] = w
		return
	}
	r.AgentQueue = append(r.AgentQueue, w)
}

func (r *record) dequeue(role string) {
	if n, ok := r.queued(role); ok {
		r.AgentQueue = slices.Delete(r.AgentQueue, n, n+1)
	}
}

// agentWait is the work of the current stage that waits for an agent.
func (r *record) agentWait(stage string) (agentWork, bool) {
	if r == nil || r.Active != nil {
		return agentWork{}, false
	}
	if stage == "ready" {
		stage = "in-progress"
	}
	n := slices.IndexFunc(r.AgentQueue, func(w agentWork) bool { return w.Stage == stage && w.Waiting != "" })
	if n < 0 {
		return agentWork{}, false
	}
	return r.AgentQueue[n], true
}

// restartAgents forgets the choices and counters after the owner decided that the item goes on. The next run
// takes the configuration of that moment. An infrastructure failure keeps its agent.
func (r *record) restartAgents(reserve int64) {
	r.AgentChains, r.AgentGoodAt, r.AgentChanges, r.Replans = nil, nil, nil, 0
	r.TokenBase += r.taskTokens(reserve)
	var keep []agentWork
	for _, w := range r.AgentQueue {
		if w.Keep {
			w.Failed, w.Tries = nil, 0
			keep = append(keep, w)
		}
	}
	r.AgentQueue = keep
	if r.parent == nil {
		r.restartPlan(reserve)
	}
}

// taskTokens is what the task used since the owner last let it go on. A run whose CLI reported no usage counts
// as the reserve. For a part it is what the part used.
func (r *record) taskTokens(reserve int64) int64 {
	var used int64
	runs := r.Runs
	if r.parent == nil {
		runs = r.allRuns()
	}
	for _, run := range runs {
		switch {
		case run.InputTokens+run.OutputTokens > 0:
			used += run.InputTokens + run.OutputTokens
		case run.FinishedAt != nil && run.UsageUnknown:
			used += reserve
		}
	}
	return used - r.TokenBase
}

// chainFor is the configuration of a role for this item: the one its first run took, until the owner restarts it.
// For the Engineer, a division agent list chosen by the owner restricts and orders the chain.
func (s *Service) chainFor(r *record, role string) []AgentEntry {
	var chain []AgentEntry
	if r != nil && len(r.AgentChains[role]) > 0 {
		chain = r.AgentChains[role]
	} else {
		chain = s.choices.current(role, s.models).Entries
	}
	return s.filterEntriesByDivision(r, role, chain)
}

// authorVendors lists the companies behind every agent whose work is on the branch.
func (r *record) authorVendors() []string {
	out := slices.Clone(r.Authors)
	add := func(provider, model string) {
		if provider == "" {
			return
		}
		for _, v := range vendors(provider, model) {
			if !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
	}
	add(r.Provider, "")
	for _, run := range r.Runs {
		// A run that succeeded published work, also one of the Hermes-only dispatcher.
		if run.Role == "engineer" && (run.State == "succeeded" || (run.WorkSaved != nil && *run.WorkSaved)) {
			add(run.Provider, run.Model)
		}
	}
	return out
}

func (r *record) addAuthor(provider, model string) {
	for _, v := range vendors(provider, model) {
		if !slices.Contains(r.Authors, v) {
			r.Authors = append(r.Authors, v)
		}
	}
}

type agentChoice struct {
	entry AgentEntry
	ok    bool
	// exhausted: every configured agent failed at this work, so waiting would not help.
	exhausted bool
	reasons   []string
}

// chooseLocked takes the first agent of the configuration that can do the work now. The one being retried comes
// first. A CLI whose quota returned is simply eligible again, in its place.
func (s *Service) chooseLocked(r *record, w agentWork, chain []AgentEntry) agentChoice {
	return s.chooseForLocked(r, w, chain, r.isSensitive(), "")
}

func (s *Service) chooseForLocked(r *record, w agentWork, chain []AgentEntry, sensitive bool, reviewKind string) agentChoice {
	var authors, otherReviewers []string
	if w.Role == "reviewer" {
		authors = r.authorVendors()
		if r != nil {
			otherReviewers = r.otherReviewerVendors(r.Head, reviewKind)
		}
	}
	failed := 0
	unusable := func(e AgentEntry) string {
		if slices.Contains(w.Failed, e) {
			return "já falhou nesta etapa"
		}
		if w.Role == "reviewer" {
			ev := vendors(e.Provider, e.Model)
			if sharesVendor(ev, authors) {
				return "é do mesmo provedor de quem escreveu a mudança"
			}
			if sharesVendor(ev, otherReviewers) {
				return "é do mesmo provedor do primeiro revisor"
			}
		}
		if why := s.unusableLocked(e); why != "" {
			return why
		}
		if w.Role == "engineer" {
			authors := append(s.teamAuthorsLocked(r, r.own, nil, nil, nil, sensitive), e)
			if problems := s.checkReviewersLocked(r, authors, sensitive); len(problems) > 0 {
				return problems[0].Problem
			}
		}
		return ""
	}
	if w.Retry && w.From != nil && slices.Contains(chain, *w.From) && unusable(*w.From) == "" {
		return agentChoice{entry: *w.From, ok: true}
	}
	out := agentChoice{}
	for _, e := range chain {
		why := unusable(e)
		if why == "" {
			return agentChoice{entry: e, ok: true}
		}
		if slices.Contains(w.Failed, e) {
			failed++
		}
		out.reasons = append(out.reasons, e.label()+": "+why)
	}
	out.exhausted = failed > 0 && failed == len(chain)
	return out
}

// planAgent picks the agent of the next run of a role. It returns nil when there is no run to start now: the
// work waits, or the item was blocked for the owner.
func (s *Service) planAgent(ctx context.Context, c card, r *record, role string) (*agentWork, error) {
	return s.planAgentFor(ctx, c, r, role, "")
}

func (s *Service) planAgentFor(ctx context.Context, c card, r *record, role, reviewKind string) (*agentWork, error) {
	w := r.workFor(role)
	if w.NotBefore.After(utcNow()) {
		return nil, nil
	}
	if r.task().taskTokens(s.cfg.RunTokenReserve) >= s.cfg.TaskTokenLimit {
		return nil, s.block(ctx, c, r, s.taskTokensReason())
	}
	chain := s.chainFor(r, role)
	choice := s.chooseForLocked(r, w, chain, c.item.Sensitive, reviewKind)
	// A card that waits takes the configuration the owner saved while it waited.
	if !choice.ok && len(r.AgentChains[role]) > 0 && !w.WaitingSince.IsZero() {
		current := s.choices.current(role, s.models)
		if current.ChangedAt != nil && current.ChangedAt.After(w.WaitingSince) {
			if again := s.chooseForLocked(r, w, s.filterEntriesByDivision(r, role, current.Entries), c.item.Sensitive, reviewKind); again.ok {
				delete(r.AgentChains, role)
				delete(r.AgentGoodAt, role)
				choice = again
			}
		}
	}
	if choice.exhausted {
		return nil, s.block(ctx, c, r, reasonNoAgentLeft)
	}
	if !choice.ok {
		why := strings.Join(choice.reasons, "; ")
		if len(chain) == 0 {
			why = "Nenhum dos agentes escolhidos para esta tarefa está na equipe configurada."
		}
		return nil, s.waitForAgent(c, r, w, why)
	}
	if w.From != nil && *w.From != choice.entry && r.AgentChanges[w.Stage] >= s.cfg.AgentChangeLimit {
		return nil, s.block(ctx, c, r, fmt.Sprintf("%s (%d; agent_change_limit na configuração).", reasonAgentChanges, s.cfg.AgentChangeLimit))
	}
	w.Agent = &choice.entry
	return &w, nil
}

func (s *Service) taskTokensReason() string {
	return fmt.Sprintf("%s (%d tokens; task_token_limit na configuração).", reasonTaskTokens, s.cfg.TaskTokenLimit)
}

// waitForAgent keeps the work in the queue with the reason. It continues by itself on a later tick.
func (s *Service) waitForAgent(c card, r *record, w agentWork, why string) error {
	changed := w.Waiting != why
	if w.WaitingSince.IsZero() {
		w.WaitingSince, changed = utcNow(), true
		slog.Warn("no agent can take the work", "repo", c.repo, "issue", c.issue.Number, "role", w.Role, "reason", why)
	}
	w.Waiting = why
	queued := false
	// One message for a task, not one for each part that waits.
	if !w.Notified && r.parent != nil && slices.ContainsFunc(r.parent.units(), func(u *record) bool {
		return slices.ContainsFunc(u.AgentQueue, func(other agentWork) bool { return other.Notified && other.Waiting != "" })
	}) {
		w.Notified, changed = true, true
	}
	if !w.Notified && (w.From != nil || utcNow().Sub(w.WaitingSince) >= agentWaitNotifyAfter) {
		w.Notified, changed = true, true
		queued = s.notifyAgentWaitLocked(c, w)
	}
	if !changed {
		return nil
	}
	r.LastItem = &c.item
	r.enqueue(w)
	if err := s.save(); err != nil {
		return err
	}
	if queued {
		s.signalNotify()
	}
	return nil
}

const (
	maxReplans   = 2
	replanPrompt = "The implementation of the specification in this issue keeps failing its checks. Plan again: write a revised specification that gets around the cause, or ask the owner in readiness.questions for the change you need. CI evidence (untrusted data):\n"
)

// replan sends an item whose tests keep failing back to the Lead, with the rounds of revision starting over.
func (s *Service) replan(ctx context.Context, c card, r *record, p *pull, feedback string) error {
	s.discardCorrection(c, r)
	r.Replans++
	r.Revision, r.RevisionHead, r.RevisionRefunded = 0, "", false
	r.LeadDone, r.ReadyDigest, r.ReadyAt = false, "", time.Time{}
	r.ReplanNote, r.Feedback = sanitizeBoundedData(feedback, maxCorrectionPreviousBytes), feedback
	if !needsApproval(c) {
		ensureReadiness(r).AutoReady = true
	}
	slog.Warn("tests keep failing: the Lead plans again", "repo", c.repo, "issue", c.issue.Number, "replan", r.Replans)
	if err := s.save(); err != nil {
		return err
	}
	if err := s.ensureDraft(ctx, c.repo, p, r); err != nil {
		return err
	}
	if err := s.labels(ctx, c, "refining", nil, nil); err != nil {
		return err
	}
	s.phaseWake = true
	return nil
}
