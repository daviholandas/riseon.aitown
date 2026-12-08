package readiness

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

func TestDoctorSmokeAndFormatTable(t *testing.T) {
	cfg := config.ExampleConfig()
	client := sshx.NewClient(cfg)
	client.RunCmd = func(_ context.Context, _ string, args []string, _ io.Reader) (string, string, error) {
		cmd := args[len(args)-1]
		switch {
		case strings.Contains(cmd, "is-active"):
			return "active", "", nil
		case strings.Contains(cmd, "runsc --version"):
			return "runsc version release-2026", "", nil
		case strings.Contains(cmd, "docker ps"):
			return "aitown-hermes:Up\naitown-headscale:Up", "", nil
		case strings.Contains(cmd, "get nodes"):
			return "spoke-1   Ready   control-plane", "", nil
		case strings.Contains(cmd, "get pods"):
			return "pod-0   1/1   Running", "", nil
		case strings.Contains(cmd, "test -S"):
			return "ok", "", nil
		default:
			return "ok", "", nil
		}
	}

	rep := Smoke(context.Background(), client, "all")
	if !rep.Healthy || len(rep.Probes) < 10 {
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
	bad := Doctor(context.Background(), client, "hub")
	if bad.Healthy {
		t.Fatal("expected unhealthy report on SSH error")
	}
	if !strings.Contains(FormatTable(bad), "DEGRADED") {
		t.Fatal("expected DEGRADED banner")
	}
}
