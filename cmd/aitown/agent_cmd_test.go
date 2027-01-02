package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

// agentTestEnv points the command at a throwaway config and the real agent settings of the repository, and fakes
// the SSH connection: the tests must never reach a server.
type agentTestEnv struct {
	t      *testing.T
	remote []string
	run    sshx.CommandRunner
	answer func(remote string) (string, error)
}

func newAgentTestEnv(t *testing.T) *agentTestEnv {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := config.Save(cfgPath, config.ExampleConfig()); err != nil {
		t.Fatal(err)
	}
	env := &agentTestEnv{t: t}
	env.run = func(_ context.Context, _ string, args []string, _ io.Reader) (string, string, error) {
		remote := args[len(args)-1]
		env.remote = append(env.remote, remote)
		if env.answer != nil {
			out, err := env.answer(remote)
			return out, "", err
		}
		return "", "", nil
	}

	oldConfig, oldJSON, oldRepo := flagConfig, flagJSON, flagRepoDir
	oldClient, oldInteractive, oldConfirm, oldTerminal := newSSHClient, runAgentInteractive, readAgentConfirm, agentStdinIsTerminal
	t.Cleanup(func() {
		flagConfig, flagJSON, flagRepoDir = oldConfig, oldJSON, oldRepo
		newSSHClient, runAgentInteractive, readAgentConfirm, agentStdinIsTerminal = oldClient, oldInteractive, oldConfirm, oldTerminal
	})
	flagConfig, flagJSON, flagRepoDir = cfgPath, false, "../.."
	newSSHClient = func(config.Config) *sshx.Client {
		return &sshx.Client{
			Endpoints: map[sshx.Target]sshx.Endpoint{
				sshx.TargetBright: {Target: sshx.TargetBright, Host: "bright.example.invalid", User: "ops", Port: 22},
			},
			RunCmd: env.run,
		}
	}
	agentStdinIsTerminal = func() bool { return true }
	return env
}

func (e *agentTestEnv) exec(args ...string) (string, error) {
	e.t.Helper()
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&out)
	e.t.Cleanup(func() { rootCmd.SetOut(nil); rootCmd.SetErr(nil) })
	rootCmd.SetArgs(args)
	err := rootCmd.Execute()
	return out.String(), err
}

// The status of every CLI is one word from Bright: the vendor's own output never leaves the container. pi has
// no login; its status is whether its credential gateway has a model key.
func TestAgentStatusReportsStateWithoutVendorOutput(t *testing.T) {
	env := newAgentTestEnv(t)
	env.answer = func(remote string) (string, error) {
		switch {
		case strings.Contains(remote, "aitown-agent-claude"):
			return "signed_in\n", nil
		case strings.Contains(remote, "aitown-agent-codex"):
			return "signed_out\n", nil
		case strings.Contains(remote, "aitown-agent-agy"):
			return "absent\n", nil
		case strings.Contains(remote, "aitown-agent-pi-gateway"):
			return `{"ok":true,"routes":["kilocode","unrelated","zai"]}` + "\n", nil
		}
		return "", nil
	}
	out, err := env.exec("agent", "status", "claude", "codex", "pi", "agy")
	if err != nil {
		t.Fatalf("agent status: %v (%s)", err, out)
	}
	for _, want := range []string{
		"claude: signed in",
		"codex: not signed in",
		"pi: keys present (gateway model routes: kilocode, zai)",
		"agy: not installed or not running",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("status output lacks %q:\n%s", want, out)
		}
	}
	if len(env.remote) != 4 {
		t.Fatalf("expected one remote check per CLI, got %d", len(env.remote))
	}
	for _, cli := range []string{"claude", "codex", "agy"} {
		found := false
		for _, remote := range env.remote {
			// The CLI runs inside its own container and only a one-word marker comes back.
			if strings.Contains(remote, " aitown-agent-"+cli+" ") {
				found = true
				if !strings.Contains(remote, "HTTPS_PROXY=http://agent-"+cli+"-egress:3128") {
					t.Errorf("the %s status check has no way out to its provider:\n%s", cli, remote)
				}
				if !strings.Contains(remote, ">/dev/null 2>&1") {
					t.Errorf("the %s status check must discard the CLI output on Bright:\n%s", cli, remote)
				}
			}
		}
		if !found {
			t.Errorf("no status check ran for %s: %v", cli, env.remote)
		}
	}
}

