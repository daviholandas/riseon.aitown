package claude

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// maxLine bounds what is parsed: a tool result can be large, but not this large.
const maxLine = 16 << 20

type header struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
}

type usage struct {
	Input         *int64 `json:"input_tokens"`
	CacheCreation *int64 `json:"cache_creation_input_tokens"`
	CacheRead     *int64 `json:"cache_read_input_tokens"`
	Output        *int64 `json:"output_tokens"`
}

// modelCall is the model call being streamed.
type modelCall struct {
	model string
	usage usage
}

type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

// read follows stdout until the process ends.
func (s *session) read() {
	defer close(s.done)
	for line := range s.process.Lines() {
		s.handle(line)
	}
	<-s.process.Done()
	s.ended()
}

// ended settles whatever the end of the process left open.
func (s *session) ended() {
	t := s.current()
	if t == nil {
		return
	}
	s.mu.Lock()
	finished, held, canceling := t.finished, t.held, t.canceling
	if s.dead == nil {
		s.dead = exitFailure(s.process)
	}
	failure := s.dead
	s.mu.Unlock()
	switch {
	case finished:
	case held, canceling:
		s.finish(t, s.partial(t), nil)
	default:
		s.finish(t, s.partial(t), failure)
	}
}

// handle reads one line. Unknown types and fields are ignored, so a newer version does not break a run.
func (s *session) handle(line []byte) {
	t := s.current()
	if t == nil || t.isDone() || len(bytes.TrimSpace(line)) == 0 {
		return
	}
	var head header
	if len(line) > maxLine {
		// Only the type is read: losing a result would leave the turn open for ever.
		if json.Unmarshal(line, &head) == nil && head.Type == "result" {
			s.abort(t, &agentrt.Error{Kind: agentrt.FailAgent, Message: "the answer of claude is too large"})
			return
		}
		s.emitter.notice("a line of claude was too large and was skipped")
		return
	}
	if err := json.Unmarshal(line, &head); err != nil {
		if s.garbage++; s.garbage <= 3 {
			s.emitter.notice("claude wrote a line that is not JSON")
		}
		return
	}
	switch head.Type {
	case "system":
		s.system(t, head.Subtype, line)
	case "stream_event":
		s.stream(t, line)
	case "assistant":
		s.assistant(t, line)
	case "user":
		s.user(t, line)
	case "command_lifecycle":
		s.lifecycle(t, line)
	case "rate_limit_event":
		s.rateLimit(t, line)
	case "control_request":
		s.refuse(line)
	case "control_response":
		s.controlResponse(t, line)
	case "result":
		s.result(t, line)
	}
}

func (s *session) system(t *turn, subtype string, line []byte) {
	switch subtype {
	case "init":
		var init struct {
			Model   string   `json:"model"`
			Tools   []string `json:"tools"`
			Servers []struct {
				Name   string `json:"name"`
				Status string `json:"status"`
			} `json:"mcp_servers"`
		}
		if json.Unmarshal(line, &init) != nil {
			return
		}
		s.mu.Lock()
		s.model = init.Model
		s.mu.Unlock()
		for _, tool := range init.Tools {
			if !strings.HasPrefix(tool, toolPrefix) {
				s.emitter.refused("", bound(tool), "claude started with a tool that is not a sandbox tool")
				s.abort(t, &agentrt.Error{Kind: agentrt.FailAgent, Message: "claude started with tools of its own"})
				return
			}
		}
		for _, server := range init.Servers {
			if server.Name == serverName && server.Status == "failed" {
				s.abort(t, &agentrt.Error{Kind: agentrt.FailInfra, Message: "claude could not reach the sandbox tools"})
				return
			}
		}
		s.accept(t)
	case "api_retry":
		s.retry(t, line)
	}
}

// retry reports a retry and gives up long before the ten attempts of Claude Code.
func (s *session) retry(t *turn, line []byte) {
	var r retryLine
	if json.Unmarshal(line, &r) != nil {
		return
	}
	failure := r.failure()
	if failure.Kind == agentrt.FailQuota {
		failure.RetryAt = s.resetsAt
		if failure.RetryAt.IsZero() && r.delay() >= longRetry {
			failure.RetryAt = time.Now().Add(r.delay())
		}
	}
	s.emitter.send(agentrt.Event{Kind: agentrt.EventRetry, Text: failure.Message, Failure: failure})
	if r.giveUp(failure.Kind) {
		s.abort(t, failure)
	}
}

