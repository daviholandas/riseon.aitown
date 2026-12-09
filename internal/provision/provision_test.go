package provision

import (
	"context"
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
	if err := os.WriteFile(filepath.Join(ansDir, "hub.yml"), []byte("- hosts: localhost\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	p1, err := PlanSetup("hub", repoDir)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := PlanSetup("hub", repoDir)
	if err != nil {
		t.Fatal(err)
	}
	if p1.Hash == "" || p1.Hash != p2.Hash {
		t.Fatalf("expected deterministic non-empty plan hash, got %q vs %q", p1.Hash, p2.Hash)
	}

	if _, err := ApplySetup(context.Background(), SetupOptions{
		Role:        "hub",
		RepoDir:     repoDir,
		ApprovePlan: "wrong-hash",
	}); err == nil {
		t.Fatal("expected error for invalid approval hash")
	}

	var ran []string
	rep, err := ApplySetup(context.Background(), SetupOptions{
		Role:        "hub",
		RepoDir:     repoDir,
		ApprovePlan: p1.Hash,
		RunLocal: func(_ context.Context, _ string, name string, args ...string) error {
			ran = append(ran, name+" "+strings.Join(args, " "))
			return nil
		},
	})
	if err != nil {
		t.Fatalf("ApplySetup failed: %v", err)
	}
	if rep.Status != "applied" || len(ran) != 2 {
		t.Fatalf("unexpected execution report %+v ran=%v", rep, ran)
	}
}

func TestProvisionDryRunAndRemoteExecution(t *testing.T) {
	cfg := config.ExampleConfig()
	repoDir := t.TempDir()
	plan, err := PlanProvision("all", cfg, repoDir)
	if err != nil {
		t.Fatal(err)
	}

	var cmds []string
	client := sshx.NewClient(cfg)
	client.RunCmd = func(_ context.Context, _ string, args []string, _ io.Reader) (string, string, error) {
		cmds = append(cmds, args[len(args)-1])
		return "ok", "", nil
	}

	rep, err := Run(context.Background(), ProvisionOptions{
		Target:      "all",
		RepoDir:     repoDir,
		Config:      cfg,
		ApprovePlan: plan.Hash,
		SSH:         client,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if rep.Status != "applied" || len(cmds) != 2 {
		t.Fatalf("expected hub+spoke SSH runs, got cmds=%v", cmds)
	}
	if !strings.Contains(cmds[0], "--repo /opt/aitown/repo") || !strings.Contains(cmds[1], "--repo /opt/aitown/repo") {
		t.Fatalf("expected --repo /opt/aitown/repo in remote setup commands, got %v", cmds)
	}
}

func TestPlanSetupHashIndependentOfRepoDir(t *testing.T) {
	dirA := filepath.Join(t.TempDir(), "workstation", "riseon.aitown")
	dirB := filepath.Join(t.TempDir(), "opt", "aitown", "repo")
	for _, role := range []string{"hub", "spoke"} {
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

func TestRenderHubHeadscaleConfig(t *testing.T) {
	repoDir := t.TempDir()
	hsDir := filepath.Join(repoDir, "hub", "headscale")
	if err := os.MkdirAll(hsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tmpl := "server_url: https://headscale.${DOMAIN}\nextra:\n  - hub.${INTERNAL_DOMAIN} -> ${HUB_TAILNET_IP}\n  - spoke.${INTERNAL_DOMAIN} -> ${SPOKE_TAILNET_IP}\n"
	if err := os.WriteFile(filepath.Join(hsDir, "config.yaml.tmpl"), []byte(tmpl), 0o644); err != nil {
		t.Fatal(err)
	}
	envBody := "DOMAIN=factory.invalid\nINTERNAL_DOMAIN='corp.factory.invalid'\nHUB_TAILNET_IP=100.64.0.11\nSPOKE_TAILNET_IP=100.64.0.22\n"
	if err := os.WriteFile(filepath.Join(repoDir, "hub", ".env"), []byte(envBody), 0o600); err != nil {
		t.Fatal(err)
	}
	dest, err := RenderHubHeadscaleConfig(repoDir)
	if err != nil {
		t.Fatalf("RenderHubHeadscaleConfig failed: %v", err)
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

func TestRenderSpokeGitOps(t *testing.T) {
	repoDir := t.TempDir()
	outDir := t.TempDir()
	for _, rel := range []string{
		"spoke/policies/namespaces.yaml",
		"spoke/clusters/main/root-application.yaml",
		"spoke/clusters/main/forge/forgejo.yaml",
		"spoke/clusters/main/products/applicationsets.yaml",
	} {
		full := filepath.Join(repoDir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		var body string
		switch filepath.Base(rel) {
		case "namespaces.yaml":
			body = "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: forge\n"
		case "root-application.yaml":
			body = "spec:\n  source:\n    repoURL: https://github.com/daviholandas/riseon.aitown.git\n    targetRevision: main\n    path: spoke/clusters/main\n"
		case "applicationsets.yaml":
			body = "spec:\n  generators:\n    - git:\n        repoURL: https://github.com/daviholandas/riseon.aitown.git\n        revision: main\n  template:\n    spec:\n      source:\n        repoURL: https://github.com/daviholandas/riseon.aitown.git\n        targetRevision: main\n"
		default:
			body = "DOMAIN: forge.internal.example.com\nPUBLIC: app-demo.example.com\n"
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	rep, err := RenderSpokeGitOps(GitOpsRenderOptions{
		RepoDir: repoDir,
		OutDir:  outDir,
		Domain:  "demo.invalid",
		RepoURL: "https://github.com/example-org/demo-live.git",
	})
	if err != nil {
		t.Fatalf("RenderSpokeGitOps failed: %v", err)
	}
	if len(rep.FilesWritten) != 4 {
		t.Fatalf("expected 4 written files, got %v", rep.FilesWritten)
	}
	forgeRaw, err := os.ReadFile(filepath.Join(outDir, "spoke/clusters/main/forge/forgejo.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(forgeRaw), "example.com") {
		t.Fatalf("expected zero example.com in rendered forgejo.yaml, got:\n%s", string(forgeRaw))
	}
	if !strings.Contains(string(forgeRaw), "forge.internal.demo.invalid") || !strings.Contains(string(forgeRaw), "app-demo.demo.invalid") {
		t.Fatalf("unexpected rendered domains:\n%s", string(forgeRaw))
	}
	rootRaw, err := os.ReadFile(filepath.Join(outDir, "spoke/clusters/main/root-application.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rootRaw), "https://github.com/example-org/demo-live.git") {
		t.Fatalf("expected rewritten repoURL in root-application.yaml, got:\n%s", string(rootRaw))
	}
	appSetRaw, err := os.ReadFile(filepath.Join(outDir, "spoke/clusters/main/products/applicationsets.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(appSetRaw), "daviholandas") || strings.Count(string(appSetRaw), "https://github.com/example-org/demo-live.git") != 2 {
		t.Fatalf("product ApplicationSets must follow the private overlay repoURL (generator and template), got:\n%s", string(appSetRaw))
	}
}

func TestHostInitDryRunUsesUnifiedSudoersAndValidatesAdmin(t *testing.T) {
	if _, err := HostInit(context.Background(), HostInitOptions{
		Target: sshx.TargetHub,
		Admin:  "ops;rm",
		PubKey: "ssh-ed25519 AAAA test",
		DryRun: true,
	}); err == nil {
		t.Fatal("expected error for invalid admin username")
	}
	script, err := HostInit(context.Background(), HostInitOptions{
		Target: sshx.TargetHub,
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
}
