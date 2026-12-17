package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
	"github.com/spf13/cobra"
)

func secretsBootstrapObserverCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "bootstrap-observer",
		Args:  cobra.NoArgs,
		Short: "Mint the Spoke observer token and metrics read token and store them encrypted for the credential gateway",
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
			rep, err := secrets.BootstrapObserver(ctx, secrets.BootstrapObserverOptions{
				Repo: env.RepoRoot,
				RunSpoke: func(ctx context.Context, command string) (string, error) {
					return client.Run(ctx, sshx.TargetSpoke, command)
				},
			})
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(rep)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Observer bootstrap %s (profiles=%s, token expires %s)\n",
				rep.Status, strings.Join(rep.UpdatedProfiles, ", "), rep.TokenExpires)
			fmt.Fprintln(cmd.OutOrStdout(), "Next: aitown configure secrets apply for spoke and hub, then restart vmauth-ingest, credential-gateway and hermes.")
			return nil
		},
	}
}
