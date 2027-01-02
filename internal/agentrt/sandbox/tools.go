package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// cancelSettle is how long a cancelled call waits for the exec answer after its kill finished.
const cancelSettle = 500 * time.Millisecond

// toolset is the agentrt.Tools of one run. The set follows the role: a read-only run has no tool that writes.
type toolset struct {
	box    *box
	writes bool
	digest bool
	github bool
	skills *skillSet

	mu      sync.Mutex
	calls   map[string]*activeCall
	lookups map[string]*lookupCall
}

var _ agentrt.Tools = (*toolset)(nil)

// activeCall is one tool call that is running: the process-group file its command writes, its output captures,
// and the one-way switch that turns a cancel into the kill of the group.
type activeCall struct {
	pgidFile string
	outFile  string
	errFile  string

	once      sync.Once
	cancelled atomic.Bool
	killed    chan struct{}
}

// lookupCall is one resolve_image_digest or github_read call in flight: cancelling it aborts its HTTP request,
// because closing the connection also stops the lookup on the other side.
type lookupCall struct {
	cancel  context.CancelFunc
	stopped atomic.Bool
}

func newToolset(b *box) *toolset {
	return &toolset{
		box:     b,
		writes:  !b.readOnly,
		digest:  b.sb.digestHTTP != nil && canLookup(b.role),
		github:  b.sb.githubHTTP != nil && canLookup(b.role),
		skills:  newSkillSet(b.sb.profiles, b.role),
		calls:   make(map[string]*activeCall),
		lookups: make(map[string]*lookupCall),
	}
}

// List returns the tools of the role.
func (t *toolset) List() []agentrt.Tool {
	tools := []agentrt.Tool{readFileTool, listDirTool, searchTool, runCommandTool}
	if t.writes {
		tools = append(tools, writeFileTool, editFileTool)
	}
	tools = append(tools, t.skillTool())
	if t.digest {
		tools = append(tools, digestTool)
	}
	if t.github {
		tools = append(tools, githubTool)
	}
	return tools
}

// Call runs one tool. It always returns: within agentrt.MaxToolTime, when ctx ends, or when Cancel runs.
func (t *toolset) Call(ctx context.Context, callID, name string, raw json.RawMessage) agentrt.ToolResult {
	if res, ok := t.box.refusal(); ok {
		return res
	}
	switch name {
	case "sandbox_read_file":
		return t.readFile(ctx, callID, raw)
	case "sandbox_write_file":
		if !t.writes {
			return unknownTool(name)
		}
		return t.writeFile(ctx, callID, raw)
	case "sandbox_edit_file":
		if !t.writes {
			return unknownTool(name)
		}
		return t.editFile(ctx, callID, raw)
	case "sandbox_list_dir":
		return t.listDir(ctx, callID, raw)
	case "sandbox_search":
		return t.search(ctx, callID, raw)
	case "sandbox_run_command":
		return t.runCommand(ctx, callID, raw)
	case "read_skill":
		return t.readSkill(raw)
	case "resolve_image_digest":
		if !t.digest {
			return unknownTool(name)
		}
		return t.resolveImageDigest(ctx, callID, raw)
	case "github_read":
		if !t.github {
			return unknownTool(name)
		}
		return t.readGitHub(ctx, callID, raw)
	default:
		return unknownTool(name)
	}
}

// Cancel stops the command of a call, including its process group in the sandbox, or aborts the lookup
// of a call that has one in flight.
func (t *toolset) Cancel(callID string) {
	t.mu.Lock()
	ac := t.calls[callID]
	dc := t.lookups[callID]
	if dc != nil {
		delete(t.lookups, callID)
	}
	t.mu.Unlock()
	if dc != nil {
		dc.stopped.Store(true)
		dc.cancel()
		return
	}
	if ac != nil {
		t.cancelCall(ac)
	}
}

// CancelAll stops every command that is still running and aborts every lookup in flight.
func (t *toolset) CancelAll() {
	t.mu.Lock()
	list := make([]*activeCall, 0, len(t.calls))
	for _, ac := range t.calls {
		list = append(list, ac)
	}
	lookupList := make([]*lookupCall, 0, len(t.lookups))
	for callID, dc := range t.lookups {
		delete(t.lookups, callID)
		lookupList = append(lookupList, dc)
	}
	t.mu.Unlock()
	for _, dc := range lookupList {
		dc.stopped.Store(true)
		dc.cancel()
	}
	for _, ac := range list {
		t.cancelCall(ac)
	}
}

// startLookup registers a call that is one HTTP request, so that Cancel can abort it. done must run at the end.
func (t *toolset) startLookup(ctx context.Context, callID string, timeout time.Duration) (context.Context, *lookupCall, func()) {
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	lc := &lookupCall{cancel: cancel}
	t.mu.Lock()
	t.lookups[callID] = lc
	t.mu.Unlock()
	return callCtx, lc, func() {
		t.mu.Lock()
		delete(t.lookups, callID)
		t.mu.Unlock()
		cancel()
	}
}

