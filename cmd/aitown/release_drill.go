package main

import (
	"context"
	"fmt"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/setup"
	"github.com/spf13/cobra"
)

func releaseDrillCommand() *cobra.Command {
	var target string
	var skipBackup bool

	c := &cobra.Command{
		Use:   "drill",
		Args:  cobra.NoArgs,
		Short: "Trigger initial backups and run non-destructive SQLite restore drills on Hub and Spoke",
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, _, err := loadClient()
			if err != nil {
				return err
			}
			ctx, stop := signalContext()
			defer stop()
			ctx, cancel := context.WithTimeout(ctx, 45*time.Minute)
			defer cancel()

			rep, err := setup.RunBackupDrill(ctx, client, flagConfig, target, !skipBackup, time.Now())
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(rep)
			}
			for _, r := range rep.Results {
				fmt.Fprintf(cmd.OutOrStdout(), "%-6s restore drill %s (verified_at=%d)\n", r.Target, r.Status, r.VerifiedAt)
			}
			return nil
		},
	}
	c.Flags().StringVar(&target, "target", "all", "Drill target: hub | spoke | all")
	c.Flags().BoolVar(&skipBackup, "skip-backup", false, "Run restore drill against existing latest snapshots without triggering a new backup")
	return c
}
