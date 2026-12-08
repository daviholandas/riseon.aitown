package security

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/config"
)

// ValidateServiceURL enforces HTTPS for public/internal service URLs while permitting loopback HTTP tunnels.
func ValidateServiceURL(raw string, cfg config.Config) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fmt.Errorf("empty service URL")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("parse URL %q: %w", raw, err)
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return fmt.Errorf("URL %q has empty hostname", raw)
	}
	if scheme == "https" {
		return nil
	}
	if scheme == "http" {
		if host == "127.0.0.1" || host == "localhost" || host == "::1" {
			return nil
		}
		if cfg.InternalDomain != "" && strings.HasSuffix(host, "."+strings.ToLower(cfg.InternalDomain)) {
			return fmt.Errorf("internal service %q must use HTTPS over Caddy TLS, not plaintext HTTP", raw)
		}
		return fmt.Errorf("external service URL %q must use https://", raw)
	}
	return fmt.Errorf("unsupported URL scheme %q in %q", u.Scheme, raw)
}
