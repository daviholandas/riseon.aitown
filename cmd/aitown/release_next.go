package main

import (
	"fmt"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/setup"
	"github.com/spf13/cobra"
)

func releaseNextCommand() *cobra.Command {
	var gitopsRepo string
	var cloudflared bool

	c := &cobra.Command{
		Use:   "next",
		Args:  cobra.NoArgs,
		Short: "Inspect local state and emit the next deterministic step for agents or operators",
		RunE: func(cmd *cobra.Command, _ []string) error {
			env, st, err := setupEnv()
			if err != nil {
				return err
			}
			ctx, cancel := signalContext()
			defer cancel()
			rep, err := setup.Next(ctx, setup.NextOptions{
				Env:         env,
				State:       st,
				GitOpsRepo:  gitopsRepo,
				Cloudflared: cloudflared,
			})
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(rep)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Step:    %s (%s)\nActor:   %s (tty=%t, approval_gate=%t)\nReady:   %t\nTitle:   %s\nReason:  %s\n",
				rep.StepID, rep.Phase, rep.Actor, rep.RequiresTTY, rep.ApprovalGate, rep.ReadyForRelease, rep.Title, rep.Reason)
			if len(rep.Blockers) > 0 {
				fmt.Fprintf(cmd.OutOrStdout(), "Blockers: %s\n", strings.Join(rep.Blockers, ", "))
			}
			if rep.Command != "" {
				fmt.Fprintf(cmd.OutOrStdout(), "Command: %s\n", rep.Command)
			}
			return nil
		},
	}
	c.Flags().StringVar(&gitopsRepo, "gitops-repo", "", "Override private GitOps repository URL without credentials")
	c.Flags().BoolVar(&cloudflared, "cloudflared", false, "Cloudflare Tunnel mode: require the spoke-cloudflared profile and publish the overlay with --cloudflared")
	return c
}
