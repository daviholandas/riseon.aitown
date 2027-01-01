package acp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/agentrttest"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/connector/acp/acptest"
)

type fakeTools struct{}

func (fakeTools) List() []agentrt.Tool {
	return []agentrt.Tool{{Name: "sandbox_read_file", Description: "read a file", InputSchema: json.RawMessage(`{"type":"object"}`)}}
}

func (fakeTools) Call(context.Context, string, string, json.RawMessage) agentrt.ToolResult {
	return agentrt.ToolResult{}
}

func (fakeTools) Cancel(string) {}
func (fakeTools) CancelAll()    {}

type recorder struct {
	mu     sync.Mutex
	events []agentrt.Event
}

func (r *recorder) emit(ev agentrt.Event) {
	r.mu.Lock()
	r.events = append(r.events, ev)
	r.mu.Unlock()
}

func (r *recorder) all() []agentrt.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]agentrt.Event(nil), r.events...)
}

func testSpec() Spec {
	return Spec{
		CLI:     agentrt.OMP,
		Args:    func(agentrt.StartRequest) []string { return []string{"acp"} },
		MCP:     agentrt.MCPStdio,
		Sandbox: func(endpoint string) map[string]any { return map[string]any{"name": "sandbox", "endpoint": endpoint} },
	}
}

func startSession(t *testing.T, script func(*acptest.Agent, *agentrttest.CLI) int, spec Spec) (agentrt.Session, *recorder, *agentrttest.Host, error) {
	t.Helper()
	rec := &recorder{}
	host := &agentrttest.Host{Script: func(c *agentrttest.CLI) int {
		return script(acptest.New(c), c)
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	sess, err := New(spec).Start(ctx, agentrt.StartRequest{
		RunID: "run-1",
		Role:  agentrt.Engineer,
		Model: "p/m",
		Host:  host,
		Tools: fakeTools{},
		MCP:   agentrt.NewMCPHandler(fakeTools{}),
		Emit:  rec.emit,
	})
	return sess, rec, host, err
}

// open answers initialize and session/new and returns the session/prompt request.
func open(t *testing.T, a *acptest.Agent, steering bool) (acptest.Message, bool) {
	t.Helper()
	m, ok := a.Next()
	if !ok || m.Method != "initialize" {
		t.Errorf("expected initialize, got %+v (ok=%v)", m, ok)
		return m, false
	}
	res := map[string]any{"protocolVersion": 1}
	if steering {
		res["_meta"] = map[string]any{"steering": map[string]any{"supported": true}}
	}
	a.Reply(m.ID, res)
	m, ok = a.Next()
	if !ok || m.Method != "session/new" {
		t.Errorf("expected session/new, got %+v (ok=%v)", m, ok)
		return m, false
	}
	a.Reply(m.ID, map[string]any{"sessionId": "s-1"})
	m, ok = a.Next()
	if !ok || m.Method != "session/prompt" {
		t.Errorf("expected session/prompt, got %+v (ok=%v)", m, ok)
		return m, false
	}
	return m, true
}

func TestHandleLineDropsGarbageAndBoundsLines(t *testing.T) {
	var notified []string
	oversized := 0
	c := &conn{
		requests: make(chan serverRequest, 4),
		done:     make(chan struct{}),
		onNotify: func(method string, params json.RawMessage) { notified = append(notified, method) },
		onOversize: func() {
			oversized++
		},
	}
	for _, line := range []string{
		"", "not json at all", "\x00\xff", "{", "[]", "123", `"text"`, "null", `{"garbage":true}`,
		strings.Repeat("x", maxLine+1),
	} {
		c.handleLine([]byte(line))
	}
	if len(notified) != 0 || oversized != 1 {
		t.Fatalf("notified = %v, oversized = %d", notified, oversized)
	}
	c.handleLine([]byte(`{"jsonrpc":"2.0","method":"session/update","params":{}}`))
	c.handleLine([]byte(`{"jsonrpc":"2.0","method":"session/update","params":{},"id":null}`))
	if len(notified) != 2 {
		t.Fatalf("notifications = %v", notified)
	}
	c.handleLine([]byte(`{"jsonrpc":"2.0","method":"session/request_permission","params":{},"id":"p1"}`))
	select {
	case req := <-c.requests:
		if req.Method != "session/request_permission" || string(req.ID) != `"p1"` {
			t.Errorf("request = %+v", req)
		}
	default:
		t.Errorf("a request of the CLI was dropped")
	}
	c.handleLine([]byte(`{"id":7,"result":{}}`))
	if len(c.requests) != 0 || len(notified) != 2 {
		t.Errorf("an answer was routed as a request or a notification")
	}
}

func TestRequestsOutsideTheCapabilitiesAreRefused(t *testing.T) {
	sess, rec, _, err := startSession(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
		m, ok := open(t, a, false)
		if !ok {
			return 1
		}
		for _, req := range []struct{ id, method string }{
			{"f1", "fs/read_text_file"},
			{"t1", "terminal/create"},
			{"x1", "unknown/method"},
		} {
			a.Request(req.id, req.method, map[string]any{})
			ans, ok := a.Next()
			if !ok || !acptest.IsResponse(ans, req.id) {
				t.Errorf("%s: no answer, got %+v (ok=%v)", req.method, ans, ok)
				return 1
			}
			if !strings.Contains(string(ans.Error), "-32601") {
				t.Errorf("%s: answer = %s, want a method error", req.method, ans.Error)
			}
		}
		a.Reply(m.ID, map[string]any{"stopReason": "end_turn"})
		<-c.Killed
		return 0
	}, testSpec())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer sess.Close()
	if _, err := sess.Wait(t.Context()); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	refused := 0
	for _, ev := range rec.all() {
		if ev.Kind == agentrt.EventRefused {
			refused++
			if !strings.Contains(ev.Text, "fs/") && !strings.Contains(ev.Text, "terminal/") {
				t.Errorf("refused event = %+v", ev)
			}
		}
	}
	if refused != 2 {
		t.Errorf("refused events = %d, want 2 (the unknown method is no refusal)", refused)
	}
}

func TestPermissionWithoutTheOptionIsCancelled(t *testing.T) {
	sess, rec, _, err := startSession(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
		m, ok := open(t, a, false)
		if !ok {
			return 1
		}
		// A sandbox tool with no allow option, and an unknown tool with no reject option.
		a.Request("p1", "session/request_permission", map[string]any{
			"toolCall": map[string]any{"toolCallId": "c1", "name": "sandbox_read_file"},
			"options":  []map[string]any{{"optionId": "r1", "kind": "reject_once"}},
		})
		ans, ok := a.Next()
		if !ok || !acptest.IsResponse(ans, "p1") || !strings.Contains(string(ans.Result), `"outcome":"cancelled"`) {
			t.Errorf("answer without an allow option = %+v (ok=%v)", ans, ok)
			return 1
		}
		a.Request("p2", "session/request_permission", map[string]any{
			"toolCall": map[string]any{"toolCallId": "c9"},
			"options":  []map[string]any{{"optionId": "a2", "kind": "allow_once"}},
		})
		ans, ok = a.Next()
		if !ok || !acptest.IsResponse(ans, "p2") || !strings.Contains(string(ans.Result), `"outcome":"cancelled"`) {
			t.Errorf("answer without a reject option = %+v (ok=%v)", ans, ok)
			return 1
		}
		a.Reply(m.ID, map[string]any{"stopReason": "end_turn"})
		<-c.Killed
		return 0
	}, testSpec())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer sess.Close()
	if _, err := sess.Wait(t.Context()); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	refused := false
	for _, ev := range rec.all() {
		if ev.Kind == agentrt.EventRefused && ev.Tool == "tool call c9" {
			refused = true
		}
	}
	if !refused {
		t.Errorf("no refusal for the unnamed tool call: %+v", rec.all())
	}
}

