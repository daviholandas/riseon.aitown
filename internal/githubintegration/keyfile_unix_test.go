//go:build !windows

package githubintegration

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestReadPrivateKeyFile(t *testing.T) {
	dir := t.TempDir()
	_, good := testKey(t, 2048)
	write := func(name string, content []byte, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, content, mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	okPath := write("ok.pem", good, 0o600)
	raw, err := ReadPrivateKeyFile(okPath)
	if err != nil || string(raw) != string(good) {
		t.Fatalf("private regular file rejected: %v", err)
	}
	if _, err := ReadPrivateKeyFile(write("ro.pem", good, 0o400)); err != nil {
		t.Fatalf("0400 must be accepted: %v", err)
	}
	secretBody := []byte("TOP-SECRET-BODY")
	failures := map[string]string{
		"group readable": write("g.pem", secretBody, 0o640),
		"world readable": write("w.pem", secretBody, 0o644),
		"oversize":       write("big.pem", []byte(strings.Repeat("S", MaxPrivateKeyBytes+1)), 0o600),
		"missing":        filepath.Join(dir, "absent.pem"),
		"directory":      dir,
		"empty path":     "",
	}
	link := filepath.Join(dir, "link.pem")
	if err := os.Symlink(okPath, link); err != nil {
		t.Fatal(err)
	}
	failures["symlink"] = link
	fifo := filepath.Join(dir, "fifo.pem")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	failures["fifo"] = fifo
	for name, path := range failures {
		done := make(chan error, 1)
		go func() { _, err := ReadPrivateKeyFile(path); done <- err }()
		select {
		case err := <-done:
			if err == nil {
				t.Fatalf("%s accepted", name)
			}
			for _, leak := range []string{"TOP-SECRET-BODY", "SSSS"} {
				if strings.Contains(err.Error(), leak) {
					t.Fatalf("%s: error leaks file content", name)
				}
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: read blocked", name)
		}
	}
}
