// Package config loads, validates, and persists the AI Town Hub & Products configuration.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// SchemaVersion is the current configuration schema revision.
const SchemaVersion = 3

// RemoteRepoDir is where the repository lives on the Hub and the Products (`aitown provision sync` writes it there, and
// `aitown provision` runs from it). It is chosen so that its `hub/` directory is
// HubStackDir: the Hub compose stack reads its `.env` files from the same directory `aitown secrets apply` writes.
const RemoteRepoDir = "/opt/aitown"

// HubStackDir is the Hub compose project directory on the Hub (`RemoteRepoDir/hub`). Secrets streamed to the Hub,
// The backup scripts and Ansible's `hub_stack_dir` all use this path.
const HubStackDir = RemoteRepoDir + "/hub"

// HostConfig identifies a single VPS node (Hub or Products).
type HostConfig struct {
	Name        string `yaml:"name"`
	Host        string `yaml:"host"`
	TailscaleIP string `yaml:"tailscale_ip,omitempty"`
	UseTailnet  bool   `yaml:"use_tailnet,omitempty"`
	SSHUser     string `yaml:"ssh_user"`
	Port        int    `yaml:"port,omitempty"`
}

// SSHConfig stores local SSH key and strict host-key verification paths.
type SSHConfig struct {
	KeyPath        string `yaml:"key_path"`
	KnownHostsPath string `yaml:"known_hosts_path"`
	Port           int    `yaml:"port,omitempty"`
}

// ProviderConfig selects the infrastructure provider adapter.
type ProviderConfig struct {
	Name             string `yaml:"name"` // hostinger | generic
	TokenEnv         string `yaml:"token_env,omitempty"`
	HubVPSID         string `yaml:"hub_vps_id,omitempty"`
	ProductsVPSID    string `yaml:"products_vps_id,omitempty"`
	LegacySpokeVPSID string `yaml:"spoke_vps_id,omitempty"`
}

// DNSConfig configures public and internal DNS automation.
type DNSConfig struct {
	Provider string `yaml:"provider"` // cloudflare | hostinger | manual
	ZoneID   string `yaml:"zone_id,omitempty"`
	TokenEnv string `yaml:"token_env,omitempty"`
	Proxied  bool   `yaml:"proxied"`
}

// HeadscaleConfig describes the Hub coordination control plane.
type HeadscaleConfig struct {
	URL        string `yaml:"url"`
	BaseDomain string `yaml:"base_domain"`
}

// Config is the root configuration persisted on the operator workstation.
type Config struct {
	Version        int             `yaml:"version"`
	Domain         string          `yaml:"domain"`
	InternalDomain string          `yaml:"internal_domain"`
	Provider       ProviderConfig  `yaml:"provider"`
	DNS            DNSConfig       `yaml:"dns"`
	Headscale      HeadscaleConfig `yaml:"headscale"`
	Hub            HostConfig      `yaml:"hub"`
	Products       HostConfig      `yaml:"products"`
	SSH            SSHConfig       `yaml:"ssh"`
}

// DefaultPath returns ~/.config/aitown/config.yaml.
func DefaultPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(".", ".config", "aitown", "config.yaml")
	}
	return filepath.Join(home, ".config", "aitown", "config.yaml")
}

// ResolvePath returns explicit, $AITOWN_CONFIG, or DefaultPath() after tilde expansion.
func ResolvePath(explicit string) string {
	if s := strings.TrimSpace(explicit); s != "" {
		return ExpandTilde(s)
	}
	if env := strings.TrimSpace(os.Getenv("AITOWN_CONFIG")); env != "" {
		return ExpandTilde(env)
	}
	return DefaultPath()
}

// ExpandTilde replaces a leading "~/" with the active user's home directory.
func ExpandTilde(p string) string {
	p = strings.TrimSpace(p)
	if p == "~" {
		if h, err := os.UserHomeDir(); err == nil && h != "" {
			return h
		}
		return p
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if h, err := os.UserHomeDir(); err == nil && h != "" {
			return filepath.Join(h, p[2:])
		}
	}
	return p
}

// ExampleConfig returns a clean, non-personal default configuration template.
func ExampleConfig() Config {
	return Config{
		Version:        SchemaVersion,
		Domain:         "example.com",
		InternalDomain: "internal.example.com",
		Provider: ProviderConfig{
			Name:     "hostinger",
			TokenEnv: "HOSTINGER_API_TOKEN",
		},
		DNS: DNSConfig{
			Provider: "cloudflare",
			TokenEnv: "CLOUDFLARE_API_TOKEN",
			Proxied:  false,
		},
		Headscale: HeadscaleConfig{
			URL:        "https://headscale.example.com",
			BaseDomain: "internal.example.com",
		},
		Hub: HostConfig{
			Name:    "aitown-hub",
			Host:    "hub.internal.example.com",
			SSHUser: "ops",
			Port:    22,
		},
		Products: HostConfig{
			Name:    "aitown-products",
			Host:    "products.internal.example.com",
			SSHUser: "ops",
			Port:    22,
		},
		SSH: SSHConfig{
			KeyPath:        "~/.ssh/aitown_ed25519",
			KnownHostsPath: "~/.config/aitown/known_hosts",
			Port:           22,
		},
	}
}

