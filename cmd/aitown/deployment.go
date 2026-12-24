package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/readiness"
	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"github.com/daviholandas/riseon.aitown/internal/security"
	"github.com/daviholandas/riseon.aitown/internal/setup"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
	"github.com/spf13/cobra"
)

func deploymentCommand(name string) *cobra.Command {
	var repo, approval string
	c := &cobra.Command{Use: name, Args: cobra.NoArgs, Short: map[string]string{
		"plan": "Preview deployment to both existing servers", "apply": "Converge both servers using an approved plan", "resume": "Reconcile interrupted setup using a reviewed plan",
	}[name], RunE: func(cmd *cobra.Command, _ []string) error {
		env, st, err := setupEnv()
		if err != nil {
			return err
		}
		repoURL := strings.TrimSpace(repo)
		if repoURL == "" {
			repoURL = strings.TrimSpace(st.GitOpsRepo)
		}
		if repoURL == "" {
			return errors.New("a credential-free private GitOps URL is required (pass --gitops-repo or run aitown gitops publish)")
		}
		self, err := os.Executable()
		if err != nil {
			return err
		}
		if name != "plan" && approval == "" {
			return errors.New("a reviewed --approve-plan digest is required")
		}
		ctx, cancel := signalContext()
		defer cancel()
		runner := setup.NewRunner(env, setup.RunnerDeps{Self: self, HomeDir: os.Getenv("HOME"), Exec: execChild})
		res, err := runner.Run(ctx, setup.RunRequest{ActionID: "deployment", Approve: approval, Values: map[string]string{"gitops_repo": repoURL}}, func(e setup.Event) {
			if !flagJSON {
				fmt.Fprintln(cmd.ErrOrStderr(), e.Line)
			}
		})
		if err != nil {
			return err
		}
		if flagJSON {
			return printJSON(res)
		}
		if res.Approval != nil {
			for _, line := range res.Approval.Summary {
				fmt.Fprintln(cmd.OutOrStdout(), line)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "SHA-256 %s\n", res.Approval.Hash)
		}
		fmt.Fprintln(cmd.OutOrStdout(), res.Message)
		return nil
	}}
	c.Flags().StringVar(&repo, "gitops-repo", "", "Private GitOps repository URL without credentials (defaults to saved state)")
	if name != "plan" {
		c.Flags().StringVar(&approval, "approve-plan", "", "Reviewed deployment SHA-256")
	}
	return c
}

func verifyCommand(final bool) *cobra.Command {
	name := "verify"
	if final {
		name = "check"
	}
	return &cobra.Command{Use: name, Args: cobra.NoArgs, Short: "Verify repository, live security and service health", RunE: func(cmd *cobra.Command, _ []string) error {
		client, cfg, err := loadClient()
		if err != nil {
			return err
		}
		ctx, stop := signalContext()
		defer stop()
		ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
		defer cancel()
		local := security.AuditStatic(resolveRepoDir())
		live := security.AuditRuntime(ctx, client)
		smoke := readiness.Smoke(ctx, client, "all")
		ok := local.Status == "success" && live.Status == "success" && smoke.Healthy && live.ChecksTotal > 0 && len(smoke.Probes) > 0
		checks := map[string]bool{}
		if final {
			for _, role := range []sshx.Target{sshx.TargetHub, sshx.TargetSpoke} {
				_, e := client.Run(ctx, role, `sudo -n cmp /etc/nftables.conf /etc/aitown-nftables-tailnet.conf && sudo -n nft -n list chain inet aitown_filter input | grep -F 'iifname != "tailscale0" tcp dport 22 drop comment "aitown-ssh-tailnet"' >/dev/null`)
				checks[string(role)] = e == nil
				ok = ok && e == nil
			}
			rev, err := client.Run(ctx, sshx.TargetHub, "sudo -n cat /opt/aitown/.aitown-revision")
			st, e := setup.LoadState(setup.StatePath(flagConfig))
			checks["worker_proof"] = err == nil && e == nil && setup.WorkerVerified(st, cfg, strings.TrimSpace(rev), time.Now())
			ok = ok && checks["worker_proof"] && local.Warnings == 0 && cfg.Hub.UseTailnet && cfg.Spoke.UseTailnet
			for _, finding := range live.Findings {
				if finding.Status == security.StatusWarn && finding.ID != "rt-hub-workers" {
					ok = false
				}
			}
			// The same proof the guided lockdown requires, so `release next` can advance after the CLI lockdown.
			if ok {
				if err := setup.RecordLockdownVerified(flagConfig); err != nil {
					return fmt.Errorf("verification passed but could not record it: %w", err)
				}
			}
		}
		if flagJSON {
			if err := printJSON(map[string]any{"verified": ok, "static": local, "runtime": live, "smoke": smoke, "lockdown": checks}); err != nil {
				return err
			}
		} else {
			fmt.Fprintf(cmd.OutOrStdout(), "Static %d/%d  Runtime %d/%d  Warnings %d  Verified %t\n", local.Passed, local.ChecksTotal, live.Passed, live.ChecksTotal, live.Warnings+local.Warnings, ok)
			fmt.Fprint(cmd.OutOrStdout(), readiness.FormatTable(smoke))
		}
		if !ok {
			return errors.New("verification incomplete; inspect --json for missing evidence")
		}
		return nil
	}}
}

