package dispatch

import (
	"slices"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

const (
	actionEdit     = "edit"
	actionArchive  = "archive"
	actionDelete   = "delete"
	actionFollowUp = "follow_up"

	msgReturnToEdit  = "Devolva a task para editar"
	msgDeleteRan     = "Uma task que já foi executada só pode ser arquivada"
	msgReturningTask = "Esta task está sendo devolvida."
)

type pendingEdit struct {
	BeforeVersion  string    `json:"before_version"`
	BeforeTitle    string    `json:"before_title"`
	BeforeBody     string    `json:"before_body"`
	AfterVersion   string    `json:"after_version"`
	AfterTitle     string    `json:"after_title"`
	AfterBody      string    `json:"after_body"`
	Fields         []string  `json:"fields,omitempty"`
	FromStage      string    `json:"from_stage"`
	MoveToRefining bool      `json:"move_to_refining,omitempty"`
	At             time.Time `json:"at"`
	Actor          string    `json:"actor"`
	Source         string    `json:"source"`
}

type itemArchive struct {
	At      time.Time        `json:"at"`
	Reason  string           `json:"reason,omitempty"`
	Actor   string           `json:"actor,omitempty"`
	Source  string           `json:"source,omitempty"`
	Outcome string           `json:"outcome,omitempty"`
	Item    board.Item       `json:"item"`
	Facts   *board.TaskFacts `json:"facts,omitempty"`
}

type pendingDelete struct {
	At     time.Time `json:"at"`
	Title  string    `json:"title"`
	Body   string    `json:"body"`
	Digest string    `json:"digest"`
	Stage  string    `json:"stage"`
	Actor  string    `json:"actor"`
	Source string    `json:"source"`
}

type deletedTask struct {
	At      time.Time `json:"at"`
	Version string    `json:"version,omitempty"`
}

func (r *record) hasEverExecuted() bool {
	if r == nil {
		return false
	}
	if len(r.Runs) > 0 || len(r.PastRuns) > 0 || r.Active != nil ||
		r.currentRound() > 1 || len(r.Rounds) > 1 || (len(r.Rounds) > 0 && r.Rounds[0].PR > 0) ||
		r.Head != "" || r.UnpublishedHead != "" || r.Pull != 0 || r.PullMerged ||
		len(r.DeleteBranches) > 0 || r.FormatCorrection != nil || r.Plan != nil {
		return true
	}
	if r.LeadRec != nil && (len(r.LeadRec.Runs) > 0 || len(r.LeadRec.PastRuns) > 0 || r.LeadRec.Active != nil) {
		return true
	}
	return false
}

// workStarted reports whether implementation has begun, after which Pronto can no longer be edited in place.
func (r *record) workStarted() bool {
	if r == nil {
		return false
	}
	if r.Head != "" || r.UnpublishedHead != "" || r.Pull != 0 || r.PullMerged || r.Plan != nil {
		return true
	}
	return slices.ContainsFunc(r.Runs, func(run board.Run) bool {
		return run.Role == "engineer" || run.Role == "reviewer"
	}) || slices.ContainsFunc(r.PastRuns, func(run board.Run) bool {
		return run.Role == "engineer" || run.Role == "reviewer"
	})
}

func isCompletedTask(c card, r *record) bool {
	return c.item.Stage == "done" && (r == nil || r.Closed == nil || r.Closed.Outcome == closeOutcomeCompleted)
}

// allowedActions is the single decision function for task lifecycle actions shown by the board.
func allowedActions(c card, r *record) []string {
	actions := []string{}
	if r != nil && (r.Archived != nil || r.Deleting != nil || r.Closing != nil || r.isReturning()) {
		return actions
	}
	if c.valid && c.issue.State == "open" && !r.busy() {
		switch c.item.Stage {
		case "backlog", "refining":
			actions = append(actions, actionEdit)
		case "ready":
			if !r.workStarted() {
				actions = append(actions, actionEdit)
			}
		}
	}
	actions = append(actions, actionArchive)
	if !r.busy() && !r.hasEverExecuted() {
		actions = append(actions, actionDelete)
	}
	if isCompletedTask(c, r) {
		actions = append(actions, actionFollowUp)
	}
	return actions
}

func (s *Service) removeFromBoardLocked(k string) {
	s.viewMu.Lock()
	defer s.viewMu.Unlock()
	_, hadDetail := s.details[k]
	delete(s.details, k)
	repo, n := splitKey(k)
	items := slices.DeleteFunc(slices.Clone(s.view.Items), func(it board.Item) bool {
		return it.Repo == repo && it.Number == n
	})
	if hadDetail || len(items) != len(s.view.Items) {
		s.view.Items = items
		s.view.GeneratedAt = utcNow()
		s.signalView()
	}
}
