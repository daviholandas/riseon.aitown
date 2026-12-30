// Package egressproxy implements an L7 domain-allowlisted HTTP/CONNECT egress proxy
// with anti-DNS-rebinding and anti-SSRF IP filtering for isolated worker sandboxes.
package egressproxy

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

var (
	cgnatPrefix  = netip.MustParsePrefix("100.64.0.0/10")
	thisNet4     = netip.MustParsePrefix("0.0.0.0/8")
	broadcast4   = netip.MustParseAddr("255.255.255.255")
	defaultPorts = PortPolicy{
		Connect: []int{443},
		HTTP:    []int{80},
	}
)

// PortPolicy defines permitted destination ports for CONNECT tunnels and plain HTTP requests.
// A nil list means "not configured" (the default applies); an empty, non-nil list means "none".
type PortPolicy struct {
	Connect []int `yaml:"connect"`
	HTTP    []int `yaml:"http"`
}

// Config configures the sandbox egress proxy allowlist and tunnel limits.
type Config struct {
	AllowedPorts         PortPolicy `yaml:"allowed_ports"`
	MaxConcurrentTunnels int        `yaml:"max_concurrent_tunnels"`
	DialTimeoutSeconds   int        `yaml:"dial_timeout_seconds"`
	IdleTimeoutSeconds   int        `yaml:"idle_timeout_seconds"`
	AllowedDomains       []string   `yaml:"allowed_domains"`
	AllowedTailnetHosts  []string   `yaml:"allowed_tailnet_hosts"`
}