func (t *toolset) register(callID string, ac *activeCall) {
	t.mu.Lock()
	t.calls[callID] = ac
	t.mu.Unlock()
}

func (t *toolset) unregister(callID string, ac *activeCall) {
	t.mu.Lock()
	if t.calls[callID] == ac {
		delete(t.calls, callID)
	}
	t.mu.Unlock()
}

// cancelCall kills the process group of the call once, whether Cancel, CancelAll or the end of ctx asked for it.
func (t *toolset) cancelCall(ac *activeCall) {
	ac.once.Do(func() {
		ac.cancelled.Store(true)
		t.killGroup(ac)
		close(ac.killed)
	})
}

// killGroup runs the kill script inside the sandbox. Closing the HTTP connection to the broker does not stop a
// command, so every cancel ends with this explicit kill of the group. A command that has not written its group
// file yet is asked again: Cancel may arrive just before the command starts.
func (t *toolset) killGroup(ac *activeCall) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(killExecSeconds)*time.Second)
	defer cancel()
	req := execRequest{
		Command:        scriptCommand(killScript, ac.pgidFile, ac.outFile, ac.errFile),
		Workdir:        t.box.root,
		TimeoutSeconds: killExecSeconds,
	}
	for range killAttempts {
		res, err := t.box.sb.broker.exec(ctx, t.box.name, req)
		if err == nil {
			if res.ExitCode != exitNoGroupFile {
				return
			}
			timer := time.NewTimer(killRetryPause)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			continue
		}
		var gone *goneError
		if errors.As(err, &gone) {
			return // the sandbox is gone: nothing of the call runs any more
		}
		if ctx.Err() != nil {
			return
		}
	}
}

// base is the common name of the temporary files of one call: its process-group file and its output captures.
func (t *toolset) base(callID string) string {
	return tempDir + "/aitown-" + safeName(callID)
}

// callOutcome is what runCall observed.
type callOutcome struct {
	res       execResponse
	err       error
	gone      *goneError
	startedID string
	cancelled bool
}

// runCall runs one control command through the broker under the call registry. The HTTP request is detached from
// ctx: an ended context or Cancel kills the process group inside the sandbox instead of only closing the
// connection. The whole call is bounded by maxToolTime, also when the broker never answers.
func (t *toolset) runCall(ctx context.Context, callID string, req execRequest, httpWait time.Duration) callOutcome {
	if ctx.Err() != nil {
		return callOutcome{cancelled: true}
	}
	base := t.base(callID)
	ac := &activeCall{pgidFile: base + ".pgid", outFile: base + ".out", errFile: base + ".err", killed: make(chan struct{})}
	t.register(callID, ac)
	defer t.unregister(callID, ac)

	startedID := t.box.currentID()
	callCtx, cancelCall := context.WithTimeout(context.WithoutCancel(ctx), maxToolTime)
	defer cancelCall()
	execCtx, cancelExec := context.WithTimeout(callCtx, httpWait)
	defer cancelExec()

	type answer struct {
		res execResponse
		err error
	}
	answerCh := make(chan answer, 1)
	go func() {
		res, err := t.box.sb.broker.exec(execCtx, t.box.name, req)
		answerCh <- answer{res: res, err: err}
	}()

	watchDone := make(chan struct{})
	defer close(watchDone)
	go func() {
		select {
		case <-ctx.Done():
			t.cancelCall(ac)
		case <-watchDone:
		}
	}()

	select {
	case a := <-answerCh:
		if ac.cancelled.Load() {
			return callOutcome{cancelled: true}
		}
		out := callOutcome{res: a.res, err: a.err, startedID: startedID}
		var gone *goneError
		if errors.As(a.err, &gone) {
			out.gone = gone
		} else {
			// The broker answers 404 for a sandbox it knows nothing about: it vanished without a recorded end.
			var status *statusError
			if errors.As(a.err, &status) && status.status == http.StatusNotFound {
				out.gone = &goneError{code: codeRemoved}
				out.err = nil
			}
		}
		return out
	case <-ac.killed:
		select {
		case <-answerCh:
		case <-time.After(cancelSettle):
		}
		return callOutcome{cancelled: true}
	case <-callCtx.Done():
		// The broker did not answer in the time of a tool call. Kill the group in the background: the call
		// still returns now.
		go t.cancelCall(ac)
		return callOutcome{err: fmt.Errorf("the sandbox broker did not answer within %s", maxToolTime)}
	}
}