// Without a model key in its gateway, pi is not signed in; a gateway that is down is not signed in either.
func TestAgentStatusPiWithoutGatewayKey(t *testing.T) {
	env := newAgentTestEnv(t)
	for _, body := range []string{`{"ok":true,"routes":[]}`, `{}`, `{"ok":false,"routes":["zai"]}`} {
		env.answer = func(string) (string, error) { return body + "\n", nil }
		res := parseAgentStatus("pi", body)
		if res.SignedIn || res.State != "signed_out" {
			t.Errorf("pi with gateway answer %q must not be signed in: %+v", body, res)
		}
	}
	out, err := env.exec("agent", "status", "pi")
	if err != nil {
		t.Fatalf("agent status pi: %v", err)
	}
	if !strings.Contains(out, "pi: its gateway has no model key") {
		t.Errorf("unexpected status line: %s", out)
	}
}

func TestAgentLoginRunsVendorFlowInItsContainer(t *testing.T) {
	env := newAgentTestEnv(t)
	env.answer = func(string) (string, error) { return "signed_in\n", nil }
	var interactive []string
	runAgentInteractive = func(_ context.Context, _ *sshx.Client, remoteCmd string) error {
		interactive = append(interactive, remoteCmd)
		return nil
	}
	out, err := env.exec("agent", "login", "codex")
	if err != nil {
		t.Fatalf("agent login codex: %v (%s)", err, out)
	}
	if len(interactive) != 1 || !strings.Contains(interactive[0], " aitown-agent-codex 'codex' ") ||
		!strings.Contains(interactive[0], "login") || !strings.Contains(interactive[0], "--device-auth") {
		t.Fatalf("the sign-in must run the vendor flow inside the CLI container: %v", interactive)
	}
	if !strings.Contains(out, "codex: signed in") {
		t.Fatalf("expected the resulting state, got: %s", out)
	}

	// pi has no login at all; the other CLIs need a terminal for the owner.
	if _, err := env.exec("agent", "login", "pi"); err == nil || !strings.Contains(err.Error(), "no login") {
		t.Fatalf("login pi must say it has no login: %v", err)
	}
	agentStdinIsTerminal = func() bool { return false }
	if _, err := env.exec("agent", "login", "claude"); err == nil || !strings.Contains(err.Error(), "terminal") {
		t.Fatalf("login without a terminal must refuse: %v", err)
	}
	if len(interactive) != 1 {
		t.Fatalf("a refused login must not reach Bright: %v", interactive)
	}
}

// The container of a CLI has no route but its egress proxy, and docker exec does not inherit the environment of
// agent-host: every sign-in must carry it.
func TestAgentLoginGoesThroughTheEgressProxy(t *testing.T) {
	env := newAgentTestEnv(t)
	env.answer = func(string) (string, error) { return "signed_in\n", nil }
	for cli := range agentSignIn {
		var remote string
		runAgentInteractive = func(_ context.Context, _ *sshx.Client, remoteCmd string) error {
			remote = remoteCmd
			return nil
		}
		if out, err := env.exec("agent", "login", cli); err != nil {
			t.Fatalf("agent login %s: %v (%s)", cli, err, out)
		}
		options, _, ok := strings.Cut(remote, " aitown-agent-"+cli+" ")
		if !ok || !strings.HasPrefix(options, "sudo docker exec -it ") {
			t.Fatalf("%s: unexpected sign-in command: %s", cli, remote)
		}
		for _, name := range []string{"HTTPS_PROXY", "https_proxy"} {
			if want := "-e '" + name + "=http://agent-" + cli + "-egress:3128'"; !strings.Contains(options, want) {
				t.Errorf("%s: the sign-in lacks %s: %s", cli, want, remote)
			}
		}
	}
}

