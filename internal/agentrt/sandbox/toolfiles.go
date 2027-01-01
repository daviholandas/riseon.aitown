package sandbox

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// projectPath resolves an agent path against the project root. It refuses a path that is empty, carries a NUL
// byte, contains "..", or is an absolute path outside the project. Symlinks are resolved again inside the sandbox.
func (b *box) projectPath(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("path is empty")
	}
	if strings.ContainsRune(raw, 0) {
		return "", errors.New("path contains a NUL byte")
	}
	p := raw
	if strings.HasPrefix(p, "/") {
		switch {
		case p == b.root:
			return b.root, nil
		case strings.HasPrefix(p, b.root+"/"):
			p = strings.TrimPrefix(p, b.root+"/")
		default:
			return "", fmt.Errorf("path %q is outside the project (%s)", raw, b.root)
		}
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".." {
			return "", fmt.Errorf("path %q contains \"..\"", raw)
		}
	}
	cleaned := path.Clean(p)
	if cleaned == "." || cleaned == "" {
		return b.root, nil
	}
	return b.root + "/" + cleaned, nil
}

// isControlExit maps the exit codes of the tool scripts to the answer of the agent.
func (t *toolset) controlExit(code int, path, stderr string) agentrt.ToolResult {
	switch code {
	case exitBinary:
		return errResult(fmt.Sprintf("%s is a binary file (it contains bytes that are not text); the file tools handle text "+
			"files only. Use sandbox_run_command to inspect or decode it.", path))
	case exitNotFound:
		return errResult("no such file or directory: " + path)
	case exitUnreadable:
		return errResult("cannot read or write " + path + stderrNote(stderr))
	case exitOutsideProject:
		return errResult("path is outside the project: " + path)
	case exitWriteFailed:
		return errResult("could not write " + path + stderrNote(stderr))
	case exitNoWorkdir:
		return errResult("no such working directory: " + path)
	default:
		return errResult(fmt.Sprintf("the tool command failed (exit %d) on %s%s", code, path, stderrNote(stderr)))
	}
}

func stderrNote(stderr string) string {
	trimmed := strings.TrimSpace(stderr)
	if trimmed == "" {
		return ""
	}
	if len(trimmed) > 512 {
		trimmed = trimmed[:512] + "..."
	}
	return ": " + trimmed
}

