package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

func openSandbox(t *testing.T, f *fakeBroker, runID string, role agentrt.Role, memoryMB int64) (*box, error) {
	t.Helper()
	sb, err := f.sandboxes().Open(context.Background(), agentrt.SandboxRequest{
		RunID: runID, Role: role, TTLSeconds: 300, MemoryMB: memoryMB,
	})
	if err != nil {
		return nil, err
	}
	b := sb.(*box)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = b.Close(ctx)
	})
	return b, nil
}

func TestToolsSuiteOnFakeBroker(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{})
	runToolSuite(t, &fakeFixture{f: f})
}

func TestOpenConfirmsRuntime(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{runtime: "runc"})
	_, err := openSandbox(t, f, "run-a", agentrt.Engineer, 0)
	if err == nil {
		t.Fatal("Open accepted a sandbox without the runsc runtime")
	}
	var rt *agentrt.Error
	if !errors.As(err, &rt) || rt.Kind != agentrt.FailInfra {
		t.Fatalf("Open error = %v (%T), want *agentrt.Error FailInfra", err, err)
	}
	if !strings.Contains(rt.Message, "runsc") {
		t.Fatalf("Open error message = %q", rt.Message)
	}
	if f.activeCount() != 0 {
		t.Fatalf("%d sandboxes left behind after a failed proof", f.activeCount())
	}
}

func TestOpenPassesMemoryTTLAndRole(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{})
	b, err := openSandbox(t, f, "run-b", agentrt.Reviewer, 512)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got := f.lastCreate()
	if got.TaskID != "run-b" || got.MemoryMB != 512 || got.TTLSeconds != 300 || !got.WorkspaceReadOnly {
		t.Fatalf("create request = %+v", got)
	}
	if b.name != "aitown-sbx-run-b" || b.root != "/workspaces/run-b" {
		t.Fatalf("sandbox names: name=%q root=%q", b.name, b.root)
	}
	_, err = openSandbox(t, f, "run-c", agentrt.Engineer, 0)
	if err != nil {
		t.Fatalf("Open engineer: %v", err)
	}
	if got := f.lastCreate(); got.WorkspaceReadOnly {
		t.Fatalf("engineer sandbox requested read-only: %+v", got)
	}
}

func TestOpenProvesReadOnlyMount(t *testing.T) {
	// A broker that accepts workspace_read_only and ignores it leaves the mount writable.
	f := newFakeBroker(t, fakeOptions{lieReadOnly: true})
	_, err := openSandbox(t, f, "run-ro", agentrt.Reviewer, 0)
	if err == nil {
		t.Fatal("Open accepted a writable project mount for a read-only role")
	}
	var rt *agentrt.Error
	if !errors.As(err, &rt) || rt.Kind != agentrt.FailInfra {
		t.Fatalf("Open error = %v", err)
	}
	if !strings.Contains(rt.Message, "read-only") {
		t.Fatalf("Open error message = %q", rt.Message)
	}
	if f.activeCount() != 0 {
		t.Fatalf("%d sandboxes left behind after a failed read-only proof", f.activeCount())
	}
	// An engineer sandbox has no read-only proof: no mount table is read.
	before := len(f.execRequests())
	if _, err := openSandbox(t, f, "run-eng", agentrt.Engineer, 0); err != nil {
		t.Fatalf("Open engineer: %v", err)
	}
	for _, req := range f.execRequests()[before:] {
		if strings.Contains(strings.Join(req.Command, " "), "mountinfo") {
			t.Fatalf("engineer Open read the mount table: %v", req.Command)
		}
	}
}

func TestOpenRejectsInvalidRunID(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{})
	for _, runID := range []string{"", "UPPER", "../escape", "a/b", "x'; rm -rf /", strings.Repeat("a", 65)} {
		_, err := openSandbox(t, f, runID, agentrt.Engineer, 0)
		if err == nil {
			t.Fatalf("Open accepted the run id %q", runID)
		}
		var rt *agentrt.Error
		if !errors.As(err, &rt) || rt.Kind != agentrt.FailInfra {
			t.Fatalf("Open(%q) error = %v, want FailInfra", runID, err)
		}
	}
	if len(f.creates) != 0 {
		t.Fatalf("broker received create requests for invalid run ids: %+v", f.creates)
	}
}

