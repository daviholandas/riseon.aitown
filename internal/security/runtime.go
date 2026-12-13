package security

import (
	"context"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

// Reduce Docker and Kubernetes configuration on the host. In particular, never
// forward docker inspect output (which includes credentials) to the workstation.
// Both the commands and the jq predicates below are fixed, trusted literals.
func runtimePredicate(source, predicate string) string {
	script := source + " | jq -e '" + predicate + "'"
	return "bash -o pipefail -c '" + strings.ReplaceAll(script, "'", "'\"'\"'") + "'"
}

const (
	firewallPolicy = `any(.nftables[].chain?;
		.family == "inet" and .table == "aitown_filter" and .name == "input" and
		.type == "filter" and .hook == "input" and .policy == "drop")`

	containerBase = `.State.Running == true and .HostConfig.Privileged == false and
		(.HostConfig.CapAdd | length == 0) and (.HostConfig.CapDrop | index("ALL") != null) and
		any(.HostConfig.SecurityOpt[]; . == "no-new-privileges" or . == "no-new-privileges:true") and
		(.Mounts | type == "array" and length > 0)`

	containerGuard = containerBase + ` and
		all(.Mounts[]; (.Source | contains("docker.sock") | not) and (.Destination | contains("docker.sock") | not))`

	// Optional provider keys are absent when a route is disabled. The Telegram
	// placeholder includes an extra bot ID prefix (internal/secrets/gateway.go).
	hermesGuard = `length == 1 and all(.[];
		` + containerGuard + ` and
		(.NetworkSettings.Networks | keys == ["aitown-hermes-net","aitown-hub_internal-net"]) and
		(.Config.Env | type == "array") and
		(.Config.Env | index("HTTPS_PROXY=http://aitown-hermes-egress-proxy:3128") != null) and
		all(.Config.Env[];
			if test("^(ANTHROPIC_API_KEY|OPENAI_API_KEY|KILOCODE_API_KEY|GOOGLE_API_KEY|GEMINI_API_KEY|AITOWN_WOODPECKER_TOKEN|FIRECRAWL_API_KEY)=")
			then endswith("=aitown-credential-gateway") and (split("=") | length == 2)
			elif startswith("TELEGRAM_BOT_TOKEN=") then . == "TELEGRAM_BOT_TOKEN=0:aitown-credential-gateway"
			else true end))`

	brokerGuard = `length == 1 and all(.[];
		` + containerBase + ` and .Config.User == "1000:1000" and
		.HostConfig.NetworkMode == "none" and .HostConfig.ReadonlyRootfs == true and
		(.Config.Env | index("BROKER_RUNTIME=runsc") != null and
			index("BROKER_MAX_CONCURRENT=3") != null and
			index("BROKER_SANDBOX_NETWORK=aitown-sandbox-net") != null and
			index("BROKER_EGRESS_PROXY_URL=http://aitown-sandbox-egress-proxy:3128") != null))`

	workerGuard = `length > 0 and length <= 3 and all(.[];
		.Config.Labels["aitown.io/task-id"] as $task |
		` + containerGuard + ` and
		.Config.User == "1000:1000" and .HostConfig.Runtime == "runsc" and
		.HostConfig.ReadonlyRootfs == true and .HostConfig.AutoRemove == true and
		(.HostConfig.Memory | . > 0 and . <= 2147483648) and
		(.HostConfig.NanoCpus | . > 0 and . <= 1500000000) and
		(.HostConfig.PidsLimit | . > 0 and . <= 512) and
		(.NetworkSettings.Networks | keys == ["aitown-sandbox-net"]) and
		(.Config.Labels["aitown.io/task-id"] | test("^[a-z0-9][a-z0-9_-]{0,63}$")) and
		(.Config.Env | index("HTTPS_PROXY=http://aitown-sandbox-egress-proxy:3128") != null) and
		all(.Config.Env[]; (split("=")[0] | test("_API_KEY$|_TOKEN$|_SECRET$|_PASSWORD$|_PASSWD$|_PRIVATE_KEY$|_CREDENTIAL|_AUTH_|^AWS_|^SOPS_|^RESTIC_|^GITHUB_|^RENOVATE_|^AITOWN_(FORGEJO|GITHUB)_LEAD_TOKEN$|ADMIN|APP_TOKEN|APP_PRIVATE|WOODPECKER|TELEGRAM|DASHBOARD_PASSWORD|DOCKER_HOST|CLOUDFLARE_DNS_API_TOKEN";"i") | not)) and
		any(.HostConfig.Mounts[]; .Target == ("/workspaces/" + $task) and .VolumeOptions.Subpath == $task) and
		any(.Mounts[]; .Destination == ("/workspaces/" + $task)) and
		all(.Mounts[]; .Type == "volume" and
			((.Name == "aitown-hub_hermes-workspaces" and .Destination == ("/workspaces/" + $task)) or
			 (.Name == "aitown-hub_sandbox-toolchains" and .Destination == "/toolchains" and .RW == false))))`

	gatewayListeners = `.metadata.name as $name |
		(.spec.listeners | length > 0) and all(.spec.listeners[];
			.protocol == "HTTPS" and .port == 443 and .tls.mode == "Terminate" and
			.allowedRoutes.namespaces.from == "Selector" and
			.allowedRoutes.namespaces.selector.matchLabels[("aitown.io/" + ($name | split("-")[0]) + "-ingress")] == "allowed")`

	defaultDeny = `.metadata.name == "default-deny-all" and .spec.podSelector == {} and
		(.spec.policyTypes | sort == ["Egress","Ingress"]) and
		(.spec.ingress | length == 0) and (.spec.egress | length == 0)`
)

// AuditRuntime executes live read-only SSH security probes on Hub and Spoke nodes.
// Raw SSH errors may include private addresses, command output or credentials.
func AuditRuntime(ctx context.Context, client *sshx.Client) AuditReport {
	var findings []Finding
	probe := func(target sshx.Target, id, title, cmd string) {
		f := Finding{ID: "rt-" + string(target) + "-" + id, Title: title, Severity: SeverityCritical,
			Status: StatusFail, Detail: "Missing or invalid evidence on " + string(target)}
		if client != nil {
			probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			out, err := client.Run(probeCtx, target, cmd)
			if err == nil && strings.TrimSpace(out) == "true" {
				f.Status, f.Detail = StatusPass, "Verified on "+string(target)
			} else if err == nil && id == "workers" && strings.TrimSpace(out) == "idle" {
				f.Status, f.Detail = StatusWarn, "No active worker to inspect. Require the disposable worker E2E proof."
			}
		}
		findings = append(findings, f)
	}

	for _, target := range []sshx.Target{sshx.TargetHub, sshx.TargetSpoke} {
		probe(target, "nftables", "nftables input hook drops by default",
			runtimePredicate("sudo -n nft -j list chain inet aitown_filter input", firewallPolicy))
	}
	probe(sshx.TargetHub, "gvisor", "Docker registers runsc",
		runtimePredicate("sudo -n docker info --format '{{json .Runtimes}}'", `.runsc | type == "object"`))
	probe(sshx.TargetHub, "docker-user", "Forwarded traffic reaches DOCKER-USER and ends in DROP",
		`sudo -n iptables -C FORWARD -j DOCKER-USER && rules=$(sudo -n iptables -S DOCKER-USER) &&
		[ "$(printf '%s\n' "$rules" | tail -n 1)" = "-A DOCKER-USER -j DROP" ] &&
		! printf '%s\n' "$rules" | grep -Ex -- '-A DOCKER-USER -j (ACCEPT|RETURN)' && echo true`)
	probe(sshx.TargetHub, "networks", "Hermes and worker networks are internal",
		runtimePredicate("sudo -n docker network inspect aitown-hermes-net aitown-hub_internal-net aitown-sandbox-net",
			`length == 3 and all(.[]; .Internal == true)`))
	probe(sshx.TargetHub, "hermes-isolation", "Hermes mounts, networks and credential placeholders",
		runtimePredicate("sudo -n docker inspect --type container aitown-hermes", hermesGuard))
	probe(sshx.TargetHub, "gateway", "Credential gateway is running with a read-only root filesystem",
		runtimePredicate("sudo -n docker inspect --type container aitown-credential-gateway",
			`length == 1 and all(.[]; `+containerGuard+` and .HostConfig.ReadonlyRootfs == true and
			(.NetworkSettings.Networks | keys == ["aitown-hermes-net","aitown-hub_edge-net"]))`))
	probe(sshx.TargetHub, "broker", "Sandbox broker has no network and enforces the worker policy",
		runtimePredicate("sudo -n docker inspect --type container aitown-sandbox-broker", brokerGuard))
	probe(sshx.TargetHub, "workers", "Running broker workers use isolated, resource-limited gVisor sandboxes",
		runtimePredicate(`ids=$(sudo -n docker ps -q --filter label=aitown.io/managed-by=sandbox-broker) || exit 1
		if [ -z "$ids" ]; then echo idle; exit 0; fi
		set -f
		sudo -n docker inspect --type container $ids`, workerGuard))

	for _, name := range []string{"internal-gateway", "public-gateway"} {
		probe(sshx.TargetSpoke, name, name+" requires HTTPS and namespace opt-in",
			runtimePredicate("sudo -n k3s kubectl -n gateway-system get gateways.gateway.networking.k8s.io "+name+" -o json",
				`.metadata.name == "`+name+`" and (`+gatewayListeners+`)`))
	}
	for _, ns := range []string{"ci", "forge", "kyverno", "renovate", "products"} {
		probe(sshx.TargetSpoke, "psa-"+ns, ns+" enforces restricted Pod Security",
			runtimePredicate("sudo -n k3s kubectl get ns "+ns+" -o json",
				`.metadata.name == "`+ns+`" and .metadata.labels["pod-security.kubernetes.io/enforce"] == "restricted"`))
	}
	for _, ns := range []string{"argocd", "cert-manager", "ci", "ci-build", "forge", "gateway-system", "kyverno", "monitoring", "products", "renovate"} {
		probe(sshx.TargetSpoke, "netpol-"+ns, ns+" denies ingress and egress by default",
			runtimePredicate("sudo -n k3s kubectl -n "+ns+" get networkpolicy default-deny-all -o json",
				`.metadata.namespace == "`+ns+`" and `+defaultDeny))
	}
	return summarize("runtime", "", findings)
}
