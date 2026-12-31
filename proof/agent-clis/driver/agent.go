package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"
)

// EventKind is the kind of a normalized event of any CLI.
type EventKind string

const (
	EvStarted    EventKind = "started"
	EvMessage    EventKind = "message"
	EvToolCall   EventKind = "tool_call"
	EvToolResult EventKind = "tool_result"
	EvPermission EventKind = "permission"
	EvStatus     EventKind = "status"
	EvError      EventKind = "error"
	EvTurnEnd    EventKind = "turn_end"
)

// Event is what the factory follows while an agent works.
type Event struct {
	Kind EventKind `json:"kind"`
	Text string    `json:"text,omitempty"`
	Tool string    `json:"tool,omitempty"`
	Raw  string    `json:"raw,omitempty"`
	At   time.Time `json:"at"`
}

// Result is the final answer of one run.
type Result struct {
	Delivered  bool    `json:"delivered"`
	Text       string  `json:"text"`
	StopReason string  `json:"stop_reason"`
	Err        string  `json:"err,omitempty"`
	ExitCode   int     `json:"exit_code"`
	Events     []Event `json:"-"`
}

// Agent is the one contract of the proof: start, follow, send, cancel, result.
type Agent interface {
	Start(ctx context.Context, prompt string) error
	Events() <-chan Event
	Send(ctx context.Context, text string) error
	Cancel(ctx context.Context) error
	Result() Result
}

// recorder keeps every event and every byte that crossed the network, so the
// canary check can look for the marker in all of them.
type recorder struct {
	mu      sync.Mutex
	events  []Event
	network []string
}

func (r *recorder) event(e Event) {
	if e.At.IsZero() {
		e.At = time.Now()
	}
	r.mu.Lock()
	r.events = append(r.events, e)
	r.mu.Unlock()
}

func (r *recorder) net(entry string) {
	r.mu.Lock()
	r.network = append(r.network, entry)
	r.mu.Unlock()
}

// snapshotNetwork is the traffic the tool server saw.
func (r *recorder) snapshotNetwork() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.network...)
}

func (r *recorder) snapshot() ([]Event, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Event(nil), r.events...), append([]string(nil), r.network...)
}

// emitter is the shared part of every connector: an event channel plus the
// recorder behind it.
type emitter struct {
	rec *recorder
	ch  chan Event

	mu     sync.Mutex
	closed bool
	result Result
}

func newEmitter(rec *recorder) *emitter {
	return &emitter{rec: rec, ch: make(chan Event, 512)}
}

func (e *emitter) emit(kind EventKind, text, tool, raw string) {
	ev := Event{Kind: kind, Text: text, Tool: tool, Raw: raw, At: time.Now()}
	e.rec.event(ev)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return
	}
	select {
	case e.ch <- ev:
	default:
	}
}

func (e *emitter) close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.closed {
		e.closed = true
		close(e.ch)
	}
}

func (e *emitter) setResult(r Result) {
	e.mu.Lock()
	e.result = r
	e.mu.Unlock()
}

func (e *emitter) getResult() Result {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.result
	r.Events = e.rec.snapshotEvents()
	return r
}

func (r *recorder) snapshotEvents() []Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Event(nil), r.events...)
}

// rpc is a newline-delimited JSON-RPC 2.0 connection to a process.
type rpc struct {
	p    *proc
	mu   sync.Mutex
	next int

	pendingMu sync.Mutex
	pending   map[int]chan rpcAnswer

	notifs   chan json.RawMessage
	requests chan rpcRequest
	unparsed chan string
	closed   chan struct{}
	once     sync.Once
}

type rpcRequest struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type rpcMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

// rpcAnswer is what a pending request gets: the result or the error.
type rpcAnswer struct {
	Result json.RawMessage
	Error  json.RawMessage
}

func newRPC(p *proc) *rpc {
	r := &rpc{
		p:        p,
		pending:  map[int]chan rpcAnswer{},
		notifs:   make(chan json.RawMessage, 512),
		requests: make(chan rpcRequest, 64),
		unparsed: make(chan string, 64),
		closed:   make(chan struct{}),
	}
	go r.read()
	return r
}

func (r *rpc) read() {
	defer r.once.Do(func() { close(r.closed) })
	for line := range r.p.lines {
		if line == "" {
			continue
		}
		var m rpcMessage
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			r.unparsed <- line
			continue
		}
		switch {
		case m.Method != "" && len(m.ID) > 0:
			select {
			case r.requests <- rpcRequest{ID: m.ID, Method: m.Method, Params: m.Params}:
			default:
			}
		case m.Method != "":
			select {
			case r.notifs <- json.RawMessage(line):
			default:
			}
		case len(m.ID) > 0:
			var id int
			if err := json.Unmarshal(m.ID, &id); err == nil {
				r.pendingMu.Lock()
				ch := r.pending[id]
				delete(r.pending, id)
				r.pendingMu.Unlock()
				if ch != nil {
					ch <- rpcAnswer{Result: m.Result, Error: m.Error}
					close(ch)
				}
			}
		}
	}
}

func (r *rpc) send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.p.writeLine(string(b))
}

// call sends a request and waits for its answer.
func (r *rpc) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	r.mu.Lock()
	r.next++
	id := r.next
	r.mu.Unlock()

	ch := make(chan rpcAnswer, 1)
	r.pendingMu.Lock()
	r.pending[id] = ch
	r.pendingMu.Unlock()

	type req struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Method  string `json:"method"`
		Params  any    `json:"params"`
	}
	if err := r.send(req{JSONRPC: "2.0", ID: id, Method: method, Params: params}); err != nil {
		return nil, err
	}
	select {
	case res := <-ch:
		if len(res.Error) > 0 {
			return nil, rpcError{msg: errorMessage(res.Error)}
		}
		if len(res.Result) == 0 {
			return nil, errRPCClosed
		}
		return res.Result, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-r.closed:
		return nil, errRPCClosed
	}
}

func (r *rpc) notify(method string, params any) error {
	type notif struct {
		JSONRPC string `json:"jsonrpc"`
		Method  string `json:"method"`
		Params  any    `json:"params"`
	}
	return r.send(notif{JSONRPC: "2.0", Method: method, Params: params})
}

// respond answers a server request.
func (r *rpc) respond(id json.RawMessage, result any) error {
	type resp struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  any             `json:"result"`
	}
	return r.send(resp{JSONRPC: "2.0", ID: id, Result: result})
}

type rpcError struct{ msg string }

func (e rpcError) Error() string { return e.msg }

// errorMessage reads the message of a JSON-RPC error.
func errorMessage(raw json.RawMessage) string {
	var e struct {
		Message string `json:"message"`
		Code    int    `json:"code"`
		Data    any    `json:"data"`
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		return string(raw)
	}
	if e.Message == "" {
		return string(raw)
	}
	return fmt.Sprintf("%s (code %d)", e.Message, e.Code)
}

var errRPCClosed = rpcError{"connection closed"}
