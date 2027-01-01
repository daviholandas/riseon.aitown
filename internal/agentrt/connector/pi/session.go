package pi

import (
	"context"
	"encoding/json"
	"strconv"
	"sync"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

var (
	// readyWait is how long pi has to load the guard and to ask for the sandbox tools.
	readyWait = time.Minute
	// ackWait is how long Send and Cancel wait for pi to answer.
	ackWait = 5 * time.Second
)

// closeWait bounds the wait for a process that does not end.
const closeWait = 10 * time.Second

type session struct {
	process agentrt.Process
	tools   agentrt.Tools
	known   map[string]bool // names of the sandbox tools of the run
	emitter emitter

	done    chan struct{} // closed when the read loop ended
	guarded chan struct{} // closed when the guard reported that it is loaded

	// order keeps a message of the owner and a cancel apart: pi answers commands out of order, so a message sent
	// while the queue is being cleared would survive the cancel.
	order sync.Mutex

	writeMu sync.Mutex

	mu       sync.Mutex
	model    string
	provider string
	turn     *turn
	messages map[string]*sent // by message ID
	queued   []*sent          // messages pi has not read yet, with the text it will show them with
	pending  map[string]chan response
	dead     *agentrt.Error // set when no further turn is possible
	ended    bool           // the read loop ended
	closed   bool
	requests int

	// Only the read loop uses the fields below.
	isGuarded bool
	calls     map[string]*call // by the tool call id of pi
	sequence  int
	garbage   int
}

// turn is everything from one prompt until pi settles.
type turn struct {
	done chan struct{}

	finished  bool
	canceling bool
	answer    string
	usage     agentrt.Usage
	failure   *agentrt.Error // of the last answer of the model, cleared by a good one
	outcome   agentrt.Outcome
	err       error
}

// sent is a message given to steer.
type sent struct {
	id    string
	text  string
	state agentrt.Delivery
}

// call is a tool call of the model that is running.
type call struct {
	id      string
	refused bool
}

func newSession(process agentrt.Process, tools agentrt.Tools, emit func(agentrt.Event)) *session {
	s := &session{
		process:  process,
		tools:    tools,
		known:    map[string]bool{},
		emitter:  emitter{emit: emit},
		done:     make(chan struct{}),
		guarded:  make(chan struct{}),
		messages: map[string]*sent{},
		pending:  map[string]chan response{},
		calls:    map[string]*call{},
	}
	for _, tool := range tools.List() {
		s.known[tool.Name] = true
	}
	return s
}

// open waits until pi is confined and has its tools, and picks the model. A pi whose MCP server failed goes on
// without tools, so nothing is sent to the model before the tools are there.
func (s *session) open(ctx context.Context, listed <-chan struct{}, provider, model string) error {
	timer := time.NewTimer(readyWait)
	defer timer.Stop()
	for _, ready := range []struct {
		done <-chan struct{}
		what string
	}{{s.guarded, "did not load its guard"}, {listed, "did not connect to the sandbox tools"}} {
		select {
		case <-ready.done:
		case <-s.done:
			return s.gone()
		case <-timer.C:
			return &agentrt.Error{Kind: agentrt.FailInfra, Message: "pi " + ready.what}
		case <-ctx.Done():
			return contextFailure(ctx, "pi did not start in time")
		}
	}
	// set_model takes the exact provider and model. The --model argument would match them loosely.
	reply, err := s.call(ctx, "set_model", map[string]any{"provider": provider, "modelId": model})
	if err != nil {
		return err
	}
	var chosen struct {
		ID       string `json:"id"`
		Provider string `json:"provider"`
	}
	if !reply.Success || json.Unmarshal(reply.Data, &chosen) != nil || chosen.ID != model || chosen.Provider != provider {
		return &agentrt.Error{Kind: agentrt.FailProvider, Message: "pi does not have the model " + bound(provider+"/"+model)}
	}
	s.mu.Lock()
	s.provider, s.model = provider, model
	s.mu.Unlock()
	return nil
}

// begin starts a turn and returns when pi accepted the prompt.
func (s *session) begin(ctx context.Context, prompt string) error {
	t := &turn{done: make(chan struct{})}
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
	first := s.turn == nil
	s.turn = t
	s.mu.Unlock()

	// A message that came too late for the last turn is still queued, and would be read in this one.
	if !first {
		if _, err := s.call(ctx, "clear_queue", nil); err != nil {
			s.finish(t, s.partial(t), asFailure(err))
			return err
		}
	}
	reply, err := s.call(ctx, "prompt", map[string]any{"message": prompt})
	if err == nil {
		var accepted struct {
			Disposition string `json:"disposition"`
		}
		_ = json.Unmarshal(reply.Data, &accepted)
		if !reply.Success || accepted.Disposition == "handled" {
			err = requestFailure(reply.Error)
		}
	}
	if err != nil {
		s.finish(t, s.partial(t), asFailure(err))
		return err
	}
	return nil
}

// Prompt starts another turn in the same session.
func (s *session) Prompt(ctx context.Context, text string) error { return s.begin(ctx, text) }

// Wait returns when the current turn ends.
func (s *session) Wait(ctx context.Context) (agentrt.Outcome, error) {
	s.mu.Lock()
	t := s.turn
	s.mu.Unlock()
	select {
	case <-t.done:
		return t.outcome, t.err
	case <-ctx.Done():
		return agentrt.Outcome{}, contextFailure(ctx, "the turn did not end in time")
	}
}

// Send steers the running turn with a message of the owner or of the Lead. pi reads it after the running tools, at
// its next call to the model.
func (s *session) Send(ctx context.Context, m agentrt.Message) (agentrt.Delivery, error) {
	text, ok := signed(m)
	if !ok {
		return agentrt.NotDelivered, &agentrt.Error{Kind: agentrt.FailAgent, Message: "a message needs the owner or the Lead as its author"}
	}
	s.order.Lock()
	defer s.order.Unlock()
	s.mu.Lock()
	if known := s.messages[m.ID]; known != nil {
		defer s.mu.Unlock()
		return known.state, nil
	}
	record := &sent{id: m.ID, text: text, state: agentrt.Sent}
	s.messages[m.ID] = record
	t := s.turn
	if s.closed || s.dead != nil || t.finished || t.canceling {
		record.state = agentrt.NotDelivered
		s.mu.Unlock()
		s.emitter.delivery(m.ID, agentrt.NotDelivered)
		return agentrt.NotDelivered, nil
	}
	s.queued = append(s.queued, record)
	s.mu.Unlock()
	s.emitter.delivery(m.ID, agentrt.Sent)

	ctx, cancel := context.WithTimeout(ctx, ackWait)
	defer cancel()
	// A pi that answers late still has the message: it stays Sent until pi reads it or the turn ends.
	if reply, err := s.call(ctx, "steer", map[string]any{"message": text}); err == nil && !reply.Success {
		s.settle(record, agentrt.NotDelivered)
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

// Cancel ends the turn and stops the running commands.
func (s *session) Cancel(ctx context.Context) error {
	s.order.Lock()
	defer s.order.Unlock()
	s.mu.Lock()
	t := s.turn
	if s.closed || s.dead != nil || t.finished {
		s.mu.Unlock()
		return nil
	}
	t.canceling = true
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, ackWait)
	defer cancel()
	// abort goes on with the queued messages, so the queue is emptied first.
	_, _ = s.call(ctx, "clear_queue", nil)
	// The abort goes before the commands are stopped: pi must not see the result of a stopped command and carry on.
	id, answer, err := s.send("abort", nil)
	s.tools.CancelAll()
	if err != nil {
		return err
	}
	defer s.forget(id)
	select {
	case <-answer:
	case <-t.done:
	case <-ctx.Done():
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
		if t != nil {
			s.finish(t, agentrt.Outcome{}, closed)
		}
	}
	select {
	case <-s.done:
	case <-time.After(closeWait):
	}
}

// finish ends a turn once.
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
	lost := s.queued
	s.queued = nil
	s.mu.Unlock()

	for _, record := range lost {
		s.settle(record, agentrt.NotDelivered)
	}
	close(t.done)
}

// abort ends the turn and the process: the session cannot be used again.
func (s *session) abort(failure *agentrt.Error) {
	s.mu.Lock()
	if s.dead == nil {
		s.dead = failure
	}
	failure, t := s.dead, s.turn
	s.mu.Unlock()
	s.process.Kill()
	s.tools.CancelAll()
	if t != nil {
		s.finish(t, s.partial(t), failure)
	}
}

// partial is what is known of a turn that has not completed.
func (s *session) partial(t *turn) agentrt.Outcome {
	s.mu.Lock()
	defer s.mu.Unlock()
	return agentrt.Outcome{Text: t.answer, Canceled: t.canceling, Provider: s.provider, Model: s.model, Usage: t.usage}
}

// response is the answer of pi to a command.
type response struct {
	Success bool
	Error   string
	Data    json.RawMessage
}

// send writes a command and returns the channel of its answer, which is closed if the process ends first.
func (s *session) send(command string, fields map[string]any) (string, <-chan response, error) {
	answer := make(chan response, 1)
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return "", nil, s.gone()
	}
	s.requests++
	id := "aitown-" + strconv.Itoa(s.requests)
	s.pending[id] = answer
	s.mu.Unlock()
	line := map[string]any{"id": id, "type": command}
	for name, value := range fields {
		line[name] = value
	}
	if err := s.write(line); err != nil {
		s.forget(id)
		return "", nil, s.gone()
	}
	return id, answer, nil
}

func (s *session) write(v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.process.WriteLine(line)
}

func (s *session) forget(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.pending, id)
}

// call sends a command and waits for its answer. It must not run on the read loop, which delivers the answer.
func (s *session) call(ctx context.Context, command string, fields map[string]any) (response, error) {
	id, answer, err := s.send(command, fields)
	if err != nil {
		return response{}, err
	}
	defer s.forget(id)
	select {
	case reply, open := <-answer:
		if !open {
			return response{}, s.gone()
		}
		return reply, nil
	case <-ctx.Done():
		return response{}, contextFailure(ctx, "pi did not answer "+command+" in time")
	}
}

// gone is the failure of a command the process will not answer.
func (s *session) gone() *agentrt.Error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dead != nil {
		return s.dead
	}
	return &agentrt.Error{Kind: agentrt.FailAgent, Message: "pi ended before it answered"}
}
