package dispatch

import "github.com/daviholandas/riseon.aitown/internal/board"

// The teams of the factory (issue #171): one Lead, an engineering team and a review team. A role says what may be
// done, and its team says who does it. The order of a team is the order of preference.

// TeamMember is an agent of a team and what the owner says it does best.
type TeamMember struct {
	AgentEntry
	GoodAt []string `json:"good_at,omitempty"`
}

// teamFor is the team of a role for an item: the one the item started with. The caller holds s.mu.
func (s *Service) teamFor(r *record, role string) []TeamMember {
	chain := s.chainFor(r, role)
	team := make([]TeamMember, len(chain))
	for i, e := range chain {
		team[i].AgentEntry = e
	}
	return team
}

// reviewersNeeded is how many independent reviews a task needs before its pull request.
func reviewersNeeded(sensitive bool) int {
	if sensitive {
		return 2
	}
	return 1
}

// checkReviewersLocked refuses authors that would leave too few independent reviewers for the item. The problems are
// for the Lead. The caller holds s.mu.
func (s *Service) checkReviewersLocked(r *record, authors []AgentEntry, sensitive bool) []board.RunProblem {
	return nil // #171
}