func TestOpenNoRoom(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{maxConcurrent: 1})
	first, err := openSandbox(t, f, "room-a", agentrt.Engineer, 0)
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}
	_, err = openSandbox(t, f, "room-b", agentrt.Engineer, 0)
	if !errors.Is(err, agentrt.ErrNoRoom) {
		t.Fatalf("second Open error = %v, want errors.Is(agentrt.ErrNoRoom)", err)
	}
	if f.activeCount() != 1 {
		t.Fatalf("a refused Open left a sandbox behind: active=%d", f.activeCount())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := first.Close(ctx); err != nil {
		t.Fatalf("Close first: %v", err)
	}
	if _, err := openSandbox(t, f, "room-b", agentrt.Engineer, 0); err != nil {
		t.Fatalf("Open after room freed: %v", err)
	}
}

func TestManySandboxesAtOnce(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{maxConcurrent: 3})
	const n = 3
	boxes := make([]*box, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			boxes[i], errs[i] = openSandbox(t, f, fmt.Sprintf("many-%d", i), agentrt.Engineer, 256)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("Open %d: %v", i, err)
		}
	}
	if f.activeCount() != n {
		t.Fatalf("active sandboxes = %d, want %d", f.activeCount(), n)
	}
	// Each sandbox has its own project: a file written in one is invisible in the others.
	for i, b := range boxes {
		writeFile(t, b, "mine.txt", fmt.Sprintf("sandbox %d\n", i))
	}
	for i, b := range boxes {
		got := numberedLines(t, readFile(t, b, "mine.txt"), 1)
		if got != fmt.Sprintf("sandbox %d", i) {
			t.Fatalf("sandbox %d read %q", i, got)
		}
		for j := range boxes {
			if i == j {
				continue
			}
			if _, err := os.Stat(f.wsDir(boxes[j].taskID) + "/mine.txt"); err != nil {
				t.Fatalf("sandbox %d lost its file: %v", j, err)
			}
		}
	}
	// Commands run independently in each sandbox.
	var runWG sync.WaitGroup
	results := make([]string, n)
	for i, b := range boxes {
		runWG.Add(1)
		go func(i int, b *box) {
			defer runWG.Done()
			results[i] = mustOK(t, call(t, b, "sandbox_run_command", fmt.Sprintf(`{"command":"cat mine.txt; echo tag-%d"}`, i)), "run in parallel")
		}(i, b)
	}
	runWG.Wait()
	for i, res := range results {
		if !strings.Contains(res, fmt.Sprintf("sandbox %d", i)) || !strings.Contains(res, fmt.Sprintf("tag-%d", i)) {
			t.Fatalf("parallel run %d = %q", i, res)
		}
	}
	for _, b := range boxes {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := b.Close(ctx); err != nil {
			t.Fatalf("Close: %v", err)
		}
		cancel()
	}
	if f.activeCount() != 0 {
		t.Fatalf("active sandboxes after Close = %d", f.activeCount())
	}
}

func TestRemoveIsSafeAndRetries(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{})
	sandboxes := f.sandboxes()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// A run with no sandbox at all.
	if err := sandboxes.Remove(ctx, "never-opened"); err != nil {
		t.Fatalf("Remove of a run with no sandbox = %v", err)
	}
	// A run whose sandbox was left behind after a restart.
	if _, err := sandboxes.Open(ctx, agentrt.SandboxRequest{RunID: "left-behind", Role: agentrt.Engineer, TTLSeconds: 60}); err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := sandboxes.Remove(ctx, "left-behind"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if f.activeCount() != 0 {
		t.Fatalf("active sandboxes after Remove = %d", f.activeCount())
	}
	// The broker fails twice before it confirms: Remove retries and succeeds.
	f.setDeleteFailures(2)
	if _, err := sandboxes.Open(ctx, agentrt.SandboxRequest{RunID: "flaky-remove", Role: agentrt.Engineer, TTLSeconds: 60}); err != nil {
		t.Fatalf("Open: %v", err)
	}
	before := f.deleteCount()
	if err := sandboxes.Remove(ctx, "flaky-remove"); err != nil {
		t.Fatalf("Remove with retries: %v", err)
	}
	if got := f.deleteCount() - before; got < 3 {
		t.Fatalf("Remove attempts = %d, want at least 3", got)
	}
	// The context ends while the broker keeps failing.
	f.setDeleteFailures(1000)
	if _, err := sandboxes.Open(ctx, agentrt.SandboxRequest{RunID: "no-remove", Role: agentrt.Engineer, TTLSeconds: 60}); err != nil {
		t.Fatalf("Open: %v", err)
	}
	shortCtx, shortCancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer shortCancel()
	if err := sandboxes.Remove(shortCtx, "no-remove"); err == nil {
		t.Fatal("Remove with an unreachable confirmation returned nil")
	}
	// Cleanup after the failure injection.
	f.setDeleteFailures(0)
	if err := sandboxes.Remove(context.Background(), "no-remove"); err != nil {
		t.Fatalf("Remove after the injection: %v", err)
	}
}

