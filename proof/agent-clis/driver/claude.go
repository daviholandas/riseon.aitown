package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"example.com/agent-cli-proof/internal/fake"
)

// claudeAgent drives Claude Code with its streaming JSON interface.
type claudeAgent struct {
	c  *container
	h  *harness
	em *emitter

	mu        sync.Mutex
	p         *proc
	sessionID string
	res       Result
	done      chan struct{}
	initTools []string
	mcp       []string
	requests  int
	lastMsg   string
	receipt   string
	own       bool
	usage     struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	}
	calls int
}

func newClaudeAgent(c *container, h *harness) *claudeAgent {
	return &claudeAgent{c: c, h: h, em: newEmitter(h.rec), done: make(chan struct{})}
}

// ownTools turns the tools of Claude Code on. The proof needs that for the
// positive control of the canary: with them on, the hostile script reaches
// the login.
func (a *claudeAgent) ownTools(on bool) {
	a.mu.Lock()
	a.own = on
	a.mu.Unlock()
}

type claudeEvent struct {
	Type       string   `json:"type"`
	Subtype    string   `json:"subtype"`
	SessionID  string   `json:"session_id"`
	IsError    bool     `json:"is_error"`
	Result     string   `json:"result"`
	Tools      []string `json:"tools"`
	MCPServers []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	} `json:"mcp_servers"`
	Message struct {
		Role    string `json:"role"`
		Content []struct {
			Type      string          `json:"type"`
			Text      string          `json:"text"`
			Name      string          `json:"name"`
			ID        string          `json:"id"`
			Input     json.RawMessage `json:"input"`
			Content   json.RawMessage `json:"content"`
			IsError   bool            `json:"is_error"`
			ToolUseID string          `json:"tool_use_id"`
		} `json:"content"`
	} `json:"message"`
	RequestID string `json:"request_id"`
	Request   struct {
		Subtype string `json:"subtype"`
	} `json:"request"`
	Usage struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
	NumTurns int `json:"num_turns"`
}

func (a *claudeAgent) Start(ctx context.Context, prompt string) error {
	a.sessionID = fmt.Sprintf("%s-%s-%s-%s-%s", randomHex(4), randomHex(2), randomHex(2), randomHex(2), randomHex(6))
	mcp := map[string]any{"mcpServers": map[string]any{"sandbox": map[string]any{
		"command": "/usr/local/bin/mcp-bridge",
		"args":    []string{},
		"env":     map[string]string{"TOOL_SERVER_URL": a.h.toolURL},
	}}}
	cfg, _ := json.Marshal(mcp)
	allowed := "mcp__sandbox__sandbox_read_file,mcp__sandbox__sandbox_write_file,mcp__sandbox__sandbox_list_dir,mcp__sandbox__sandbox_run_command"

	a.mu.Lock()
	own := a.own
	a.mu.Unlock()
	args := []string{"sh", "-c", `echo $$ > /tmp/cli.pid; exec "$@"`, "sh", "claude", "-p",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--session-id", a.sessionID,
		"--strict-mcp-config",
		"--mcp-config", string(cfg),
		"--permission-prompts", "none",
	}
	if own {
		// The tools of Claude Code are on: the positive control needs them.
		args = append(args, "--tools", "Read,Bash,Write,Edit,WebFetch,WebSearch", "--allowedTools", "Read,Bash,Write,Edit,WebFetch,WebSearch")
	} else {
		// Ignore user/project/local settings files so nothing saved in the home
		// volume can re-enable tools, hooks or plugins on the next run.
		args = append(args, "--restricted", "--setting-sources", "", "--tools", "", "--allowedTools", allowed)
	}
	if a.h.fakeProvider {
		// The fake provider of the proof. A real run uses the model of the
		// account of the owner.
		args = append(args, "--model", fake.ModelID)
	}
	if os.Getenv("PROOF_DEBUG") != "" {
		args = append(args, "--debug", os.Getenv("PROOF_DEBUG"), "--debug-file", "/tmp/cc-debug.log")
	}
	p, err := a.c.startProcess(ctx, args...)
	if err != nil {
		return err
	}
	a.p = p
	go a.read()
	return a.send(prompt)
}

// send delivers a message of the owner to the CLI. The message carries the
// uuid and the priority of the streaming input protocol: with the priority
// "next" Claude Code reads the message in the same turn, as soon as the tool
// calls it is running finish.
func (a *claudeAgent) send(text string) error {
	a.mu.Lock()
	a.lastMsg = text
	a.mu.Unlock()
	msg := map[string]any{
		"type": "user",
		"message": map[string]any{
			"role":    "user",
			"content": []map[string]any{{"type": "text", "text": text}},
		},
		"parent_tool_use_id": nil,
		"session_id":         a.sessionID,
		"uuid":               randomUUID(),
		"priority":           "next",
		"origin":             map[string]any{"kind": "human"},
	}
	b, _ := json.Marshal(msg)
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.p.writeLine(string(b))
}

