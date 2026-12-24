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
			if test("^(ANTHROPIC_API_KEY|OPENAI_API_KEY|KILOCODE_API_KEY|MINIMAX_API_KEY|ZAI_API_KEY|GLM_API_KEY|GOOGLE_API_KEY|GEMINI_API_KEY|AITOWN_WOODPECKER_TOKEN|FIRECRAWL_API_KEY)=")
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
		(.HostConfig.Mounts // []) as $hostMounts |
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
		any($hostMounts[]; .Target == ("/workspaces/" + $task) and .VolumeOptions.Subpath == $task) and
		any(.Mounts[]; .Destination == ("/workspaces/" + $task)) and
		all(.Mounts[]; .Type == "volume" and
			((.Name == "aitown-hub_hermes-workspaces" and .Destination == ("/workspaces/" + $task)) or
			 (.Name == "aitown-hub_hermes-workspaces" and .Destination == "/cache" and
			  any($hostMounts[]; .Target == "/cache" and .VolumeOptions.Subpath == ($task + "/.aitown-cache"))) or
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

type runtimeProbe struct {
	id    string
	title string
	body  string
}

func jqProbeBody(source, predicate string) string {
	return source + " | jq -e '" + strings.ReplaceAll(predicate, "'", `'\''`) + "'"
}

func buildRuntimeProbeScript(probes []runtimeProbe) string {
	var b strings.Builder
	b.WriteString("__aitown_check() {\n")
	b.WriteString("  local id=\"$1\" out=\"\"\n")
	b.WriteString("  out=$(bash -o pipefail 2>/dev/null) || out=\"\"\n")
	b.WriteString("  if [ \"$out\" = \"true\" ]; then\n")
	b.WriteString("    printf '%s=true\\n' \"$id\"\n")
	b.WriteString("  elif [ \"$id\" = \"workers\" ] && [ \"$out\" = \"idle\" ]; then\n")
	b.WriteString("    printf '%s=idle\\n' \"$id\"\n")
	b.WriteString("  else\n")
	b.WriteString("    printf '%s=false\\n' \"$id\"\n")
	b.WriteString("  fi\n")
	b.WriteString("}\n")
	for _, p := range probes {
		b.WriteString("__aitown_check ")
		b.WriteString(p.id)
		b.WriteString(" <<'__AITOWN_PROBE_EOF__'\n")
		b.WriteString(strings.TrimSpace(p.body))
		b.WriteString("\n__AITOWN_PROBE_EOF__\n")
	}
	return b.String()
}

func parseRuntimeProbeOutput(out string) map[string]string {
	results := make(map[string]string)
	dups := make(map[string]bool)
	for _, rawLine := range strings.Split(out, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		id, val, ok := strings.Cut(line, "=")
		if !ok || id == "" {
			continue
		}
		if _, seen := results[id]; seen {
			dups[id] = true
			continue
		}
		results[id] = val
	}
	for id := range dups {
		results[id] = "false"
	}
	return results
}

// AuditRuntime executes batched read-only SSH security probes on Hub and Spoke nodes.
// Raw SSH errors may include private addresses, command output or credentials.
func AuditRuntime(ctx context.Context, client *sshx.Client) AuditReport {
	hubProbes := []runtimeProbe{
		{
			id:    "nftables",
			title: "nftables input hook drops by default",
			body:  jqProbeBody("sudo -n nft -j list chain inet aitown_filter input", firewallPolicy),
		},
		{
			id:    "gvisor",
			title: "Docker registers runsc",
			body:  jqProbeBody("sudo -n docker info --format '{{json .Runtimes}}'", `.runsc | type == "object"`),
		},
		{
			id:    "docker-user",
			title: "Forwarded traffic reaches DOCKER-USER and ends in DROP",
			body: `sudo -n iptables -C FORWARD -j DOCKER-USER && rules=$(sudo -n iptables -S DOCKER-USER) &&
			[ "$(printf '%s\n' "$rules" | tail -n 1)" = "-A DOCKER-USER -j DROP" ] &&
			! printf '%s\n' "$rules" | grep -Ex -- '-A DOCKER-USER -j (ACCEPT|RETURN)' && echo true`,
		},
		{
			id:    "networks",
			title: "Hermes and worker networks are internal",
			body: jqProbeBody("sudo -n docker network inspect aitown-hermes-net aitown-hub_internal-net aitown-sandbox-net",
				`length == 3 and all(.[]; .Internal == true)`),
		},
		{
			id:    "hermes-isolation",
			title: "Hermes mounts, networks and credential placeholders",
			body:  jqProbeBody("sudo -n docker inspect --type container aitown-hermes", hermesGuard),
		},
		{
			id:    "gateway",
			title: "Credential gateway is running with a read-only root filesystem",
			body: jqProbeBody("sudo -n docker inspect --type container aitown-credential-gateway",
				`length == 1 and all(.[]; `+containerGuard+` and .HostConfig.ReadonlyRootfs == true and
				(.NetworkSettings.Networks | keys == ["aitown-hermes-net","aitown-hub_edge-net"]))`),
		},
		{
			id:    "broker",
			title: "Sandbox broker has no network and enforces the worker policy",
			body:  jqProbeBody("sudo -n docker inspect --type container aitown-sandbox-broker", brokerGuard),
		},
		{
			id:    "workers",
			title: "Running broker workers use isolated, resource-limited gVisor sandboxes",
			body: `ids=$(sudo -n docker ps -q --filter label=aitown.io/managed-by=sandbox-broker) || exit 1
if [ -z "$ids" ]; then echo idle; exit 0; fi
set -f
` + jqProbeBody("sudo -n docker inspect --type container $ids", workerGuard),
		},
		{
			id:    "housekeeper",
			title: "Hub Housekeeper aitown-hk account, inspector and ops sockets, herdr/hc, and systemd hardening",
			body: `id aitown-hk >/dev/null 2>&1 || exit 1
groups=$(id -nG aitown-hk) || exit 1
! printf '%s\n' "$groups" | tr ' ' '\n' | grep -Ex '(docker|sudo|ops|root)' >/dev/null || exit 1
[ "$(getent passwd aitown-hk | cut -d: -f7)" = "/usr/sbin/nologin" ] || exit 1
[ ! -e /etc/sudoers.d/aitown-hk ] || exit 1
[ "$(sudo -n stat -c '%a %U:%G' /var/lib/aitown-housekeeper)" = "700 aitown-hk:aitown-hk" ] || exit 1
if sudo -n test -d /opt/aitown/hub/housekeeper; then
  [ "$(sudo -n stat -c '%a %U:%G' /opt/aitown/hub/housekeeper)" = "700 root:root" ] || exit 1
fi
if sudo -n test -f /opt/aitown/hub/housekeeper/.env; then
  [ "$(sudo -n stat -c '%a %U:%G' /opt/aitown/hub/housekeeper/.env)" = "600 root:root" ] || exit 1
fi
if sudo -n test -f /opt/aitown/hub/housekeeper/spoke-ops.env; then
  [ "$(sudo -n stat -c '%a %U:%G' /opt/aitown/hub/housekeeper/spoke-ops.env)" = "600 root:root" ] || exit 1
fi
if sudo -n test -d /var/lib/aitown/apply-state; then
  [ "$(sudo -n stat -c '%a %U:%G' /var/lib/aitown/apply-state)" = "700 root:root" ] || exit 1
fi
if sudo -n test -f /opt/aitown/hub/housekeeper/approver.env; then
  [ "$(sudo -n stat -c '%a %U:%G' /opt/aitown/hub/housekeeper/approver.env)" = "600 root:root" ] || exit 1
fi
if sudo -n test -f /opt/aitown/hub/housekeeper/gitops.env; then
  [ "$(sudo -n stat -c '%a %U:%G' /opt/aitown/hub/housekeeper/gitops.env)" = "600 root:root" ] || exit 1
fi
sudo -n systemctl is-active --quiet aitown-hk-inspect.socket || exit 1
[ "$(sudo -n stat -c '%a %U:%G' /run/aitown-hk-inspect/inspect.sock)" = "660 root:aitown-hk" ] || exit 1
sudo -n systemctl is-active --quiet aitown-hk-apply.socket || exit 1
[ "$(sudo -n stat -c '%a %U:%G' /run/aitown-hk-apply/apply.sock)" = "660 root:aitown-hk" ] || exit 1
sudo -n systemctl is-active --quiet aitown-hk-ops.socket || exit 1
[ "$(sudo -n stat -c '%a %U:%G' /run/aitown-hk-ops/ops.sock)" = "660 root:aitown-hk" ] || exit 1
[ -x /usr/local/bin/herdr ] || exit 1
[ -x /usr/local/bin/hc ] || exit 1
if sudo -n systemctl is-active --quiet aitown-housekeeper-bot.service; then
  [ "$(sudo -n systemctl show -p NoNewPrivileges --value aitown-housekeeper-bot.service)" = "yes" ] || exit 1
  [ "$(sudo -n systemctl show -p ProtectSystem --value aitown-housekeeper-bot.service)" = "strict" ] || exit 1
  [ "$(sudo -n systemctl show -p User --value aitown-housekeeper-bot.service)" = "aitown-hk" ] || exit 1
fi
echo true`,
		},
	}

	spokeProbes := []runtimeProbe{
		{
			id:    "nftables",
			title: "nftables input hook drops by default",
			body:  jqProbeBody("sudo -n nft -j list chain inet aitown_filter input", firewallPolicy),
		},
	}
	for _, name := range []string{"internal-gateway", "public-gateway"} {
		spokeProbes = append(spokeProbes, runtimeProbe{
			id:    name,
			title: name + " requires HTTPS and namespace opt-in",
			body: jqProbeBody("sudo -n k3s kubectl -n gateway-system get gateways.gateway.networking.k8s.io "+name+" -o json",
				`.metadata.name == "`+name+`" and (`+gatewayListeners+`)`),
		})
	}
	for _, ns := range []string{"ci", "forge", "kyverno", "renovate", "products"} {
		spokeProbes = append(spokeProbes, runtimeProbe{
			id:    "psa-" + ns,
			title: ns + " enforces restricted Pod Security",
			body: jqProbeBody("sudo -n k3s kubectl get ns "+ns+" -o json",
				`.metadata.name == "`+ns+`" and .metadata.labels["pod-security.kubernetes.io/enforce"] == "restricted"`),
		})
	}
	for _, ns := range []string{"argocd", "cert-manager", "ci", "ci-build", "forge", "gateway-system", "kyverno", "monitoring", "products", "renovate"} {
		spokeProbes = append(spokeProbes, runtimeProbe{
			id:    "netpol-" + ns,
			title: ns + " denies ingress and egress by default",
			body: jqProbeBody("sudo -n k3s kubectl -n "+ns+" get networkpolicy default-deny-all -o json",
				`.metadata.namespace == "`+ns+`" and `+defaultDeny),
		})
	}

	var findings []Finding
	runTarget := func(target sshx.Target, probes []runtimeProbe) {
		var results map[string]string
		if client != nil {
			probeCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
			script := buildRuntimeProbeScript(probes)
			out, err := client.RunWithInput(probeCtx, target, strings.NewReader(script), "bash -s")
			cancel()
			if err == nil {
				results = parseRuntimeProbeOutput(out)
			}
		}
		for _, p := range probes {
			f := Finding{
				ID:       "rt-" + string(target) + "-" + p.id,
				Title:    p.title,
				Severity: SeverityCritical,
				Status:   StatusFail,
				Detail:   "Missing or invalid evidence on " + string(target),
			}
			val := results[p.id]
			switch {
			case val == "true":
				f.Status, f.Detail = StatusPass, "Verified on "+string(target)
			case p.id == "workers" && val == "idle":
				f.Status, f.Detail = StatusWarn, "No active worker to inspect. Re-run with --prove-worker or complete a deployment proof."
			}
			findings = append(findings, f)
		}
	}

	runTarget(sshx.TargetHub, hubProbes)
	runTarget(sshx.TargetSpoke, spokeProbes)
	return summarize("runtime", "", findings)
}
