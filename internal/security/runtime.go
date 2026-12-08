package security

import (
	"context"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

// AuditRuntime executes live read-only SSH security probes on Hub and Spoke nodes.
func AuditRuntime(ctx context.Context, client *sshx.Client) AuditReport {
	var findings []Finding
	probe := func(id, title string, sev Severity, target sshx.Target, cmd, mustContain string) {
		if client == nil {
			findings = append(findings, Finding{ID: id, Title: title, Status: StatusFail, Severity: sev, Detail: "ssh client not initialized"})
			return
		}
		out, err := client.Run(ctx, target, cmd)
		if err != nil {
			findings = append(findings, Finding{ID: id, Title: title, Status: StatusFail, Severity: sev, Detail: err.Error()})
			return
		}
		if mustContain != "" && !strings.Contains(out, mustContain) {
			findings = append(findings, Finding{ID: id, Title: title, Status: StatusFail, Severity: sev, Detail: "missing expected output: " + mustContain})
			return
		}
		findings = append(findings, Finding{ID: id, Title: title, Status: StatusPass, Severity: sev, Detail: "verified on " + string(target)})
	}

	probe("rt-hub-nftables", "Hub nftables input hook active", SeverityCritical, sshx.TargetHub, "sudo nft list chain inet aitown_filter input", "policy drop")
	probe("rt-hub-gvisor", "Hub gVisor runsc runtime registered in Docker", SeverityCritical, sshx.TargetHub, "sudo docker info --format '{{json .Runtimes}}'", "runsc")
	probe("rt-hub-docker-user", "Hub DOCKER-USER firewall rule active", SeverityCritical, sshx.TargetHub, "sudo iptables -S DOCKER-USER", "-A DOCKER-USER")
	probe("rt-hub-hermes-isolation", "Hub Hermes container has zero docker.sock mount", SeverityCritical, sshx.TargetHub, "sudo docker inspect aitown-hermes --format '{{json .Mounts}}' | grep -qv docker.sock && echo clean", "clean")
	probe("rt-spoke-nftables", "Spoke nftables input hook active", SeverityCritical, sshx.TargetSpoke, "sudo nft list chain inet aitown_filter input", "policy drop")
	probe("rt-spoke-psa", "Spoke cluster namespaces enforce PSA", SeverityCritical, sshx.TargetSpoke, "sudo k3s kubectl get ns -o jsonpath='{.items[*].metadata.labels}'", "pod-security.kubernetes.io/enforce")
	probe("rt-spoke-netpol", "Spoke default-deny NetworkPolicies present", SeverityCritical, sshx.TargetSpoke, "sudo k3s kubectl get networkpolicy -A", "default-deny-all")

	return summarize("runtime", "", findings)
}