func (t *toolset) readFile(ctx context.Context, callID string, raw json.RawMessage) agentrt.ToolResult {
	var args struct {
		Path   string `json:"path"`
		Offset int    `json:"offset"`
		Limit  int    `json:"limit"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return errResult(err.Error())
	}
	target, err := t.box.projectPath(args.Path)
	if err != nil {
		return errResult(err.Error())
	}
	offset := max(1, args.Offset)
	limit := args.Limit
	if limit <= 0 {
		limit = defaultReadLines
	}
	if limit > maxReadLines {
		limit = maxReadLines
	}
	base := t.base(callID)
	req := execRequest{
		Command: scriptCommand(joinScript(scriptPrelude, readScriptTail),
			base+".pgid", t.box.root, target, strconv.Itoa(offset), strconv.Itoa(limit), strconv.Itoa(maxReadBytes+1)),
		Workdir:        t.box.root,
		Env:            map[string]string{"LC_ALL": "C"},
		TimeoutSeconds: controlSeconds,
	}
	out := t.runCall(ctx, callID, req, controlWait)
	if res, done := t.failed(ctx, out); done {
		return res
	}
	if out.res.ExitCode != 0 {
		return t.controlExit(out.res.ExitCode, args.Path, out.res.Stderr)
	}
	content := out.res.Stdout
	if !utf8.ValidString(content) || strings.ContainsRune(content, 0) {
		return t.controlExit(exitBinary, args.Path, "")
	}
	if content == "" {
		return okResult("")
	}
	cut := len(content) > maxReadBytes
	// A cut line is still a line: drop the trailing partial line when the byte limit cut it.
	body := content
	if cut {
		body = body[:maxReadBytes]
		if i := strings.LastIndexByte(body, '\n'); i >= 0 {
			body = body[:i+1]
		} else {
			body = ""
		}
	}
	lines := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	var b strings.Builder
	for i, line := range lines {
		fmt.Fprintf(&b, "%d\t%s\n", offset+i, line)
	}
	if cut {
		fmt.Fprintf(&b, "[... output cut at %d bytes from line %d; request an offset or a smaller limit ...]\n", maxReadBytes, offset+len(lines))
	}
	return okResult(b.String())
}

func (t *toolset) writeFile(ctx context.Context, callID string, raw json.RawMessage) agentrt.ToolResult {
	var args struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return errResult(err.Error())
	}
	target, err := t.box.projectPath(args.Path)
	if err != nil {
		return errResult(err.Error())
	}
	if err := textContent(args.Content); err != nil {
		return errResult(err.Error())
	}
	base := t.base(callID)
	tmp := path.Dir(target) + "/.aitown-write-" + safeName(callID)
	if res := t.replaceContent(ctx, callID, base, target, tmp, args.Content); res != nil {
		return *res
	}
	return okResult(fmt.Sprintf("wrote %d bytes to %s", len(args.Content), args.Path))
}

// replaceContent writes content to target through the temporary file tmp and puts it in place with one rename.
// It returns nil on success and the answer of the failed call otherwise.
func (t *toolset) replaceContent(ctx context.Context, callID, base, target, tmp, content string) *agentrt.ToolResult {
	data := []byte(content)
	parts := max(1, (len(data)+writePartBytes-1)/writePartBytes)
	for i := range parts {
		start := i * writePartBytes
		end := min(len(data), start+writePartBytes)
		first := "0"
		if i == 0 {
			first = "1"
		}
		req := execRequest{
			Command: scriptCommand(joinScript(scriptPrelude, writePartScriptTail),
				base+".pgid", t.box.root, target, tmp, base64.StdEncoding.EncodeToString(data[start:end]), first),
			Workdir:        t.box.root,
			Env:            map[string]string{"LC_ALL": "C"},
			TimeoutSeconds: controlSeconds,
		}
		out := t.runCall(ctx, callID, req, controlWait)
		if res, done := t.failed(ctx, out); done {
			return &res
		}
		if out.res.ExitCode != 0 {
			t.cleanupTemp(ctx, callID, base, target, tmp)
			res := t.controlExit(out.res.ExitCode, target, out.res.Stderr)
			return &res
		}
	}
	finish := execRequest{
		Command: scriptCommand(joinScript(scriptPrelude, finishScriptTail),
			base+".pgid", t.box.root, target, tmp),
		Workdir:        t.box.root,
		Env:            map[string]string{"LC_ALL": "C"},
		TimeoutSeconds: controlSeconds,
	}
	out := t.runCall(ctx, callID, finish, controlWait)
	if res, done := t.failed(ctx, out); done {
		return &res
	}
	if out.res.ExitCode != 0 {
		t.cleanupTemp(ctx, callID, base, target, tmp)
		res := t.controlExit(out.res.ExitCode, target, out.res.Stderr)
		return &res
	}
	return nil
}

// cleanupTemp removes a temporary file of a failed write. Best effort.
func (t *toolset) cleanupTemp(ctx context.Context, callID, base, target, tmp string) {
	req := execRequest{
		Command: scriptCommand(joinScript(scriptPrelude, cleanupScriptTail),
			base+".pgid", t.box.root, target, tmp),
		Workdir:        t.box.root,
		TimeoutSeconds: controlSeconds,
	}
	_, _ = t.box.sb.broker.exec(ctx, t.box.name, req)
}

// textContent refuses content that is not text: the file tools handle UTF-8 text only.
func textContent(content string) error {
	if strings.ContainsRune(content, 0) {
		return errors.New("the content contains a NUL byte: the file tools handle text files only; " +
			"use sandbox_run_command to write binary content")
	}
	if !utf8.ValidString(content) {
		return errors.New("the content is not valid UTF-8: the file tools handle text files only; " +
			"use sandbox_run_command to write binary content")
	}
	return nil
}

func (t *toolset) editFile(ctx context.Context, callID string, raw json.RawMessage) agentrt.ToolResult {
	var args struct {
		Path      string `json:"path"`
		OldString string `json:"old_string"`
		NewString string `json:"new_string"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return errResult(err.Error())
	}
	target, err := t.box.projectPath(args.Path)
	if err != nil {
		return errResult(err.Error())
	}
	if args.OldString == "" {
		return errResult("old_string is empty")
	}
	if err := textContent(args.NewString); err != nil {
		return errResult(err.Error())
	}
	base := t.base(callID)

	sizeOut := t.runCall(ctx, callID, execRequest{
		Command: scriptCommand(joinScript(scriptPrelude, editSizeScriptTail),
			base+".pgid", t.box.root, target),
		Workdir:        t.box.root,
		Env:            map[string]string{"LC_ALL": "C"},
		TimeoutSeconds: controlSeconds,
	}, controlWait)
	if res, done := t.failed(ctx, sizeOut); done {
		return res
	}
	if sizeOut.res.ExitCode != 0 {
		return t.controlExit(sizeOut.res.ExitCode, args.Path, sizeOut.res.Stderr)
	}
	size, err := strconv.Atoi(strings.TrimSpace(sizeOut.res.Stdout))
	if err != nil || size < 0 {
		return errResult("the sandbox returned an invalid file size for " + args.Path)
	}
	if size > maxEditFileBytes {
		return errResult(fmt.Sprintf("%s is %d bytes; sandbox_edit_file handles files up to %d MiB. "+
			"Use sandbox_run_command to edit it.", args.Path, size, maxEditFileBytes/(1024*1024)))
	}
	if size == 0 {
		return errResult(fmt.Sprintf("old_string was not found in %s", args.Path))
	}
	content, doneRes := t.readWholeFile(ctx, callID, base, target, args.Path, size)
	if doneRes != nil {
		return *doneRes
	}
	oldUTF8 := args.OldString
	if !utf8.ValidString(oldUTF8) {
		return errResult("old_string is not valid UTF-8")
	}
	count := bytes.Count(content, []byte(oldUTF8))
	switch {
	case count == 0:
		return errResult(fmt.Sprintf("old_string was not found in %s", args.Path))
	case count > 1:
		return errResult(fmt.Sprintf("old_string appears %d times in %s; it must appear exactly once, so add more "+
			"surrounding text to make it unique", count, args.Path))
	}
	replaced := bytes.Replace(content, []byte(oldUTF8), []byte(args.NewString), 1)
	tmp := path.Dir(target) + "/.aitown-edit-" + safeName(callID)
	if res := t.replaceContent(ctx, callID, base, target, tmp, string(replaced)); res != nil {
		return *res
	}
	return okResult(fmt.Sprintf("replaced 1 occurrence of %d bytes with %d bytes in %s", len(oldUTF8), len(args.NewString), args.Path))
}