func TestCloseStopsCommandsAndRetries(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{})
	b, err := openSandbox(t, f, "close-me", agentrt.Engineer, 0)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	done := make(chan agentrt.ToolResult, 1)
	go func() {
		done <- b.Tools().Call(context.Background(), "close-cmd", "sandbox_run_command",
			[]byte(`{"command":"sleep 40 & echo $! > closepid.pid; wait"}`))
	}()
	pid := waitPID(t, &fakeFixture{f: f}, b, "closepid.pid")
	f.setDeleteFailures(1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := b.Close(ctx); err != nil {
		t.Fatalf("Close with one failed delete: %v", err)
	}
	<-done
	if fx := (&fakeFixture{f: f}); fx.alive(b, pid) {
		t.Fatalf("command %d still runs after Close", pid)
	}
	if f.activeCount() != 0 {
		t.Fatalf("active sandboxes after Close = %d", f.activeCount())
	}
	// Notices is closed by Close; Ended is not (the runtime closed the sandbox itself).
	select {
	case _, ok := <-b.Notices():
		for ok {
			_, ok = <-b.Notices()
		}
	default:
		t.Fatal("Notices is not closed after Close")
	}
	select {
	case <-b.Ended():
		t.Fatal("Ended closed on a Close by the runtime")
	default:
	}
	// A later call is refused.
	if res := call(t, b, "sandbox_read_file", `{"path":"x"}`); !res.IsError {
		t.Fatalf("call after Close = %q", res.Text)
	}
	// Close is safe to call twice.
	if err := b.Close(ctx); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func nextNotice(t *testing.T, b *box) string {
	t.Helper()
	select {
	case text, ok := <-b.Notices():
		if !ok {
			t.Fatal("Notices closed before the expected notice")
		}
		return text
	case <-time.After(3 * time.Second):
		t.Fatal("no notice arrived")
		return ""
	}
}

func TestOutOfMemoryRestartsThenEnds(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{})
	b, err := openSandbox(t, f, "oom-run", agentrt.Engineer, 512)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	writeFile(t, b, "keep.txt", "the work\n")

	// First kill: the sandbox is recreated, the answer tells the agent what happened and what was kept.
	res := call(t, b, "sandbox_run_command", `{"command":"echo $$ > oom1.pid; sleep 30; echo aitown-fake-oom"}`)
	if !res.IsError {
		t.Fatalf("out of memory answer is not an error: %q", res.Text)
	}
	if !strings.Contains(res.Text, "ran out of memory") || !strings.Contains(res.Text, "restart 1 of 2") ||
		!strings.Contains(res.Text, "512 MB") || !strings.Contains(res.Text, "NOT rerun") {
		t.Fatalf("restart answer = %q", res.Text)
	}
	notice := nextNotice(t, b)
	if !strings.Contains(notice, "ran out of memory") || !strings.Contains(notice, "restart 1 of 2") {
		t.Fatalf("restart notice = %q", notice)
	}
	// The command of the killed sandbox is gone.
	pid := readPID(t, f.wsDir("oom-run"), "oom1.pid")
	if (&fakeFixture{f: f}).alive(b, pid) {
		t.Fatalf("command %d of the killed sandbox still runs", pid)
	}
	// The workspace survived the restart.
	if got := numberedLines(t, readFile(t, b, "keep.txt"), 1); got != "the work" {
		t.Fatalf("file after the restart = %q", got)
	}

	// Second kill.
	res = call(t, b, "sandbox_run_command", `{"command":"echo $$ > oom2.pid; sleep 30; echo aitown-fake-oom"}`)
	if !strings.Contains(res.Text, "restart 2 of 2") {
		t.Fatalf("second restart answer = %q", res.Text)
	}
	if notice = nextNotice(t, b); !strings.Contains(notice, "restart 2 of 2") {
		t.Fatalf("second notice = %q", notice)
	}

	// Third kill: the run ends.
	res = call(t, b, "sandbox_run_command", `{"command":"echo $$ > oom3.pid; sleep 30; echo aitown-fake-oom"}`)
	if !res.IsError {
		t.Fatalf("final out of memory answer is not an error: %q", res.Text)
	}
	if !strings.Contains(res.Text, "ran out of memory 3 times") || !strings.Contains(res.Text, "do not run more commands") {
		t.Fatalf("final answer = %q", res.Text)
	}
	select {
	case <-b.Ended():
	case <-time.After(3 * time.Second):
		t.Fatal("Ended did not close after the final out of memory")
	}
	if b.EndReason() != agentrt.EndOutOfMemory {
		t.Fatalf("EndReason = %q, want %q", b.EndReason(), agentrt.EndOutOfMemory)
	}
	// The terminal end is also a notice for the history.
	if notice = nextNotice(t, b); !strings.Contains(notice, "3 times") {
		t.Fatalf("final notice = %q", notice)
	}
	// Later calls are refused with the reason.
	late := call(t, b, "sandbox_read_file", `{"path":"keep.txt"}`)
	if !late.IsError || late.Text != res.Text {
		t.Fatalf("call after the end = %q", late.Text)
	}
	if f.activeCount() != 0 {
		t.Fatalf("active sandboxes after the final kill = %d", f.activeCount())
	}
}

