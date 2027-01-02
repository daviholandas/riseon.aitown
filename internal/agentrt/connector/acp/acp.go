// Package acp drives a CLI that speaks the Agent Client Protocol: JSON-RPC 2.0 over newline-delimited
// stdio. A CLI gives its arguments, the mcpServers entry of its sandbox tools and whether it has a system
// channel. The agy connector uses it.
package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// promptSeparator keeps the instructions of the role apart from the task in the first prompt of a
// CLI that has no system channel.
const promptSeparator = "\n\n---\n\nThe task to do now:\n\n"

// Spec describes one CLI that speaks the Agent Client Protocol.
type Spec struct {
	CLI agentrt.CLI
	// Roles are the roles the CLI takes. Empty accepts every role.
	Roles []agentrt.Role
	// Args builds the program arguments of one run.
	Args func(req agentrt.StartRequest) []string
	// MCP says how the CLI reaches the sandbox tools.
	MCP agentrt.MCPTransport
	// Sandbox is the mcpServers entry of session/new for the endpoint of the run.
	Sandbox func(endpoint string) map[string]any
	// SystemPrompt moves the instructions of the role to session/new, for a CLI with a system
	// channel. Nil sends them as the first part of the prompt, separated from the task.
	SystemPrompt func(params map[string]any, req agentrt.StartRequest)
	// SetModel picks the model of the run after session/new, for a CLI that takes no model argument.
	// Nil uses the model argument of the CLI.
	SetModel func(sessionID, model string) (method string, params map[string]any)
	// ForeignTool is for a CLI whose own tools cannot be trusted: it says whether a tool call does not
	// go to the sandbox. Such a call seen in the stream ends the run as a failure, and its permission
	// request is refused. Nil accepts the names of the sandbox tools.
	ForeignTool func(name string, input json.RawMessage) bool
	// ConfirmTools holds the first prompt until the CLI listed the sandbox tools.
	ConfirmTools bool
}

type connector struct{ spec Spec }

// New returns the connector for one CLI that speaks the Agent Client Protocol.
func New(spec Spec) agentrt.Connector { return connector{spec: spec} }

func (c connector) CLI() agentrt.CLI { return c.spec.CLI }