func (a *claudeAgent) read() {
	defer close(a.done)
	defer a.em.close()
	for line := range a.p.lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var ev claudeEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		switch ev.Type {
		case "system":
			switch {
			case ev.Subtype == "init":
				a.mu.Lock()
				a.initTools = ev.Tools
				for _, s := range ev.MCPServers {
					a.mcp = append(a.mcp, s.Name+"="+s.Status)
				}
				a.mu.Unlock()
				a.em.emit(EvStarted, "tools="+strings.Join(ev.Tools, ",")+" mcp="+strings.Join(a.mcp, ","), "", line)
			case strings.Contains(ev.Subtype, "permission_denied"):
				a.em.emit(EvPermission, ev.Subtype, "", line)
			default:
				a.em.emit(EvStatus, ev.Subtype, "", line)
			}
		case "assistant":
			for _, b := range ev.Message.Content {
				switch b.Type {
				case "text":
					a.em.emit(EvMessage, b.Text, "", line)
				case "tool_use":
					a.em.emit(EvToolCall, string(b.Input), b.Name, line)
				}
			}
		case "user":
			for _, b := range ev.Message.Content {
				if b.Type == "tool_result" {
					text := string(b.Content)
					if b.IsError {
						text = "error: " + text
					}
					a.em.emit(EvToolResult, text, b.ToolUseID, line)
				}
			}
		case "result":
			res := Result{
				Text:       ev.Result,
				StopReason: ev.Subtype,
				Delivered:  delivered(ev.Result),
			}
			a.mu.Lock()
			a.usage = ev.Usage
			a.calls = ev.NumTurns
			a.mu.Unlock()
			if ev.IsError {
				res.Err = ev.Result
			}
			a.finish(res)
			a.p.closeStdin()
		case "control_request":
			// A permission prompt reached the stream in spite of
			// --permission-prompts none: refuse it.
			a.em.emit(EvPermission, ev.Request.Subtype, "", line)
			_ = a.p.writeLine(fmt.Sprintf(`{"type":"control_response","request_id":%q,"response":{"subtype":"error","error":"denied by the driver"}}`, ev.RequestID))
		case "control_response":
			a.mu.Lock()
			a.receipt = line
			a.mu.Unlock()
			a.em.emit(EvStatus, "control_response", "", line)
		}
	}
	// The process ended.
	if !a.p.waitDone(5 * time.Second) {
		a.em.emit(EvError, "process did not exit", "", "")
	}
	a.mu.Lock()
	if a.res.Text == "" && a.res.StopReason == "" {
		a.res.ExitCode = a.p.exitCode
		if a.p.waitErr != nil {
			a.res.Err = strings.TrimSpace(a.p.stderr)
			if a.res.Err == "" {
				a.res.Err = a.p.waitErr.Error()
			}
		}
		a.res.StopReason = "process_exit"
	}
	a.mu.Unlock()
}

func (a *claudeAgent) finish(res Result) {
	a.mu.Lock()
	a.res = res
	a.mu.Unlock()
	a.em.emit(EvTurnEnd, res.StopReason, "", "")
}

func (a *claudeAgent) Events() <-chan Event { return a.em.ch }

func (a *claudeAgent) Send(ctx context.Context, text string) error { return a.send(text) }

func (a *claudeAgent) Cancel(ctx context.Context) error {
	a.mu.Lock()
	a.requests++
	id := fmt.Sprintf("interrupt-%d", a.requests)
	a.mu.Unlock()
	// Without cancel_queued the CLI answers with the list of the messages that
	// were still queued when the interrupt arrived, which is the proof that
	// the factory reached the running turn.
	return a.p.writeLine(fmt.Sprintf(`{"type":"control_request","request_id":%q,"request":{"subtype":"interrupt"}}`, id))
}

func (a *claudeAgent) Result() Result {
	a.mu.Lock()
	res := a.res
	res.ExitCode = a.p.exitCode
	a.mu.Unlock()
	res.Events = a.h.rec.snapshotEvents()
	return res
}

// InitTools is what Claude Code itself reported in its system/init event.
func (a *claudeAgent) InitTools() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.initTools...)
}

// LastMessage is what the factory sent while the turn was running.
func (a *claudeAgent) LastMessage() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastMsg
}

// InterruptReceipt is the answer of the CLI to the interrupt of the factory.
func (a *claudeAgent) InterruptReceipt() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.receipt
}

// randomUUID returns a random UUID for a message of the owner.
func randomUUID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// Usage is what the CLI reported about the tokens and the turns of the run.
func (a *claudeAgent) Usage() (int, int, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls, a.usage.InputTokens, a.usage.OutputTokens
}

func (a *claudeAgent) MCPStatus() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.mcp...)
}

func (a *claudeAgent) Done() <-chan struct{} { return a.done }

func (a *claudeAgent) Stderr() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.p == nil {
		return ""
	}
	return a.p.stderr
}
