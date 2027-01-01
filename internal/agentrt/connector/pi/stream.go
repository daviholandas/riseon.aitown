package pi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// maxLine bounds what is parsed: a file the agent writes can be large, but not this large.
const maxLine = 16 << 20

// record is every field of the lines of pi the connector reads. Unknown types and fields are ignored, so a newer
// version does not break a run.
type record struct {
	Type string `json:"type"`

	// response
	ID      string          `json:"id"`
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data"`
	Error   json.RawMessage `json:"error"`

	// message_end, and the notify of an extension, which has a text there
	Message json.RawMessage `json:"message"`

	// tool_execution_start and tool_execution_end
	ToolCallID string          `json:"toolCallId"`
	ToolName   string          `json:"toolName"`
	Args       json.RawMessage `json:"args"`
	Result     json.RawMessage `json:"result"`
	IsError    bool            `json:"isError"`

	// auto_retry_start, summarization_retry_scheduled and compaction_end
	ErrorMessage string `json:"errorMessage"`

	// extension_ui_request
	Method    string `json:"method"`
	StatusKey string `json:"statusKey"`
}

type content struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type usage struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cacheRead"`
	CacheWrite int64 `json:"cacheWrite"`
}

// agentrt counts the whole prompt, of which the cached part is what was read from or written to the cache. The
// output of pi already has the reasoning.
func (u usage) agentrt() agentrt.Usage {
	cached := max(u.CacheRead, 0) + max(u.CacheWrite, 0)
	return agentrt.Usage{Input: max(u.Input, 0) + cached, CachedInput: cached, Output: max(u.Output, 0), Known: true}
}

type message struct {
	Role         string          `json:"role"`
	Content      json.RawMessage `json:"content"`
	StopReason   string          `json:"stopReason"`
	ErrorMessage string          `json:"errorMessage"`
	Usage        usage           `json:"usage"`
}

// text joins the text blocks of a content, which may also be a plain string.
func text(raw json.RawMessage) string {
	var plain string
	if json.Unmarshal(raw, &plain) == nil {
		return plain
	}
	var blocks []content
	_ = json.Unmarshal(raw, &blocks)
	var b strings.Builder
	for _, block := range blocks {
		if block.Type == "text" {
			b.WriteString(block.Text)
		}
	}
	return b.String()
}

// read follows stdout until the process ends. pi separates records with a line feed only, as the host does.
func (s *session) read() {
	defer close(s.done)
	for line := range s.process.Lines() {
		s.handle(line)
	}
	<-s.process.Done()
	s.exited()
}

// exited settles whatever the end of the process left open.
func (s *session) exited() {
	s.mu.Lock()
	s.ended = true
	if s.dead == nil {
		s.dead = exitFailure(s.process)
	}
	failure, t := s.dead, s.turn
	for _, waiting := range s.pending {
		close(waiting)
	}
	clear(s.pending)
	canceling := t != nil && t.canceling
	s.mu.Unlock()
	switch {
	case t == nil:
	case canceling:
		s.finish(t, s.partial(t), nil)
	default:
		s.finish(t, s.partial(t), failure)
	}
}

func (s *session) handle(line []byte) {
	if len(bytes.TrimSpace(line)) == 0 {
		return
	}
	if len(line) > maxLine {
		s.oversized(line)
		return
	}
	var r record
	if err := json.Unmarshal(line, &r); err != nil || r.Type == "" {
		if s.garbage++; s.garbage <= 3 {
			s.emitter.notice("pi wrote a line that is not a protocol message")
		}
		return
	}
	switch r.Type {
	case "response":
		s.answered(r)
	case "message_end":
		s.messageEnd(r)
	case "tool_execution_start":
		s.toolStart(r)
	case "tool_execution_end":
		s.toolEnd(r)
	case "agent_settled":
		s.settled()
	case "auto_retry_start", "summarization_retry_scheduled":
		failure := providerFailure(r.ErrorMessage)
		s.emitter.send(agentrt.Event{Kind: agentrt.EventRetry, Text: failure.Message, Failure: failure})
	case "compaction_start":
		s.emitter.notice("pi is summarizing the session to make room")
	case "compaction_end":
		s.compacted(r)
	case "extension_ui_request":
		s.extensionUI(r)
	case "extension_error":
		s.abort(&agentrt.Error{Kind: agentrt.FailInfra, Message: "an extension of pi failed"})
	default:
		// Among these are the pieces of an answer that is being written.
		s.emitter.alive()
	}
}

// oversized reads only the type of a line that is too large, because a lost end of turn would hang the run.
func (s *session) oversized(line []byte) {
	var envelope struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(line, &envelope)
	switch envelope.Type {
	case "agent_settled", "response", "message_end":
		s.abort(&agentrt.Error{Kind: agentrt.FailAgent, Message: "the answer of pi is too large"})
	default:
		// agent_end repeats the whole run, and is not read.
		s.emitter.alive()
	}
}

// answered gives a response to whoever waits for it.
func (s *session) answered(r record) {
	var reason string
	_ = json.Unmarshal(r.Error, &reason)
	s.mu.Lock()
	waiting := s.pending[r.ID]
	delete(s.pending, r.ID)
	s.mu.Unlock()
	if waiting != nil {
		waiting <- response{Success: r.Success, Error: reason, Data: r.Data}
	}
}

// running is the turn in progress, or nil.
func (s *session) running() *turn {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.turn == nil || s.turn.finished {
		return nil
	}
	return s.turn
}

