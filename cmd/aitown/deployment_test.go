package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"github.com/daviholandas/riseon.aitown/internal/setup"
)

func setupCmdSecretsRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	srcDir := filepath.Join("..", "..", "secrets", "examples")
	dstDir := filepath.Join(repo, "secrets", "examples")
	if err := os.MkdirAll(dstDir, 0o750); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(srcDir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dstDir, entry.Name()), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return repo
}

func withCLIFlags(t *testing.T, repo string, asJSON bool) {
	t.Helper()
	oldRepo, oldJSON, oldCfg := flagRepoDir, flagJSON, flagConfig
	t.Cleanup(func() {
		flagRepoDir, flagJSON, flagConfig = oldRepo, oldJSON, oldCfg
	})
	flagRepoDir, flagJSON = repo, asJSON
}

func TestSecretsPreparePreviewJSON(t *testing.T) {
	repo := setupCmdSecretsRepo(t)
	withCLIFlags(t, repo, true)

	cmd := secretsPrepareCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := cmd.ParseFlags([]string{"--bootstrap"}); err != nil {
		t.Fatal(err)
	}
	if err := cmd.RunE(cmd, nil); err != nil {
		t.Fatalf("prepare preview failed: %v", err)
	}
	var items []secrets.Preparation
	if err := json.Unmarshal(out.Bytes(), &items); err != nil {
		t.Fatalf("invalid preview JSON %q: %v", out.String(), err)
	}
	if len(items) != 11 {
		t.Fatalf("expected 11 bootstrap items, got %d", len(items))
	}
	for _, item := range items {
		if item.Profile == "hub-core" {
			t.Fatal("hub-core must not appear in prepare preview")
		}
	}
}

func TestSecretsPrepareStdinRejectsBadJSONWithoutLeakingSecrets(t *testing.T) {
	repo := setupCmdSecretsRepo(t)
	withCLIFlags(t, repo, true)

	cases := []struct {
		name  string
		input string
		guard string
	}{
		{
			name:  "malformed json",
			input: `{"spoke-cloudflare":{"api-token":"SECRET_CANARY_MALFORMED"`,
			guard: "SECRET_CANARY_MALFORMED",
		},
		{
			name:  "trailing token",
			input: `{"spoke-cloudflare":{"api-token":"SECRET_CANARY_TRAILING"}} {"extra":true}`,
			guard: "SECRET_CANARY_TRAILING",
		},
		{
			name:  "null payload",
			input: `null`,
			guard: "null",
		},
		{
			name:  "oversized payload",
			input: `{"a":"` + strings.Repeat("SECRET_CANARY_BIG_", 70000) + `"}`,
			guard: "SECRET_CANARY_BIG",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := secretsPrepareCommand()
			cmd.SetIn(strings.NewReader(tc.input))
			var out bytes.Buffer
			cmd.SetOut(&out)
			if err := cmd.ParseFlags([]string{"--stdin", "--bootstrap", "--age=age1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq"}); err != nil {
				t.Fatal(err)
			}
			err := cmd.RunE(cmd, nil)
			if err == nil {
				t.Fatalf("%s: expected error", tc.name)
			}
			if tc.guard != "null" && strings.Contains(err.Error(), tc.guard) {
				t.Fatalf("%s: error leaked input sentinel: %v", tc.name, err)
			}
		})
	}
}

