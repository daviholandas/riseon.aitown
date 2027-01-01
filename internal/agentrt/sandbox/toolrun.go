package sandbox

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// commandFrame is the size-prefixed answer of the wrapper of sandbox_run_command: the full and kept sizes of
// both streams, then the kept bytes of stdout and stderr.
type commandFrame struct {
	origOut, origErr int
	keptOut, keptErr int
	out, err         string
}

func (t *toolset) runCommand(ctx context.Context, callID string, raw json.RawMessage) agentrt.ToolResult {
	var args struct {
		Command        string `json:"command"`
		Workdir        string `json:"workdir"`
		TimeoutSeconds int    `json:"timeout_seconds"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return errResult(err.Error())
	}
	if strings.TrimSpace(args.Command) == "" {
		return errResult("command is empty")
	}
	workdir := t.box.root
	if strings.TrimSpace(args.Workdir) != "" {
		w, err := t.box.projectPath(args.Workdir)
		if err != nil {
			return errResult(err.Error())
		}
		workdir = w
	}
	seconds := args.TimeoutSeconds
	if seconds <= 0 {
		seconds = agentrt.DefaultCommandSeconds
	}
	if seconds > agentrt.MaxCommandSeconds {
		seconds = agentrt.MaxCommandSeconds
	}
	base := t.base(callID)
	req := execRequest{
		Command: scriptCommand(runScript,
			base+".pgid", t.box.root, workdir, base+".out", base+".err", args.Command),
		Workdir: t.box.root,
		// Literal worker setting only: no environment of the runtime reaches the sandbox.
		Env:            map[string]string{"GIT_TERMINAL_PROMPT": "0"},
		TimeoutSeconds: seconds,
	}
	out := t.runCall(ctx, callID, req, time.Duration(seconds)*time.Second+execGrace)
	if res, done := t.failed(ctx, out); done {
		return res
	}
	if out.res.ExitCode == exitNoWorkdir || out.res.ExitCode == exitOutsideProject {
		// No frame means the wrapper refused the work directory before running the command; a command that
		// exited with the same code still has its frame.
		if _, framed := parseFrame(out.res.Stdout); !framed {
			return t.controlExit(out.res.ExitCode, args.Workdir, out.res.Stderr)
		}
	}
	return t.formatRun(out.res, seconds)
}

// formatRun answers the agent with the exit code, the timeout note and the bounded streams of the command.
func (t *toolset) formatRun(res execResponse, seconds int) agentrt.ToolResult {
	var b strings.Builder
	fmt.Fprintf(&b, "exit code: %d\n", res.ExitCode)
	if res.TimedOut {
		fmt.Fprintf(&b, "timed out after %d seconds\n", seconds)
	}
	var outText, errText string
	if frame, ok := parseFrame(res.Stdout); ok {
		outText, _ = joinStream(frame.origOut, frame.keptOut, frame.out)
		errText, _ = joinStream(frame.origErr, frame.keptErr, frame.err)
	}
	b.WriteString("--- stdout ---\n")
	if outText != "" {
		b.WriteString(outText)
		if !strings.HasSuffix(outText, "\n") {
			b.WriteString("\n")
		}
	}
	b.WriteString("--- stderr ---\n")
	if errText != "" {
		b.WriteString(errText)
		if !strings.HasSuffix(errText, "\n") {
			b.WriteString("\n")
		}
	}
	answer := okResult(b.String())
	answer.IsError = res.TimedOut || res.ExitCode != 0
	return answer
}

// parseFrame splits the framed stdout of the command wrapper: the four byte counts, then the kept bytes of
// stdout and stderr in base64.
func parseFrame(stdout string) (commandFrame, bool) {
	header, rest, found := strings.Cut(stdout, "\n")
	if !found {
		return commandFrame{}, false
	}
	fields := strings.Fields(header)
	if len(fields) != 4 {
		return commandFrame{}, false
	}
	var nums [4]int
	for i, field := range fields {
		n, err := strconv.Atoi(field)
		if err != nil || n < 0 {
			return commandFrame{}, false
		}
		nums[i] = n
	}
	outLine, rest, found := strings.Cut(rest, "\n")
	if !found {
		return commandFrame{}, false
	}
	errLine := strings.TrimSuffix(rest, "\n")
	outBytes, err := base64.StdEncoding.DecodeString(outLine)
	if err != nil || len(outBytes) != nums[2] {
		return commandFrame{}, false
	}
	errBytes, err := base64.StdEncoding.DecodeString(errLine)
	if err != nil || len(errBytes) != nums[3] {
		return commandFrame{}, false
	}
	return commandFrame{
		origOut: nums[0], origErr: nums[1],
		keptOut: nums[2], keptErr: nums[3],
		out: string(outBytes), err: string(errBytes),
	}, true
}

// joinStream keeps the head and tail of a stream that exceeded the kept size, with a note of the cut bytes.
func joinStream(orig, kept int, view string) (string, int) {
	view = strings.ToValidUTF8(view, "\uFFFD")
	if orig <= kept || kept < 2 {
		return view, 0
	}
	half := kept / 2
	cut := orig - kept
	head := strings.ToValidUTF8(view[:half], "\uFFFD")
	tail := strings.ToValidUTF8(view[half:], "\uFFFD")
	return head + fmt.Sprintf("\n[... %d bytes omitted in the middle ...]\n", cut) + tail, cut
}
