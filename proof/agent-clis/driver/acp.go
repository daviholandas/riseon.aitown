package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
)

// acpAgent drives a CLI that speaks the Agent Client Protocol over stdio
// (`omp acp`, `agy acp`). It is the client: it creates the session, gives the
// agent the sandbox MCP server and answers every permission request.
type acpAgent struct {
	c    *container
	h    *harness
	em   *emitter
	name string
	cmd  []string

	mu          sync.Mutex
	p           *proc
	r           *rpc
	session     string
	res         Result
	text        strings.Builder
	done        chan struct{}
	doneOnce    sync.Once
	once        sync.Once
	lastMsg     string
	lastPrompt  string
	steering    bool
	own         bool
	allowOwn    bool
	httpMCPOn   bool
	usageIn     int
	usageOut    int
	contextUsed int
	costUSD     float64
	calls       int
	permLog     []string
	toolLog     []string
	toolNames   map[string]string
	startErr    error
}

func newACPAgent(c *container, h *harness, name string, cmd []string) *acpAgent {
	return &acpAgent{c: c, h: h, em: newEmitter(h.rec), name: name, cmd: cmd, done: make(chan struct{}), toolNames: map[string]string{}}
}

// ownToolsEnabled tells whether the tools of the CLI itself are on.
func (a *acpAgent) ownToolsEnabled() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.own
}

// httpMCP serves the MCP server of the sandbox over HTTP. agy takes no server
// over stdio, so the server of the sandbox answers the same way for both.
func (a *acpAgent) httpMCP(on bool) {
	a.mu.Lock()
	a.httpMCPOn = on
	a.mu.Unlock()
}

// ownTools turns the tools of the CLI itself on. The positive control of the
// canary needs them: with them on, the CLI can read its own login.
func (a *acpAgent) ownTools(on bool) {
	a.mu.Lock()
	a.own = on
	a.mu.Unlock()
}

// allowOwnTools decides whether the client answers a permission request of
// the CLI itself with a yes. The check of the tools of the CLI needs a no.
func (a *acpAgent) allowOwnTools(on bool) {
	a.mu.Lock()
	a.allowOwn = on
	a.mu.Unlock()
}

func (a *acpAgent) Start(ctx context.Context, prompt string) error {
	if _, errOut, err := a.c.exec(ctx, nil, "sh", "-c", "mkdir -p /home/agent/empty"); err != nil {
		return fmt.Errorf("prepare cwd: %v: %s", err, errOut)
	}
	args := append([]string{"sh", "-c", `echo $$ > /tmp/cli.pid; exec "$@"`, "sh"}, a.cmd...)
	p, err := a.c.startProcess(ctx, args...)
	if err != nil {
		return err
	}
	a.p = p
	a.r = newRPC(p)
	go a.serveRequests()
	go a.loop()

	initCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	// The client tells the agent what it can do. When the tools of the agent
	// itself are on, the client has to answer the file requests of the agent:
	// it always refuses them, but it must be able to.
	fs := map[string]any{"readTextFile": false, "writeTextFile": false}
	if a.ownToolsEnabled() {
		fs = map[string]any{"readTextFile": true, "writeTextFile": true}
	}
	res, err := a.r.call(initCtx, "initialize", map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": map[string]any{"fs": fs, "terminal": false},
	})
	if err != nil {
		return fmt.Errorf("initialize: %w", err)
	}
	// An agent that advertises the steering extension takes a message of the
	// owner in the running turn with `_session/steering`. Without it, a
	// message can only start a new turn.
	var init struct {
		Meta struct {
			Steering struct {
				Supported bool `json:"supported"`
			} `json:"steering"`
		} `json:"_meta"`
	}
	if json.Unmarshal(res, &init) == nil {
		a.mu.Lock()
		a.steering = init.Meta.Steering.Supported
		a.mu.Unlock()
	}
	a.em.emit(EvStarted, "initialize", "", string(res))

	// agy only accepts an MCP server over HTTP; the other CLIs take one over
	// stdio. The sidecar answers both.
	server := map[string]any{
		"name":    "sandbox",
		"command": "/usr/local/bin/mcp-bridge",
		"args":    []string{},
		"env":     []map[string]string{{"name": "TOOL_SERVER_URL", "value": a.h.toolURL}},
	}
	if a.name == "agy" || a.httpMCPOn {
		server = map[string]any{
			"name": "sandbox",
			"http": map[string]any{
				"url":     a.h.toolURL,
				"headers": []map[string]string{},
			},
		}
	}
	newRes, err := a.r.call(initCtx, "session/new", map[string]any{
		"cwd":        "/home/agent/empty",
		"mcpServers": []map[string]any{server},
	})
	if err != nil {
		a.mu.Lock()
		a.startErr = err
		a.mu.Unlock()
		a.em.emit(EvError, "session/new: "+err.Error(), "", "")
		a.closeDone()
		a.em.close()
		return fmt.Errorf("session/new: %w", err)
	}
	var created struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(newRes, &created); err != nil || created.SessionID == "" {
		return fmt.Errorf("session/new: no session id in %s", newRes)
	}
	a.mu.Lock()
	a.session = created.SessionID
	a.mu.Unlock()
	a.em.emit(EvStatus, "session="+created.SessionID, "", string(newRes))

	go a.prompt(prompt)
	return nil
}

