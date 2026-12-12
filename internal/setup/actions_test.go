package setup

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/secrets"
)

const canary = "CANARY-s3cr3t-value-9f2e"

type call struct {
	env  []string
	name string
	args []string
}

// fakeExec records every child process and answers like the real CLI.
type fakeExec struct {
	mu       sync.Mutex
	calls    []call
	fail     func(c call) error
	hash     string
	hubReady bool
}

func (f *fakeExec) exec(_ context.Context, env []string, name string, args ...string) (string, error) {
	c := call{env: env, name: name, args: args}
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
	if f.fail != nil {
		if err := f.fail(c); err != nil {
			return "", err
		}
	}
	joined := strings.Join(args, " ")
	switch {
	case strings.Contains(joined, "provision") && strings.Contains(joined, "--dry-run"):
		return `{"dry_run":true,"plan":{"hash":"` + f.hash + `","steps":[{"description":"install docker"}]},"status":"planned"}`, nil
	case strings.Contains(joined, "provision") && strings.Contains(joined, "--approve-plan"):
		if f.awaiting() {
			return `{"status":"awaiting-tailnet"}`, nil
		}
		return `{"status":"applied"}`, nil
	case strings.Contains(joined, "lockdown-ssh") && strings.Contains(joined, "--dry-run"):
		return `{"hash":"` + strings.Repeat("a", 64) + `","results":[{"target":"hub","status":"planned","detail":"x"},{"target":"spoke","status":"planned","detail":"x"}]}`, nil
	}
	return "", nil
}

// awaiting reports whether the first provision run should stop at awaiting-tailnet (first call only).
func (f *fakeExec) awaiting() bool {
	n := 0
	for _, c := range f.calls {
		if strings.Contains(strings.Join(c.args, " "), "--approve-plan") {
			n++
		}
	}
	return !f.hubReady && n == 1
}

func (f *fakeExec) aitownCalls() [][]string {
	var out [][]string
	for _, c := range f.calls {
		if c.name == "aitown-bin" {
			out = append(out, c.args)
		}
	}
	return out
}

type sopsFake struct {
	plain     string
	encrypted string
}

func (s *sopsFake) run(_ context.Context, name string, args []string, stdin io.Reader) (string, string, error) {
	if name != "sops" {
		return "", "", errors.New("unexpected tool")
	}
	if len(args) > 0 && args[0] == "-d" {
		return s.plain, "", nil
	}
	b, _ := io.ReadAll(stdin)
	s.encrypted = string(b)
	return s.encrypted, "", nil
}

type fixture struct {
	t      *testing.T
	home   string
	repo   string
	cfg    string
	env    Env
	exec   *fakeExec
	sops   *sopsFake
	runner Runner
}

