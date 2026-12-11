package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"
	"gopkg.in/yaml.v3"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/provision"
)

// initInput holds what `aitown init` was told, from flags and then prompts. An empty field keeps the default.
type initInput struct {
	Domain, HubHost, SpokeHost, SSHUser, SSHKey string
	Provider, HubVPSID, SpokeVPSID              string
	DNSProvider, ZoneID                         string
	ForgeProvider, ForgeOrg                     string
}

// What a fresh VPS offers: the provider's initial user is usually root, and host init creates ops from there.
const (
	promptDefaultSSHUser = "root"
	promptDefaultSSHKey  = "~/.ssh/aitown_ed25519"
)

var (
	initIn           initInput
	initForce        bool
	initDiscover     bool
	initNoDiscover   bool
	flagSkipDNSCheck bool
	errPromptAborted = errors.New("input closed before every question was answered")
)

// buildInitConfig turns the answers into a complete config: the domain is named once and every field that follows
// from it (internal domain, Headscale and Forgejo URLs, the Hub and Spoke Headscale names) is derived.
func buildInitConfig(in initInput) (config.Config, error) {
	cfg := config.ExampleConfig()
	set := func(key, value string) error {
		if strings.TrimSpace(value) == "" {
			return nil
		}
		return cfg.Set(key, value)
	}
	for key, value := range map[string]string{
		"provider.name": in.Provider, "provider.hub_vps_id": in.HubVPSID, "provider.spoke_vps_id": in.SpokeVPSID,
		"dns.provider": in.DNSProvider, "dns.zone_id": in.ZoneID,
		"forge.provider": in.ForgeProvider, "forge.org": in.ForgeOrg,
		"ssh.key_path": in.SSHKey,
		"hub.ssh_user": in.SSHUser, "spoke.ssh_user": in.SSHUser,
	} {
		if err := set(key, value); err != nil {
			return config.Config{}, err
		}
	}
	if strings.TrimSpace(in.Domain) != "" {
		if err := cfg.ApplyDomain(in.Domain); err != nil {
			return config.Config{}, err
		}
		// Until the tailnet is up the nodes are reached at their bootstrap address; the Headscale names are the default.
		cfg.Hub.Host = "hub." + cfg.InternalDomain
		cfg.Spoke.Host = "spoke." + cfg.InternalDomain
	}
	if err := set("hub.host", in.HubHost); err != nil {
		return config.Config{}, err
	}
	if err := set("spoke.host", in.SpokeHost); err != nil {
		return config.Config{}, err
	}
	if !strings.EqualFold(cfg.Forge.Provider, "forgejo") {
		cfg.Forge.URL = "" // the placeholder points at the Forgejo of the Spoke
	}
	if err := cfg.Validate(); err != nil {
		return config.Config{}, err
	}
	return cfg, nil
}

func validHost(s string) error {
	if strings.TrimSpace(s) == "" || strings.ContainsAny(s, " \t/") {
		return fmt.Errorf("%q is not a host name or IP address", s)
	}
	return nil
}

func validUser(s string) error {
	if strings.TrimSpace(s) == "" || strings.ContainsAny(s, " \t/@") {
		return fmt.Errorf("%q is not a user name", s)
	}
	return nil
}

func validPath(s string) error {
	if strings.TrimSpace(s) == "" {
		return errors.New("a path is required")
	}
	return nil
}

func validDomain(s string) error {
	if !config.DomainRE.MatchString(strings.ToLower(strings.TrimSpace(s))) {
		return fmt.Errorf("%q is not a domain such as example.com", s)
	}
	return nil
}