func (c connector) Start(ctx context.Context, req agentrt.StartRequest) (agentrt.Session, error) {
	if err := c.check(req); err != nil {
		return nil, err
	}
	listed := make(chan struct{})
	if c.spec.ConfirmTools {
		req.MCP = confirmList(req.MCP, listed)
	}
	proc, err := req.Host.Launch(ctx, agentrt.LaunchSpec{
		RunID:   req.RunID,
		Args:    func(string) []string { return c.spec.Args(req) },
		MCP:     c.spec.MCP,
		Handler: req.MCP,
	})
	if err != nil {
		return nil, &agentrt.Error{Kind: agentrt.FailInfra, Message: "start the CLI failed"}
	}
	s := newSession(c.spec, req, proc)
	s.listed = listed
	if err := s.start(ctx); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (c connector) check(req agentrt.StartRequest) *agentrt.Error {
	if len(c.spec.Roles) > 0 && !slices.Contains(c.spec.Roles, req.Role) {
		return &agentrt.Error{Kind: agentrt.FailAgent, Message: string(c.spec.CLI) + " takes no " + string(req.Role) + " role"}
	}
	return nil
}

// toolsWait bounds the wait for tools/list after session/new.
const toolsWait = 10 * time.Second

// confirmList closes listed when the CLI asks for the sandbox tools.
func confirmList(next agentrt.MCPHandler, listed chan struct{}) agentrt.MCPHandler {
	var once sync.Once
	return func(ctx context.Context, data json.RawMessage) json.RawMessage {
		var m struct {
			Method string `json:"method"`
		}
		answer := next(ctx, data)
		if json.Unmarshal(data, &m) == nil && m.Method == "tools/list" {
			once.Do(func() { close(listed) })
		}
		return answer
	}
}

// session is one run of one CLI: one ACP session and the turn that runs in it.
type session struct {
	spec Spec
	req  agentrt.StartRequest
	proc agentrt.Process
	conn *conn

	provider string
	model    string

	// emitMu keeps the events in one order across the reader, the request handler and turn waits.
	emitMu sync.Mutex

	mu            sync.Mutex
	id            string
	tools         map[string]bool
	toolNames     map[string]string
	turn          *turn
	text          strings.Builder
	textMessageID string
	thoughtAt     time.Time
	closed        bool
	// violation is set when the CLI used a tool of its own: the session takes no further turn.
	violation *agentrt.Error

	listed    <-chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup
}

// turn is one session/prompt and how it ended.
type turn struct {
	done    chan struct{}
	outcome agentrt.Outcome
	err     *agentrt.Error
	ended   bool
}

func newSession(spec Spec, req agentrt.StartRequest, proc agentrt.Process) *session {
	provider, model := splitModel(req.Model)
	s := &session{
		spec: spec, req: req, proc: proc,
		provider: provider, model: model,
		tools: map[string]bool{}, toolNames: map[string]string{},
	}
	for _, tool := range req.Tools.List() {
		// A CLI may name a tool of the sandbox server with a prefix of the server, with or without the
		// sandbox_ of the tool name. The plain name and those spellings are accepted.
		s.tools[tool.Name] = true
		s.tools["mcp__sandbox_"+tool.Name] = true
		s.tools["mcp__sandbox_"+strings.TrimPrefix(tool.Name, "sandbox_")] = true
		s.tools["mcp__sandbox__"+tool.Name] = true
	}
	return s
}

// splitModel cuts a model of the form provider/model. A model without a slash has no provider.
func splitModel(model string) (provider, name string) {
	if provider, name, ok := strings.Cut(model, "/"); ok {
		return provider, name
	}
	return "", model
}

// start runs the handshake, opens the session and sends the first prompt.
func (s *session) start(ctx context.Context) error {
	s.conn = newConn(s.proc, s.onNotification, s.onRequest, s.onOversize)

	if _, err := s.conn.call(ctx, "initialize", map[string]any{
		"protocolVersion": 1,
		// The client offers no file-system and no terminal: the CLI only has the sandbox tools, and a
		// request for anything else is refused.
		"clientCapabilities": map[string]any{
			"fs":       map[string]any{"readTextFile": false, "writeTextFile": false},
			"terminal": false,
		},
	}); err != nil {
		return s.classify(err, "initialize")
	}

	params := map[string]any{
		"cwd":        s.proc.WorkDir(),
		"mcpServers": []map[string]any{s.spec.Sandbox(s.proc.MCPEndpoint())},
	}
	if s.spec.SystemPrompt != nil && s.req.Instructions != "" {
		s.spec.SystemPrompt(params, s.req)
	}
	raw, err := s.conn.call(ctx, "session/new", params)
	if err != nil {
		return s.classify(err, "session/new")
	}
	var created struct {
		SessionID      string `json:"sessionId"`
		SessionIDSnake string `json:"session_id"`
	}
	if json.Unmarshal(raw, &created) != nil {
		return &agentrt.Error{Kind: agentrt.FailAgent, Message: "session/new returned no session id"}
	}
	id := created.SessionID
	if id == "" {
		id = created.SessionIDSnake
	}
	if id == "" {
		return &agentrt.Error{Kind: agentrt.FailAgent, Message: "session/new returned no session id"}
	}
	s.mu.Lock()
	s.id = id
	s.mu.Unlock()

	if s.spec.ConfirmTools {
		select {
		case <-s.listed:
		case <-time.After(toolsWait):
			return &agentrt.Error{Kind: agentrt.FailAgent, Message: "the sandbox tools were not attached to the session"}
		case <-ctx.Done():
			return s.classify(ctx.Err(), "session/new")
		}
	}

	if s.spec.SetModel != nil && s.req.Model != "" {
		method, params := s.spec.SetModel(id, s.req.Model)
		if _, err := s.conn.call(ctx, method, params); err != nil {
			return s.classify(err, method)
		}
	}

	text := s.req.Prompt
	if s.spec.SystemPrompt == nil && s.req.Instructions != "" {
		text = s.req.Instructions + promptSeparator + s.req.Prompt
	}
	return s.beginTurn(ctx, text)
}

// beginTurn sends session/prompt and waits for its stop reason in the background. The CLI accepts
// the prompt when the line was written, so the first turn does not hold Start open until it ends.
func (s *session) beginTurn(ctx context.Context, text string) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return &agentrt.Error{Kind: agentrt.FailAgent, Message: "the session is closed"}
	}
	if s.violation != nil {
		failure := s.violation
		s.mu.Unlock()
		return failure
	}
	if s.turn != nil && !s.turn.ended {
		s.mu.Unlock()
		// A second session/prompt during a turn may cancel it: never do that.
		return &agentrt.Error{Kind: agentrt.FailAgent, Message: "a turn is already running"}
	}
	t := &turn{done: make(chan struct{})}
	s.turn = t
	s.text.Reset()
	s.textMessageID = ""
	id := s.id
	s.mu.Unlock()

	wait, err := s.conn.request("session/prompt", map[string]any{
		"sessionId": id,
		"prompt":    []map[string]any{{"type": "text", "text": text}},
	})
	if err != nil {
		failure := &agentrt.Error{Kind: agentrt.FailAgent, Message: "send the prompt failed"}
		s.mu.Lock()
		t.err = failure
		t.ended = true
		s.mu.Unlock()
		close(t.done)
		return failure
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		raw, err := wait(context.Background())
		s.finishTurn(t, raw, err)
	}()
	return nil
}

