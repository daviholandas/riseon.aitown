// Package readiness implements remote Bright & Handover health diagnostics (doctor) and end-to-end runtime proofs (smoke).
package readiness

import (
	"context"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

// Probe records the outcome of one Bright or Handover runtime health check.
type Probe struct {
	Target   string `json:"target"` // bright | handover
	Name     string `json:"name"`
	Critical bool   `json:"critical"`
	OK       bool   `json:"ok"`
	Detail   string `json:"detail"`
}

// Report aggregates Bright and Handover readiness state.
type Report struct {
	Mode      string  `json:"mode"` // doctor | smoke | status
	Timestamp string  `json:"timestamp"`
	Healthy   bool    `json:"healthy"`
	Probes    []Probe `json:"probes"`
}

// Reduce potentially sensitive service and cluster state on the remote host.
// Commands and filters here are fixed literals. pipefail prevents partial
// output from a failed command from being accepted as a successful probe.
func checkJSON(command, filter string) string {
	script := command + " | jq -e '" + filter + "'"
	return "bash -o pipefail -c '" + strings.ReplaceAll(script, "'", "'\"'\"'") + "'"
}

func runProbe(ctx context.Context, client *sshx.Client, target sshx.Target, name, cmd string) Probe {
	return runProbeTimeout(ctx, client, target, name, cmd, 30*time.Second)
}

func runProbeTimeout(ctx context.Context, client *sshx.Client, target sshx.Target, name, cmd string, timeout time.Duration) Probe {
	p := Probe{Target: string(target), Name: name, Critical: true, Detail: "SSH client unavailable"}
	if client == nil {
		return p
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := client.Run(ctx, target, cmd)
	switch {
	case err != nil:
		p.Detail = "Remote check failed"
	case strings.TrimSpace(out) != "true":
		p.Detail = "Missing or invalid readiness evidence"
	default:
		p.OK, p.Detail = true, "Verified"
	}
	return p
}

func buildReport(mode string, probes []Probe) Report {
	healthy := len(probes) > 0
	for _, p := range probes {
		if p.Critical && !p.OK {
			healthy = false
			break
		}
	}
	return Report{
		Mode: mode, Timestamp: time.Now().UTC().Format(time.RFC3339), Healthy: healthy, Probes: probes,
	}
}

const (
	tailnetReady = `.BackendState == "Running" and .Self.Online == true and (.TailscaleIPs | length > 0)`
	brokerReady  = `.ok == true and .runtime == "runsc" and (.max_concurrent > 0 and .max_concurrent <= 3)`
)

// Doctor inspects Bright and Handover services and core runtime health over SSH.
func Doctor(ctx context.Context, client *sshx.Client, target string) Report {
	var probes []Probe
	probe := func(host sshx.Target, name, cmd string) {
		probes = append(probes, runProbe(ctx, client, host, name, cmd))
	}
	tailnet := checkJSON("tailscale status --json", tailnetReady)
	if target == "" || target == "all" || target == "bright" {
		const bright = sshx.TargetBright
		probe(bright, "docker-engine", "sudo -n systemctl is-active --quiet docker && echo true")
		probe(bright, "gvisor-runsc", "sudo -n runsc --version >/dev/null && echo true")
		probe(bright, "tailscale", tailnet)
		probe(bright, "bright-compose", checkJSON("sudo -n docker inspect --type container "+
			"aitown-headscale aitown-caddy "+
			"aitown-sandbox-egress-proxy aitown-sandbox-broker aitown-credential-gateway aitown-hermes-egress-proxy "+
			"aitown-hermes aitown-bright-node-exporter aitown-bright-vmagent aitown-bright-victoriametrics",
			`length == 10 and all(.[]; .State.Status == "running" and
				(.State.Health == null or .State.Health.Status == "healthy"))`))
	}
	if target == "" || target == "all" || target == "handover" {
		const handover = sshx.TargetHandover
		probe(handover, "docker-engine", "sudo -n systemctl is-active --quiet docker && echo true")
		probe(handover, "tailscale", tailnet)

	}
	return buildReport("doctor", probes)
}

// Smoke performs read-only functional probes across Bright containers and handover VPS host services.
func Smoke(ctx context.Context, client *sshx.Client, target string) Report {
	probes := Doctor(ctx, client, target).Probes
	if target == "" || target == "all" || target == "bright" {
		const bright = sshx.TargetBright
		const hermesCurl = "sudo -n docker exec aitown-hermes curl -fsS --max-time 10 --noproxy '*' "
		probes = append(probes,
			runProbe(ctx, client, bright, "headscale-health", checkJSON("sudo -n docker exec aitown-headscale headscale nodes list -o json", `type == "array" and length >= 2`)),
			runProbe(ctx, client, bright, "sandbox-broker-sock", checkJSON(hermesCurl+"--unix-socket /run/sandbox-broker/broker.sock http://localhost/healthz", brokerReady)),
			runProbe(ctx, client, bright, "credential-gateway", checkJSON(hermesCurl+"http://aitown-credential-gateway:8080/healthz", `.ok == true`)),
		)
	}
	return buildReport("smoke", probes)
}
