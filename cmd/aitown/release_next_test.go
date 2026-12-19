package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"github.com/daviholandas/riseon.aitown/internal/security"
	"github.com/daviholandas/riseon.aitown/internal/setup"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

const testRevision = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// releaseFixture is a workstation that has deployed both servers and recorded a fresh gVisor worker proof.
func releaseFixture(t *testing.T) (config.Config, setup.State) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	write := func(p, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	key := filepath.Join(home, ".ssh", "aitown_ed25519")
	write(key, "k")
	write(key+".pub", "ssh-ed25519 AAAA aitown\n")
	write(filepath.Join(home, ".config/sops/age/keys.txt"), "# public key: age1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq\n")

	c := config.ExampleConfig()
	c.Domain, c.InternalDomain = "acme.test", "internal.acme.test"
	c.SSH.KeyPath, c.SSH.KnownHostsPath = key, filepath.Join(home, ".ssh", "known_hosts")
	c.Hub.Host, c.Spoke.Host = "198.51.100.10", "198.51.100.20"
	c.Hub.SSHUser, c.Spoke.SSHUser = "ops", "ops"
	c.Hub.TailscaleIP, c.Spoke.TailscaleIP = "100.64.0.1", "100.64.0.2"
	c.DNS.Provider = "manual"

	fp := "SHA256:" + strings.Repeat("A", 43)
	evidence, err := json.Marshal([]string{c.Hub.Host, c.Hub.TailscaleIP, c.Provider.HubVPSID, fp, testRevision})
	if err != nil {
		t.Fatal(err)
	}
	st := setup.State{
		TrustedHosts:        map[string]string{"hub": c.Hub.Host, "spoke": c.Spoke.Host},
		FingerprintsTrusted: map[string]string{"hub": fp, "spoke": "SHA256:" + strings.Repeat("B", 43)},
		Completed:           map[setup.PhaseID]string{setup.PhaseHub: "t", setup.PhaseSpoke: "t"},
		WorkerEvidence:      fmt.Sprintf("%x", sha256.Sum256(evidence)),
		WorkerVerifiedAt:    time.Now().Add(-time.Minute).Unix(),
	}
	return c, st
}

func TestReleaseCheckRecordsLockdownCompletion(t *testing.T) {
	cases := []struct {
		name       string
		final      bool
		useTailnet bool
		openSSH    bool // the persisted lockdown policy is missing on the Spoke
		wantOK     bool
		wantRecord bool
	}{
		{name: "release check after lockdown", final: true, useTailnet: true, wantOK: true, wantRecord: true},
		{name: "spoke firewall not locked", final: true, useTailnet: true, openSSH: true},
		{name: "tailnet route not recorded", final: true},
		{name: "configure verify is not lockdown proof", useTailnet: true, wantOK: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, err := filepath.Abs(filepath.Join("..", ".."))
			if err != nil {
				t.Fatal(err)
			}
			c, st := releaseFixture(t)
			c.Hub.UseTailnet, c.Spoke.UseTailnet = tc.useTailnet, tc.useTailnet
			withCLIFlags(t, repo, false)
			flagConfig = filepath.Join(t.TempDir(), "config.yaml")
			if err := config.Save(flagConfig, c); err != nil {
				t.Fatal(err)
			}
			if err := setup.SaveState(setup.StatePath(flagConfig), st); err != nil {
				t.Fatal(err)
			}

			old := newSSHClient
			t.Cleanup(func() { newSSHClient = old })
			newSSHClient = func(cfg config.Config) *sshx.Client {
				client := sshx.NewClient(cfg)
				client.RunCmd = func(_ context.Context, _ string, args []string, stdin io.Reader) (string, string, error) {
					remote := args[len(args)-1]
					if remote == "bash -s" && stdin != nil {
						raw, err := io.ReadAll(stdin)
						if err != nil {
							return "", "", err
						}
						var out strings.Builder
						for _, line := range strings.Split(string(raw), "\n") {
							if id, ok := strings.CutPrefix(line, "__aitown_check "); ok {
								id = strings.TrimSpace(strings.TrimSuffix(id, " <<'__AITOWN_PROBE_EOF__'"))
								if id == "workers" {
									out.WriteString("workers=idle\n")
								} else {
									out.WriteString(id + "=true\n")
								}
							}
						}
						return out.String(), "", nil
					}
					switch {
					case strings.Contains(remote, "docker ps"):
						return "idle", "", nil
					case strings.Contains(remote, ".aitown-revision"):
						return testRevision, "", nil
					case tc.openSSH && strings.Contains(remote, "aitown-nftables-tailnet.conf") && strings.Contains(strings.Join(args, " "), "ops@"+c.Spoke.TailscaleIP):
						return "", "", errors.New("differs")
					default:
						return "true", "", nil
					}
				}
				return client
			}

			cmd := verifyCommand(tc.final)
			cmd.SetOut(io.Discard)
			err = cmd.RunE(cmd, nil)
			if (err == nil) != tc.wantOK {
				t.Fatalf("verify error = %v, want ok=%t (static audit: %+v)", err, tc.wantOK, security.AuditStatic(repo))
			}
			got, err := setup.LoadState(setup.StatePath(flagConfig))
			if err != nil {
				t.Fatal(err)
			}
			if (got.Completed[setup.PhaseSecurity] != "") != tc.wantRecord {
				t.Fatalf("security completion = %q, want recorded=%t", got.Completed[setup.PhaseSecurity], tc.wantRecord)
			}
			if got.Completed[setup.PhaseHub] != "t" || got.WorkerEvidence != st.WorkerEvidence {
				t.Fatalf("release check rewrote unrelated state: %+v", got)
			}
		})
	}
}