func reconcileWorkerAudit(ctx context.Context, client *sshx.Client, cfg config.Config, configPath string, proveWorker bool, rep *security.AuditReport) {
	if rep == nil || client == nil {
		return
	}
	idx := -1
	for i := range rep.Findings {
		if rep.Findings[i].ID == "rt-hub-workers" {
			idx = i
			break
		}
	}
	if idx < 0 || rep.Findings[idx].Status != security.StatusWarn {
		return
	}
	readHubRevision := func() string {
		revCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		rev, err := client.Run(revCtx, sshx.TargetHub, "sudo -n cat /opt/aitown/.aitown-revision")
		if err != nil {
			return ""
		}
		return strings.TrimSpace(rev)
	}
	if proveWorker {
		if err := security.ProveWorker(ctx, client); err != nil {
			rep.Findings[idx].Status = security.StatusFail
			rep.Findings[idx].Detail = "Disposable gVisor worker proof failed on hub"
			if rep.Warnings > 0 {
				rep.Warnings--
			}
			rep.Failed++
			rep.Status = "failed"
			return
		}
		if rev := readHubRevision(); rev != "" {
			_ = setup.RecordWorkerVerified(configPath, cfg, rev)
		}
		rep.Findings[idx].Status = security.StatusPass
		rep.Findings[idx].Detail = "Verified via disposable gVisor worker proof on hub"
		if rep.Warnings > 0 {
			rep.Warnings--
		}
		rep.Passed++
		return
	}
	if rev := readHubRevision(); rev != "" {
		if st, err := setup.LoadState(setup.StatePath(configPath)); err == nil && setup.WorkerVerified(st, cfg, rev, time.Now()) {
			rep.Findings[idx].Status = security.StatusPass
			rep.Findings[idx].Detail = "Idle; disposable gVisor worker proof verified for current Hub revision"
			if rep.Warnings > 0 {
				rep.Warnings--
			}
			rep.Passed++
		}
	}
}
func secretsPrepareCommand() *cobra.Command {
	var useStdin, bootstrap, cloudflared bool
	var ageRecipient string
	c := &cobra.Command{
		Use:   "prepare",
		Args:  cobra.NoArgs,
		Short: "Preview missing secret inputs or encrypt them from JSON on stdin",
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts := secrets.PrepareOptions{
				Repo:        resolveRepoDir(),
				Cloudflared: cloudflared,
				Bootstrap:   bootstrap,
			}
			writeJSON := func(v any) error {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(v)
			}
			if !useStdin {
				items, err := secrets.MissingProfiles(opts)
				if err != nil {
					return err
				}
				if flagJSON {
					return writeJSON(items)
				}
				if len(items) == 0 {
					fmt.Fprintln(cmd.OutOrStdout(), "All required secret profiles are present.")
					return nil
				}
				for _, item := range items {
					fmt.Fprintf(cmd.OutOrStdout(), "%s: required=[%s] one_or_more=[%s] generated=[%s]\n",
						item.Profile,
						strings.Join(item.Required, ", "),
						strings.Join(item.OneOrMore, ", "),
						strings.Join(item.Generated, ", "),
					)
				}
				return nil
			}
			const maxStdinBytes = 1 << 20
			raw, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), maxStdinBytes+1))
			if err != nil {
				return errors.New("cannot read JSON input from stdin")
			}
			if len(raw) > maxStdinBytes {
				return errors.New("stdin payload exceeds 1 MiB limit")
			}
			dec := json.NewDecoder(bytes.NewReader(raw))
			var values secrets.ProfileValues
			if err := dec.Decode(&values); err != nil || values == nil {
				return errors.New("invalid JSON input on stdin")
			}
			var extra any
			if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
				return errors.New("invalid JSON input on stdin")
			}
			rec := strings.TrimSpace(ageRecipient)
			if rec == "" {
				rec = strings.TrimSpace(os.Getenv("SOPS_AGE_RECIPIENTS"))
			}
			if rec == "" {
				keyFile := strings.TrimSpace(os.Getenv("SOPS_AGE_KEY_FILE"))
				if keyFile == "" {
					home, err := os.UserHomeDir()
					if err != nil {
						return errors.New("cannot resolve age key path; pass --age or set SOPS_AGE_RECIPIENTS")
					}
					keyFile = filepath.Join(home, ".config", "sops", "age", "keys.txt")
				}
				rec, err = setup.AgeRecipient(keyFile)
				if err != nil {
					return err
				}
			}
			ctx, cancel := signalContext()
			defer cancel()
			created, err := secrets.PrepareProfiles(ctx, nil, opts, rec, values)
			if err != nil {
				return err
			}
			if flagJSON {
				return writeJSON(map[string]any{"created": created, "status": "encrypted"})
			}
			for _, name := range created {
				fmt.Fprintf(cmd.OutOrStdout(), "Encrypted %s\n", name)
			}
			return nil
		},
	}
	c.Flags().BoolVar(&useStdin, "stdin", false, "Read profile key/value JSON object from stdin")
	c.Flags().BoolVar(&bootstrap, "bootstrap", false, "Defer Forgejo-dependent profiles during first boot")
	c.Flags().BoolVar(&cloudflared, "cloudflared", false, "Include the optional spoke-cloudflared profile")
	c.Flags().StringVar(&ageRecipient, "age", "", "Age public recipient (defaults to $SOPS_AGE_RECIPIENTS or local age key)")
	return c
}

func registerReleaseCommands() {
	secretsCmd.AddCommand(secretsPrepareCommand(), secretsInitCommand(), secretsBootstrapForgejoCommand(), secretsBootstrapObserverCommand(), secretsBootstrapHousekeeperOpsCommand(), secretsBootstrapImportCommand())
	gitopsCmd.AddCommand(gitopsPublishCommand())
	configureCmd.AddCommand(deploymentCommand("plan"), deploymentCommand("apply"), deploymentCommand("resume"), verifyCommand(false), integrationsCommand())
	release := &cobra.Command{Use: "release", Short: "Check deployment release readiness", GroupID: groupVerify}
	release.AddCommand(verifyCommand(true), releaseNextCommand(), releaseDrillCommand())
	rootCmd.AddCommand(release)
	securityAuditCmd.Flags().Bool("full", false, "Run repository and live checks (default)")
	securityAuditCmd.MarkFlagsMutuallyExclusive("full", "static")
}