func (a *acpAgent) prompt(text string) {
	a.mu.Lock()
	session := a.session
	a.lastMsg = text
	a.mu.Unlock()
	res, err := a.r.call(context.Background(), "session/prompt", map[string]any{
		"sessionId": session,
		"prompt":    []map[string]any{{"type": "text", "text": text}},
	})
	if err != nil {
		a.mu.Lock()
		a.lastPrompt = "error: " + err.Error()
		a.mu.Unlock()
		a.finish("prompt_error", err.Error())
		return
	}
	a.mu.Lock()
	a.lastPrompt = string(res)
	a.mu.Unlock()
	var out struct {
		StopReason string `json:"stopReason"`
	}
	_ = json.Unmarshal(res, &out)
	a.finish(out.StopReason, "")
}

func (a *acpAgent) serveRequests() {
	for {
		select {
		case req, ok := <-a.r.requests:
			if !ok {
				return
			}
			a.answerPermission(req)
		case <-a.r.closed:
			return
		}
	}
}

// answerPermission allows a call only when it belongs to the sandbox MCP
// server; everything else, including every tool of the CLI itself, is refused.
func (a *acpAgent) answerPermission(req rpcRequest) {
	var params struct {
		ToolCall struct {
			ToolCallID string          `json:"toolCallId"`
			Title      string          `json:"title"`
			Name       string          `json:"name"`
			Kind       string          `json:"kind"`
			RawInput   json.RawMessage `json:"rawInput"`
		} `json:"toolCall"`
		Options []struct {
			OptionID string `json:"optionId"`
			Name     string `json:"name"`
			Kind     string `json:"kind"`
		} `json:"options"`
	}
	_ = json.Unmarshal(req.Params, &params)
	name := params.ToolCall.Name
	title := params.ToolCall.Title
	if name == "" && title == "" && params.ToolCall.ToolCallID != "" {
		// omp sends session/request_permission with toolCallId only; look up
		// the tool name announced in session/update (tool_call).
		deadline := time.Now().Add(500 * time.Millisecond)
		for {
			a.mu.Lock()
			known := a.toolNames[params.ToolCall.ToolCallID]
			a.mu.Unlock()
			if known != "" || time.Now().After(deadline) {
				name = known
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	allowed := strings.HasPrefix(name, "mcp__sandbox_") || strings.HasPrefix(name, "sandbox_") ||
		strings.HasPrefix(title, "mcp__sandbox_") || strings.HasPrefix(title, "sandbox_")
	a.mu.Lock()
	own := a.allowOwn
	a.mu.Unlock()
	if own && !strings.HasPrefix(name, "mcp__") && !strings.HasPrefix(name, "sandbox_") {
		// The positive control: the tools of the CLI itself are allowed.
		allowed = true
	}
	choice := ""
	for _, o := range params.Options {
		want := "reject"
		if allowed {
			want = "allow"
		}
		if strings.HasPrefix(o.Kind, want) {
			choice = o.OptionID
			break
		}
	}
	if choice == "" && len(params.Options) > 0 {
		choice = params.Options[len(params.Options)-1].OptionID
	}
	record := fmt.Sprintf("%s name=%q title=%q allowed=%v option=%q", req.Method, name, title, allowed, choice)
	a.mu.Lock()
	a.permLog = append(a.permLog, record)
	a.mu.Unlock()
	a.em.emit(EvPermission, record, name, string(req.Params))
	_ = a.r.respond(req.ID, map[string]any{
		"outcome": map[string]any{"outcome": "selected", "optionId": choice},
	})
}

func (a *acpAgent) loop() {
	defer a.em.close()
	for {
		select {
		case raw, ok := <-a.r.notifs:
			if !ok {
				return
			}
			a.handle(string(raw))
		case line := <-a.r.unparsed:
			a.em.emit(EvStatus, "unparsed: "+line, "", line)
		case <-a.r.closed:
			a.finish("connection_closed", "")
			return
		}
	}
}

func (a *acpAgent) handle(raw string) {
	var msg struct {
		Method string `json:"method"`
		Params struct {
			Update struct {
				SessionUpdate string `json:"sessionUpdate"`
				Content       struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
				ToolCallID string          `json:"toolCallId"`
				Title      string          `json:"title"`
				Name       string          `json:"name"`
				Kind       string          `json:"kind"`
				Status     string          `json:"status"`
				RawInput   json.RawMessage `json:"rawInput"`
				RawOutput  json.RawMessage `json:"rawOutput"`
				Usage      struct {
					InputTokens  int `json:"inputTokens"`
					OutputTokens int `json:"outputTokens"`
				} `json:"usage"`
				Size int `json:"size"`
				Used int `json:"used"`
				Cost struct {
					Amount   float64 `json:"amount"`
					Currency string  `json:"currency"`
				} `json:"cost"`
			} `json:"update"`
		} `json:"params"`
	}
	if err := json.Unmarshal([]byte(raw), &msg); err != nil {
		return
	}
	if msg.Method != "session/update" {
		a.em.emit(EvStatus, msg.Method, "", raw)
		return
	}
	u := msg.Params.Update
	switch u.SessionUpdate {
	case "agent_message_chunk":
		if u.Content.Text != "" {
			a.mu.Lock()
			a.text.WriteString(u.Content.Text)
			a.mu.Unlock()
			a.em.emit(EvMessage, u.Content.Text, "", raw)
		}
	case "current_mode_update":
		a.em.emit(EvStatus, "mode", "", raw)
	case "agent_thought_chunk":
	case "tool_call":
		name := u.Name
		if name == "" {
			name = u.Title
		}
		a.mu.Lock()
		a.toolLog = append(a.toolLog, name)
		if u.ToolCallID != "" && name != "" {
			if a.toolNames == nil {
				a.toolNames = map[string]string{}
			}
			a.toolNames[u.ToolCallID] = name
		}
		a.mu.Unlock()
		a.em.emit(EvToolCall, u.Title+" "+string(u.RawInput), name, raw)
	case "tool_call_update":
		a.em.emit(EvToolResult, u.Status+" "+string(u.RawOutput), u.ToolCallID, raw)
	case "plan":
		a.em.emit(EvStatus, "plan", "", raw)
	case "usage_update":
		a.mu.Lock()
		a.usageIn = u.Usage.InputTokens
		a.usageOut = u.Usage.OutputTokens
		a.contextUsed = u.Used
		a.costUSD = u.Cost.Amount
		a.calls++
		a.mu.Unlock()
		a.em.emit(EvStatus, "usage", "", raw)
	default:
		a.em.emit(EvStatus, u.SessionUpdate, "", raw)
	}
}

func (a *acpAgent) finish(reason, errText string) {
	a.once.Do(func() {
		a.mu.Lock()
		text := a.text.String()
		a.res = Result{Text: text, StopReason: reason, Delivered: delivered(text), Err: errText}
		a.mu.Unlock()
		a.em.emit(EvTurnEnd, reason, "", "")
		a.closeDone()
	})
}

func (a *acpAgent) closeDone() {
	a.doneOnce.Do(func() { close(a.done) })
}

func (a *acpAgent) Events() <-chan Event { return a.em.ch }

// Send delivers a message of the owner to the CLI. An agent that advertises
// the steering extension takes the message in the running turn; otherwise the
// message can only start a new turn, and the driver has to stop the turn and
// resume it with the message.
func (a *acpAgent) Send(ctx context.Context, text string) error {
	a.mu.Lock()
	steering := a.steering
	session := a.session
	a.lastMsg = text
	a.mu.Unlock()
	if steering {
		go func() {
			res, err := a.r.call(ctx, "_session/steering", map[string]any{
				"sessionId": session,
				"prompt":    []map[string]any{{"type": "text", "text": text}},
			})
			a.mu.Lock()
			if err != nil {
				a.lastPrompt = "error: " + err.Error()
			} else {
				a.lastPrompt = string(res)
			}
			a.mu.Unlock()
		}()
		return nil
	}
	go a.prompt(text)
	return nil
}

// promptResult records what the agent answered to a prompt of the factory.
func (a *acpAgent) promptResult() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastPrompt
}

func (a *acpAgent) Cancel(ctx context.Context) error {
	a.mu.Lock()
	session := a.session
	a.mu.Unlock()
	return a.r.notify("session/cancel", map[string]any{"sessionId": session})
}

func (a *acpAgent) Result() Result {
	a.mu.Lock()
	res := a.res
	if a.p != nil {
		res.ExitCode = a.p.exitCode
	}
	a.mu.Unlock()
	res.Events = a.h.rec.snapshotEvents()
	return res
}

func (a *acpAgent) Permissions() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.permLog...)
}

func (a *acpAgent) Tools() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.toolLog...)
}

func (a *acpAgent) StartError() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.startErr
}

func (a *acpAgent) Done() <-chan struct{} { return a.done }

// Usage is what the CLI reported about the tokens and the turns of the run.
func (a *acpAgent) Usage() (int, int, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls, a.usageIn, a.usageOut
}

// Cost is what the CLI reported about the price and the context of the run.
func (a *acpAgent) Cost() (float64, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.costUSD, a.contextUsed
}

// LastMessage is what the factory sent while the turn was running.
func (a *acpAgent) LastMessage() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastMsg
}

func (a *acpAgent) Stderr() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.p == nil {
		return ""
	}
	return a.p.stderr
}
