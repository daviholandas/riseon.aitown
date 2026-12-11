package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/security"
)

func TestRootCommandContainsCoreSubcommandsAndSecurityStatic(t *testing.T) {
	expected := []string{"init", "capabilities", "preflight", "setup", "provision", "secrets", "security", "doctor", "smoke", "status", "tunnel", "factory", "repo", "skills", "config", "provider"}
	names := map[string]bool{}
	for _, c := range rootCmd.Commands() {
		names[c.Name()] = true
	}
	for _, want := range expected {
		if !names[want] {
			t.Fatalf("missing subcommand %q in rootCmd", want)
		}
	}
}

func TestCapabilitiesCommandJSONOutput(t *testing.T) {
	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() { os.Stdout = oldStdout }()

	flagJSON = true
	defer func() { flagJSON = false }()

	if err := capabilitiesCmd.RunE(capabilitiesCmd, nil); err != nil {
		t.Fatalf("capabilitiesCmd failed: %v", err)
	}
	_ = w.Close()

	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	var decoded map[string]any
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatalf("invalid capabilities JSON output %q: %v", buf.String(), err)
	}
	if decoded["architecture"] != "dual-vps-hub-spoke" {
		t.Fatalf("unexpected architecture: %v", decoded["architecture"])
	}
}

func TestStaticAuditCLIHelper(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	repoRoot := filepath.Clean(filepath.Join(wd, "..", ".."))
	rep := security.AuditStatic(repoRoot)
	if !strings.EqualFold(rep.Status, "success") {
		t.Fatalf("expected repo static audit success, got %+v", rep)
	}
}
