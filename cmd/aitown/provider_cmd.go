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

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/provider"
)

// defaultProviderTokenEnv names the token entry used before a config file says otherwise (provider.token_env).
const defaultProviderTokenEnv = "HOSTINGER_API_TOKEN"

var (
	// newVPSLister is a seam: tests replace it, so no test needs a real token or API.
	newVPSLister = func(token string) provider.VPSLister { return provider.NewHostingerClient(token) }

	flagProvHubID  string
	flagProvSpkID  string
	flagProvDryRun bool
)

// listError marks a failure of the VPS listing itself (rejected token, network), as opposed to an ambiguous choice.
type listError struct{ error }

func (e listError) Unwrap() error { return e.error }

// providerTokenEnv names the environment variable that carries the VPS provider token: provider.token_env of the
// saved config, or the Hostinger default before a config exists. The token is never stored on disk by aitown.
func providerTokenEnv() string {
	if cfg, err := config.Load(flagConfig); err == nil && strings.TrimSpace(cfg.Provider.TokenEnv) != "" {
		return strings.TrimSpace(cfg.Provider.TokenEnv)
	}
	return defaultProviderTokenEnv
}

func errNoToken(envName string) error {
	return fmt.Errorf("no Hostinger token in $%s: export it for this command only (aitown never stores it); `aitown configure` asks for it at a hidden prompt and keeps it in memory", envName)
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

var errPromptAborted = errors.New("input closed before every question was answered")

// initUI is the terminal `provider sync` asks on when it cannot tell the Hub from the Spoke.
type initUI struct {
	r           *bufio.Reader
	w           io.Writer
	interactive bool
}

func (ui *initUI) line() (string, error) {
	s, err := ui.r.ReadString('\n')
	if err != nil && s == "" {
		return "", errPromptAborted
	}
	return strings.TrimSpace(s), nil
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

var providerCmd = &cobra.Command{
	Use:   "provider",
	Short: "Read the VPS of the provider account (Hostinger) with a token from $HOSTINGER_API_TOKEN",
}

func listVPS(ctx context.Context) ([]provider.VPSInfo, error) {
	envName := providerTokenEnv()
	token := strings.TrimSpace(os.Getenv(envName))
	if token == "" {
		return nil, errNoToken(envName)
	}
	return newVPSLister(token).List(ctx)
}

var providerVPSCmd = &cobra.Command{
	Use:   "vps",
	Short: "List the VPS of the account that owns $HOSTINGER_API_TOKEN",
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
	providerSyncCmd.Flags().StringVar(&flagProvHubID, "hub-vps-id", "", "Provider id of the Hub VPS (default: provider.hub_vps_id)")
	providerSyncCmd.Flags().StringVar(&flagProvSpkID, "spoke-vps-id", "", "Provider id of the Spoke VPS (default: provider.spoke_vps_id)")
	providerSyncCmd.Flags().BoolVar(&flagProvDryRun, "dry-run", false, "Show what would change without writing config.yaml")
	providerCmd.AddCommand(providerVPSCmd, providerSyncCmd)
}
