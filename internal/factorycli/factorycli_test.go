package factorycli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInspect(t *testing.T) {
	repo := t.TempDir()
	cfgDir := filepath.Join(repo, "factory", "config")
	profDir := filepath.Join(repo, "factory", "profiles", "engineer")
	if err := os.MkdirAll(cfgDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(profDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "execution.yaml"), []byte("sandbox_mode: docker-gvisor\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	st, err := Inspect(repo)
	if err != nil {
		t.Fatalf("Inspect failed: %v", err)
	}
	if st.Execution.SandboxMode != "docker-gvisor" || len(st.Profiles) != 1 || st.Profiles[0] != "engineer" {
		t.Fatalf("unexpected FactoryStatus: %+v", st)
	}
}
