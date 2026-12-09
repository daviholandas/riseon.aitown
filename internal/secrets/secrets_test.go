package secrets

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

func TestApplyStreamsWithoutWritingAgeKeyToVPS(t *testing.T) {
	repoDir := t.TempDir()
	secDir := filepath.Join(repoDir, "secrets")
	if err := os.MkdirAll(secDir, 0o750); err != nil {
		t.Fatal(err)
	}
	hubFile := filepath.Join(secDir, "hub-core.sops.yaml")
	spokeFile := filepath.Join(secDir, "spoke-cloudflare.sops.yaml")
	if err := os.WriteFile(hubFile, []byte("sops-encrypted-hub"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(spokeFile, []byte("sops-encrypted-spoke"), 0o600); err != nil {
		t.Fatal(err)
	}

	sopsStub := func(_ context.Context, name string, args []string, _ io.Reader) (string, string, error) {
		if name != "sops" || len(args) < 2 || args[0] != "-d" {
			t.Fatalf("unexpected sops call: %s %v", name, args)
		}
		if strings.HasSuffix(args[1], "hub-core.sops.yaml") {
			return "HEADSCALE_KEY=secret\n", "", nil
		}
		return "apiVersion: v1\nkind: Secret\nmetadata:\n  name: cloudflare-api-token\n", "", nil
	}

	var streamed []string
	client := sshx.NewClient(config.ExampleConfig())
	client.RunCmd = func(_ context.Context, _ string, args []string, stdin io.Reader) (string, string, error) {
		raw, _ := io.ReadAll(stdin)
		streamed = append(streamed, args[len(args)-1]+" << "+string(raw))
		return "", "", nil
	}

	results, err := Apply(context.Background(), sopsStub, client, "all", repoDir, false)
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if len(streamed) != 2 {
		t.Fatalf("expected 2 SSH secret streams, got %d (%v)", len(streamed), streamed)
	}
	if !strings.Contains(streamed[0], "/opt/aitown/hub/.env") || !strings.Contains(streamed[1], "kubectl apply -f -") {
		t.Fatalf("unexpected streamed commands: %v", streamed)
	}
	applied := 0
	for _, r := range results {
		if r.Status == "applied" {
			applied++
		}
	}
	if applied != 2 {
		t.Fatalf("expected 2 applied profiles, got %+v", results)
	}
}

func TestApplyConvertsHubYAMLSecretToDotenv(t *testing.T) {
	repoDir := t.TempDir()
	secDir := filepath.Join(repoDir, "secrets")
	if err := os.MkdirAll(secDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secDir, "hub-core.sops.yaml"), []byte("encrypted"), 0o600); err != nil {
		t.Fatal(err)
	}

	yamlPayload := `apiVersion: v1
kind: Secret
metadata:
  name: hub-core
type: Opaque
stringData:
  DOMAIN: demo.invalid
  HUB_PUBLIC_IP: 203.0.113.10
  KOMODO_PASSKEY: secret$with#chars
`
	sopsStub := func(_ context.Context, _ string, _ []string, _ io.Reader) (string, string, error) {
		return yamlPayload, "", nil
	}
	var streamed string
	client := sshx.NewClient(config.ExampleConfig())
	client.RunCmd = func(_ context.Context, _ string, _ []string, stdin io.Reader) (string, string, error) {
		b, _ := io.ReadAll(stdin)
		streamed = string(b)
		return "", "", nil
	}

	results, err := Apply(context.Background(), sopsStub, client, "hub", repoDir, false)
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if len(results) == 0 || results[0].Status != "applied" {
		t.Fatalf("unexpected results: %+v", results)
	}
	expected := "DOMAIN=demo.invalid\nHUB_PUBLIC_IP=203.0.113.10\nKOMODO_PASSKEY='secret$with#chars'\n"
	if streamed != expected {
		t.Fatalf("expected dotenv output:\n%s\ngot:\n%s", expected, streamed)
	}
}