// readWholeFile reads a whole text file in slices. It refuses a binary file and any read failure.
func (t *toolset) readWholeFile(ctx context.Context, callID, base, target, displayPath string, size int) ([]byte, *agentrt.ToolResult) {
	content := make([]byte, 0, size)
	for skip := 0; skip < size; skip += editSliceBytes {
		count := min(editSliceBytes, size-skip)
		out := t.runCall(ctx, callID, execRequest{
			Command: scriptCommand(joinScript(scriptPrelude, editSliceScriptTail),
				base+".pgid", t.box.root, target, strconv.Itoa(skip), strconv.Itoa(count)),
			Workdir:        t.box.root,
			Env:            map[string]string{"LC_ALL": "C"},
			TimeoutSeconds: controlSeconds,
		}, controlWait)
		if res, done := t.failed(ctx, out); done {
			return nil, &res
		}
		if out.res.ExitCode != 0 {
			res := t.controlExit(out.res.ExitCode, displayPath, out.res.Stderr)
			return nil, &res
		}
		content = append(content, out.res.Stdout...)
	}
	if len(content) != size {
		res := errResult(fmt.Sprintf("%s changed while it was read (%d of %d bytes)", displayPath, len(content), size))
		return nil, &res
	}
	if !utf8.Valid(content) || bytes.IndexByte(content, 0) >= 0 {
		res := t.controlExit(exitBinary, displayPath, "")
		return nil, &res
	}
	return content, nil
}

