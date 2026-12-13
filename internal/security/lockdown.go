package security

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

//go:embed lockdown.sh
var lockdownScript string

// LockdownResult describes the exact host and policies covered by approval.
type LockdownResult struct {
	Target      sshx.Target `json:"target"`
	Status      string      `json:"status"`
	TailnetIP   string      `json:"tailnet_ip"`
	User        string      `json:"user"`
	Fingerprint string      `json:"fingerprint"`
	PolicyHash  string      `json:"policy_hash"`
	Command     string      `json:"command"`
	Detail      string      `json:"detail"`
}

type LockdownReport struct {
	Hash    string           `json:"hash"`
	Results []LockdownResult `json:"results"`
}

func validLockdownHash(h string) bool {
	_, err := hex.DecodeString(h)
	return err == nil && len(h) == sha256.Size*2 && h == strings.ToLower(h)
}

// LockdownSSH inspects all targets over verified Tailnet SSH before making any
// change. Each staged firewall is confirmed from a new, non-multiplexed session.
func LockdownSSH(ctx context.Context, client *sshx.Client, cfg config.Config, target string, dryRun bool, approval string, onLocked func(sshx.Target) error) (LockdownReport, error) {
	var report LockdownReport
	if client == nil {
		return report, errors.New("SSH client required for Tailnet verification")
	}
	if !dryRun && !validLockdownHash(approval) {
		return report, errors.New("SSH lockdown requires separate --approve-plan <sha256> from security lockdown-ssh --dry-run")
	}
	roles := []sshx.Target{sshx.TargetHub, sshx.TargetSpoke}
	switch target {
	case "all":
	case "hub", "spoke":
		roles = []sshx.Target{sshx.Target(target)}
	default:
		return report, errors.New("lockdown target must be hub, spoke or all")
	}
	sessions := make(map[sshx.Target]*sshx.PinnedSession)
	for _, role := range roles {
		host := cfg.Hub
		if role == sshx.TargetSpoke {
			host = cfg.Spoke
		}
		ip, err := netip.ParseAddr(host.TailscaleIP)
		if err != nil {
			return report, fmt.Errorf("join %s to the Tailnet before requesting lockdown", role)
		}
		session, err := client.PinTailnet(role, ip)
		if err != nil {
			return report, err
		}
		if len(report.Results) > 0 && (report.Results[0].TailnetIP == ip.String() || report.Results[0].Fingerprint == session.Fingerprint()) {
			return report, errors.New("Hub and Spoke require distinct SSH identities and Tailnet addresses")
		}
		sessions[role] = session
		command := fmt.Sprintf("sudo -n bash -s -- inspect %s %s", role, ip)
		out, err := runLockdown(ctx, session, command)
		if err != nil || !validLockdownHash(out) {
			return report, fmt.Errorf("%s Tailnet preflight failed: check pinned SSH identity, passwordless sudo, Tailscale and the staged nftables policy", role)
		}
		report.Results = append(report.Results, LockdownResult{
			Target: role, Status: "planned", TailnetIP: ip.String(), User: host.SSHUser,
			Fingerprint: session.Fingerprint(), PolicyHash: out, Command: "nft -f /etc/aitown-nftables-tailnet.conf",
			Detail: "Disable public SSH on port 22, verify a fresh Tailnet SSH session with sudo, then persist (120s rollback timer)",
		})
	}
	data, err := json.Marshal(report.Results)
	if err != nil {
		return report, err
	}
	report.Hash = fmt.Sprintf("%x", sha256.Sum256(append(data, lockdownScript...)))
	if dryRun {
		return report, nil
	}
	if approval != report.Hash {
		return report, errors.New("SSH lockdown plan changed: run --dry-run again and obtain separate approval")
	}
	for i := range report.Results {
		row := &report.Results[i]
		if err := sessions[row.Target].SaveTailnetPin(); err != nil {
			return report, fmt.Errorf("pin %s private SSH route before applying: %w", row.Target, err)
		}
		if err := applyLockdown(ctx, sessions[row.Target], *row); err != nil {
			row.Status = "failed"
			return report, err
		}
		row.Status = "locked"
		row.Detail = "Confirmed fresh Tailnet SSH and persisted the verified firewall policy"
		if onLocked != nil {
			if err := onLocked(row.Target); err != nil {
				return report, fmt.Errorf("%s SSH locked, could not record private route; set %s.use_tailnet=true: %w", row.Target, row.Target, err)
			}
		}
	}
	return report, nil
}

func runLockdown(ctx context.Context, s *sshx.PinnedSession, command string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	out, err := s.Run(ctx, strings.NewReader(lockdownScript), command)
	return strings.TrimSpace(out), err
}

func applyLockdown(ctx context.Context, s *sshx.PinnedSession, row LockdownResult) error {
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return err
	}
	command := func(mode string) string {
		return fmt.Sprintf("sudo -n bash -s -- %s %s %s %s %x", mode, row.Target, row.TailnetIP, row.PolicyHash, token)
	}
	for _, mode := range []string{"stage", "commit"} {
		reply, err := runLockdown(ctx, s, command(mode))
		if err == nil && reply != fmt.Sprintf("%s:%x", mode, token) {
			err = errors.New("missing host confirmation")
		}
		if err != nil {
			// Try to recover immediately even on operator cancellation. The host
			// timer remains independent of the workstation and this connection.
			_, recoveryErr := runLockdown(context.WithoutCancel(ctx), s, command("rollback"))
			if recoveryErr != nil {
				return fmt.Errorf("%s lockdown %s failed and recovery could not be confirmed; allow 120s for host rollback and verify access: %w", row.Target, mode, err)
			}
			return fmt.Errorf("%s lockdown %s failed; recovery requested, verify access before retrying: %w", row.Target, mode, err)
		}
	}
	return nil
}
