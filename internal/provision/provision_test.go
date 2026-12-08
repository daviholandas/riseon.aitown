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
