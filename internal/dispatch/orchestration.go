package dispatch

import (
	"context"
	"errors"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

// The seams between the parts of docs/v2/orchestration.md: the conversation (messages*.go), the plan and the Lead
// turns (plan*.go, parts*.go, lead_turn*.go) and the coordinator (coordinator*.go).

var errNotBuilt = errors.New("not built yet")

// addMessageLocked records a message of the owner or the Lead for a part, the Engineer or the Lead, once for each
// id, and starts its delivery.
func (s *Service) addMessageLocked(ctx context.Context, c card, r *record, m board.Message) error {
	return errNotBuilt
}

// takeInstructions gives the messages that wait for the next run of a part, of the Engineer or of the Lead, and
// marks them as delivered by that run.
func (r *record) takeInstructions(to, runID string) []board.Message { return nil }
