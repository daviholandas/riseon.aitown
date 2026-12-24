package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/daviholandas/riseon.aitown/internal/security"
)

func TestRootCommandTreeIsFlatDiscoverableAndGrouped(t *testing.T) {
	want := map[string]string{
		"configure": groupSetup, "provision": groupDeploy, "setup": groupDeploy,
		"release": groupVerify, "status": groupVerify, "preflight": groupVerify, "smoke": groupVerify, "security": groupVerify,
		"ssh": groupAccess, "tunnel": groupAccess, "kubeconfig": groupAccess,
		"factory": groupFactory, "gitops": groupFactory, "repo": groupFactory, "housekeeper": groupFactory, "skills": groupTools,
	}
	seen := map[string]bool{}
	for _, c := range rootCmd.Commands() {
		if c.Name() == "help" || c.Name() == "completion" {
			continue
		}
		seen[c.Name()] = true
		if g, ok := want[c.Name()]; !ok {
			t.Errorf("unexpected top-level command %q: add it to the grouped tree on purpose", c.Name())
		} else if c.GroupID != g {
			t.Errorf("%q is in group %q, want %q", c.Name(), c.GroupID, g)
		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("missing top-level command %q", name)
		}
	}
}

// A command nobody can find in --help is a hidden contract: Makefile, Ansible and agents would depend on it silently.
func TestNoCommandIsHiddenAndEveryCommandIsDescribed(t *testing.T) {
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		for _, s := range c.Commands() {
			if s.Hidden {
				t.Errorf("%s is hidden: every command must be listed in --help", s.CommandPath())
			}
			if strings.TrimSpace(s.Short) == "" {
				t.Errorf("%s has no short description", s.CommandPath())
			}
			walk(s)
		}
	}
	walk(rootCmd)
}

// Commands that were merged away must stay gone, so there is one canonical path per task.
func TestRemovedCommandsStayRemoved(t *testing.T) {
	for _, path := range [][]string{{"init"}, {"doctor"}, {"kctl"}, {"credentials"}, {"capabilities"}, {"config"}, {"provider"}, {"host"}, {"host-key"}, {"tailnet"}, {"secrets"},
		{"factory", "mode"}, {"factory", "status"}, {"configure", "provider", "login"}} {
		if c, _, err := rootCmd.Find(path); err == nil && c != rootCmd && c.CommandPath() == "aitown "+strings.Join(path, " ") {
			t.Errorf("%s must not exist", strings.Join(path, " "))
		}
	}
	for _, path := range [][]string{{"configure", "config", "set"}, {"configure", "provider", "sync"}, {"configure", "host-key", "trust"},
		{"configure", "tailnet", "join"}, {"configure", "secrets", "apply"}, {"configure", "secrets", "prepare"},
		{"configure", "secrets", "init"}, {"configure", "secrets", "bootstrap-forgejo"}, {"configure", "secrets", "bootstrap-housekeeper-ops"},
		{"configure", "plan"}, {"configure", "apply"}, {"configure", "resume"}, {"configure", "verify"},
		{"gitops", "publish"}, {"release", "check"}, {"release", "next"}, {"release", "drill"},
		{"provision", "init"}, {"provision", "sync"}, {"skills", "capabilities"}} {
		if c, _, err := rootCmd.Find(path); err != nil || c.CommandPath() != "aitown "+strings.Join(path, " ") {
			t.Errorf("%s is missing", strings.Join(path, " "))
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

	oldJSON := flagJSON
	flagJSON = true
	defer func() { flagJSON = oldJSON }()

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

func TestSecurityAuditProveWorkerFlagAndExclusion(t *testing.T) {
	if f := securityAuditCmd.Flags().Lookup("prove-worker"); f == nil {
		t.Fatal("expected --prove-worker flag on security audit")
	}
	if err := securityAuditCmd.Flags().Set("static", "true"); err != nil {
		t.Fatal(err)
	}
	if err := securityAuditCmd.Flags().Set("prove-worker", "true"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = securityAuditCmd.Flags().Set("static", "false")
		_ = securityAuditCmd.Flags().Set("prove-worker", "false")
	}()
	if err := securityAuditCmd.ValidateFlagGroups(); err == nil {
		t.Fatal("expected --static and --prove-worker to be mutually exclusive")
	}
}
