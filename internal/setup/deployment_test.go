package setup

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/secrets"
)

type deployFixture struct {
	home     string
	repo     string
	cfgPath  string
	selfPath string
	cfg      config.Config
	env      Env
	rev      string
	dirty    string
	tsPrefs  string
	tsStatus string
	tfShow   string
	Calls    []string
}

func newDeployFixture(t *testing.T, dnsProvider string, deferForge bool) *deployFixture {
	t.Helper()
	home := t.TempDir()
	repo := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLOUDFLARE_API_TOKEN", "cf-test-token")

	key := filepath.Join(home, ".ssh", "aitown_ed25519")
	must(t, os.MkdirAll(filepath.Dir(key), 0o700))
	must(t, os.WriteFile(key, []byte("priv"), 0o600))
	must(t, os.WriteFile(key+".pub", []byte("ssh-ed25519 AAAAC3Nza aitown-test\n"), 0o644))
	kh := filepath.Join(home, ".ssh", "known_hosts")
	must(t, os.WriteFile(kh, []byte("198.51.100.10 ssh-ed25519 AAAAC3Nza\n198.51.100.20 ssh-ed25519 AAAAC3Nzb\n"), 0o600))

	ageDir := filepath.Join(home, ".config", "sops", "age")
	must(t, os.MkdirAll(ageDir, 0o700))
	must(t, os.WriteFile(filepath.Join(ageDir, "keys.txt"), []byte("# public key: age1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq\nAGE-SECRET-KEY-TEST\n"), 0o600))

	selfPath := filepath.Join(home, "aitown-bin")
	must(t, os.WriteFile(selfPath, []byte("binary"), 0o755))

	must(t, os.MkdirAll(filepath.Join(repo, "secrets"), 0o750))
	must(t, os.MkdirAll(filepath.Join(repo, "terraform"), 0o750))

	cfg := config.ExampleConfig()
	cfg.Domain, cfg.InternalDomain = "acme.test", "internal.acme.test"
	cfg.SSH.KeyPath = key
	cfg.SSH.KnownHostsPath = kh
	cfg.Hub.Host, cfg.Spoke.Host = "198.51.100.10", "198.51.100.20"
	cfg.Hub.SSHUser, cfg.Spoke.SSHUser = "ops", "ops"
	cfg.DNS.Provider = dnsProvider
	if dnsProvider == "cloudflare" {
		cfg.DNS.ZoneID = "zone-abcdef123456"
	}
	cfgPath := filepath.Join(home, ".config", "aitown", "config.yaml")
	must(t, config.Save(cfgPath, cfg))

	env := Env{ConfigPath: cfgPath, RepoRoot: repo, Config: cfg}
	changes, err := Render(env, Options{})
	must(t, err)
	must(t, Apply(changes, Options{}))
	must(t, SaveState(StatePath(cfgPath), State{
		Version:             1,
		TrustedHosts:        map[string]string{"hub": cfg.Hub.Host, "spoke": cfg.Spoke.Host},
		FingerprintsTrusted: map[string]string{"hub": "SHA256:" + strings.Repeat("A", 43), "spoke": "SHA256:" + strings.Repeat("B", 43)},
	}))

	for _, p := range secrets.Catalog(repo) {
		if p.Name == "spoke-cloudflared" || p.Optional {
			continue
		}
		if deferForge && deferredProfile(p.Name) {
			continue
		}
		must(t, os.WriteFile(p.FilePath, []byte("enc-"+p.Name), 0o600))
	}

	tfShow, err := json.Marshal(map[string]any{
		"errored": false,
		"resource_changes": []map[string]any{
			{
				"address": `module.cloudflare_dns[0].cloudflare_dns_record.a["headscale"]`,
				"change": map[string]any{
					"actions": []string{"create"},
					"after": map[string]any{
						"name":    "headscale.acme.test",
						"content": cfg.Hub.Host,
						"type":    "A",
						"zone_id": cfg.DNS.ZoneID,
						"proxied": false,
					},
				},
			},
		},
	})
	must(t, err)

	return &deployFixture{
		home:     home,
		repo:     repo,
		cfgPath:  cfgPath,
		selfPath: selfPath,
		cfg:      cfg,
		env:      env,
		rev:      strings.Repeat("a", 40),
		tsPrefs:  `{"ControlURL":""}`,
		tsStatus: `{"BackendState":"NeedsLogin"}`,
		tfShow:   string(tfShow),
	}
}