func TestAgentLogoutRemovesTheLoginVolumeOnlyAfterConfirmation(t *testing.T) {
	env := newAgentTestEnv(t)
	readAgentConfirm = func() (string, error) { return "yes", nil }
	if _, err := env.exec("agent", "logout", "claude"); err == nil || !strings.Contains(err.Error(), "not confirmed") {
		t.Fatalf("logout without REMOVE must refuse: %v", err)
	}
	if len(env.remote) != 0 {
		t.Fatalf("a refused logout must not touch Bright: %v", env.remote)
	}

	readAgentConfirm = func() (string, error) { return "REMOVE", nil }
	out, err := env.exec("agent", "logout", "claude")
	if err != nil {
		t.Fatalf("agent logout claude: %v (%s)", err, out)
	}
	if len(env.remote) != 1 {
		t.Fatalf("expected one remote command, got %v", env.remote)
	}
	remote := env.remote[0]
	for _, want := range []string{
		"rm --stop --force agent-claude",
		"docker volume rm 'aitown-bright_agent-claude-home'",
		"up -d --pull never --wait --no-deps agent-claude",
		// The Compose command carries the overlays this server has enabled, as the installer does.
		"sudo test -f compose.agents.yaml",
		"sudo test -f telegram/caller-key",
		"sudo test -f compose.agy.yaml",
		"-f compose.telegram.yaml",
		"-f compose.agents.yaml",
		"-f compose.agy.yaml",
	} {
		if !strings.Contains(remote, want) {
			t.Errorf("logout command lacks %q:\n%s", want, remote)
		}
	}
	// A server without the agents overlay has no container to restart: only the login volume is removed.
	env.remote = nil
	env.answer = func(string) (string, error) { return "agents-disabled:aitown-bright_agent-claude-home\n", nil }
	out, err = env.exec("agent", "logout", "claude")
	if err != nil {
		t.Fatalf("agent logout claude with agents disabled: %v (%s)", err, out)
	}
	if !strings.Contains(out, "disabled on Bright") {
		t.Errorf("unexpected output for a server without agents: %s", out)
	}
	if len(env.remote) != 1 || !strings.Contains(env.remote[0], "if ! sudo test -f compose.agents.yaml; then") {
		t.Errorf("logout with agents disabled must only remove the volume: %v", env.remote)
	}
	env.answer = nil
	// The other CLIs' volumes are never touched.
	if strings.Contains(remote, "agent-codex") || strings.Contains(remote, "agent-pi") || strings.Contains(remote, "agent-agy") {
		t.Errorf("logout of claude touched another CLI: %s", remote)
	}
	if !strings.Contains(out, "claude: signed out") {
		t.Errorf("unexpected output: %s", out)
	}

	// pi has no login to remove: its keys stay in the operator's secrets.
	env.remote = nil
	out, err = env.exec("agent", "logout", "pi")
	if err != nil {
		t.Fatalf("agent logout pi: %v", err)
	}
	if len(env.remote) != 0 || !strings.Contains(out, "no login") {
		t.Fatalf("logout pi must do nothing: %v %s", env.remote, out)
	}
}

// A disabled agy (bright_agy_enabled false) has no container: the status says it is not installed, with no error.
func TestAgentStatusDisabledAgyIsNotInstalled(t *testing.T) {
	env := newAgentTestEnv(t)
	env.answer = func(remote string) (string, error) {
		if strings.Contains(remote, "aitown-agent-agy") {
			return "absent\n", nil
		}
		return "signed_out\n", nil
	}
	out, err := env.exec("agent", "status", "agy")
	if err != nil {
		t.Fatalf("agent status agy: %v", err)
	}
	if !strings.Contains(out, "agy: not installed or not running") {
		t.Errorf("unexpected status line: %s", out)
	}
	// The status checks the running container before it asks the CLI anything: a stopped agy exits as absent and
	// never starts the program or its login.
	if len(env.remote) != 1 || !strings.Contains(env.remote[0], "name=^aitown-agent-agy$") ||
		strings.Index(env.remote[0], "echo absent; exit 0") > strings.Index(env.remote[0], "docker exec") {
		t.Errorf("unexpected remote command: %v", env.remote)
	}
}

func TestAgentStatusJSONAndUnknownCLI(t *testing.T) {
	env := newAgentTestEnv(t)
	env.answer = func(remote string) (string, error) {
		if strings.Contains(remote, "aitown-agent-pi-gateway") {
			return `{"ok":true,"routes":["zai"]}`, nil
		}
		return "signed_in\n", nil
	}
	flagJSON = true
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	_, runErr := env.exec("agent", "status")
	os.Stdout = stdout
	_ = w.Close()
	out, _ := io.ReadAll(r)
	if runErr != nil {
		t.Fatalf("agent status --json: %v", runErr)
	}
	var results []agentResult
	if err := json.Unmarshal(out, &results); err != nil {
		t.Fatalf("status --json output is not JSON: %v\n%s", err, out)
	}
	if len(results) != len(agentCLIs) {
		t.Fatalf("expected all four CLIs, got %+v", results)
	}
	for _, res := range results {
		if !res.SignedIn {
			t.Errorf("%s should be signed in: %+v", res.CLI, res)
		}
	}
	if _, err := env.exec("agent", "status", "nobody"); err == nil || !strings.Contains(err.Error(), "unknown agent") {
		t.Fatalf("an unknown CLI must be refused: %v", err)
	}
}