// promptInit asks for the values that were not given as flags. Every question repeats until its answer is valid.
// between runs once the domain is known and before the remaining questions: `init` discovers the VPS there, which
// fills the two addresses so they are not asked.
func promptInit(in *initInput, r *bufio.Reader, w io.Writer, between func() error) error {
	ask := func(label, def string, validate func(string) error) (string, error) {
		for {
			if def != "" {
				fmt.Fprintf(w, "%s [%s]: ", label, def)
			} else {
				fmt.Fprintf(w, "%s: ", label)
			}
			line, err := r.ReadString('\n')
			answer := strings.TrimSpace(line)
			if answer == "" {
				answer = def
			}
			if answer == "" && err != nil {
				return "", errPromptAborted
			}
			if answer != "" {
				verr := validate(answer)
				if verr == nil {
					return answer, nil
				}
				fmt.Fprintf(w, "  %v\n", verr)
			}
			if err != nil {
				return "", errPromptAborted
			}
		}
	}
	type field struct {
		value    *string
		label    string
		def      string
		validate func(string) error
	}
	askAll := func(fields []field) error {
		for _, f := range fields {
			if strings.TrimSpace(*f.value) != "" {
				continue
			}
			answer, err := ask(f.label, f.def, f.validate)
			if err != nil {
				return err
			}
			*f.value = answer
		}
		return nil
	}
	if err := askAll([]field{{&in.Domain, "Base domain (the one whose DNS you manage)", "", validDomain}}); err != nil {
		return err
	}
	if between != nil {
		if err := between(); err != nil {
			return err
		}
	}
	return askAll([]field{
		{&in.HubHost, "Hub address for the first SSH connection (public IP or host name)", "", validHost},
		{&in.SpokeHost, "Spoke address for the first SSH connection (public IP or host name)", "", validHost},
		{&in.SSHUser, "SSH user the provider created on a fresh VPS (host init creates ops)", promptDefaultSSHUser, validUser},
		{&in.SSHKey, "SSH private key path", promptDefaultSSHKey, validPath},
	})
}

func isInteractive() bool {
	return !flagJSON && term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

var initCmd = &cobra.Command{
	Use:    "init",
	Hidden: true,
	Short:  "Write the workstation configuration (~/.config/aitown/config.yaml) from flags or prompts",
	Long: `Write ~/.config/aitown/config.yaml (mode 0600). Name the domain once and the internal domain, the Headscale and
Forgejo URLs and the node names are derived from it. On a terminal, anything not given as a flag is asked for; without
a terminal (or with --json) the flags are all there is, and the rest keeps its placeholder default.

With a Hostinger token ('aitown provider login hostinger', or HOSTINGER_API_TOKEN) the two VPS are read from the
account: their ids and public addresses are filled in and not asked. On a terminal without a stored token, init offers
a hidden prompt for it. The token is verified, stored in credentials.env (0600) and never written to config.yaml.

An existing file is never overwritten without --force; change single values with 'aitown config set key=value',
and refresh the VPS ids and addresses with 'aitown provider sync'.`,
	Example: `  aitown init --domain town.example.org --discover --ssh-user root
  aitown init --domain town.example.org --hub-host 203.0.113.10 --spoke-host 203.0.113.20 --ssh-user root
  aitown init                      # asks for the domain, the token (or both addresses), the SSH user and the key path`,
	RunE: func(cmd *cobra.Command, args []string) error {
		dest := config.ResolvePath(flagConfig)
		if _, err := os.Stat(dest); err == nil && !initForce {
			return fmt.Errorf("%s already exists: change single values with `aitown config set key=value`, or pass --force to replace it", dest)
		}
		in := initIn
		ctx, cancel := signalContext()
		defer cancel()
		ui := &initUI{r: bufio.NewReader(os.Stdin), w: os.Stdout, interactive: isInteractive(), secret: readSecret}
		// Discovery reads the VPS account: always with --discover, and on a terminal whenever the two addresses were
		// not given as flags (unless --no-discover). Without a terminal nothing is read unless --discover says so.
		discoverNow := initDiscover || (ui.interactive && !initNoDiscover && (in.HubHost == "" || in.SpokeHost == ""))
		if ui.interactive {
			between := func() error { return nil }
			if discoverNow {
				between = func() error { return discoverForInit(ctx, &in, ui) }
			}
			if err := promptInit(&in, ui.r, ui.w, between); err != nil {
				return err
			}
		} else if discoverNow {
			if err := discoverForInit(ctx, &in, ui); err != nil {
				return err
			}
		}
		cfg, err := buildInitConfig(in)
		if err != nil {
			return err
		}
		if err := config.Save(dest, cfg); err != nil {
			return err
		}
		if flagJSON {
			return printJSON(map[string]any{"status": "initialized", "path": dest, "version": config.SchemaVersion, "domain": cfg.Domain})
		}
		fmt.Printf("Initialized AI Town configuration at %s (mode 0600)\n", dest)
		fmt.Printf("  domain: %s (internal %s)\n  hub:    %s@%s\n  spoke:  %s@%s\n", cfg.Domain, cfg.InternalDomain,
			cfg.Hub.SSHUser, cfg.Hub.Host, cfg.Spoke.SSHUser, cfg.Spoke.Host)
		if cfg.Domain == "example.com" {
			fmt.Println("The domain is still the example.com placeholder: run `aitown init --force --domain <domain> ...` or `aitown config set`.")
		}
		fmt.Println("Change a value later with `aitown config set key=value`; `aitown config show` prints the file.")
		return nil
	},
}

var configCmd = &cobra.Command{
	Use:    "config",
	Hidden: true,
	Short:  "Show or change the workstation configuration without editing the file",
}

var configShowCmd = &cobra.Command{
	Use:   "show",
	Short: "Print the loaded configuration (defaults applied, paths expanded)",
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := config.Load(flagConfig)
		if err != nil {
			return err
		}
		raw, err := yaml.Marshal(&cfg)
		if err != nil {
			return err
		}
		if flagJSON {
			var generic map[string]any
			if err := yaml.Unmarshal(raw, &generic); err != nil {
				return err
			}
			return printJSON(generic)
		}
		fmt.Print(string(raw))
		return nil
	},
}

