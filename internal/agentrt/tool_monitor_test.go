package agentrt

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

type slowTools struct {
	started   chan struct{}
	release   chan struct{}
	cancelled chan string
}

func (t *slowTools) List() []Tool { return nil }
func (t *slowTools) Call(context.Context, string, string, json.RawMessage) ToolResult {
	close(t.started)
	<-t.release
	return ToolResult{}
}
func (t *slowTools) Cancel(id string) { t.cancelled <- id }
func (t *slowTools) CancelAll()       {}
func TestMonitoredToolsCancelsOverdueCall(t *testing.T) {
	inner := &slowTools{started: make(chan struct{}), release: make(chan struct{}), cancelled: make(chan string, 1)}
	tools := newMonitoredTools(inner)
	tools.maxTime = 20 * time.Millisecond
	done := make(chan ToolResult, 1)
	go func() { done <- tools.Call(context.Background(), "call1", "tool", nil) }()
	<-inner.started
	if n, _ := tools.status(); n != 1 {
		t.Fatalf("active calls: %d", n)
	}
	if result := <-done; !result.IsError {
		t.Fatal("overdue call succeeded")
	}
	if id := <-inner.cancelled; id != "call1" {
		t.Fatalf("canceled %q", id)
	}
	select {
	case <-tools.fault:
	default:
		t.Fatal("missing infrastructure failure")
	}
	if n, _ := tools.status(); n != 0 {
		t.Fatalf("active calls: %d", n)
	}
	close(inner.release)
}