// newFixture builds a workstation where every earlier step is already done, so each action is enabled.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	home := t.TempDir()
	repo := t.TempDir()
	tmp := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", tmp)

	key := filepath.Join(home, ".ssh", "aitown_ed25519")
	must(t, os.MkdirAll(filepath.Dir(key), 0o700))
	must(t, os.WriteFile(key, []byte("private"), 0o600))
	must(t, os.WriteFile(key+".pub", []byte("ssh-ed25519 AAAAC3Nza aitown-admin\n"), 0o644))
	ageDir := filepath.Join(home, ".config", "sops", "age")
	must(t, os.MkdirAll(ageDir, 0o700))
	must(t, os.WriteFile(filepath.Join(ageDir, "keys.txt"), []byte("# created: now\n# public key: age1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq\nAGE-SECRET-KEY-"+canary+"\n"), 0o600))

	must(t, os.MkdirAll(filepath.Join(repo, "secrets", "examples"), 0o755))
	must(t, os.MkdirAll(filepath.Join(repo, "terraform"), 0o755))
	ex, err := os.ReadFile("../../secrets/examples/hub-core.example.yaml")
	must(t, err)
	must(t, os.WriteFile(filepath.Join(repo, "secrets", "examples", "hub-core.example.yaml"), ex, 0o644))

	c := config.ExampleConfig()
	c.Domain, c.InternalDomain = "acme.test", "internal.acme.test"
	c.SSH.KeyPath = key
	c.Hub.Host, c.Spoke.Host = "198.51.100.10", "198.51.100.20"
	c.Hub.SSHUser, c.Spoke.SSHUser = "ops", "ops"
	c.Hub.TailscaleIP, c.Spoke.TailscaleIP = "100.64.0.1", "100.64.0.2"
	c.DNS.ZoneID = "zone-abcdef123456"
	c.Provider.HubVPSID, c.Provider.SpokeVPSID = "1", "2"
	cfgPath := filepath.Join(home, "config.yaml")
	must(t, config.Save(cfgPath, c))

	env := Env{ConfigPath: cfgPath, RepoRoot: repo, Config: c}
	changes, err := Render(env, Options{})
	must(t, err)
	must(t, Apply(changes, Options{}))
	must(t, SaveState(StatePath(cfgPath), State{
		Version:      1,
		TrustedHosts: map[string]string{"hub": "198.51.100.10", "spoke": "198.51.100.20"}, FingerprintsTrusted: map[string]string{"hub": "SHA256:" + strings.Repeat("A", 43), "spoke": "SHA256:" + strings.Repeat("B", 43)},
		Completed: map[PhaseID]string{PhaseHub: "t", PhaseSpoke: "t"},
	}))

	fe := &fakeExec{hash: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}
	sf := &sopsFake{}
	r := NewRunner(env, RunnerDeps{Exec: fe.exec, Self: "aitown-bin", HomeDir: home, SecretsRunner: sf.run})
	return &fixture{t: t, home: home, repo: repo, cfg: cfgPath, env: env, exec: fe, sops: sf, runner: r}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) profile() secrets.Profile {
	p, err := secrets.FindProfile(f.repo, "hub-core")
	must(f.t, err)
	return p
}

func (f *fixture) run(id string, vals map[string]string, approve string) (Result, []Event, error) {
	var evs []Event
	res, err := f.runner.Run(context.Background(), RunRequest{ActionID: id, Values: vals, Approve: approve}, func(e Event) { evs = append(evs, e) })
	return res, evs, err
}

func TestInspectDerivesEveryPhaseFromRealFacts(t *testing.T) {
	f := newFixture(t)
	snap, err := Inspect(context.Background(), f.env, f.runnerState())
	must(t, err)
	for _, p := range snap.Phases {
		if p.Summary == "" {
			t.Fatalf("phase %s has no summary", p.ID)
		}
		if len(p.Checks) == 0 {
			t.Fatalf("phase %s has no checks", p.ID)
		}
	}
	// Only the hub-core profile (never created in the fixture) and the security step are outstanding.
	if snap.Next == nil || snap.Next.ID != "hub.profile" {
		t.Fatalf("next = %+v, want hub.profile", snap.Next)
	}
}

func (f *fixture) runnerState() State { st, _ := LoadState(StatePath(f.cfg)); return st }

func TestFreshInstallIsNotDone(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	env := Env{ConfigPath: filepath.Join(home, "config.yaml"), RepoRoot: t.TempDir(), Config: config.ExampleConfig()}
	snap, err := Inspect(context.Background(), env, State{})
	must(t, err)
	if snap.Next == nil || snap.Next.ID != "ssh.keypair" {
		t.Fatalf("next = %+v, want ssh.keypair", snap.Next)
	}
	for _, p := range snap.Phases {
		for _, c := range p.Checks {
			if c.Status == StatusDone && p.ID != PhaseDNS {
				t.Fatalf("%s must not be done on a fresh install", c.ID)
			}
		}
	}
}

