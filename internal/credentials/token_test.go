package credentials

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoreKeepsOtherEntriesAndTightPermissions(t *testing.T) {
	file := filepath.Join(t.TempDir(), "aitown", FileName)
	if err := WriteEnvFile(file, map[string]string{"CLOUDFLARE_API_TOKEN": "cf-keep"}); err != nil {
		t.Fatal(err)
	}
	if err := Store(file, "HOSTINGER_API_TOKEN", "abc|DEF-123=="); err != nil {
		t.Fatalf("Store: %v", err)
	}
	values, err := LoadEnvFile(file)
	if err != nil || values["CLOUDFLARE_API_TOKEN"] != "cf-keep" || values["HOSTINGER_API_TOKEN"] != "abc|DEF-123==" {
		t.Fatalf("unexpected file content %v err=%v", values, err)
	}
	info, _ := os.Stat(file)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("credentials file mode = %o, want 0600", info.Mode().Perm())
	}
	if err := Store(file, "HOSTINGER_API_TOKEN", "second"); err != nil {
		t.Fatal(err)
	}
	if values, _ := LoadEnvFile(file); values["HOSTINGER_API_TOKEN"] != "second" || len(values) != 2 {
		t.Fatalf("a second Store must replace only its own key: %v", values)
	}
}

func TestStoreCreatesTheFileAndRefusesUnsafeValues(t *testing.T) {
	file := filepath.Join(t.TempDir(), "new", FileName)
	if err := Store(file, "HOSTINGER_API_TOKEN", "tok"); err != nil {
		t.Fatalf("Store into a missing directory: %v", err)
	}
	for name, token := range map[string]string{"newline": "a\nEVIL=1", "space": "a b", "quote": `a"b`, "empty": "", "tab": "a\tb"} {
		if err := Store(file, "HOSTINGER_API_TOKEN", token); err == nil {
			t.Errorf("%s: Store must refuse the token", name)
		}
	}
	if err := Store(file, "BAD=NAME", "tok"); err == nil {
		t.Error("a key containing '=' must be refused")
	}
	raw, _ := os.ReadFile(file)
	if strings.Contains(string(raw), "EVIL") {
		t.Fatalf("a refused token must never reach the file: %q", raw)
	}
}

func TestLookupPrefersTheEnvironmentOverTheFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), FileName)
	if err := Store(file, "AITOWN_TEST_TOKEN", "from-file"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AITOWN_TEST_TOKEN", "")
	if tok, src := Lookup("AITOWN_TEST_TOKEN", file); tok != "from-file" || src != "file" {
		t.Fatalf("got %q from %q", tok, src)
	}
	t.Setenv("AITOWN_TEST_TOKEN", "from-env")
	if tok, src := Lookup("AITOWN_TEST_TOKEN", file); tok != "from-env" || src != "env" {
		t.Fatalf("got %q from %q", tok, src)
	}
	if tok, src := Lookup("AITOWN_UNSET_TOKEN", file); tok != "" || src != "" {
		t.Fatalf("an unset token must be empty, got %q from %q", tok, src)
	}
	if tok, _ := Lookup("", file); tok != "" {
		t.Fatal("an empty name must find nothing")
	}
}
