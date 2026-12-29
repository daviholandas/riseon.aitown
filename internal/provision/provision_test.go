package provision

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

func TestPlanSetupDeterministicAndRequiresApprovalHash(t *testing.T) {
	repoDir := t.TempDir()
	ansDir := filepath.Join(repoDir, "ansible")
	if err := os.MkdirAll(ansDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ansDir, "bright.yml"), []byte("- hosts: localhost\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	p1, err := PlanSetup("bright", repoDir)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := PlanSetup("bright", repoDir)
	if err != nil {
		t.Fatal(err)
	}
	if p1.Hash == "" || p1.Hash != p2.Hash {
		t.Fatalf("expected deterministic non-empty plan hash, got %q vs %q", p1.Hash, p2.Hash)
	}

	if _, err := ApplySetup(context.Background(), SetupOptions{
		Role:        "bright",
		RepoDir:     repoDir,
		ApprovePlan: "wrong-hash",
	}); err == nil {
		t.Fatal("expected error for invalid approval hash")
	}

	if err := os.MkdirAll(filepath.Join(repoDir, "nodes", "bright"), 0o750); err != nil {
		t.Fatal(err)
	}
	envPath := filepath.Join(repoDir, "nodes", "bright", ".env")
	if err := os.WriteFile(envPath, []byte("AITOWN_REPOSITORY=example-owner/example-repo\nEXTRA_SETTING=preserved\nBRIGHT_TAILNET_IP=100.64.0.1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var ran []string
	rep, err := ApplySetup(context.Background(), SetupOptions{
		Role:            "bright",
		RepoDir:         repoDir,
		ApprovePlan:     p1.Hash,
		LookupDockerGID: func() (string, error) { return "989", nil },
		HostHasIP:       func(ip string) bool { return ip == "100.64.0.1" },
		RunLocal: func(_ context.Context, _ string, name string, args ...string) error {
			ran = append(ran, name+" "+strings.Join(args, " "))
			return nil
		},
	})
	if err != nil {
		t.Fatalf("ApplySetup failed: %v", err)
	}
	if rep.Status != "applied" || len(ran) != 3 {
		t.Fatalf("unexpected execution report %+v ran=%v", rep, ran)
	}
	if !strings.HasPrefix(ran[1], "make bright-images-pull AITOWN_REPOSITORY=example-owner/example-repo") {
		t.Fatalf("images must be verified and pulled before compose up, got %q", ran[1])
	}
	if !strings.Contains(ran[2], "compose") || !strings.Contains(ran[2], " up -d --no-build --pull never") || strings.Contains(ran[2], "--build ") || strings.HasSuffix(ran[2], "--build") {
		t.Fatalf("compose up must use pre-pulled images without --build, got %q", ran[2])
	}
	env, _ := os.ReadFile(envPath)
	if !strings.Contains(string(env), "DOCKER_GID=989\n") || !strings.Contains(string(env), "BROKER_SOCKET_GID=10001\n") || !strings.Contains(string(env), "EXTRA_SETTING=preserved") {
		t.Fatalf("nodes/bright/.env not updated as expected:\n%s", env)
	}
}

// Before the tailnet exists, Caddy cannot bind BRIGHT_TAILNET_IP:443: setup starts Headscale alone and says what to do,
// instead of failing half-way through `docker compose up`.
func TestApplySetupBrightStartsOnlyHeadscaleUntilTailnetIPExists(t *testing.T) {
	repoDir := t.TempDir()
	for _, d := range []string{"ansible", filepath.Join("nodes", "bright")} {
		if err := os.MkdirAll(filepath.Join(repoDir, d), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repoDir, "ansible", "bright.yml"), []byte("- hosts: localhost\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanSetup("bright", repoDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, env := range []string{"BRIGHT_TAILNET_IP=100.64.0.10\n", ""} {
		if err := os.WriteFile(filepath.Join(repoDir, "nodes", "bright", ".env"), []byte("AITOWN_REPOSITORY=example-owner/example-repo\n"+env), 0o600); err != nil {
			t.Fatal(err)
		}
		var ran []string
		rep, err := ApplySetup(context.Background(), SetupOptions{
			Role:            "bright",
			RepoDir:         repoDir,
			ApprovePlan:     plan.Hash,
			LookupDockerGID: func() (string, error) { return "989", nil },
			HostHasIP:       func(string) bool { return false },
			RunLocal: func(_ context.Context, _ string, name string, args ...string) error {
				ran = append(ran, name+" "+strings.Join(args, " "))
				return nil
			},
		})
		if err != nil {
			t.Fatalf("env %q: %v", env, err)
		}
		if rep.Status != StatusAwaitingTailnet || !strings.Contains(rep.Detail, "aitown provision tailnet join") {
			t.Fatalf("env %q: unexpected report %+v", env, rep)
		}
		last := ran[len(ran)-1]
		if !strings.HasPrefix(last, "docker compose") || !strings.HasSuffix(last, "up -d --no-build --pull never headscale") {
			t.Fatalf("env %q: expected headscale-only compose up, got %v", env, ran)
		}
		if !strings.HasPrefix(ran[len(ran)-2], "make bright-images-pull") {
			t.Fatalf("env %q: images must still be verified first, got %v", env, ran)
		}
	}
}

func TestProvisionReportsAwaitingTailnet(t *testing.T) {
	cfg := config.ExampleConfig()
	repoDir := t.TempDir()
	plan, err := PlanProvision("bright", cfg, repoDir)
	if err != nil {
		t.Fatal(err)
	}
	client := sshx.NewClient(cfg)
	client.RunCmd = func(context.Context, string, []string, io.Reader) (string, string, error) {
		return "{\n  \"status\": \"awaiting-tailnet\"\n}\n", "", nil
	}
	rep, err := Run(context.Background(), ProvisionOptions{Target: "bright", RepoDir: repoDir, Config: cfg, ApprovePlan: plan.Hash, SSH: client})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Status != StatusAwaitingTailnet || !strings.Contains(rep.Detail, "BRIGHT_TAILNET_IP") {
		t.Fatalf("unexpected report %+v", rep)
	}
	if n := strings.Count(rep.RemoteOutput["bright"], "\n") + 1; n > remoteOutputLines {
		t.Fatalf("remote output keeps %d lines, want at most %d", n, remoteOutputLines)
	}
}

func TestApplySetupBrightFailsClosedWithoutVerifiedImages(t *testing.T) {
	repoDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repoDir, "ansible"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "ansible", "bright.yml"), []byte("- hosts: localhost\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanSetup("bright", repoDir)
	if err != nil {
		t.Fatal(err)
	}
	run := func(failMake bool, ran *[]string) func(context.Context, string, string, ...string) error {
		return func(_ context.Context, _ string, name string, args ...string) error {
			*ran = append(*ran, name+" "+strings.Join(args, " "))
			if failMake && name == "make" {
				return errors.New("cosign verify failed")
			}
			return nil
		}
	}
	base := SetupOptions{Role: "bright", RepoDir: repoDir, ApprovePlan: plan.Hash, LookupDockerGID: func() (string, error) { return "989", nil }}

	// No AITOWN_REPOSITORY: nothing but ansible may run.
	t.Setenv("AITOWN_REPOSITORY", "")
	var ran []string
	opts := base
	opts.RunLocal = run(false, &ran)
	if _, err := ApplySetup(context.Background(), opts); err == nil || !strings.Contains(err.Error(), "AITOWN_REPOSITORY") {
		t.Fatalf("expected AITOWN_REPOSITORY error, got %v", err)
	}
	for _, c := range ran {
		if strings.HasPrefix(c, "docker") {
			t.Fatalf("docker must not run without verified images: %v", ran)
		}
	}

	// Verification failure: compose up must never run.
	t.Setenv("AITOWN_REPOSITORY", "example-owner/example-repo")
	ran = nil
	opts.RunLocal = run(true, &ran)
	if _, err := ApplySetup(context.Background(), opts); err == nil {
		t.Fatal("expected verification failure to abort setup")
	}
	for _, c := range ran {
		if strings.HasPrefix(c, "docker") {
			t.Fatalf("compose up ran after failed verification: %v", ran)
		}
	}
}

func TestEnsureBrightRuntimeEnv(t *testing.T) {
	gid := func(v string) func() (string, error) { return func() (string, error) { return v, nil } }
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "nodes", "bright"), 0o750); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "nodes", "bright", ".env")

	// Created when absent, with a private mode.
	changed, err := EnsureBrightRuntimeEnv(dir, gid("999"))
	if err != nil || !changed {
		t.Fatalf("create: changed=%v err=%v", changed, err)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", st.Mode().Perm())
	}
	// Idempotent.
	if changed, err := EnsureBrightRuntimeEnv(dir, gid("999")); err != nil || changed {
		t.Fatalf("second run: changed=%v err=%v", changed, err)
	}
	// Stale GID rewritten (once), commented placeholder and secrets preserved, custom broker GID kept.
	seed := "# DOCKER_GID=1\nPRESERVED_VALUE=abc\nDOCKER_GID=1\nDOCKER_GID=2\nBROKER_SOCKET_GID=20000\n"
	if err := os.WriteFile(path, []byte(seed), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureBrightRuntimeEnv(dir, gid("988")); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	want := "# DOCKER_GID=1\nPRESERVED_VALUE=abc\nDOCKER_GID=988\nBROKER_SOCKET_GID=20000\n"
	if string(got) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o640 {
		t.Fatalf("existing mode must be preserved, got %v", st.Mode().Perm())
	}
	// The broker socket group must never equal the docker group.
	if _, err := EnsureBrightRuntimeEnv(dir, gid("20000")); err == nil {
		t.Fatal("expected error when DOCKER_GID equals BROKER_SOCKET_GID")
	}
	if _, err := EnsureBrightRuntimeEnv(dir, gid("abc")); err == nil {
		t.Fatal("expected error for a non-numeric gid")
	}
	if _, err := EnsureBrightRuntimeEnv(dir, func() (string, error) { return "", errors.New("no docker group") }); err == nil {
		t.Fatal("expected lookup failure to propagate")
	}
}

func TestProvisionDryRunAndRemoteExecution(t *testing.T) {
	cfg := config.ExampleConfig()
	repoDir := t.TempDir()
	plan, err := PlanProvision("bright", cfg, repoDir)
	if err != nil {
		t.Fatal(err)
	}

	var cmds []string
	client := sshx.NewClient(cfg)
	client.RunCmd = func(_ context.Context, _ string, args []string, _ io.Reader) (string, string, error) {
		cmds = append(cmds, args[len(args)-1])
		return `{"status":"applied"}`, "", nil
	}

	rep, err := Run(context.Background(), ProvisionOptions{
		Target:      "bright",
		RepoDir:     repoDir,
		Config:      cfg,
		ApprovePlan: plan.Hash,
		SSH:         client,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if rep.Status != "applied" || len(cmds) != 1 {
		t.Fatalf("expected Bright SSH run, got cmds=%v", cmds)
	}
	if !strings.Contains(cmds[0], "--repo /opt/aitown ") {
		t.Fatalf("expected --repo /opt/aitown (config.RemoteRepoDir) in remote setup commands, got %v", cmds)
	}
}

func TestPlanSetupHashIndependentOfRepoDir(t *testing.T) {
	dirA := filepath.Join(t.TempDir(), "workstation", "riseon.aitown")
	dirB := filepath.Join(t.TempDir(), "opt", "aitown", "repo")
	for _, role := range []string{"bright"} {
		pA, err := PlanSetup(role, dirA)
		if err != nil {
			t.Fatal(err)
		}
		pB, err := PlanSetup(role, dirB)
		if err != nil {
			t.Fatal(err)
		}
		if pA.Hash == "" || pA.Hash != pB.Hash {
			t.Fatalf("role %s plan hash drifted across paths: %q vs %q", role, pA.Hash, pB.Hash)
		}
	}
}

func TestRenderBrightHeadscaleConfig(t *testing.T) {
	repoDir := t.TempDir()
	hsDir := filepath.Join(repoDir, "nodes", "bright", "headscale")
	if err := os.MkdirAll(hsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tmpl := "server_url: https://headscale.${DOMAIN}\nextra:\n  - bright.${INTERNAL_DOMAIN} -> ${BRIGHT_TAILNET_IP}\n  - handover.${INTERNAL_DOMAIN} -> ${HANDOVER_TAILNET_IP}\n"
	if err := os.WriteFile(filepath.Join(hsDir, "config.yaml.tmpl"), []byte(tmpl), 0o644); err != nil {
		t.Fatal(err)
	}
	envBody := "DOMAIN=factory.invalid\nINTERNAL_DOMAIN='corp.factory.invalid'\nBRIGHT_TAILNET_IP=100.64.0.11\nHANDOVER_TAILNET_IP=100.64.0.22\n"
	if err := os.WriteFile(filepath.Join(repoDir, "nodes", "bright", ".env"), []byte(envBody), 0o600); err != nil {
		t.Fatal(err)
	}
	dest, err := RenderBrightHeadscaleConfig(repoDir)
	if err != nil {
		t.Fatalf("RenderBrightHeadscaleConfig failed: %v", err)
	}
	raw, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	txt := string(raw)
	if strings.Contains(txt, "${") {
		t.Fatalf("unexpanded placeholder in %s:\n%s", dest, txt)
	}
	if !strings.Contains(txt, "https://headscale.factory.invalid") || !strings.Contains(txt, "100.64.0.22") {
		t.Fatalf("unexpected rendered config:\n%s", txt)
	}
}

func TestHostInitDryRunUsesUnifiedSudoersAndValidatesAdmin(t *testing.T) {
	if _, err := HostInit(context.Background(), HostInitOptions{
		Target: sshx.TargetBright,
		Admin:  "ops;rm",
		PubKey: "ssh-ed25519 AAAA test",
		DryRun: true,
	}); err == nil {
		t.Fatal("expected error for invalid admin username")
	}
	script, err := HostInit(context.Background(), HostInitOptions{
		Target: sshx.TargetBright,
		PubKey: "ssh-ed25519 AAAA test",
		DryRun: true,
	})
	if err != nil {
		t.Fatalf("HostInit dry-run failed: %v", err)
	}
	if strings.Contains(script, "/etc/sudoers.d/90-") || !strings.Contains(script, "/etc/sudoers.d/ops") {
		t.Fatalf("expected unified /etc/sudoers.d/ops path, got:\n%s", script)
	}
}

func TestPreflightReportsMissingAndValidConfig(t *testing.T) {
	tmp := t.TempDir()
	keyPath := filepath.Join(tmp, "id_ed25519")
	if err := os.WriteFile(keyPath, []byte("dummy"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.ExampleConfig()
	cfg.SSH.KeyPath = keyPath
	cfgPath := filepath.Join(tmp, "config.yaml")
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	rep := Preflight(context.Background(), cfgPath, func(file string) (string, error) {
		return "/usr/bin/" + file, nil
	})
	if !rep.Ready {
		t.Fatalf("expected preflight ready, got %+v", rep)
	}

	missingTS := Preflight(context.Background(), cfgPath, func(file string) (string, error) {
		if file == "tailscale" {
			return "", errors.New("not found")
		}
		return "/usr/bin/" + file, nil
	})
	if missingTS.Ready {
		t.Fatalf("expected preflight to fail without tailscale, got %+v", missingTS)
	}
	foundTS := false
	for _, c := range missingTS.Checks {
		if c.Name == "bin:tailscale" {
			foundTS = true
			if !c.Required || c.OK {
				t.Fatalf("unexpected bin:tailscale check %+v", c)
			}
		}
	}
	if !foundTS {
		t.Fatalf("missing bin:tailscale check in %+v", missingTS.Checks)
	}
}

func TestPreflightProviderTokenIsAdvisoryAndNeverRevealed(t *testing.T) {
	tmp := t.TempDir()
	keyPath := filepath.Join(tmp, "id_ed25519")
	if err := os.WriteFile(keyPath, []byte("dummy"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.ExampleConfig()
	cfg.SSH.KeyPath = keyPath
	cfgPath := filepath.Join(tmp, "config.yaml")
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOSTINGER_API_TOKEN", "")
	look := func(file string) (string, error) { return "/usr/bin/" + file, nil }
	find := func(rep PreflightReport) CheckResult {
		for _, c := range rep.Checks {
			if c.Name == "provider_token" {
				return c
			}
		}
		t.Fatal("provider_token check missing")
		return CheckResult{}
	}

	rep := Preflight(context.Background(), cfgPath, look)
	missing := find(rep)
	if missing.OK || missing.Required || !rep.Ready || !strings.Contains(missing.Detail, "HOSTINGER_API_TOKEN") {
		t.Fatalf("a missing token must warn without blocking the bring-up: %+v ready=%v", missing, rep.Ready)
	}

	const secret = "tok-secret-value"
	t.Setenv("HOSTINGER_API_TOKEN", secret)
	if env := find(Preflight(context.Background(), cfgPath, look)); !env.OK || !strings.Contains(env.Detail, "environment variable") || strings.Contains(env.Detail, secret) {
		t.Fatalf("the environment must win and stay hidden: %+v", env)
	}

	cfg.Provider.Name = "generic"
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOSTINGER_API_TOKEN", "")
	if other := find(Preflight(context.Background(), cfgPath, look)); !other.OK {
		t.Fatalf("a provider without an API needs no token: %+v", other)
	}
}

func TestApplySetupBrightRecreatesCaddyWhenCaddyfileChanges(t *testing.T) {
	repoDir := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(repoDir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("ansible/bright.yml", "- hosts: localhost\n")
	write("nodes/bright/.env", "AITOWN_REPOSITORY=example-owner/example-repo\nBRIGHT_TAILNET_IP=100.64.0.1\n")
	write("nodes/bright/caddy/Caddyfile", "hermes.internal.example.com {\n\treverse_proxy aitown-hermes:9119\n}\n")

	plan, err := PlanSetup("bright", repoDir)
	if err != nil {
		t.Fatal(err)
	}

	var dockerCmds []string
	apply := func(onHost bool) error {
		t.Helper()
		dockerCmds = nil
		_, err := ApplySetup(context.Background(), SetupOptions{
			Role:            "bright",
			RepoDir:         repoDir,
			ApprovePlan:     plan.Hash,
			LookupDockerGID: func() (string, error) { return "989", nil },
			HostHasIP:       func(ip string) bool { return onHost && ip == "100.64.0.1" },
			RunLocal: func(_ context.Context, _ string, name string, args ...string) error {
				if name == "docker" {
					dockerCmds = append(dockerCmds, strings.Join(args, " "))
				}
				return nil
			},
		})
		return err
	}
	hasForceRecreateCaddy := func() bool {
		for _, c := range dockerCmds {
			if strings.Contains(c, "--force-recreate caddy") {
				return true
			}
		}
		return false
	}

	markerPath := filepath.Join(repoDir, "nodes", "bright", "caddy", caddyAppliedFile)

	// 1. While awaiting tailnet, caddy must NOT be recreated and Caddyfile.applied must NOT be created.
	if err := apply(false); err != nil {
		t.Fatalf("awaiting tailnet apply failed: %v", err)
	}
	if hasForceRecreateCaddy() {
		t.Fatalf("caddy recreated while awaiting tailnet: %v", dockerCmds)
	}
	if _, err := os.Stat(markerPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no %s while awaiting tailnet, got err=%v", caddyAppliedFile, err)
	}

	// 2. Once BRIGHT_TAILNET_IP is present, first run force-recreates caddy and writes Caddyfile.applied.
	if err := apply(true); err != nil {
		t.Fatalf("first tailnet apply failed: %v", err)
	}
	if !hasForceRecreateCaddy() {
		t.Fatalf("expected --force-recreate caddy on first run, got %v", dockerCmds)
	}
	if _, err := os.Stat(markerPath); err != nil {
		t.Fatalf("expected %s to exist after apply: %v", caddyAppliedFile, err)
	}

	// 3. Second run with unchanged Caddyfile does NOT force-recreate caddy.
	if err := apply(true); err != nil {
		t.Fatalf("second apply failed: %v", err)
	}
	if hasForceRecreateCaddy() {
		t.Fatalf("unexpected --force-recreate caddy on unchanged Caddyfile: %v", dockerCmds)
	}

	// 4. After editing Caddyfile, third run force-recreates caddy again.
	write("nodes/bright/caddy/Caddyfile", "hermes.internal.example.com {\n\ttls {\n\t\tresolvers 1.1.1.1 9.9.9.9\n\t}\n\treverse_proxy aitown-hermes:9119\n}\n")
	if err := apply(true); err != nil {
		t.Fatalf("third apply failed: %v", err)
	}
	if !hasForceRecreateCaddy() {
		t.Fatalf("expected --force-recreate caddy after editing Caddyfile, got %v", dockerCmds)
	}
}
