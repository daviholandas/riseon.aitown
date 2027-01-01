package agentrt

import (
	"strings"
	"testing"
)

func TestEventQueueOrdersAndBounds(t *testing.T) {
	q := newEventQueue()
	q.push(Event{Kind: EventText, Text: "hello"})
	q.push(Event{Kind: EventText, Text: " world"})
	q.push(Event{Kind: EventToolResult, Output: strings.Repeat("x", 20000) + "1"})
	q.push(Event{Kind: EventToolResult, Output: strings.Repeat("x", 20000) + "2"})
	first, ok, _ := q.pop()
	if !ok || first.event.Text != "hello world" {
		t.Fatal(first)
	}
	a, _, _ := q.pop()
	b, _, _ := q.pop()
	if len(a.event.Output) > 16<<10 || a.outputHash == b.outputHash {
		t.Fatal("cut output lost distinct hashes")
	}
	if _, ok, _ := q.pop(); ok {
		t.Fatal("unexpected event")
	}
}