func TestExactlyOneRecommendedActionAndDisabledReasons(t *testing.T) {
	f := newFixture(t)
	snap, _ := Inspect(context.Background(), f.env, f.runnerState())
	for _, p := range Phases {
		n := 0
		for _, a := range f.runner.Actions(p, snap) {
			if a.Recommended {
				n++
				if a.Disabled != "" {
					t.Fatalf("%s is recommended yet disabled", a.ID)
				}
			}
		}
		if n > 1 {
			t.Fatalf("phase %s has %d recommended actions", p, n)
		}
	}
	for _, a := range f.runner.Actions(PhaseHub, snap) {
		if a.ID == "hub.secrets" && a.Disabled == "" {
			t.Fatal("sending secrets must be disabled until the hub-core profile exists")
		}
	}
}

func TestSecretsNeverReachArgvEventsResultsStateOrErrors(t *testing.T) {
	f := newFixture(t)
	f.exec.fail = func(c call) error {
		// A child that echoes its environment in its error must still not leak the value.
		return errors.New("child failed: " + strings.Join(c.env, ",") + strings.Join(c.args, " "))
	}
	res, evs, err := f.run("provider.discover", map[string]string{"hostinger_token": canary}, "")
	if err == nil {
		t.Fatal("expected the failing child to surface an error")
	}
	assertNoCanary(t, res, evs, err, f)

	f.exec.fail = nil
	res, evs, err = f.run("provider.discover", map[string]string{"hostinger_token": canary}, "")
	must(t, err)
	assertNoCanary(t, res, evs, nil, f)
	var seenEnv bool
	for _, c := range f.exec.calls {
		for _, a := range c.args {
			if strings.Contains(a, canary) {
				t.Fatalf("secret on argv: %v", c.args)
			}
		}
		for _, e := range c.env {
			if strings.HasSuffix(e, "="+canary) {
				seenEnv = true
			}
		}
	}
	if !seenEnv {
		t.Fatal("the token must reach the child through its environment")
	}
	if _, err := os.Stat(filepath.Join(f.home, ".config", "aitown", "credentials")); err == nil {
		t.Fatal("the token must not be stored")
	}
}

func assertNoCanary(t *testing.T, res Result, evs []Event, err error, f *fixture) {
	t.Helper()
	if err != nil && strings.Contains(err.Error(), canary) {
		t.Fatalf("secret in error: %v", err)
	}
	for _, e := range evs {
		if strings.Contains(e.Line+e.Step, canary) {
			t.Fatalf("secret in event: %+v", e)
		}
	}
	if strings.Contains(res.Message+res.NextHint+strings.Join(res.Changed, ","), canary) {
		t.Fatalf("secret in result: %+v", res)
	}
	b, _ := os.ReadFile(StatePath(f.cfg))
	if strings.Contains(string(b), canary) {
		t.Fatal("secret in the state file")
	}
}

func TestTwoStepNeverMutatesWithoutMatchingApproval(t *testing.T) {
	f := newFixture(t)
	must(t, os.WriteFile(f.profile().FilePath, []byte("x"), 0o600))
	for _, tc := range []struct {
		id   string
		vals map[string]string
	}{
		{"hub.bring-up", nil},
		{"spoke.provision", map[string]string{"gitops_repo": "https://git.example.org/me/overlay.git"}},
		{"sec.lockdown", nil},
	} {
		f.exec.calls = nil
		res, _, err := f.run(tc.id, tc.vals, "")
		must(t, err)
		if res.Approval == nil || res.Approval.Hash == "" || len(res.Approval.Summary) == 0 {
			t.Fatalf("%s: first call must return an approval, got %+v", tc.id, res)
		}
		for _, c := range f.exec.calls {
			j := strings.Join(c.args, " ")
			if strings.Contains(j, "--approve-plan") || (strings.Contains(j, "lockdown-ssh") && !strings.Contains(j, "--dry-run")) {
				t.Fatalf("%s: mutated before approval: %v", tc.id, c.args)
			}
		}
		f.exec.calls = nil
		if _, _, err = f.run(tc.id, tc.vals, "ffffffffffffffff"); err == nil {
			t.Fatalf("%s: a wrong hash must be rejected", tc.id)
		}
		for _, c := range f.exec.calls {
			j := strings.Join(c.args, " ")
			if strings.Contains(j, "--approve-plan") {
				t.Fatalf("%s: mutated with a wrong hash: %v", tc.id, c.args)
			}
		}
	}
}