func TestSecretsPrepareStdinRealSops(t *testing.T) {
	if _, err := exec.LookPath("sops"); err != nil {
		t.Skip("sops unavailable")
	}
	if _, err := exec.LookPath("age-keygen"); err != nil {
		t.Skip("age-keygen unavailable")
	}
	keyFile := filepath.Join(t.TempDir(), "keys.txt")
	if out, err := exec.Command("age-keygen", "-o", keyFile).CombinedOutput(); err != nil {
		t.Fatalf("age-keygen failed: %v (%s)", err, string(out))
	}
	t.Setenv("SOPS_AGE_KEY_FILE", keyFile)

	repo := setupCmdSecretsRepo(t)
	withCLIFlags(t, repo, true)

	payload := `{
		"hub-credential-gateway": {"OPENAI_API_KEY": "sk-cmd-test"},
		"spoke-cloudflare": {"api-token": "cf-cmd-token"},
		"spoke-forgejo": {"email": "ops@acme.test"},
		"spoke-argocd-repo": {"url": "https://git.acme.test/org/gitops.git", "username": "gitops-ro", "password": "ro-password"},
		"spoke-alertmanager": {"bot_token": "987654321:alert-cmd-token", "chat_id": "-10099887766"},
		"hub-backup": {"RESTIC_REPOSITORY": "s3:https://s3.acme.test/hub", "AWS_ACCESS_KEY_ID": "AKIA1", "AWS_SECRET_ACCESS_KEY": "SEC1", "AWS_DEFAULT_REGION": "us-east-1"},
		"spoke-backup-forge": {"RESTIC_REPOSITORY": "s3:https://s3.acme.test/forge", "RESTIC_REPOSITORY_K3S": "s3:https://s3.acme.test/k3s", "AWS_ACCESS_KEY_ID": "AKIA2", "AWS_SECRET_ACCESS_KEY": "SEC2", "AWS_DEFAULT_REGION": "us-east-1"},
		"spoke-backup-ci": {"RESTIC_REPOSITORY": "s3:https://s3.acme.test/ci", "AWS_ACCESS_KEY_ID": "AKIA3", "AWS_SECRET_ACCESS_KEY": "SEC3", "AWS_DEFAULT_REGION": "us-east-1"}
	}`

	cmd := secretsPrepareCommand()
	cmd.SetIn(strings.NewReader(payload))
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := cmd.ParseFlags([]string{"--stdin", "--bootstrap"}); err != nil {
		t.Fatal(err)
	}
	if err := cmd.RunE(cmd, nil); err != nil {
		t.Fatalf("prepare --stdin failed: %v", err)
	}
	var resp struct {
		Status  string   `json:"status"`
		Created []string `json:"created"`
	}
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("invalid output JSON %q: %v", out.String(), err)
	}
	if resp.Status != "encrypted" || len(resp.Created) != 11 {
		t.Fatalf("unexpected response: %+v", resp)
	}
}

func TestDeploymentApplyRequiresApprovalDigest(t *testing.T) {
	dir := t.TempDir()
	withCLIFlags(t, dir, false)
	flagConfig = filepath.Join(dir, "config.yaml")

	cmd := deploymentCommand("apply")
	if err := cmd.ParseFlags([]string{"--gitops-repo=https://git.acme.test/org/gitops.git"}); err != nil {
		t.Fatal(err)
	}
	err := cmd.RunE(cmd, nil)
	if err == nil || !strings.Contains(err.Error(), "--approve-plan") {
		t.Fatalf("expected missing --approve-plan error, got %v", err)
	}
}

func TestDeploymentPlanRequiresGitOpsRepoOrSavedState(t *testing.T) {
	dir := t.TempDir()
	withCLIFlags(t, dir, false)
	flagConfig = filepath.Join(dir, "config.yaml")

	cmd := deploymentCommand("plan")
	err := cmd.RunE(cmd, nil)
	if err == nil || !strings.Contains(err.Error(), "aitown gitops publish") {
		t.Fatalf("expected missing GitOps repo guidance, got %v", err)
	}

	if err := setup.RecordGitOpsRepo(flagConfig, "https://git.acme.test/org/gitops.git"); err != nil {
		t.Fatalf("RecordGitOpsRepo failed: %v", err)
	}
	cmd2 := deploymentCommand("plan")
	err2 := cmd2.RunE(cmd2, nil)
	if err2 == nil || strings.Contains(err2.Error(), "private GitOps URL is required") {
		t.Fatalf("expected saved GitOpsRepo to be picked up before config precondition failure, got %v", err2)
	}
}