// LoadConfig reads and validates a YAML egress allowlist file.
func LoadConfig(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read egress allowlist %s: %w", path, err)
	}
	var cfg Config
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse egress allowlist %s: %w", path, err)
	}
	if err := ValidateConfig(&cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// ValidateConfig applies defaults and rejects unsafe wildcard catch-alls, raw IPs, and invalid ports.
// A port list that is omitted (nil) gets the default; a list written as empty (`http: []`) is a deliberate
// "no plain HTTP" and stays empty, so an allowlist can close port 80 without silently reopening it.
func ValidateConfig(cfg *Config) error {
	if cfg == nil {
		return errors.New("egress config cannot be nil")
	}
	if cfg.AllowedPorts.Connect == nil {
		cfg.AllowedPorts.Connect = append([]int(nil), defaultPorts.Connect...)
	}
	if cfg.AllowedPorts.HTTP == nil {
		cfg.AllowedPorts.HTTP = append([]int(nil), defaultPorts.HTTP...)
	}
	if cfg.MaxConcurrentTunnels <= 0 {
		cfg.MaxConcurrentTunnels = 64
	}
	if cfg.DialTimeoutSeconds <= 0 {
		cfg.DialTimeoutSeconds = 10
	}
	if cfg.IdleTimeoutSeconds <= 0 {
		cfg.IdleTimeoutSeconds = 60
	}

	for _, p := range cfg.AllowedPorts.Connect {
		if p <= 0 || p > 65535 {
			return fmt.Errorf("invalid connect port %d", p)
		}
	}
	for _, p := range cfg.AllowedPorts.HTTP {
		if p <= 0 || p > 65535 {
			return fmt.Errorf("invalid http port %d", p)
		}
	}

	normDomains := make([]string, 0, len(cfg.AllowedDomains))
	for _, d := range cfg.AllowedDomains {
		norm := normalizePattern(d)
		if err := validateDomainPattern(norm, true); err != nil {
			return err
		}
		normDomains = append(normDomains, norm)
	}
	if len(normDomains) == 0 {
		return errors.New("allowed_domains cannot be empty")
	}
	cfg.AllowedDomains = normDomains

	normTailnet := make([]string, 0, len(cfg.AllowedTailnetHosts))
	for _, th := range cfg.AllowedTailnetHosts {
		norm := normalizePattern(th)
		if err := validateDomainPattern(norm, false); err != nil {
			return err
		}
		normTailnet = append(normTailnet, norm)
	}
	cfg.AllowedTailnetHosts = normTailnet
	return nil
}

// AddExtraHosts appends comma-separated or list domain/tailnet entries and re-validates Config.
func (c *Config) AddExtraHosts(domains, tailnetHosts []string) error {
	for _, d := range domains {
		if t := normalizePattern(d); t != "" {
			c.AllowedDomains = append(c.AllowedDomains, t)
		}
	}
	for _, th := range tailnetHosts {
		if t := normalizePattern(th); t != "" {
			c.AllowedTailnetHosts = append(c.AllowedTailnetHosts, t)
		}
	}
	return ValidateConfig(c)
}

func normalizePattern(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.TrimSuffix(s, ".")
}

func validateDomainPattern(pat string, allowSubdomainWildcard bool) error {
	if pat == "" {
		return errors.New("empty domain pattern in allowlist")
	}
	if pat == "*" || pat == "*." {
		return fmt.Errorf("wildcard catch-all %q is forbidden", pat)
	}
	hostPart := pat
	if strings.HasPrefix(pat, "*.") {
		if !allowSubdomainWildcard {
			return fmt.Errorf("wildcard %q is forbidden in allowed_tailnet_hosts", pat)
		}
		hostPart = strings.TrimPrefix(pat, "*.")
		if strings.Count(hostPart, ".") < 1 {
			return fmt.Errorf("single-label wildcard %q is forbidden", pat)
		}
	}
	if strings.Contains(hostPart, "*") {
		return fmt.Errorf("invalid wildcard placement in %q", pat)
	}
	if _, err := netip.ParseAddr(hostPart); err == nil {
		return fmt.Errorf("raw IP literal %q is forbidden in domain allowlist", pat)
	}
	if strings.ContainsAny(hostPart, " /:@") {
		return fmt.Errorf("invalid domain characters in %q", pat)
	}
	return nil
}

// MatchHost checks whether host is explicitly allowlisted and whether Tailnet CGNAT IPs are permitted for it.
func (c Config) MatchHost(host string) (allowed bool, allowTailnet bool, reason string) {
	h := normalizePattern(host)
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	if h == "" {
		return false, false, "empty_host"
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return false, false, "ip_literal_forbidden"
	}
	for _, th := range c.AllowedTailnetHosts {
		if h == th {
			return true, true, "allowed_tailnet_host"
		}
	}
	for _, d := range c.AllowedDomains {
		if h == d {
			return true, false, "allowed_domain"
		}
		if strings.HasPrefix(d, "*.") {
			suffix := d[1:] // ".example.com"
			if strings.HasSuffix(h, suffix) && len(h) > len(suffix) {
				return true, false, "allowed_domain"
			}
		}
	}
	return false, false, "domain_not_allowlisted"
}

// AllowConnectPort reports whether port is allowed for HTTP CONNECT tunneling.
func (c Config) AllowConnectPort(port int) bool {
	for _, p := range c.AllowedPorts.Connect {
		if p == port {
			return true
		}
	}
	return false
}

// AllowHTTPPort reports whether port is allowed for plain HTTP GET/HEAD requests.
func (c Config) AllowHTTPPort(port int) bool {
	for _, p := range c.AllowedPorts.HTTP {
		if p == port {
			return true
		}
	}
	return false
}

// IsBlockedIP returns true for loopback, private RFC1918/ULA, link-local/metadata,
// unspecified, multicast, broadcast, and (unless allowTailnet is true) Tailnet CGNAT 100.64.0.0/10.
func IsBlockedIP(addr netip.Addr, allowTailnet bool) bool {
	addr = addr.Unmap()
	if !addr.IsValid() ||
		addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() ||
		addr.IsInterfaceLocalMulticast() {
		return true
	}
	if thisNet4.Contains(addr) || addr == broadcast4 {
		return true
	}
	if cgnatPrefix.Contains(addr) {
		return !allowTailnet
	}
	return false
}
