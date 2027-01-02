package acp

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// nameWait bounds how long a permission request without a tool name waits for the tool_call update
// that names it: a CLI may send only the toolCallId.
const nameWait = 250 * time.Millisecond

// thoughtEvery bounds how often a reasoning model is shown in the history.
const thoughtEvery = time.Minute

// update is one session/update of the CLI. Both spellings of every field are read: the protocol uses
// camelCase and agy mixes the two.
type update struct {
	SessionUpdate      string          `json:"sessionUpdate"`
	SessionUpdateSnake string          `json:"session_update"`
	MessageID          string          `json:"messageId"`
	MessageIDSnake     string          `json:"message_id"`
	Content            json.RawMessage `json:"content"`
	ToolCallID         string          `json:"toolCallId"`
	ToolCallIDSnake    string          `json:"tool_call_id"`
	Title              string          `json:"title"`
	Name               string          `json:"name"`
	Status             string          `json:"status"`
	RawInput           json.RawMessage `json:"rawInput"`
	RawInputSnake      json.RawMessage `json:"raw_input"`
	RawOutput          json.RawMessage `json:"rawOutput"`
	RawOutputSnake     json.RawMessage `json:"raw_output"`
	Mode               string          `json:"currentModeId"`
	ModeSnake          string          `json:"current_mode_id"`
}

type contentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// usageCounts are the tokens of one turn, in the answer of session/prompt. The input does not include what
// was read from or written to a cache.
type usageCounts struct {
	InputTokens       int64 `json:"inputTokens"`
	InputTokensSnake  int64 `json:"input_tokens"`
	OutputTokens      int64 `json:"outputTokens"`
	OutputTokensSnake int64 `json:"output_tokens"`
	Thought           int64 `json:"thoughtTokens"`
	CacheRead         int64 `json:"cachedReadTokens"`
	CacheReadSnake    int64 `json:"cached_read_tokens"`
	CacheWrite        int64 `json:"cachedWriteTokens"`
	CacheWriteSnake   int64 `json:"cached_write_tokens"`
}

