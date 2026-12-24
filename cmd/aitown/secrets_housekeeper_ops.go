package main

import (
	"context"
	"fmt"

	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
	"github.com/spf13/cobra"
)

func secretsBootstrapHousekeeperOpsCommand() *cobra.Command {
	var ageRecipient string
	c := &cobra.Command{
		Use:   "bootstrap-housekeeper-ops",
		Args:  cobra.NoArgs,
		Short: "Mint the least-privilege Spoke token of the Housekeeper fixed actions and store it encrypted",
		RunE: func(cmd *cobra.Command, _ []string) error {
			env, _, err := setupEnv()
			if err != nil {
				return err
			}
			client, _, err := loadClient()
			if err != nil {
				return err
			}
			ctx, cancel := signalContext()
			defer cancel()
			rep, err := secrets.BootstrapHousekeeperOps(ctx, secrets.BootstrapHousekeeperOpsOptions{
				Repo: env.RepoRoot,
				RunSpoke: func(ctx context.Context, command string) (string, error) {
					return client.Run(ctx, sshx.TargetSpoke, command)
				},
				AgeRecipient: func() (string, error) { return resolveAgeRecipient(ageRecipient) },
			})
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(rep)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Housekeeper Spoke ops bootstrap %s (profile=%s, token expires %s)\n",
				rep.Status, rep.Profile, rep.TokenExpires)
			fmt.Fprintln(cmd.OutOrStdout(), "Next: aitown configure secrets apply --target hub")
			return nil
		},
	}
	c.Flags().StringVar(&ageRecipient, "age", "", "Age public recipient used when creating the profile (defaults to $SOPS_AGE_RECIPIENTS or local age key)")
	return c
}
