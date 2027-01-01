package claude

import (
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

func TestALongAnswerIsNotSilent(t *testing.T) {
	var events []agentrt.Event
	e := emitter{emit: func(event agentrt.Event) { events = append(events, event) }}
	e.alive()
	e.notice("started")
	e.alive()
	if len(events) != 1 {
		t.Fatalf("events = %d, want only the first notice", len(events))
	}
	e.last = time.Now().Add(-aliveEvery)
	e.alive()
	e.alive()
	if len(events) != 2 || events[1].Kind != agentrt.EventNotice {
		t.Fatalf("events = %+v, want one sign of life", events)
	}
}