func TestStopReasons(t *testing.T) {
	sess, rec, _, err := startSession(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
		first, ok := open(t, a, false)
		if !ok {
			return 1
		}
		a.Reply(first.ID, map[string]any{"stopReason": "refusal"})
		second, ok := a.Next()
		if !ok || second.Method != "session/prompt" {
			t.Errorf("expected the second prompt, got %+v", second)
			return 1
		}
		a.Reply(second.ID, map[string]any{"stopReason": "max_tokens"})
		third, ok := a.Next()
		if !ok || third.Method != "session/prompt" {
			t.Errorf("expected the third prompt, got %+v", third)
			return 1
		}
		a.Reply(third.ID, map[string]any{"stopReason": "end_turn"})
		<-c.Killed
		return 0
	}, testSpec())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer sess.Close()

	out, err := sess.Wait(t.Context())
	if err != nil || out.Canceled {
		t.Fatalf("refused turn: %+v, %v", out, err)
	}
	noticed := false
	for _, ev := range rec.all() {
		if ev.Kind == agentrt.EventNotice && strings.Contains(ev.Text, "refused") {
			noticed = true
		}
	}
	if !noticed {
		t.Errorf("no notice for the refused turn: %+v", rec.all())
	}

	if err := sess.Prompt(t.Context(), "next"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if _, err = sess.Wait(t.Context()); err != nil {
		t.Fatalf("cut turn: %v", err)
	}
	cut := false
	for _, ev := range rec.all() {
		cut = cut || ev.Kind == agentrt.EventNotice && strings.Contains(ev.Text, "cut at the output limit")
	}
	if !cut {
		t.Errorf("no notice for the cut turn: %+v", rec.all())
	}

	if err := sess.Prompt(t.Context(), "last"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if _, err := sess.Wait(t.Context()); err != nil {
		t.Fatalf("unknown stop reason: %v", err)
	}
}

func TestInitializeTimeout(t *testing.T) {
	host := &agentrttest.Host{Script: func(c *agentrttest.CLI) int {
		<-c.Killed
		return 0
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Millisecond)
	defer cancel()
	_, err := New(testSpec()).Start(ctx, agentrt.StartRequest{
		RunID: "run-1",
		Role:  agentrt.Engineer,
		Host:  host,
		Tools: fakeTools{},
		Emit:  func(agentrt.Event) {},
	})
	var e *agentrt.Error
	if !errors.As(err, &e) || e.Kind != agentrt.FailAgent || !strings.Contains(e.Message, "timed out") {
		t.Fatalf("Start error = %v, want FailAgent timed out", err)
	}
	select {
	case <-host.Launched()[0].Killed:
	case <-time.After(2 * time.Second):
		t.Errorf("the program was not killed after the timeout")
	}
}

func TestSteeringOutsideATurnIsNotDelivered(t *testing.T) {
	sess, _, _, err := startSession(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
		m, ok := open(t, a, true)
		if !ok {
			return 1
		}
		a.Reply(m.ID, map[string]any{"stopReason": "end_turn"})
		<-c.Killed
		return 0
	}, testSpec())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer sess.Close()
	if _, err := sess.Wait(t.Context()); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	d, err := sess.Send(t.Context(), agentrt.Message{ID: "m1", Text: "late"})
	if err != nil || d != agentrt.NotDelivered {
		t.Fatalf("Send after the turn = %q, %v; want not delivered", d, err)
	}
}

func TestWaitStoppedByContext(t *testing.T) {
	sess, _, _, err := startSession(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
		if _, ok := open(t, a, false); !ok {
			return 1
		}
		<-c.Killed
		return 0
	}, testSpec())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer sess.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	_, err = sess.Wait(ctx)
	var e *agentrt.Error
	if !errors.As(err, &e) || e.Kind != agentrt.FailCancelled {
		t.Fatalf("Wait error = %v, want FailCancelled", err)
	}
}