func first(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func first64(a, b int64) int64 {
	if a != 0 {
		return a
	}
	return b
}

func firstRaw(a, b json.RawMessage) json.RawMessage {
	if len(a) > 0 && string(a) != "null" {
		return a
	}
	return b
}

func (u update) kind() string       { return first(u.SessionUpdate, u.SessionUpdateSnake) }
func (u update) toolCallID() string { return first(u.ToolCallID, u.ToolCallIDSnake) }
func (u update) input() json.RawMessage {
	return firstRaw(u.RawInput, u.RawInputSnake)
}
func (u update) output() json.RawMessage {
	return firstRaw(u.RawOutput, u.RawOutputSnake)
}
func (u update) mode() string { return first(u.Mode, u.ModeSnake) }

// text is the text of an agent_message_chunk. content is an object there and an array in a
// tool_call_update, so it is read only when it parses as the object of a chunk.
func (u update) text() string {
	var c contentBlock
	if json.Unmarshal(u.Content, &c) != nil {
		return ""
	}
	return c.Text
}

// ended says whether a tool_call_update carries the end of the tool call. An intermediate status
// is not a result.
func (u update) ended() bool {
	switch u.Status {
	case "pending", "in_progress":
		return false
	}
	return true
}

func (u update) failed() bool { return u.Status == "failed" || u.Status == "error" }

func (u *usageCounts) agentrtUsage() agentrt.Usage {
	cached := first64(u.CacheRead, u.CacheReadSnake) + first64(u.CacheWrite, u.CacheWriteSnake)
	return agentrt.Usage{
		Input:       first64(u.InputTokens, u.InputTokensSnake) + cached,
		CachedInput: cached,
		Output:      first64(u.OutputTokens, u.OutputTokensSnake) + u.Thought,
		Known:       true,
	}
}

func (s *session) onNotification(method string, params json.RawMessage) {
	// An unknown notification is ignored.
	if method != "session/update" {
		return
	}
	s.onUpdate(params)
}

func (s *session) onUpdate(params json.RawMessage) {
	var p struct {
		SessionID      string          `json:"sessionId"`
		SessionIDSnake string          `json:"session_id"`
		Update         json.RawMessage `json:"update"`
	}
	if json.Unmarshal(params, &p) != nil || len(p.Update) == 0 {
		return
	}
	sid := first(p.SessionID, p.SessionIDSnake)
	if sid != "" && sid != s.sessionID() {
		return
	}
	var u update
	if json.Unmarshal(p.Update, &u) != nil || s.violated() {
		return
	}
	// A tool_call must name a sandbox tool; a later update is checked when it names a tool.
	if kind := u.kind(); s.spec.ForeignTool != nil && (kind == "tool_call" || kind == "tool_call_update" && u.Name != "") {
		if s.spec.ForeignTool(u.Name, u.input()) {
			s.endForeign(u.toolCallID(), first(u.Name, first(u.Title, "unnamed")))
			return
		}
	}
	switch u.kind() {
	case "agent_message_chunk":
		text := u.text()
		if text == "" {
			return
		}
		s.mu.Lock()
		id := first(u.MessageID, u.MessageIDSnake)
		if id != "" && s.textMessageID != "" && id != s.textMessageID {
			s.text.Reset()
		}
		if id != "" {
			s.textMessageID = id
		}
		s.text.WriteString(text)
		s.mu.Unlock()
		s.emit(agentrt.Event{Kind: agentrt.EventText, Text: text})
	case "tool_call":
		callID := u.toolCallID()
		name := first(u.Name, u.Title)
		if callID != "" && name != "" {
			s.mu.Lock()
			s.toolNames[callID] = name
			s.mu.Unlock()
		}
		s.emit(agentrt.Event{Kind: agentrt.EventToolCall, CallID: callID, Tool: name, Input: string(u.input())})
	case "tool_call_update":
		if !u.ended() {
			return
		}
		s.emit(agentrt.Event{
			Kind:    agentrt.EventToolResult,
			CallID:  u.toolCallID(),
			Output:  string(u.output()),
			IsError: u.failed(),
		})
	case "agent_thought_chunk":
		// The text of the reasoning stays out of the history. The notice says that the model works, so a
		// long reasoning is not taken for a silent run.
		s.mu.Lock()
		due := time.Since(s.thoughtAt) >= thoughtEvery
		if due {
			s.thoughtAt = time.Now()
		}
		s.mu.Unlock()
		if due {
			s.notice("the model is reasoning")
		}
	// usage_update is ignored: it has the size of the context and the cost of the session. The tokens come
	// in the answer of session/prompt.
	case "current_mode_update":
		s.notice("mode: " + u.mode())
	}
}

// onRequest answers every request of the CLI, so nothing waits for an answer that never comes.
func (s *session) onRequest(req serverRequest) {
	switch {
	case req.Method == "session/request_permission":
		s.answerPermission(req)
	case strings.HasPrefix(req.Method, "fs/"), strings.HasPrefix(req.Method, "terminal/"):
		// The client announced no file-system and no terminal capability. Refuse and say so.
		s.emit(agentrt.Event{Kind: agentrt.EventRefused, Text: "refused " + req.Method + ": the client has no file-system or terminal capability"})
		s.conn.replyError(req.ID, -32601, "capability not available")
	default:
		s.conn.replyError(req.ID, -32601, "method not found")
	}
}

// answerPermission answers session/request_permission. Only a sandbox tool is allowed; every other
// tool, including the tools of the CLI itself, is refused and shown as EventRefused.
func (s *session) answerPermission(req serverRequest) {
	var p struct {
		ToolCall struct {
			ToolCallID      string          `json:"toolCallId"`
			ToolCallIDSnake string          `json:"tool_call_id"`
			Title           string          `json:"title"`
			Name            string          `json:"name"`
			RawInput        json.RawMessage `json:"rawInput"`
		} `json:"toolCall"`
		Options []struct {
			OptionID      string `json:"optionId"`
			OptionIDSnake string `json:"option_id"`
			Kind          string `json:"kind"`
		} `json:"options"`
	}
	_ = json.Unmarshal(req.Params, &p)
	callID := first(p.ToolCall.ToolCallID, p.ToolCall.ToolCallIDSnake)
	name, title := p.ToolCall.Name, p.ToolCall.Title
	if name == "" && title == "" && callID != "" {
		name = s.nameOf(callID)
	}
	label := first(name, title)
	var allowed bool
	if s.spec.ForeignTool != nil {
		allowed = !s.violated() && !s.spec.ForeignTool(p.ToolCall.Name, p.ToolCall.RawInput)
	} else {
		allowed = s.allowed(name) || s.allowed(title)
	}

	want := "reject"
	if allowed {
		want = "allow"
	} else {
		if label == "" {
			label = "tool call " + callID
		}
		s.emit(agentrt.Event{
			Kind: agentrt.EventRefused,
			Tool: label,
			Text: "refused " + label + ": not a sandbox tool",
		})
	}
	for _, o := range p.Options {
		optionID := first(o.OptionID, o.OptionIDSnake)
		if optionID != "" && strings.HasPrefix(o.Kind, want) {
			s.conn.reply(req.ID, map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": optionID}})
			return
		}
	}
	s.conn.reply(req.ID, map[string]any{"outcome": map[string]any{"outcome": "cancelled"}})
}

// allowed says whether a tool name is one of the sandbox tools of the run.
func (s *session) allowed(name string) bool {
	if name == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tools[name]
}

// nameOf looks the name of a tool call up in the tool_call updates the CLI already sent.
func (s *session) nameOf(callID string) string {
	deadline := time.Now().Add(nameWait)
	for {
		s.mu.Lock()
		name := s.toolNames[callID]
		s.mu.Unlock()
		if name != "" || !time.Now().Before(deadline) {
			return name
		}
		time.Sleep(5 * time.Millisecond)
	}
}
