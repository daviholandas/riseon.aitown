package credentials

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteLoadAndRedactCredentials(t *testing.T) {
	path := filepath.Join(t.TempDir(), "creds", ".env")
	err := WriteEnvFile(path, map[string]string{
		"CLOUDFLARE_API_TOKEN": "cf-secret-token-value",
		"AITOWN_FORGEJO_TOKEN": "fj-secret-token-value",
	})
	if err != nil {
		t.Fatalf("WriteEnvFile failed: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 file perms, got %o", info.Mode().Perm())
	}

	loaded, err := LoadEnvFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded["CLOUDFLARE_API_TOKEN"] != "cf-secret-token-value" {
		t.Fatalf("unexpected loaded value: %+v", loaded)
	}

	summary := Summarize(loaded)
	if strings.Contains(summary["CLOUDFLARE_API_TOKEN"], "cf-secret-token-value") {
		t.Fatalf("secret leaked in redacted summary: %s", summary["CLOUDFLARE_API_TOKEN"])
	}
	if Redact("") != "(unset)" {
		t.Fatalf("expected (unset) for empty secret")
	}
}
