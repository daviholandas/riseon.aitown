package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
	"github.com/spf13/cobra"
)

func startForgejoSSHTunnel(ctx context.Context, client *sshx.Client) (string, func(), error) {
	ep, err := client.EndpointFor(sshx.TargetSpoke)
	if err != nil {
		return "", nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, fmt.Errorf("allocate local tunnel port: %w", err)
	}
	localPort := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	remotePort := 13000 + (localPort % 1000)

	fwdCtx, cancel := context.WithCancel(ctx)
	args := client.BaseArgs(ep)
	args = append(args,
		"-o", "ExitOnForwardFailure=yes",
		"-L", fmt.Sprintf("127.0.0.1:%d:127.0.0.1:%d", localPort, remotePort),
		ep.User+"@"+ep.Host,
		"--",
		fmt.Sprintf("sudo -n k3s kubectl -n forge port-forward --address 127.0.0.1 svc/forgejo-http %d:3000", remotePort),
	)
	cmd := exec.CommandContext(fwdCtx, "ssh", args...)
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf
	if err := cmd.Start(); err != nil {
		cancel()
		return "", nil, fmt.Errorf("start SSH tunnel to Spoke Forgejo: %w", err)
	}
	cleanup := func() {
		cancel()
		_ = cmd.Wait()
	}
	return fmt.Sprintf("http://127.0.0.1:%d", localPort), cleanup, nil
}

func secretsBootstrapForgejoCommand() *cobra.Command {
	var waitTimeout time.Duration
	var forgeURL, ageRecipient string
	var viaSSHTunnel bool

	c := &cobra.Command{
		Use:   "bootstrap-forgejo",
		Args:  cobra.NoArgs,
		Short: "Provision Forgejo bots and Woodpecker OAuth via API and encrypt wave-2 SOPS profiles",
		RunE: func(cmd *cobra.Command, _ []string) error {
			env, _, err := setupEnv()
			if err != nil {
				return err
			}
			rec, err := resolveAgeRecipient(ageRecipient)
			if err != nil {
				return err
			}
			internalDom := strings.TrimSpace(env.Config.InternalDomain)
			if internalDom == "" && env.Config.Domain != "" && env.Config.Domain != "example.com" {
				internalDom = "internal." + env.Config.Domain
			}
			fURL := strings.TrimSpace(forgeURL)
			if fURL == "" {
				fURL = strings.TrimSpace(env.Config.Forge.URL)
			}
			if fURL == "" && internalDom != "" {
				fURL = "https://forge." + internalDom
			}
			wpURL := ""
			if internalDom != "" {
				wpURL = "https://ci." + internalDom
			}

			ctx, cancel := signalContext()
			defer cancel()

			if viaSSHTunnel {
				client, _, cErr := loadClient()
				if cErr != nil {
					return cErr
				}
				if wpURL == "" {
					return errors.New("internal_domain or domain must be configured before bootstrap-forgejo")
				}
				tunURL, cleanup, tErr := startForgejoSSHTunnel(ctx, client)
				if tErr != nil {
					return tErr
				}
				defer cleanup()
				fURL = tunURL
			}

			rep, err := secrets.BootstrapForgejo(ctx, secrets.BootstrapForgejoOptions{
				Repo:          env.RepoRoot,
				AgeRecipient:  rec,
				ForgeURL:      fURL,
				WoodpeckerURL: wpURL,
				WaitTimeout:   waitTimeout,
				Prompt:        newTerminalPromptIO(),
			})
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(rep)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Forgejo bootstrap %s (bots=%d profiles=%s)\n",
				rep.Status, len(rep.BotsProvisioned), strings.Join(rep.CreatedProfiles, ", "))
			return nil
		},
	}
	c.Flags().DurationVar(&waitTimeout, "wait", 10*time.Minute, "Maximum time to wait for Forgejo API readiness")
	c.Flags().StringVar(&forgeURL, "forge-url", "", "Override Forgejo URL (defaults to config forge.url)")
	c.Flags().BoolVar(&viaSSHTunnel, "via-ssh-port-forward", false, "Connect to Forgejo over a pinned SSH kubectl port-forward instead of Tailnet DNS")
	c.Flags().StringVar(&ageRecipient, "age", "", "Age public recipient (defaults to $SOPS_AGE_RECIPIENTS or local age key)")
	return c
}
