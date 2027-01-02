package dispatch

import (
	"context"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

// planFlow hands the work of an approved plan to the parts. handled means the single Engineer of the item does
// nothing now. The item is in Pronto or Em desenvolvimento and its approval was just checked.
func (s *Service) planFlow(ctx context.Context, c card, r *record, base string) (handled bool, err error) {
	if !s.agentMode() {
		if r.planning() {
			return true, s.block(ctx, c, r, reasonPlanNeedsRuntime)
		}
		return false, nil
	}
	if s.reconcilePendingPlanDigest(c.issue.Body, r) {
		if err := s.save(); err != nil {
			return false, err
		}
	}
	plan, err := approvedPlan(c.issue.Body, r.PlanDigest)
	if err != nil {
		return false, err
	}
	current := r.Plan != nil && r.Plan.Digest == r.PlanDigest
	switch {
	case current && r.Plan.Done:
		// Adjustments after the join use one Engineer on the task branch.
		return false, nil
	case current:
		if c.item.Stage == "ready" && !s.isProjectPausedLocked(c.repo) {
			return true, s.labels(ctx, c, "in-progress", nil, nil)
		}
		return true, nil
	case plan == nil && !r.planning():
		return false, nil
	}
	if r.busy() || s.isProjectPausedLocked(c.repo) {
		return true, nil
	}
	if r.Plan != nil {
		r.retirePlan(c.issue.Number)
		if err := s.save(); err != nil {
			return true, err
		}
	}
	// The new parts may have the names of the old ones: their branches go first.
	if len(r.DeleteBranches) > 0 {
		if err := s.deleteBranches(ctx, c, r); err != nil {
			return true, err
		}
	}
	if plan == nil {
		return false, nil
	}
	if c.item.Stage == "ready" && !s.canStart() {
		return true, s.wait(r)
	}
	if base == "" {
		if base, err = s.g.defaultBranch(ctx, c.repo); err != nil {
			return true, err
		}
	}
	next := &taskPlan{Contract: plan.Contract, Digest: r.PlanDigest, Warnings: planWarnings(plan.Parts), Head: r.UnpublishedHead}
	if next.Head == "" {
		next.Head = r.Head
	}
	// A task branch that exists is where the parts start. Otherwise it starts from the default branch.
	next.Pushed = next.Head != ""
	if !next.Pushed {
		ck, remove, err := s.tempCheckout(ctx, c.repo)
		defer remove()
		if err != nil {
			return true, err
		}
		token, err := s.g.token(ctx, c.repo)
		if err != nil {
			return true, err
		}
		if next.Head, err = ck.remote(ctx, token, base); err != nil {
			return true, err
		}
		if next.Head == "" {
			return true, s.block(ctx, c, r, reasonBranch)
		}
		next.Base = next.Head
		// Saved before the branch is pushed, so that a restart knows the branch is the factory's.
		r.UnpublishedHead = next.Head
		if r.InitialBase == "" {
			r.InitialBase = next.Head
		}
	}
	if r.Pull != 0 {
		p, err := s.g.findPull(ctx, c.repo, branch(c.issue.Number), base, s.cfg.AppBot)
		if err != nil {
			return true, err
		}
		if err := s.ensureDraft(ctx, c.repo, p, r); err != nil {
			return true, err
		}
	}
	for _, spec := range plan.Parts {
		p := &planPart{PartSpec: spec, Work: &record{AgentChains: map[string][]AgentEntry{}}}
		p.set(board.PartWaiting)
		if spec.Agent != nil {
			p.prefer(*spec.Agent, s.chainFor(r, "engineer"))
		}
		next.Parts = append(next.Parts, p)
	}
	r.Plan = next
	r.LeadDone = true
	r.link()
	if err := s.save(); err != nil {
		return true, err
	}
	s.phaseWake = true
	if c.item.Stage == "ready" {
		return true, s.labels(ctx, c, "in-progress", nil, nil)
	}
	return true, nil
}

// prefer puts the agent of the plan, or of the Lead, ahead of the configured order.
func (p *planPart) prefer(agent board.Agent, configured []AgentEntry) {
	entry := AgentEntry{agent.CLI, agent.Provider, agent.Model}
	chain := []AgentEntry{entry}
	for _, e := range configured {
		if e != entry {
			chain = append(chain, e)
		}
	}
	p.Agent = &agent
	if p.Work.AgentChains == nil {
		p.Work.AgentChains = map[string][]AgentEntry{}
	}
	p.Work.AgentChains["engineer"] = chain
}
