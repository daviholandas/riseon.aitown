package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"github.com/daviholandas/riseon.aitown/internal/setup"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// TestEveryConfigureActionBuildsValidCLIInvocations runs every action of the guided assistant against a recording
// executor and checks that each sub-command it would launch exists in the real command tree, with real flags and a
// valid argument count. This is what keeps the TUI and the CLI from drifting apart.
func TestEveryConfigureActionBuildsValidCLIInvocations(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	key := filepath.Join(home, ".ssh", "aitown_ed25519")
	write := func(p, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(key, "k")
	write(key+".pub", "ssh-ed25519 AAAA aitown\n")
	write(filepath.Join(home, ".config/sops/age/keys.txt"), "# public key: age1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq\n")
	ex, err := os.ReadFile("../../secrets/examples/hub-core.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(repo, "secrets/examples/hub-core.example.yaml"), string(ex))
	if err := os.MkdirAll(filepath.Join(repo, "terraform"), 0o755); err != nil {
		t.Fatal(err)
	}

	c := config.ExampleConfig()
	c.Domain, c.InternalDomain = "acme.test", "internal.acme.test"
	c.SSH.KeyPath = key
	c.Hub.Host, c.Spoke.Host = "198.51.100.10", "198.51.100.20"
	c.Hub.SSHUser, c.Spoke.SSHUser = "ops", "ops"
	c.Hub.TailscaleIP, c.Spoke.TailscaleIP = "100.64.0.1", "100.64.0.2"
	c.DNS.ZoneID = "zone-abcdef123456"
	cfgPath := filepath.Join(home, "config.yaml")
	if err := config.Save(cfgPath, c); err != nil {
		t.Fatal(err)
	}
	env := setup.Env{ConfigPath: cfgPath, RepoRoot: repo, Config: c}
	changes, err := setup.Render(env, setup.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := setup.Apply(changes, setup.Options{}); err != nil {
		t.Fatal(err)
	}
	prof, _ := secrets.FindProfile(repo, "hub-core")
	// An existing profile lets the actions that need it run; hub.secrets-init is exercised separately below.
	write(prof.FilePath, "x")
	if err := setup.SaveState(setup.StatePath(cfgPath), setup.State{
		TrustedHosts: map[string]string{"hub": "198.51.100.10", "spoke": "198.51.100.20"}, FingerprintsTrusted: map[string]string{"hub": "SHA256:" + strings.Repeat("A", 43), "spoke": "SHA256:" + strings.Repeat("B", 43)},
		Completed: map[setup.PhaseID]string{setup.PhaseHub: "t", setup.PhaseSpoke: "t"},
	}); err != nil {
		t.Fatal(err)
	}

	type rec struct {
		name string
		args []string
	}
	var calls []rec
	exec := func(_ context.Context, _ []string, name string, args ...string) (string, error) {
		calls = append(calls, rec{name, args})
		j := strings.Join(args, " ")
		switch {
		case strings.Contains(j, "provision") && strings.Contains(j, "--dry-run"):
			return `{"plan":{"hash":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","steps":[{"description":"x"}]},"status":"planned"}`, nil
		case strings.Contains(j, "lockdown-ssh") && strings.Contains(j, "--dry-run"):
			return `{"hash":"` + strings.Repeat("a", 64) + `","results":[{"target":"hub","status":"planned","detail":"x"},{"target":"spoke","status":"planned","detail":"x"}]}`, nil
		}
		return `{"status":"applied"}`, nil
	}
	runner := setup.NewRunner(env, setup.RunnerDeps{Exec: exec, Self: "aitown", HomeDir: home})

	values := map[string]string{
		"domain": "acme.test", "ssh_user": "root", "ssh_key_path": key, "zone_id": "zone-abcdef123456",
		"hub_host": "198.51.100.10", "spoke_host": "198.51.100.20", "hostinger_token": "tok-123456",
		"host": "198.51.100.10", "fingerprint": "SHA256:" + strings.Repeat("A", 43), "target": "spoke",
		"gitops_repo": "https://git.example.org/me/overlay.git",
	}
	snap, err := setup.Inspect(context.Background(), env, setup.State{})
	if err != nil {
		t.Fatal(err)
	}
	ran := 0
	for _, p := range setup.Phases {
		for _, a := range runner.Actions(p, snap) {
			if a.ID == "deployment" || a.ID == "hub.secrets-init" || a.ID == "secrets.wave1" || a.ID == "secrets.wave2" || a.ID == "ws.ssh-key" || a.ID == "ws.age-key" {
				continue // creating secrets/keys is covered in internal/setup tests
			}
			values["host"] = c.Hub.Host
			if a.ID == "spoke.trust-hostkey" {
				values["host"] = c.Spoke.Host
				values["fingerprint"] = "SHA256:" + strings.Repeat("B", 43)
			}
			req := setup.RunRequest{ActionID: a.ID, Values: values}
			// Go-native actions rewrite config.yaml (as in real use); restore it so later gates stay satisfied.
			res, err := runner.Run(context.Background(), req, nil)
			_ = config.Save(cfgPath, c)
			if err != nil {
				if a.Disabled != "" {
					continue
				}
				t.Fatalf("%s: %v", a.ID, err)
			}
			if res.Approval != nil {
				req.Approve = res.Approval.Hash
				if _, err = runner.Run(context.Background(), req, nil); err != nil {
					t.Fatalf("%s (approved): %v", a.ID, err)
				}
			}
			ran++
		}
	}
	if ran < 15 {
		t.Fatalf("only %d actions ran; the fixture no longer enables them", ran)
	}
	for _, c := range calls {
		if c.name != "aitown" {
			t.Fatalf("unexpected tool %q (only the aitown binary may be launched here)", c.name)
		}
		args := c.args
		if len(args) >= 2 && args[0] == "--config" {
			args = args[2:]
		}
		if len(args) >= 2 && args[0] == "--repo" {
			args = args[2:]
		}
		sub, rest, err := rootCmd.Find(args)
		if err != nil || sub == rootCmd {
			t.Fatalf("no such command: aitown %v (%v)", args, err)
		}
		resetFlags(sub)
		if err := sub.ParseFlags(rest); err != nil {
			t.Fatalf("aitown %v: %v", args, err)
		}
		if sub.Args != nil {
			if err := sub.Args(sub, sub.Flags().Args()); err != nil {
				t.Fatalf("aitown %v: %v", args, err)
			}
		}
		resetFlags(sub)
	}
}

func resetFlags(c *cobra.Command) {
	c.Flags().VisitAll(func(f *pflag.Flag) {
		if f.Changed {
			_ = f.Value.Set(f.DefValue)
			f.Changed = false
		}
	})
}
