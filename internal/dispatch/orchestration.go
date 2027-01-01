package dispatch

import (
	"context"
	"errors"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

// The seams between the parts of docs/v2/orchestration.md: the conversation (messages*.go), the plan and the Lead
// turns (plan*.go, parts*.go, lead_turn*.go) and the coordinator (coordinator*.go).

var errNotBuilt = errors.New("not built yet")

// applyLeadActions checks each action with the fixed rules, applies it or writes why not in Refused, and records all
// of them in the history. source is "turn" or "coordinator". The caller holds s.mu.
func (s *Service) applyLeadActions(ctx context.Context, c card, r *record, source, runID, summary string, actions []board.LeadAction) ([]board.LeadAction, error) {
	return nil, errNotBuilt
}
