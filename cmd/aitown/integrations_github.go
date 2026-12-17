package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/githubintegration"
	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// githubAppsSettingsURL is the fixed page --open-browser opens so the operator can find or create the App and its key.
const githubAppsSettingsURL = "https://github.com/settings/apps"

const maxWizardAttempts = 3

var (
	errWizardCancelled = errors.New("cancelled: nothing was changed")

	// Replaced in tests: the real GitHub endpoint, the system browser and the TTY probe are never touched there.
	newGitHubDiscoveryClient = githubintegration.NewClient
	openBrowserURL           = systemOpenBrowser
	stdinIsTerminal          = func(r io.Reader) bool {
		f, ok := r.(*os.File)
		return ok && term.IsTerminal(int(f.Fd()))
	}
)

func systemOpenBrowser(ctx context.Context, url string) error {
	var c *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		c = exec.CommandContext(ctx, "open", url)
	case "windows":
		c = exec.CommandContext(ctx, "rundll32", "url.dll,FileProtocolHandler", url)
	default:
		c = exec.CommandContext(ctx, "xdg-open", url)
	}
	return c.Start()
}

func encodeJSON(cmd *cobra.Command, v any) error {
	enc := json.NewEncoder(cmd.OutOrStdout())
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func integrationsCommand() *cobra.Command {
	c := &cobra.Command{Use: "integrations", Args: cobra.NoArgs, Short: "Connect external services to the Hub (workstation-only, credentials encrypted with SOPS)"}
	c.AddCommand(integrationsGitHubCommand())
	return c
}

type githubWizardOptions struct {
	appID, keyFile, account, installationID string
	keyStdin, nonInteractive, openBrowser   bool
}

func integrationsGitHubCommand() *cobra.Command {
	var o githubWizardOptions
	cmd := &cobra.Command{
		Use: "github", Args: cobra.NoArgs,
		Short: "Guided onboarding of the GitHub App used for private repository imports",
		Long: "Asks for the GitHub App id and the path of its private key, verifies them against api.github.com with a short-lived App JWT (read-only metadata calls), " +
			"lists the App's installations so you pick an account instead of typing an installation id, checks that the installation is active, limited to selected repositories " +
			"and grants Contents: read or write, and encrypts the App credentials into the hub-credential-gateway SOPS profile. Other grants are not rejected: " +
			"the credential gateway always mints installation tokens reduced to Contents: read. A dedicated read-only App is recommended and the command warns " +
			"when the App holds write or admin grants, but never refuses an existing App for them.\n\n" +
			"GitHub authorizes repositories: there is no repository allowlist to maintain here; change the installation on GitHub to change what can be imported. " +
			"The command never applies or deploys; it reports whether a Hub apply is pending.\n\n" +
			"Non-interactive use (scripts, agents): pass --json or --non-interactive, --app-id and --private-key-file or --private-key-stdin; " +
			"--installation-account (or --installation-id) is only needed when several installations qualify.",
		RunE: func(cmd *cobra.Command, _ []string) error { return runGitHubIntegration(cmd, o) },
	}
	f := cmd.Flags()
	f.StringVar(&o.appID, "app-id", "", "Numeric GitHub App id (prompted when interactive)")
	f.StringVar(&o.keyFile, "private-key-file", "", "Path of the App private key PEM: regular file you own, no symlink, mode 0600, at most 64 KiB (prompted when interactive)")
	f.BoolVar(&o.keyStdin, "private-key-stdin", false, "Read the App private key PEM (max 64 KiB) from stdin instead; implies non-interactive")
	f.StringVar(&o.account, "installation-account", "", "Installation account login to use when several installations qualify")
	f.StringVar(&o.installationID, "installation-id", "", "Numeric installation id to use when several installations qualify (alternative to --installation-account)")
	f.BoolVar(&o.nonInteractive, "non-interactive", false, "Never prompt; fail when an answer is missing or ambiguous (implied by --json)")
	f.BoolVar(&o.openBrowser, "open-browser", false, "Open the GitHub Apps settings page in the system browser first")
	cmd.MarkFlagsMutuallyExclusive("private-key-file", "private-key-stdin")
	cmd.MarkFlagsMutuallyExclusive("installation-account", "installation-id")
	return cmd
}

// wizard holds prompt state. Prompts go to stdout only in interactive mode; JSON mode never prompts.
type wizard struct {
	ctx context.Context
	in  *bufio.Reader
	out io.Writer
}

type lineResult struct {
	line string
	err  error
}

// ask reads one trimmed line. End of input or `q` cancels; so does context cancellation (Ctrl+C).
func (w *wizard) ask(label, def string) (string, error) {
	if def != "" {
		fmt.Fprintf(w.out, "%s [%s]: ", label, def)
	} else {
		fmt.Fprintf(w.out, "%s: ", label)
	}
	ch := make(chan lineResult, 1)
	go func() {
		line, err := w.in.ReadString('\n')
		ch <- lineResult{line, err}
	}()
	select {
	case <-w.ctx.Done():
		fmt.Fprintln(w.out)
		return "", errWizardCancelled
	case r := <-ch:
		v := strings.TrimSpace(r.line)
		if r.err != nil && v == "" {
			fmt.Fprintln(w.out)
			return "", errWizardCancelled
		}
		if strings.EqualFold(v, "q") || strings.EqualFold(v, "quit") {
			return "", errWizardCancelled
		}
		if v == "" {
			return def, nil
		}
		return v, nil
	}
}

// askValid keeps asking until check accepts the answer, at most maxWizardAttempts times.
func (w *wizard) askValid(label, def string, check func(string) error) (string, error) {
	for attempt := 0; attempt < maxWizardAttempts; attempt++ {
		answer, err := w.ask(label, def)
		if err != nil {
			return "", err
		}
		if err := check(answer); err != nil {
			fmt.Fprintf(w.out, "  %v\n", err)
			continue
		}
		return answer, nil
	}
	return "", errors.New("too many invalid answers; nothing was changed")
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

// loadKeyFromFile reads and parses a key file; the error never contains file content.
func loadKeyFromFile(path string) ([]byte, *githubintegration.PrivateKey, error) {
	if strings.Contains(path, "PRIVATE KEY") {
		return nil, nil, errors.New("that looks like key content, not a file path; enter the path of the key file")
	}
	raw, err := githubintegration.ReadPrivateKeyFile(expandHome(path))
	if err != nil {
		return nil, nil, err
	}
	key, err := githubintegration.ParsePrivateKey(raw)
	if err != nil {
		return nil, nil, err
	}
	return raw, key, nil
}

func runGitHubIntegration(cmd *cobra.Command, o githubWizardOptions) error {
	var installationID int64
	if o.installationID != "" {
		if !githubintegration.ValidNumericID(o.installationID) {
			return errors.New("--installation-id must be numeric")
		}
		installationID, _ = strconv.ParseInt(o.installationID, 10, 64)
	}
	if o.appID != "" && !githubintegration.ValidNumericID(o.appID) {
		return errors.New("--app-id must be the numeric GitHub App id")
	}
	interactive := !flagJSON && !o.nonInteractive && !o.keyStdin && stdinIsTerminal(cmd.InOrStdin())
	if !interactive {
		var missing []string
		if o.appID == "" {
			missing = append(missing, "--app-id")
		}
		if o.keyFile == "" && !o.keyStdin {
			missing = append(missing, "--private-key-file or --private-key-stdin")
		}
		if len(missing) > 0 {
			return fmt.Errorf("non-interactive mode requires %s (no prompts are shown without a terminal, with --json, --non-interactive or --private-key-stdin)", strings.Join(missing, " and "))
		}
	}
	env, _, err := setupEnv()
	if err != nil {
		return err
	}
	ctx, cancel := signalContext()
	defer cancel()
	// Fail before asking anything when the profiles cannot take the credentials.
	if err := secrets.CheckImportPrerequisites(ctx, nil, env.RepoRoot); err != nil {
		return err
	}

	w := &wizard{ctx: ctx, in: bufio.NewReader(cmd.InOrStdin()), out: cmd.OutOrStdout()}
	browserOpened := false
	if o.openBrowser {
		if err := openBrowserURL(ctx, githubAppsSettingsURL); err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "Could not open a browser; open %s yourself.\n", githubAppsSettingsURL)
		} else {
			browserOpened = true
		}
	}
	if interactive {
		fmt.Fprintln(w.out, "GitHub App onboarding for private repository imports.")
		fmt.Fprintln(w.out, "You need the App id and a downloaded private key (.pem). Answer q or press Ctrl+D to cancel; nothing is written until the final confirmation.")
		if !o.openBrowser {
			fmt.Fprintf(w.out, "Find or create the App at %s (rerun with --open-browser to open it).\n", githubAppsSettingsURL)
		}
	}

	appID := o.appID
	if appID == "" {
		if appID, err = w.askValid("GitHub App id", "", func(s string) error {
			if !githubintegration.ValidNumericID(s) {
				return errors.New("the App id is the number shown on the App's settings page")
			}
			return nil
		}); err != nil {
			return err
		}
	}

	var rawKey []byte
	var key *githubintegration.PrivateKey
	switch {
	case o.keyStdin:
		if rawKey, err = githubintegration.ReadBounded(cmd.InOrStdin()); err != nil {
			return err
		}
		if key, err = githubintegration.ParsePrivateKey(rawKey); err != nil {
			return err
		}
	case o.keyFile != "":
		if rawKey, key, err = loadKeyFromFile(o.keyFile); err != nil {
			return err
		}
	default:
		if _, err = w.askValid("Path of the App private key file (chmod 600)", "", func(s string) error {
			var e error
			rawKey, key, e = loadKeyFromFile(s)
			return e
		}); err != nil {
			return err
		}
	}

	client := newGitHubDiscoveryClient()
	app, err := client.VerifyApp(ctx, appID, key)
	if err != nil {
		return err
	}
	installations, err := client.ListInstallations(ctx, appID, key)
	if err != nil {
		return err
	}

	var chosen githubintegration.Installation
	if interactive && o.account == "" && installationID == 0 {
		if chosen, err = chooseInstallation(w, app, installations); err != nil {
			return err
		}
	} else if chosen, err = githubintegration.SelectInstallation(installations, o.account, installationID); err != nil {
		return err
	}
	if interactive {
		fmt.Fprintf(w.out, "\nSelected account %s (%s): selected repositories only, Contents: %s.\n", chosen.AccountLogin, chosen.AccountType, chosen.Permissions["contents"])
		answer, err := w.ask("Encrypt the App credentials into the hub-credential-gateway SOPS profile? (y/n)", "y")
		if err != nil {
			return err
		}
		if a := strings.ToLower(answer); a != "y" && a != "yes" {
			return errWizardCancelled
		}
	}

	res, err := secrets.BootstrapImport(ctx, nil, env.RepoRoot, secrets.ImportBootstrapInput{
		AppID: appID, InstallationID: strconv.FormatInt(chosen.ID, 10), PrivateKeyPEM: rawKey,
	})
	if err != nil {
		return err
	}
	status := "encrypted"
	if !res.Changed {
		status = "unchanged"
	}
	result := map[string]any{
		"status": status, "profile": secrets.CredentialGatewayProfile, "credential_type": "github_app",
		"app":          map[string]any{"id": app.ID, "slug": app.Slug, "name": app.Name},
		"installation": map[string]any{"account": chosen.AccountLogin, "account_type": chosen.AccountType, "repository_selection": chosen.RepositorySelection, "contents": chosen.Permissions["contents"]},
		"warnings":     chosen.Warnings(), "changed": res.Changed, "obsolete_github_token_removed": res.ObsoleteTokenRemoved,
		"legacy_repository_allowlist_removed": res.LegacyRepositoriesRemoved, "migration_performed": false, "browser_opened": browserOpened,
	}
	for k, v := range importHubApplyReport(res) {
		result[k] = v
	}
	if flagJSON {
		return encodeJSON(cmd, result)
	}
	out := cmd.OutOrStdout()
	for _, warning := range chosen.Warnings() {
		fmt.Fprintf(out, "\nWarning: %s.\n", warning)
	}
	if res.Changed {
		fmt.Fprintf(out, "\nGitHub App %q for account %s encrypted into %s.\n", app.Slug, chosen.AccountLogin, secrets.CredentialGatewayProfile)
		if res.LegacyRepositoriesRemoved {
			fmt.Fprintln(out, "The legacy repository allowlist was erased: GitHub now authorizes repositories through the installation.")
		}
		if res.ObsoleteTokenRemoved {
			fmt.Fprintln(out, "The obsolete personal-access-token key was erased.")
		}
		fmt.Fprintf(out, "Hub apply is PENDING (nothing was applied or deployed). Next: %s, then recreate the credential-gateway and hermes containers.\n", hubApplyCommand)
	} else {
		fmt.Fprintf(out, "\nGitHub App %q for account %s was already configured; nothing was rewritten.\n", app.Slug, chosen.AccountLogin)
	}
	return nil
}

