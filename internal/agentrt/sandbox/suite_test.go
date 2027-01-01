package sandbox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/fstest"
	"time"
	"unicode/utf8"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// testProfiles is a factory/profiles-shaped fs.FS: <profile>/skills/<skill>/SKILL.md.
func testProfiles() fstest.MapFS {
	skill := func(name string) *fstest.MapFile {
		return &fstest.MapFile{Data: []byte("# " + name + "\n\nInstructions of " + name + ".\n")}
	}
	return fstest.MapFS{
		"architect-lead/skills/refine-spec/SKILL.md":         skill("refine-spec"),
		"architect-lead/skills/context-engineering/SKILL.md": skill("context-engineering"),
		"engineer/skills/implement-slice/SKILL.md":           skill("implement-slice"),
		"engineer/skills/debug-root-cause/SKILL.md":          skill("debug-root-cause"),
		"reviewer/skills/security-review/SKILL.md":           skill("security-review"),
		"reviewer/skills/context-engineering/SKILL.md":       skill("context-engineering"),
		"engineer/SOUL.md":                                   {Data: []byte("not a skill\n")},
	}
}

// toolFixture provides a sandbox to the shared tool tests: the fake broker with host processes by default, or a
// real container of the sandbox-base image in the optional test.
type toolFixture interface {
	newBox(t *testing.T, role agentrt.Role) *box
	// workspace is the host path of the project directory of the sandbox.
	workspace(b *box) string
	// alive reports whether a process started by a command of the sandbox is still running.
	alive(b *box, pid int) bool
}

type fakeFixture struct {
	f *fakeBroker
	n atomic.Int64
}

func (x *fakeFixture) newBox(t *testing.T, role agentrt.Role) *box {
	t.Helper()
	runID := fmt.Sprintf("t-%d", x.n.Add(1))
	sandboxes, err := x.f.sandboxes().Open(context.Background(), agentrt.SandboxRequest{
		RunID: runID, Role: role, TTLSeconds: 600,
	})
	if err != nil {
		t.Fatalf("open sandbox: %v", err)
	}
	b := sandboxes.(*box)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := b.Close(ctx); err != nil {
			t.Errorf("close sandbox: %v", err)
		}
	})
	return b
}

func (x *fakeFixture) workspace(b *box) string    { return x.f.wsDir(b.taskID) }
func (x *fakeFixture) alive(b *box, pid int) bool { return syscall.Kill(pid, 0) == nil }

func call(t *testing.T, b *box, name string, args string) agentrt.ToolResult {
	t.Helper()
	return b.Tools().Call(context.Background(), fmt.Sprintf("call-%s-%d", name, callSeq.Add(1)), name, []byte(args))
}

var callSeq atomic.Int64

func mustOK(t *testing.T, res agentrt.ToolResult, what string) string {
	t.Helper()
	if res.IsError {
		t.Fatalf("%s answered an error: %s", what, res.Text)
	}
	return res.Text
}

func mustErr(t *testing.T, res agentrt.ToolResult, what string) string {
	t.Helper()
	if !res.IsError {
		t.Fatalf("%s was expected to fail, answered: %s", what, res.Text)
	}
	return res.Text
}

func writeFile(t *testing.T, b *box, path, content string) {
	t.Helper()
	res := call(t, b, "sandbox_write_file", fmt.Sprintf(`{"path":%q,"content":%q}`, path, content))
	mustOK(t, res, "sandbox_write_file "+path)
}

func readFile(t *testing.T, b *box, path string) string {
	t.Helper()
	return mustOK(t, call(t, b, "sandbox_read_file", fmt.Sprintf(`{"path":%q}`, path)), "sandbox_read_file "+path)
}

