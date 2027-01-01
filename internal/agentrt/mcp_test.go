package agentrt

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

type mcpToolsFake struct {
	started   chan string
	cancelled chan string
	finish    chan struct{}
}

func (f *mcpToolsFake) List() []Tool {
	return []Tool{{Name: "read", InputSchema: json.RawMessage(`{"type":"object"}`)}}
}
func (f *mcpToolsFake) Call(ctx context.Context, id, name string, args json.RawMessage) ToolResult {
	f.started <- id
	select {
	case <-f.finish:
	case <-ctx.Done():
	}
	return ToolResult{Text: name + ":" + string(args)}
}
func (f *mcpToolsFake) Cancel(id string) { f.cancelled <- id }
func (f *mcpToolsFake) CancelAll()       {}
func TestMCP(t *testing.T) {
	f := &mcpToolsFake{make(chan string, 1), make(chan string, 1), make(chan struct{})}
	h := NewMCPHandler(f)
	for _, tc := range []struct{ msg, contains string }{
		{`{`, `"code":-32700`},
		{`{"jsonrpc":"2.0","id":1,"method":"server/discover"}`, `"resultType":"complete"`},
		{`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`, `"protocolVersion":"2025-06-18"`},
		{`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`, `"name":"read"`},
		{`{"jsonrpc":"2.0","id":4,"method":"ping"}`, `"result":{}`},
		{`{"jsonrpc":"2.0","id":5,"method":"missing"}`, `"code":-32601`},
	} {
		if got := string(h(context.Background(), json.RawMessage(tc.msg))); !strings.Contains(got, tc.contains) {
			t.Errorf("%s: %s", tc.msg, got)
		}
	}
	done := make(chan json.RawMessage, 1)
	go func() {
		done <- h(context.Background(), json.RawMessage(`{"jsonrpc":"2.0","id":"abc","method":"tools/call","params":{"name":"read","arguments":{"path":"x"}}}`))
	}()
	id := <-f.started
	if got := h(context.Background(), json.RawMessage(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"abc"}}`)); got != nil {
		t.Fatalf("notification returned %s", got)
	}
	if got := <-f.cancelled; got != id {
		t.Fatalf("cancelled %q, want %q", got, id)
	}
	close(f.finish)
	if got := string(<-done); !strings.Contains(got, `"text":"read:{\"path\":\"x\"}"`) {
		t.Fatalf("call result: %s", got)
	}
}
