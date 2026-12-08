package agents

import (
	"path/filepath"
	"testing"
	"testing/fstest"
)

func TestBuildManifestAndInstallSkills(t *testing.T) {
	fsys := fstest.MapFS{
		"aitown-bootstrap/SKILL.md": {Data: []byte("---\nname: aitown-bootstrap\n---\n")},
		"aitown-hub-ops/SKILL.md":   {Data: []byte("---\nname: aitown-hub-ops\n---\n")},
	}
	m := BuildManifest(fsys)
	if len(m.Capabilities) < 10 {
		t.Fatalf("expected >= 10 capabilities, got %d", len(m.Capabilities))
	}
	if len(m.Skills) != 2 || m.Skills[0] != "aitown-bootstrap" {
		t.Fatalf("unexpected skills list: %v", m.Skills)
	}

	dest := filepath.Join(t.TempDir(), "skills")
	installed, err := InstallSkills(fsys, dest)
	if err != nil {
		t.Fatalf("InstallSkills failed: %v", err)
	}
	if len(installed) != 2 {
		t.Fatalf("expected 2 installed files, got %v", installed)
	}
}