func (c *Config) applyDefaults() {
	if c.Version == 0 {
		c.Version = SchemaVersion
	}
	if c.InternalDomain == "" && c.Domain != "" {
		c.InternalDomain = "internal." + c.Domain
	}
	if c.Provider.Name == "" {
		c.Provider.Name = "generic"
	}
	if c.DNS.Provider == "" {
		c.DNS.Provider = "cloudflare"
	}
	if c.SSH.Port == 0 {
		c.SSH.Port = 22
	}
	if c.Hub.Port == 0 {
		c.Hub.Port = c.SSH.Port
	}
	if c.Products.Port == 0 {
		c.Products.Port = c.SSH.Port
	}
	if c.Hub.SSHUser == "" {
		c.Hub.SSHUser = "ops"
	}
	if c.Products.SSHUser == "" {
		c.Products.SSHUser = "ops"
	}
	c.SSH.KeyPath = ExpandTilde(c.SSH.KeyPath)
	c.SSH.KnownHostsPath = ExpandTilde(c.SSH.KnownHostsPath)

}

// Validate checks required fields, allowed enum values, and non-overlapping endpoints.
func (c Config) Validate() error {
	if c.Version != SchemaVersion {
		return fmt.Errorf("unsupported config version %d (expected %d)", c.Version, SchemaVersion)
	}
	if strings.TrimSpace(c.Domain) == "" || strings.ContainsAny(c.Domain, " \t\n/") {
		return fmt.Errorf("invalid domain %q", c.Domain)
	}
	switch strings.ToLower(strings.TrimSpace(c.Provider.Name)) {
	case "hostinger", "generic":
	default:
		return fmt.Errorf("unsupported provider %q (allowed: hostinger, generic)", c.Provider.Name)
	}
	switch strings.ToLower(strings.TrimSpace(c.DNS.Provider)) {
	case "cloudflare", "hostinger", "manual":
	default:
		return fmt.Errorf("unsupported dns.provider %q (allowed: cloudflare, hostinger, manual)", c.DNS.Provider)
	}
	if c.SSH.Port < 1 || c.SSH.Port > 65535 {
		return fmt.Errorf("invalid ssh.port %d", c.SSH.Port)
	}
	for label, host := range map[string]HostConfig{"hub": c.Hub, "products": c.Products} {
		if host.UseTailnet {
			ip, err := netip.ParseAddr(host.TailscaleIP)
			if err != nil || !netip.MustParsePrefix("100.64.0.0/10").Contains(ip) {
				return fmt.Errorf("%s.use_tailnet requires a valid Tailnet IPv4 address", label)
			}
		}
		if host.Port < 1 || host.Port > 65535 {
			return fmt.Errorf("invalid %s.port %d", label, host.Port)
		}
		if strings.TrimSpace(host.Host) == "" && strings.TrimSpace(host.TailscaleIP) == "" {
			return fmt.Errorf("%s requires host or tailscale_ip", label)
		}
		if strings.TrimSpace(host.SSHUser) == "" {
			return fmt.Errorf("%s.ssh_user is required", label)
		}
	}
	if c.Hub.Host != "" && c.Products.Host != "" && strings.EqualFold(strings.TrimSpace(c.Hub.Host), strings.TrimSpace(c.Products.Host)) {
		return errors.New("hub.host and products.host must refer to distinct nodes")
	}
	return nil
}

// Load parses a strict YAML config file, expands paths, applies defaults, and validates.
func Load(path string) (Config, error) {
	resolved := ResolvePath(path)
	raw, err := os.ReadFile(resolved)
	if err != nil {
		return Config{}, fmt.Errorf("read config %s: %w", resolved, err)
	}
	// Accept the retired sections from existing schema v3 files while still rejecting unknown keys.
	var file struct {
		Config `yaml:",inline"`
		Forge  yaml.Node `yaml:"forge"`
		Ports  yaml.Node `yaml:"ports"`
		// Former name of the products node.
		Spoke *HostConfig `yaml:"spoke"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&file); err != nil {
		return Config{}, fmt.Errorf("parse config %s: %w", resolved, err)
	}
	cfg := file.Config
	if file.Spoke != nil && cfg.Products == (HostConfig{}) {
		cfg.Products = *file.Spoke
	}
	if cfg.Provider.ProductsVPSID == "" {
		cfg.Provider.ProductsVPSID = cfg.Provider.LegacySpokeVPSID
	}
	cfg.Provider.LegacySpokeVPSID = ""
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return Config{}, fmt.Errorf("validate config %s: %w", resolved, err)
	}
	return cfg, nil
}

// Save writes cfg safely with 0700 parent dir and 0600 file permissions.
func Save(path string, cfg Config) error {
	resolved := ResolvePath(path)
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("validate config: %w", err)
	}
	dir := filepath.Dir(resolved)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	}
	data, err := yaml.Marshal(&cfg)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".config-*.yaml")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write config: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp config: %w", err)
	}
	if err := os.Rename(tmpName, resolved); err != nil {
		return fmt.Errorf("rename config: %w", err)
	}
	cleanup = false
	return nil
}

// EffectiveHost keeps the bootstrap address for DNS while routing SSH privately after lockdown.
func (h HostConfig) EffectiveHost() string {
	if h.UseTailnet {
		return strings.TrimSpace(h.TailscaleIP)
	}
	if strings.TrimSpace(h.Host) != "" {
		return strings.TrimSpace(h.Host)
	}
	return strings.TrimSpace(h.TailscaleIP)
}

// Address returns user@host for SSH commands and host:port helper for dialing.
func (h HostConfig) UserHost() string {
	return h.SSHUser + "@" + h.EffectiveHost()
}

// HostPort formats host:port cleanly.
func (h HostConfig) HostPort(defaultPort int) string {
	p := h.Port
	if p == 0 {
		p = defaultPort
	}
	if p == 0 {
		p = 22
	}
	return h.EffectiveHost() + ":" + strconv.Itoa(p)
}
