package readiness

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

func TestDoctorSmokeAndFormatTable(t *testing.T) {
	cfg := config.ExampleConfig()
	client := sshx.NewClient(cfg)
	client.RunCmd = func(_ context.Context, _ string, _ []string, _ io.Reader) (string, string, error) {
		return "true\n", "", nil
	}

	rep := Smoke(context.Background(), client, "all")
	if !rep.Healthy || len(rep.Probes) != 9 {
		t.Fatalf("expected healthy smoke report, got %+v", rep)
	}
	tbl := FormatTable(rep)
	if !strings.Contains(tbl, "HEALTHY") || !strings.Contains(tbl, "sandbox-broker-sock") {
		t.Fatalf("unexpected formatted status table:\n%s", tbl)
	}

	// Simulate failure on critical probe.
	client.RunCmd = func(_ context.Context, _ string, _ []string, _ io.Reader) (string, string, error) {
		return "", "connection refused", errors.New("exit 255")
	}
	bad := Doctor(context.Background(), client, "bright")
	if bad.Healthy {
		t.Fatal("expected unhealthy report on SSH error")
	}
	if strings.Contains(FormatTable(bad), "connection refused") {
		t.Fatal("remote error was disclosed")
	}
	if !strings.Contains(FormatTable(bad), "DEGRADED") {
		t.Fatal("expected DEGRADED banner")
	}
}

func TestReadinessMissingEvidence(t *testing.T) {
	client := sshx.NewClient(config.ExampleConfig())
	client.RunCmd = func(_ context.Context, _ string, _ []string, _ io.Reader) (string, string, error) {
		return "NotReady\nRunning\nprivate-data", "", nil
	}
	for _, target := range []string{"all", "bright", "handover", "invalid"} {
		rep := Smoke(context.Background(), client, target)
		if rep.Healthy || strings.Contains(FormatTable(rep), "private-data") {
			t.Fatalf("unverified %s probe passed or leaked raw output", target)
		}
	}
}

func TestReadinessPredicates(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq unavailable")
	}
	for _, tc := range []struct {
		name, filter, input string
		pass                bool
	}{
		{"healthy broker", brokerReady, `{"ok":true,"runtime":"runsc","max_concurrent":3}`, true},
		{"incorrect runtime", brokerReady, `{"ok":true,"runtime":"runc","max_concurrent":3}`, false},
		{"excess workers", brokerReady, `{"ok":true,"runtime":"runsc","max_concurrent":4}`, false},
		{"offline tailnet", tailnetReady, `{"BackendState":"Running","Self":{"Online":false},"TailscaleIPs":["fixture"]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command("bash", "-c", checkJSON("cat", tc.filter))
			cmd.Stdin = strings.NewReader(tc.input)
			out, err := cmd.CombinedOutput()
			if got := strings.TrimSpace(string(out)); (tc.pass && (got != "true" || err != nil)) || (!tc.pass && (got != "false" || err == nil)) {
				t.Fatalf("unexpected result %q (%v)", out, err)
			}
		})
	}
}
