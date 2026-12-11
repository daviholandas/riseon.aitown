package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgeRecipientReadsOnlyPublicComment(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "keys.txt")
	secret := "AGE-" + "SECRET-KEY-1TESTSECRETNEVERRETURN"
	if err := os.WriteFile(path, []byte("# public key: age1abcdefghijklmnopqrstuvwxyz0123456789abcdefgh\n"+secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := AgeRecipient(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, secret) {
		t.Fatal("private key returned")
	}
	if got != "age1abcdefghijklmnopqrstuvwxyz0123456789abcdefgh" {
		t.Fatalf("recipient %q", got)
	}
}

func TestAgeRecipientErrorsDoNotLeakPrivateLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys.txt")
	secret := "AGE-" + "SECRET-KEY-1TESTSECRETNEVERRETURN"
	if err := os.WriteFile(path, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := AgeRecipient(path)
	if err == nil || got != "" {
		t.Fatalf("got %q, err %v", got, err)
	}
	if strings.Contains(got+err.Error(), secret) {
		t.Fatal("private key leaked in result/error")
	}
}

func TestApplyConflictRequiresForce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	original := []byte("operator-owned\n")
	if err := os.WriteFile(path, original, 0o644); err != nil {
		t.Fatal(err)
	}
	changes := []FileChange{{Path: path, Mode: 0o644, Content: []byte(managedHeader + "\nnew\n"), Action: ActionConflict}}
	if err := Apply(changes, Options{}); err == nil {
		t.Fatal("expected conflict")
	}
	got, _ := os.ReadFile(path)
	if string(got) != string(original) {
		t.Fatal("conflict overwrote file")
	}
	if err := Apply(changes, Options{Force: true}); err != nil {
		t.Fatal(err)
	}
	got, _ = os.ReadFile(path)
	if string(got) != string(changes[0].Content) {
		t.Fatal("force did not write")
	}
}

func TestStateAtomicPermissionsAndRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.yaml")
	st := State{Current: PhaseDNS, Completed: map[PhaseID]string{PhaseWorkstation: "2026-01-01T00:00:00Z"}, FingerprintsTrusted: map[string]string{"hub": "SHA256:abc"}}
	if err := SaveState(path, st); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %o", info.Mode().Perm())
	}
	got, err := LoadState(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Current != st.Current || got.Completed[PhaseWorkstation] != st.Completed[PhaseWorkstation] {
		t.Fatalf("round trip: %#v", got)
	}
}