func readPID(t *testing.T, dir, name string) int {
	t.Helper()
	data, err := os.ReadFile(dir + "/" + name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	var pid int
	if _, err := fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &pid); err != nil {
		t.Fatalf("pid file %s = %q", name, data)
	}
	return pid
}

func TestExpiredEndsAtOnce(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{})
	b, err := openSandbox(t, f, "exp-run", agentrt.Engineer, 0)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	f.expire("exp-run")
	res := call(t, b, "sandbox_read_file", `{"path":"any.txt"}`)
	if !res.IsError || !strings.Contains(res.Text, "expired") || !strings.Contains(res.Text, "do not run more commands") {
		t.Fatalf("expired answer = %q", res.Text)
	}
	select {
	case <-b.Ended():
	case <-time.After(3 * time.Second):
		t.Fatal("Ended did not close for an expired sandbox")
	}
	if b.EndReason() != agentrt.EndExpired {
		t.Fatalf("EndReason = %q, want %q", b.EndReason(), agentrt.EndExpired)
	}
	if f.activeCount() != 0 {
		t.Fatalf("an expired sandbox was recreated: active=%d", f.activeCount())
	}
	late := call(t, b, "sandbox_run_command", `{"command":"true"}`)
	if !late.IsError || late.Text != res.Text {
		t.Fatalf("call after expiry = %q", late.Text)
	}
}

func TestRemovedEndsAsLost(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{})
	b, err := openSandbox(t, f, "lost-run", agentrt.Engineer, 0)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	f.removeContainer("lost-run", codeRemoved)
	res := call(t, b, "sandbox_run_command", `{"command":"echo hi"}`)
	if !res.IsError || !strings.Contains(res.Text, "no longer exists") {
		t.Fatalf("removed answer = %q", res.Text)
	}
	select {
	case <-b.Ended():
	case <-time.After(3 * time.Second):
		t.Fatal("Ended did not close for a removed sandbox")
	}
	if b.EndReason() != agentrt.EndLost {
		t.Fatalf("EndReason = %q, want %q", b.EndReason(), agentrt.EndLost)
	}
	late := call(t, b, "sandbox_read_file", `{"path":"x"}`)
	if !late.IsError || late.Text != res.Text {
		t.Fatalf("call after removal = %q", late.Text)
	}
}

