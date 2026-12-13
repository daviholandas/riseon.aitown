package setup

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

type stubDrillSSH struct {
	calls     []string
	failMatch string
}

func (s *stubDrillSSH) Run(_ context.Context, target sshx.Target, cmd string) (string, error) {
	entry := string(target) + ": " + cmd
	s.calls = append(s.calls, entry)
	if s.failMatch != "" && strings.Contains(cmd, s.failMatch) {
		return "", errors.New("injected failure")
	}
	return "ok", nil
}

func TestRunBackupDrillValidationAndExecution(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0)
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")

	if _, err := RunBackupDrill(ctx, nil, cfgPath, "all", true, now); err == nil {
		t.Fatal("expected nil SSH client to fail")
	}
	if _, err := RunBackupDrill(ctx, &stubDrillSSH{}, cfgPath, "bogus", true, now); err == nil {
		t.Fatal("expected invalid target to fail")
	}

	t.Run("all targets with initial backups and job cleanup", func(t *testing.T) {
		ssh := &stubDrillSSH{}
		rep, err := RunBackupDrill(ctx, ssh, cfgPath, "all", true, now)
		if err != nil {
			t.Fatalf("RunBackupDrill failed: %v", err)
		}
		if rep.Status != "verified" || len(rep.Results) != 2 {
			t.Fatalf("unexpected drill report: %+v", rep)
		}
		joined := strings.Join(ssh.calls, "\n")
		for _, want := range []string{
			"hub: sudo -n systemctl start aitown-hub-backup.service",
			"hub: cd /opt/aitown && sudo -n make backup-restore-drill ROLE=hub",
			"spoke: sudo -n systemctl start aitown-spoke-backup.service",
			"forgejo-backup-drill-1700000000",
			"woodpecker-backup-drill-1700000000",
			"delete job/forgejo-backup-drill-1700000000",
			"spoke: cd /opt/aitown && sudo -n make backup-restore-drill ROLE=spoke",
		} {
			if !strings.Contains(joined, want) {
				t.Fatalf("missing expected drill command %q in:\n%s", want, joined)
			}
		}
		st, err := LoadState(StatePath(cfgPath))
		if err != nil {
			t.Fatal(err)
		}
		if st.BackupDrillAt["hub"] != now.Unix() || st.BackupDrillAt["spoke"] != now.Unix() {
			t.Fatalf("expected recorded BackupDrillAt for hub & spoke, got %+v", st.BackupDrillAt)
		}
	})

	t.Run("skip-backup mode and partial failure does not record failing node", func(t *testing.T) {
		cfg2 := filepath.Join(t.TempDir(), "config.yaml")
		ssh := &stubDrillSSH{failMatch: "ROLE=spoke"}
		if _, err := RunBackupDrill(ctx, ssh, cfg2, "all", false, now); err == nil {
			t.Fatal("expected spoke drill failure")
		}
		st, _ := LoadState(StatePath(cfg2))
		if st.BackupDrillAt["hub"] != now.Unix() || st.BackupDrillAt["spoke"] != 0 {
			t.Fatalf("expected hub recorded and spoke zero after spoke failure, got %+v", st.BackupDrillAt)
		}
	})
}
