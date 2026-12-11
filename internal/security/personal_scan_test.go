package security

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A generated, gitignored file (terraform.tfvars written by `aitown configure`) may hold the operator's own domain;
// the same text in a tracked file is a leak.
func TestPersonalScanIgnoresGitignoredGeneratedFiles(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Skipf("git unavailable: %v %s", err, out)
		}
	}
	run("init", "-q")
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(".gitignore", "generated.tfvars\n")
	write("generated.tfvars", `domain = "`+leakLiterals[0]+`"`+"\n")
	write("tracked.txt", "owner "+leakLiterals[0]+"\n")
	run("add", ".gitignore", "tracked.txt")

	_, personal := scanRepoTrees(dir)
	joined := strings.Join(personal, ",")
	if strings.Contains(joined, "generated.tfvars") {
		t.Fatalf("a gitignored generated file must not be flagged: %v", personal)
	}
	if !strings.Contains(joined, "tracked.txt") {
		t.Fatalf("a tracked file with a personal identifier must be flagged: %v", personal)
	}
}