func TestBrokerUnreachable(t *testing.T) {
	sb := New(Options{BrokerSocket: "/nonexistent/aitown-test-broker.sock", Profiles: testProfiles()})
	_, err := sb.Open(context.Background(), agentrt.SandboxRequest{RunID: "down-run", Role: agentrt.Engineer, TTLSeconds: 60})
	var rt *agentrt.Error
	if !errors.As(err, &rt) || rt.Kind != agentrt.FailInfra {
		t.Fatalf("Open error = %v, want FailInfra", err)
	}
	shortCtx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := sb.Remove(shortCtx, "down-run"); err == nil {
		t.Fatal("Remove with an unreachable broker returned nil")
	}
}

func TestCallReturnsWithinMaxToolTimeWhenBrokerHangs(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{})
	b, err := openSandbox(t, f, "hang-run", agentrt.Engineer, 0)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	saved := maxToolTime
	maxToolTime = 400 * time.Millisecond
	defer func() { maxToolTime = saved }()
	f.setHangExec(true)
	defer f.unhangAll()
	start := time.Now()
	res := b.Tools().Call(context.Background(), "hang-1", "sandbox_run_command", []byte(`{"command":"echo hi"}`))
	elapsed := time.Since(start)
	if !res.IsError {
		t.Fatalf("a hung broker answered success: %q", res.Text)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("Call took %s with a hung broker, want about %s", elapsed, maxToolTime)
	}
	if !strings.Contains(res.Text, "did not answer") {
		t.Fatalf("hung broker answer = %q", res.Text)
	}
}

func TestWriteStaysUnderBrokerBodyLimit(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{})
	b, err := openSandbox(t, f, "big-write", agentrt.Engineer, 0)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	line := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n"
	var content strings.Builder
	for content.Len() < 300*1024 {
		content.WriteString(line)
	}
	writeFile(t, b, "big.txt", content.String())
	if most := f.maxExecBody(); most >= maxBrokerBody {
		t.Fatalf("an exec request of %d bytes reached the broker, limit is %d", most, maxBrokerBody)
	} else if most <= writePartBytes {
		t.Fatalf("the write went out in one request of %d bytes; large content must be split", most)
	}
	answer := mustOK(t, call(t, b, "sandbox_run_command", `{"command":"wc -c < big.txt"}`), "size after big write")
	if !strings.Contains(answer, fmt.Sprintf("\n%d\n", content.Len())) {
		t.Fatalf("big write size answer = %q, want %d", answer, content.Len())
	}
}

func TestCommandTimeoutDefaultsAndClamp(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{})
	b, err := openSandbox(t, f, "clamp-run", agentrt.Engineer, 0)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	mustOK(t, call(t, b, "sandbox_run_command", `{"command":"true"}`), "default timeout")
	if got := f.lastExec().TimeoutSeconds; got != agentrt.DefaultCommandSeconds {
		t.Fatalf("default timeout_seconds = %d, want %d", got, agentrt.DefaultCommandSeconds)
	}
	mustOK(t, call(t, b, "sandbox_run_command", `{"command":"true","timeout_seconds":99999}`), "clamped timeout")
	if got := f.lastExec().TimeoutSeconds; got != agentrt.MaxCommandSeconds {
		t.Fatalf("clamped timeout_seconds = %d, want %d", got, agentrt.MaxCommandSeconds)
	}
	mustOK(t, call(t, b, "sandbox_run_command", `{"command":"true","timeout_seconds":5}`), "explicit timeout")
	if got := f.lastExec().TimeoutSeconds; got != 5 {
		t.Fatalf("timeout_seconds = %d, want 5", got)
	}
}

func TestSkillsFromRoleProfile(t *testing.T) {
	// The layout the runtime embeds from factory/profiles has to match the one read_skill expects.
	profiles := os.DirFS("../../../factory/profiles")
	set := newSkillSet(profiles, agentrt.Engineer)
	if !set.has("implement-slice") {
		t.Fatalf("engineer profile skills = %v, want implement-slice", set.names)
	}
	if newSkillSet(profiles, agentrt.Lead).has("security-review") {
		t.Fatal("lead sees a reviewer skill")
	}
}