var configGetCmd = &cobra.Command{
	Use:   "get <key>",
	Short: "Print one value by its dotted key (for example hub.host)",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := config.Load(flagConfig)
		if err != nil {
			return err
		}
		value, err := cfg.Get(args[0])
		if err != nil {
			return err
		}
		if flagJSON {
			return printJSON(map[string]string{"key": args[0], "value": value})
		}
		fmt.Println(value)
		return nil
	},
}

type configChange struct {
	Key string `json:"key"`
	Old string `json:"old"`
	New string `json:"new"`
}

var configSetCmd = &cobra.Command{
	Use:   "set key=value [key=value ...]",
	Short: "Change one or more values; the file is only written when the result validates",
	Long: `Set values by dotted key, for example hub.host, spoke.ssh_user, ssh.key_path, forge.org, dns.zone_id or
provider.hub_vps_id. Several pairs apply together. 'aitown config set' with an unknown key lists every valid key.
It changes exactly the keys named: setting domain does not rewrite internal_domain or the Headscale URL (re-run
'aitown init --force --domain <domain>' for that).`,
	Example: `  aitown config set provider.hub_vps_id=12345 provider.spoke_vps_id=12346 dns.zone_id=abc123
  aitown config set hub.ssh_user=ops spoke.ssh_user=ops`,
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := config.Load(flagConfig)
		if err != nil {
			return err
		}
		var changes []configChange
		for _, arg := range args {
			key, value, ok := strings.Cut(arg, "=")
			if !ok {
				return fmt.Errorf("%q is not key=value", arg)
			}
			key = strings.TrimSpace(key)
			old, err := cfg.Get(key)
			if err != nil {
				return err
			}
			if err := cfg.Set(key, value); err != nil {
				return err
			}
			now, _ := cfg.Get(key)
			changes = append(changes, configChange{Key: key, Old: old, New: now})
		}
		if err := config.Save(flagConfig, cfg); err != nil {
			return err
		}
		if flagJSON {
			return printJSON(map[string]any{"status": "updated", "path": config.ResolvePath(flagConfig), "changes": changes})
		}
		shown := func(v string) string {
			if v == "" {
				return "(empty)"
			}
			return v
		}
		for _, c := range changes {
			fmt.Printf("%s: %s -> %s\n", c.Key, shown(c.Old), shown(c.New))
		}
		return nil
	},
}

