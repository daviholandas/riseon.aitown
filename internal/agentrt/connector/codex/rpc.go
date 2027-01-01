package codex

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// message is one line in either direction.
type message struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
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

func (s *session) notify(method string) error {
	if err := s.write(map[string]any{"method": method, "params": map[string]any{}}); err != nil {
		return s.gone(method)
	}
	return nil
}

// send writes a request and returns the channel of its answer, which is closed if the process ends first.
func (s *session) send(method string, params any) (int, <-chan message, error) {
	answer := make(chan message, 1)
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return 0, nil, s.gone(method)
	}
	s.requests++
	id := s.requests
	s.pending[strconv.Itoa(id)] = answer
	s.mu.Unlock()
	if err := s.write(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		s.forget(id)
		return 0, nil, s.gone(method)
	}
	return id, answer, nil
}

func (s *session) forget(id int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.pending, strconv.Itoa(id))
}

// call sends a request and waits for its result. It must not run on the read loop, which delivers the answer.
func (s *session) call(ctx context.Context, method string, params, result any) error {
	id, answer, err := s.send(method, params)
	if err != nil {
		return err
	}
	defer s.forget(id)
	select {
	case reply, open := <-answer:
		switch {
		case !open:
			return s.gone(method)
		case reply.Error != nil:
			return requestFailure(method, reply.Error.Message)
		case result != nil && json.Unmarshal(reply.Result, result) != nil:
			return &agentrt.Error{Kind: agentrt.FailAgent, Message: "codex gave an unreadable answer to " + method}
		}
		return nil
	case <-ctx.Done():
		return contextFailure(ctx, "codex did not answer "+method+" in time")
	}
}

// gone is the failure of a request the process will not answer.
func (s *session) gone(method string) *agentrt.Error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dead != nil {
		return s.dead
	}
	return &agentrt.Error{Kind: agentrt.FailAgent, Message: "codex ended before it answered " + method}
}

// answered gives a reply to whoever waits for it.
func (s *session) answered(reply message) {
	key := string(reply.ID)
	s.mu.Lock()
	waiting := s.pending[key]
	delete(s.pending, key)
	s.mu.Unlock()
	if waiting != nil {
		waiting <- reply
	}
}

// reply answers a request of Codex.
func (s *session) reply(id json.RawMessage, result any) {
	_ = s.write(map[string]any{"id": id, "result": result})
}

func (s *session) replyError(id json.RawMessage) {
	_ = s.write(map[string]any{"id": id, "error": rpcError{Code: -32601, Message: refusal}})
}
