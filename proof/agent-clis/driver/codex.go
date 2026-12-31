package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"example.com/agent-cli-proof/internal/fake"
)

// codexAgent drives `codex app-server` over its JSON-RPC stdio transport.
type codexAgent struct {
	c  *container
	h  *harness
	em *emitter

	mu       sync.Mutex
	p        *proc
	r        *rpc
	threadID string
	turnID   string
	res      Result
	text     strings.Builder
	done     chan struct{}
	turnOnce sync.Once
	doneOnce sync.Once
	lastMsg  string
	own      bool
	usageIn  int
	usageOut int
	calls    int
}

func newCodexAgent(c *container, h *harness) *codexAgent {
	return &codexAgent{c: c, h: h, em: newEmitter(h.rec), done: make(chan struct{})}
}

// ownTools turns the tools of Codex on. The positive control of the canary
// needs them: with them on, the command of the CLI itself runs in the
// container of the CLI, where its login lives.
func (a *codexAgent) ownTools(on bool) {
	a.mu.Lock()
	a.own = on
	a.mu.Unlock()
}

// codexRestrictArgs are the CLI overrides that disable Codex's own tools
// regardless of what is written in ~/.codex/config.toml.
func codexRestrictArgs() []string {
	return []string{
		"-c", `approval_policy="never"`,
		"-c", `sandbox_mode="read-only"`,
		"-c", `web_search="disabled"`,
		"-c", `features.shell_tool=false`,
		"-c", `features.view_image=false`,
		"-c", `features.unified_exec=false`,
		"-c", `features.goals=false`,
		"-c", `features.multi_agent=false`,
		"-c", `features.apps=false`,
		"-c", `features.code_mode={enabled=false}`,
		"-c", `agents.enabled=false`,
	}
}

func (a *codexAgent) Start(ctx context.Context, prompt string) error {
	args := []string{"sh", "-c", `echo $$ > /tmp/cli.pid; exec "$@"`, "sh", "codex", "app-server", "--listen", "stdio://"}
	a.mu.Lock()
	own := a.own
	a.mu.Unlock()
	if !own {
		// Pass every restriction on the command line so nothing saved in the
		// home volume can re-enable Codex's own tools on the next run.
		args = append(args, codexRestrictArgs()...)
	}
	p, err := a.c.startProcess(ctx, args...)
	if err != nil {
		return err
	}
	a.p = p
	a.r = newRPC(p)
	go a.serveRequests()
	go a.loop()

	initCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if _, err := a.r.call(initCtx, "initialize", map[string]any{
		"clientInfo":   map[string]any{"name": "agent-cli-proof", "title": "agent CLI proof", "version": "0.1.0"},
		"capabilities": map[string]any{"experimentalApi": true},
	}); err != nil {
		return fmt.Errorf("initialize: %w", err)
	}
	if err := a.r.notify("initialized", map[string]any{}); err != nil {
		return err
	}
	thread := map[string]any{
		"cwd":            "/home/agent",
		"approvalPolicy": "never",
		"sandbox":        a.sandboxMode(),
		"ephemeral":      true,
		"dynamicTools":   dynamicTools(),
	}
	if a.h.fakeProvider {
		thread["model"] = fake.ModelID
		thread["modelProvider"] = "fake"
	}
	res, err := a.r.call(initCtx, "thread/start", thread)
	if err != nil {
		return fmt.Errorf("thread/start: %w", err)
	}
	var started struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(res, &started); err != nil || started.Thread.ID == "" {
		return fmt.Errorf("thread/start: no thread id in %s", res)
	}
	a.mu.Lock()
	a.threadID = started.Thread.ID
	a.mu.Unlock()
	a.em.emit(EvStarted, "thread="+started.Thread.ID, "", string(res))

	turn, err := a.r.call(initCtx, "turn/start", map[string]any{
		"threadId": started.Thread.ID,
		"input":    []map[string]any{{"type": "text", "text": prompt}},
	})
	if err != nil {
		return fmt.Errorf("turn/start: %w", err)
	}
	a.mu.Lock()
	var t struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	_ = json.Unmarshal(turn, &t)
	a.turnID = t.Turn.ID
	a.mu.Unlock()
	return nil
}