func TestOutOfMemoryConcurrentCallsSingleRestart(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{})
	b, err := openSandbox(t, f, "oom-both", agentrt.Engineer, 512)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	answers := make([]agentrt.ToolResult, 2)
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			answers[i] = b.Tools().Call(context.Background(), fmt.Sprintf("oom-%d", i), "sandbox_run_command",
				[]byte(`{"command":"sleep 30; echo aitown-fake-oom"}`))
		}(i)
	}
	wg.Wait()
	for i, res := range answers {
		if !res.IsError || !strings.Contains(res.Text, "ran out of memory") || !strings.Contains(res.Text, "restart 1 of 2") {
			t.Fatalf("answer %d = %q", i, res.Text)
		}
	}
	if f.activeCount() != 1 {
		t.Fatalf("active sandboxes after two concurrent out of memory answers = %d, want 1", f.activeCount())
	}
	// Only one restart was spent: the next kill is the second and last restart.
	res := call(t, b, "sandbox_run_command", `{"command":"sleep 30; echo aitown-fake-oom"}`)
	if !strings.Contains(res.Text, "restart 2 of 2") {
		t.Fatalf("next answer = %q", res.Text)
	}
}

func TestOutOfMemoryRecreateFailureEnds(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{})
	b, err := openSandbox(t, f, "oom-fail", agentrt.Engineer, 512)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	// The broker that recreates the sandbox no longer reports the runsc runtime: the restart fails.
	f.setRuntime("docker")
	res := call(t, b, "sandbox_run_command", `{"command":"sleep 30; echo aitown-fake-oom"}`)
	if !res.IsError || !strings.Contains(res.Text, "could not be recreated") || !strings.Contains(res.Text, "do not run more commands") {
		t.Fatalf("answer = %q", res.Text)
	}
	select {
	case <-b.Ended():
	case <-time.After(3 * time.Second):
		t.Fatal("Ended did not close after a failed recreate")
	}
	if b.EndReason() != agentrt.EndOutOfMemory {
		t.Fatalf("EndReason = %q, want %q", b.EndReason(), agentrt.EndOutOfMemory)
	}
	if f.activeCount() != 0 {
		t.Fatalf("a failed recreate left a sandbox behind: active=%d", f.activeCount())
	}
}

func TestVanishedSandboxEndsAsLost(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{})
	b, err := openSandbox(t, f, "vanish", agentrt.Engineer, 0)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	// The container is removed without the broker recording how it ended: exec answers 404, not 410.
	f.vanish("vanish")
	res := call(t, b, "sandbox_run_command", `{"command":"echo hi"}`)
	if !res.IsError || !strings.Contains(res.Text, "no longer exists") {
		t.Fatalf("vanished answer = %q", res.Text)
	}
	select {
	case <-b.Ended():
	case <-time.After(3 * time.Second):
		t.Fatal("Ended did not close for a vanished sandbox")
	}
	if b.EndReason() != agentrt.EndLost {
		t.Fatalf("EndReason = %q, want %q", b.EndReason(), agentrt.EndLost)
	}
}

func TestBrokerUnreachableMidCallEndsLost(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{})
	sb, err := f.sandboxes().Open(context.Background(), agentrt.SandboxRequest{
		RunID: "broker-down", Role: agentrt.Engineer, TTLSeconds: 60,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	b := sb.(*box)
	if err := f.srv.Close(); err != nil {
		t.Fatalf("close fake server: %v", err)
	}
	res := call(t, b, "sandbox_run_command", `{"command":"echo hi"}`)
	if !res.IsError || !strings.Contains(res.Text, "cannot be reached") {
		t.Fatalf("unreachable answer = %q", res.Text)
	}
	select {
	case <-b.Ended():
	case <-time.After(3 * time.Second):
		t.Fatal("Ended did not close when the broker cannot be reached")
	}
	if b.EndReason() != agentrt.EndLost {
		t.Fatalf("EndReason = %q, want %q", b.EndReason(), agentrt.EndLost)
	}
}
