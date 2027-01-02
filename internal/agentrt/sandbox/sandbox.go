package sandbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// box is the agentrt.Sandbox of one run: the broker side of the sandbox, its tools and its ends.
type box struct {
	sb       *Sandboxes
	request  agentrt.SandboxRequest
	taskID   string
	role     agentrt.Role
	readOnly bool
	root     string // the project mount inside the sandbox: /workspaces/<run id>
	name     string // the stable container name: aitown-sbx-<run id>

	mu        sync.Mutex
	id        string
	limitMB   int64
	expiresAt time.Time
	restarts  int
	terminal  string
	closed    bool
	endReason agentrt.SandboxEnd
	ended     chan struct{}
	endOnce   sync.Once
	notices   chan string

	// recreateToken has one token: it serializes the replacement after the memory limit killed the sandbox, and
	// Close waits for a replacement in flight before it removes the container.
	recreateToken chan struct{}
	tools         *toolset
}

var _ agentrt.Sandbox = (*box)(nil)

func newBox(sb *Sandboxes, req agentrt.SandboxRequest, info sandboxInfo, expires time.Time) *box {
	b := &box{
		sb:            sb,
		request:       req,
		taskID:        req.RunID,
		role:          req.Role,
		readOnly:      agentrt.ReadOnlyRole(req.Role),
		root:          "/workspaces/" + req.RunID,
		name:          containerName(req.RunID),
		id:            info.ID,
		limitMB:       info.MemoryMB,
		expiresAt:     expires,
		ended:         make(chan struct{}),
		notices:       make(chan string, noticeBuffer),
		recreateToken: make(chan struct{}, 1),
	}
	b.recreateToken <- struct{}{}
	b.tools = newToolset(b)
	return b
}

func containerName(runID string) string { return "aitown-sbx-" + runID }

func (b *box) Tools() agentrt.Tools { return b.tools }

func (b *box) Ended() <-chan struct{} { return b.ended }

func (b *box) EndReason() agentrt.SandboxEnd {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.endReason
}

func (b *box) Notices() <-chan string { return b.notices }

// Close stops every command, removes the sandbox and closes Notices. It returns nil only when the broker
// confirmed the removal.
func (b *box) Close(ctx context.Context) error {
	b.mu.Lock()
	if !b.closed {
		b.closed = true
		if b.terminal == "" {
			b.terminal = "The sandbox was closed."
		}
		close(b.notices)
	}
	b.mu.Unlock()
	b.tools.CancelAll()
	// A replacement created by an out of memory restart in flight is removed by the same DELETE.
	select {
	case <-b.recreateToken:
		defer func() { b.recreateToken <- struct{}{} }()
	case <-ctx.Done():
		return ctx.Err()
	}
	return b.sb.remove(ctx, b.name)
}

// refusal answers a call when the sandbox can no longer serve it. The reason is the last answer of the run.
func (b *box) refusal() (agentrt.ToolResult, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.terminal != "" {
		return errResult(b.terminal), true
	}
	return agentrt.ToolResult{}, false
}

// notify queues a notice for the owner's history. It never blocks and drops the notice when the buffer is full or
// the sandbox is closed.
func (b *box) notify(text string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	select {
	case b.notices <- text:
	default:
	}
}

// end closes Ended with the reason and makes every later call fail with the message. The first end wins: a
// later end (a call still in flight while the run was already ending) must not change the reason, the message
// the agent sees, or the notice of the history.
func (b *box) end(reason agentrt.SandboxEnd, message string) {
	b.mu.Lock()
	first := b.terminal == ""
	if first {
		b.terminal = message
		b.endReason = reason
	}
	b.mu.Unlock()
	if first {
		b.notify(message)
	}
	b.endOnce.Do(func() { close(b.ended) })
}

func (b *box) currentID() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.id
}

func (b *box) limit() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.limitMB
}

