package provision

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

const fakeCommit = "0123456789abcdef0123456789abcdef01234567"

func stubArchive(payload []byte, commit string) GitArchiver {
	return func(context.Context, string, string) ([]byte, string, error) { return payload, commit, nil }
}

func TestHostSyncStreamsArchiveToEachTarget(t *testing.T) {
	type call struct {
		cmd   string
		stdin []byte
	}
	var calls []call
	client := sshx.NewClient(config.ExampleConfig())
	client.RunCmd = func(_ context.Context, _ string, args []string, stdin io.Reader) (string, string, error) {
		b, _ := io.ReadAll(stdin)
		calls = append(calls, call{cmd: args[len(args)-1], stdin: b})
		return "", "", nil
	}
	payload := []byte("tar-bytes")
	res, err := HostSync(context.Background(), HostSyncOptions{
		Targets: []sshx.Target{sshx.TargetBright, sshx.TargetHandover},
		SSH:     client,
		Archive: stubArchive(payload, fakeCommit),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 || len(calls) != 2 {
		t.Fatalf("want 2 synced targets, got res=%+v calls=%d", res, len(calls))
	}
	for i, c := range calls {
		if !bytes.Equal(c.stdin, payload) {
			t.Errorf("call %d: stdin is not the archive", i)
		}
		for _, want := range []string{
			"tar -x --no-same-owner --no-overwrite-dir -C " + config.RemoteRepoDir + " ",
			"echo " + fakeCommit + " | sudo tee " + config.RemoteRepoDir + "/" + RevisionFile,
		} {
			if !strings.Contains(c.cmd, want) {
				t.Errorf("call %d: %q missing %q", i, c.cmd, want)
			}
		}
		if res[i].Status != "synced" || res[i].Commit != fakeCommit {
			t.Errorf("result %d: %+v", i, res[i])
		}
	}
}

func TestHostSyncDryRunAndValidation(t *testing.T) {
	res, err := HostSync(context.Background(), HostSyncOptions{
		Targets: []sshx.Target{sshx.TargetBright},
		DryRun:  true,
		Archive: stubArchive([]byte("x"), fakeCommit),
	})
	if err != nil || len(res) != 1 || res[0].Status != "planned" {
		t.Fatalf("dry run: res=%+v err=%v", res, err)
	}
	bad := []HostSyncOptions{
		{Targets: []sshx.Target{sshx.TargetBright}, Ref: "main; rm -rf /"},
		{Targets: []sshx.Target{sshx.TargetBright}, Ref: "a..b"},
		{Targets: []sshx.Target{sshx.TargetBright}, RemoteDir: "relative/dir"},
		{Targets: []sshx.Target{sshx.TargetBright}, RemoteDir: "/"},
		{Targets: []sshx.Target{sshx.TargetBright}, RemoteDir: "/opt/ait*wn"},
		{Targets: nil},
	}
	for i, o := range bad {
		o.DryRun = true
		o.Archive = stubArchive([]byte("x"), fakeCommit)
		if _, err := HostSync(context.Background(), o); err == nil {
			t.Errorf("case %d: expected rejection", i)
		}
	}
	if _, err := HostSync(context.Background(), HostSyncOptions{
		Targets: []sshx.Target{sshx.TargetBright}, DryRun: true, Archive: stubArchive([]byte("x"), "not-a-commit"),
	}); err == nil {
		t.Error("expected a non-commit id to be rejected")
	}
	failing := func(context.Context, string, string) ([]byte, string, error) { return nil, "", errors.New("boom") }
	if _, err := HostSync(context.Background(), HostSyncOptions{Targets: []sshx.Target{sshx.TargetBright}, Archive: failing}); err == nil {
		t.Error("expected archive failure to propagate")
	}
}

// The real archiver must ship committed files only: never untracked or gitignored ones such as nodes/bright/.env.
func TestDefaultGitArchiverShipsCommittedTreeOnly(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.email=t@example.com", "-c", "user.name=t", "-c", "commit.gpgsign=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write(".gitignore", "nodes/bright/.env\n")
	write("nodes/bright/compose.yaml", "services: {}\n")
	git("add", ".")
	git("commit", "-q", "-m", "init")
	write("nodes/bright/.env", "SECRET=1\n")
	write("untracked.txt", "x\n")

	tarball, commit, err := DefaultGitArchiver(context.Background(), dir, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if !commitRE.MatchString(commit) {
		t.Fatalf("commit %q", commit)
	}
	names := map[string]int64{}
	tr := tar.NewReader(bytes.NewReader(tarball))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names[h.Name] = h.Mode
	}
	if _, ok := names["nodes/bright/compose.yaml"]; !ok {
		t.Fatalf("committed file missing from archive: %v", names)
	}
	if names["nodes/bright/compose.yaml"]&0o022 != 0 {
		t.Errorf("archive file mode %o is group/world writable", names["nodes/bright/compose.yaml"])
	}
	for _, leaked := range []string{"nodes/bright/.env", "untracked.txt"} {
		if _, ok := names[leaked]; ok {
			t.Errorf("%s must never be shipped", leaked)
		}
	}
}

// Sync must not leave /opt/aitown as root:root: the admin it connects as runs `cd /opt/aitown && sudo ...` afterwards.
// A sync connected as root keeps whatever group host init or Ansible already set.
func TestHostSyncCommandKeepsAdminGroupOnRepoRoot(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not installed")
	}
	bin := t.TempDir()
	stub := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	stub("sudo", `printf '%s\n' "$*" >> "$LOG"; cat >/dev/null`)
	stub("id", `case "$1" in -u) echo "$FAKE_UID" ;; -g) echo "$FAKE_GID" ;; esac`)
	run := func(uid, gid string) string {
		t.Helper()
		logPath := filepath.Join(t.TempDir(), "sudo.log")
		cmd := exec.Command("sh", "-c", hostSyncCommand(config.RemoteRepoDir, fakeCommit))
		cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "LOG=" + logPath, "FAKE_UID=" + uid, "FAKE_GID=" + gid}
		cmd.Stdin = strings.NewReader("")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("uid %s: %v\n%s", uid, err, out)
		}
		raw, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	admin := run("1001", "1002")
	if !strings.Contains(admin, "chgrp 1002 "+config.RemoteRepoDir+"\n") || !strings.Contains(admin, "tar -x ") {
		t.Fatalf("admin sync must give its group the repository root, then extract:\n%s", admin)
	}
	if root := run("0", "0"); strings.Contains(root, "chgrp") || !strings.Contains(root, "tar -x ") {
		t.Fatalf("root sync must not reset the group:\n%s", root)
	}
}
