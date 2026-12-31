package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/nodeinstall"
)

func TestNodeInstallCommandDispatchesBrightAndHandover(t *testing.T) {
	origBright := runInstallBright
	origHO := runInstallHandover
	defer func() {
		runInstallBright = origBright
		runInstallHandover = origHO
		nodeConfigDir = ""
		nodeRestore = false
		nodeNonInteractive = false
	}()

	var gotBrightOpts nodeinstall.InstallOptions
	runInstallBright = func(ctx context.Context, opts nodeinstall.InstallOptions) (*nodeinstall.InstallResult, error) {
		gotBrightOpts = opts
		return &nodeinstall.InstallResult{
			Server:      "bright",
			Mode:        "new",
			Duration:    12 * time.Second,
			TailnetIP:   "100.64.0.1",
			ManualSteps: []string{"Sign Claude CLI in"},
		}, nil
	}
	var gotHOOpts nodeinstall.InstallOptions
	runInstallHandover = func(ctx context.Context, opts nodeinstall.InstallOptions) (*nodeinstall.InstallResult, error) {
		gotHOOpts = opts
		return &nodeinstall.InstallResult{
			Server:    "handover",
			Mode:      "new",
			Duration:  8 * time.Second,
			TailnetIP: "100.64.0.3",
		}, nil
	}

	var out bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetArgs([]string{"node", "install", "bright", "--config-dir", "/tmp/br", "--non-interactive"})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("bright install command failed: %v", err)
	}
	if gotBrightOpts.ConfigDir != "/tmp/br" || gotBrightOpts.Server != "bright" {
		t.Fatalf("unexpected bright opts: %+v", gotBrightOpts)
	}
	if !strings.Contains(out.String(), "Sign Claude CLI in") {
		t.Fatalf("expected manual steps in output, got: %s", out.String())
	}

	out.Reset()
	rootCmd.SetArgs([]string{"node", "install", "handover", "--config-dir", "/tmp/ho", "--non-interactive"})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("handover install command failed: %v", err)
	}
	if gotHOOpts.ConfigDir != "/tmp/ho" || gotHOOpts.Server != "handover" {
		t.Fatalf("unexpected handover opts: %+v", gotHOOpts)
	}
	if !strings.Contains(out.String(), "100.64.0.3") {
		t.Fatalf("expected tailnet IP in output, got: %s", out.String())
	}
}

func TestNodeSecretsCommandReportsNamesOnly(t *testing.T) {
	orig := runSetupSecrets
	defer func() {
		runSetupSecrets = orig
		nodeConfigDir = ""
		nodeNonInteractive = false
	}()
	runSetupSecrets = func(ctx context.Context, opts nodeinstall.SecretsOptions) (nodeinstall.SecretsResult, error) {
		return nodeinstall.SecretsResult{
			Path:              "/tmp/ho/secrets.enc.yml",
			Generated:         []string{"handover_sops_age_key"},
			ReusedFromSibling: []string{"handover_metrics_token"},
			NodeAgePublicKey:  "age1testpublickey",
		}, nil
	}
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetArgs([]string{"node", "secrets", "handover", "--config-dir", "/tmp/ho", "--non-interactive"})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("node secrets failed: %v", err)
	}
	s := out.String()
	for _, want := range []string{"handover_sops_age_key", "handover_metrics_token", "age1testpublickey"} {
		if !strings.Contains(s, want) {
			t.Errorf("expected %q in output, got:\n%s", want, s)
		}
	}
}
