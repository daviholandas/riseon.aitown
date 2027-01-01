package agentrt

import (
	"crypto/sha256"
	"fmt"
	"sync"
)

type queuedEvent struct {
	event                 Event
	inputHash, outputHash string
	size                  int
}
type eventQueue struct {
	mu       sync.Mutex
	items    []queuedEvent
	bytes    int
	exceeded bool
	wake     chan struct{}
}

func newEventQueue() *eventQueue { return &eventQueue{wake: make(chan struct{}, 1)} }
func (q *eventQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}
func (q *eventQueue) push(e Event) {
	inputHash := fmt.Sprintf("%x:%d", sha256.Sum256([]byte(e.Input)), len(e.Input))
	outputHash := fmt.Sprintf("%x:%d", sha256.Sum256([]byte(e.Output)), len(e.Output))
	e.Text, _ = cleanField(e.Text, 16<<10)
	e.Input, _ = cleanField(e.Input, 8<<10)
	e.Output, _ = cleanField(e.Output, 16<<10)
	size := len(e.Text) + len(e.Input) + len(e.Output) + len(e.Tool) + len(e.CallID) + 1024
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.exceeded {
		return
	}
	if q.bytes+size > 64<<20 {
		q.exceeded = true
		q.signal()
		return
	}
	if e.Kind == EventText && len(q.items) > 0 {
		last := &q.items[len(q.items)-1]
		if last.event.Kind == EventText && len(last.event.Text)+len(e.Text) <= 16<<10 {
			last.event.Text += e.Text
			last.size += len(e.Text)
			q.bytes += len(e.Text)
			q.signal()
			return
		}
	}
	q.items = append(q.items, queuedEvent{e, inputHash, outputHash, size})
	q.bytes += size
	q.signal()
}
func (q *eventQueue) pop() (queuedEvent, bool, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return queuedEvent{}, false, q.exceeded
	}
	e := q.items[0]
	q.items[0] = queuedEvent{}
	q.items = q.items[1:]
	q.bytes -= e.size
	if len(q.items) > 0 || q.exceeded {
		q.signal()
	}
	return e, true, false
}
func (q *eventQueue) pending() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items) > 0 || q.exceeded
}
