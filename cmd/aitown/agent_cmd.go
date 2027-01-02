package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

// The agent CLIs live on Bright in containers of their own (docs/v2/agents-install.md). Their login is only in the
// login volume of the container: this file never reads, prints or copies a credential. Sign-in runs the vendor's
// own device/URL flow inside the running container, and the status is a one-word marker that the remote side prints
// after discarding the vendor output.
const (
	agentComposeProject = "aitown-bright"
	brightComposeDir    = config.BrightStackDir
)

// agentCLIs are the CLIs the runtime knows (internal/agentrt/contract.go).
var agentCLIs = []string{"claude", "codex", "pi", "agy"}

// piModelRoutes are the model routes of the pi credential gateway instance.
var piModelRoutes = []string{"kilocode", "minimax", "zai"}

// agentSignIn is the sign-in flow of each CLI that has a login. pi has none: its keys live in its credential
// gateway instance and come from the existing secrets.
var agentSignIn = map[string][]string{
	"claude": {"claude", "auth", "login"},
	"codex":  {"codex", "login", "--device-auth"},
	"agy":    {"agy", "login", "--no-browser"},
}

// agentSpec is the part of nodes/bright/agents/clis/<cli>/agent.json this command reads: the status command of
// the program, which is the same file the image ships at /etc/aitown/agent.json.
type agentSpec struct {
	Program string   `json:"program"`
	Login   []string `json:"login"`
	// Env is the fixed environment agent-host starts the program with: the egress proxy is the only way out.
	Env map[string]string `json:"env"`
}

// agentResult is the state of one CLI on Bright.
type agentResult struct {
	CLI      string   `json:"cli"`
	State    string   `json:"state"` // signed_in | signed_out | absent
	Detail   string   `json:"detail,omitempty"`
	Routes   []string `json:"routes,omitempty"`
	SignedIn bool     `json:"signed_in"`
}

// Test seams.
var runAgentInteractive = func(ctx context.Context, client *sshx.Client, remoteCmd string) error {
	return client.ExecInteractive(ctx, sshx.Target("bright"), remoteCmd)
}

var agentStdinIsTerminal = isStdinTerminal

var readAgentConfirm = func() (string, error) {
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.TrimSpace(line), err
}

func isAgentCLI(cli string) bool {
	for _, name := range agentCLIs {
		if name == cli {
			return true
		}
	}
	return false
}

func shellQuote(arg string) string {
	return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
}

func shellJoin(argv []string) string {
	quoted := make([]string, len(argv))
	for i, arg := range argv {
		quoted[i] = shellQuote(arg)
	}
	return strings.Join(quoted, " ")
}