func (s *session) rateLimit(t *turn, line []byte) {
	var event struct {
		Info struct {
			Status      string  `json:"status"`
			ResetsAt    int64   `json:"resetsAt"`
			Window      string  `json:"rateLimitType"`
			Utilization float64 `json:"utilization"`
			Overage     bool    `json:"isUsingOverage"`
		} `json:"rate_limit_info"`
	}
	if json.Unmarshal(line, &event) != nil {
		return
	}
	info := event.Info
	if info.ResetsAt > 0 {
		s.resetsAt = time.Unix(info.ResetsAt, 0)
	}
	switch {
	case info.Status == "rejected" && !info.Overage:
		s.abort(t, &agentrt.Error{Kind: agentrt.FailQuota, Message: "the claude plan has no room now", RetryAt: s.resetsAt})
	case info.Status == "allowed_warning" && !s.warned:
		s.warned = true
		s.emitter.notice(quotaWarning(info.Window, info.Utilization, s.resetsAt))
	}
}

func (s *session) stream(t *turn, line []byte) {
	s.emitter.alive()
	var wrapper struct {
		Event struct {
			Type    string `json:"type"`
			Usage   *usage `json:"usage"`
			Message struct {
				Model string `json:"model"`
				Usage usage  `json:"usage"`
			} `json:"message"`
		} `json:"event"`
	}
	if json.Unmarshal(line, &wrapper) != nil {
		return
	}
	switch event := wrapper.Event; event.Type {
	case "message_start":
		s.call = modelCall{model: event.Message.Model, usage: event.Message.Usage}
		s.mu.Lock()
		s.model = event.Message.Model
		s.mu.Unlock()
	case "message_delta":
		// Only this event has the length of the answer.
		if event.Usage != nil {
			s.call.usage = s.call.usage.with(*event.Usage)
		}
		total := s.call.usage.total()
		s.mu.Lock()
		t.calls = sum(t.calls, total)
		s.mu.Unlock()
		s.emitter.send(agentrt.Event{Kind: agentrt.EventModel, Provider: provider, Model: s.call.model, Usage: total})
	}
}

func (s *session) assistant(t *turn, line []byte) {
	var wrapper struct {
		Message struct {
			Model   string  `json:"model"`
			Content []block `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &wrapper) != nil {
		return
	}
	s.accept(t)
	// A synthetic message is Claude Code describing an API error; the result says it again.
	if wrapper.Message.Model == "<synthetic>" {
		return
	}
	for _, b := range wrapper.Message.Content {
		switch b.Type {
		case "text":
			s.mu.Lock()
			t.answer = b.Text
			s.mu.Unlock()
			s.emitter.send(agentrt.Event{Kind: agentrt.EventText, Text: bound(b.Text)})
		case "tool_use":
			name, sandbox := strings.CutPrefix(b.Name, toolPrefix)
			if !sandbox {
				s.emitter.refused(b.ID, bound(b.Name), "claude asked for a tool that is not a sandbox tool")
				continue
			}
			s.emitter.send(agentrt.Event{Kind: agentrt.EventToolCall, CallID: b.ID, Tool: name, Input: bound(string(b.Input))})
		}
	}
}

func (s *session) user(t *turn, line []byte) {
	var wrapper struct {
		UUID    string `json:"uuid"`
		Replay  bool   `json:"isReplay"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &wrapper) != nil {
		return
	}
	if wrapper.Replay {
		s.wasRead(t, wrapper.UUID)
		return
	}
	var blocks []block
	if json.Unmarshal(wrapper.Message.Content, &blocks) != nil {
		return
	}
	for _, b := range blocks {
		if b.Type == "tool_result" {
			s.emitter.send(agentrt.Event{Kind: agentrt.EventToolResult, CallID: b.ToolUseID, Output: bound(contentText(b.Content)), IsError: b.IsError})
		}
	}
}

// contentText reads the content of a tool result, which is a string or a list of blocks.
func contentText(content json.RawMessage) string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text
	}
	var blocks []block
	if json.Unmarshal(content, &blocks) != nil {
		return string(content)
	}
	var out strings.Builder
	for _, b := range blocks {
		out.WriteString(b.Text)
	}
	return out.String()
}

