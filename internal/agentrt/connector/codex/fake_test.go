package codex

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/agentrttest"
)

// The lines below are the shapes `codex app-server` 0.180.0 printed against a fake provider.

// request is one line the connector wrote.
type request struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		TurnID  string `json:"turnId"`
		Expects string `json:"expectedTurnId"`
		Client  string `json:"clientUserMessageId"`
		Input   []struct {
			Text string `json:"text"`
		} `json:"input"`
		Environments []any          `json:"environments"`
		Config       map[string]any `json:"config"`
		DynamicTools []struct {
			Type string `json:"type"`
			Name string `json:"name"`
		} `json:"dynamicTools"`
		Instructions string `json:"developerInstructions"`
		Model        string `json:"model"`
		Sandbox      string `json:"sandbox"`
		Approval     string `json:"approvalPolicy"`
		Ephemeral    bool   `json:"ephemeral"`
		Cwd          string `json:"cwd"`
	} `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
}

// fake is the program side of one scripted run.
type fake struct {
	*agentrttest.CLI
	t *testing.T

	account string // answer of account/read
	config  string // answer of config/read
	seen    *log
}

type log struct {
	mu    sync.Mutex
	lines []request
}

func (l *log) add(r request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, r)
}

func (l *log) of(method string) []request {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(l.lines), func(r request) bool { return r.Method != method })
}

func (f *fake) read() request {
	f.t.Helper()
	var r request
	select {
	case line, open := <-f.Stdin:
		if !open {
			return r
		}
		if err := json.Unmarshal(line, &r); err != nil {
			f.t.Errorf("connector wrote %q: %v", line, err)
		}
		if strings.Contains(string(line), `"jsonrpc"`) {
			f.t.Errorf("codex refuses the jsonrpc field: %s", line)
		}
		f.seen.add(r)
	case <-time.After(5 * time.Second):
		f.t.Error("the connector wrote nothing")
	}
	return r
}

func (f *fake) respond(r request, result string) {
	f.PrintJSON(map[string]any{"id": r.ID, "result": json.RawMessage(result)})
}

func (f *fake) notify(method string, params map[string]any) {
	f.PrintJSON(map[string]any{"method": method, "params": params})
}

// handshake answers everything up to the thread.
func (f *fake) handshake() {
	for {
		r := f.read()
		switch r.Method {
		case "initialize":
			f.respond(r, `{"userAgent":"aitown/0.180.0","codexHome":"/home/agent/.codex"}`)
		case "initialized":
		case "account/read":
			f.respond(r, f.account)
		case "config/read":
			f.respond(r, f.config)
		case "thread/start":
			f.respond(r, `{"thread":{"id":"thread-1"},"model":"test-model","modelProvider":"openai"}`)
			return
		default:
			return
		}
	}
}

// open answers a turn/start and starts the turn, as Codex does.
func (f *fake) open(id string) request {
	r := f.read()
	if r.Method != "turn/start" {
		f.t.Errorf("got %q, want turn/start", r.Method)
	}
	f.respond(r, `{"turn":{"id":"`+id+`","status":"inProgress"}}`)
	f.notify("turn/started", map[string]any{"turn": map[string]any{"id": id}})
	f.item("item/completed", id, map[string]any{"type": "userMessage", "clientId": nil})
	return r
}

func (f *fake) item(method, turn string, item map[string]any) {
	f.notify(method, map[string]any{"turnId": turn, "item": item})
}

func (f *fake) text(turn, value string) {
	f.item("item/started", turn, map[string]any{"type": "agentMessage", "text": value})
	f.item("item/completed", turn, map[string]any{"type": "agentMessage", "text": value})
}

// usage reports a model call: calls is how many the thread had so far.
func (f *fake) usage(turn string, calls int) {
	of := func(n int) map[string]any {
		return map[string]any{"inputTokens": 115 * n, "cachedInputTokens": 100 * n, "cacheWriteInputTokens": 0, "outputTokens": 10 * n, "totalTokens": 125 * n}
	}
	f.notify("thread/tokenUsage/updated", map[string]any{"turnId": turn, "tokenUsage": map[string]any{"total": of(calls), "last": of(1)}})
}

func (f *fake) completed(turn, status string, failure any) {
	f.notify("turn/completed", map[string]any{"threadId": "thread-1", "turn": map[string]any{"id": turn, "status": status, "error": failure}})
}

func (f *fake) toolCall(id int, namespace any, tool, arguments string) {
	f.PrintJSON(map[string]any{"method": "item/tool/call", "id": id, "params": map[string]any{
		"turnId": "turn-1", "callId": "call_1", "namespace": namespace, "tool": tool, "arguments": json.RawMessage(arguments)}})
}

func (f *fake) failed(turn string, info any, message string) {
	failure := map[string]any{"message": message, "codexErrorInfo": info}
	f.notify("error", map[string]any{"turnId": turn, "error": failure, "willRetry": false})
	f.completed(turn, "failed", failure)
}

func (f *fake) retrying(turn string, status int) {
	f.notify("error", map[string]any{"turnId": turn, "willRetry": true, "error": map[string]any{"message": "Reconnecting... 1/5",
		"codexErrorInfo": map[string]any{"responseStreamDisconnected": map[string]any{"httpStatusCode": status}}}})
}

func (f *fake) stay() int {
	<-f.Killed
	return 137
}

// tools run until release, or until they are cancelled.
type tools struct {
	mu        sync.Mutex
	release   chan struct{}
	called    []string
	cancelled []string
	all       int
}

func newTools() *tools {
	t := &tools{release: make(chan struct{})}
	close(t.release)
	return t
}

func (*tools) List() []agentrt.Tool {
	return []agentrt.Tool{{Name: "sandbox_run_command", Description: "Run", InputSchema: json.RawMessage(`{"type":"object"}`)}}
}

func (t *tools) Call(ctx context.Context, id, name string, args json.RawMessage) agentrt.ToolResult {
	t.mu.Lock()
	t.called = append(t.called, id+" "+name+" "+string(args))
	release := t.release
	t.mu.Unlock()
	select {
	case <-release:
		return agentrt.ToolResult{Text: "file.go"}
	case <-ctx.Done():
		return agentrt.ToolResult{Text: "stopped", IsError: true}
	}
}

func (t *tools) Cancel(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cancelled = append(t.cancelled, id)
}

func (t *tools) CancelAll() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.all++
}

func (t *tools) snapshot() (called, cancelled []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.called), slices.Clone(t.cancelled)
}

type events struct {
	mu   sync.Mutex
	list []agentrt.Event
}

func (e *events) add(event agentrt.Event) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.list = append(e.list, event)
}

func (e *events) all() []agentrt.Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.list)
}

func (e *events) of(kind agentrt.EventKind) []agentrt.Event {
	return slices.DeleteFunc(e.all(), func(event agentrt.Event) bool { return event.Kind != kind })
}

func (e *events) summary() []string {
	var out []string
	for _, event := range e.all() {
		out = append(out, strings.TrimSpace(strings.Join([]string{string(event.Kind), event.Tool, event.CallID, string(event.Delivery)}, " ")))
	}
	return out
}

type run struct {
	host    *agentrttest.Host
	tools   *tools
	events  *events
	seen    *log
	session agentrt.Session
}

func ctx(t *testing.T) context.Context {
	c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return c
}

type option func(*fake)

func try(t *testing.T, use *tools, script func(*fake) int, options ...option) (*run, error) {
	t.Helper()
	r := &run{tools: use, events: &events{}, seen: &log{}}
	r.host = &agentrttest.Host{Script: func(cli *agentrttest.CLI) int {
		f := &fake{CLI: cli, t: t, seen: r.seen, account: `{"account":{"type":"chatgpt"},"requiresOpenaiAuth":true}`, config: `{"config":{"model":"test-model"}}`}
		for _, apply := range options {
			apply(f)
		}
		return script(f)
	}}
	var err error
	r.session, err = New().Start(ctx(t), agentrt.StartRequest{
		RunID: "run-1", Role: agentrt.Engineer, Model: "test-model", Instructions: "Rules of the role.", Prompt: "do the task",
		Host: r.host, Tools: use, Emit: r.events.add,
	})
	if r.session != nil {
		t.Cleanup(r.session.Close)
	}
	return r, err
}

// start runs a script that begins after the handshake.
func start(t *testing.T, script func(*fake) int) *run {
	t.Helper()
	return startWith(t, newTools(), script)
}

func startWith(t *testing.T, use *tools, script func(*fake) int) *run {
	t.Helper()
	r, err := try(t, use, func(f *fake) int {
		f.handshake()
		return script(f)
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	return r
}

func (r *run) wait(t *testing.T) (agentrt.Outcome, error) {
	t.Helper()
	return r.session.Wait(ctx(t))
}

// newSilentHost runs a CLI that reads and never answers.
func newSilentHost() *agentrttest.Host {
	return &agentrttest.Host{Script: func(cli *agentrttest.CLI) int {
		<-cli.Killed
		return 137
	}}
}