// finishTurn records how the turn ended and wakes Wait.
func (s *session) finishTurn(t *turn, raw json.RawMessage, callErr error) {
	var outcome agentrt.Outcome
	var failure *agentrt.Error
	var notice string
	if callErr != nil {
		switch {
		case s.isClosed():
			failure = &agentrt.Error{Kind: agentrt.FailCancelled, Message: "the session was closed"}
		case errors.Is(callErr, errConnClosed), errors.Is(callErr, errWrite):
			failure = &agentrt.Error{
				Kind:    agentrt.FailAgent,
				Message: fmt.Sprintf("the program ended (exit code %d)", s.proc.ExitCode()),
			}
		default:
			failure = s.classify(callErr, "session/prompt")
		}
	} else {
		var res struct {
			StopReason      string       `json:"stopReason"`
			StopReasonSnake string       `json:"stop_reason"`
			Usage           *usageCounts `json:"usage"`
		}
		_ = json.Unmarshal(raw, &res)
		reason := res.StopReason
		if reason == "" {
			reason = res.StopReasonSnake
		}
		s.mu.Lock()
		outcome = agentrt.Outcome{
			Text:     s.text.String(),
			Provider: s.provider,
			Model:    s.model,
		}
		s.mu.Unlock()
		// agy ends a turn it could not run with a warning as its answer and no usage.
		if res.Usage == nil && strings.HasPrefix(outcome.Text, "⚠") {
			failure = s.classify(&rpcError{Message: outcome.Text}, "session/prompt")
		}
		// The tokens of the whole turn come in the answer of session/prompt, so a token limit acts at the
		// end of a turn. The event goes out before the turn ends: the runtime adds the turns of a run.
		if res.Usage != nil {
			outcome.Usage = res.Usage.agentrtUsage()
			s.emit(agentrt.Event{Kind: agentrt.EventModel, Provider: s.provider, Model: s.model, Usage: outcome.Usage})
		}
		switch reason {
		case "cancelled", "canceled":
			outcome.Canceled = true
		case "refusal":
			notice = "the model refused the request"
		case "max_tokens":
			notice = "the answer was cut at the output limit of the model"
		case "max_turn_requests":
			notice = "the turn reached the request limit of the CLI"
		}
	}
	if notice != "" {
		s.notice(notice)
	}
	s.mu.Lock()
	// A turn ended by a tool of the CLI itself already has its failure.
	if t.ended {
		s.mu.Unlock()
		return
	}
	t.outcome = outcome
	t.err = failure
	t.ended = true
	s.mu.Unlock()
	close(t.done)
}

