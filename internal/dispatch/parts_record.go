package dispatch

import (
	"slices"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

// A task that is divided has many runs at once. Each part, and the Lead turns, have a record of their own inside
// the record of the item: its runs, active run, agent queue and counters. So the code that chooses, changes,
// waits, retries and saves work is the one of an item with one agent.

// taskPlan is the work of the parts of a task.
type taskPlan struct {
	Contract string
	Parts    []*planPart
	Warnings []string `json:",omitempty"`
	// Digest names the approved block of the specification the parts came from.
	Digest string
	// Head is the task branch as the factory left it, and Pushed that it is on GitHub. Base is the commit of the
	// default branch the task started from.
	Head   string
	Pushed bool
	Base   string
	// Join is a merge that is being published.
	Join *joinIntent `json:",omitempty"`
	// News is what happened since the last Lead turn.
	News []string `json:",omitempty"`
	// Refused is why actions of the last turn were not applied.
	Refused []string `json:",omitempty"`
	// Idle counts the turns in a row that changed nothing.
	Idle int `json:",omitempty"`
	// Stopped: the owner stopped the item. Replan: the Lead asked for a new specification.
	Stopped bool   `json:",omitempty"`
	Replan  string `json:",omitempty"`
	// Outbox are messages of the Lead that are not recorded yet.
	Outbox []board.Message `json:",omitempty"`
	// Done: every part is joined or cancelled and the item follows the normal flow.
	Done bool `json:",omitempty"`
}

type joinIntent struct {
	Part, Parent, Commit string
}

type planPart struct {
	board.PartSpec
	State      string
	WaitReason string `json:",omitempty"`
	Returns    int    `json:",omitempty"`
	// Decision is the last decision of the Lead, in Portuguese for the owner.
	Decision  string `json:",omitempty"`
	UpdatedAt time.Time
	Work      *record
	// Start is the commit of the task branch the part started from.
	Start string `json:",omitempty"`
	// Note is what the Lead said when it returned the part, for the next run.
	Note string `json:",omitempty"`
	// Problem is why the part failed.
	Problem string `json:",omitempty"`
	// What the last delivery changed, for the Lead.
	Changed []string `json:",omitempty"`
	Diff    string   `json:",omitempty"`
}

// partBranch is a branch of a part that has to be deleted.
type partBranch struct{ Name, Head string }

func (p *planPart) finished() bool {
	return p.State == board.PartJoined || p.State == board.PartCancelled
}

func (p *planPart) set(state string) {
	p.State, p.WaitReason, p.UpdatedAt = state, "", utcNow()
}

func (r *record) part(id string) *planPart {
	if r.Plan == nil {
		return nil
	}
	if n := slices.IndexFunc(r.Plan.Parts, func(p *planPart) bool { return p.ID == id }); n >= 0 {
		return r.Plan.Parts[n]
	}
	return nil
}

// link restores what the state file does not keep: which item and which part a record belongs to.
func (r *record) link() {
	if r.LeadRec != nil {
		r.LeadRec.parent = r
	}
	if r.Plan == nil {
		return
	}
	for _, p := range r.Plan.Parts {
		if p.Work == nil {
			p.Work = &record{}
		}
		p.Work.parent, p.Work.own = r, p
	}
}

// task is the record of the item, for a part or a Lead turn as for itself.
func (r *record) task() *record {
	if r.parent != nil {
		return r.parent
	}
	return r
}

// units are the records that can have a run: the item, its Lead turns and its parts.
func (r *record) units() []*record {
	out := []*record{r}
	if r.LeadRec != nil {
		out = append(out, r.LeadRec)
	}
	if r.Plan != nil {
		for _, p := range r.Plan.Parts {
			if p.Work != nil {
				out = append(out, p.Work)
			}
		}
	}
	return out
}

// busy reports a task with a run that did not end.
func (r *record) busy() bool {
	return r != nil && slices.ContainsFunc(r.units(), func(u *record) bool { return u.Active != nil })
}

// planning reports an item whose work is still in parts.
func (r *record) planning() bool { return r != nil && r.Plan != nil && !r.Plan.Done }

// allRuns are the runs of the task, oldest first.
func (r *record) allRuns() []board.Run {
	out := slices.Clone(r.Runs)
	if r.Plan == nil && r.LeadRec == nil && len(r.PastRuns) == 0 {
		return out
	}
	out = append(out, r.PastRuns...)
	for _, u := range r.units()[1:] {
		out = append(out, u.Runs...)
	}
	slices.SortStableFunc(out, func(a, b board.Run) int { return a.StartedAt.Compare(b.StartedAt) })
	return out
}

// branchName is the branch a run of this record works on.
func (r *record) branchName(n int) string {
	if r.own != nil {
		return partBranchName(n, r.own.ID)
	}
	return branch(n)
}

func partBranchName(n int, id string) string { return branch(n) + "-part-" + id }

// priorityRank orders the queue of all items: high first, then the age.
func priorityRank(priority *string) int {
	if priority != nil {
		if n := slices.Index(priorities, *priority); n >= 0 {
			return n
		}
	}
	return len(priorities)
}