func (s *session) messageEnd(r record) {
	var m message
	t := s.running()
	if t == nil || json.Unmarshal(r.Message, &m) != nil {
		return
	}
	switch m.Role {
	case "user":
		s.delivered(text(m.Content))
	case "assistant":
		s.assistant(t, m)
	}
}

// delivered marks a queued message as delivered: pi shows it as a message of the user when it gives it to the model.
func (s *session) delivered(shown string) {
	s.mu.Lock()
	var record *sent
	for i, queued := range s.queued {
		if queued.text == shown {
			record = queued
			s.queued = append(s.queued[:i], s.queued[i+1:]...)
			break
		}
	}
	s.mu.Unlock()
	if record != nil {
		s.settle(record, agentrt.Delivered)
	}
}

// assistant is the end of one call to the model.
func (s *session) assistant(t *turn, m message) {
	answer := text(m.Content)
	used := m.Usage.agentrt()
	counted := used.Input+used.Output > 0
	s.mu.Lock()
	provider, model := s.provider, s.model
	if counted {
		t.usage = sum(t.usage, used)
	}
	switch m.StopReason {
	case "error":
		t.failure = providerFailure(m.ErrorMessage)
	case "aborted":
		// Cleared at the end when it was the factory that aborted.
		t.failure = &agentrt.Error{Kind: agentrt.FailAgent, Message: "pi aborted the turn by itself"}
	default:
		t.failure = nil
		if answer != "" {
			t.answer = answer
		}
	}
	s.mu.Unlock()
	if answer != "" {
		s.emitter.send(agentrt.Event{Kind: agentrt.EventText, Text: bound(answer)})
	}
	if counted {
		s.emitter.send(agentrt.Event{Kind: agentrt.EventModel, Provider: provider, Model: model, Usage: used})
	}
	switch {
	case m.StopReason == "length":
		s.emitter.notice("the answer was cut at the output limit of the model")
	case m.StopReason == "error" && m.ErrorMessage != "":
		// The runtime redacts and bounds the detail before it stores it.
		s.emitter.notice("the provider answered: " + bound(m.ErrorMessage))
	}
}

// toolStart reports a call of the model. A name that is not a sandbox tool is refused: pi does not have such a tool,
// and the guard of the image blocks it if it ever has one.
func (s *session) toolStart(r record) {
	name, sandbox := strings.CutPrefix(r.ToolName, toolPrefix)
	s.sequence++
	// The id of pi comes from the model, which may repeat it.
	c := &call{id: fmt.Sprintf("pi-%d", s.sequence), refused: !sandbox || !s.known[name]}
	s.calls[r.ToolCallID] = c
	if c.refused {
		s.emitter.refused(c.id, bound(r.ToolName), "refused "+bound(r.ToolName)+": not a sandbox tool")
		return
	}
	s.emitter.send(agentrt.Event{Kind: agentrt.EventToolCall, CallID: c.id, Tool: name, Input: bound(string(r.Args))})
}

func (s *session) toolEnd(r record) {
	c := s.calls[r.ToolCallID]
	if c == nil {
		return
	}
	delete(s.calls, r.ToolCallID)
	if c.refused {
		if !r.IsError {
			s.abort(&agentrt.Error{Kind: agentrt.FailAgent, Message: "pi ran a tool that is not a sandbox tool"})
		}
		return
	}
	var result struct {
		Content json.RawMessage `json:"content"`
	}
	_ = json.Unmarshal(r.Result, &result)
	s.emitter.send(agentrt.Event{Kind: agentrt.EventToolResult, CallID: c.id, Output: bound(text(result.Content)), IsError: r.IsError})
}

// compacted counts the call to the model that wrote the summary.
func (s *session) compacted(r record) {
	if r.ErrorMessage != "" {
		s.emitter.notice("pi could not summarize the session: " + bound(r.ErrorMessage))
	}
	var result struct {
		Usage *usage `json:"usage"`
	}
	t := s.running()
	if t == nil || json.Unmarshal(r.Result, &result) != nil || result.Usage == nil {
		return
	}
	used := result.Usage.agentrt()
	s.mu.Lock()
	t.usage = sum(t.usage, used)
	provider, model := s.provider, s.model
	s.mu.Unlock()
	s.emitter.send(agentrt.Event{Kind: agentrt.EventModel, Provider: provider, Model: model, Usage: used})
}

// settled is the end of a turn: pi will not go on by itself, after retries and queued messages.
func (s *session) settled() {
	t := s.running()
	if t == nil {
		return
	}
	outcome := s.partial(t)
	s.mu.Lock()
	canceling, failure := t.canceling, t.failure
	s.mu.Unlock()
	if canceling {
		failure = nil
	}
	s.finish(t, outcome, failure)
}

// extensionUI handles what an extension asks of the user. Nobody is there to answer.
func (s *session) extensionUI(r record) {
	var shown string
	_ = json.Unmarshal(r.Message, &shown)
	switch r.Method {
	case "setStatus":
		if r.StatusKey == guardStatus && !s.isGuarded {
			s.isGuarded = true
			close(s.guarded)
		}
	case "notify":
		// pi only warns when the sandbox server does not connect, and then runs without tools.
		if strings.Contains(shown, "MCP server") {
			s.emitter.notice("pi: " + bound(shown))
			s.abort(&agentrt.Error{Kind: agentrt.FailInfra, Message: "pi could not connect to the sandbox tools"})
			return
		}
		s.emitter.notice("pi: " + bound(shown))
	case "select", "confirm", "input", "editor":
		_ = s.write(map[string]any{"type": "extension_ui_response", "id": r.ID, "cancelled": true})
		s.emitter.refused("", r.Method, "refused a question of pi")
	}
}
