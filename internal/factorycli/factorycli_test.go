package factorycli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInspectAndSetSandboxMode(t *testing.T) {
	repo := t.TempDir()
	cfgDir := filepath.Join(repo, "factory", "config")
	profDir := filepath.Join(repo, "factory", "profiles", "engineer")
	if err := os.MkdirAll(cfgDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(profDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "execution.yaml"), []byte("sandbox_mode: risk\nfallback_sandbox_mode: docker-gvisor\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	st, err := Inspect(repo)
	if err != nil {
		t.Fatalf("Inspect failed: %v", err)
	}
	if st.Execution.SandboxMode != "risk" || len(st.Profiles) != 1 || st.Profiles[0] != "engineer" {
		t.Fatalf("unexpected FactoryStatus: %+v", st)
	}

	if _, err := SetSandboxMode(repo, "bubblewrap"); err == nil {
		t.Fatal("expected retired bubblewrap mode to be rejected")
	}
	updated, err := SetSandboxMode(repo, "k8s")
	if err != nil || updated.SandboxMode != "k8s" {
		t.Fatalf("SetSandboxMode failed: %v (%+v)", err, updated)
	}
}
