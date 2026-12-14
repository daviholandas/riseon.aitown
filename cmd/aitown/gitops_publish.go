package main

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/provision"
	"github.com/daviholandas/riseon.aitown/internal/setup"
	"github.com/spf13/cobra"
)

func gitopsPublishCommand() *cobra.Command {
	var repoURL, domain, internalDomain, branch string
	var createPrivate, dryRun, cloudflared bool

	c := &cobra.Command{
		Use:   "publish",
		Args:  cobra.NoArgs,
		Short: "Render and push the private Spoke GitOps overlay without touching the local repo",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load(flagConfig)
			// Without config.yaml only the flags supply domains: the example values must never reach the overlay.
			if errors.Is(err, fs.ErrNotExist) {
				cfg = config.Config{}
			} else if err != nil {
				return err
			}
			d := strings.TrimSpace(domain)
			if d == "" {
				d = cfg.Domain
			}
			id := strings.TrimSpace(internalDomain)
			if id == "" {
				id = cfg.InternalDomain
			}
			var tunnel *bool // unset keeps the published overlay's choice
			if cmd.Flags().Changed("cloudflared") {
				tunnel = &cloudflared
			}
			ctx, cancel := signalContext()
			defer cancel()
			rep, err := provision.PublishSpokeGitOps(ctx, provision.GitOpsPublishOptions{
				RepoDir:        resolveRepoDir(),
				Domain:         d,
				InternalDomain: id,
				RepoURL:        repoURL,
				Branch:         branch,
				CreatePrivate:  createPrivate,
				DryRun:         dryRun,
				Cloudflared:    tunnel,
			})
			if err != nil {
				return err
			}
			if !dryRun {
				if recErr := setup.RecordGitOpsRepo(flagConfig, rep.RepoURL); recErr != nil {
					return recErr
				}
			}
			if flagJSON {
				return printJSON(rep)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "GitOps %s (%s branch=%s files=%d cloudflared=%t commit=%s)\n",
				rep.Status, rep.RepoURL, rep.Branch, rep.FilesCount, rep.Cloudflared, rep.Commit)
			return nil
		},
	}
	c.Flags().StringVar(&repoURL, "repo-url", "", "Credential-free private GitOps repository URL (required)")
	c.Flags().BoolVar(&createPrivate, "create-private", false, "Create private GitHub repository when missing (requires https://github.com/<owner>/<repo>)")
	c.Flags().StringVar(&domain, "domain", "", "Primary public domain (defaults to config.yaml)")
	c.Flags().StringVar(&internalDomain, "internal-domain", "", "Private Tailnet domain (defaults to config.yaml)")
	c.Flags().StringVar(&branch, "branch", "main", "Target Git branch for the GitOps overlay")
	c.Flags().BoolVar(&cloudflared, "cloudflared", false, "Run the Cloudflare Tunnel (needs the spoke-cloudflared secret); omit to keep the published setting (off for a new overlay), --cloudflared=false turns it off")
	c.Flags().BoolVar(&dryRun, "dry-run", false, "Render and verify overlay in a temporary directory without pushing")
	_ = c.MarkFlagRequired("repo-url")
	return c
}
