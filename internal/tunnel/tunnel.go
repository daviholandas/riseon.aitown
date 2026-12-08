// Package tunnel establishes authenticated SSH port-forwards to private Hub & Spoke web dashboards.
package tunnel

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

// Forward defines one local-to-remote TCP port-forward over SSH.
type Forward struct {
	Name       string
	Target     sshx.Target
	LocalPort  int
	RemoteHost string
	RemotePort int
}

// DefaultForwards returns loopback SSH forwards for Hub and Spoke private services.
func DefaultForwards(cfg config.Config) []Forward {
	return []Forward{
		{Name: "hermes-dashboard", Target: sshx.TargetHub, LocalPort: cfg.Ports.HermesDashboard, RemoteHost: "127.0.0.1", RemotePort: 9119},
		{Name: "komodo", Target: sshx.TargetHub, LocalPort: cfg.Ports.Komodo, RemoteHost: "127.0.0.1", RemotePort: 9120},
		{Name: "hindsight", Target: sshx.TargetHub, LocalPort: cfg.Ports.Hindsight, RemoteHost: "127.0.0.1", RemotePort: 8888},
		{Name: "argocd", Target: sshx.TargetSpoke, LocalPort: cfg.Ports.ArgoCD, RemoteHost: "127.0.0.1", RemotePort: 30080},
		{Name: "forgejo", Target: sshx.TargetSpoke, LocalPort: cfg.Ports.Forgejo, RemoteHost: "127.0.0.1", RemotePort: 3000},
		{Name: "woodpecker", Target: sshx.TargetSpoke, LocalPort: cfg.Ports.Woodpecker, RemoteHost: "127.0.0.1", RemotePort: 8000},
		{Name: "grafana", Target: sshx.TargetSpoke, LocalPort: cfg.Ports.Grafana, RemoteHost: "127.0.0.1", RemotePort: 3001},
	}
}

// FilterForwards filters forwards by target ("hub", "spoke", or "all").
func FilterForwards(all []Forward, target string) ([]Forward, error) {
	if target == "" || target == "all" {
		return all, nil
	}
	if target != "hub" && target != "spoke" {
		return nil, fmt.Errorf("invalid tunnel target %q (allowed: hub, spoke, all)", target)
	}
	var out []Forward
	for _, f := range all {
		if string(f.Target) == target {
			out = append(out, f)
		}
	}
	return out, nil
}

// BuildSSHArgs constructs hardened `-N` SSH flags forwarding the specified ports on a single target.
func BuildSSHArgs(client *sshx.Client, target sshx.Target, fwds []Forward) ([]string, error) {
	ep, err := client.EndpointFor(target)
	if err != nil {
		return nil, err
	}
	args := client.BaseArgs(ep)
	args = append(args, "-N", "-o", "ExitOnForwardFailure=yes")
	for _, f := range fwds {
		if f.Target != target || f.LocalPort <= 0 || f.RemotePort <= 0 {
			continue
		}
		args = append(args, "-L", fmt.Sprintf("127.0.0.1:%d:%s:%d", f.LocalPort, f.RemoteHost, f.RemotePort))
	}
	args = append(args, ep.User+"@"+ep.Host)
	return args, nil
}

// Run opens SSH port-forwards for target ("hub", "spoke", or "all") until SIGINT/SIGTERM or context cancellation.
func Run(ctx context.Context, client *sshx.Client, cfg config.Config, target string, out io.Writer) error {
	fwds, err := FilterForwards(DefaultForwards(cfg), target)
	if err != nil {
		return err
	}
	byTarget := map[sshx.Target][]Forward{}
	for _, f := range fwds {
		byTarget[f.Target] = append(byTarget[f.Target], f)
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	go func() {
		select {
		case <-sigCh:
			cancel()
		case <-runCtx.Done():
		}
	}()

	var wg sync.WaitGroup
	errCh := make(chan error, len(byTarget))
	for tgt, tFwds := range byTarget {
		args, bErr := BuildSSHArgs(client, tgt, tFwds)
		if bErr != nil {
			cancel()
			return bErr
		}
		if out != nil {
			for _, f := range tFwds {
				fmt.Fprintf(out, "Forwarding %-18s http://127.0.0.1:%d -> %s %s:%d\n", f.Name, f.LocalPort, tgt, f.RemoteHost, f.RemotePort)
			}
		}
		wg.Add(1)
		go func(a []string, t sshx.Target) {
			defer wg.Done()
			cmd := exec.CommandContext(runCtx, "ssh", a...)
			if cErr := cmd.Run(); cErr != nil && runCtx.Err() == nil {
				errCh <- fmt.Errorf("ssh tunnel %s: %w", t, cErr)
			}
		}(args, tgt)
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		if e != nil {
			return e
		}
	}
	return nil
}
