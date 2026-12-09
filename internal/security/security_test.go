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
	if rep.ChecksTotal != 29 {
		t.Fatalf("expected 29 static checks, got %d", rep.ChecksTotal)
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

func TestAuditStaticDetectsBrokerRegressions(t *testing.T) {
	cases := map[string]string{
		"attached to network": "    networks:\n      - sandbox-net\n    user: \"1000:1000\"\n",
		"runs as root":        "    network_mode: none\n",
		"explicit root":       "    network_mode: none\n    user: \"0:0\"\n",
	}
	for name, extra := range cases {
		t.Run(name, func(t *testing.T) {
			tmp := t.TempDir()
			if err := os.MkdirAll(filepath.Join(tmp, "hub"), 0o750); err != nil {
				t.Fatal(err)
			}
			compose := "services:\n  sandbox-broker:\n    image: aitown/sandbox-broker:1.0.0\n    environment:\n      BROKER_RUNTIME: runsc\n    volumes:\n      - broker-sock:/run/sandbox-broker\n" + extra
			if err := os.WriteFile(filepath.Join(tmp, "hub", "compose.yaml"), []byte(compose), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, f := range AuditStatic(tmp).Findings {
				if f.ID == "sec-hub-broker-runsc" && f.Status != StatusFail {
					t.Fatalf("expected sec-hub-broker-runsc failure for %s", name)
				}
			}
		})
	}
}

func TestAuditStaticDetectsBrokerPolicyWeakening(t *testing.T) {
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "internal", "sandboxbroker")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	// runsc present but no Subpath/ReadOnly/resolveManaged markers.
	if err := os.WriteFile(filepath.Join(dir, "policy.go"), []byte("Runtime:          \"runsc\"\nValidateAndBuild\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "server.go"), []byte("package x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, f := range AuditStatic(tmp).Findings {
		if f.ID == "sec-broker-policy" && f.Status != StatusFail {
			t.Fatalf("expected sec-broker-policy failure")
		}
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

func TestLockdownSSHFailsClosedWithoutTailnetAndAppliesWithTailnet(t *testing.T) {
	cfg := config.ExampleConfig()
	planRes, err := LockdownSSH(context.Background(), nil, "all", "/opt/aitown/repo", true)
	if err != nil {
		t.Fatalf("dry-run LockdownSSH failed: %v", err)
	}
	if len(planRes) != 2 || planRes[0].Status != "planned" || planRes[1].Status != "planned" {
		t.Fatalf("unexpected dry-run lockdown results: %+v", planRes)
	}

	failClient := sshx.NewClient(cfg)
	failClient.RunCmd = func(_ context.Context, _ string, args []string, _ io.Reader) (string, string, error) {
		cmd := args[len(args)-1]
		if strings.Contains(cmd, "ansible-playbook") {
			t.Fatal("ansible-playbook must NOT execute when tailscale ip -4 fails closed")
		}
		return "", "", nil
	}
	if _, err := LockdownSSH(context.Background(), failClient, "hub", "/opt/aitown/repo", false); err == nil {
		t.Fatal("expected fail-closed abort when tailscale0 has no 100.x IPv4")
	}

	var ran []string
	okClient := sshx.NewClient(cfg)
	okClient.RunCmd = func(_ context.Context, _ string, args []string, _ io.Reader) (string, string, error) {
		cmd := args[len(args)-1]
		ran = append(ran, cmd)
		if cmd == "tailscale ip -4" {
			return "100.64.0.10\n", "", nil
		}
		return "ok", "", nil
	}
	res, err := LockdownSSH(context.Background(), okClient, "all", "/opt/aitown/repo", false)
	if err != nil {
		t.Fatalf("LockdownSSH failed: %v", err)
	}
	if len(res) != 2 || res[0].Status != "locked" || res[1].Status != "locked" {
		t.Fatalf("unexpected lockdown results: %+v", res)
	}
	if len(ran) != 4 || !strings.Contains(ran[1], "ssh_public_enabled=false") {
		t.Fatalf("expected tailscale precheck + nftables lockdown commands, got %v", ran)
	}
}
