package setup

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

// DrillRunner executes remote host backup and restore-drill commands over pinned SSH.
type DrillRunner interface {
	Run(ctx context.Context, target sshx.Target, remoteCmd string) (string, error)
}

// DrillNodeResult reports the backup and restore-drill status of one node.
type DrillNodeResult struct {
	Target     string `json:"target"`
	Status     string `json:"status"`
	VerifiedAt int64  `json:"verified_at"`
}

// DrillReport summarizes restore drills executed across Hub and/or Spoke.
type DrillReport struct {
	Status  string            `json:"status"`
	Results []DrillNodeResult `json:"results"`
}

// RunBackupDrill optionally triggers fresh backups and runs non-destructive SQLite/restic restore drills
// on Hub and/or Spoke, recording verified timestamps in setup-state.yaml.
func RunBackupDrill(ctx context.Context, ssh DrillRunner, configPath, target string, triggerBackup bool, now time.Time) (DrillReport, error) {
	if ssh == nil {
		return DrillReport{}, errors.New("SSH client required for backup restore drill")
	}
	t := strings.TrimSpace(target)
	if t == "" {
		t = "all"
	}
	var roles []string
	switch t {
	case "all":
		roles = []string{"hub", "spoke"}
	case "hub", "spoke":
		roles = []string{t}
	default:
		return DrillReport{}, fmt.Errorf("invalid target %q (allowed: hub, spoke, all)", target)
	}
	if now.IsZero() {
		now = time.Now()
	}

	var results []DrillNodeResult
	for _, role := range roles {
		switch role {
		case "hub":
			if triggerBackup {
				if _, err := ssh.Run(ctx, sshx.TargetHub, "sudo -n systemctl start aitown-hub-backup.service"); err != nil {
					return DrillReport{Status: "failed", Results: results}, fmt.Errorf("trigger hub backup: %w", err)
				}
			}
			if _, err := ssh.Run(ctx, sshx.TargetHub, "cd /opt/aitown && sudo -n make backup-restore-drill ROLE=hub"); err != nil {
				return DrillReport{Status: "failed", Results: results}, fmt.Errorf("hub restore drill: %w", err)
			}

		case "spoke":
			if triggerBackup {
				if _, err := ssh.Run(ctx, sshx.TargetSpoke, "sudo -n systemctl start aitown-spoke-backup.service"); err != nil {
					return DrillReport{Status: "failed", Results: results}, fmt.Errorf("trigger spoke k3s backup: %w", err)
				}
				ts := now.Unix()
				jobs := []struct {
					ns, cron, job string
				}{
					{"forge", "forgejo-backup", fmt.Sprintf("forgejo-backup-drill-%d", ts)},
					{"ci", "woodpecker-backup", fmt.Sprintf("woodpecker-backup-drill-%d", ts)},
				}
				for _, j := range jobs {
					createCmd := fmt.Sprintf("sudo -n k3s kubectl -n %s create job --from=cronjob/%s %s", j.ns, j.cron, j.job)
					waitCmd := fmt.Sprintf("sudo -n k3s kubectl -n %s wait --for=condition=complete job/%s --timeout=15m", j.ns, j.job)
					cleanupCmd := fmt.Sprintf("sudo -n k3s kubectl -n %s delete job/%s --ignore-not-found", j.ns, j.job)
					if _, err := ssh.Run(ctx, sshx.TargetSpoke, createCmd); err != nil {
						return DrillReport{Status: "failed", Results: results}, fmt.Errorf("create %s backup job: %w", j.cron, err)
					}
					_, waitErr := ssh.Run(ctx, sshx.TargetSpoke, waitCmd)
					cleanCtx, cancelClean := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
					_, _ = ssh.Run(cleanCtx, sshx.TargetSpoke, cleanupCmd)
					cancelClean()
					if waitErr != nil {
						return DrillReport{Status: "failed", Results: results}, fmt.Errorf("wait %s backup job: %w", j.cron, waitErr)
					}
				}
			}
			if _, err := ssh.Run(ctx, sshx.TargetSpoke, "cd /opt/aitown && sudo -n make backup-restore-drill ROLE=spoke"); err != nil {
				return DrillReport{Status: "failed", Results: results}, fmt.Errorf("spoke restore drill: %w", err)
			}
		}

		verifiedAt := now.Unix()
		if err := RecordBackupDrill(configPath, role, verifiedAt); err != nil {
			return DrillReport{Status: "failed", Results: results}, err
		}
		results = append(results, DrillNodeResult{
			Target:     role,
			Status:     "verified",
			VerifiedAt: verifiedAt,
		})
	}
	return DrillReport{Status: "verified", Results: results}, nil
}