func (f *deployFixture) runner() *actionRunner {
	exec := func(_ context.Context, _ []string, name string, args ...string) (string, error) {
		f.Calls = append(f.Calls, name+" "+strings.Join(args, " "))
		joined := strings.Join(args, " ")
		switch name {
		case "git":
			if strings.Contains(joined, "rev-parse") {
				return f.rev + "\n", nil
			}
			if strings.Contains(joined, "status") {
				return f.dirty, nil
			}
		case "tailscale":
			if joined == "debug prefs" {
				return f.tsPrefs, nil
			}
			if joined == "status --json --peers=false" {
				return f.tsStatus, nil
			}
			return "", errors.New("unexpected tailscale call: " + joined)
		case "terraform":
			if strings.Contains(joined, " show ") {
				return f.tfShow, nil
			}
			return "ok", nil
		case f.selfPath:
			return `{"status":"success"}`, nil
		}
		return "", errors.New("unexpected command: " + name + " " + joined)
	}
	return newActionRunner(f.env, RunnerDeps{Self: f.selfPath, HomeDir: f.home, Exec: exec}).(*actionRunner)
}

func TestCheckDNSRefusesUnexpectedChanges(t *testing.T) {
	cfg := config.ExampleConfig()
	cfg.Domain = "acme.test"
	cfg.Hub.Host = "198.51.100.10"
	cfg.DNS.ZoneID = "zone-123"

	makePlan := func(changes []map[string]any) string {
		b, _ := json.Marshal(map[string]any{"errored": false, "resource_changes": changes})
		return string(b)
	}
	validChange := func(actions []string, proxied bool, addr, content string) map[string]any {
		return map[string]any{
			"address": addr,
			"change": map[string]any{
				"actions": actions,
				"after": map[string]any{
					"name": "headscale.acme.test", "content": content, "type": "A",
					"zone_id": "zone-123", "proxied": proxied,
				},
			},
		}
	}

	if action, err := checkDNS(makePlan([]map[string]any{validChange([]string{"update"}, false, `module.cloudflare_dns[0].cloudflare_dns_record.a["headscale"]`, "198.51.100.10")}), cfg); err != nil || action != "update" {
		t.Fatalf("expected valid update, got action=%q err=%v", action, err)
	}
	if action, err := checkDNS(makePlan([]map[string]any{
		{
			"address": "module.other[0].noop",
			"change":  map[string]any{"actions": []string{"no-op"}},
		},
		validChange([]string{"no-op"}, false, `module.cloudflare_dns[0].cloudflare_dns_record.a["headscale"]`, "198.51.100.10"),
	}), cfg); err != nil || action != "no-op" {
		t.Fatalf("expected valid no-op with unrelated no-op skipped, got action=%q err=%v", action, err)
	}

	for name, raw := range map[string]string{
		"invalid json": "{",
		"errored":      `{"errored":true}`,
		"missing rec":  makePlan([]map[string]any{}),
		"extra res":    makePlan([]map[string]any{validChange([]string{"create"}, false, `module.cloudflare_dns[0].cloudflare_dns_record.a["headscale"]`, "198.51.100.10"), validChange([]string{"create"}, false, `module.hostinger_vps[0].instance`, "198.51.100.10")}),
		"delete":       makePlan([]map[string]any{validChange([]string{"delete"}, false, `module.cloudflare_dns[0].cloudflare_dns_record.a["headscale"]`, "198.51.100.10")}),
		"replace":      makePlan([]map[string]any{validChange([]string{"delete", "create"}, false, `module.cloudflare_dns[0].cloudflare_dns_record.a["headscale"]`, "198.51.100.10")}),
		"proxied":      makePlan([]map[string]any{validChange([]string{"create"}, true, `module.cloudflare_dns[0].cloudflare_dns_record.a["headscale"]`, "198.51.100.10")}),
		"wrong target": makePlan([]map[string]any{validChange([]string{"create"}, false, `module.cloudflare_dns[0].cloudflare_dns_record.a["headscale"]`, "203.0.113.99")}),
	} {
		if _, err := checkDNS(raw, cfg); err == nil {
			t.Errorf("%s: expected checkDNS to fail", name)
		}
	}
}

