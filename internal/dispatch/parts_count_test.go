package dispatch

import (
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

func TestPartsCountOfTheCard(t *testing.T) {
	plan := func(states ...string) *record {
		p := &taskPlan{}
		for _, state := range states {
			p.Parts = append(p.Parts, &planPart{State: state})
		}
		return &record{Plan: p}
	}
	for name, tc := range map[string]struct {
		r    *record
		want *board.PartsCount
	}{
		"no record":                  {nil, nil},
		"one agent":                  {&record{}, nil},
		"one part is not a division": {plan(board.PartRunning), nil},
		"only one left":              {plan(board.PartRunning, board.PartCancelled), nil},
		"accepted, joining, joined": {plan(board.PartAccepted, board.PartJoining, board.PartJoined, board.PartRunning, board.PartFailed, board.PartCancelled),
			&board.PartsCount{Total: 5, Accepted: 3}},
	} {
		got := partsCount(tc.r)
		if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}
