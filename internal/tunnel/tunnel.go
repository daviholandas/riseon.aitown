// Package tunnel establishes authenticated SSH port-forwards to private Hub & Spoke web dashboards.
package tunnel

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

var (
	reDockerName  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
	reK8sNS       = regexp.MustCompile(`^[a-z0-9-]+$`)
	reK8sResource = regexp.MustCompile(`^svc/[a-z0-9-]+$`)
)

// Forward defines one local-to-remote TCP port-forward over SSH.
type Forward struct {
	Name            string
	Target          sshx.Target
	LocalPort       int
	RemoteHost      string
	RemotePort      int
	DockerContainer string
	DockerNetwork   string
	K8sNamespace    string
	K8sResource     string
	K8sPort         int
}

// DefaultForwards returns loopback SSH forwards for Hub and Spoke private services.
func DefaultForwards(cfg config.Config) []Forward {
	return []Forward{
		{
			Name:            "hermes-dashboard",
			Target:          sshx.TargetHub,
			LocalPort:       cfg.Ports.HermesDashboard,
			RemoteHost:      "127.0.0.1",
			RemotePort:      9119,
			DockerContainer: "aitown-hermes",
			DockerNetwork:   "aitown-hub_internal-net",
		},
		{
			Name:            "komodo",
			Target:          sshx.TargetHub,
			LocalPort:       cfg.Ports.Komodo,
			RemoteHost:      "127.0.0.1",
			RemotePort:      9120,
			DockerContainer: "aitown-komodo-core",
			DockerNetwork:   "aitown-hub_internal-net",
		},
		{
			Name:         "argocd",
			Target:       sshx.TargetSpoke,
			LocalPort:    cfg.Ports.ArgoCD,
			RemoteHost:   "127.0.0.1",
			RemotePort:   18080,
			K8sNamespace: "argocd",
			K8sResource:  "svc/argocd-server",
			K8sPort:      80,
		},
		{
			Name:         "forgejo",
			Target:       sshx.TargetSpoke,
			LocalPort:    cfg.Ports.Forgejo,
			RemoteHost:   "127.0.0.1",
			RemotePort:   13000,
			K8sNamespace: "forge",
			K8sResource:  "svc/forgejo-http",
			K8sPort:      3000,
		},
		{
			Name:         "woodpecker",
			Target:       sshx.TargetSpoke,
			LocalPort:    cfg.Ports.Woodpecker,
			RemoteHost:   "127.0.0.1",
			RemotePort:   18000,
			K8sNamespace: "ci",
			K8sResource:  "svc/woodpecker-server",
			K8sPort:      80,
		},
		{
			Name:         "grafana",
			Target:       sshx.TargetSpoke,
			LocalPort:    cfg.Ports.Grafana,
			RemoteHost:   "127.0.0.1",
			RemotePort:   13001,
			K8sNamespace: "monitoring",
			K8sResource:  "svc/victoria-metrics-grafana",
			K8sPort:      80,
		},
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

// ResolveHubForwards discovers the internal Docker network IPs of Hub containers
// in a single read-only SSH docker inspect call and validates each address fail-closed.
func ResolveHubForwards(ctx context.Context, client *sshx.Client, fwds []Forward) ([]Forward, error) {
	resolved := slices.Clone(fwds)
	byNet := make(map[string][]string)
	seen := make(map[string]map[string]bool)
	for _, f := range resolved {
		if f.Target != sshx.TargetHub || f.DockerContainer == "" {
			continue
		}
		if !reDockerName.MatchString(f.DockerContainer) {
			return nil, fmt.Errorf("invalid hub container name %q", f.DockerContainer)
		}
		if !reDockerName.MatchString(f.DockerNetwork) {
			return nil, fmt.Errorf("invalid hub docker network %q", f.DockerNetwork)
		}
		if seen[f.DockerNetwork] == nil {
			seen[f.DockerNetwork] = make(map[string]bool)
		}
		if !seen[f.DockerNetwork][f.DockerContainer] {
			seen[f.DockerNetwork][f.DockerContainer] = true
			byNet[f.DockerNetwork] = append(byNet[f.DockerNetwork], f.DockerContainer)
		}
	}
	if len(byNet) == 0 {
		return resolved, nil
	}
	if client == nil {
		return nil, errors.New("SSH client is required")
	}

	nets := make([]string, 0, len(byNet))
	for n := range byNet {
		nets = append(nets, n)
	}
	sort.Strings(nets)

	type netContainerKey struct {
		net, name string
	}
	ipByKey := make(map[netContainerKey]string)
	for _, network := range nets {
		containers := byNet[network]
		sort.Strings(containers)
		tmpl := fmt.Sprintf(`{{.Name}}={{with (index .NetworkSettings.Networks %q)}}{{.IPAddress}}{{end}}`, network)
		cmd := "sudo -n docker inspect -f '" + tmpl + "' " + strings.Join(containers, " ")
		out, err := client.Run(ctx, sshx.TargetHub, cmd)
		if err != nil {
			return nil, fmt.Errorf("inspect hub containers on %s: %w", network, err)
		}
		for _, line := range strings.Split(out, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			rawName, rawIP, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			name := strings.TrimPrefix(strings.TrimSpace(rawName), "/")
			ip := strings.TrimSpace(rawIP)
			parsed := net.ParseIP(ip)
			if name == "" || parsed == nil {
				return nil, fmt.Errorf("hub container %q has invalid or missing IP on network %q", name, network)
			}
			ipByKey[netContainerKey{net: network, name: name}] = parsed.String()
		}
		for _, c := range containers {
			if ipByKey[netContainerKey{net: network, name: c}] == "" {
				return nil, fmt.Errorf("hub container %q IP not found on network %q", c, network)
			}
		}
	}

	for i := range resolved {
		if resolved[i].Target != sshx.TargetHub || resolved[i].DockerContainer == "" {
			continue
		}
		resolved[i].RemoteHost = ipByKey[netContainerKey{
			net:  resolved[i].DockerNetwork,
			name: resolved[i].DockerContainer,
		}]
	}
	return resolved, nil
}

// BuildSpokePortForwardScript builds a fail-closed, self-cleaning bash supervisor that
// forwards Spoke ClusterIP services onto loopback ports and terminates children on EOF.
func BuildSpokePortForwardScript(fwds []Forward) (string, error) {
	var k8sFwds []Forward
	usedRemotePorts := make(map[int]string)
	for _, f := range fwds {
		if f.K8sResource == "" {
			continue
		}
		if !reK8sNS.MatchString(f.K8sNamespace) {
			return "", fmt.Errorf("invalid k8s namespace %q for forward %q", f.K8sNamespace, f.Name)
		}
		if !reK8sResource.MatchString(f.K8sResource) {
			return "", fmt.Errorf("invalid k8s resource %q for forward %q", f.K8sResource, f.Name)
		}
		if f.RemotePort < 1 || f.RemotePort > 65535 {
			return "", fmt.Errorf("invalid remote port %d for forward %q", f.RemotePort, f.Name)
		}
		if f.K8sPort < 1 || f.K8sPort > 65535 {
			return "", fmt.Errorf("invalid k8s port %d for forward %q", f.K8sPort, f.Name)
		}
		if prev, exists := usedRemotePorts[f.RemotePort]; exists {
			return "", fmt.Errorf("duplicate spoke relay port %d (%s and %s)", f.RemotePort, prev, f.Name)
		}
		usedRemotePorts[f.RemotePort] = f.Name
		k8sFwds = append(k8sFwds, f)
	}
	if len(k8sFwds) == 0 {
		return "", nil
	}

	var b strings.Builder
	b.WriteString("set -u\n")
	b.WriteString("pids=()\n")
	b.WriteString("run_pf() {\n")
	b.WriteString("  local ns=\"$1\" res=\"$2\" rport=\"$3\" kport=\"$4\"\n")
	b.WriteString("  local child=\"\"\n")
	b.WriteString("  trap 'if [ -n \"$child\" ]; then kill \"$child\" 2>/dev/null || true; fi; exit 0' TERM INT HUP\n")
	b.WriteString("  while :; do\n")
	b.WriteString("    k3s kubectl -n \"$ns\" port-forward --address 127.0.0.1 \"$res\" \"$rport:$kport\" </dev/null >/dev/null 2>&1 &\n")
	b.WriteString("    child=$!\n")
	b.WriteString("    wait \"$child\" 2>/dev/null || true\n")
	b.WriteString("    child=\"\"\n")
	b.WriteString("    sleep 1 &\n")
	b.WriteString("    wait $! 2>/dev/null || true\n")
	b.WriteString("  done\n")
	b.WriteString("}\n")
	b.WriteString("cleanup() {\n")
	b.WriteString("  for p in \"${pids[@]}\"; do\n")
	b.WriteString("    kill \"$p\" 2>/dev/null || true\n")
	b.WriteString("  done\n")
	b.WriteString("  wait 2>/dev/null || true\n")
	b.WriteString("}\n")
	b.WriteString("trap cleanup EXIT INT TERM HUP\n")
	for _, f := range k8sFwds {
		fmt.Fprintf(&b, "run_pf %s %s %d %d &\n", f.K8sNamespace, f.K8sResource, f.RemotePort, f.K8sPort)
		b.WriteString("pids+=(\"$!\")\n")
	}
	b.WriteString("cat >/dev/null || true\n")

	return "sudo -n bash -c '" + strings.ReplaceAll(b.String(), "'", `'\''`) + "'", nil
}

func targetUsesSupervisor(target sshx.Target, fwds []Forward) bool {
	for _, f := range fwds {
		if f.Target == target && f.K8sResource != "" {
			return true
		}
	}
	return false
}

// BuildSSHArgs constructs hardened SSH flags forwarding the specified ports on a single target.
func BuildSSHArgs(client *sshx.Client, target sshx.Target, fwds []Forward) ([]string, error) {
	if client == nil {
		return nil, errors.New("SSH client is required")
	}
	ep, err := client.EndpointFor(target)
	if err != nil {
		return nil, err
	}
	var targetFwds []Forward
	for _, f := range fwds {
		if f.Target == target && f.LocalPort > 0 && f.RemotePort > 0 {
			targetFwds = append(targetFwds, f)
		}
	}
	args := client.BaseArgs(ep)
	if targetUsesSupervisor(target, targetFwds) {
		args = append(args, "-T", "-o", "ExitOnForwardFailure=yes")
	} else {
		args = append(args, "-N", "-o", "ExitOnForwardFailure=yes")
	}
	for _, f := range targetFwds {
		args = append(args, "-L", fmt.Sprintf("127.0.0.1:%d:%s", f.LocalPort, net.JoinHostPort(f.RemoteHost, strconv.Itoa(f.RemotePort))))
	}
	args = append(args, ep.User+"@"+ep.Host)
	if targetUsesSupervisor(target, targetFwds) {
		remoteCmd, sErr := BuildSpokePortForwardScript(targetFwds)
		if sErr != nil {
			return nil, sErr
		}
		args = append(args, "--", remoteCmd)
	}
	return args, nil
}

func writeForwardBanner(out io.Writer, tgt sshx.Target, f Forward) {
	if out == nil {
		return
	}
	switch {
	case f.K8sResource != "":
		fmt.Fprintf(out, "Forwarding %-18s http://127.0.0.1:%d -> %s %s/%s:%d\n", f.Name, f.LocalPort, tgt, f.K8sNamespace, f.K8sResource, f.K8sPort)
	case f.DockerContainer != "":
		fmt.Fprintf(out, "Forwarding %-18s http://127.0.0.1:%d -> %s %s:%d (%s)\n", f.Name, f.LocalPort, tgt, f.DockerContainer, f.RemotePort, f.RemoteHost)
	default:
		fmt.Fprintf(out, "Forwarding %-18s http://127.0.0.1:%d -> %s %s:%d\n", f.Name, f.LocalPort, tgt, f.RemoteHost, f.RemotePort)
	}
}

// Run opens SSH port-forwards for target ("hub", "spoke", or "all") until SIGINT/SIGTERM or context cancellation.
func Run(ctx context.Context, client *sshx.Client, cfg config.Config, target string, out io.Writer) error {
	if client == nil {
		return errors.New("SSH client is required")
	}
	fwds, err := FilterForwards(DefaultForwards(cfg), target)
	if err != nil {
		return err
	}
	resolveCtx, resolveCancel := context.WithTimeout(ctx, 20*time.Second)
	fwds, err = ResolveHubForwards(resolveCtx, client, fwds)
	resolveCancel()
	if err != nil {
		return err
	}

	byTarget := map[sshx.Target][]Forward{}
	for _, f := range fwds {
		byTarget[f.Target] = append(byTarget[f.Target], f)
	}

	type targetSpec struct {
		target        sshx.Target
		fwds          []Forward
		args          []string
		hasSupervisor bool
	}
	var specs []targetSpec
	for _, tgt := range []sshx.Target{sshx.TargetHub, sshx.TargetSpoke} {
		tFwds := byTarget[tgt]
		if len(tFwds) == 0 {
			continue
		}
		args, bErr := BuildSSHArgs(client, tgt, tFwds)
		if bErr != nil {
			return bErr
		}
		specs = append(specs, targetSpec{
			target:        tgt,
			fwds:          tFwds,
			args:          args,
			hasSupervisor: targetUsesSupervisor(tgt, tFwds),
		})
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
	errCh := make(chan error, len(specs))
	for _, spec := range specs {
		for _, f := range spec.fwds {
			writeForwardBanner(out, spec.target, f)
		}
		wg.Add(1)
		go func(s targetSpec) {
			defer wg.Done()
			cmd := exec.CommandContext(runCtx, "ssh", s.args...)
			var errBuf bytes.Buffer
			cmd.Stderr = &errBuf
			var stdinPipe io.WriteCloser
			if s.hasSupervisor {
				var pErr error
				stdinPipe, pErr = cmd.StdinPipe()
				if pErr != nil {
					errCh <- fmt.Errorf("ssh tunnel %s stdin pipe: %w", s.target, pErr)
					cancel()
					return
				}
			}
			cmd.Cancel = func() error {
				if stdinPipe != nil {
					_ = stdinPipe.Close()
				}
				if cmd.Process != nil {
					return cmd.Process.Signal(syscall.SIGTERM)
				}
				return nil
			}
			cmd.WaitDelay = 3 * time.Second
			cErr := cmd.Run()
			if stdinPipe != nil {
				_ = stdinPipe.Close()
			}
			if cErr != nil && runCtx.Err() == nil {
				detail := strings.TrimSpace(errBuf.String())
				cancel()
				if detail != "" {
					errCh <- fmt.Errorf("ssh tunnel %s: %w (%s)", s.target, cErr, detail)
				} else {
					errCh <- fmt.Errorf("ssh tunnel %s: %w", s.target, cErr)
				}
			}
		}(spec)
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
