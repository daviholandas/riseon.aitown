package security

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise the embedded Bash transaction without sudo, a network, nftables or
// systemd. All firewall paths and privileged tools point to this test's sandbox.
func TestLockdownBootPolicyChangesOnlyAfterConfirmation(t *testing.T) {
	dir := t.TempDir()
	script := strings.NewReplacer(
		"/etc/", dir+"/", "/run/", dir+"/",
		"export PATH=", "export PATH="+dir+":",
	).Replace(lockdownScript)
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	const current = "# (role=hub)\npublic\n"
	const candidate = "# (role=hub)\niifname != \"tailscale0\" tcp dport 22 drop comment \"aitown-ssh-tailnet\"\n"
	write("nftables.conf", current)
	write("aitown-nftables-tailnet.conf", candidate)
	write("stat", "#!/bin/sh\necho 0:644\n")
	write("tailscale", "#!/bin/sh\necho 100.64.0.10\n")
	write("systemd-run", `#!/bin/sh
set -eu
test "$3" = --on-active=120s
test "$6" = /bin/bash
test "$7" = -c
printf '%s\n' "$8" > timer
`)
	write("systemctl", `#!/bin/sh
if [ "$1" = stop ]; then rm timer; fi
`)
	write("nft", `#!/bin/sh
case "$1" in
-c) exit 0 ;;
-f) test -f timer && cp "$2" live ;;
-n) cat live ;;
*) exit 1 ;;
esac
`)
	id := strings.Repeat("b", 32)
	run := func(mode, digest string, success bool) string {
		t.Helper()
		cmd := exec.Command("bash", "-s", "--", mode, "hub", "100.64.0.10", digest, id)
		cmd.Dir = dir
		cmd.Stdin = strings.NewReader(script)
		out, err := cmd.CombinedOutput()
		if (err == nil) != success {
			t.Fatalf("%s: %v, %s", mode, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	digest := run("inspect", "", true)
	if !validLockdownHash(digest) {
		t.Fatal("missing inspected digest")
	}
	run("stage", digest, true)
	if read("live") != candidate || read("nftables.conf") != current {
		t.Fatal("staging changed the boot policy or failed to change the live policy")
	}
	// Simulate a lost workstation and fire the scheduled rollback itself.
	timer := exec.Command("bash", "timer", id)
	timer.Dir = dir
	timer.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	if out, err := timer.CombinedOutput(); err != nil {
		t.Fatalf("timer: %v, %s", err, out)
	}
	if read("live") != current {
		t.Fatal("timer did not restore prior rules")
	}
	run("commit", digest, false)
	run("stage", digest, true)
	run("commit", digest, true)
	if read("live") != candidate || read("nftables.conf") != candidate {
		t.Fatal("failed to persist after confirmation")
	}
	if _, err := os.Stat(filepath.Join(dir, "timer")); !os.IsNotExist(err) {
		t.Fatal("rollback timer was not cancelled")
	}
}
