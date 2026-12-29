package sshx

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/daviholandas/riseon.aitown/internal/config"
)

func TestClientUsesStrictHostKeyCheckingAndRoutesTargets(t *testing.T) {
	cfg := config.ExampleConfig()
	var captured []string
	client := NewClient(cfg)
	client.RunCmd = func(_ context.Context, name string, args []string, _ io.Reader) (string, string, error) {
		captured = append([]string{name}, args...)
		return "ok\n", "", nil
	}

	out, err := client.Run(context.Background(), TargetHandover, "uname -a")
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if out != "ok\n" {
		t.Fatalf("unexpected stdout: %q", out)
	}
	joined := strings.Join(captured, " ")
	if !strings.Contains(joined, "StrictHostKeyChecking=yes") {
		t.Fatalf("missing StrictHostKeyChecking=yes in args: %v", captured)
	}
	if !strings.Contains(joined, "ops@handover.internal.example.com") {
		t.Fatalf("expected handover endpoint in args: %v", captured)
	}
}

func TestVerifyAndTrustHostKeyFailClosedOnMismatch(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	fp := ssh.FingerprintSHA256(sshPub)
	keyLine := "bright.example.com " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))) + "\n"

	knownHosts := filepath.Join(t.TempDir(), "known_hosts")
	runner := func(_ context.Context, _ string, _ []string, _ io.Reader) (string, string, error) {
		return keyLine, "", nil
	}

	if err := VerifyAndTrustHostKey(context.Background(), "bright.example.com", 22, "SHA256:WrongFingerprint123456789", knownHosts, runner); err == nil {
		t.Fatal("expected mismatch error, got nil")
	}
	if _, statErr := os.Stat(knownHosts); !os.IsNotExist(statErr) {
		t.Fatal("known_hosts should not exist after mismatch")
	}

	if err := VerifyAndTrustHostKey(context.Background(), "bright.example.com", 22, fp, knownHosts, runner); err != nil {
		t.Fatalf("VerifyAndTrustHostKey failed on valid fp: %v", err)
	}
	info, err := os.Stat(knownHosts)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 known_hosts, got %o", info.Mode().Perm())
	}
	raw, err := os.ReadFile(knownHosts)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "bright.example.com ssh-ed25519") {
		t.Fatalf("unexpected known_hosts contents: %s", string(raw))
	}
}