var placeholderRE = regexp.MustCompile(`<[^>]*>`)

// Every command `release next` emits must exist in the real command tree with real flags.
func TestReleaseNextEmitsRunnableCommands(t *testing.T) {
	const gitops = "https://github.com/acme/overlay.git"
	for _, tunnel := range []bool{false, true} {
		t.Run(fmt.Sprintf("cloudflared=%t", tunnel), func(t *testing.T) {
			cfg, deployed := releaseFixture(t)
			repo := t.TempDir()
			for _, d := range []string{"secrets/examples", "terraform"} {
				if err := os.MkdirAll(filepath.Join(repo, d), 0o750); err != nil {
					t.Fatal(err)
				}
			}
			cfg.DNS.Provider, cfg.DNS.ZoneID = "cloudflare", "zone-abcdef123456"
			path := filepath.Join(t.TempDir(), "config.yaml")

			reports := map[string]setup.NextReport{}
			next := func(label string, st setup.State) setup.NextReport {
				t.Helper()
				if err := config.Save(path, cfg); err != nil {
					t.Fatal(err)
				}
				rep, err := setup.Next(context.Background(), setup.NextOptions{
					Env:         setup.Env{ConfigPath: path, RepoRoot: repo, Config: cfg},
					State:       st,
					Cloudflared: tunnel,
					LookPath:    func(bin string) (string, error) { return "/usr/bin/" + bin, nil },
					RunLocal: func(_ context.Context, _ io.Reader, name string, args ...string) (string, error) {
						j := strings.Join(args, " ")
						switch {
						case name == "git" && strings.Contains(j, "rev-parse"):
							return testRevision, nil
						case name == "tailscale" && strings.Contains(j, "prefs"):
							return `{"ControlURL":""}`, nil
						case name == "tailscale":
							return `{"BackendState":"NeedsLogin"}`, nil
						}
						return "", nil
					},
					StaticAudit: func(string) security.AuditReport { return security.AuditReport{Status: "success"} },
				})
				if err != nil {
					t.Fatal(err)
				}
				reports[label] = rep
				return rep
			}
			encrypt := func(wave2 bool) {
				t.Helper()
				for _, p := range secrets.Catalog(repo) {
					deferred := p.Name == "hub-hermes-env" || p.Name == "spoke-woodpecker" || p.Name == "spoke-renovate"
					if deferred == wave2 && !p.Optional {
						if err := os.WriteFile(p.FilePath, []byte("enc"), 0o600); err != nil {
							t.Fatal(err)
						}
					}
				}
			}

			trusted := setup.State{Version: 1, TrustedHosts: deployed.TrustedHosts, FingerprintsTrusted: deployed.FingerprintsTrusted}
			next("config.rendered", trusted)
			changes, err := setup.Render(setup.Env{ConfigPath: path, RepoRoot: repo, Config: cfg}, setup.Options{})
			if err != nil {
				t.Fatal(err)
			}
			if err := setup.Apply(changes, setup.Options{}); err != nil {
				t.Fatal(err)
			}
			next("hostkeys.trusted", setup.State{Version: 1})
			next("gitops.published", trusted)
			trusted.GitOpsRepo, deployed.GitOpsRepo = gitops, gitops
			next("secrets.wave1", trusted)
			encrypt(false)
			next("deploy.wave1", trusted)
			waiting := trusted
			waiting.Completed = map[setup.PhaseID]string{setup.PhaseHub: "t"}
			waiting.DeploymentStep = "awaiting-forge-credentials"
			next("secrets.wave2", waiting)
			encrypt(true)
			next("deploy.resume", waiting)

			lockdown := next("security.lockdown", deployed)
			cfg.Hub.UseTailnet, cfg.Spoke.UseTailnet = true, true
			locked := next("locked", deployed)
			deployed.Completed[setup.PhaseSecurity] = "t"
			next("release.drills", deployed)
			deployed.BackupDrillAt = map[string]int64{"hub": time.Now().Unix(), "spoke": time.Now().Unix()}
			next("release.verify", deployed)

			for label, rep := range reports {
				want := label
				if label == "locked" {
					want = "security.lockdown"
				}
				if rep.StepID != want {
					t.Fatalf("%s: got step %q (%s)", label, rep.StepID, rep.Reason)
				}
				for _, line := range strings.Split(rep.Command, "&&") {
					fields := strings.Fields(strings.ReplaceAll(placeholderRE.ReplaceAllString(line, "x"), `"`, ""))
					if len(fields) == 0 || fields[0] != "./bin/aitown" {
						continue
					}
					sub, rest, err := rootCmd.Find(fields[1:])
					if err != nil || sub == rootCmd {
						t.Fatalf("%s: no such command %q: %v", label, line, err)
					}
					resetFlags(sub)
					if err := sub.ParseFlags(rest); err != nil {
						t.Fatalf("%s: %q: %v", label, line, err)
					}
					if sub.Args != nil {
						if err := sub.Args(sub, sub.Flags().Args()); err != nil {
							t.Fatalf("%s: %q: %v", label, line, err)
						}
					}
					resetFlags(sub)
				}
			}

			for _, label := range []string{"gitops.published", "secrets.wave1"} {
				if got := strings.Contains(reports[label].Command, "--cloudflared"); got != tunnel {
					t.Fatalf("%s: --cloudflared present=%t, want %t: %s", label, got, tunnel, reports[label].Command)
				}
			}
			for _, label := range []string{"deploy.wave1", "deploy.resume"} {
				if !strings.Contains(reports[label].Reason, "CLOUDFLARE_API_TOKEN") {
					t.Fatalf("%s: reason omits CLOUDFLARE_API_TOKEN: %s", label, reports[label].Reason)
				}
			}

			dry, apply, check := strings.Index(lockdown.Command, "--dry-run"), strings.Index(lockdown.Command, "--approve-plan <SSH_HASH>"), strings.Index(lockdown.Command, "release check")
			if dry < 0 || apply < dry || check < apply || !strings.Contains(lockdown.Reason, "--approve-plan") || !lockdown.ApprovalGate {
				t.Fatalf("lockdown step must preview, apply with approval, then record with release check: %+v", lockdown)
			}
			if locked.Command != "./bin/aitown release check --json" || locked.Actor != setup.ActorAgent || locked.ApprovalGate {
				t.Fatalf("locked hosts without recorded proof need only release check: %+v", locked)
			}

			cfg.DNS.Provider = "manual"
			if err := config.Save(path, cfg); err != nil {
				t.Fatal(err)
			}
			changes, err = setup.Render(setup.Env{ConfigPath: path, RepoRoot: repo, Config: cfg}, setup.Options{})
			if err != nil {
				t.Fatal(err)
			}
			if err := setup.Apply(changes, setup.Options{}); err != nil {
				t.Fatal(err)
			}
			manual := next("manual-dns", waiting)
			if manual.StepID != "deploy.resume" || strings.Contains(manual.Reason, "CLOUDFLARE_API_TOKEN") {
				t.Fatalf("manual DNS needs no Cloudflare token: %+v", manual)
			}
		})
	}
}

func TestGitOpsPublishDomainFlagWithoutConfig(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	withCLIFlags(t, repo, true)
	flagConfig = filepath.Join(t.TempDir(), "config.yaml")

	cmd := gitopsPublishCommand()
	if err := cmd.ParseFlags([]string{"--repo-url=https://git.acme.test/org/overlay.git", "--domain=acme.test", "--dry-run"}); err != nil {
		t.Fatal(err)
	}
	if err := cmd.RunE(cmd, nil); err != nil {
		t.Fatalf("publish --domain without config.yaml must derive internal.<domain>: %v", err)
	}
}
