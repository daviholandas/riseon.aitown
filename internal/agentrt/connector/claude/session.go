package claude

import (
	"context"
	"sync"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

const (
	// ackWait is how long Send waits for Claude Code to say that it received a message.
	ackWait = 5 * time.Second
	// closeWait bounds Close when the host does not end the process.
	closeWait = 10 * time.Second
)

type session struct {
	process agentrt.Process
	tools   agentrt.Tools
	emitter emitter
	done    chan struct{} // closed when the read loop ended

	writeMu sync.Mutex

	mu       sync.Mutex
	turn     *turn
	messages map[string]*message // by message ID
	uuids    map[string]*message
	dead     *agentrt.Error // set when no further turn is possible
	closed   bool
	requests int

	// Only the read loop uses the fields below.
	model    string
	call     modelCall
	resetsAt time.Time
	warned   bool
	garbage  int
}

// turn is one prompt and everything Claude Code does until its last result.
type turn struct {
	prompt   string          // uuid of the prompt
	inputs   map[string]bool // uuids of the prompt and of the messages of this turn
	accepted chan struct{}
	done     chan struct{}
	outcome  agentrt.Outcome
	err      error

	isAccepted bool
	started    bool // Claude Code read the prompt
	finished   bool
	canceling  bool
	// held is set when a result arrived while a message was still unread: Claude Code reads it next, on its own.
	held    bool
	answer  string
	results agentrt.Usage // total of the result lines
	calls   agentrt.Usage // total of the model calls, used when the turn ends without a result
}

type message struct {
	id    string
	uuid  string
	state agentrt.Delivery
	ack   chan struct{}
	acked bool
}

func newSession(process agentrt.Process, tools agentrt.Tools, emit func(agentrt.Event)) *session {
	return &session{
		process:  process,
		tools:    tools,
		emitter:  emitter{emit: emit},
		done:     make(chan struct{}),
		messages: map[string]*message{},
		uuids:    map[string]*message{},
	}
}

// begin starts a turn and returns when Claude Code accepted its prompt.
func (s *session) begin(ctx context.Context, prompt string) error {
	t := &turn{prompt: newUUID(), accepted: make(chan struct{}), done: make(chan struct{})}
	t.inputs = map[string]bool{t.prompt: true}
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
	s.mu.Unlock()

	if err := s.write(userLine(t.prompt, plain(prompt))); err != nil {
		// The read loop knows why the process ended; give it the chance to say so.
		select {
		case <-t.done:
		case <-ctx.Done():
		case <-time.After(closeWait):
		}
		if t.isDone() && t.err != nil {
			return t.err
		}
		return &agentrt.Error{Kind: agentrt.FailAgent, Message: "claude did not read the prompt"}
	}
	// A Cancel that reached the process before the prompt interrupted nothing.
	s.mu.Lock()
	var again []byte
	if t.canceling && !t.finished {
		s.requests++
		again = interruptLine(s.requests)
	}
	s.mu.Unlock()
	if again != nil {
		_ = s.write(again)
	}
	select {
	case <-t.accepted:
	case <-t.done:
		select {
		case <-t.accepted:
		default:
			return t.err
		}
	case <-ctx.Done():
		failure := contextFailure(ctx, "claude did not accept the prompt in time")
		s.abort(t, failure)
		return failure
	}
	return nil
}

func (t *turn) isDone() bool {
	select {
	case <-t.done:
		return true
	default:
		return false
	}
}

// Prompt starts another turn in the same session.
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

// Send gives the turn a message of the owner or of the Lead.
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
	t := s.turn
	sent := &message{id: m.ID, uuid: newUUID(), state: agentrt.Sent, ack: make(chan struct{})}
	s.messages[m.ID] = sent
	if s.closed || s.dead != nil || t.finished || t.canceling {
		sent.state = agentrt.NotDelivered
		s.mu.Unlock()
		s.emitter.delivery(m.ID, agentrt.NotDelivered)
		return agentrt.NotDelivered, nil
	}
	s.uuids[sent.uuid] = sent
	t.inputs[sent.uuid] = true
	s.mu.Unlock()

	s.emitter.delivery(m.ID, agentrt.Sent)
	if err := s.write(userLine(sent.uuid, text)); err != nil {
		s.settle(sent.uuid, agentrt.NotDelivered)
		return agentrt.NotDelivered, &agentrt.Error{Kind: agentrt.FailAgent, Message: "claude no longer reads messages"}
	}
	select {
	case <-sent.ack:
	case <-t.done:
	case <-ctx.Done():
	case <-time.After(ackWait):
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return sent.state, nil
}

// Cancel interrupts the turn, drops the messages Claude Code has not read and stops the running commands.
func (s *session) Cancel(context.Context) error {
	s.mu.Lock()
	t := s.turn
	if s.closed || s.dead != nil || t.finished {
		s.mu.Unlock()
		return nil
	}
	t.canceling = true
	s.requests++
	line := interruptLine(s.requests)
	s.mu.Unlock()

	err := s.write(line)
	s.tools.CancelAll()
	if err != nil {
		return &agentrt.Error{Kind: agentrt.FailAgent, Message: "claude did not receive the interrupt"}
	}
	return nil
}

// Close kills the process and waits until its output was read.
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
		s.finish(t, agentrt.Outcome{}, closed)
	}
	select {
	case <-s.done:
	case <-time.After(closeWait):
	}
}

func (s *session) current() *turn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.turn
}

func (s *session) write(line []byte) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.process.WriteLine(line)
}

func (s *session) accept(t *turn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !t.isAccepted {
		t.isAccepted = true
		close(t.accepted)
	}
}

// settle moves a message out of Sent, reports it and says whether it did.
func (s *session) settle(uuid string, state agentrt.Delivery) bool {
	s.mu.Lock()
	m := s.uuids[uuid]
	if m == nil {
		s.mu.Unlock()
		return false
	}
	changed := m.state == agentrt.Sent
	if changed {
		m.state = state
	}
	m.acknowledge()
	s.mu.Unlock()
	if changed {
		s.emitter.delivery(m.id, state)
	}
	return changed
}

func (m *message) acknowledge() {
	if !m.acked {
		m.acked = true
		close(m.ack)
	}
}

// unread says whether a message of the turn still waits to be read.
func (s *session) unread(t *turn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for uuid := range t.inputs {
		if m := s.uuids[uuid]; m != nil && m.state == agentrt.Sent {
			return true
		}
	}
	return false
}

// finish ends a turn once. A message still unread is dropped from the queue of Claude Code, so that "not delivered"
// stays true.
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
	var lost []string
	for uuid := range t.inputs {
		if m := s.uuids[uuid]; m != nil && m.state == agentrt.Sent {
			m.state = agentrt.NotDelivered
			m.acknowledge()
			lost = append(lost, m.id)
		}
	}
	drop := len(lost) > 0 && s.dead == nil && !s.closed && !t.canceling
	var line []byte
	if drop {
		s.requests++
		line = interruptLine(s.requests)
	}
	s.mu.Unlock()

	if drop {
		_ = s.write(line)
	}
	for _, id := range lost {
		s.emitter.delivery(id, agentrt.NotDelivered)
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

// partial is what is known of a turn that ends without a final result.
func (s *session) partial(t *turn) agentrt.Outcome {
	s.mu.Lock()
	defer s.mu.Unlock()
	usage := t.results
	if !usage.Known {
		usage = t.calls
	}
	return agentrt.Outcome{Text: t.answer, Canceled: t.canceling, Provider: provider, Model: s.model, Usage: usage}
}