func TestUpdateProfileValuesTouchesOnlyNamedKeysAndCleansUp(t *testing.T) {
	f := newFixture(t)
	f.sops.plain = "stringData:\n  HUB_TAILNET_IP: 1.1.1.1\n  SPOKE_TAILNET_IP: 2.2.2.2\n  KOMODO_JWT_SECRET: " + canary + "\n"
	prof := f.profile()
	must(t, os.WriteFile(prof.FilePath, []byte("x"), 0o600))
	must(t, UpdateProfileValues(context.Background(), f.sops.run, prof, ageKeysFile(RunnerDeps{HomeDir: f.home}), map[string]string{"HUB_TAILNET_IP": "100.64.0.1"}))
	for _, want := range []string{"HUB_TAILNET_IP: 100.64.0.1", "SPOKE_TAILNET_IP: 2.2.2.2", "KOMODO_JWT_SECRET: " + canary} {
		if !strings.Contains(f.sops.encrypted, want) {
			t.Fatalf("encrypted doc missing %q:\n%s", want, f.sops.encrypted)
		}
	}
	left, _ := filepath.Glob(filepath.Join(os.TempDir(), "aitown-profile-*"))
	if len(left) != 0 {
		t.Fatalf("plaintext temp dir left behind: %v", left)
	}
	// Also cleaned up when encryption fails.
	bad := func(context.Context, string, []string, io.Reader) (string, string, error) {
		return "", "", errors.New("boom " + canary)
	}
	err := UpdateProfileValues(context.Background(), bad, prof, ageKeysFile(RunnerDeps{HomeDir: f.home}), map[string]string{"A": "b"})
	if err == nil || strings.Contains(err.Error(), canary) {
		t.Fatalf("error must exist and carry no value: %v", err)
	}
	left, _ = filepath.Glob(filepath.Join(os.TempDir(), "aitown-profile-*"))
	if len(left) != 0 {
		t.Fatalf("temp dir left after failure: %v", left)
	}
}

func TestHubSecretsInitGeneratesPasswordsAndRefusesOverwrite(t *testing.T) {
	f := newFixture(t)
	vals := map[string]string{
		"cloudflare_dns_token": canary, "image_prefix": "ghcr.io/acme", "repository": "acme/town",
		"digest_hermes": d('1'), "digest_sandbox_broker": d('2'), "digest_egress_proxy": d('3'),
		"digest_sandbox_base": d('4'), "digest_credential_gateway": d('5'),
	}
	res, evs, err := f.run("hub.secrets-init", vals, "")
	must(t, err)
	if !strings.Contains(res.Message, "sops -d") {
		t.Fatalf("a generated admin password must tell the operator how to read it: %q", res.Message)
	}
	assertNoCanary(t, res, evs, nil, f)
	for _, want := range []string{"DOMAIN: acme.test", "HUB_PUBLIC_IP: 198.51.100.10", "AITOWN_REPOSITORY: acme/town", "CLOUDFLARE_DNS_API_TOKEN: " + canary} {
		if !strings.Contains(f.sops.encrypted, want) {
			t.Fatalf("profile missing %q", want)
		}
	}
	if strings.Contains(f.sops.encrypted, "replace-random") || strings.Contains(f.sops.encrypted, "replace-admin") {
		t.Fatal("placeholders must be replaced by generated values")
	}
	must(t, os.WriteFile(f.profile().FilePath, []byte("exists"), 0o600))
	if _, _, err = f.run("hub.secrets-init", vals, ""); err == nil {
		t.Fatal("an existing profile must never be overwritten")
	}
	for _, bad := range []string{"sha256:" + strings.Repeat("0", 64), "latest", "sha256:abc"} {
		vals["digest_hermes"] = bad
		if _, _, err = f.run("hub.secrets-init", vals, ""); err == nil {
			t.Fatalf("digest %q must be rejected", bad)
		}
	}
}

