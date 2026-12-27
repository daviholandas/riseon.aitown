// Package readiness implements remote Hub & Spoke health diagnostics (doctor) and end-to-end runtime proofs (smoke).
package readiness

import (
	"context"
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
	nodesReady   = `(.items | length > 0) and all(.items[];
		.metadata.deletionTimestamp == null and .spec.unschedulable != true and
		any(.status.conditions[]; .type == "Ready" and .status == "True"))`
	// Ignore completed Jobs. Check the selected controller-backed pods by
	// component so that a ready dependency cannot mask a missing service.
	podsReady = `[.items[] | select(.metadata.deletionTimestamp == null and
		any(.metadata.ownerReferences[]?; .kind == "ReplicaSet" or .kind == "StatefulSet"))] |
		length > 0 and all(.[];
			.status.phase == "Running" and
			any(.status.conditions[]; .type == "Ready" and .status == "True") and
			(.status.containerStatuses | length > 0) and all(.status.containerStatuses[]; .ready == true))`
	argoReady = `([.items[].metadata.name] as $present |
		(["aitown-spoke-root","admission-policy","cert-manager","envoy-gateway","forgejo","kyverno",
		 "platform-config","platform-gateway-policy","platform-policies","renovate","victoria-metrics",
		 "woodpecker","woodpecker-build"] - $present | length == 0)) and
		all(.items[]; .metadata.deletionTimestamp == null and
			.status.sync.status == "Synced" and .status.health.status == "Healthy" and
			(.status.operationState.phase == null or .status.operationState.phase == "Succeeded"))`
	brokerReady        = `.ok == true and .runtime == "runsc" and (.max_concurrent > 0 and .max_concurrent <= 3)`
	profileRoutesReady = `.ok == true and (.profiles | length >= 3) and all(.profiles[]; .ok == true)`
)

// Doctor inspects Hub and Spoke services and core runtime health over SSH.
func Doctor(ctx context.Context, client *sshx.Client, target string) Report {
	var probes []Probe
	probe := func(host sshx.Target, name, cmd string) {
		probes = append(probes, runProbe(ctx, client, host, name, cmd))
	}
	tailnet := checkJSON("tailscale status --json", tailnetReady)
	if target == "" || target == "all" || target == "hub" {
		const hub = sshx.TargetHub
		probe(hub, "docker-engine", "sudo -n systemctl is-active --quiet docker && echo true")
		probe(hub, "gvisor-runsc", "sudo -n runsc --version >/dev/null && echo true")
		probe(hub, "tailscale", tailnet)
		probe(hub, "hub-compose", checkJSON("sudo -n docker inspect --type container "+
			"aitown-headscale aitown-caddy aitown-komodo-mongo aitown-komodo-core aitown-komodo-periphery "+
			"aitown-sandbox-egress-proxy aitown-sandbox-broker aitown-credential-gateway aitown-hermes-egress-proxy "+
			"aitown-hermes aitown-hub-node-exporter aitown-hub-vmagent",
			`length == 12 and all(.[]; .State.Status == "running" and
				(.State.Health == null or .State.Health.Status == "healthy"))`))
	}
	if target == "" || target == "all" || target == "spoke" {
		const spoke = sshx.TargetSpoke
		probe(spoke, "k3s-service", "sudo -n systemctl is-active --quiet k3s && echo true")
		probe(spoke, "tailscale", tailnet)
		probe(spoke, "k3s-nodes", checkJSON("sudo -n k3s kubectl get nodes -o json", nodesReady))
		probe(spoke, "argocd-controllers", checkJSON("sudo -n k3s kubectl -n argocd get "+
			"deployment/argocd-server deployment/argocd-repo-server deployment/argocd-applicationset-controller "+
			"statefulset/argocd-application-controller -o json",
			`(.items | length == 4) and all(.items[]; .metadata.deletionTimestamp == null and
				.status.observedGeneration >= .metadata.generation and .spec.replicas > 0 and
				.status.readyReplicas == .spec.replicas and .status.updatedReplicas == .spec.replicas)`))
		probe(spoke, "argocd-applications", checkJSON("sudo -n k3s kubectl -n argocd get applications.argoproj.io -o json", argoReady))
	}
	return buildReport("doctor", probes)
}

// Smoke performs read-only functional probes across Hub containers and Spoke workloads.
func Smoke(ctx context.Context, client *sshx.Client, target string) Report {
	probes := Doctor(ctx, client, target).Probes
	if target == "" || target == "all" || target == "hub" {
		const hub = sshx.TargetHub
		const hermesCurl = "sudo -n docker exec aitown-hermes curl -fsS --max-time 10 --noproxy '*' "
		probes = append(probes,
			runProbe(ctx, client, hub, "headscale-health", checkJSON("sudo -n docker exec aitown-headscale headscale nodes list -o json", `type == "array" and length >= 2`)),
			runProbe(ctx, client, hub, "sandbox-broker-sock", checkJSON(hermesCurl+"--unix-socket /run/sandbox-broker/broker.sock http://localhost/healthz", brokerReady)),
			runProbe(ctx, client, hub, "credential-gateway", checkJSON(hermesCurl+"http://aitown-credential-gateway:8080/healthz", `.ok == true`)),
			runProbeTimeout(ctx, client, hub, "factory-profile-routes", checkJSON(
				"sudo -n docker exec aitown-hermes python3 /opt/aitown/factory/scripts/install_profiles.py check-runtime --hermes-home /var/lib/aitown/hermes-home --json",
				profileRoutesReady,
			), 60*time.Second),
		)
	}
	if target == "" || target == "all" || target == "spoke" {
		for _, service := range []struct{ ns, name, selector string }{
			{"forge", "forgejo", "app.kubernetes.io/name=forgejo"},
			{"ci", "woodpecker", "app.kubernetes.io/instance=woodpecker"},
			{"ci", "woodpecker-build", "app.kubernetes.io/instance=woodpecker-build"},
			{"cert-manager", "cert-manager", "app.kubernetes.io/instance=cert-manager"},
		} {
			cmd := "sudo -n k3s kubectl -n " + service.ns + " get pods -l " + service.selector + " -o json"
			probes = append(probes, runProbe(ctx, client, sshx.TargetSpoke, service.name+"-ready", checkJSON(cmd, podsReady)))
		}
	}
	return buildReport("smoke", probes)
}