func TestDeploymentPlanPreconditionsAndApprovalBinding(t *testing.T) {
	ctx := context.Background()
	const repoURL = "https://git.acme.test/org/overlay.git"

	t.Run("deterministic approval and invalidation on change", func(t *testing.T) {
		f := newDeployFixture(t, "cloudflare", true)
		r := f.runner()

		res1, err := r.Deploy(ctx, repoURL, "", nil)
		if err != nil || res1.Approval == nil || !reHash.MatchString(res1.Approval.Hash) {
			t.Fatalf("first plan failed: res=%+v err=%v", res1, err)
		}
		joinedSummary := strings.Join(res1.Approval.Summary, "\n")
		if !strings.Contains(joinedSummary, "Pause after infrastructure setup for Forgejo credentials") {
			t.Fatalf("expected deferred Forgejo notice in summary: %s", joinedSummary)
		}

		res2, err := r.Deploy(ctx, repoURL, "", nil)
		if err != nil || res2.Approval.Hash != res1.Approval.Hash {
			t.Fatalf("expected deterministic approval hash, got %v vs %v (err=%v)", res1.Approval, res2.Approval, err)
		}

		// Changing git commit invalidates the reviewed hash.
		f.rev = strings.Repeat("b", 40)
		if _, err := r.Deploy(ctx, repoURL, res1.Approval.Hash, nil); err == nil || !strings.Contains(err.Error(), "changed") {
			t.Fatalf("expected changed input error, got %v", err)
		}

		// Changing a profile invalidates the reviewed hash.
		f.rev = strings.Repeat("a", 40)
		must(t, os.WriteFile(filepath.Join(f.repo, "secrets", "spoke-cloudflare.sops.yaml"), []byte("changed"), 0o600))
		if _, err := r.Deploy(ctx, repoURL, res1.Approval.Hash, nil); err == nil {
			t.Fatal("expected changed secret profile to invalidate approval hash")
		}
	})

	t.Run("rejects dirty repo, duplicate hosts, missing profile, missing or foreign tailscale", func(t *testing.T) {
		f := newDeployFixture(t, "manual", false)
		r := f.runner()

		// Valid manual DNS plan succeeds.
		res, err := r.Deploy(ctx, repoURL, "", nil)
		if err != nil || res.Approval == nil {
			t.Fatalf("expected manual plan success, got %+v err=%v", res, err)
		}
		if !strings.Contains(strings.Join(res.Approval.Summary, "\n"), "disposable gVisor worker") {
			t.Fatalf("expected full summary to include disposable worker proof")
		}

		// Dirty repo rejected.
		f.dirty = " M cmd/aitown/main.go\n"
		if _, err := r.Deploy(ctx, repoURL, "", nil); err == nil {
			t.Fatal("expected dirty repo to fail")
		}
		f.dirty = ""

		// Foreign tailnet control server rejected before DNS/remote ops.
		f.tsPrefs = `{"ControlURL":"https://controlplane.tailscale.com"}`
		f.tsStatus = `{"BackendState":"Running","Self":{"Online":true,"Tags":["tag:workstation"]},"TailscaleIPs":["100.64.0.99"]}`
		if _, err := r.Deploy(ctx, repoURL, "", nil); err == nil {
			t.Fatal("expected foreign tailscale control server to fail")
		}
		f.tsPrefs = `{"ControlURL":""}`
		f.tsStatus = `{"BackendState":"NeedsLogin"}`

		// Missing required profile fails closed.
		must(t, os.Remove(filepath.Join(f.repo, "secrets", "spoke-cloudflare.sops.yaml")))
		if _, err := r.Deploy(ctx, repoURL, "", nil); err == nil {
			t.Fatal("expected missing required profile to fail")
		}
		must(t, os.WriteFile(filepath.Join(f.repo, "secrets", "spoke-cloudflare.sops.yaml"), []byte("enc"), 0o600))

		// Duplicate fingerprint fails closed.
		must(t, SaveState(StatePath(f.cfgPath), State{
			Version:             1,
			TrustedHosts:        map[string]string{"hub": f.cfg.Hub.Host, "spoke": f.cfg.Spoke.Host},
			FingerprintsTrusted: map[string]string{"hub": "SHA256:" + strings.Repeat("A", 43), "spoke": "SHA256:" + strings.Repeat("A", 43)},
		}))
		if _, err := r.Deploy(ctx, repoURL, "", nil); err == nil {
			t.Fatal("expected duplicate fingerprints to fail")
		}
	})

	t.Run("requires CLOUDFLARE_API_TOKEN for managed DNS", func(t *testing.T) {
		f := newDeployFixture(t, "cloudflare", true)
		t.Setenv("CLOUDFLARE_API_TOKEN", "")
		if _, err := f.runner().Deploy(ctx, repoURL, "", nil); err == nil {
			t.Fatal("expected missing CLOUDFLARE_API_TOKEN to fail")
		}
	})

	t.Run("rejects credentialed ssh URL, bad rev, unknown dns, and dns drift", func(t *testing.T) {
		f := newDeployFixture(t, "cloudflare", true)
		r := f.runner()

		for _, badURL := range []string{"ssh://user:pass@git.acme.test/org/overlay.git", "git@user:pass@git.acme.test:org/overlay.git"} {
			if _, err := r.Deploy(ctx, badURL, "", nil); err == nil {
				t.Fatalf("expected credentialed URL %q to fail", badURL)
			}
		}
		f.rev = "not-a-git-sha"
		if _, err := r.Deploy(ctx, repoURL, "", nil); err == nil {
			t.Fatal("expected invalid git rev to fail")
		}
		f.rev = strings.Repeat("a", 40)

		must(t, os.WriteFile(filepath.Join(f.repo, ".sops.yaml"), []byte("drifted\n"), 0o644))
		if _, err := r.Deploy(ctx, repoURL, "", nil); err == nil {
			t.Fatal("expected drifted .sops.yaml to fail")
		}

		cfgBad := f.cfg
		cfgBad.DNS.Provider = "hostinger"
		must(t, config.Save(f.cfgPath, cfgBad))
		if _, err := r.Deploy(ctx, repoURL, "", nil); err == nil || !strings.Contains(err.Error(), "Cloudflare or manual DNS") {
			t.Fatalf("expected unsupported existing-nodes DNS provider error, got %v", err)
		}
	})
}

