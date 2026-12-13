package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"github.com/daviholandas/riseon.aitown/internal/setup"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

type terminalPromptIO struct {
	in  *os.File
	out io.Writer
	rdr *bufio.Reader
}

func newTerminalPromptIO() *terminalPromptIO {
	return &terminalPromptIO{
		in:  os.Stdin,
		out: os.Stdout,
		rdr: bufio.NewReader(os.Stdin),
	}
}

func (t *terminalPromptIO) IsTTY() bool {
	return term.IsTerminal(int(t.in.Fd()))
}

func (t *terminalPromptIO) Printf(format string, args ...any) {
	fmt.Fprintf(t.out, format, args...)
}

func (t *terminalPromptIO) ReadLine(prompt, defaultVal string) (string, error) {
	if defaultVal != "" {
		fmt.Fprintf(t.out, "%s [%s]: ", prompt, defaultVal)
	} else {
		fmt.Fprintf(t.out, "%s: ", prompt)
	}
	line, err := t.rdr.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	v := strings.TrimSpace(line)
	if v == "" {
		return defaultVal, nil
	}
	return v, nil
}

func (t *terminalPromptIO) ReadSecret(prompt string) (string, error) {
	fmt.Fprintf(t.out, "%s: ", prompt)
	raw, err := term.ReadPassword(int(t.in.Fd()))
	fmt.Fprintln(t.out)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

func resolveAgeRecipient(flagAge string) (string, error) {
	rec := strings.TrimSpace(flagAge)
	if rec == "" {
		rec = strings.TrimSpace(os.Getenv("SOPS_AGE_RECIPIENTS"))
	}
	if rec != "" {
		return rec, nil
	}
	keyFile := strings.TrimSpace(os.Getenv("SOPS_AGE_KEY_FILE"))
	if keyFile == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", errors.New("cannot resolve age key path; pass --age or set SOPS_AGE_RECIPIENTS")
		}
		keyFile = filepath.Join(home, ".config", "sops", "age", "keys.txt")
	}
	return setup.AgeRecipient(keyFile)
}

func secretsInitCommand() *cobra.Command {
	var bootstrap, cloudflared bool
	var digestsRun, gitopsRepo, ageRecipient string

	c := &cobra.Command{
		Use:   "init",
		Args:  cobra.NoArgs,
		Short: "Interactively collect minimal external secrets on a local TTY and encrypt SOPS profiles",
		RunE: func(cmd *cobra.Command, _ []string) error {
			env, st, err := setupEnv()
			if err != nil {
				return err
			}
			rec, err := resolveAgeRecipient(ageRecipient)
			if err != nil {
				return err
			}
			repoURL := strings.TrimSpace(gitopsRepo)
			if repoURL == "" {
				repoURL = strings.TrimSpace(st.GitOpsRepo)
			}
			cfg := env.Config
			if loaded, lErr := config.Load(flagConfig); lErr == nil {
				cfg = loaded
			}
			ctx, cancel := signalContext()
			defer cancel()
			rep, err := secrets.RunInitWizard(ctx, newTerminalPromptIO(), secrets.InitWizardOptions{
				Repo:         env.RepoRoot,
				Config:       cfg,
				AgeRecipient: rec,
				GitOpsRepo:   repoURL,
				DigestsRunID: digestsRun,
				Bootstrap:    bootstrap,
				Cloudflared:  cloudflared,
			})
			if err != nil {
				return err
			}
			if flagJSON {
				return printJSON(rep)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Encrypted profiles (%d): %s\n", len(rep.Created), strings.Join(rep.Created, ", "))
			return nil
		},
	}
	c.Flags().BoolVar(&bootstrap, "bootstrap", false, "Defer Forgejo-dependent wave-2 profiles during initial setup")
	c.Flags().BoolVar(&cloudflared, "cloudflared", false, "Include the optional spoke-cloudflared profile")
	c.Flags().StringVar(&digestsRun, "digests-run", "", "Specific GitHub Actions Hub Images run ID on main")
	c.Flags().StringVar(&gitopsRepo, "gitops-repo", "", "Private GitOps repository URL without credentials (defaults to saved state)")
	c.Flags().StringVar(&ageRecipient, "age", "", "Age public recipient (defaults to $SOPS_AGE_RECIPIENTS or local age key)")
	return c
}
