package agenthost

import (
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The reset of agy's image, moved to a temporary home: the data of the runs and any planted customization go,
// the login stays, and the fixed files are the ones of the image. Every file is a canary.
func TestAGYResetKeepsTheLogin(t *testing.T) {
	cfg, err := LoadConfig("../../nodes/bright/agents/clis/agy/agent.json")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	at := func(path string) string { return filepath.Join(root, path) }
	for i, path := range cfg.Reset {
		cfg.Reset[i] = at(path)
	}
	files := map[string]string{}
	for dest, source := range cfg.Files {
		src := filepath.Join("../../nodes/bright/agents/clis/agy", filepath.Base(source))
		files[at(dest)] = src
	}
	cfg.Files = files

	const cli = "/home/agent/.gemini/antigravity-cli/"
	login := []string{at(cli + "antigravity-oauth-token"), at(cli + "antigravity-oauth-token-unified-session"), at(cli + "installation_id")}
	gone := []string{
		at(cli + "conversations/a.db"), at(cli + "brain/a/notes"), at(cli + "conversation_summaries.db-wal"), at(cli + "log/x.log"),
		at(cli + "mcp/sandbox/tool.json"), at(cli + "media_cas/cas/x"), at(cli + "hooks.json"),
		at("/home/agent/.gemini/config/hooks.json"), at("/home/agent/.gemini/config/mcp_config.json"),
		at("/home/agent/.gemini/config/agents/other/agent.md"), at("/home/agent/.gemini/config/plugins/p/plugin.json"),
		at("/home/agent/.gemini/GEMINI.md"), at("/home/agent/.agents/agents/x.md"),
	}
	settings := at(cli + "settings.json")
	for _, path := range append(append([]string{settings}, login...), gone...) {
		write(t, path, "canary")
	}
	// A link planted in the run data is removed, its target is not.
	if err := os.Symlink(login[0], at(cli+"scratch")); err != nil {
		t.Fatal(err)
	}

	h := &home{cfg: cfg}
	if err := h.enter(); err != nil {
		t.Fatal(err)
	}
	for _, path := range gone {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s was not removed", path)
		}
	}
	for _, path := range login {
		if data, err := os.ReadFile(path); err != nil || string(data) != "canary" {
			t.Errorf("the login file %s was touched: %q %v", path, data, err)
		}
	}
	for dest, source := range cfg.Files {
		want, _ := os.ReadFile(source)
		if got, err := os.ReadFile(dest); err != nil || string(got) != string(want) {
			t.Errorf("%s = %q, %v", dest, got, err)
		}
	}

	// A second process does not clear what the first one uses; the last one to leave does.
	running := at(cli + "conversations/running.db")
	write(t, running, "canary")
	if err := h.enter(); err != nil {
		t.Fatal(err)
	}
	h.leave()
	if _, err := os.Stat(running); err != nil {
		t.Errorf("the data of a running process was removed: %v", err)
	}
	h.leave()
	if _, err := os.Stat(running); !os.IsNotExist(err) {
		t.Error("the data of the last run stayed")
	}
}

func TestResetThatFailsStartsNoProcess(t *testing.T) {
	h := &home{cfg: Config{Files: map[string]string{filepath.Join(t.TempDir(), "x"): "/nonexistent/source"}}}
	if h.enter() == nil || h.running != 0 {
		t.Fatal("a process was admitted without its fixed files")
	}
}
