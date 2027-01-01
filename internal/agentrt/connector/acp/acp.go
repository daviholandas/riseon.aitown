// Package acp drives a CLI that speaks the Agent Client Protocol: JSON-RPC 2.0 over newline-delimited
// stdio. The omp and agy connectors share this package; a CLI gives its arguments, its files, the
// mcpServers entry of its sandbox tools and whether it has a system channel.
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
	// Validate refuses a run before the program starts. Nil accepts every run that passed the roles.
	Validate func(req agentrt.StartRequest) *agentrt.Error
	// Args builds the program arguments of one run.
	Args func(req agentrt.StartRequest) []string
	// Files are written to the private working directory of the run before the start. Nil for a CLI
	// that needs no file.
	Files func(req agentrt.StartRequest) map[string][]byte
	// MCP says how the CLI reaches the sandbox tools.
	MCP agentrt.MCPTransport
	// Sandbox is the mcpServers entry of session/new for the endpoint of the run.
	Sandbox func(endpoint string) map[string]any
	// SystemPrompt moves the instructions of the role to session/new, for a CLI with a system
	// channel. Nil sends them as the first part of the prompt, separated from the task.
	SystemPrompt func(params map[string]any, instructions string)
	// SetModel picks the model of the run after session/new, for a CLI that takes no model argument.
	// Nil uses the model argument of the CLI.
	SetModel func(sessionID, model string) (method string, params map[string]any)
}

type connector struct{ spec Spec }

// New returns the connector for one CLI that speaks the Agent Client Protocol.
func New(spec Spec) agentrt.Connector { return connector{spec: spec} }

func (c connector) CLI() agentrt.CLI { return c.spec.CLI }

func (c connector) Start(ctx context.Context, req agentrt.StartRequest) (agentrt.Session, error) {
	if err := c.check(req); err != nil {
		return nil, err
	}
	var files map[string][]byte
	if c.spec.Files != nil {
		files = c.spec.Files(req)
	}
	proc, err := req.Host.Launch(ctx, agentrt.LaunchSpec{
		RunID:   req.RunID,
		Args:    func(string) []string { return c.spec.Args(req) },
		Files:   files,
		MCP:     c.spec.MCP,
		Handler: req.MCP,
	})
	if err != nil {
		return nil, &agentrt.Error{Kind: agentrt.FailInfra, Message: "start the CLI failed"}
	}
	s := newSession(c.spec, req, proc)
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
	if c.spec.Validate != nil {
		return c.spec.Validate(req)
	}
	return nil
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
	steering      bool
	tools         map[string]bool
	toolNames     map[string]string
	turn          *turn
	text          strings.Builder
	textMessageID string
	thoughtAt     time.Time
	closed        bool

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
		// omp names a tool of the sandbox server mcp__sandbox_<tool>, without a sandbox_ prefix of
		// the tool name: sandbox_run_command becomes mcp__sandbox_run_command. The plain name and
		// the other spellings are accepted too.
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

	raw, err := s.conn.call(ctx, "initialize", map[string]any{
		"protocolVersion": 1,
		// The client offers no file-system and no terminal: the CLI only has the sandbox tools, and a
		// request for anything else is refused.
		"clientCapabilities": map[string]any{
			"fs":       map[string]any{"readTextFile": false, "writeTextFile": false},
			"terminal": false,
		},
	})
	if err != nil {
		return s.classify(err, "initialize")
	}
	var init struct {
		Meta struct {
			Steering struct {
				Supported bool `json:"supported"`
			} `json:"steering"`
		} `json:"_meta"`
	}
	if json.Unmarshal(raw, &init) == nil {
		s.mu.Lock()
		s.steering = init.Meta.Steering.Supported
		s.mu.Unlock()
	}

	params := map[string]any{
		"cwd":        s.proc.WorkDir(),
		"mcpServers": []map[string]any{s.spec.Sandbox(s.proc.MCPEndpoint())},
	}
	if s.spec.SystemPrompt != nil && s.req.Instructions != "" {
		s.spec.SystemPrompt(params, s.req.Instructions)
	}
	raw, err = s.conn.call(ctx, "session/new", params)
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
	if s.turn != nil && !s.turn.ended {
		s.mu.Unlock()
		// A second session/prompt during a turn cancels it in omp: never do that.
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
	t.outcome = outcome
	t.err = failure
	t.ended = true
	s.mu.Unlock()
	close(t.done)
}

// Send delivers a message into the running turn. Only a CLI that advertises the steering extension
// takes a message during a turn; it must never get a second session/prompt, which cancels the turn.
func (s *session) Send(ctx context.Context, msg agentrt.Message) (agentrt.Delivery, error) {
	s.mu.Lock()
	steering := s.steering
	running := s.turn != nil && !s.turn.ended
	id := s.id
	s.mu.Unlock()
	if !steering || !running {
		s.delivery(msg.ID, agentrt.NotDelivered)
		return agentrt.NotDelivered, nil
	}
	if _, err := s.conn.call(ctx, steeringMethod, map[string]any{
		"sessionId": id,
		"prompt":    []map[string]any{{"type": "text", "text": msg.Text}},
	}); err != nil {
		s.delivery(msg.ID, agentrt.NotDelivered)
		return agentrt.NotDelivered, nil
	}
	s.delivery(msg.ID, agentrt.Delivered)
	return agentrt.Delivered, nil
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
