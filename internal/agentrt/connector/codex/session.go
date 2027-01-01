package codex

import (
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

const (
	// ackWait is how long Send and Cancel wait for Codex to answer.
	ackWait = 5 * time.Second
	// closeWait bounds the wait for a process or a command that does not end.
	closeWait = 10 * time.Second
)

type session struct {
	process   agentrt.Process
	tools     agentrt.Tools
	toolNames map[string]bool // written by open, before any turn
	emitter   emitter
	done      chan struct{} // closed when the read loop ended

	writeMu sync.Mutex

	mu       sync.Mutex
	thread   string
	model    string
	provider string
	turn     *turn
	messages map[string]*sent // by message ID
	clients  map[string]*sent // by clientUserMessageId
	pending  map[string]chan message
	dead     *agentrt.Error // set when no further turn is possible
	ended    bool           // the read loop ended
	closed   bool
	requests int
	sequence int

	// Only the read loop uses the fields below.
	total   tokens // of the thread, as last reported
	limits  rateLimits
	warned  bool
	garbage int
}

// turn is one turn of the thread.
type turn struct {
	id   string
	done chan struct{}

	finished  bool
	canceling bool
	answer    string
	usage     agentrt.Usage
	failure   *agentrt.Error // of the last error that was not retried
	retries   int
	calls     map[string]context.CancelFunc // running tool calls
	running   sync.WaitGroup
	outcome   agentrt.Outcome
	err       error
}

// sent is a message given to turn/steer.
type sent struct {
	id    string
	state agentrt.Delivery
}

func newSession(process agentrt.Process, tools agentrt.Tools, emit func(agentrt.Event)) *session {
	return &session{
		process:   process,
		tools:     tools,
		toolNames: map[string]bool{},
		emitter:   emitter{emit: emit},
		done:      make(chan struct{}),
		messages:  map[string]*sent{},
		clients:   map[string]*sent{},
		pending:   map[string]chan message{},
	}
}

// begin starts a turn and returns when Codex accepted it.
func (s *session) begin(ctx context.Context, prompt string) error {
	t := &turn{done: make(chan struct{}), calls: map[string]context.CancelFunc{}}
	s.mu.Lock()
	switch {
	case s.closed:
		s.mu.Unlock()
		return &agentrt.Error{Kind: agentrt.FailAgent, Message: "the session is closed"}
	case s.dead != nil:
		s.mu.Unlock()
		return s.dead
	case s.turn != nil && !s.turn.finished:
		s.mu.Unlock()
		return &agentrt.Error{Kind: agentrt.FailAgent, Message: "a turn is still running"}
	}
	s.turn = t
	thread := s.thread
	s.mu.Unlock()

	var started struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	err := s.call(ctx, "turn/start", map[string]any{"threadId": thread, "input": input(prompt)}, &started)
	if err != nil {
		failure := asFailure(err)
		s.finish(t, s.partial(t), failure)
		return failure
	}
	s.mu.Lock()
	if t.id == "" {
		t.id = started.Turn.ID
	}
	// A Cancel that came before the turn had an id could not interrupt it.
	late := t.canceling && !t.finished
	turnID := t.id
	s.mu.Unlock()
	if late {
		s.interrupt(ctx, t, turnID)
	}
	return nil
}

func input(text string) []map[string]any { return []map[string]any{{"type": "text", "text": text}} }

// Prompt starts another turn in the same thread.
func (s *session) Prompt(ctx context.Context, text string) error { return s.begin(ctx, text) }

// Wait returns when the current turn ends.
func (s *session) Wait(ctx context.Context) (agentrt.Outcome, error) {
	t := s.current()
	select {
	case <-t.done:
		return t.outcome, t.err
	case <-ctx.Done():
		return agentrt.Outcome{}, contextFailure(ctx, "the turn did not end in time")
	}
}

// Send steers the running turn with a message of the owner or of the Lead.
func (s *session) Send(ctx context.Context, m agentrt.Message) (agentrt.Delivery, error) {
	text, ok := signed(m)
	if !ok {
		return agentrt.NotDelivered, &agentrt.Error{Kind: agentrt.FailAgent, Message: "a message needs the owner or the Lead as its author"}
	}
	s.mu.Lock()
	if known := s.messages[m.ID]; known != nil {
		defer s.mu.Unlock()
		return known.state, nil
	}
	record := &sent{id: m.ID, state: agentrt.Sent}
	s.messages[m.ID] = record
	t := s.turn
	if s.closed || s.dead != nil || t.finished || t.canceling || t.id == "" {
		record.state = agentrt.NotDelivered
		s.mu.Unlock()
		s.emitter.delivery(m.ID, agentrt.NotDelivered)
		return agentrt.NotDelivered, nil
	}
	s.sequence++
	client := "aitown-message-" + strconv.Itoa(s.sequence)
	s.clients[client] = record
	thread, turnID := s.thread, t.id
	s.mu.Unlock()

	s.emitter.delivery(m.ID, agentrt.Sent)
	id, answer, err := s.send("turn/steer", map[string]any{
		"threadId": thread, "expectedTurnId": turnID, "clientUserMessageId": client, "input": input(text),
	})
	if err != nil {
		s.settle(record, agentrt.NotDelivered)
		return agentrt.NotDelivered, asFailure(err)
	}
	defer s.forget(id)
	select {
	case reply, open := <-answer:
		// Codex refuses a message when the turn already ended.
		if !open || reply.Error != nil {
			s.settle(record, agentrt.NotDelivered)
		}
	case <-t.done:
	case <-ctx.Done():
	case <-time.After(ackWait):
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return record.state, nil
}

// settle moves a message out of Sent and reports it.
func (s *session) settle(record *sent, state agentrt.Delivery) {
	s.mu.Lock()
	changed := record.state == agentrt.Sent
	if changed {
		record.state = state
	}
	s.mu.Unlock()
	if changed {
		s.emitter.delivery(record.id, state)
	}
}

// Cancel interrupts the turn and stops the running commands.
func (s *session) Cancel(ctx context.Context) error {
	s.mu.Lock()
	t := s.turn
	if s.closed || s.dead != nil || t.finished {
		s.mu.Unlock()
		return nil
	}
	t.canceling = true
	turnID := t.id
	s.mu.Unlock()
	if turnID == "" {
		return nil // begin interrupts it as soon as it has an id.
	}
	return s.interrupt(ctx, t, turnID)
}

func (s *session) interrupt(ctx context.Context, t *turn, turnID string) error {
	s.mu.Lock()
	thread := s.thread
	s.mu.Unlock()
	// The interrupt goes first: Codex must not see the result of a stopped command and carry on.
	id, answer, err := s.send("turn/interrupt", map[string]any{"threadId": thread, "turnId": turnID})
	s.cancelCalls(t)
	s.tools.CancelAll()
	if err != nil {
		return asFailure(err)
	}
	defer s.forget(id)
	select {
	case <-answer:
	case <-t.done:
	case <-ctx.Done():
	case <-time.After(ackWait):
	}
	return nil
}

// Close kills the process and waits until its output was read and the tool calls returned.
func (s *session) Close() {
	s.mu.Lock()
	first := !s.closed
	s.closed = true
	t := s.turn
	closed := &agentrt.Error{Kind: agentrt.FailCancelled, Message: "the session was closed"}
	// Set before the kill, so that the end of the process is not read as a failure of the agent.
	if s.dead == nil {
		s.dead = closed
	}
	s.mu.Unlock()

	s.process.Kill()
	if first {
		s.tools.CancelAll()
		if t != nil {
			s.finish(t, agentrt.Outcome{}, closed)
		}
	}
	select {
	case <-s.done:
	case <-time.After(closeWait):
	}
	if t != nil {
		wait(&t.running)
	}
}

func (s *session) current() *turn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.turn
}

func (s *session) cancelCalls(t *turn) {
	s.mu.Lock()
	running := make(map[string]context.CancelFunc, len(t.calls))
	for id, cancel := range t.calls {
		running[id] = cancel
	}
	s.mu.Unlock()
	for id, cancel := range running {
		cancel()
		s.tools.Cancel(id)
	}
}

// wait gives the tool calls the time to return.
func wait(running *sync.WaitGroup) {
	done := make(chan struct{})
	go func() {
		running.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(closeWait):
	}
}

// finish ends a turn once, after its commands stopped.
func (s *session) finish(t *turn, outcome agentrt.Outcome, failure *agentrt.Error) {
	s.mu.Lock()
	if t.finished {
		s.mu.Unlock()
		return
	}
	t.finished = true
	t.outcome = outcome
	if failure != nil {
		t.err = failure
	}
	var lost []*sent
	for _, record := range s.clients {
		if record.state == agentrt.Sent {
			lost = append(lost, record)
		}
	}
	s.mu.Unlock()

	s.cancelCalls(t)
	wait(&t.running)
	for _, record := range lost {
		s.settle(record, agentrt.NotDelivered)
	}
	close(t.done)
}

// abort ends the turn and the process: the session cannot be used again.
func (s *session) abort(t *turn, failure *agentrt.Error) {
	s.mu.Lock()
	s.dead = failure
	s.mu.Unlock()
	s.process.Kill()
	s.tools.CancelAll()
	s.finish(t, s.partial(t), failure)
}

// partial is what is known of a turn that has not completed.
func (s *session) partial(t *turn) agentrt.Outcome {
	s.mu.Lock()
	defer s.mu.Unlock()
	return agentrt.Outcome{Text: t.answer, Canceled: t.canceling, Provider: s.provider, Model: s.model, Usage: t.usage}
}
