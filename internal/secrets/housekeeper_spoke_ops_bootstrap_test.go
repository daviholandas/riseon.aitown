package secrets

import (
	"context"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestHousekeeperSpokeOpsProfileIsOptionalAndRootOnlyPath(t *testing.T) {
	p, err := FindProfile(t.TempDir(), HousekeeperSpokeOpsProfile)
	if err != nil || !p.Optional || p.Kind != "hub-env" || !strings.HasSuffix(p.RemoteDest, "/housekeeper/spoke-ops.env") {
		t.Fatalf("unexpected profile %+v err=%v", p, err)
	}
}

func TestBootstrapHousekeeperOpsRejectsBadSpokeOutput(t *testing.T) {
	repo := t.TempDir()
	for _, out := range []string{"", "not-a-jwt secret", "a.b.c"} {
		_, err := BootstrapHousekeeperOps(context.Background(), BootstrapHousekeeperOpsOptions{
			Repo:     repo,
			RunSpoke: func(context.Context, string) (string, error) { return out, nil },
		})
		if err == nil || (out != "" && strings.Contains(err.Error(), out)) {
			t.Fatalf("output %q: unexpected error %v", out, err)
		}
	}
}

func TestBootstrapHousekeeperOpsRealSops(t *testing.T) {
	for _, bin := range []string{"sops", "age-keygen"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " unavailable")
		}
	}
	keyFile := filepath.Join(t.TempDir(), "keys.txt")
	out, err := exec.Command("age-keygen", "-o", keyFile).CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	recipient := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(out)), "Public key: "))
	t.Setenv("SOPS_AGE_KEY_FILE", keyFile)

	repo := t.TempDir()
	example, err := os.ReadFile("../../secrets/examples/hub-housekeeper-spoke-ops.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(repo, "secrets", "examples", "hub-housekeeper-spoke-ops.example.yaml"), example)

	srv := httptest.NewTLSServer(nil)
	defer srv.Close()
	ca := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
	token := header + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"exp":1900000000}`)) + ".signature"
	opts := BootstrapHousekeeperOpsOptions{
		Repo:         repo,
		AgeRecipient: func() (string, error) { return recipient, nil },
		RunSpoke: func(_ context.Context, command string) (string, error) {
			if command == spokeOpsTokenCommand {
				return token + "\n", nil
			}
			return ca, nil
		},
	}
	path := filepath.Join(repo, "secrets", HousekeeperSpokeOpsProfile+".sops.yaml")
	for _, wantCreated := range []bool{true, false} {
		rep, err := BootstrapHousekeeperOps(context.Background(), opts)
		if err != nil || rep.Created != wantCreated || rep.TokenExpires == "" {
			t.Fatalf("bootstrap: %+v %v", rep, err)
		}
		raw, _ := os.ReadFile(path)
		if strings.Contains(string(raw), token) || strings.Contains(string(raw), ca) {
			t.Fatal("profile holds plaintext")
		}
		plain, err := Decrypt(context.Background(), nil, path)
		if err != nil || !strings.Contains(plain, token) || !strings.Contains(plain, ca) {
			t.Fatalf("profile lost a value: %v", err)
		}
	}

	before, _ := os.ReadFile(path)
	opts.RunSpoke = func(context.Context, string) (string, error) {
		return "partial-secret", errors.New("leaky partial-secret")
	}
	if _, err := BootstrapHousekeeperOps(context.Background(), opts); err == nil || strings.Contains(err.Error(), "partial-secret") {
		t.Fatalf("unexpected error: %v", err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatal("failed bootstrap modified the profile")
	}
}

func writeTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
