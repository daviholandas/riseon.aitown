package pi

import (
	"strings"
	"sync"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// maxEventText bounds the text of one event.
const maxEventText = 64 << 10

// aliveEvery bounds how often a long answer is shown in the history.
const aliveEvery = time.Minute

// emitter keeps the events of the read loop and of Send in one order.
type emitter struct {
	mu   sync.Mutex
	emit func(agentrt.Event)
	last time.Time
}

func (e *emitter) send(event agentrt.Event) {
	if e.emit == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	event.At = time.Now()
	e.last = event.At
	e.emit(event)
}

// alive says that the model still writes, so one long answer is not taken for a silent run.
func (e *emitter) alive() {
	e.mu.Lock()
	quiet := !e.last.IsZero() && time.Since(e.last) >= aliveEvery
	e.mu.Unlock()
	if quiet {
		e.notice("the model is still writing")
	}
}

func (e *emitter) notice(text string) {
	e.send(agentrt.Event{Kind: agentrt.EventNotice, Text: text})
}

func (e *emitter) refused(callID, tool, text string) {
	e.send(agentrt.Event{Kind: agentrt.EventRefused, CallID: callID, Tool: tool, Text: text})
}

func (e *emitter) delivery(id string, state agentrt.Delivery) {
	e.send(agentrt.Event{Kind: agentrt.EventDelivery, MessageID: id, Delivery: state})
}

func bound(text string) string {
	if len(text) <= maxEventText {
		return text
	}
	return strings.ToValidUTF8(text[:maxEventText], "") + " [cut]"
}

// signed puts the author before a message, so the agent knows who speaks.
func signed(m agentrt.Message) (string, bool) {
	switch m.From {
	case agentrt.AuthorOwner:
		return "Message from the owner:\n" + m.Text, true
	case agentrt.AuthorLead:
		return "Message from the Lead:\n" + m.Text, true
	}
	return "", false
}

func sum(a, b agentrt.Usage) agentrt.Usage {
	return agentrt.Usage{Input: a.Input + b.Input, CachedInput: a.CachedInput + b.CachedInput, Output: a.Output + b.Output, Known: a.Known || b.Known}
}
