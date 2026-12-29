package provision

import (
	"context"
	"fmt"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/config"
)

var domainRE = config.DomainRE

// LookupFunc resolves a host name to addresses (net.DefaultResolver.LookupHost in production).
type LookupFunc func(ctx context.Context, host string) ([]string, error)

// TailnetSwitch moves bright.host and handover.host from their bootstrap addresses to the Headscale names
// (bright.<internal_domain>, handover.<internal_domain>) once both nodes joined and the workstation can resolve them. It
// changes cfg only when every check passes, and returns the keys it changed. A nil lookup skips the DNS check.
func TailnetSwitch(ctx context.Context, cfg *config.Config, lookup LookupFunc) ([]string, error) {
	internal := strings.ToLower(strings.TrimSpace(cfg.InternalDomain))
	if !domainRE.MatchString(internal) || internal == "example.com" || strings.HasSuffix(internal, ".example.com") {
		return nil, fmt.Errorf("set a real domain first (internal_domain is %q): aitown provision config set domain=<domain> internal_domain=internal.<domain>", cfg.InternalDomain)
	}
	type node struct {
		target string
		host   *config.HostConfig
	}
	nodes := []node{{"bright", &cfg.Bright}, {"handover", &cfg.Handover}}
	names := make([]string, len(nodes))
	for i, n := range nodes {
		ip := strings.TrimSpace(n.host.TailscaleIP)
		if ip == "" {
			return nil, fmt.Errorf("%s has no recorded tailnet IPv4: run `aitown provision config set %s.tailscale_ip=<address>` first", n.target, n.target)
		}
		names[i] = n.target + "." + internal
		if lookup == nil {
			continue
		}
		addrs, err := lookup(ctx, names[i])
		if err != nil {
			return nil, fmt.Errorf("%s does not resolve from this workstation (%v): join this workstation to the tailnet and check MagicDNS, or pass --skip-dns-check", names[i], err)
		}
		matched := false
		for _, a := range addrs {
			matched = matched || a == ip
		}
		if !matched {
			return nil, fmt.Errorf("%s resolves to %s, not the %s tailnet IPv4 %s: check `tailscale status` before switching", names[i], strings.Join(addrs, ","), n.target, ip)
		}
	}
	var changed []string
	for i, n := range nodes {
		if n.host.Host != names[i] {
			n.host.Host = names[i]
			changed = append(changed, n.target+".host")
		}
	}
	return changed, nil
}