func d(c byte) string { return "sha256:" + strings.Repeat(string(c), 64) }

func TestBringUpIsSinglePassAndResumes(t *testing.T) {
	f := newFixture(t)
	must(t, os.WriteFile(f.profile().FilePath, []byte("x"), 0o600))
	f.sops.plain = "stringData:\n  HUB_TAILNET_IP: 1.1.1.1\n  SPOKE_TAILNET_IP: 2.2.2.2\n"
	must(t, SaveState(StatePath(f.cfg), State{TrustedHosts: map[string]string{"hub": "198.51.100.10", "spoke": "198.51.100.20"}, FingerprintsTrusted: map[string]string{"hub": "x"}}))

	res, _, err := f.run("hub.bring-up", nil, "")
	must(t, err)
	hash := res.Approval.Hash

	// First run fails while applying secrets: progress must be persisted at that sub-step.
	f.exec.calls = nil
	f.exec.fail = func(c call) error {
		if strings.Contains(strings.Join(c.args, " "), "secrets apply") {
			return errors.New("ssh down")
		}
		return nil
	}
	if _, _, err = f.run("hub.bring-up", nil, hash); err == nil {
		t.Fatal("expected the failure to surface")
	}
	if got := f.runnerState().BringUp; got != "apply-secrets" {
		t.Fatalf("BringUp = %q, want apply-secrets", got)
	}
	// The record step already updated hub-core with both tailnet addresses.
	if !strings.Contains(f.sops.encrypted, "HUB_TAILNET_IP: 100.64.0.1") || !strings.Contains(f.sops.encrypted, "SPOKE_TAILNET_IP: 100.64.0.2") {
		t.Fatalf("hub-core not updated with both addresses:\n%s", f.sops.encrypted)
	}

	// Resume: provision must NOT run again from scratch; only the remaining steps run.
	f.exec.calls, f.exec.fail = nil, nil
	f.exec.hubReady = true
	if _, _, err = f.run("hub.bring-up", nil, hash); err != nil {
		t.Fatal(err)
	}
	var joined []string
	for _, a := range f.exec.aitownCalls() {
		joined = append(joined, strings.Join(a, " "))
	}
	all := strings.Join(joined, "\n")
	if strings.Contains(all, "tailnet join") {
		t.Fatalf("resume must not rejoin the tailnet:\n%s", all)
	}
	if !strings.Contains(all, "secrets apply") || !strings.Contains(all, "--approve-plan="+hash) {
		t.Fatalf("resume must apply secrets then provision again with the same hash:\n%s", all)
	}
	st := f.runnerState()
	if st.BringUp != "" || st.Completed[PhaseHub] == "" {
		t.Fatalf("state after success: %+v", st)
	}
}

func TestWorkstationKeysRefuseToOverwrite(t *testing.T) {
	f := newFixture(t)
	for _, id := range []string{"ws.ssh-key", "ws.age-key"} {
		if _, _, err := f.run(id, nil, ""); err == nil {
			t.Fatalf("%s must refuse when the key exists", id)
		}
	}
	for _, c := range f.exec.calls {
		if c.name == "ssh-keygen" || c.name == "age-keygen" {
			t.Fatalf("key tool ran although the key exists: %v", c)
		}
	}
}

func TestInputValidationRejectsOptionInjection(t *testing.T) {
	f := newFixture(t)
	if _, _, err := f.run("hub.trust-hostkey", map[string]string{"host": "--evil", "fingerprint": "SHA256:" + strings.Repeat("A", 43)}, ""); err == nil {
		t.Fatal("a value starting with '-' must be rejected")
	}
	if _, _, err := f.run("hub.trust-hostkey", map[string]string{"host": "198.51.100.10", "fingerprint": "nope"}, ""); err == nil {
		t.Fatal("a malformed fingerprint must be rejected")
	}
}
