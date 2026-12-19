package tunnel

import (
	"context"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

// TestHelperSSH stands in for `ssh -N -L 127.0.0.1:LOCAL:REMOTE ...`: it listens on LOCAL until it is killed.
func TestHelperSSH(t *testing.T) {
	if os.Getenv("TUNNEL_HELPER_SSH") != "1" {
		return
	}
	args := os.Args
	for i, a := range args {
		if a == "-L" && i+1 < len(args) {
			parts := strings.Split(args[i+1], ":")
			ln, err := net.Listen("tcp", net.JoinHostPort(parts[0], parts[1]))
			if err != nil {
				os.Exit(3)
			}
			defer ln.Close()
			if os.Getenv("TUNNEL_HELPER_FAIL") == "1" {
				os.Stderr.WriteString("Permission denied (publickey)")
				os.Exit(255)
			}
			time.Sleep(time.Minute)
			os.Exit(0)
		}
	}
	os.Exit(4)
}

func fakeSSH(t *testing.T, fail bool) *[][]string {
	t.Helper()
	var calls [][]string
	old := startSSH
	t.Cleanup(func() { startSSH = old })
	startSSH = func(ctx context.Context, args []string) *exec.Cmd {
		calls = append(calls, args)
		cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestHelperSSH$", "--"}, args...)...)
		cmd.Env = append(os.Environ(), "TUNNEL_HELPER_SSH=1")
		if fail {
			cmd.Env = append(cmd.Env, "TUNNEL_HELPER_FAIL=1")
		}
		return cmd
	}
	return &calls
}

func inspectClient(t *testing.T) *sshx.Client {
	t.Helper()
	client := sshx.NewClient(config.ExampleConfig())
	client.RunCmd = func(_ context.Context, _ string, args []string, _ io.Reader) (string, string, error) {
		cmd := args[len(args)-1]
		if !strings.Contains(cmd, "aitown-housekeeper-api") || !strings.Contains(cmd, "aitown-housekeeper-ops-net") {
			t.Fatalf("unexpected docker inspect command: %s", cmd)
		}
		return "/aitown-housekeeper-api=172.30.0.9\n", "", nil
	}
	return client
}

func TestOpenHubForwardTargetsTheContainerAddressAndClosesTheTunnel(t *testing.T) {
	calls := fakeSSH(t, false)
	addr, cleanup, err := OpenHubForward(context.Background(), inspectClient(t), HousekeeperAPIForward(), 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(addr, "127.0.0.1:") {
		t.Fatalf("forward must be loopback only, got %s", addr)
	}
	joined := strings.Join((*calls)[0], " ")
	if !strings.Contains(joined, "-L "+addr+":172.30.0.9:8080") || !strings.Contains(joined, "StrictHostKeyChecking=yes") || !strings.Contains(joined, "-N") {
		t.Fatalf("unexpected ssh args: %s", joined)
	}
	cleanup()
	if c, dErr := net.DialTimeout("tcp", addr, 300*time.Millisecond); dErr == nil {
		_ = c.Close()
		t.Fatal("tunnel must be closed after cleanup")
	}
}

func TestOpenHubForwardReportsSSHFailure(t *testing.T) {
	fakeSSH(t, true)
	_, _, err := OpenHubForward(context.Background(), inspectClient(t), HousekeeperAPIForward(), 10*time.Second)
	if err == nil || !strings.Contains(err.Error(), "Permission denied") {
		t.Fatalf("expected the ssh failure to surface, got %v", err)
	}
}

func TestOpenHubForwardRejectsNonHubContainerForwards(t *testing.T) {
	if _, _, err := OpenHubForward(context.Background(), inspectClient(t), Forward{Target: sshx.TargetSpoke}, time.Second); err == nil {
		t.Fatal("a spoke forward must be rejected")
	}
}