// loadAgentSpec reads the per-CLI settings from the repository tree, the same file the image ships.
func loadAgentSpec(repoDir, cli string) (agentSpec, error) {
	path := filepath.Join(repoDir, "nodes", "bright", "agents", "clis", cli, "agent.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return agentSpec{}, fmt.Errorf("read %s: %w", path, err)
	}
	var spec agentSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return agentSpec{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if spec.Program == "" {
		return agentSpec{}, fmt.Errorf("%s has no program", path)
	}
	return spec, nil
}

func agentContainer(cli string) string { return "aitown-agent-" + cli }

// agentLogoutRemoteCmd removes the container of one CLI, its login volume and starts it again signed out. Its
// Compose command carries exactly the overlay files this server has enabled, the same set the installer uses:
// the factory and the agents always, Telegram commands only while their key exists and agy only while its
// overlay does. Without the agents overlay the container does not exist and only the login volume is removed.
func agentLogoutRemoteCmd(service, volume string) string {
	dir := shellQuote(brightComposeDir)
	return strings.Join([]string{
		"cd " + dir + " || exit 1",
		"if ! sudo test -f compose.agents.yaml; then",
		"  sudo docker volume rm -f " + shellQuote(volume) + " >/dev/null 2>&1 || true",
		"  echo " + shellQuote("agents-disabled:"+volume),
		"  exit 0",
		"fi",
		"files='-f compose.yaml -f compose.factory.yaml'",
		"if sudo test -f telegram/caller-key; then files=\"$files -f compose.telegram.yaml\"; fi",
		"files=\"$files -f compose.agents.yaml\"",
		"if sudo test -f compose.agy.yaml; then files=\"$files -f compose.agy.yaml\"; fi",
		// The container references the volume: remove the container, remove the volume, start it again signed out.
		"sudo docker compose --project-directory " + dir + " $files rm --stop --force " + service + " &&",
		"sudo docker volume rm " + shellQuote(volume) + " &&",
		"sudo docker compose --project-directory " + dir + " $files up -d --pull never --wait --no-deps " + service,
	}, "\n")
}

func agentLoginVolume(cli string) string {
	return agentComposeProject + "_agent-" + cli + "-home"
}

// execRemoteCmd runs a command of the CLI with the environment of a run. docker exec does not have it, and without
// the proxy the program cannot reach its provider: the container has no other route.
func execRemoteCmd(cli string, spec agentSpec, command []string, flags ...string) string {
	argv := append([]string{"sudo", "docker", "exec"}, flags...)
	for _, name := range slices.Sorted(maps.Keys(spec.Env)) {
		argv = append(argv, "-e", shellQuote(name+"="+spec.Env[name]))
	}
	return strings.Join(append(argv, agentContainer(cli), shellJoin(command)), " ")
}

func loginRemoteCmd(cli string, spec agentSpec, signIn []string) string {
	return execRemoteCmd(cli, spec, signIn, "-it")
}

// statusRemoteCmd prints one marker after discarding everything the CLI wrote: the vendor output stays on Bright.
func statusRemoteCmd(cli string, spec agentSpec) string {
	container := agentContainer(cli)
	var b strings.Builder
	fmt.Fprintf(&b, "if ! sudo docker ps -q --filter name=^%s$ --filter status=running | grep -q .; then echo absent; exit 0; fi\n", container)
	if cli == "pi" {
		b.WriteString("sudo docker exec aitown-agent-pi-gateway wget -Y off -q -O - http://127.0.0.1:8080/healthz 2>/dev/null || echo '{}'\n")
		return b.String()
	}
	if len(spec.Login) == 0 {
		b.WriteString("echo unknown\n")
		return b.String()
	}
	// The status of agy asks its provider, so it needs the environment too.
	fmt.Fprintf(&b, "if %s >/dev/null 2>&1; then echo signed_in; else echo signed_out; fi\n", execRemoteCmd(cli, spec, spec.Login))
	return b.String()
}

// parseAgentStatus turns the marker (or the pi gateway health answer) into a result.
func parseAgentStatus(cli, output string) agentResult {
	res := agentResult{CLI: cli}
	trimmed := strings.TrimSpace(output)
	switch {
	case trimmed == "absent":
		res.State = "absent"
		res.Detail = "not installed or not running"
	case cli == "pi":
		res.State = "signed_out"
		res.Detail = "its gateway has no model key"
		var health struct {
			OK     bool     `json:"ok"`
			Routes []string `json:"routes"`
		}
		if json.Unmarshal([]byte(trimmed), &health) == nil && health.OK {
			for _, route := range health.Routes {
				for _, model := range piModelRoutes {
					if route == model {
						res.Routes = append(res.Routes, route)
					}
				}
			}
			sort.Strings(res.Routes)
			if len(res.Routes) > 0 {
				res.State = "signed_in"
				res.SignedIn = true
				res.Detail = "gateway model routes: " + strings.Join(res.Routes, ", ")
			}
		}
	case trimmed == "signed_in":
		res.State = "signed_in"
		res.SignedIn = true
	case trimmed == "signed_out":
		res.State = "signed_out"
	case trimmed == "unknown":
		res.State = "signed_out"
		res.Detail = "its image has no status command"
	default:
		res.State = "signed_out"
		res.Detail = "unexpected status answer"
	}
	return res
}

func formatAgentLine(res agentResult) string {
	switch res.State {
	case "signed_in":
		if res.CLI == "pi" {
			return fmt.Sprintf("%s: keys present (%s)", res.CLI, res.Detail)
		}
		return fmt.Sprintf("%s: signed in", res.CLI)
	case "absent":
		return fmt.Sprintf("%s: not installed or not running", res.CLI)
	default:
		if res.CLI == "pi" {
			return fmt.Sprintf("%s: %s", res.CLI, res.Detail)
		}
		return fmt.Sprintf("%s: not signed in", res.CLI)
	}
}

// agentStatus runs the status of the named CLIs (all when empty) over the SSH connection of Bright.
func agentStatus(ctx context.Context, client *sshx.Client, repoDir string, clis []string) ([]agentResult, error) {
	results := make([]agentResult, 0, len(clis))
	for _, cli := range clis {
		spec, err := loadAgentSpec(repoDir, cli)
		if err != nil {
			return nil, err
		}
		cmd := statusRemoteCmd(cli, spec)
		out, err := client.Run(ctx, sshx.Target("bright"), cmd)
		if err != nil {
			return nil, err
		}
		results = append(results, parseAgentStatus(cli, out))
	}
	return results, nil
}

var agentCmd = &cobra.Command{
	Use:   "agent",
	Short: "Sign in to the agent CLIs on Bright, check them and sign out (docs/v2/agents-install.md)",
}

var agentLoginCmd = &cobra.Command{
	Use:   "login <claude|codex|agy>",
	Short: "Run the CLI's own sign-in flow inside its container on Bright (interactive)",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		cli := args[0]
		if !isAgentCLI(cli) {
			return fmt.Errorf("unknown agent %q (claude, codex, pi, agy)", cli)
		}
		signIn, ok := agentSignIn[cli]
		if !ok {
			return fmt.Errorf("%s has no login: its keys come from the existing secrets in its credential gateway", cli)
		}
		spec, err := loadAgentSpec(resolveRepoDir(), cli)
		if err != nil {
			return err
		}
		if !agentStdinIsTerminal() {
			return errors.New("the sign-in needs a terminal: run this command in your own terminal")
		}
		client, _, err := loadClient()
		if err != nil {
			return err
		}
		ctx, cancel := signalContext()
		defer cancel()
		// The vendor's own device or URL flow runs in the CLI container, with the network of its provider only.
		// The owner answers in this terminal; the credential stays in the login volume of the container.
		remote := loginRemoteCmd(cli, spec, signIn)
		if err := runAgentInteractive(ctx, client, remote); err != nil {
			return fmt.Errorf("%s sign-in failed: %w", cli, err)
		}
		results, err := agentStatus(ctx, client, resolveRepoDir(), []string{cli})
		if err != nil {
			return err
		}
		fmt.Fprintln(cmd.OutOrStdout(), formatAgentLine(results[0]))
		return nil
	},
}