// handleGone answers a tool call whose exec met a broker 410. It is the port of the recover() of
// factory/sandbox/__init__.py: only the memory limit gets a replacement, at most maxMemoryRestarts times, and the
// command is never rerun; anything else ends the run at once.
func (b *box) handleGone(ctx context.Context, startedID string, gone *goneError) agentrt.ToolResult {
	if res, ok := b.refusal(); ok {
		return res
	}
	// Another call may have replaced the sandbox while this one was in flight: then its command died in the old
	// sandbox but the run continues, and the answer is the restart message.
	b.mu.Lock()
	if b.id != startedID {
		restarts := b.restarts
		b.mu.Unlock()
		return errResult(outOfMemoryRestarted(b.limit(), restarts))
	}
	b.mu.Unlock()

	<-b.recreateToken
	defer func() { b.recreateToken <- struct{}{} }()
	if res, ok := b.refusal(); ok {
		return res
	}
	b.mu.Lock()
	if b.id != startedID {
		restarts := b.restarts
		b.mu.Unlock()
		return errResult(outOfMemoryRestarted(b.limit(), restarts))
	}
	restarts := b.restarts
	limit := b.limitMB
	b.mu.Unlock()
	if gone.memoryMB > 0 {
		limit = gone.memoryMB
	}

	if gone.code == codeOutOfMemory && restarts < maxMemoryRestarts {
		attempt := restarts + 1
		b.mu.Lock()
		b.restarts = attempt
		b.mu.Unlock()
		// The replacement sandbox belongs to the run, not to the call that saw the 410: a call the runtime
		// cancelled in the same moment must not fail the restart with its dead context. The fixed create and
		// mount-proof timeouts bound the work.
		if err := b.recreate(context.WithoutCancel(ctx)); err != nil {
			message := fmt.Sprintf("The sandbox ran out of memory and could not be recreated (%s). "+
				"Stop here: do not run more commands.", errText(err))
			b.end(agentrt.EndOutOfMemory, message)
			return errResult(message)
		}
		text := outOfMemoryRestarted(limit, attempt)
		b.notify(fmt.Sprintf("The sandbox ran out of memory (%s) and was recreated with the same workspace and cache "+
			"(restart %d of %d). The command that was running was not rerun.", memoryMessage(limit), attempt, maxMemoryRestarts))
		return errResult(text)
	}

	kills := restarts + 1
	switch gone.code {
	case codeOutOfMemory:
		message := fmt.Sprintf("The sandbox ran out of memory %d times: the command used more than %s and the sandbox "+
			"was killed, even after %d restarts. Stop here: do not run more commands. Report what was completed so far "+
			"and which command needs less memory, then end this run.", kills, memoryMessage(limit), maxMemoryRestarts)
		b.end(agentrt.EndOutOfMemory, message)
		return errResult(message)
	case codeOutOfDisk:
		message := "The sandbox was stopped because its caches, temporary files and home directory used more disk than " +
			"the limit. The project files are kept. Stop here: do not run more commands. Report what was completed so " +
			"far and which command wrote so much, then end this run."
		b.end(agentrt.EndLost, message)
		return errResult(message)
	case codeExpired:
		message := "The sandbox expired: the time allowed for this run's sandbox elapsed. Stop here: do not run more " +
			"commands. Report what was completed so far, then end this run."
		b.end(agentrt.EndExpired, message)
		return errResult(message)
	default:
		message := "The sandbox was stopped and no longer exists; every process in it is gone. Stop here: do not run " +
			"more commands. Report what was completed so far, then end this run."
		b.end(agentrt.EndLost, message)
		return errResult(message)
	}
}

// outOfMemoryRestarted is the answer to the call that lost its sandbox to the memory limit while the run continues.
func outOfMemoryRestarted(limit int64, attempt int) string {
	return fmt.Sprintf("The sandbox ran out of memory: the command used more than %s and the sandbox was killed. "+
		"A new sandbox was created (restart %d of %d) with the same workspace and /cache, so your files are intact, "+
		"temporary files on /cache included. Every background process is gone and the RAM-backed /tmp was cleared. "+
		"The command that failed was NOT rerun. Run it again with less parallelism (fewer test or build workers, "+
		"smaller batches) or split it into smaller steps.", memoryMessage(limit), attempt, maxMemoryRestarts)
}

func memoryMessage(memoryMB int64) string {
	if memoryMB > 0 {
		return fmt.Sprintf("%d MB", memoryMB)
	}
	return "its memory limit"
}

// recreate opens the replacement sandbox of a run the memory limit killed, with the remaining time of the
// original deadline so a restart never extends the run.
func (b *box) recreate(ctx context.Context) error {
	b.mu.Lock()
	expires := b.expiresAt
	b.mu.Unlock()
	ttl := 0
	if !expires.IsZero() {
		remaining := int(time.Until(expires).Seconds())
		if remaining <= 0 {
			return errors.New("the time allowed for this run's sandbox elapsed")
		}
		ttl = max(1, remaining)
	}
	return b.createAndProve(ctx, ttl)
}

