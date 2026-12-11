package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/credentials"
	"github.com/daviholandas/riseon.aitown/internal/provider"
)

// defaultProviderTokenEnv names the token entry used before a config file says otherwise (provider.token_env).
const defaultProviderTokenEnv = "HOSTINGER_API_TOKEN"

var (
	// newVPSLister and readSecret are seams: tests replace them, so no test needs a real token, API or terminal.
	newVPSLister = func(token string) provider.VPSLister { return provider.NewHostingerClient(token) }
	readSecret   = func() (string, error) {
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		return string(b), err
	}

	flagTokenStdin bool
	flagProvHubID  string
	flagProvSpkID  string
	flagProvDryRun bool
)

// listError marks a failure of the VPS listing itself (rejected token, network), as opposed to an ambiguous choice.
type listError struct{ error }

func (e listError) Unwrap() error { return e.error }

func credentialsFile() string { return credentials.FilePath(config.ResolvePath(flagConfig)) }

// providerTokenEnv is the credentials entry holding the VPS provider token: provider.token_env of the saved config,
// or the Hostinger default before a config exists.
func providerTokenEnv() string {
	if cfg, err := config.Load(flagConfig); err == nil && strings.TrimSpace(cfg.Provider.TokenEnv) != "" {
		return strings.TrimSpace(cfg.Provider.TokenEnv)
	}
	return defaultProviderTokenEnv
}

func errNoToken(envName string) error {
	return fmt.Errorf("no Hostinger token found (%s): run `aitown provider login hostinger` in your own terminal, or export %s", envName, envName)
}

func describeSource(source, envName string) string {
	if source == "env" {
		return "environment variable " + envName
	}
	return credentials.FileName
}

// discoverNodes lists the account's VPS and picks the Hub and the Spoke. When the choice is ambiguous and ask is set,
// ask names the VPS for the missing role.
func discoverNodes(ctx context.Context, lister provider.VPSLister, hubID, spokeID string, ask func(*provider.NodeSelectionError) (string, error)) (hub, spoke provider.VPSInfo, err error) {
	all, err := lister.List(ctx)
	if err != nil {
		return hub, spoke, listError{err}
	}
	for attempt := 0; attempt < 3; attempt++ {
		hub, spoke, err = provider.SelectNodes(all, hubID, spokeID)
		var sel *provider.NodeSelectionError
		if !errors.As(err, &sel) || ask == nil {
			return hub, spoke, err
		}
		id, askErr := ask(sel)
		if askErr != nil {
			return hub, spoke, askErr
		}
		if sel.Role == "hub" {
			hubID = id
		} else {
			spokeID = id
		}
	}
	return hub, spoke, err
}

// applyNodes writes what the provider knows about the two VPS into cfg: their ids always, and the public address
// each node is reached at until it joins the tailnet. A node with a recorded tailnet IP is past that stage, so its
// host is left alone (the operator moved it to the Headscale name with `tailnet switch`).
func applyNodes(cfg *config.Config, hub, spoke provider.VPSInfo) (changes []configChange, kept []string) {
	set := func(key, value string) {
		old, _ := cfg.Get(key)
		if old != value {
			_ = cfg.Set(key, value)
			changes = append(changes, configChange{Key: key, Old: old, New: value})
		}
	}
	set("provider.hub_vps_id", hub.ID)
	set("provider.spoke_vps_id", spoke.ID)
	for _, n := range []struct {
		role string
		host config.HostConfig
		vps  provider.VPSInfo
	}{{"hub", cfg.Hub, hub}, {"spoke", cfg.Spoke, spoke}} {
		if n.host.TailscaleIP != "" {
			kept = append(kept, n.role+".host")
			continue
		}
		set(n.role+".host", n.vps.IPv4)
	}
	return changes, kept
}

// initUI is the terminal `aitown init` talks to. Tests give it plain readers and a fake secret reader.
type initUI struct {
	r           *bufio.Reader
	w           io.Writer
	interactive bool
	secret      func() (string, error)
}

