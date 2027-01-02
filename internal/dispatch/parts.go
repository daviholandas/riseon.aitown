package dispatch

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

// The parts of a task (docs/v2/orchestration.md). advanceWithHealth starts a plan; tickParts drives it: the runs
// of the parts and of the Lead turns, then the state of each plan, then what waits in the queue of all items.

const (
	reasonPartsFailed      = "Há partes paradas que o Lead não resolveu"
	reasonLeadStuck        = "O Lead respondeu três vezes seguidas sem mudar nada no plano."
	reasonNoLead           = "Nenhum Lead pode decidir sobre as partes da tarefa."
	reasonPlanNeedsRuntime = "A tarefa está dividida em partes e o runtime de agentes não está configurado."
	reasonPartTokens       = "A parte usou todo o orçamento de tokens dela."

	maxPartReturns = 3
	maxIdleTurns   = 3
)

// crashPoint marks the end of a step that changed GitHub. Tests stop the service there.
var crashPoint = func(string) {}

// taskWide reports a cause that stops the whole task, also when a part or a Lead turn found it.
func taskWide(reason string) bool {
	switch reason {
	case reasonSensitive, reasonSensitivePolicy, reasonBranch, reasonApproval, reasonHistory, reasonTooManyEdits:
		return true
	}
	return strings.HasPrefix(reason, reasonTaskTokens)
}

// unitBlock is what block means for a part and for the Lead turns: the part fails, or no Lead can work. Only a
// cause of the whole task stops the item.
func (s *Service) unitBlock(ctx context.Context, c card, r *record, reason string) error {
	item := r.parent
	r.BlockedReason, r.BlockPending = "", false
	switch {
	case taskWide(reason):
		if err := s.save(); err != nil {
			return err
		}
		return s.block(ctx, c, item, reason)
	case reason == reasonStopped:
		// Someone stopped the run. The work goes back to the queue.
	case reason == reasonInterrupted && r.InfraAutoContinues < infraAutoContinueMax:
		r.InfraAutoContinues++
	case r.own == nil:
		// The stuck rule stops the item when the parts that run have ended.
		r.BlockedReason = reason
	case !r.own.finished():
		item.failPart(r.own, reason)
	}
	return s.save()
}

// failPart ends a part the factory cannot go on with. The Lead hears about it.
func (r *record) failPart(p *planPart, problem string) {
	p.set(board.PartFailed)
	p.Problem = problem
	r.Plan.News = append(r.Plan.News, fmt.Sprintf("Part %s failed.", p.ID))
}

// unitHold says why the runs of the parts cannot go on, or "".
func unitHold(c card, item *record) string {
	switch {
	case c.issue.State != "open" || !c.valid || c.item.Blocked || item.BlockPending || item.Closing != nil:
	case len(c.undetermined) > 0 || item.tamperOpen() || len(unackedTampers(c.tampers, item.TamperAcks)) > 0:
	case c.item.Stage != "in-progress" && c.item.Stage != "ready":
	case item.Plan == nil || item.Plan.Stopped || item.Plan.Replan != "" || item.isReturning():
	default:
		return ""
	}
	return reasonStopped
}

// saveAllowed reports an item whose branches may still receive the work of a stopped run.
func saveAllowed(c card, item *record) bool {
	return c.issue.State == "open" && c.valid && item.Closing == nil && c.item.Stage == "in-progress" &&
		len(c.undetermined) == 0 && !item.tamperOpen() && len(unackedTampers(c.tampers, item.TamperAcks)) == 0
}

// unitControlHold reads the issue again before a run of a part starts and before anything of it is published. It
// only marks the run as stopped: the next tick ends it.
func (s *Service) unitControlHold(ctx context.Context, c card, r *record) (card, error) {
	fresh, err := s.readCard(ctx, c.repo, c.issue.Number)
	if err != nil {
		return c, err
	}
	x := r.Active
	if x.Stopping {
		return fresh, nil
	}
	reason := unitHold(fresh, r.parent)
	if reason == "" && fresh.item.Sensitive && (!x.Sensitive || sensitiveEvent(fresh) != x.SensitiveEvent) {
		reason = reasonApproval
	}
	if reason != "" {
		x.Stopped, r.HaltReason = true, reason
		return fresh, s.save()
	}
	return fresh, nil
}

