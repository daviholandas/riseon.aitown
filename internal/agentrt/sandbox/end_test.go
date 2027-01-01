package sandbox

import (
	"context"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

func TestEndKeepsFirstReasonAndNotice(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{})
	b, err := openSandbox(t, f, "end-first", agentrt.Engineer, 0)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	// A call still in flight while the run was already ending must not change the reason, the message the
	// agent sees, or the notice of the history.
	b.end(agentrt.EndLost, "first end")
	b.end(agentrt.EndOutOfMemory, "second end")
	if b.EndReason() != agentrt.EndLost {
		t.Fatalf("EndReason = %q, want the first end (%q)", b.EndReason(), agentrt.EndLost)
	}
	res, ok := b.refusal()
	if !ok || res.Text != "first end" {
		t.Fatalf("refusal = (%q, %v)", res.Text, ok)
	}
	if notice := nextNotice(t, b); notice != "first end" {
		t.Fatalf("notice = %q", notice)
	}
	select {
	case <-b.Notices():
		t.Fatal("the second end sent a second notice")
	default:
	}
}

func TestOutOfMemoryRestartIgnoresEndedCallContext(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{})
	b, err := openSandbox(t, f, "oom-ctx", agentrt.Engineer, 512)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	writeFile(t, b, "keep.txt", "work\n")
	// The runtime cancelled this call in the same moment its sandbox ran out of memory. The replacement
	// sandbox is for the run: the dead context of the call must not fail the restart and end the run.
	f.removeContainer("oom-ctx", codeOutOfMemory)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res := b.handleGone(ctx, b.currentID(), &goneError{code: codeOutOfMemory, memoryMB: 512})
	if !res.IsError || !strings.Contains(res.Text, "restart 1 of 2") {
		t.Fatalf("restart answer = %q", res.Text)
	}
	select {
	case <-b.Ended():
		t.Fatal("the cancelled call context ended the run")
	default:
	}
	if got := numberedLines(t, readFile(t, b, "keep.txt"), 1); got != "work" {
		t.Fatalf("file after the restart = %q", got)
	}
}
