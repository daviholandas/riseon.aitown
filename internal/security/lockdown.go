package security

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

// LockdownResult describes a Tailnet-only SSH firewall lockdown outcome for one VPS node.
type LockdownResult struct {
	Target    string `json:"target"`
	Status    string `json:"status"` // planned | locked
	TailnetIP string `json:"tailnet_ip,omitempty"`
	Command   string `json:"command"`
	Detail    string `json:"detail"`
}

// LockdownSSH restricts SSH ingress strictly to tailscale0 after verifying active Tailnet IPv4 connectivity.
func LockdownSSH(ctx context.Context, client *sshx.Client, target, remoteRepoDir string, dryRun bool) ([]LockdownResult, error) {
	t := strings.ToLower(strings.TrimSpace(target))
	if t == "" {
		t = "all"
	}
	var roles []sshx.Target
	switch t {
	case "hub":
		roles = []sshx.Target{sshx.TargetHub}
	case "spoke":
		roles = []sshx.Target{sshx.TargetSpoke}
	case "all":
		roles = []sshx.Target{sshx.TargetHub, sshx.TargetSpoke}
	default:
		return nil, fmt.Errorf("invalid target %q (allowed: hub, spoke, all)", target)
	}

	repo := strings.TrimSpace(remoteRepoDir)
	if repo == "" {
		repo = config.RemoteRepoDir
	}
	if strings.ContainsAny(repo, " \t\r\n;&|`$<>'\"") {
		return nil, fmt.Errorf("invalid remote repository path %q", remoteRepoDir)
	}
	repo = path.Clean(repo)

	var results []LockdownResult
	for _, role := range roles {
		playbook := path.Join(repo, "ansible", string(role)+".yml")
		cmd := fmt.Sprintf("sudo ansible-playbook -i localhost, -c local --tags nftables -e ssh_public_enabled=false %s", playbook)
		if dryRun {
			results = append(results, LockdownResult{
				Target:  string(role),
				Status:  "planned",
				Command: cmd,
				Detail:  "dry-run: would verify active 100.x Tailnet IPv4 and disable public port 22/tcp",
			})
			continue
		}
		if client == nil {
			return results, fmt.Errorf("ssh client is required when --dry-run is false")
		}

		ipOut, err := client.Run(ctx, role, "tailscale ip -4")
		if err != nil {
			return results, fmt.Errorf("abort %s lockdown (tailscale precheck failed): %w", role, err)
		}
		tailnetIP := firstNonEmptyLine(ipOut)
		if !strings.HasPrefix(tailnetIP, "100.") {
			return results, fmt.Errorf("abort %s lockdown: tailscale0 has no active 100.x IPv4 address (got %q)", role, tailnetIP)
		}

		if _, err := client.Run(ctx, role, cmd); err != nil {
			return results, fmt.Errorf("apply nftables SSH lockdown on %s: %w", role, err)
		}
		results = append(results, LockdownResult{
			Target:    string(role),
			Status:    "locked",
			TailnetIP: tailnetIP,
			Command:   cmd,
			Detail:    "public port 22/tcp disabled; SSH permitted strictly on tailscale0 (" + tailnetIP + ")",
		})
	}
	return results, nil
}

func firstNonEmptyLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
