package tunnel

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

// HousekeeperAPIForward is the forward to the Factory Housekeeper defect API (ADR-0013). The API is never
// published: it listens only on the Hub's Docker networks, so, exactly like the Hermes and Komodo dashboards, the
// forward targets the container's address on a Docker network the Hub host itself can route to
// (`aitown-housekeeper-ops-net`, which joins the API with the poller and scheduler), discovered by a read-only
// `docker inspect` over the same pinned SSH connection. It is deliberately not part of DefaultForwards: the
// Housekeeper is opt-in and `aitown tunnel` must not fail on a Hub that does not run it.
func HousekeeperAPIForward() Forward {
	return Forward{
		Name:            "housekeeper-api",
		Target:          sshx.TargetHub,
		RemotePort:      8080,
		DockerContainer: "aitown-housekeeper-api",
		DockerNetwork:   "aitown-housekeeper-ops-net",
	}
}

// startSSH builds the ssh process of OpenHubForward; tests replace it.
var startSSH = func(ctx context.Context, args []string) *exec.Cmd {
	return exec.CommandContext(ctx, "ssh", args...)
}

// OpenHubForward opens one short-lived, pinned SSH port-forward from a free loopback port to a Hub Docker
// container (f.DockerContainer on f.DockerNetwork, f.RemotePort) and returns the loopback address ("127.0.0.1:port")
// once it accepts connections, plus a cleanup that closes the tunnel. f.LocalPort is ignored. It fails closed when
// the container address cannot be resolved or ssh exits before the forward is ready.
func OpenHubForward(ctx context.Context, client *sshx.Client, f Forward, readyTimeout time.Duration) (string, func(), error) {
	if client == nil {
		return "", nil, errors.New("SSH client is required")
	}
	if f.Target != sshx.TargetHub || f.DockerContainer == "" {
		return "", nil, errors.New("OpenHubForward needs a Hub forward to a Docker container")
	}
	resolveCtx, resolveCancel := context.WithTimeout(ctx, 20*time.Second)
	resolved, err := ResolveHubForwards(resolveCtx, client, []Forward{f})
	resolveCancel()
	if err != nil {
		return "", nil, err
	}
	f = resolved[0]

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, fmt.Errorf("allocate local tunnel port: %w", err)
	}
	f.LocalPort = ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	args, err := BuildSSHArgs(client, sshx.TargetHub, []Forward{f})
	if err != nil {
		return "", nil, err
	}
	fwdCtx, cancel := context.WithCancel(ctx)
	cmd := startSSH(fwdCtx, args)
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf
	if err := cmd.Start(); err != nil {
		cancel()
		return "", nil, fmt.Errorf("start SSH tunnel to %s: %w", f.Name, err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	cleanup := func() {
		cancel()
		<-exited
	}

	addr := fmt.Sprintf("127.0.0.1:%d", f.LocalPort)
	deadline := time.NewTimer(readyTimeout)
	defer deadline.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-exited:
			cancel()
			detail := strings.TrimSpace(errBuf.String())
			if detail == "" {
				detail = "ssh exited"
			}
			return "", nil, fmt.Errorf("SSH tunnel to %s failed: %s", f.Name, detail)
		case <-ctx.Done():
			cleanup()
			return "", nil, ctx.Err()
		case <-deadline.C:
			cleanup()
			return "", nil, fmt.Errorf("SSH tunnel to %s not ready after %s", f.Name, readyTimeout)
		case <-tick.C:
			if c, dErr := net.DialTimeout("tcp", addr, 200*time.Millisecond); dErr == nil {
				_ = c.Close()
				return addr, cleanup, nil
			}
		}
	}
}