var agentStatusCmd = &cobra.Command{
	Use:   "status [claude|codex|pi|agy]",
	Short: "Show whether each agent CLI on Bright is signed in, without printing a credential",
	Args:  cobra.ArbitraryArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		clis := agentCLIs
		if len(args) > 0 {
			for _, cli := range args {
				if !isAgentCLI(cli) {
					return fmt.Errorf("unknown agent %q (claude, codex, pi, agy)", cli)
				}
			}
			clis = args
		}
		client, _, err := loadClient()
		if err != nil {
			return err
		}
		ctx, cancel := signalContext()
		defer cancel()
		results, err := agentStatus(ctx, client, resolveRepoDir(), clis)
		if err != nil {
			return err
		}
		if flagJSON {
			return printJSON(results)
		}
		for _, res := range results {
			fmt.Fprintln(cmd.OutOrStdout(), formatAgentLine(res))
		}
		return nil
	},
}

var agentLogoutCmd = &cobra.Command{
	Use:   "logout <claude|codex|pi|agy>",
	Short: "Remove the login volume of one CLI on Bright, after a confirmation",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		cli := args[0]
		if !isAgentCLI(cli) {
			return fmt.Errorf("unknown agent %q (claude, codex, pi, agy)", cli)
		}
		if _, ok := agentSignIn[cli]; !ok {
			fmt.Fprintf(cmd.OutOrStdout(), "%s has no login to remove: its keys come from the existing secrets in its credential gateway\n", cli)
			return nil
		}
		volume := agentLoginVolume(cli)
		fmt.Fprintf(cmd.OutOrStdout(), "This removes the volume %s on Bright, with the login of %s in it.\n", volume, cli)
		fmt.Fprintln(cmd.OutOrStdout(), "The login cannot be recovered without signing in again.")
		fmt.Fprint(cmd.OutOrStdout(), "Type REMOVE to confirm: ")
		answer, err := readAgentConfirm()
		if err != nil && answer == "" {
			return err
		}
		if answer != "REMOVE" {
			return errors.New("not confirmed, nothing was removed")
		}
		client, _, err := loadClient()
		if err != nil {
			return err
		}
		ctx, cancel := signalContext()
		defer cancel()
		service := strings.TrimPrefix(agentContainer(cli), "aitown-")
		out, err := client.Run(ctx, sshx.Target("bright"), agentLogoutRemoteCmd(service, volume))
		if err != nil {
			return err
		}
		if strings.Contains(out, "agents-disabled:") {
			fmt.Fprintf(cmd.OutOrStdout(), "%s: signed out (the agents are disabled on Bright; the login volume %s is removed or was already gone)\n", cli, volume)
			return nil
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s: signed out (the login volume %s was removed)\n", cli, volume)
		return nil
	},
}

func init() {
	agentCmd.AddCommand(agentLoginCmd, agentStatusCmd, agentLogoutCmd)
	rootCmd.AddCommand(agentCmd)
}