func (t *toolset) listDir(ctx context.Context, callID string, raw json.RawMessage) agentrt.ToolResult {
	var args struct {
		Path string `json:"path"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return errResult(err.Error())
	}
	if strings.TrimSpace(args.Path) == "" {
		args.Path = "."
	}
	target, err := t.box.projectPath(args.Path)
	if err != nil {
		return errResult(err.Error())
	}
	base := t.base(callID)
	req := execRequest{
		Command: scriptCommand(joinScript(scriptPrelude, listScriptTail),
			base+".pgid", t.box.root, target),
		Workdir:        t.box.root,
		Env:            map[string]string{"LC_ALL": "C"},
		TimeoutSeconds: controlSeconds,
	}
	out := t.runCall(ctx, callID, req, controlWait)
	if res, done := t.failed(ctx, out); done {
		return res
	}
	if out.res.ExitCode != 0 {
		return t.controlExit(out.res.ExitCode, args.Path, out.res.Stderr)
	}
	return okResult(out.res.Stdout)
}

func (t *toolset) search(ctx context.Context, callID string, raw json.RawMessage) agentrt.ToolResult {
	var args struct {
		Query     string `json:"query"`
		IsPattern bool   `json:"is_pattern"`
		Path      string `json:"path"`
		Limit     int    `json:"limit"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return errResult(err.Error())
	}
	if args.Query == "" {
		return errResult("query is empty")
	}
	if strings.TrimSpace(args.Path) == "" {
		args.Path = "."
	}
	target, err := t.box.projectPath(args.Path)
	if err != nil {
		return errResult(err.Error())
	}
	limit := args.Limit
	if limit <= 0 {
		limit = defaultSearchResults
	}
	if limit > maxSearchResults {
		limit = maxSearchResults
	}
	flags := "-F"
	if args.IsPattern {
		flags = "-E"
	}
	base := t.base(callID)
	req := execRequest{
		Command: scriptCommand(joinScript(scriptPrelude, searchScriptTail),
			base+".pgid", t.box.root, target, args.Query, flags, strconv.Itoa(limit), base+".search"),
		Workdir:        t.box.root,
		Env:            map[string]string{"LC_ALL": "C"},
		TimeoutSeconds: controlSeconds,
	}
	out := t.runCall(ctx, callID, req, controlWait)
	if res, done := t.failed(ctx, out); done {
		return res
	}
	if out.res.ExitCode != 0 {
		if out.res.ExitCode == exitUnreadable {
			return errResult(fmt.Sprintf("search failed: %s", strings.TrimSpace(out.res.Stderr)))
		}
		return t.controlExit(out.res.ExitCode, args.Path, out.res.Stderr)
	}
	matches := out.res.Stdout
	if matches == "" {
		return okResult("")
	}
	// The answer lines are "path:line:text" with the scope path relative to the project root; a search of the
	// whole project keeps the leading "./" grep prints.
	lines := strings.Split(strings.TrimSuffix(matches, "\n"), "\n")
	for i, line := range lines {
		if rest, ok := strings.CutPrefix(line, "./"); ok {
			lines[i] = rest
		}
	}
	return okResult(strings.Join(lines, "\n") + "\n")
}