var tailnetSwitchCmd = &cobra.Command{
	Use:   "switch",
	Short: "Point hub.host and spoke.host at their Headscale names once both nodes and this workstation are on the tailnet",
	Long: `After 'tailnet join' for the Hub, the Spoke and this workstation, move hub.host and spoke.host from the
bootstrap addresses to hub.<internal_domain> and spoke.<internal_domain>. Nothing changes unless both nodes have a
recorded tailnet IPv4 and each name resolves from this workstation to exactly that address.

This does not trust any SSH host key: pin the new names with 'aitown host-key trust' before, because every SSH command uses them afterwards.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := config.Load(flagConfig)
		if err != nil {
			return err
		}
		var lookup provision.LookupFunc
		if !flagSkipDNSCheck {
			lookup = func(ctx context.Context, host string) ([]string, error) {
				return net.DefaultResolver.LookupHost(ctx, host)
			}
		}
		ctx, cancel := signalContext()
		defer cancel()
		changed, err := provision.TailnetSwitch(ctx, &cfg, lookup)
		if err != nil {
			return err
		}
		if len(changed) > 0 {
			if err := config.Save(flagConfig, cfg); err != nil {
				return err
			}
		}
		if flagJSON {
			return printJSON(map[string]any{"status": "switched", "changed": changed, "hub_host": cfg.Hub.Host, "spoke_host": cfg.Spoke.Host})
		}
		fmt.Printf("hub.host   = %s\nspoke.host = %s\n", cfg.Hub.Host, cfg.Spoke.Host)
		fmt.Println("SSH now goes to these names, so their host keys must be pinned (fingerprints from the VPS console; skip what is already pinned):")
		fmt.Printf("  aitown host-key trust --host %s --fingerprint SHA256:...\n  aitown host-key trust --host %s --fingerprint SHA256:...\n", cfg.Hub.Host, cfg.Spoke.Host)
		fmt.Println("Then: aitown security lockdown-ssh --target all --dry-run")
		return nil
	},
}

// recordConfig applies mutate to the saved config and writes it back. mutate returns the keys it really changed (none:
// nothing is written). It is for bookkeeping after a command already succeeded, so callers warn on an error instead
// of failing the command.
func recordConfig(mutate func(*config.Config) []string) ([]string, error) {
	cfg, err := config.Load(flagConfig)
	if err != nil {
		return nil, err
	}
	keys := mutate(&cfg)
	if len(keys) == 0 {
		return nil, nil
	}
	if err := config.Save(flagConfig, cfg); err != nil {
		return nil, err
	}
	return keys, nil
}

func nodeConfig(cfg *config.Config, target string) (*config.HostConfig, string) {
	if target == "spoke" {
		return &cfg.Spoke, "spoke"
	}
	return &cfg.Hub, "hub"
}

func init() {
	f := initCmd.Flags()
	f.StringVar(&initIn.Domain, "domain", "", "Base domain; derives internal_domain, the Headscale and Forgejo URLs and the node names")
	f.StringVar(&initIn.HubHost, "hub-host", "", "Hub address for the first SSH connection (public IP or host name)")
	f.StringVar(&initIn.SpokeHost, "spoke-host", "", "Spoke address for the first SSH connection (public IP or host name)")
	f.StringVar(&initIn.SSHUser, "ssh-user", "", "SSH user on both nodes (the provider's initial user, usually root; host init switches it to ops)")
	f.StringVar(&initIn.SSHKey, "ssh-key", "", "SSH private key path (default ~/.ssh/aitown_ed25519)")
	f.StringVar(&initIn.Provider, "provider", "", "VPS provider adapter: hostinger | generic")
	f.StringVar(&initIn.HubVPSID, "hub-vps-id", "", "Provider id of the Hub VPS")
	f.StringVar(&initIn.SpokeVPSID, "spoke-vps-id", "", "Provider id of the Spoke VPS")
	f.StringVar(&initIn.DNSProvider, "dns-provider", "", "DNS provider: cloudflare | hostinger | manual")
	f.StringVar(&initIn.ZoneID, "zone-id", "", "DNS zone id")
	f.StringVar(&initIn.ForgeProvider, "forge-provider", "", "Git forge: forgejo | github")
	f.StringVar(&initIn.ForgeOrg, "forge-org", "", "Forge organisation")
	f.BoolVar(&initForce, "force", false, "Replace an existing configuration file")
	f.BoolVar(&initDiscover, "discover", false, "Read the VPS of the Hostinger account (token from `aitown provider login` or $HOSTINGER_API_TOKEN) and fill the VPS ids and both addresses")
	f.BoolVar(&initNoDiscover, "no-discover", false, "On a terminal, do not offer to read the VPS account")

	tailnetSwitchCmd.Flags().BoolVar(&flagSkipDNSCheck, "skip-dns-check", false, "Do not require the names to resolve from this workstation")
	tailnetCmd.AddCommand(tailnetSwitchCmd)

	configCmd.AddCommand(configShowCmd, configGetCmd, configSetCmd)
	rootCmd.AddCommand(configCmd)
}
