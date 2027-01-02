package dispatch

import (
	"fmt"
	"slices"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

// What the owner sees of a task in parts: the plan on the item page and where the work is on the card.

// shownRun is the run the card speaks of: the latest one at work, or the latest.
func shownRun(runs []board.Run) *board.Run {
	for _, state := range []string{"running", "queued"} {
		for i := len(runs) - 1; i >= 0; i-- {
			if runs[i].State == state {
				return &runs[i]
			}
		}
	}
	if len(runs) == 0 {
		return nil
	}
	return &runs[len(runs)-1]
}

// planView is the plan of the item page. runs are the runs of the task as the page shows them.
func (s *Service) planView(c card, r *record, runs []board.Run) *board.Plan {
	if r == nil || r.Plan == nil {
		return nil
	}
	byID := map[string]board.Run{}
	for _, run := range runs {
		byID[run.ID] = run
	}
	out := &board.Plan{Contract: r.Plan.Contract, Parts: []board.Part{}, Warnings: slices.Clone(r.Plan.Warnings), LeadTurns: slices.Clone(r.Turns)}
	for _, p := range r.Plan.Parts {
		v := board.Part{PartSpec: p.PartSpec, State: p.State, WaitReason: p.WaitReason, Returns: p.Returns, Runs: []board.Run{},
			Decision: p.Decision, UpdatedAt: p.UpdatedAt}
		v.Files = append([]string{}, p.Files...)
		v.DependsOn = append([]string{}, p.DependsOn...)
		v.Acceptance = append([]string{}, p.Acceptance...)
		for _, run := range p.Work.Runs {
			v.Tokens += run.InputTokens + run.OutputTokens
			if shown, ok := byID[run.ID]; ok {
				v.Runs = append(v.Runs, shown)
			}
		}
		// A run that found no room is still in the queue.
		if x := p.Work.Active; x != nil && len(p.Work.Runs) > 0 {
			if note := p.Work.Runs[len(p.Work.Runs)-1].QueueNote; note != "" && p.State == board.PartRunning {
				v.State, v.WaitReason = board.PartQueued, note
			}
		}
		if p.State == board.PartFailed && p.Problem != "" && v.Decision == "" {
			v.Decision = cleanOwnerText(p.Problem, 600)
		}
		if p.Work.branchHead() != "" {
			v.BranchURL = "https://github.com/" + c.repo + "/tree/" + partBranchName(c.issue.Number, p.ID)
		}
		out.Parts = append(out.Parts, v)
	}
	return out
}

// partsCount counts the parts of a divided task for its card, without the cancelled ones.
func partsCount(r *record) *board.PartsCount {
	if r == nil || r.Plan == nil {
		return nil
	}
	out := board.PartsCount{}
	for _, p := range r.Plan.Parts {
		switch p.State {
		case board.PartCancelled:
			continue
		case board.PartAccepted, board.PartJoining, board.PartJoined:
			out.Accepted++
		}
		out.Total++
	}
	if out.Total < 2 {
		return nil
	}
	return &out
}

// working says how many agents of a task are at work, the Lead included.
func working(r *record) string {
	n := 0
	for _, unit := range r.units() {
		if unit.Active != nil && len(unit.Runs) > 0 && unit.Runs[len(unit.Runs)-1].QueueNote == "" {
			n++
		}
	}
	if n <= 1 {
		return "1 agente trabalhando"
	}
	return fmt.Sprintf("%d agentes trabalhando", n)
}

// partsStatus says where the work of a task in parts is. It is nil when the card says it as any other item.
func partsStatus(r *record, i board.Item) *board.WorkStatus {
	if !r.planning() || i.Blocked || i.Closing != nil || i.Closed != nil || i.Stage != "in-progress" {
		return nil
	}
	joined, total := 0, 0
	wait := ""
	for _, p := range r.Plan.Parts {
		if p.State != board.PartCancelled {
			total++
		}
		if p.State == board.PartJoined {
			joined++
		}
		if wait == "" && p.WaitReason != "" {
			wait = p.ID + ": " + p.WaitReason
		}
	}
	progress := fmt.Sprintf("%d de %d partes juntadas", joined, total)
	status := &board.WorkStatus{State: "waiting", Since: i.StageSince}
	switch {
	case r.Question != "":
		status.WaitKind, status.Label = "owner", "Aguardando você (pergunta do Lead). "+r.Question
	case i.Run != nil && i.Run.State == "running":
		status.State, status.Label, status.Since = "running", working(r)+", "+progress, i.Run.StartedAt
	case wait != "":
		status.WaitKind, status.Label = "agent", progress+". "+wait
	default:
		status.WaitKind, status.Label = "queued", progress
	}
	return status
}
