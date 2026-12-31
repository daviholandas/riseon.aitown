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