// wasRead records that Claude Code took a prompt or a message into the conversation.
func (s *session) wasRead(t *turn, uuid string) {
	if uuid == t.prompt {
		s.mu.Lock()
		t.started = true
		s.mu.Unlock()
		s.accept(t)
		return
	}
	s.settle(uuid, agentrt.Delivered)
}

func (s *session) lifecycle(t *turn, line []byte) {
	var event struct {
		UUID  string `json:"command_uuid"`
		State string `json:"state"`
	}
	if json.Unmarshal(line, &event) != nil {
		return
	}
	switch event.State {
	case "queued":
		if event.UUID == t.prompt {
			s.accept(t)
			return
		}
		s.mu.Lock()
		if m := s.uuids[event.UUID]; m != nil {
			m.acknowledge()
		}
		s.mu.Unlock()
	case "started", "completed":
		s.wasRead(t, event.UUID)
	case "cancelled", "discarded":
		s.dropped(t, event.UUID)
	}
}

// dropped records that Claude Code took something out of its queue without reading it.
func (s *session) dropped(t *turn, uuid string) {
	s.mu.Lock()
	unreadPrompt := uuid == t.prompt && !t.started
	canceling, held := t.canceling, t.held
	s.mu.Unlock()
	switch {
	case !unreadPrompt:
		// A held turn waits only for its unread messages. With the last one gone, no other result follows.
		if s.settle(uuid, agentrt.NotDelivered) && held && !s.unread(t) {
			s.finish(t, s.partial(t), nil)
		}
	case canceling:
		// Interrupted before it started: no result follows.
		s.finish(t, s.partial(t), nil)
	default:
		s.finish(t, s.partial(t), &agentrt.Error{Kind: agentrt.FailAgent, Message: "claude discarded the prompt"})
	}
}

func (s *session) controlResponse(t *turn, line []byte) {
	var wrapper struct {
		Response struct {
			Response struct {
				Cancelled []string `json:"cancelled"`
			} `json:"response"`
		} `json:"response"`
	}
	if json.Unmarshal(line, &wrapper) != nil {
		return
	}
	for _, uuid := range wrapper.Response.Response.Cancelled {
		s.dropped(t, uuid)
	}
}

// refuse answers a request of Claude Code. Nothing it may ask for is allowed, and silence would hang the turn.
func (s *session) refuse(line []byte) {
	var request struct {
		ID      string `json:"request_id"`
		Request struct {
			Subtype string `json:"subtype"`
			Tool    string `json:"tool_name"`
		} `json:"request"`
	}
	if json.Unmarshal(line, &request) != nil || request.ID == "" {
		return
	}
	_ = s.write(refusalLine(request.ID))
	s.emitter.refused("", bound(request.Request.Tool), "refused a "+bound(request.Request.Subtype)+" request of claude")
}

func (s *session) result(t *turn, line []byte) {
	var r resultLine
	if err := json.Unmarshal(line, &r); err != nil {
		s.abort(t, &agentrt.Error{Kind: agentrt.FailAgent, Message: "claude ended the turn with an unreadable result"})
		return
	}
	s.mu.Lock()
	// A result of something sent in an earlier turn does not end this one.
	stale := len(r.Inputs) > 0
	for _, uuid := range r.Inputs {
		stale = stale && !t.inputs[uuid]
	}
	if !stale {
		t.results = sum(t.results, r.Usage.total())
		if r.Text != "" && !r.IsError {
			t.answer = r.Text
		}
	}
	canceling := t.canceling
	s.mu.Unlock()
	if stale {
		return
	}
	s.accept(t)
	switch {
	case r.IsError && canceling:
		s.finish(t, s.partial(t), nil)
	case r.IsError:
		s.finish(t, s.partial(t), r.failure(s.resetsAt))
	case !canceling && s.unread(t):
		s.mu.Lock()
		t.held = true
		s.mu.Unlock()
	default:
		// A message still unread here would have had its own turn, had Cancel not dropped it.
		outcome := s.partial(t)
		outcome.Canceled = canceling && s.unread(t)
		s.finish(t, outcome, nil)
	}
}