// stopUnit ends a stopped run of a part or of a Lead turn. The work of a part is saved on its branch first.
func (s *Service) stopUnit(ctx context.Context, c card, r *record) error {
	x := r.Active
	run := &r.Runs[len(r.Runs)-1]
	item := r.parent
	if x.Phase == "running" || x.Phase == "submit" {
		receipt, err := s.runnerFor(x.ID).call(ctx, "DELETE", x.ID, nil)
		if err != nil && !errors.Is(err, errRunnerMissing) {
			return err
		}
		if receipt.State == "queued" || receipt.State == "running" {
			return nil
		}
		if err == nil {
			x.Result = receipt
			s.accountReserve(run, receipt, s.reserveOf(x))
		}
		x.Phase = "returned"
	}
	if pausedRun(c, r) && unitHold(c, item) == "" {
		return s.pauseRun(ctx, c, r)
	}
	x.Stopped = true
	if r.own != nil && x.Join == nil && x.Parent != "" && x.Work != nil && x.Phase != "prepare" && saveAllowed(c, item) {
		x.Phase, x.Stopping = "salvage", true
		if x.Failure == nil {
			x.Failure = &agentFailure{}
		}
		if err := s.save(); err != nil {
			return err
		}
		if _, err := s.saveFailedWork(ctx, c, r, s.checkout(c, x.ID)); err != nil {
			return err
		}
		crashPoint("part-saved")
		if x.Failure.Block != "" {
			if err := s.block(ctx, c, item, x.Failure.Block); err != nil {
				return err
			}
		}
	}
	reason := cmp.Or(r.HaltReason, reasonStopped)
	run.Error = &reason
	return s.finishRun(ctx, c, r, "stopped", "", false, false)
}

type unitRef struct {
	c    card
	item *record
	unit *record
	id   string
}

// tickParts drives every task in parts. It takes s.mu for one step at a time, and prepares checkouts without it,
// so that one part does not hold the others back. It reports progress that deserves another tick.
func (s *Service) tickParts(ctx context.Context, cards []card, tickStart uint64) bool {
	var items []card
	s.mu.Lock()
	for _, c := range cards {
		k := key(c.repo, c.issue.Number)
		r := s.state.data.Items[k]
		if r != nil && s.projects[c.repo].Repo != "" && s.itemEpoch[k] <= tickStart && (r.Plan != nil || r.LeadRec != nil || len(r.DeleteBranches) > 0) {
			items = append(items, c)
		}
	}
	slices.SortStableFunc(items, func(a, b card) int {
		return cmp.Or(cmp.Compare(priorityRank(a.item.Priority), priorityRank(b.item.Priority)), a.issue.Created.Compare(b.issue.Created))
	})
	var active []unitRef
	for _, c := range items {
		r := s.state.data.Items[key(c.repo, c.issue.Number)]
		for _, unit := range r.units()[1:] {
			if unit.Active != nil {
				active = append(active, unitRef{c: c, item: r, unit: unit, id: unit.Active.ID})
			}
		}
	}
	s.phaseWake = false
	s.mu.Unlock()
	if len(items) == 0 {
		return false
	}

	wake := false
	step := func(c card, what string, do func() error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.fatal != nil || s.itemEpoch[key(c.repo, c.issue.Number)] > tickStart {
			return
		}
		s.phaseWake = false
		if err := do(); err != nil {
			slog.Warn("dispatcher "+what+" delayed", "repo", c.repo, "issue", c.issue.Number, "error", err)
		} else if s.phaseWake {
			wake = true
		}
		s.phaseWake = false
	}
	for _, ref := range active {
		if ctx.Err() != nil {
			return false
		}
		step(ref.c, "part", func() error { return s.advanceUnitLocked(ctx, ref) })
	}
	for _, c := range items {
		step(c, "plan", func() error { return s.settlePlan(ctx, c) })
	}
	for _, q := range s.queuedParts(items) {
		step(q.c, "part start", func() error { return s.startPartLocked(ctx, q.c, q.item, q.part) })
	}
	if s.prepareUnits(ctx, items, tickStart) {
		wake = true
	}
	return wake
}

