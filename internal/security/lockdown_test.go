package security

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

type lockdownFixture struct {
	cfg          config.Config
	client       *sshx.Client
	steps        []string
	fail, digest string
	badConfirm   bool
	badRollback  bool
}

func newLockdown(t *testing.T) *lockdownFixture {
	t.Helper()
	f := &lockdownFixture{cfg: config.ExampleConfig(), digest: strings.Repeat("a", 64)}
	f.cfg.Hub.TailscaleIP = "100.64.0.10"
	f.cfg.Spoke.TailscaleIP = "100.64.0.20"
	f.cfg.SSH.KnownHostsPath = filepath.Join(t.TempDir(), "known_hosts")
	var known strings.Builder
	for _, host := range []string{f.cfg.Hub.Host, f.cfg.Spoke.Host} {
		pub, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		key, err := ssh.NewPublicKey(pub)
		if err != nil {
			t.Fatal(err)
		}
		known.WriteString(host + " " + string(ssh.MarshalAuthorizedKey(key)))
	}
	if err := os.WriteFile(f.cfg.SSH.KnownHostsPath, []byte(known.String()), 0600); err != nil {
		t.Fatal(err)
	}
	f.client = sshx.NewClient(f.cfg)
	f.client.RunCmd = func(_ context.Context, name string, args []string, stdin io.Reader) (string, string, error) {
		if name != "ssh" || stdin == nil {
			t.Fatalf("expected SSH running the embedded script, got %s", name)
		}
		command := strings.Fields(args[len(args)-1])
		if len(command) < 8 || strings.Join(command[:5], " ") != "sudo -n bash -s --" {
			t.Fatalf("missing noninteractive sudo in %v", command)
		}
		action, role, ip := command[5], command[6], command[7]
		joined := strings.Join(args, " ")
		for _, want := range []string{"StrictHostKeyChecking=yes", "-F none", "ControlMaster=no", "ControlPath=none", "GlobalKnownHostsFile=none", "-- ops@" + ip} {
			if !strings.Contains(joined, want) {
				t.Fatalf("missing %q in %v", want, args)
			}
		}
		for _, arg := range args {
			if file, ok := strings.CutPrefix(arg, "UserKnownHostsFile="); ok {
				content, err := os.ReadFile(file)
				if err != nil || !strings.HasPrefix(string(content), ip+" ssh-ed25519 ") || strings.Count(string(content), "\n") != 1 {
					t.Fatal("session must use a single pinned public key bound to the numeric address")
				}
			}
		}
		step := role + "." + action
		f.steps = append(f.steps, step)
		if step == f.fail {
			return "", "sensitive stderr", errors.New("blocked")
		}
		if action == "inspect" {
			return f.digest + "\n", "", nil
		}
		if f.badConfirm && (action == "stage" || action == "commit") {
			return action + ":wrongtoken", "", nil
		}
		if f.badRollback && action == "rollback" {
			return "", "rollback failed", errors.New("rollback failed")
		}
		return action + ":" + command[len(command)-1], "", nil
	}
	return f
}

func (f *lockdownFixture) plan(t *testing.T) LockdownReport {
	t.Helper()
	report, err := LockdownSSH(context.Background(), f.client, f.cfg, "all", true, "", nil)
	if err != nil || len(report.Results) != 2 || !validLockdownHash(report.Hash) || strings.Join(f.steps, ",") != "hub.inspect,spoke.inspect" {
		t.Fatalf("preview: %+v steps %v error %v", report, f.steps, err)
	}
	f.steps = nil
	return report
}