// createAndProve creates the sandbox and proves its isolation inside it: the runsc runtime and, for a read-only
// role, that the project mount is read-only. A sandbox that fails a proof is removed.
func (b *box) createAndProve(ctx context.Context, ttl int) error {
	info, err := b.sb.broker.create(ctx, createRequest{
		TaskID:            b.request.RunID,
		MemoryMB:          b.request.MemoryMB,
		TTLSeconds:        ttl,
		WorkspaceReadOnly: b.readOnly,
	})
	if err != nil {
		return err
	}
	if !sandboxIDRegexp.MatchString(info.ID) {
		b.sb.removeAfterFailure(b.name)
		return errors.New("the sandbox broker did not return a valid container ID")
	}
	if info.Runtime != "runsc" {
		b.sb.removeAfterFailure(b.name)
		return errors.New("the sandbox broker did not confirm the runsc runtime")
	}
	if b.readOnly {
		if err := b.proveReadOnly(ctx); err != nil {
			b.sb.removeAfterFailure(b.name)
			return err
		}
	}
	b.mu.Lock()
	b.id = info.ID
	if info.MemoryMB > 0 {
		b.limitMB = info.MemoryMB
	}
	if b.expiresAt.IsZero() {
		b.expiresAt = parseExpires(info.ExpiresAt)
	}
	b.mu.Unlock()
	return nil
}

// proveReadOnly reads the mount table inside the sandbox and requires the project mount to be read-only. A broker
// version that accepts workspace_read_only and ignores it leaves the mount writable, and the run must not start.
func (b *box) proveReadOnly(ctx context.Context) error {
	execCtx, cancel := context.WithTimeout(ctx, time.Duration(mountProofSeconds)*time.Second+execGrace)
	defer cancel()
	res, err := b.sb.broker.exec(execCtx, b.name, execRequest{
		Command:        []string{"cat", "--", "/proc/self/mountinfo"},
		Workdir:        b.root,
		TimeoutSeconds: mountProofSeconds,
	})
	if err != nil {
		var gone *goneError
		if errors.As(err, &gone) {
			return fmt.Errorf("the sandbox ended before its read-only mount could be verified (%s)", gone.code)
		}
		return fmt.Errorf("cannot read the mount table inside the sandbox: %w", err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("cannot read the mount table inside the sandbox (exit %d)", res.ExitCode)
	}
	if !readOnlyMount(res.Stdout, b.root) {
		return errors.New("the sandbox broker did not enforce a read-only workspace mount")
	}
	return nil
}

// readOnlyMount reports whether the mount table has mountpoint mounted with the ro option.
func readOnlyMount(mountinfo, mountpoint string) bool {
	for _, line := range strings.Split(mountinfo, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 || fields[4] != mountpoint {
			continue
		}
		if fields[5] == "ro" || strings.HasPrefix(fields[5], "ro,") {
			return true
		}
	}
	return false
}

// bound keeps head and tail of a long answer with a note of how much was cut.
func bound(text string) string {
	if len(text) <= maxAnswerBytes {
		return text
	}
	half := maxAnswerBytes / 2
	head := text[:half]
	tail := text[len(text)-half:]
	// Do not leave a multi-byte character split in the answer.
	for len(head) > 0 && !utf8.ValidString(head) {
		head = head[:len(head)-1]
	}
	for len(tail) > 0 && !utf8.ValidString(tail) {
		tail = tail[1:]
	}
	cut := len(text) - len(head) - len(tail)
	return fmt.Sprintf("%s\n[... %d bytes omitted in the middle ...]\n%s", head, cut, tail)
}

func errResult(text string) agentrt.ToolResult {
	return agentrt.ToolResult{Text: strings.ToValidUTF8(text, "\uFFFD"), IsError: true}
}

func okResult(text string) agentrt.ToolResult {
	return agentrt.ToolResult{Text: strings.ToValidUTF8(bound(text), "\uFFFD")}
}

func cancelledResult() agentrt.ToolResult {
	return errResult("cancelled: the call was stopped before it finished; the process group of its command was killed.")
}

// errText is the message of an error without its wrapper, for the agent.
func errText(err error) string {
	var status *statusError
	if errors.As(err, &status) {
		if status.message != "" {
			return fmt.Sprintf("%s (HTTP %d)", status.message, status.status)
		}
		return fmt.Sprintf("HTTP %d", status.status)
	}
	var gone *goneError
	if errors.As(err, &gone) {
		return "the sandbox ended (" + gone.code + ")"
	}
	return err.Error()
}
