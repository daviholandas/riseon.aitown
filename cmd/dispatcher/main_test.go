package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dispatcher.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const validConfig = `owner: octocat
app_bot: example-factory[bot]
origin: https://factory.internal.example.com
projects:
  - repo: octo-org/example
`

func TestCheckConfigAcceptsAValidFile(t *testing.T) {
	if err := checkConfig(writeConfig(t, validConfig)); err != nil {
		t.Fatalf("checkConfig: %v", err)
	}
}

func TestCheckConfigRefusesAnUnknownKey(t *testing.T) {
	err := checkConfig(writeConfig(t, validConfig+"concurrrent: 1\n"))
	if err == nil {
		t.Fatal("checkConfig accepted an unknown key")
	}
	if !strings.Contains(err.Error(), "concurrrent") {
		t.Errorf("the error does not name the key: %v", err)
	}
}

func TestCheckConfigAcceptsEmptyProjectsList(t *testing.T) {
	for name, body := range map[string]string{
		"empty list": "owner: octocat\napp_bot: example-factory[bot]\norigin: https://factory.internal.example.com\nprojects: []\n",
		"omitted":    "owner: octocat\napp_bot: example-factory[bot]\norigin: https://factory.internal.example.com\n",
	} {
		if err := checkConfig(writeConfig(t, body)); err != nil {
			t.Errorf("checkConfig rejected %s: %v", name, err)
		}
	}
}

func TestCheckConfigRefusesAnIncompleteFile(t *testing.T) {
	for name, body := range map[string]string{
		"no owner":   "app_bot: example-factory[bot]\norigin: https://factory.internal.example.com\nprojects:\n  - repo: octo-org/example\n",
		"bad origin": "owner: octocat\napp_bot: example-factory[bot]\norigin: http://factory.internal.example.com\nprojects:\n  - repo: octo-org/example\n",
		"bad limit":  validConfig + "concurrent: 99\n",
		"bad author": validConfig + "authors:\n  - not a login\n",
	} {
		if err := checkConfig(writeConfig(t, body)); err == nil {
			t.Errorf("checkConfig accepted a file with %s", name)
		}
	}
}

func TestCheckConfigNeedsNoKeyHashOrState(t *testing.T) {
	t.Setenv("DISPATCHER_APP_KEY", "")
	t.Setenv("DISPATCHER_PASSWORD_HASH", "")
	t.Setenv("DISPATCHER_STATE", filepath.Join(t.TempDir(), "state"))
	if err := checkConfig(writeConfig(t, validConfig)); err != nil {
		t.Fatalf("checkConfig needs something beyond the configuration: %v", err)
	}
}

func TestListenTelegramSocket(t *testing.T) {
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "command.sock")

	l, err := listenTelegram(sockPath)
	if err != nil {
		t.Fatalf("listenTelegram: %v", err)
	}
	info, err := os.Lstat(sockPath)
	if err != nil {
		_ = l.Close()
		t.Fatalf("Lstat: %v", err)
	}
	if info.Mode().Perm() != 0600 {
		_ = l.Close()
		t.Fatalf("expected mode 0600, got %o", info.Mode().Perm())
	}
	_ = l.Close()

	// Regular file occupying the socket path must be refused.
	filePath := filepath.Join(dir, "occupied")
	if err := os.WriteFile(filePath, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := listenTelegram(filePath); err == nil {
		t.Fatal("expected error when a regular file occupies the socket path")
	}
}

func TestListenCoordinatorSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "coordinator.sock")
	listener, err := listenCoordinator(path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("socket mode: %v %v", info, err)
	}
	occupied := filepath.Join(t.TempDir(), "occupied")
	if err := os.WriteFile(occupied, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := listenCoordinator(occupied); err == nil {
		t.Fatal("accepted regular file")
	}
}