// numberedLines strips the "N\t" line numbers of sandbox_read_file from an answer, checking that they start at
// offset and count up by one.
func numberedLines(t *testing.T, answer string, offset int) string {
	t.Helper()
	var lines []string
	for i, line := range strings.Split(strings.TrimSuffix(answer, "\n"), "\n") {
		want := fmt.Sprintf("%d\t", offset+i)
		if answer == "" {
			break
		}
		if !strings.HasPrefix(line, want) {
			t.Fatalf("line %d of the read answer does not start with %q: %q", i, want, line)
		}
		lines = append(lines, strings.TrimPrefix(line, want))
	}
	return strings.Join(lines, "\n")
}

// runToolSuite holds every test of the sandbox tools. It runs against the fake broker (host processes) by default
// and, with AITOWN_SANDBOX_REAL_TEST=1, against real containers of the sandbox-base image.
func runToolSuite(t *testing.T, fx toolFixture) {
	t.Run("ReadFileLinesOffsetAndLimit", func(t *testing.T) {
		b := fx.newBox(t, agentrt.Engineer)
		writeFile(t, b, "notes.txt", "one\ntwo\nthree\nfour\nfive\n")
		answer := readFile(t, b, "notes.txt")
		if got := numberedLines(t, answer, 1); got != "one\ntwo\nthree\nfour\nfive" {
			t.Fatalf("read content = %q", got)
		}
		answer = mustOK(t, call(t, b, "sandbox_read_file", `{"path":"notes.txt","offset":2,"limit":2}`), "offset read")
		if got := numberedLines(t, answer, 2); got != "two\nthree" {
			t.Fatalf("offset read = %q", got)
		}
		answer = mustOK(t, call(t, b, "sandbox_read_file", `{"path":"notes.txt","offset":10,"limit":5}`), "read past end")
		if answer != "" {
			t.Fatalf("read past the end answered %q", answer)
		}
	})

	t.Run("ReadFileNoFinalNewline", func(t *testing.T) {
		b := fx.newBox(t, agentrt.Engineer)
		writeFile(t, b, "nonl.txt", "first\nsecond")
		answer := readFile(t, b, "nonl.txt")
		if got := numberedLines(t, answer, 1); got != "first\nsecond" {
			t.Fatalf("content without a final newline = %q", got)
		}
	})

	t.Run("ReadFileEmpty", func(t *testing.T) {
		b := fx.newBox(t, agentrt.Engineer)
		writeFile(t, b, "empty.txt", "")
		if answer := readFile(t, b, "empty.txt"); answer != "" {
			t.Fatalf("empty file answered %q", answer)
		}
	})

	t.Run("ReadFileBinaryRefused", func(t *testing.T) {
		b := fx.newBox(t, agentrt.Engineer)
		mustOK(t, call(t, b, "sandbox_run_command", `{"command":"printf 'a\\000b' > bin.dat"}`), "create binary")
		text := mustErr(t, call(t, b, "sandbox_read_file", `{"path":"bin.dat"}`), "binary read")
		if !strings.Contains(text, "binary") {
			t.Fatalf("binary refusal = %q", text)
		}
		mustOK(t, call(t, b, "sandbox_run_command", `{"command":"printf 'a\\377b' > bad.dat"}`), "create invalid utf8")
		text = mustErr(t, call(t, b, "sandbox_read_file", `{"path":"bad.dat"}`), "invalid utf-8 read")
		if !strings.Contains(text, "binary") {
			t.Fatalf("invalid utf-8 refusal = %q", text)
		}
	})

	t.Run("ReadFileMissingAndLongLine", func(t *testing.T) {
		b := fx.newBox(t, agentrt.Engineer)
		mustErr(t, call(t, b, "sandbox_read_file", `{"path":"nope.txt"}`), "missing read")
		// One line larger than the byte bound: the answer is cut with a note and stays valid UTF-8.
		mustOK(t, call(t, b, "sandbox_run_command", `{"command":"head -c 400000 /dev/zero | tr '\\0' 'x' > long.txt"}`), "create long line")
		answer := mustOK(t, call(t, b, "sandbox_read_file", `{"path":"long.txt"}`), "long line read")
		if !strings.Contains(answer, "cut") {
			t.Fatalf("long line answer has no cut note (%.80q...)", answer)
		}
	})

	t.Run("WriteFileNamesAndContent", func(t *testing.T) {
		b := fx.newBox(t, agentrt.Engineer)
		// Nested new directory, spaces, quotes and a newline in the name, and no final newline in the content.
		name := "dir with space/q'u\"ote\nline.txt"
		writeFile(t, b, name, "no final newline")
		got := numberedLines(t, readFile(t, b, name), 1)
		if got != "no final newline" {
			t.Fatalf("content with a hard name = %q", got)
		}
		// Overwriting keeps the mode of the file.
		mustOK(t, call(t, b, "sandbox_run_command", `{"command":"printf '#!/bin/sh\\necho old\\n' > tool.sh && chmod 755 tool.sh"}`), "create script")
		writeFile(t, b, "tool.sh", "#!/bin/sh\necho new\n")
		mode := mustOK(t, call(t, b, "sandbox_run_command", `{"command":"stat -c %a tool.sh"}`), "stat mode")
		if !strings.Contains(mode, "\n755\n") {
			t.Fatalf("write changed the mode: %q", mode)
		}
		// Binary content is refused.
		text := mustErr(t, call(t, b, "sandbox_write_file", `{"path":"x.bin","content":"a\u0000b"}`), "binary write")
		if !strings.Contains(text, "NUL") {
			t.Fatalf("binary write refusal = %q", text)
		}
	})

	t.Run("WriteFileLargeInParts", func(t *testing.T) {
		b := fx.newBox(t, agentrt.Engineer)
		var content strings.Builder
		line := strings.Repeat("0123456789", 10) + "\n"
		for i := 0; i < 5000; i++ {
			content.WriteString(fmt.Sprintf("%05d %s", i, line))
		}
		writeFile(t, b, "large.txt", content.String())
		answer := mustOK(t, call(t, b, "sandbox_run_command", `{"command":"wc -c < large.txt"}`), "size of large file")
		if !strings.Contains(answer, fmt.Sprintf("\n%d\n", content.Len())) {
			t.Fatalf("size of the large file = %q, want %d", answer, content.Len())
		}
		answer = mustOK(t, call(t, b, "sandbox_read_file", `{"path":"large.txt","offset":1,"limit":3}`), "read large head")
		if !strings.Contains(answer, "00000 ") || !strings.Contains(answer, "00002 ") {
			t.Fatalf("head of the large file = %.200q", answer)
		}
		tailLine := "04999 " + strings.Repeat("0123456789", 10)
		answer = mustOK(t, call(t, b, "sandbox_edit_file", fmt.Sprintf(`{"path":"large.txt","old_string":%q,"new_string":"EDITED"}`, tailLine)), "edit large tail")
		if !strings.Contains(answer, "replaced 1 occurrence") {
			t.Fatalf("edit answer = %q", answer)
		}
		answer = mustOK(t, call(t, b, "sandbox_read_file", `{"path":"large.txt","offset":5000,"limit":1}`), "read large tail")
		if !strings.HasPrefix(answer, "5000\tEDITED") {
			t.Fatalf("edited tail = %.80q", answer)
		}
	})

	t.Run("EditFileExactUnique", func(t *testing.T) {
		b := fx.newBox(t, agentrt.Engineer)
		writeFile(t, b, "src/app.go", "package main\n\nfunc main() {\n\tprintln(\"hi\")\n}\n")
		answer := mustOK(t, call(t, b, "sandbox_edit_file", `{"path":"src/app.go","old_string":"println(\"hi\")","new_string":"println(\"bye\")"}`), "edit unique")
		if !strings.Contains(answer, "replaced 1 occurrence") {
			t.Fatalf("edit answer = %q", answer)
		}
		got := numberedLines(t, readFile(t, b, "src/app.go"), 1)
		if got != "package main\n\nfunc main() {\n\tprintln(\"bye\")\n}" {
			t.Fatalf("edited content = %q", got)
		}
		// Not found.
		text := mustErr(t, call(t, b, "sandbox_edit_file", `{"path":"src/app.go","old_string":"println(\"gone\")","new_string":"x"}`), "edit missing")
		if !strings.Contains(text, "was not found") {
			t.Fatalf("missing edit answer = %q", text)
		}
		// Not unique.
		writeFile(t, b, "dup.txt", "same\nsame\n")
		text = mustErr(t, call(t, b, "sandbox_edit_file", `{"path":"dup.txt","old_string":"same","new_string":"other"}`), "edit duplicate")
		if !strings.Contains(text, "appears 2 times") {
			t.Fatalf("duplicate edit answer = %q", text)
		}
		// Multi-line replacement without a final newline.
		writeFile(t, b, "multi.txt", "a\nb\nc")
		mustOK(t, call(t, b, "sandbox_edit_file", `{"path":"multi.txt","old_string":"a\nb","new_string":"A\nB\nX"}`), "edit multiline")
		got = numberedLines(t, readFile(t, b, "multi.txt"), 1)
		if got != "A\nB\nX\nc" {
			t.Fatalf("multiline edit = %q", got)
		}
		// Deleting text.
		mustOK(t, call(t, b, "sandbox_edit_file", `{"path":"multi.txt","old_string":"\nX","new_string":""}`), "edit delete")
		got = numberedLines(t, readFile(t, b, "multi.txt"), 1)
		if got != "A\nB\nc" {
			t.Fatalf("delete edit = %q", got)
		}
		// Empty old_string is refused.
		mustErr(t, call(t, b, "sandbox_edit_file", `{"path":"multi.txt","old_string":"","new_string":"x"}`), "empty old_string")
		// Binary target is refused.
		mustOK(t, call(t, b, "sandbox_run_command", `{"command":"printf 'x\\000y' > bin.dat"}`), "create binary")
		text = mustErr(t, call(t, b, "sandbox_edit_file", `{"path":"bin.dat","old_string":"x","new_string":"z"}`), "edit binary")
		if !strings.Contains(text, "binary") {
			t.Fatalf("binary edit answer = %q", text)
		}
		// The mode is kept.
		mustOK(t, call(t, b, "sandbox_run_command", `{"command":"printf '#!/bin/sh\\necho 1\\n' > run.sh && chmod 755 run.sh"}`), "create script")
		mustOK(t, call(t, b, "sandbox_edit_file", `{"path":"run.sh","old_string":"echo 1","new_string":"echo 2"}`), "edit script")
		mode := mustOK(t, call(t, b, "sandbox_run_command", `{"command":"stat -c %a run.sh"}`), "stat mode")
		if !strings.Contains(mode, "755") {
			t.Fatalf("edit changed the mode: %q", mode)
		}
		mustOK(t, call(t, b, "sandbox_run_command", `{"command":"[ \"$(./run.sh)\" = 2 ]"}`), "edited script runs")
	})

	t.Run("ListDir", func(t *testing.T) {
		b := fx.newBox(t, agentrt.Engineer)
		writeFile(t, b, "plain.txt", "x")
		writeFile(t, b, "a b/c.txt", "y")
		answer := mustOK(t, call(t, b, "sandbox_list_dir", `{"path":"."}`), "list root")
		if !strings.Contains(answer, "plain.txt") || !strings.Contains(answer, "'a b'") {
			t.Fatalf("listing = %q", answer)
		}
		answer = mustOK(t, call(t, b, "sandbox_list_dir", `{"path":"a b"}`), "list dir with space")
		if !strings.Contains(answer, "c.txt") {
			t.Fatalf("listing with space = %q", answer)
		}
		answer = mustOK(t, call(t, b, "sandbox_list_dir", `{"path":"plain.txt"}`), "list a file")
		if !strings.Contains(answer, "plain.txt") {
			t.Fatalf("listing of a file = %q", answer)
		}
		mustErr(t, call(t, b, "sandbox_list_dir", `{"path":"missing"}`), "list missing")
	})

	t.Run("SearchTextPatternAndScope", func(t *testing.T) {
		b := fx.newBox(t, agentrt.Engineer)
		writeFile(t, b, "src/main.go", "line one\nfunc handle() {}\n")
		writeFile(t, b, "src/other.txt", "handle() call\n")
		writeFile(t, b, "docs/readme.md", "nothing here\n")
		answer := mustOK(t, call(t, b, "sandbox_search", `{"query":"handle()"}`), "search text")
		if !strings.Contains(answer, "src/main.go:2:func handle() {}") || !strings.Contains(answer, "src/other.txt:1:handle() call") {
			t.Fatalf("text search = %q", answer)
		}
		answer = mustOK(t, call(t, b, "sandbox_search", `{"query":"func .*\\{\\}","is_pattern":true,"path":"src","limit":1}`), "search pattern scoped")
		if strings.Count(answer, "\n")-1 > 1 || !strings.Contains(answer, "src/main.go:2:") {
			t.Fatalf("pattern search = %q", answer)
		}
		if strings.Contains(answer, "other") {
			t.Fatalf("pattern search left its path: %q", answer)
		}
		// No match is an empty answer, not an error.
		if answer := mustOK(t, call(t, b, "sandbox_search", `{"query":"absent-zzz"}`), "search absent"); answer != "" {
			t.Fatalf("search absent = %q", answer)
		}
		// An invalid pattern is a clear error.
		text := mustErr(t, call(t, b, "sandbox_search", `{"query":"func (","is_pattern":true}`), "search bad pattern")
		if !strings.Contains(text, "search failed") {
			t.Fatalf("bad pattern answer = %q", text)
		}
		// A binary file is skipped.
		mustOK(t, call(t, b, "sandbox_run_command", `{"command":"printf 'findme\\000findme' > blob.bin"}`), "create binary")
		answer = mustOK(t, call(t, b, "sandbox_search", `{"query":"findme"}`), "search binary")
		if answer != "" {
			t.Fatalf("search read a binary file: %q", answer)
		}
		mustErr(t, call(t, b, "sandbox_search", `{"query":"x","path":"missing"}`), "search missing path")
		answer = mustOK(t, call(t, b, "sandbox_search", `{"query":"handle","path":"src/main.go"}`), "search one file")
		if !strings.Contains(answer, "src/main.go:2:") {
			t.Fatalf("search of one file = %q", answer)
		}
		mustErr(t, call(t, b, "sandbox_search", `{"query":""}`), "search empty query")
	})

	t.Run("PathsStayInsideProject", func(t *testing.T) {
		b := fx.newBox(t, agentrt.Engineer)
		writeFile(t, b, "ok.txt", "fine\n")
		// An absolute path inside the project works.
		answer := mustOK(t, call(t, b, "sandbox_read_file", fmt.Sprintf(`{"path":%q}`, b.root+"/ok.txt")), "absolute inside")
		if !strings.Contains(answer, "fine") {
			t.Fatalf("absolute inside = %q", answer)
		}
		// ".." is refused everywhere.
		for _, path := range []string{"../outside", "a/../../outside", "/etc/passwd", b.root + "/../x"} {
			text := mustErr(t, call(t, b, "sandbox_read_file", fmt.Sprintf(`{"path":%q}`, path)), "read "+path)
			if !strings.Contains(text, "outside the project") && !strings.Contains(text, "contains") {
				t.Fatalf("path refusal for %q = %q", path, text)
			}
		}
		mustErr(t, call(t, b, "sandbox_write_file", `{"path":"../escape.txt","content":"x"}`), "write escape")
		mustErr(t, call(t, b, "sandbox_run_command", `{"command":"pwd","workdir":"../.."}`), "workdir escape")
		// A symlink that leaves the project is refused by the sandbox check.
		mustOK(t, call(t, b, "sandbox_run_command", `{"command":"ln -s /etc/passwd leak && ln -s ok.txt inner"}`), "create symlinks")
		text := mustErr(t, call(t, b, "sandbox_read_file", `{"path":"leak"}`), "symlink escape read")
		if !strings.Contains(text, "outside the project") {
			t.Fatalf("symlink escape answer = %q", text)
		}
		mustErr(t, call(t, b, "sandbox_write_file", `{"path":"leak","content":"overwrite"}`), "symlink escape write")
		mustErr(t, call(t, b, "sandbox_list_dir", `{"path":"leak/.."}`), "symlink escape list")
		// A symlink that stays inside the project is fine.
		answer = mustOK(t, call(t, b, "sandbox_read_file", `{"path":"inner"}`), "inner symlink")
		if !strings.Contains(answer, "fine") {
			t.Fatalf("inner symlink read = %q", answer)
		}
	})

	t.Run("RunCommandExitCodeStreamsAndWorkdir", func(t *testing.T) {
		b := fx.newBox(t, agentrt.Engineer)
		writeFile(t, b, "sub/keep.txt", "here\n")
		answer := mustErr(t, call(t, b, "sandbox_run_command", `{"command":"echo out-line; echo err-line >&2; exit 3","workdir":"sub"}`), "run fail")
		if !strings.Contains(answer, "exit code: 3") || !strings.Contains(answer, "out-line") || !strings.Contains(answer, "err-line") {
			t.Fatalf("run answer = %q", answer)
		}
		answer = mustOK(t, call(t, b, "sandbox_run_command", `{"command":"cat keep.txt","workdir":"sub"}`), "run workdir")
		if !strings.Contains(answer, "here") {
			t.Fatalf("workdir answer = %q", answer)
		}
		// A missing workdir is a clear error.
		text := mustErr(t, call(t, b, "sandbox_run_command", `{"command":"pwd","workdir":"no/such/dir"}`), "run missing workdir")
		if !strings.Contains(text, "no such working directory") {
			t.Fatalf("missing workdir answer = %q", text)
		}
		mustErr(t, call(t, b, "sandbox_run_command", `{"command":""}`), "run empty command")
		// The command sees its own exit path: `exit` inside does not lose the answer.
		answer = mustErr(t, call(t, b, "sandbox_run_command", `{"command":"echo before-exit; exit 7"}`), "run exit")
		if !strings.Contains(answer, "exit code: 7") || !strings.Contains(answer, "before-exit") {
			t.Fatalf("exit answer = %q", answer)
		}
	})

	t.Run("RunCommandBoundsAndUTF8", func(t *testing.T) {
		b := fx.newBox(t, agentrt.Engineer)
		mustOK(t, call(t, b, "sandbox_run_command", `{"command":"head -c 2000000 /dev/zero | tr '\\0' 'a' > big.txt"}`), "create big output source")
		answer := mustOK(t, call(t, b, "sandbox_run_command", `{"command":"cat big.txt"}`), "run big output")
		if !strings.Contains(answer, "bytes omitted in the middle") || len(answer) > maxAnswerBytes+512 {
			t.Fatalf("big output answer is not bounded with a note: len=%d", len(answer))
		}
		if !strings.HasPrefix(answer, "exit code: 0\n--- stdout ---\naaaa") {
			t.Fatalf("big output lost its head: %.80q", answer)
		}
		// Invalid UTF-8 in the output still gives a valid UTF-8 answer.
		answer = mustOK(t, call(t, b, "sandbox_run_command", `{"command":"printf 'ok\\377\\376end'"}`), "run invalid utf8")
		if !strings.Contains(answer, "ok") || !strings.Contains(answer, "end") {
			t.Fatalf("invalid utf-8 output = %q", answer)
		}
		if !isValidUTF8(answer) {
			t.Fatalf("answer is not valid UTF-8: %q", answer)
		}
	})

	t.Run("RunCommandTimeout", func(t *testing.T) {
		b := fx.newBox(t, agentrt.Engineer)
		answer := call(t, b, "sandbox_run_command", `{"command":"echo before-timeout; sleep 30","timeout_seconds":1}`)
		if !answer.IsError {
			t.Fatalf("timed out command is not an error: %q", answer.Text)
		}
		if !strings.Contains(answer.Text, "timed out after 1 seconds") {
			t.Fatalf("timeout answer = %q", answer.Text)
		}
		if !strings.Contains(answer.Text, "before-timeout") {
			t.Fatalf("timeout answer lost the partial output: %q", answer.Text)
		}
	})

	t.Run("RunCommandCancelKillsGroup", func(t *testing.T) {
		// A child that ignores TERM and the command itself: Cancel must leave nothing running.
		b := fx.newBox(t, agentrt.Engineer)
		const callID = "cancel-child"
		done := make(chan agentrt.ToolResult, 1)
		go func() {
			done <- b.Tools().Call(context.Background(), callID, "sandbox_run_command",
				[]byte(`{"command":"sh -c 'trap \"\" TERM; sleep 40' & echo $! > child.pid; sleep 40 & echo $! > child2.pid; wait"}`))
		}()
		pid := waitPID(t, fx, b, "child.pid")
		pid2 := waitPID(t, fx, b, "child2.pid")
		b.Tools().Cancel(callID)
		res := <-done
		if !res.IsError || !strings.Contains(res.Text, "cancelled") {
			t.Fatalf("cancelled answer = %q", res.Text)
		}
		waitDead(t, fx, b, pid)
		waitDead(t, fx, b, pid2)
	})

	t.Run("RunCommandContextCancelKillsGroup", func(t *testing.T) {
		b := fx.newBox(t, agentrt.Engineer)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan agentrt.ToolResult, 1)
		go func() {
			done <- b.Tools().Call(ctx, "ctx-cancel", "sandbox_run_command",
				[]byte(`{"command":"sleep 40 & echo $! > ctxchild.pid; wait"}`))
		}()
		pid := waitPID(t, fx, b, "ctxchild.pid")
		cancel()
		res := <-done
		if !strings.Contains(res.Text, "cancelled") || !res.IsError {
			t.Fatalf("context-cancel answer = %q", res.Text)
		}
		waitDead(t, fx, b, pid)
	})

	t.Run("CancelAllKillsEveryCall", func(t *testing.T) {
		b := fx.newBox(t, agentrt.Engineer)
		done1 := make(chan agentrt.ToolResult, 1)
		done2 := make(chan agentrt.ToolResult, 1)
		go func() {
			done1 <- b.Tools().Call(context.Background(), "all-1", "sandbox_run_command",
				[]byte(`{"command":"sleep 40 & echo $! > all1.pid; wait"}`))
		}()
		go func() {
			done2 <- b.Tools().Call(context.Background(), "all-2", "sandbox_run_command",
				[]byte(`{"command":"sleep 40 & echo $! > all2.pid; wait"}`))
		}()
		pid1 := waitPID(t, fx, b, "all1.pid")
		pid2 := waitPID(t, fx, b, "all2.pid")
		b.Tools().CancelAll()
		<-done1
		<-done2
		waitDead(t, fx, b, pid1)
		waitDead(t, fx, b, pid2)
	})

	t.Run("ReadSkillPerRole", func(t *testing.T) {
		engineer := fx.newBox(t, agentrt.Engineer)
		text := mustOK(t, call(t, engineer, "read_skill", `{"name":"implement-slice"}`), "engineer skill")
		if !strings.Contains(text, "Instructions of implement-slice") {
			t.Fatalf("engineer skill content = %q", text)
		}
		text = mustErr(t, call(t, engineer, "read_skill", `{"name":"security-review"}`), "reviewer skill as engineer")
		if !strings.Contains(text, "implement-slice") {
			t.Fatalf("unknown skill answer does not list the role's skills: %q", text)
		}
		mustErr(t, call(t, engineer, "read_skill", `{"name":"../SOUL.md"}`), "skill traversal")
		reviewer := fx.newBox(t, agentrt.Reviewer)
		mustOK(t, call(t, reviewer, "read_skill", `{"name":"security-review"}`), "reviewer skill")
		lead := fx.newBox(t, agentrt.Lead)
		text = mustOK(t, call(t, lead, "read_skill", `{"name":"refine-spec"}`), "lead skill")
		if !strings.Contains(text, "Instructions of refine-spec") {
			t.Fatalf("lead skill content = %q", text)
		}
		housekeeper := fx.newBox(t, agentrt.Housekeeper)
		text = mustErr(t, call(t, housekeeper, "read_skill", `{"name":"implement-slice"}`), "housekeeper skill")
		if !strings.Contains(text, "no skills") {
			t.Fatalf("housekeeper skill refusal = %q", text)
		}
	})

	t.Run("ToolListFollowsRole", func(t *testing.T) {
		engineer := fx.newBox(t, agentrt.Engineer)
		names := toolNames(engineer)
		for _, want := range []string{"sandbox_read_file", "sandbox_write_file", "sandbox_edit_file", "sandbox_list_dir", "sandbox_search", "sandbox_run_command", "read_skill"} {
			if !contains(names, want) {
				t.Fatalf("engineer tools %v lack %s", names, want)
			}
		}
		reviewer := fx.newBox(t, agentrt.Reviewer)
		names = toolNames(reviewer)
		if contains(names, "sandbox_write_file") || contains(names, "sandbox_edit_file") {
			t.Fatalf("reviewer tools %v have a write tool", names)
		}
		// A read-only role cannot call a write tool by name either.
		mustErr(t, call(t, reviewer, "sandbox_write_file", `{"path":"x.txt","content":"y"}`), "reviewer write call")
		// The project mount of a read-only role refuses writes, while commands still run.
		answer := call(t, reviewer, "sandbox_run_command", `{"command":"touch newfile.txt"}`)
		if !answer.IsError {
			t.Fatalf("a write to the read-only project succeeded: %q", answer.Text)
		}
		text := mustOK(t, call(t, reviewer, "sandbox_run_command", `{"command":"echo still-works"}`), "reviewer command")
		if !strings.Contains(text, "still-works") {
			t.Fatalf("reviewer command answer = %q", text)
		}
	})

	t.Run("ValidateAnswersAreBoundedUTF8", func(t *testing.T) {
		b := fx.newBox(t, agentrt.Engineer)
		for _, res := range []agentrt.ToolResult{
			call(t, b, "sandbox_list_dir", `{"path":"."}`),
			call(t, b, "sandbox_run_command", `{"command":"printf '\377' | od -c > /dev/null; printf 'x'"}`),
			call(t, b, "read_skill", `{"name":"implement-slice"}`),
		} {
			if !isValidUTF8(res.Text) {
				t.Fatalf("answer is not valid UTF-8: %q", res.Text)
			}
		}
	})
}

func isValidUTF8(s string) bool { return utf8.ValidString(s) }

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func toolNames(b *box) []string {
	var names []string
	for _, tool := range b.Tools().List() {
		names = append(names, tool.Name)
	}
	return names
}

// waitPID waits until the command wrote its pid file and returns the pid.
func waitPID(t *testing.T, fx toolFixture, b *box, name string) int {
	t.Helper()
	path := filepath.Join(fx.workspace(b), name)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil {
			var pid int
			if _, err := fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &pid); err == nil && pid > 0 {
				return pid
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("pid file %s did not appear", name)
	return 0
}

// waitDead waits until a process of the sandbox is gone.
func waitDead(t *testing.T, fx toolFixture, b *box, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !fx.alive(b, pid) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("process %d is still running after its call was stopped", pid)
}