func TestFailureOf(t *testing.T) {
	at := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name    string
		message string
		data    string
		want    agentrt.FailureKind
		retry   time.Time
	}{
		{"login", "Authentication required", "", agentrt.FailLogin, time.Time{}},
		{"login key", "invalid api key", "", agentrt.FailLogin, time.Time{}},
		{"quota field", "quota exhausted", `{"retry_at":"2027-01-01T10:00:00Z"}`, agentrt.FailQuota, at},
		{"quota message", "429 Too Many Requests, try at 2027-01-01T10:00:00Z", "", agentrt.FailQuota, at},
		{"quota word", "usage limit reached", "", agentrt.FailQuota, time.Time{}},
		{"provider model", "The requested model is not available for this account", "", agentrt.FailProvider, time.Time{}},
		{"login status", "request failed: 401", "", agentrt.FailLogin, time.Time{}},
		{"server status", "request failed: 500", "", agentrt.FailProvider, time.Time{}},
		{"provider status", "upstream answered 503", "", agentrt.FailProvider, time.Time{}},
		{"agent", "internal error", "", agentrt.FailAgent, time.Time{}},
		{"request id is no status", "failed, request 1234504299 aborted", "", agentrt.FailAgent, time.Time{}},
	} {
		kind, retry := failureOf(&rpcError{Code: -32000, Message: tt.message, Data: json.RawMessage(tt.data)})
		if kind != tt.want {
			t.Errorf("%s: kind = %s, want %s", tt.name, kind, tt.want)
		}
		if !retry.Equal(tt.retry) {
			t.Errorf("%s: retry = %v, want %v", tt.name, retry, tt.retry)
		}
	}
}

func TestTurnUsageFromPromptResult(t *testing.T) {
	sess, rec, _, err := startSession(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
		m, ok := open(t, a, false)
		if !ok {
			return 1
		}
		// The last usage_update of omp carries no tokens; the answer of session/prompt carries the
		// total of the turn.
		a.Update("s-1", map[string]any{"sessionUpdate": "usage_update", "used": 10, "size": 1000})
		a.Reply(m.ID, map[string]any{"stopReason": "end_turn", "usage": map[string]any{"inputTokens": 30, "outputTokens": 15, "cachedReadTokens": 400, "cachedWriteTokens": 50}})
		<-c.Killed
		return 0
	}, testSpec())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer sess.Close()
	out, err := sess.Wait(t.Context())
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if want := (agentrt.Usage{Input: 480, CachedInput: 450, Output: 15, Known: true}); out.Usage != want {
		t.Errorf("outcome usage = %+v, want %+v", out.Usage, want)
	}
	models := 0
	for _, ev := range rec.all() {
		if ev.Kind == agentrt.EventModel {
			models++
			if ev.Usage != out.Usage {
				t.Errorf("model event = %+v, want the tokens of the turn", ev)
			}
		}
	}
	if models != 1 {
		t.Errorf("model events = %d, want 1", models)
	}
}
