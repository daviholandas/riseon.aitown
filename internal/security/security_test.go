package security

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

func TestValidateServiceURLPolicy(t *testing.T) {
	cfg := config.ExampleConfig()
	if err := ValidateServiceURL("http://127.0.0.1:9119", cfg); err != nil {
		t.Fatalf("expected loopback tunnel URL to pass: %v", err)
	}
	if err := ValidateServiceURL("https://forge.internal.example.com", cfg); err != nil {
		t.Fatalf("expected https URL to pass: %v", err)
	}
	if err := ValidateServiceURL("http://forge.internal.example.com", cfg); err == nil {
		t.Fatal("expected plaintext internal URL to fail closed")
	}
	if err := ValidateServiceURL("http://evil.example.com", cfg); err == nil {
		t.Fatal("expected external plaintext HTTP URL to fail")
	}
}

func TestAuditStaticOnRealRepository(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	repoRoot := filepath.Clean(filepath.Join(wd, "..", ".."))
	rep := AuditStatic(repoRoot)
	if rep.Status != "success" || rep.Failed > 0 {
		for _, f := range rep.Findings {
			if f.Status == StatusFail {
				t.Errorf("FAIL %s: %s (%s)", f.ID, f.Title, f.Detail)
			}
		}
		t.Fatalf("expected static audit to pass on repo root %s, failed=%d/%d", repoRoot, rep.Failed, rep.ChecksTotal)
	}
}

func TestAuditStaticDetectsHermesDockerSockRegression(t *testing.T) {
	tmp := t.TempDir()
	composeDir := filepath.Join(tmp, "hub")
	if err := os.MkdirAll(composeDir, 0o750); err != nil {
		t.Fatal(err)
	}
	badCompose := `services:
  hermes:
    image: aitown/hermes:1.0.0
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
`
	if err := os.WriteFile(filepath.Join(composeDir, "compose.yaml"), []byte(badCompose), 0o600); err != nil {
		t.Fatal(err)
	}
	rep := AuditStatic(tmp)
	foundFail := false
	for _, f := range rep.Findings {
		if f.ID == "sec-hub-hermes-no-docker-sock" && f.Status == StatusFail {
			foundFail = true
		}
	}
	if !foundFail {
		t.Fatalf("expected sec-hub-hermes-no-docker-sock failure, got %+v", rep.Findings)
	}
}

func TestAuditRuntimeWithFakeSSH(t *testing.T) {
	cfg := config.ExampleConfig()
	client := sshx.NewClient(cfg)
	client.RunCmd = func(_ context.Context, _ string, args []string, _ io.Reader) (string, string, error) {
		cmd := args[len(args)-1]
		switch {
		case strings.Contains(cmd, "nft list"):
			return "type filter hook input priority filter; policy drop;", "", nil
		case strings.Contains(cmd, "docker info"):
			return `{"runsc":{"path":"/usr/bin/runsc"}}`, "", nil
		case strings.Contains(cmd, "DOCKER-USER"):
			return "-N DOCKER-USER\n-A DOCKER-USER -j RETURN", "", nil
		case strings.Contains(cmd, "aitown-hermes"):
			return "clean", "", nil
		case strings.Contains(cmd, "get ns"):
			return `{"pod-security.kubernetes.io/enforce":"restricted"}`, "", nil
		case strings.Contains(cmd, "networkpolicy"):
			return "default-deny-all", "", nil
		default:
			return "", "", nil
		}
	}
	rep := AuditRuntime(context.Background(), client)
	if rep.Status != "success" || rep.Failed != 0 {
		t.Fatalf("expected runtime audit success, got %+v", rep)
	}
}