func (s *Service) advanceUnitLocked(ctx context.Context, ref unitRef) error {
	r := ref.unit
	x := r.Active
	if x == nil || x.ID != ref.id {
		return nil
	}
	if x.Stopped || unitHold(ref.c, ref.item) != "" {
		return s.stopUnit(ctx, ref.c, r)
	}
	if x.Phase == "prepare" {
		return nil
	}
	return s.resume(ctx, ref.c, r)
}

type queuedPart struct {
	c    card
	item *record
	part *planPart
}

// queuedParts is the queue of all items: the priority of the item, then the age of the wait.
func (s *Service) queuedParts(items []card) []queuedPart {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []queuedPart
	for _, c := range items {
		r := s.state.data.Items[key(c.repo, c.issue.Number)]
		if !r.planning() || unitHold(c, r) != "" || c.item.Stage != "in-progress" || s.isProjectPausedLocked(c.repo) {
			continue
		}
		for _, p := range r.Plan.Parts {
			if (p.State == board.PartQueued || p.State == board.PartJoining) && p.Work.Active == nil {
				out = append(out, queuedPart{c, r, p})
			}
		}
	}
	slices.SortStableFunc(out, func(a, b queuedPart) int {
		return cmp.Or(cmp.Compare(priorityRank(a.c.item.Priority), priorityRank(b.c.item.Priority)), a.part.UpdatedAt.Compare(b.part.UpdatedAt))
	})
	return out
}

// settleStates moves the parts by what is already known: a run that ended without delivering leaves its part in
// the queue, and a part can start when all it depends on is joined.
func settleStates(r *record) (changed bool) {
	for _, p := range r.Plan.Parts {
		switch p.State {
		case board.PartRunning, board.PartReturned:
			if p.Work.Active == nil {
				p.set(board.PartQueued)
				changed = true
			}
		case board.PartWaiting:
			if !slices.ContainsFunc(p.DependsOn, func(id string) bool {
				dep := r.part(id)
				return dep != nil && dep.State != board.PartJoined
			}) {
				p.set(board.PartQueued)
				changed = true
			}
		}
	}
	return changed
}

// ended reports a task whose branches of parts are not needed any more.
func ended(c card, r *record) bool {
	return r.PullMerged || r.Closed != nil || c.issue.State == "closed"
}

// settlePlan takes one step of a plan that does not start a part.
func (s *Service) settlePlan(ctx context.Context, c card) error {
	r := s.state.data.Items[key(c.repo, c.issue.Number)]
	if r == nil {
		return nil
	}
	s.flushOutbox(ctx, c, r)
	if r.Plan != nil && ended(c, r) && !r.busy() {
		r.retireBranches(c.issue.Number)
	}
	if len(r.DeleteBranches) > 0 && !r.busy() {
		if err := s.deleteBranches(ctx, c, r); err != nil {
			return err
		}
	}
	if !r.planning() {
		return nil
	}
	// The runs of this tick may have blocked the item after the card was read. Its reason stays.
	if r.BlockedReason != "" && !c.item.Blocked {
		fresh, err := s.readCard(ctx, c.repo, c.issue.Number)
		if err != nil {
			return err
		}
		c = fresh
	}
	if slices.Contains([]string{"review", "pull-request", "staging", "done"}, c.item.Stage) && r.Head == r.Plan.Head {
		// The pull request is published: only the label change could have been left to record.
		r.Plan.Done = true
		return s.save()
	}
	if settleStates(r) {
		if err := s.save(); err != nil {
			return err
		}
		s.phaseWake = true
	}
	if r.Plan.Stopped && !r.busy() {
		r.Plan.Stopped = false
		if err := s.save(); err != nil {
			return err
		}
		if c.issue.State == "open" && !c.item.Blocked {
			return s.block(ctx, c, r, reasonStopped)
		}
		return nil
	}
	if r.Plan.Replan != "" {
		return s.replanParts(ctx, c, r)
	}
	if unitHold(c, r) != "" || c.item.Stage != "in-progress" || s.isProjectPausedLocked(c.repo) {
		return nil
	}
	if r.Plan.Idle >= maxIdleTurns {
		if r.busy() {
			return nil
		}
		return s.block(ctx, c, r, reasonLeadStuck)
	}
	if _, err := s.authorizedReady(ctx, c, r); errors.Is(err, errUntrusted) {
		return s.block(ctx, c, r, untrustedReason(err))
	} else if err != nil {
		return err
	}
	if !r.Plan.Pushed {
		return s.pushTaskBranch(ctx, c, r)
	}
	if err := s.joinNext(ctx, c, r); err != nil {
		return err
	}
	if !r.planning() || c.item.Blocked || r.BlockPending {
		return nil
	}
	// What a join just made possible.
	if settleStates(r) {
		if err := s.save(); err != nil {
			return err
		}
		s.phaseWake = true
	}
	if !slices.ContainsFunc(r.Plan.Parts, func(p *planPart) bool { return !p.finished() }) {
		if r.busy() {
			return nil
		}
		return s.finalizePlan(ctx, c, r)
	}
	if s.turnDue(r) {
		if err := s.startTurnLocked(ctx, c, r); err != nil {
			return err
		}
	}
	return s.checkStuck(ctx, c, r)
}

