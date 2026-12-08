// Package readiness implements remote Hub & Spoke health diagnostics (doctor) and end-to-end runtime proofs (smoke).
package readiness

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

// Probe records the outcome of one Hub or Spoke runtime health check.
type Probe struct {
	Target   string `json:"target"` // hub | spoke
	Name     string `json:"name"`
	Critical bool   `json:"critical"`
	OK       bool   `json:"ok"`
	Detail   string `json:"detail"`
}

// Report aggregates Hub and Spoke readiness state.
type Report struct {
	Mode      string  `json:"mode"` // doctor | smoke | status
	Timestamp string  `json:"timestamp"`
	Healthy   bool    `json:"healthy"`
	Probes    []Probe `json:"probes"`
}

func runProbe(ctx context.Context, client *sshx.Client, target sshx.Target, name string, critical bool, cmd, expect string) Probe {
	if client == nil {
		return Probe{Target: string(target), Name: name, Critical: critical, OK: false, Detail: "ssh client unavailable"}
	}
	out, err := client.Run(ctx, target, cmd)
	if err != nil {
		return Probe{Target: string(target), Name: name, Critical: critical, OK: false, Detail: err.Error()}
	}
	clean := strings.TrimSpace(out)
	if expect != "" && !strings.Contains(clean, expect) {
		return Probe{Target: string(target), Name: name, Critical: critical, OK: false, Detail: fmt.Sprintf("expected %q, got %q", expect, clean)}
	}
	if len(clean) > 120 {
		clean = clean[:117] + "..."
	}
	return Probe{Target: string(target), Name: name, Critical: critical, OK: true, Detail: clean}
}

func buildReport(mode string, probes []Probe) Report {
	healthy := true
	for _, p := range probes {
		if p.Critical && !p.OK {
			healthy = false
			break
		}
	}
	return Report{
		Mode:      mode,
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Healthy:   healthy,
		Probes:    probes,
	}
}

// Doctor inspects Hub and Spoke services and core runtime health over SSH.
func Doctor(ctx context.Context, client *sshx.Client, target string) Report {
	var probes []Probe
	if target == "" || target == "all" || target == "hub" {
		probes = append(probes,
			runProbe(ctx, client, sshx.TargetHub, "docker-engine", true, "sudo systemctl is-active docker", "active"),
			runProbe(ctx, client, sshx.TargetHub, "gvisor-runsc", true, "sudo runsc --version", "runsc"),
			runProbe(ctx, client, sshx.TargetHub, "tailscale", true, "tailscale status --json | head -n 5", ""),
			runProbe(ctx, client, sshx.TargetHub, "hub-compose", true, "sudo docker ps --format '{{.Names}}:{{.Status}}'", "aitown-"),
		)
	}
	if target == "" || target == "all" || target == "spoke" {
		probes = append(probes,
			runProbe(ctx, client, sshx.TargetSpoke, "k3s-service", true, "sudo systemctl is-active k3s", "active"),
			runProbe(ctx, client, sshx.TargetSpoke, "tailscale", true, "tailscale status --json | head -n 5", ""),
			runProbe(ctx, client, sshx.TargetSpoke, "k3s-nodes", true, "sudo k3s kubectl get nodes --no-headers", "Ready"),
			runProbe(ctx, client, sshx.TargetSpoke, "argocd-pods", true, "sudo k3s kubectl -n argocd get pods --no-headers", "Running"),
		)
	}
	return buildReport("doctor", probes)
}

// Smoke performs end-to-end functional proofs across Hub containers and Spoke workloads.
func Smoke(ctx context.Context, client *sshx.Client, target string) Report {
	doc := Doctor(ctx, client, target)
	probes := append([]Probe(nil), doc.Probes...)
	if target == "" || target == "all" || target == "hub" {
		probes = append(probes,
			runProbe(ctx, client, sshx.TargetHub, "headscale-health", true, "sudo docker exec aitown-headscale headscale nodes list", ""),
			runProbe(ctx, client, sshx.TargetHub, "sandbox-broker-sock", true, "sudo docker exec aitown-hermes test -S /run/sandbox-broker/broker.sock && echo ok", "ok"),
			runProbe(ctx, client, sshx.TargetHub, "hermes-dashboard", false, "curl -sf http://127.0.0.1:9119/health || echo pending", ""),
		)
	}
	if target == "" || target == "all" || target == "spoke" {
		probes = append(probes,
			runProbe(ctx, client, sshx.TargetSpoke, "forgejo-ready", true, "sudo k3s kubectl -n forge get pods --no-headers", "Running"),
			runProbe(ctx, client, sshx.TargetSpoke, "woodpecker-ready", true, "sudo k3s kubectl -n ci get pods --no-headers", "Running"),
			runProbe(ctx, client, sshx.TargetSpoke, "cert-manager-ready", true, "sudo k3s kubectl -n cert-manager get pods --no-headers", "Running"),
		)
	}
	return buildReport("smoke", probes)
}