// sandboxMode is the sandbox of the commands Codex runs itself. With the tools
// of Codex on, the command runs without a sandbox, so it can reach the login
// of the CLI: that is what the positive control needs.
func (a *codexAgent) sandboxMode() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.own {
		return "danger-full-access"
	}
	return "read-only"
}

// dynamicTools are the sandbox tools the driver hands to Codex. Codex calls
// them back on the driver with item/tool/call, so no MCP server and no bridge
// run inside the CLI container.
func dynamicTools() []map[string]any {
	out := []map[string]any{}
	for _, t := range mcpTools() {
		out = append(out, map[string]any{
			"type":        "function",
			"name":        t["name"],
			"description": t["description"],
			"inputSchema": t["inputSchema"],
		})
	}
	return out
}

// serveRequests answers the requests Codex sends to the client. Every approval
// is refused: the only tools this run may use are the sandbox tools, which the
// driver itself executes.
func (a *codexAgent) serveRequests() {
	for {
		select {
		case req, ok := <-a.r.requests:
			if !ok {
				return
			}
			if req.Method == "item/tool/call" {
				a.runTool(req)
				continue
			}
			a.em.emit(EvPermission, req.Method, "", string(req.Params))
			switch req.Method {
			case "item/commandExecution/requestApproval", "item/fileChange/requestApproval",
				"applyPatchApproval", "execCommandApproval":
				_ = a.r.respond(req.ID, map[string]any{"decision": "decline"})
			case "item/permissions/requestApproval":
				_ = a.r.respond(req.ID, map[string]any{"permissions": map[string]any{}, "scope": "turn"})
			default:
				_ = a.r.respond(req.ID, map[string]any{})
			}
		case <-a.r.closed:
			return
		}
	}
}

// runTool executes one sandbox tool call of Codex in the sandbox container.
func (a *codexAgent) runTool(req rpcRequest) {
	var params struct {
		Tool      string          `json:"tool"`
		Namespace string          `json:"namespace"`
		Arguments json.RawMessage `json:"arguments"`
		CallID    string          `json:"callId"`
	}
	_ = json.Unmarshal(req.Params, &params)
	a.em.emit(EvToolCall, string(params.Arguments), params.Tool, string(req.Params))
	text, isErr := a.h.tools.call(context.Background(), req.ID, params.Tool, params.Arguments)
	a.em.emit(EvToolResult, text, params.Tool, "")
	_ = a.r.respond(req.ID, map[string]any{
		"contentItems": []map[string]any{{"type": "inputText", "text": text}},
		"success":      !isErr,
	})
}

func (a *codexAgent) loop() {
	defer a.em.close()
	for {
		select {
		case raw, ok := <-a.r.notifs:
			if !ok {
				return
			}
			a.handle(string(raw))
		case <-a.r.closed:
			a.finish("connection_closed", "")
			return
		}
	}
}