func chooseInstallation(w *wizard, app githubintegration.App, all []githubintegration.Installation) (githubintegration.Installation, error) {
	fmt.Fprintf(w.out, "\nGitHub App %q verified. Installations:\n", app.Slug)
	var eligible []githubintegration.Installation
	for _, inst := range all {
		if err := inst.Eligible(); err != nil {
			fmt.Fprintf(w.out, "   -  %s (%s): not usable: %v\n", inst.AccountLogin, inst.AccountType, err)
			continue
		}
		eligible = append(eligible, inst)
		fmt.Fprintf(w.out, "  %2d) %s (%s): selected repositories, Contents: %s\n", len(eligible), inst.AccountLogin, inst.AccountType, inst.Permissions["contents"])
		for _, warning := range inst.Warnings() {
			fmt.Fprintf(w.out, "      note: %s\n", warning)
		}
	}
	switch {
	case len(all) == 0:
		return githubintegration.Installation{}, errors.New("the App is not installed on any account; install it on an account with selected repositories and Contents: read, then rerun")
	case len(eligible) == 0:
		return githubintegration.Installation{}, errors.New("no installation is usable: each needs to be active, limited to selected repositories and grant Contents: read or write; fix the installation on GitHub and rerun")
	}
	def := ""
	if len(eligible) == 1 {
		def = "1"
	}
	var picked githubintegration.Installation
	if _, err := w.askValid("Installation account (number or login)", def, func(s string) error {
		if n, err := strconv.Atoi(s); err == nil {
			if n < 1 || n > len(eligible) {
				return fmt.Errorf("choose a number between 1 and %d", len(eligible))
			}
			picked = eligible[n-1]
			return nil
		}
		for _, inst := range eligible {
			if strings.EqualFold(inst.AccountLogin, s) {
				picked = inst
				return nil
			}
		}
		return errors.New("not one of the listed usable accounts")
	}); err != nil {
		return githubintegration.Installation{}, err
	}
	return picked, nil
}
