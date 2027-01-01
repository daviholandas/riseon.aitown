package agentrt

import (
	"context"
	"encoding/json"
	"sync"
	"time"
)

type monitoredTools struct {
	Tools
	mu        sync.Mutex
	active    int
	idleSince time.Time
	changed   chan struct{}
	fault     chan struct{}
	maxTime   time.Duration
}

func newMonitoredTools(tools Tools) *monitoredTools {
	return &monitoredTools{Tools: tools, idleSince: time.Now(), changed: make(chan struct{}, 1), fault: make(chan struct{}, 1), maxTime: MaxToolTime}
}
func (t *monitoredTools) notify() {
	select {
	case t.changed <- struct{}{}:
	default:
	}
}
func (t *monitoredTools) status() (int, time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.active, t.idleSince
}
func (t *monitoredTools) Call(ctx context.Context, id, name string, args json.RawMessage) ToolResult {
	t.mu.Lock()
	t.active++
	t.mu.Unlock()
	t.notify()
	defer func() {
		t.mu.Lock()
		t.active--
		if t.active == 0 {
			t.idleSince = time.Now()
		}
		t.mu.Unlock()
		t.notify()
	}()
	callCtx, cancel := context.WithTimeout(ctx, t.maxTime)
	defer cancel()
	done := make(chan ToolResult, 1)
	go func() { done <- t.Tools.Call(callCtx, id, name, args) }()
	select {
	case result := <-done:
		return result
	case <-callCtx.Done():
		t.Tools.Cancel(id)
		if ctx.Err() == nil {
			select {
			case t.fault <- struct{}{}:
			default:
			}
		}
		return ToolResult{Text: "Tool call timed out or was canceled.", IsError: true}
	}
}
