package tunnel

import (
	"slices"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

func TestDefaultForwardsAndBuildSSHArgs(t *testing.T) {
	cfg := config.ExampleConfig()
	all := DefaultForwards(cfg)
	if len(all) < 6 {
		t.Fatalf("expected Hub + Spoke forwards, got %d", len(all))
	}

	hubOnly, err := FilterForwards(all, "hub")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range hubOnly {
		if f.Target != sshx.TargetHub {
			t.Fatalf("expected only hub forwards, got %+v", f)
		}
	}

	client := sshx.NewClient(cfg)
	args, err := BuildSSHArgs(client, sshx.TargetSpoke, all)
	if err != nil {
		t.Fatalf("BuildSSHArgs failed: %v", err)
	}
	if !slices.Contains(args, "-N") || !slices.Contains(args, "ExitOnForwardFailure=yes") {
		t.Fatalf("missing -N or ExitOnForwardFailure in args: %v", args)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "127.0.0.1:3000:127.0.0.1:3000") || !strings.Contains(joined, "StrictHostKeyChecking=yes") {
		t.Fatalf("unexpected SSH forward flags: %s", joined)
	}
}
