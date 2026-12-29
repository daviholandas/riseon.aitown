package sshx

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/daviholandas/riseon.aitown/internal/config"
)

func genSSHKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestPinTailnetValidation(t *testing.T) {
	key1 := genSSHKey(t)
	key2 := genSSHKey(t)
	validIP := netip.MustParseAddr("100.64.0.10")

	baseCfg := func(t *testing.T, known string) config.Config {
		t.Helper()
		cfg := config.ExampleConfig()
		kh := filepath.Join(t.TempDir(), "known_hosts")
		if known != "" {
			if err := os.WriteFile(kh, []byte(known), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		cfg.SSH.KnownHostsPath = kh
		return cfg
	}

	t.Run("rejects non-tailnet IPs", func(t *testing.T) {
		cfg := baseCfg(t, config.ExampleConfig().Bright.Host+" "+string(ssh.MarshalAuthorizedKey(key1)))
		c := NewClient(cfg)
		for _, raw := range []string{"192.0.2.10", "100.63.255.255", "100.128.0.1"} {
			if _, err := c.PinTailnet(TargetBright, netip.MustParseAddr(raw)); err == nil {
				t.Errorf("expected non-tailnet IP %s to fail", raw)
			}
		}
	})

	t.Run("rejects non-22 port, root and unsafe user", func(t *testing.T) {
		known := config.ExampleConfig().Bright.Host + " " + string(ssh.MarshalAuthorizedKey(key1))
		for _, mutate := range []func(*config.Config){
			func(c *config.Config) { c.Bright.Port = 2222 },
			func(c *config.Config) { c.Bright.SSHUser = "root" },
			func(c *config.Config) { c.Bright.SSHUser = "ops;id" },
		} {
			cfg := baseCfg(t, known)
			mutate(&cfg)
			c := NewClient(cfg)
			if _, err := c.PinTailnet(TargetBright, validIP); err == nil {
				t.Fatalf("expected invalid endpoint to fail: %+v", cfg.Bright)
			}
		}
	})

	t.Run("rejects missing, unmarked or ambiguous known_hosts", func(t *testing.T) {
		cfgMissing := baseCfg(t, "")
		if _, err := NewClient(cfgMissing).PinTailnet(TargetBright, validIP); err == nil {
			t.Fatal("expected missing known_hosts to fail")
		}
		host := config.ExampleConfig().Bright.Host
		cfgNoMatch := baseCfg(t, "other.host "+string(ssh.MarshalAuthorizedKey(key1)))
		if _, err := NewClient(cfgNoMatch).PinTailnet(TargetBright, validIP); err == nil {
			t.Fatal("expected missing host entry to fail")
		}
		cfgMarker := baseCfg(t, "@cert-authority "+host+" "+string(ssh.MarshalAuthorizedKey(key1)))
		if _, err := NewClient(cfgMarker).PinTailnet(TargetBright, validIP); err == nil {
			t.Fatal("expected marker entry to fail")
		}
		cfgDup := baseCfg(t, host+" "+string(ssh.MarshalAuthorizedKey(key1))+host+" "+string(ssh.MarshalAuthorizedKey(key2)))
		if _, err := NewClient(cfgDup).PinTailnet(TargetBright, validIP); err == nil {
			t.Fatal("expected conflicting keys for host to fail")
		}
	})
}

func TestPinnedSessionRunIsolationAndSaveTailnetPin(t *testing.T) {
	key1 := genSSHKey(t)
	key2 := genSSHKey(t)
	cfg := config.ExampleConfig()
	kh := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(kh, []byte(cfg.Bright.Host+" "+string(ssh.MarshalAuthorizedKey(key1))), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.SSH.KnownHostsPath = kh

	var gotArgs []string
	var tempKnownPath, tempKnownContent string
	client := NewClient(cfg)
	client.RunCmd = func(_ context.Context, name string, args []string, stdin io.Reader) (string, string, error) {
		if name != "ssh" {
			t.Fatalf("expected ssh command, got %s", name)
		}
		gotArgs = append([]string(nil), args...)
		for _, arg := range args {
			if p, ok := strings.CutPrefix(arg, "UserKnownHostsFile="); ok {
				tempKnownPath = p
				b, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				tempKnownContent = string(b)
			}
		}
		if stdin != nil {
			_, _ = io.ReadAll(stdin)
		}
		return "ok\n", "", nil
	}

	ip := netip.MustParseAddr("100.64.0.10")
	sess, err := client.PinTailnet(TargetBright, ip)
	if err != nil {
		t.Fatal(err)
	}
	if sess.Fingerprint() != ssh.FingerprintSHA256(key1) {
		t.Fatalf("fingerprint mismatch: %s", sess.Fingerprint())
	}

	out, err := sess.Run(context.Background(), strings.NewReader("payload"), "id")
	if err != nil || out != "ok\n" {
		t.Fatalf("Run failed: out=%q err=%v", out, err)
	}
	joined := strings.Join(gotArgs, " ")
	for _, want := range []string{"-F none", "ControlMaster=no", "ControlPath=none", "GlobalKnownHostsFile=none", "UpdateHostKeys=no", "-- ops@100.64.0.10 id"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in ssh args %v", want, gotArgs)
		}
	}
	if !strings.HasPrefix(tempKnownContent, "100.64.0.10 ") || strings.Count(strings.TrimSpace(tempKnownContent), "\n") != 0 {
		t.Fatalf("temp known_hosts must contain only the pinned Tailnet IP key, got %q", tempKnownContent)
	}
	if _, err := os.Stat(tempKnownPath); !os.IsNotExist(err) {
		t.Fatalf("expected temp known_hosts %s to be deleted after Run", tempKnownPath)
	}

	if err := sess.SaveTailnetPin(); err != nil {
		t.Fatalf("SaveTailnetPin failed: %v", err)
	}
	if err := sess.SaveTailnetPin(); err != nil {
		t.Fatalf("SaveTailnetPin should be idempotent: %v", err)
	}
	raw, err := os.ReadFile(kh)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(raw), "100.64.0.10 "); got != 1 {
		t.Fatalf("expected 1 Tailnet pin entry, got %d in:\n%s", got, string(raw))
	}

	// Conflicting key already pinned to the same Tailnet IP must be rejected.
	if err := os.WriteFile(kh, []byte(string(raw)+ip.String()+" "+string(ssh.MarshalAuthorizedKey(key2))), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sess.SaveTailnetPin(); err == nil {
		t.Fatal("expected SaveTailnetPin to reject conflicting key for Tailnet IP")
	}

	// Run error wraps target safely without exposing temp known_hosts path or extra noise.
	sess.client.RunCmd = func(_ context.Context, _ string, _ []string, _ io.Reader) (string, string, error) {
		return "", "ssh stderr", errors.New("exit status 255")
	}
	if _, err := sess.Run(context.Background(), nil, "id"); err == nil || !strings.Contains(err.Error(), "fresh bright Tailnet SSH session failed") {
		t.Fatalf("unexpected Run error: %v", err)
	}

	// SaveTailnetPin refuses symlinks and missing known_hosts.
	linkPath := filepath.Join(t.TempDir(), "kh-link")
	if err := os.Symlink(kh, linkPath); err != nil {
		t.Fatal(err)
	}
	sess.client.KnownHostsPath = linkPath
	if err := sess.SaveTailnetPin(); err == nil {
		t.Fatal("expected SaveTailnetPin to reject symlinked known_hosts")
	}
	if err := os.Remove(kh); err != nil {
		t.Fatal(err)
	}
	sess.client.KnownHostsPath = kh
	if err := sess.SaveTailnetPin(); err == nil {
		t.Fatal("expected SaveTailnetPin to fail on missing known_hosts")
	}
}