// checkStuck stops the item when nothing can move any more, and says what it waits for.
func (s *Service) checkStuck(ctx context.Context, c card, r *record) error {
	if r.busy() || r.Question != "" || r.BlockPending || c.item.Blocked {
		return nil
	}
	if s.turnDue(r) {
		if r.LeadRec != nil && r.LeadRec.BlockedReason != "" {
			return s.block(ctx, c, r, reasonNoLead)
		}
		// The Lead waits for an agent, a quota or the budget.
		return nil
	}
	var stuck []string
	for _, p := range r.Plan.Parts {
		switch p.State {
		case board.PartQueued, board.PartJoining, board.PartAccepted, board.PartRunning, board.PartReturned:
			return nil
		case board.PartFailed:
			stuck = append(stuck, p.ID)
		}
	}
	if len(stuck) == 0 {
		// Only parts that wait are left, and what they wait for will not be joined.
		for _, p := range r.Plan.Parts {
			if !p.finished() {
				stuck = append(stuck, p.ID)
			}
		}
	}
	if len(stuck) == 0 {
		return nil
	}
	return s.block(ctx, c, r, fmt.Sprintf("%s: %s.", reasonPartsFailed, strings.Join(stuck, ", ")))
}

// replanParts sends the item back to the Lead when no run of the parts is left.
func (s *Service) replanParts(ctx context.Context, c card, r *record) error {
	if r.busy() {
		return nil
	}
	if c.issue.State != "open" || c.item.Blocked {
		return nil
	}
	note := r.Plan.Replan
	if c.item.Stage == "in-progress" {
		r.Replans++
		r.LeadDone, r.ReadyDigest, r.ReadyAt = false, "", time.Time{}
		r.ReplanNote = "You asked for a new plan of this task while its parts were at work. Write the specification again, with a plan or without one. Your reason:\n" + sanitizeBoundedData(note, maxCorrectionPreviousBytes)
		if err := s.save(); err != nil {
			return err
		}
		if err := s.labels(ctx, c, "refining", nil, nil); err != nil {
			return err
		}
	}
	r.Plan.Replan = ""
	s.phaseWake = true
	return s.save()
}

// restartPlan forgets what stopped the parts after the owner decided that the item goes on.
func (r *record) restartPlan(reserve int64) {
	r.Question = ""
	for _, unit := range r.units()[1:] {
		unit.restartAgents(reserve)
		unit.BlockedReason, unit.InfraAutoContinues = "", 0
	}
	if r.Plan == nil {
		return
	}
	r.Plan.Idle, r.Plan.Stopped, r.Plan.Refused = 0, false, nil
	for _, p := range r.Plan.Parts {
		p.Returns = 0
		if p.State == board.PartFailed {
			p.set(board.PartWaiting)
			p.Problem = ""
		}
	}
}