func (ui *initUI) line() (string, error) {
	s, err := ui.r.ReadString('\n')
	if err != nil && s == "" {
		return "", errPromptAborted
	}
	return strings.TrimSpace(s), nil
}

func (ui *initUI) confirm(question string, def bool) (bool, error) {
	hint := "[Y/n]"
	if !def {
		hint = "[y/N]"
	}
	fmt.Fprintf(ui.w, "%s %s: ", question, hint)
	answer, err := ui.line()
	if err != nil {
		return false, err
	}
	switch strings.ToLower(answer) {
	case "":
		return def, nil
	case "y", "yes", "s", "sim":
		return true, nil
	}
	return false, nil
}

// askNode lists the VPS that are still unassigned and asks which one is the missing role.
func (ui *initUI) askNode(sel *provider.NodeSelectionError) (string, error) {
	fmt.Fprintf(ui.w, "Which VPS is the %s?\n", strings.ToUpper(sel.Role[:1])+sel.Role[1:])
	for i, c := range sel.Candidates {
		fmt.Fprintf(ui.w, "  %d) id %s  %s  %s  cpus %d  memory %d  ipv4 %s\n", i+1, c.ID, c.Hostname, c.State, c.CPUs, c.Memory, orNone(c.IPv4))
	}
	if len(sel.Candidates) == 0 {
		return "", errors.New(sel.Error())
	}
	for {
		fmt.Fprintf(ui.w, "Number [1-%d]: ", len(sel.Candidates))
		answer, err := ui.line()
		if err != nil {
			return "", err
		}
		if n, convErr := strconv.Atoi(answer); convErr == nil && n >= 1 && n <= len(sel.Candidates) {
			return sel.Candidates[n-1].ID, nil
		}
		fmt.Fprintln(ui.w, "  Enter one of the numbers above.")
	}
}

