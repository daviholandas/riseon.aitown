package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/secrets"
)

func runBootstrapImport(t *testing.T, stdin string, args ...string) error {
	t.Helper()
	cmd := secretsBootstrapImportCommand()
	cmd.SetArgs(args)
	cmd.SetIn(strings.NewReader(stdin))
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	return cmd.Execute()
}

func TestBootstrapImportRejectsObsoleteAndIncompleteInvocations(t *testing.T) {
	pat := "github_pat_" + strings.Repeat("x", 40)
	if err := runBootstrapImport(t, pat, "--token-stdin", "--github-repo", "o/r"); err == nil || !strings.Contains(err.Error(), "obsolete") || strings.Contains(err.Error(), pat) {
		t.Fatalf("obsolete PAT option must fail: %v", err)
	}
	if err := runBootstrapImport(t, pat, "--token-stdin", "--private-key-stdin", "--github-app-id", "1", "--github-installation-id", "2", "--github-repo", "o/r"); err == nil || !strings.Contains(err.Error(), "obsolete") {
		t.Fatalf("PAT option must never be combined with the App flow: %v", err)
	}
	if err := runBootstrapImport(t, "", "--github-app-id", "1", "--github-installation-id", "2", "--github-repo", "o/r"); err == nil || !strings.Contains(err.Error(), "--private-key-stdin") {
		t.Fatalf("missing --private-key-stdin must fail: %v", err)
	}
	oversize := strings.Repeat("A", secrets.MaxGitHubAppKeyBytes+1)
	err := runBootstrapImport(t, oversize, "--private-key-stdin", "--github-app-id", "1", "--github-installation-id", "2", "--github-repo", "o/r")
	if err == nil || strings.Contains(err.Error(), "AAAA") {
		t.Fatalf("oversize key input must fail without echoing it: %v", err)
	}
	err = runBootstrapImport(t, strings.Repeat("-", 5)+"BEGIN RSA "+"PRIVATE KEY"+strings.Repeat("-", 5)+"\nsecretvalue\n"+strings.Repeat("-", 5)+"END RSA "+"PRIVATE KEY"+strings.Repeat("-", 5)+"\n", "--private-key-stdin", "--github-app-id", "1", "--github-installation-id", "2", "--github-repo", "o/r")
	if err == nil || strings.Contains(err.Error(), "secretvalue") {
		t.Fatalf("invalid key must fail without echoing it: %v", err)
	}
}
