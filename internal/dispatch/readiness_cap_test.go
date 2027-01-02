package dispatch

import (
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

// Editing the text instead of answering the last round must not drop the open questions and let the task through.
func TestReadinessEditAfterLastRoundDoesNotSkipTheQuestions(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"type:bug", "stage:refining"}, testOwner)
	f.worker.serveOverride = func(req runRequest) result {
		if req.Role != "lead" {
			return result{State: "succeeded", Provider: "openai-codex", Model: "fixture", UsageKnown: true, Input: 100, Output: 50, Summary: engineerOutput}
		}
		return result{State: "succeeded", Provider: "anthropic", Model: "fixture", UsageKnown: true, Input: 100, Output: 50,
			Summary: leadJSONWithReadiness(t, nil, nil, questionCheckMap(
				map[string]any{"id": "q-goal", "topic": "goal", "question": "What should happen?"},
			), nil)}
	}
	asked := func(round int) func() bool {
		return func() bool {
			r := f.record12()
			return r != nil && r.Active == nil && r.Readiness != nil && r.Readiness.Rounds == round && r.Readiness.State == board.ReadinessQuestions
		}
	}
	f.until(t, asked(1))
	f.f.i.Body = "first edit that answers nothing"
	f.until(t, asked(2))
	f.f.i.Body = "second edit that answers nothing"
	f.until(t, func() bool {
		r := f.record12()
		return r.Active == nil && r.Readiness.CheckedBody != "first edit that answers nothing" && r.Readiness.State == board.ReadinessReady || len(r.Runs) >= 4
	})
	r := f.record12()
	t.Logf("state=%s force=%v stage labels=%v", r.Readiness.State, r.Readiness.ForceSpec, f.f.i.Labels)
	if r.Readiness.State == board.ReadinessReady && !r.Readiness.ForceSpec {
		t.Fatal("open questions were dropped and the bug passed the check without the owner")
	}
}