// failed is the answer of a call whose control command failed for a reason other than the sandbox ending.
func (t *toolset) failed(ctx context.Context, out callOutcome) (agentrt.ToolResult, bool) {
	if out.cancelled {
		return cancelledResult(), true
	}
	if out.gone != nil {
		return t.box.handleGone(ctx, out.startedID, out.gone), true
	}
	if out.err != nil {
		var unavailable *unavailableError
		if errors.As(out.err, &unavailable) {
			message := "The sandbox broker cannot be reached (" + errText(out.err) + "). Stop here: do not run more " +
				"commands. Report what was completed so far, then end this run."
			t.box.end(agentrt.EndLost, message)
			return errResult(message), true
		}
		return errResult("the sandbox broker failed the call: " + errText(out.err)), true
	}
	return agentrt.ToolResult{}, false
}

func unknownTool(name string) agentrt.ToolResult {
	return errResult("no such tool: " + name)
}

func decodeArgs(raw json.RawMessage, v any) error {
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}

// safeName turns a call id into a file name: the call id comes from the runtime, but a name never carries path
// separators or control bytes.
func safeName(callID string) string {
	out := make([]byte, 0, 48)
	for i := 0; i < len(callID) && len(out) < 48; i++ {
		c := callID[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
			out = append(out, c)
		default:
			out = append(out, '_')
		}
	}
	if len(out) == 0 {
		return "call"
	}
	return string(out)
}

func toolSchema(properties map[string]any, required ...string) json.RawMessage {
	schema := map[string]any{"type": "object", "properties": properties}
	if len(required) > 0 {
		schema["required"] = required
	}
	data, _ := json.Marshal(schema)
	return data
}

func stringProp(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

func integerProp(description string) map[string]any {
	return map[string]any{"type": "integer", "description": description}
}

// The tool descriptions and schemas the agent sees. Paths are relative to the project root of the sandbox.
var (
	readFileTool = agentrt.Tool{
		Name: "sandbox_read_file",
		Description: "Read a text file of the project inside the sandbox. The answer has one line number per line. " +
			"offset is the first line (1 by default) and limit the number of lines. Paths are relative to the " +
			"project root. Binary files are refused.",
		InputSchema: toolSchema(map[string]any{
			"path":   stringProp("path of the file, relative to the project root"),
			"offset": integerProp("first line to read, starting at 1"),
			"limit":  integerProp(fmt.Sprintf("maximum number of lines (default %d)", defaultReadLines)),
		}, "path"),
	}
	writeFileTool = agentrt.Tool{
		Name: "sandbox_write_file",
		Description: "Create or overwrite a text file of the project inside the sandbox. Parent directories are created. " +
			"The content is written whole, atomically, and keeps the mode of the file it replaces.",
		InputSchema: toolSchema(map[string]any{
			"path":    stringProp("path of the file, relative to the project root"),
			"content": stringProp("whole new content of the file"),
		}, "path", "content"),
	}
	editFileTool = agentrt.Tool{
		Name: "sandbox_edit_file",
		Description: "Replace one exact occurrence of old_string with new_string in a text file of the project. " +
			"old_string must appear exactly once in the file, so a second occurrence is an error and not a guess. " +
			"Binary files are refused.",
		InputSchema: toolSchema(map[string]any{
			"path":       stringProp("path of the file, relative to the project root"),
			"old_string": stringProp("exact text to replace; it must appear exactly once"),
			"new_string": stringProp("text to put in its place"),
		}, "path", "old_string", "new_string"),
	}
	listDirTool = agentrt.Tool{
		Name:        "sandbox_list_dir",
		Description: "List a directory or a file of the project inside the sandbox, with sizes, modes and names.",
		InputSchema: toolSchema(map[string]any{
			"path": stringProp("path of the directory or file, relative to the project root"),
		}, "path"),
	}
	searchTool = agentrt.Tool{
		Name: "sandbox_search",
		Description: "Search the project inside the sandbox with grep. query is plain text, or an extended regular " +
			"expression when is_pattern is true. The answer has path:line:text lines, at most limit of them. " +
			"Binary files are skipped.",
		InputSchema: toolSchema(map[string]any{
			"query":      stringProp("text or extended regular expression to find"),
			"is_pattern": map[string]any{"type": "boolean", "description": "treat query as an extended regular expression"},
			"path":       stringProp("directory or file to search, relative to the project root; default the whole project"),
			"limit":      integerProp(fmt.Sprintf("maximum number of matching lines (default %d)", defaultSearchResults)),
		}, "query"),
	}
	runCommandTool = agentrt.Tool{
		Name: "sandbox_run_command",
		Description: "Run a shell command in the project inside the sandbox. The answer has the exit code and the " +
			"stdout and stderr of the command, with head and tail kept and a note of what was cut. workdir is " +
			"relative to the project root. timeout_seconds defaults to " +
			fmt.Sprintf("%d", agentrt.DefaultCommandSeconds) + " and is at most " +
			fmt.Sprintf("%d", agentrt.MaxCommandSeconds) + ".",
		InputSchema: toolSchema(map[string]any{
			"command":         stringProp("shell command to run"),
			"workdir":         stringProp("directory to run in, relative to the project root"),
			"timeout_seconds": integerProp("timeout of the command in seconds"),
		}, "command"),
	}
)