func TestDeployApprovedPathAndMidRunFailure(t *testing.T) {
	ctx := context.Background()
	const repoURL = "https://git.acme.test/org/overlay.git"

	newApprovedRunner := func(t *testing.T, f *deployFixture, failMatch string) *actionRunner {
		t.Helper()
		hubPlain := "apiVersion: v1\nkind: Secret\nmetadata:\n  name: hub-core\ntype: Opaque\nstringData:\n  DOMAIN: acme.test\n"
		sopsRun := func(_ context.Context, _ string, args []string, stdin io.Reader) (string, string, error) {
			if len(args) > 0 && args[0] == "-d" {
				return hubPlain, "", nil
			}
			b, _ := io.ReadAll(stdin)
			hubPlain = string(b)
			return "encrypted-hub-core\n", "", nil
		}
		provCalls := 0
		exec := func(_ context.Context, _ []string, name string, args ...string) (string, error) {
			joined := strings.Join(args, " ")
			f.Calls = append(f.Calls, name+" "+joined)
			if failMatch != "" && strings.Contains(joined, failMatch) {
				return "", errors.New("injected failure")
			}
			switch name {
			case "git":
				if strings.Contains(joined, "rev-parse") {
					return f.rev + "\n", nil
				}
				return f.dirty, nil
			case "tailscale":
				if joined == "debug prefs" {
					return f.tsPrefs, nil
				}
				return f.tsStatus, nil
			case "terraform":
				if strings.Contains(joined, " show ") {
					return f.tfShow, nil
				}
				return "ok", nil
			case f.selfPath:
				if strings.Contains(joined, "provision") && strings.Contains(joined, "--dry-run") {
					return `{"plan":{"hash":"` + strings.Repeat("c", 64) + `","steps":[{"description":"step"}]}}`, nil
				}
				if strings.Contains(joined, "provision ") && strings.Contains(joined, "--approve-plan") {
					provCalls++
					if provCalls == 1 {
						return `{"status":"awaiting-tailnet"}`, nil
					}
					return `{"status":"applied"}`, nil
				}
				if strings.Contains(joined, "tailnet join --target hub") {
					c, err := config.Load(f.cfgPath)
					must(t, err)
					c.Hub.TailscaleIP = "100.64.0.10"
					must(t, config.Save(f.cfgPath, c))
				}
				if strings.Contains(joined, "tailnet join --target spoke") {
					c, err := config.Load(f.cfgPath)
					must(t, err)
					c.Spoke.TailscaleIP = "100.64.0.20"
					must(t, config.Save(f.cfgPath, c))
				}
				return `{"status":"success"}`, nil
			}
			return "", errors.New("unexpected command: " + name + " " + joined)
		}
		return newActionRunner(f.env, RunnerDeps{Self: f.selfPath, HomeDir: f.home, Exec: exec, SecretsRunner: sopsRun}).(*actionRunner)
	}

	t.Run("approved apply reaches awaiting-forge-credentials and narrows spoke metrics", func(t *testing.T) {
		f := newDeployFixture(t, "cloudflare", true)
		r := newApprovedRunner(t, f, "")
		planRes, err := r.Deploy(ctx, repoURL, "", nil)
		if err != nil || planRes.Approval == nil {
			t.Fatalf("plan failed: %v", err)
		}
		var events []Event
		_, err = r.Deploy(ctx, repoURL, planRes.Approval.Hash, func(e Event) { events = append(events, e) })
		if err == nil || !strings.Contains(err.Error(), "waiting for Forgejo credentials") {
			t.Fatalf("expected deferred Forgejo pause, got %v", err)
		}
		if len(events) == 0 {
			t.Fatal("expected progress events")
		}
		st, err := LoadState(r.statePath)
		if err != nil {
			t.Fatal(err)
		}
		if st.DeploymentStep != "awaiting-forge-credentials" || st.Completed[PhaseHub] == "" {
			t.Fatalf("unexpected state after deferred apply: %+v", st)
		}
		if _, err := os.Stat(r.dnsPath()); !os.IsNotExist(err) {
			t.Fatalf("expected dns.tfplan to be removed after deploy, stat err=%v", err)
		}
		allCalls := strings.Join(f.Calls, "\n")
		if !strings.Contains(allCalls, "terraform -chdir="+filepath.Join(f.repo, "terraform")+" apply -input=false "+r.dnsPath()) {
			t.Fatalf("expected terraform apply in calls:\n%s", allCalls)
		}
		if !strings.Contains(allCalls, "hub_tailnet_ip=100.64.0.10") {
			t.Fatalf("expected Spoke nftables metrics restriction with Hub tailnet IP in calls:\n%s", allCalls)
		}
	})

	t.Run("tampered dns plan rejected and mid-run failure preserves step and cleans tfplan", func(t *testing.T) {
		f := newDeployFixture(t, "cloudflare", true)
		r := newApprovedRunner(t, f, "")
		planRes, err := r.Deploy(ctx, repoURL, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		// Tamper dns.tfplan on disk after approval; checkDNS sees same show output, but fileDigest check catches mismatch.
		must(t, os.WriteFile(r.dnsPath(), []byte("tampered"), 0o600))
		if _, err := r.Deploy(ctx, repoURL, planRes.Approval.Hash, nil); err == nil || !strings.Contains(err.Error(), "changed") {
			t.Fatalf("expected tampered dns.tfplan to fail approval re-check, got %v", err)
		}

		// Re-plan cleanly and fail mid-run on provision sync.
		rFail := newApprovedRunner(t, f, "provision sync")
		planRes2, err := rFail.Deploy(ctx, repoURL, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rFail.Deploy(ctx, repoURL, planRes2.Approval.Hash, nil); err == nil || !strings.Contains(err.Error(), "Sync approved commit failed") {
			t.Fatalf("expected mid-run failure on sync, got %v", err)
		}
		st, _ := LoadState(rFail.statePath)
		if st.DeploymentStep != "Sync approved commit" {
			t.Fatalf("expected DeploymentStep 'Sync approved commit', got %q", st.DeploymentStep)
		}
		if _, err := os.Stat(rFail.dnsPath()); !os.IsNotExist(err) {
			t.Fatalf("expected dns.tfplan cleanup after mid-run failure")
		}
	})
}

func TestWorkerVerifiedRules(t *testing.T) {
	cfg := config.ExampleConfig()
	cfg.Hub.Host = "198.51.100.10"
	cfg.Hub.TailscaleIP = "100.64.0.10"
	cfg.Provider.HubVPSID = "vps-1"
	rev := strings.Repeat("a", 40)
	fp := "SHA256:" + strings.Repeat("A", 43)
	now := time.Unix(1_700_000_000, 0)

	st := State{
		FingerprintsTrusted: map[string]string{"hub": fp},
		WorkerEvidence:      workerEvidence(cfg, fp, rev),
		WorkerVerifiedAt:    now.Add(-time.Hour).Unix(),
	}
	if !WorkerVerified(st, cfg, rev, now) {
		t.Fatal("expected recent matching worker proof to verify")
	}

	expired := st
	expired.WorkerVerifiedAt = now.Add(-25 * time.Hour).Unix()
	if WorkerVerified(expired, cfg, rev, now) {
		t.Fatal("expected >24h old worker proof to fail")
	}

	future := st
	future.WorkerVerifiedAt = now.Add(time.Minute).Unix()
	if WorkerVerified(future, cfg, rev, now) {
		t.Fatal("expected future timestamp to fail")
	}

	if WorkerVerified(st, cfg, strings.Repeat("b", 40), now) {
		t.Fatal("expected mismatched revision to fail")
	}
	if WorkerVerified(st, cfg, "not-a-rev", now) {
		t.Fatal("expected invalid revision to fail")
	}
	otherCfg := cfg
	otherCfg.Hub.TailscaleIP = "100.64.0.99"
	if WorkerVerified(st, otherCfg, rev, now) {
		t.Fatal("expected changed Tailnet IP to invalidate worker proof")
	}

	home := t.TempDir()
	cfgPath := filepath.Join(home, ".config", "aitown", "config.yaml")
	must(t, SaveState(StatePath(cfgPath), State{
		Version:             1,
		FingerprintsTrusted: map[string]string{"hub": fp},
	}))
	if err := RecordWorkerVerified(cfgPath, cfg, "not-a-rev"); err == nil {
		t.Fatal("expected invalid rev to fail RecordWorkerVerified")
	}
	if err := RecordWorkerVerified(cfgPath, cfg, rev); err != nil {
		t.Fatalf("RecordWorkerVerified failed: %v", err)
	}
	recorded, err := LoadState(StatePath(cfgPath))
	if err != nil {
		t.Fatal(err)
	}
	if !WorkerVerified(recorded, cfg, rev, time.Now()) {
		t.Fatalf("expected recorded worker proof to satisfy WorkerVerified: %+v", recorded)
	}
}

func TestDeployFailureDiagnosticsAndSecretsLogSkip(t *testing.T) {
	ctx := context.Background()
	const repoURL = "https://git.acme.test/org/overlay.git"
	const dummyAgeKey = "AGE-SECRET-KEY-1TESTDUMMYKEYVALUE"
	const dummyBearer = "dummy-bearer-val"

	t.Run("Prepare hub failure records redacted deploy-last.log and concise error", func(t *testing.T) {
		f := newDeployFixture(t, "cloudflare", true)
		exec := func(_ context.Context, _ []string, name string, args ...string) (string, error) {
			joined := strings.Join(args, " ")
			switch name {
			case "git":
				if strings.Contains(joined, "rev-parse") {
					return f.rev + "\n", nil
				}
				return f.dirty, nil
			case "tailscale":
				if joined == "debug prefs" {
					return f.tsPrefs, nil
				}
				return f.tsStatus, nil
			case "terraform":
				if strings.Contains(joined, " show ") {
					return f.tfShow, nil
				}
				return "ok", nil
			case f.selfPath:
				if strings.Contains(joined, "ansible/hub.yml") {
					out := strings.Join([]string{
						"TASK [tailscale : Install tailscale package]",
						"Authorization: Bearer " + dummyBearer,
						dummyAgeKey,
						`fatal: [localhost]: FAILED! => {"changed": false, "msg": "No package matching 'tailscale' is available"}`,
						"PLAY RECAP: localhost failed=1",
					}, "\n")
					return out, errors.New("exit status 2")
				}
				return `{"status":"success"}`, nil
			}
			return "", errors.New("unexpected command: " + name)
		}
		r := newActionRunner(f.env, RunnerDeps{Self: f.selfPath, HomeDir: f.home, Exec: exec}).(*actionRunner)
		planRes, err := r.Deploy(ctx, repoURL, "", nil)
		if err != nil {
			t.Fatalf("plan failed: %v", err)
		}
		var events []Event
		_, err = r.Deploy(ctx, repoURL, planRes.Approval.Hash, func(e Event) { events = append(events, e) })
		if err == nil {
			t.Fatal("expected Prepare hub failure")
		}
		logPath := r.deployLogPath()
		errMsg := err.Error()
		if !strings.Contains(errMsg, "Prepare hub failed") || !strings.Contains(errMsg, "No package matching 'tailscale' is available") || !strings.Contains(errMsg, logPath) {
			t.Fatalf("expected detailed redacted error containing Prepare hub failed, package msg, and logPath %q, got: %q", logPath, errMsg)
		}
		if strings.Contains(errMsg, dummyAgeKey) || strings.Contains(errMsg, dummyBearer) {
			t.Fatalf("error leaked secret pattern: %q", errMsg)
		}
		info, statErr := os.Stat(logPath)
		if statErr != nil {
			t.Fatalf("expected deploy-last.log to exist: %v", statErr)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("expected deploy-last.log perm 0600, got %#o", info.Mode().Perm())
		}
		rawLog, readErr := os.ReadFile(logPath)
		if readErr != nil {
			t.Fatalf("read deploy-last.log: %v", readErr)
		}
		logStr := string(rawLog)
		if !strings.Contains(logStr, "No package matching 'tailscale' is available") {
			t.Fatalf("expected deploy-last.log to include failure details, got:\n%s", logStr)
		}
		if strings.Contains(logStr, dummyAgeKey) || strings.Contains(logStr, dummyBearer) {
			t.Fatalf("deploy-last.log leaked secret pattern:\n%s", logStr)
		}
	})

	t.Run("secrets apply failure does not write stdout to deploy-last.log", func(t *testing.T) {
		f := newDeployFixture(t, "cloudflare", true)
		const secretStdoutCanary = "super-sensitive-stdout-canary"
		exec := func(_ context.Context, _ []string, name string, args ...string) (string, error) {
			joined := strings.Join(args, " ")
			switch name {
			case "git":
				if strings.Contains(joined, "rev-parse") {
					return f.rev + "\n", nil
				}
				return f.dirty, nil
			case "tailscale":
				if joined == "debug prefs" {
					return f.tsPrefs, nil
				}
				return f.tsStatus, nil
			case "terraform":
				if strings.Contains(joined, " show ") {
					return f.tfShow, nil
				}
				return "ok", nil
			case f.selfPath:
				if strings.Contains(joined, "configure secrets apply --target hub") {
					return secretStdoutCanary, errors.New("exit status 1: ssh failure")
				}
				return `{"status":"success"}`, nil
			}
			return "", errors.New("unexpected command: " + name)
		}
		r := newActionRunner(f.env, RunnerDeps{Self: f.selfPath, HomeDir: f.home, Exec: exec}).(*actionRunner)
		planRes, err := r.Deploy(ctx, repoURL, "", nil)
		if err != nil {
			t.Fatalf("plan failed: %v", err)
		}
		_, err = r.Deploy(ctx, repoURL, planRes.Approval.Hash, nil)
		if err == nil {
			t.Fatal("expected Apply Hub profiles failure")
		}
		if strings.Contains(err.Error(), secretStdoutCanary) {
			t.Fatalf("error leaked secrets command stdout: %q", err.Error())
		}
		if _, statErr := os.Stat(r.deployLogPath()); !os.IsNotExist(statErr) {
			t.Fatalf("expected no deploy-last.log on secrets command failure, got err=%v", statErr)
		}
	})

	t.Run("Inspect surfaces DeploymentStep on hub.up and spoke.up", func(t *testing.T) {
		f := newDeployFixture(t, "cloudflare", true)
		findCheck := func(snap Snapshot, phaseID PhaseID, checkID string) Check {
			for _, p := range snap.Phases {
				if p.ID != phaseID {
					continue
				}
				for _, c := range p.Checks {
					if c.ID == checkID {
						return c
					}
				}
			}
			t.Fatalf("missing check %s/%s", phaseID, checkID)
			return Check{}
		}

		fps := map[string]string{
			"hub":   "SHA256:" + strings.Repeat("A", 43),
			"spoke": "SHA256:" + strings.Repeat("B", 43),
		}
		snapHub, err := inspect(ctx, f.env, State{
			TrustedHosts:        map[string]string{"hub": f.cfg.Hub.Host, "spoke": f.cfg.Spoke.Host},
			FingerprintsTrusted: fps,
			DeploymentStep:      "Prepare hub",
		})
		if err != nil {
			t.Fatalf("inspect hub pending: %v", err)
		}
		hubCheck := findCheck(snapHub, PhaseHub, "hub.up")
		if hubCheck.Detail != "last step: Prepare hub" {
			t.Fatalf("expected hub.up detail 'last step: Prepare hub', got %q", hubCheck.Detail)
		}

		snapSpoke, err := inspect(ctx, f.env, State{
			TrustedHosts:        map[string]string{"hub": f.cfg.Hub.Host, "spoke": f.cfg.Spoke.Host},
			FingerprintsTrusted: fps,
			Completed:           map[PhaseID]string{PhaseHub: f.rev},
			DeploymentStep:      "awaiting-forge-credentials",
		})
		if err != nil {
			t.Fatalf("inspect spoke pending: %v", err)
		}
		spokeCheck := findCheck(snapSpoke, PhaseSpoke, "spoke.up")
		if spokeCheck.Detail != "last step: awaiting-forge-credentials" {
			t.Fatalf("expected spoke.up detail 'last step: awaiting-forge-credentials', got %q", spokeCheck.Detail)
		}
	})
}
