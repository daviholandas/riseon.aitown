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
	if rep.ChecksTotal != 41 {
		t.Fatalf("expected 41 static checks, got %d", rep.ChecksTotal)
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
	client.RunCmd = func(_ context.Context, _ string, args []string, stdin io.Reader) (string, string, error) {
		raw, err := io.ReadAll(stdin)
		if err != nil {
			return "", "", err
		}
		var out strings.Builder
		for _, line := range strings.Split(string(raw), "\n") {
			if id, ok := strings.CutPrefix(line, "__aitown_check "); ok {
				id = strings.TrimSpace(strings.TrimSuffix(id, " <<'__AITOWN_PROBE_EOF__'"))
				out.WriteString(id + "=true\n")
			}
		}
		return out.String(), "", nil
	}
	rep := AuditRuntime(context.Background(), client)
	if rep.Status != "success" || rep.Failed != 0 || rep.Warnings != 0 || rep.ChecksTotal != 26 {
		t.Fatalf("expected runtime audit success (26/26), got %+v", rep)
	}
}

func TestNftablesTemplateDeletesTableAndExpiresMeters(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "ansible", "roles", "nftables", "templates", "nftables.conf.j2"))
	if err != nil {
		t.Fatal(err)
	}
	tpl := string(raw)
	if !strings.Contains(tpl, "delete table inet aitown_filter") || strings.Contains(tpl, "flush table inet aitown_filter") {
		t.Fatalf("nftables template must use delete table inet aitown_filter (not flush table) so dynamic meters reload cleanly")
	}
	for _, want := range []string{
		"meter ssh_ratelimit_v4 { ip saddr timeout 5m limit rate 120/minute burst 30 packets }",
		"meter ssh_ratelimit_v6 { ip6 saddr timeout 5m limit rate 120/minute burst 30 packets }",
	} {
		if !strings.Contains(tpl, want) {
			t.Fatalf("nftables template missing %q", want)
		}
	}
}