func TestLockdownFreshConnectionsAndRollback(t *testing.T) {
	for _, tc := range []struct{ fail, want string }{
		{"spoke.inspect", "hub.inspect,spoke.inspect"},
		{"hub.stage", "hub.inspect,spoke.inspect,hub.stage,hub.rollback"},
		{"hub.commit", "hub.inspect,spoke.inspect,hub.stage,hub.commit,hub.rollback"},
		{"spoke.commit", "hub.inspect,spoke.inspect,hub.stage,hub.commit,spoke.stage,spoke.commit,spoke.rollback"},
		{"", "hub.inspect,spoke.inspect,hub.stage,hub.commit,spoke.stage,spoke.commit"},
	} {
		t.Run(tc.fail, func(t *testing.T) {
			f := newLockdown(t)
			plan := f.plan(t)
			f.fail = tc.fail
			var saved []string
			got, err := LockdownSSH(context.Background(), f.client, f.cfg, "all", false, plan.Hash, func(role sshx.Target) error {
				saved = append(saved, string(role))
				return nil
			})
			wantSaved := ""
			if tc.fail == "spoke.commit" {
				wantSaved = "hub"
			} else if tc.fail == "" {
				wantSaved = "hub,spoke"
			}
			if strings.Join(saved, ",") != wantSaved {
				t.Fatalf("saved SSH routes %v want %s", saved, wantSaved)
			}
			if (err != nil) != (tc.fail != "") || strings.Join(f.steps, ",") != tc.want {
				t.Fatalf("steps %v, got %v err %v", f.steps, got, err)
			}
			if err != nil && strings.Contains(err.Error(), "sensitive") {
				t.Fatal("leaked child stderr")
			}
			if err == nil && (got.Results[0].Status != "locked" || got.Results[1].Status != "locked") {
				t.Fatal(got)
			}
		})
	}
}

func TestLockdownRejectsInvalidInputsBeforeMutation(t *testing.T) {
	for _, tc := range []string{"missing", "short", "changed policy", "changed IP", "outside CGNAT", "duplicate IP", "missing key", "key conflict", "unexpected output", "different target"} {
		t.Run(tc, func(t *testing.T) {
			f := newLockdown(t)
			hash := f.plan(t).Hash
			target := "all"
			switch tc {
			case "missing":
				hash = ""
			case "short":
				hash = hash[:16]
			case "changed policy":
				f.digest = strings.Repeat("b", 64)
			case "changed IP":
				f.cfg.Spoke.TailscaleIP = "100.64.0.21"
			case "outside CGNAT":
				f.cfg.Spoke.TailscaleIP = "100.128.0.1"
			case "duplicate IP":
				f.cfg.Spoke.TailscaleIP = f.cfg.Hub.TailscaleIP
			case "missing key":
				f.client.KnownHostsPath = ""
			case "key conflict":
				raw, err := os.ReadFile(f.client.KnownHostsPath)
				if err != nil {
					t.Fatal(err)
				}
				other := string(raw) + strings.ReplaceAll(string(raw), f.cfg.Spoke.Host, f.cfg.Hub.TailscaleIP)
				if err := os.WriteFile(f.client.KnownHostsPath, []byte(other), 0600); err != nil {
					t.Fatal(err)
				}
			case "unexpected output":
				f.digest = "not a digest"
			case "different target":
				target = "hub"
			}
			if _, err := LockdownSSH(context.Background(), f.client, f.cfg, target, false, hash, nil); err == nil {
				t.Fatal("unexpected approval")
			}
			for _, s := range f.steps {
				if !strings.HasSuffix(s, ".inspect") {
					t.Fatalf("unexpected mutation %s", s)
				}
			}
		})
	}
}

func TestLockdownConfirmationTokenAndRollbackFailure(t *testing.T) {
	t.Run("wrong confirmation token triggers rollback", func(t *testing.T) {
		f := newLockdown(t)
		plan := f.plan(t)
		f.badConfirm = true
		_, err := LockdownSSH(context.Background(), f.client, f.cfg, "all", false, plan.Hash, nil)
		if err == nil || !strings.Contains(err.Error(), "recovery requested") {
			t.Fatalf("expected recovery requested error, got %v", err)
		}
		if got := strings.Join(f.steps, ","); got != "hub.inspect,spoke.inspect,hub.stage,hub.rollback" {
			t.Fatalf("unexpected step sequence: %s", got)
		}
	})

	t.Run("unconfirmed rollback reports distinct recovery error", func(t *testing.T) {
		f := newLockdown(t)
		plan := f.plan(t)
		f.badConfirm = true
		f.badRollback = true
		_, err := LockdownSSH(context.Background(), f.client, f.cfg, "all", false, plan.Hash, nil)
		if err == nil || !strings.Contains(err.Error(), "recovery could not be confirmed") {
			t.Fatalf("expected unconfirmed recovery error, got %v", err)
		}
		if got := strings.Join(f.steps, ","); got != "hub.inspect,spoke.inspect,hub.stage,hub.rollback" {
			t.Fatalf("unexpected step sequence: %s", got)
		}
	})
}
