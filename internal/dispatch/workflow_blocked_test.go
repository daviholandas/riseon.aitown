package dispatch

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBlockedDetailsPersistAndReachItem(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.worker.hold = true
	f.until(t, func() bool { return len(f.worker.req) == 1 })
	id := f.worker.req[0].ID
	out := f.worker.results[id]
	out.State = "succeeded"
	out.Summary = `{"role":"engineer","summary":"Waiting","tests_run":[{"command":"go test","passed":true,"details":"ok"}],"risks":["CI pending"],"blocked":true,"blocked_reason":"Need <owner> choice \u001b[31mnow\u202e password=abc123"}`
	f.worker.results[id] = out
	f.until(t, f.blocked)
	run := f.record12().Runs[0]
	if run.BlockedReason != "Need <owner> choice now password=[REDACTED]" || len(run.Risks) != 1 || len(run.TestsRun) != 1 || !run.TestsRun[0].Passed {
		t.Fatalf("unexpected persisted details: %+v", run)
	}
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	f.start(t)
	f.s.Tick(t.Context())
	c, err := f.s.readCard(t.Context(), testRepo, 12)
	if err != nil {
		t.Fatal(err)
	}
	item, detail := f.s.entry(c)
	if item.BlockedReason == nil || *item.BlockedReason != run.BlockedReason || detail.Runs[0].TestsRun[0].Command != "go test" {
		t.Fatalf("details not available after restart: %+v %+v", item, detail.Runs)
	}
	b, err := os.ReadFile(filepath.Join(f.cfg.StateDir, "dispatcher.json"))
	if err != nil || strings.Contains(string(b), "abc123") || strings.Contains(string(b), `\\u001b`) {
		t.Fatalf("unsafe saved state: %v", err)
	}
	var state diskState
	if err := json.Unmarshal([]byte(`{"Items":{"x":{"Runs":[{"id":"old"}]}},"Days":{}}`), &state); err != nil || state.Items["x"].Runs[0].BlockedReason != "" {
		t.Fatalf("old state failed: %v", err)
	}
	msg := notifyBlockedData(&run)
	if !strings.Contains(msg, "Need <owner> choice") || !strings.Contains(msg, "CI pending") || !strings.Contains(msg, "go test") {
		t.Fatalf("missing notification details: %q", msg)
	}
}