func orNone(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// discoverForInit fills the VPS ids and the two bootstrap addresses of in from the provider account, using the stored
// token, or one typed at a hidden prompt (verified against the API before it is stored). Values already in in (from
// flags) are kept.
func discoverForInit(ctx context.Context, in *initInput, ui *initUI) error {
	if p := strings.ToLower(strings.TrimSpace(in.Provider)); p != "" && p != "hostinger" {
		return fmt.Errorf("discovery needs provider hostinger (got %q): the generic provider has no API", in.Provider)
	}
	envName := defaultProviderTokenEnv
	token, source := credentials.Lookup(envName, credentialsFile())
	if token != "" && ui.interactive && !initDiscover {
		ok, err := ui.confirm(fmt.Sprintf("A Hostinger token is available (%s). Discover the Hub and Spoke VPS with it?", describeSource(source, envName)), true)
		if err != nil || !ok {
			return err
		}
	}
	typed := false
	var ask func(*provider.NodeSelectionError) (string, error)
	if ui.interactive {
		ask = ui.askNode
	}
	for attempt := 0; ; attempt++ {
		if token == "" {
			if !ui.interactive {
				return errNoToken(envName)
			}
			if attempt >= 3 {
				return errors.New("no valid Hostinger token was entered")
			}
			fmt.Fprint(ui.w, "Hostinger API token (input hidden; Enter to type the addresses yourself): ")
			t, err := ui.secret()
			if err != nil {
				return err
			}
			t = strings.TrimSpace(t)
			if t == "" {
				return nil
			}
			if err := credentials.ValidateToken(t); err != nil {
				fmt.Fprintf(ui.w, "  %v\n", err)
				continue
			}
			token, typed = t, true
		}
		callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		hub, spoke, err := discoverNodes(callCtx, newVPSLister(token), in.HubVPSID, in.SpokeVPSID, ask)
		cancel()
		var le listError
		if err != nil {
			if typed && errors.As(err, &le) {
				fmt.Fprintf(ui.w, "  Hostinger did not accept the token: %v\n", le.error)
				token, typed = "", false
				continue
			}
			return err
		}
		if typed {
			if err := credentials.Store(credentialsFile(), envName, token); err != nil {
				fmt.Fprintf(ui.w, "warning: the token was not stored (%v); export %s to use it again\n", err, envName)
			} else {
				fmt.Fprintf(ui.w, "Token verified and stored in %s (mode 0600); it never goes in config.yaml.\n", credentialsFile())
			}
		}
		in.HubVPSID, in.SpokeVPSID = hub.ID, spoke.ID
		if strings.TrimSpace(in.HubHost) == "" {
			in.HubHost = hub.IPv4
		}
		if strings.TrimSpace(in.SpokeHost) == "" {
			in.SpokeHost = spoke.IPv4
		}
		fmt.Fprintf(ui.w, "Hub:   VPS %s  %s  %s\nSpoke: VPS %s  %s  %s\n", hub.ID, hub.Hostname, hub.IPv4, spoke.ID, spoke.Hostname, spoke.IPv4)
		return nil
	}
}

var providerCmd = &cobra.Command{
	Use:    "provider",
	Hidden: true,
	Short:  "Register the VPS provider token and read the account's VPS (Hostinger)",
}

var providerLoginCmd = &cobra.Command{
	Use:   "login [hostinger]",
	Short: "Verify a Hostinger API token and store it in the workstation credentials file (0600)",
	Long: `Reads the token from a hidden prompt on your terminal, or from standard input with --token-stdin (for a password
manager). The token is checked against the Hostinger API before it is stored, and it is never accepted as an argument,
never printed and never written to config.yaml: it lives in credentials.env next to it (mode 0600).

Run this yourself, not through an assistant: an AI agent can then use the stored token through aitown without ever
seeing it.`,
	Example: `  aitown provider login hostinger
  pass show hostinger/api-token | aitown provider login hostinger --token-stdin`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) == 1 && !strings.EqualFold(args[0], "hostinger") {
			return fmt.Errorf("provider %q has no API here: only hostinger is supported", args[0])
		}
		var token string
		switch {
		case flagTokenStdin:
			s, err := bufio.NewReaderSize(os.Stdin, 8192).ReadString('\n')
			if err != nil && s == "" {
				return errors.New("--token-stdin: no token on standard input")
			}
			token = s
		case term.IsTerminal(int(os.Stdin.Fd())):
			fmt.Fprint(os.Stderr, "Hostinger API token (input hidden): ")
			s, err := readSecret()
			if err != nil {
				return err
			}
			token = s
		default:
			return errors.New("no terminal to prompt on: pipe the token with --token-stdin; never pass it as an argument")
		}
		token = strings.TrimSpace(token)
		if err := credentials.ValidateToken(token); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		vps, err := newVPSLister(token).List(ctx)
		if err != nil {
			return fmt.Errorf("Hostinger did not accept the token (nothing was stored): %w", err)
		}
		envName, file := providerTokenEnv(), credentialsFile()
		if err := credentials.Store(file, envName, token); err != nil {
			return err
		}
		if flagJSON {
			return printJSON(map[string]any{"status": "stored", "credential": envName, "path": file, "vps_count": len(vps)})
		}
		fmt.Printf("Token verified (%d VPS in the account) and stored as %s in %s (mode 0600).\n", len(vps), envName, file)
		fmt.Println("Next: aitown init --discover ...  (or, with a config already: aitown provider sync)")
		return nil
	},
}

func listVPS(ctx context.Context) ([]provider.VPSInfo, error) {
	envName := providerTokenEnv()
	token, _ := credentials.Lookup(envName, credentialsFile())
	if token == "" {
		return nil, errNoToken(envName)
	}
	return newVPSLister(token).List(ctx)
}