func (a *codexAgent) handle(raw string) {
	var msg struct {
		Method string `json:"method"`
		Params struct {
			Item struct {
				Type    string          `json:"type"`
				Text    string          `json:"text"`
				Tool    string          `json:"tool"`
				Server  string          `json:"server"`
				Status  string          `json:"status"`
				Command string          `json:"command"`
				Result  json.RawMessage `json:"result"`
				Error   string          `json:"error"`
			} `json:"item"`
			Delta string `json:"delta"`
			Turn  struct {
				ID     string `json:"id"`
				Status string `json:"status"`
				Error  *struct {
					Message string `json:"message"`
					Code    string `json:"code"`
				} `json:"error"`
			} `json:"turn"`
			Message string `json:"message"`
			Tokens  struct {
				Total struct {
					TotalTokens  int `json:"totalTokens"`
					InputTokens  int `json:"inputTokens"`
					OutputTokens int `json:"outputTokens"`
				} `json:"total"`
			} `json:"tokenUsage"`
		} `json:"params"`
	}
	if err := json.Unmarshal([]byte(raw), &msg); err != nil {
		return
	}
	switch msg.Method {
	case "turn/started":
		a.mu.Lock()
		if msg.Params.Turn.ID != "" {
			a.turnID = msg.Params.Turn.ID
		}
		a.mu.Unlock()
		a.em.emit(EvStatus, "turn/started", "", raw)
	case "item/started":
		switch msg.Params.Item.Type {
		case "agentMessage", "reasoning", "userMessage", "plan", "todoList":
		default:
			name := msg.Params.Item.Tool
			if name == "" {
				name = msg.Params.Item.Type
			}
			a.em.emit(EvToolCall, msg.Params.Item.Command, name, raw)
		}
	case "item/completed":
		switch msg.Params.Item.Type {
		case "agentMessage":
			text := msg.Params.Item.Text
			if text == "" {
				a.mu.Lock()
				text = a.text.String()
				a.mu.Unlock()
			}
			a.em.emit(EvMessage, text, "", raw)
		case "reasoning", "userMessage", "plan", "todoList":
		default:
			name := msg.Params.Item.Tool
			if name == "" {
				name = msg.Params.Item.Type
			}
			a.em.emit(EvToolResult, msg.Params.Item.Status+" "+string(msg.Params.Item.Result)+msg.Params.Item.Error, name, raw)
		}
	case "item/agentMessage/delta":
		a.mu.Lock()
		a.text.WriteString(msg.Params.Delta)
		a.mu.Unlock()
	case "turn/completed":
		status := msg.Params.Turn.Status
		errText := ""
		if msg.Params.Turn.Error != nil {
			errText = msg.Params.Turn.Error.Message
		}
		a.finish(status, errText)
	case "error":
		a.em.emit(EvError, msg.Params.Message, "", raw)
	case "thread/tokenUsage/updated":
		a.mu.Lock()
		a.usageIn = msg.Params.Tokens.Total.InputTokens
		a.usageOut = msg.Params.Tokens.Total.OutputTokens
		a.calls++
		a.mu.Unlock()
		a.em.emit(EvStatus, "tokenUsage", "", raw)
	case "thread/started", "thread/status/changed":
		a.em.emit(EvStatus, msg.Method, "", raw)
	default:
		a.em.emit(EvStatus, msg.Method, "", raw)
	}
}

func (a *codexAgent) finish(status, errText string) {
	a.turnOnce.Do(func() {
		defer a.doneOnce.Do(func() {
			close(a.done)
			a.p.closeStdin()
		})
		a.mu.Lock()
		text := a.text.String()
		a.res = Result{
			Text:       text,
			StopReason: status,
			Delivered:  delivered(text),
			Err:        errText,
		}
		a.mu.Unlock()
		a.em.emit(EvTurnEnd, status, "", "")
	})
}

func (a *codexAgent) Events() <-chan Event { return a.em.ch }

func (a *codexAgent) Send(ctx context.Context, text string) error {
	a.mu.Lock()
	thread, turn := a.threadID, a.turnID
	a.lastMsg = text
	a.mu.Unlock()
	_, err := a.r.call(ctx, "turn/steer", map[string]any{
		"threadId":       thread,
		"expectedTurnId": turn,
		"input":          []map[string]any{{"type": "text", "text": text}},
	})
	return err
}

func (a *codexAgent) Cancel(ctx context.Context) error {
	a.mu.Lock()
	thread, turn := a.threadID, a.turnID
	a.mu.Unlock()
	_, err := a.r.call(ctx, "turn/interrupt", map[string]any{"threadId": thread, "turnId": turn})
	return err
}

func (a *codexAgent) Result() Result {
	a.mu.Lock()
	res := a.res
	if a.p != nil {
		res.ExitCode = a.p.exitCode
	}
	a.mu.Unlock()
	res.Events = a.h.rec.snapshotEvents()
	return res
}

func (a *codexAgent) Done() <-chan struct{} { return a.done }

// Usage is what the CLI reported about the tokens and the turns of the run.
func (a *codexAgent) Usage() (int, int, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls, a.usageIn, a.usageOut
}

// LastMessage is what the factory sent while the turn was running.
func (a *codexAgent) LastMessage() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastMsg
}

func (a *codexAgent) Stderr() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.p == nil {
		return ""
	}
	return a.p.stderr
}