// endForeign ends the run because the CLI used a tool of its own: the turn fails at once and the
// program is killed, so the result of that tool reaches nothing.
func (s *session) endForeign(callID, name string) {
	failure := &agentrt.Error{
		Kind:    agentrt.FailAgent,
		Message: string(s.spec.CLI) + " used a tool of its own (" + truncate(name, 64) + "): the run was stopped",
	}
	s.mu.Lock()
	if s.violation != nil {
		s.mu.Unlock()
		return
	}
	s.violation = failure
	t := s.turn
	open := t != nil && !t.ended
	if open {
		t.err, t.ended = failure, true
	}
	s.mu.Unlock()
	s.proc.Kill() // First: nothing may delay it.
	s.emit(agentrt.Event{Kind: agentrt.EventRefused, CallID: callID, Tool: name, Text: failure.Message})
	if open {
		close(t.done)
	}
}

func (s *session) violated() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.violation != nil
}

// Send cannot put a message into a running turn: the protocol has no way to, and a second session/prompt
// would cancel the turn.
func (s *session) Send(_ context.Context, msg agentrt.Message) (agentrt.Delivery, error) {
	s.delivery(msg.ID, agentrt.NotDelivered)
	return agentrt.NotDelivered, nil
}

func (s *session) Cancel(context.Context) error {
	if err := s.conn.notify("session/cancel", map[string]any{"sessionId": s.sessionID()}); err != nil {
		return &agentrt.Error{Kind: agentrt.FailAgent, Message: "cancel the turn failed"}
	}
	return nil
}

// Prompt starts the next turn after the previous one ended.
func (s *session) Prompt(ctx context.Context, text string) error {
	return s.beginTurn(ctx, text)
}

// Wait returns when the current turn ends.
func (s *session) Wait(ctx context.Context) (agentrt.Outcome, error) {
	s.mu.Lock()
	t := s.turn
	s.mu.Unlock()
	if t == nil {
		return agentrt.Outcome{}, &agentrt.Error{Kind: agentrt.FailAgent, Message: "no turn to wait for"}
	}
	select {
	case <-t.done:
		if t.err != nil {
			return agentrt.Outcome{}, t.err
		}
		return t.outcome, nil
	case <-ctx.Done():
		return agentrt.Outcome{}, &agentrt.Error{Kind: agentrt.FailCancelled, Message: "waiting for the turn was stopped"}
	}
}

// Close ends the program and releases every goroutine. It is safe to call it twice.
func (s *session) Close() {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		s.mu.Unlock()
		s.proc.Kill()
		s.conn.close()
		s.wg.Wait()
	})
}

func (s *session) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func (s *session) sessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.id
}

func (s *session) emit(ev agentrt.Event) {
	if ev.At.IsZero() {
		ev.At = time.Now()
	}
	s.emitMu.Lock()
	defer s.emitMu.Unlock()
	s.req.Emit(ev)
}

func (s *session) notice(text string) {
	s.emit(agentrt.Event{Kind: agentrt.EventNotice, Text: text})
}

func (s *session) delivery(messageID string, d agentrt.Delivery) {
	s.emit(agentrt.Event{Kind: agentrt.EventDelivery, MessageID: messageID, Delivery: d})
}

func (s *session) onOversize() {
	s.notice("ignored an oversized line of the CLI")
}