var providerVPSCmd = &cobra.Command{
	Use:   "vps",
	Short: "List the VPS of the account that owns the stored token",
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		all, err := listVPS(ctx)
		if err != nil {
			return err
		}
		if flagJSON {
			return printJSON(all)
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tHOSTNAME\tSTATE\tPLAN\tCPUS\tMEMORY\tIPV4")
		for _, v := range all {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%d\t%s\n", v.ID, v.Hostname, v.State, orNone(v.Plan), v.CPUs, v.Memory, orNone(v.IPv4))
		}
		return tw.Flush()
	},
}

var providerSyncCmd = &cobra.Command{
	Use:   "sync",
	Short: "Fill provider.hub_vps_id, provider.spoke_vps_id and the bootstrap addresses of config.yaml from the account",
	Long: `Reads the VPS of the account, tells the Hub from the Spoke (by the ids already in config.yaml or the flags, then by
a "hub"/"spoke" host name; it asks when it cannot tell and never guesses) and writes their ids and public IPv4 into
config.yaml. A node that already has a recorded tailnet IP keeps its host, because it was moved on by 'tailnet switch'.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := config.Load(flagConfig)
		if err != nil {
			return err
		}
		if !strings.EqualFold(cfg.Provider.Name, "hostinger") {
			return fmt.Errorf("provider.name is %q: only hostinger can be read through an API", cfg.Provider.Name)
		}
		hubID, spokeID := firstNonEmpty(flagProvHubID, cfg.Provider.HubVPSID), firstNonEmpty(flagProvSpkID, cfg.Provider.SpokeVPSID)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		envName := firstNonEmpty(cfg.Provider.TokenEnv, defaultProviderTokenEnv)
		token := strings.TrimSpace(os.Getenv(envName))
		if token == "" {
			token, _ = credentials.Lookup(envName, credentialsFile())
		}
		if token == "" {
			return errNoToken(envName)
		}
		var ask func(*provider.NodeSelectionError) (string, error)
		if isInteractive() {
			ui := &initUI{r: bufio.NewReader(os.Stdin), w: os.Stdout, interactive: true}
			ask = ui.askNode
		}
		hub, spoke, err := discoverNodes(ctx, newVPSLister(token), hubID, spokeID, ask)
		if err != nil {
			return err
		}
		changes, kept := applyNodes(&cfg, hub, spoke)
		if len(changes) > 0 && !flagProvDryRun {
			if err := config.Save(flagConfig, cfg); err != nil {
				return err
			}
		}
		if flagJSON {
			return printJSON(map[string]any{"status": map[bool]string{true: "planned", false: "synced"}[flagProvDryRun], "changes": changes, "kept": kept})
		}
		if len(changes) == 0 {
			fmt.Println("config.yaml already matches the account.")
		}
		for _, c := range changes {
			fmt.Printf("%s: %s -> %s\n", c.Key, valueOrEmpty(c.Old), c.New)
		}
		for _, k := range kept {
			fmt.Printf("%s kept (the node is on the tailnet)\n", k)
		}
		if flagProvDryRun && len(changes) > 0 {
			fmt.Println("dry run: nothing was written")
		}
		return nil
	},
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func valueOrEmpty(v string) string {
	if v == "" {
		return "(empty)"
	}
	return v
}

func init() {
	providerLoginCmd.Flags().BoolVar(&flagTokenStdin, "token-stdin", false, "Read the token from standard input instead of a hidden prompt")
	providerSyncCmd.Flags().StringVar(&flagProvHubID, "hub-vps-id", "", "Provider id of the Hub VPS (default: provider.hub_vps_id)")
	providerSyncCmd.Flags().StringVar(&flagProvSpkID, "spoke-vps-id", "", "Provider id of the Spoke VPS (default: provider.spoke_vps_id)")
	providerSyncCmd.Flags().BoolVar(&flagProvDryRun, "dry-run", false, "Show what would change without writing config.yaml")
	providerCmd.AddCommand(providerLoginCmd, providerVPSCmd, providerSyncCmd)
	rootCmd.AddCommand(providerCmd)
}
