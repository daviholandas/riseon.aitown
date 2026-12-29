package provision

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

// The guided deploy and the backup drill run `cd /opt/aitown && sudo ...` as the non-root admin, so host init must
// leave the admin's group able to enter the repository root, and nothing else.
func TestHostInitScriptLetsAdminEnterRepoRoot(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not installed")
	}
	script, err := HostInit(context.Background(), HostInitOptions{
		Target: sshx.TargetBright, Admin: "ops", PubKey: "ssh-ed25519 AAAAC3Nza test", DryRun: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	script = strings.NewReplacer(
		"/etc/sudoers.d", root+"/etc/sudoers.d",
		"/home/", root+"/home/",
		"/opt/aitown", root+"/opt/aitown",
		"/var/lib/aitown", root+"/var/lib/aitown",
	).Replace(script)
	// Root-only commands are replaced by shell functions that record their arguments; `ops` has primary group 4242.
	stubs := `log() { printf '%s\n' "$*" >> "$LOG"; }
id() { case "$1" in -g) echo 4242 ;; esac; }
install() { log install "$@"; for a in "$@"; do case "$a" in /*) mkdir -p "$a" ;; esac; done; }
chown() { log chown "$@"; }
chmod() { log chmod "$@"; }
chgrp() { log chgrp "$@"; }
useradd() { log useradd "$@"; }
visudo() { :; }
`
	logPath := filepath.Join(root, "calls.log")
	cmd := exec.Command("bash", "-s")
	cmd.Stdin = strings.NewReader(stubs + script)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LOG=" + logPath}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("host init script failed: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	calls := strings.ReplaceAll(string(raw), root, "")
	if !strings.Contains(calls, "chgrp 4242 /opt/aitown\n") {
		t.Fatalf("the admin group cannot enter /opt/aitown:\n%s", calls)
	}
	if !strings.Contains(calls, "install -d -m 0750 /opt/aitown /var/lib/aitown\n") {
		t.Fatalf("expected both state directories at 0750:\n%s", calls)
	}
	for _, line := range strings.Split(calls, "\n") {
		if strings.Contains(line, "/var/lib/aitown") && !strings.HasPrefix(line, "install -d -m 0750 ") {
			t.Fatalf("/var/lib/aitown must stay root:root: %q", line)
		}
	}
}

// Both playbooks run the base role, which must converge the same ownership host init and sync leave behind.
func TestBaseRoleKeepsAdminGroupOnRepoRoot(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "ansible", "roles", "base", "tasks", "main.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var tasks []struct {
		Register string
		User     map[string]any `yaml:"ansible.builtin.user"`
		File     map[string]any `yaml:"ansible.builtin.file"`
	}
	if err := yaml.Unmarshal(raw, &tasks); err != nil {
		t.Fatal(err)
	}
	account := ""
	for _, task := range tasks {
		if task.User != nil && task.User["name"] == "{{ admin_user }}" {
			account = task.Register
		}
		if task.File == nil || task.File["path"] != config.RemoteRepoDir {
			continue
		}
		// The group is the admin's primary group as the user task reports it, not a group assumed to share its name.
		want := map[string]any{"path": config.RemoteRepoDir, "state": "directory", "owner": "root", "group": "{{ " + account + ".group }}", "mode": "0750"}
		if account == "" || len(task.File) != len(want) {
			t.Fatalf("unexpected repository root task (user registered as %q): %v", account, task.File)
		}
		for k, v := range want {
			if task.File[k] != v {
				t.Fatalf("repository root %s = %v, want %v", k, task.File[k], v)
			}
		}
		return
	}
	t.Fatalf("no base task manages %s", config.RemoteRepoDir)
}
