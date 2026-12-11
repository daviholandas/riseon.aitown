package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"
	"gopkg.in/yaml.v3"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/provision"
)

func isInteractive() bool {
	return !flagJSON && term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

var (
	flagSkipDNSCheck bool
	flagConfigDerive bool
)

var configCmd = &cobra.Command{
	Use:   "config",
	Short: "Show or change the workstation configuration without editing the file",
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
provider.hub_vps_id. Several pairs apply together. 'aitown configure config set' with an unknown key lists every valid key.
It changes exactly the keys named: setting domain does not rewrite internal_domain or the Headscale URL (use the
--derive flag, or the guided TUI, for that). When config.yaml does not exist yet, set starts from the documented
placeholder defaults and creates it.`,
	Example: `  aitown configure config set --derive domain=town.example.org hub.host=203.0.113.10 spoke.host=203.0.113.20
  aitown configure config set provider.hub_vps_id=12345 provider.spoke_vps_id=12346 dns.zone_id=abc123
  aitown configure config set hub.ssh_user=ops spoke.ssh_user=ops`,
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := config.Load(flagConfig)
		if errors.Is(err, fs.ErrNotExist) {
			cfg, err = config.ExampleConfig(), nil
		}
		if err != nil {
			return err
		}
		var changes []configChange
		if flagConfigDerive {
			for _, arg := range args {
				if key, value, ok := strings.Cut(arg, "="); ok && strings.TrimSpace(key) == "domain" {
					old := cfg
					if err := cfg.ApplyDomain(value); err != nil {
						return err
					}
					for _, k := range []string{"domain", "internal_domain", "headscale.url", "headscale.base_domain", "forge.url"} {
						was, _ := old.Get(k)
						now, _ := cfg.Get(k)
						if was != now {
							changes = append(changes, configChange{Key: k, Old: was, New: now})
						}
					}
				}
			}
		}
		for _, arg := range args {
			if key, _, ok := strings.Cut(arg, "="); ok && flagConfigDerive && strings.TrimSpace(key) == "domain" {
				continue
			}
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

This does not trust any SSH host key: pin the new names with 'aitown configure host-key trust' before, because every SSH command uses them afterwards.`,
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
		fmt.Printf("  aitown configure host-key trust --host %s --fingerprint SHA256:...\n  aitown configure host-key trust --host %s --fingerprint SHA256:...\n", cfg.Hub.Host, cfg.Spoke.Host)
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
	configSetCmd.Flags().BoolVar(&flagConfigDerive, "derive", false, "With domain=<d>: also derive internal_domain, the Headscale and Forgejo URLs from it")
	tailnetSwitchCmd.Flags().BoolVar(&flagSkipDNSCheck, "skip-dns-check", false, "Do not require the names to resolve from this workstation")
	tailnetCmd.AddCommand(tailnetSwitchCmd)

	configCmd.AddCommand(configShowCmd, configGetCmd, configSetCmd)
}
