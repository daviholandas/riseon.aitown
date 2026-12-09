// Package credgateway implements the Hub credential gateway: a reverse proxy that holds the provider and
// platform credentials (LLM API keys, Telegram bot token, Woodpecker token) outside the Hermes container and
// injects them on fixed, allowlisted upstream routes. Hermes only ever sees opaque placeholders, so a
// compromised agent process, plugin or dependency can use a credential through the gateway while it runs but
// can never read or exfiltrate it (docs/en/adr/0010-credential-gateway.md).
package credgateway

import (
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// Injection modes.
const (
	// InjectBearer sets `Authorization: Bearer <secret>`.
	InjectBearer = "bearer"
	// InjectHeader sets `<header>: <secret>` (e.g. Anthropic `x-api-key`, Gemini `x-goog-api-key`).
	InjectHeader = "header"
	// InjectTelegramPath rewrites the Bot API path `/bot<placeholder>/<method>` (and `/file/bot<placeholder>/...`)
	// to carry the real token, which Telegram expects in the URL path.
	InjectTelegramPath = "telegram_path"
)

// MinSecretLength rejects obviously wrong credentials (and keeps response redaction from matching noise).
const MinSecretLength = 8

var (
	routeNameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)
	envNameRE   = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,63}$`)
	headerRE    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,63}$`)
)

// Route is one credential-injecting upstream. The route is served at `/<name>/...` and forwards only to its
// fixed upstream; the request never chooses the destination host.
type Route struct {
	Name string `yaml:"name"`
	// Upstream is a fixed https:// URL (scheme, host and optional base path).
	Upstream string `yaml:"upstream"`
	// UpstreamEnv names an environment variable holding the https:// upstream instead (deployment-specific
	// hosts such as the Tailnet Woodpecker URL). Exactly one of Upstream / UpstreamEnv is set.
	UpstreamEnv string `yaml:"upstream_env"`
	// CredentialEnv names the environment variable holding the secret. An empty value disables the route
	// (requests get 503), so only configured providers are reachable.
	CredentialEnv string `yaml:"credential_env"`
	Inject        string `yaml:"inject"`
	Header        string `yaml:"header"`
	// Methods allowed on this route (default GET, HEAD, POST).
	Methods []string `yaml:"methods"`
	// Tailnet permits upstream addresses in the Tailnet CGNAT range (100.64.0.0/10); everything private,
	// loopback, link-local and metadata stays blocked.
	Tailnet bool `yaml:"tailnet"`

	upstreamURL *url.URL
	secret      string
	methods     map[string]bool
}

// Enabled reports whether the route has a credential.
func (r *Route) Enabled() bool { return r.secret != "" }

// Config is the gateway route table (hub/credential-gateway/routes.yaml).
type Config struct {
	MaxRequestBodyMB             int     `yaml:"max_request_body_mb"`
	MaxConcurrent                int     `yaml:"max_concurrent"`
	DialTimeoutSeconds           int     `yaml:"dial_timeout_seconds"`
	ResponseHeaderTimeoutSeconds int     `yaml:"response_header_timeout_seconds"`
	Routes                       []Route `yaml:"routes"`
}

// LoadConfig reads the route table and resolves upstreams and secrets from getenv.
func LoadConfig(path string, getenv func(string) string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read routes %s: %w", path, err)
	}
	var cfg Config
	dec := yaml.NewDecoder(strings.NewReader(string(raw)))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("parse routes %s: %w", path, err)
	}
	if err := cfg.Resolve(getenv); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Resolve validates the table, applies defaults and reads upstreams and secrets from getenv.
func (c *Config) Resolve(getenv func(string) string) error {
	if getenv == nil {
		getenv = os.Getenv
	}
	if c.MaxRequestBodyMB <= 0 {
		c.MaxRequestBodyMB = 64
	}
	if c.MaxConcurrent <= 0 {
		c.MaxConcurrent = 64
	}
	if c.DialTimeoutSeconds <= 0 {
		c.DialTimeoutSeconds = 10
	}
	if c.ResponseHeaderTimeoutSeconds <= 0 {
		c.ResponseHeaderTimeoutSeconds = 600
	}
	if len(c.Routes) == 0 {
		return errors.New("routes cannot be empty")
	}
	seen := map[string]bool{}
	for i := range c.Routes {
		r := &c.Routes[i]
		if !routeNameRE.MatchString(r.Name) {
			return fmt.Errorf("route %q: name must match %s", r.Name, routeNameRE)
		}
		if seen[r.Name] {
			return fmt.Errorf("route %q: duplicate name", r.Name)
		}
		seen[r.Name] = true
		if !envNameRE.MatchString(r.CredentialEnv) {
			return fmt.Errorf("route %q: credential_env %q is not a valid env name", r.Name, r.CredentialEnv)
		}
		switch r.Inject {
		case InjectBearer, InjectTelegramPath:
			if r.Header != "" {
				return fmt.Errorf("route %q: header is only valid with inject: header", r.Name)
			}
		case InjectHeader:
			if !headerRE.MatchString(r.Header) || isHopByHop(r.Header) {
				return fmt.Errorf("route %q: invalid header %q", r.Name, r.Header)
			}
		default:
			return fmt.Errorf("route %q: inject must be %s, %s or %s", r.Name, InjectBearer, InjectHeader, InjectTelegramPath)
		}

		upstream := r.Upstream
		switch {
		case r.Upstream != "" && r.UpstreamEnv != "":
			return fmt.Errorf("route %q: set upstream or upstream_env, not both", r.Name)
		case r.UpstreamEnv != "":
			if !envNameRE.MatchString(r.UpstreamEnv) {
				return fmt.Errorf("route %q: upstream_env %q is not a valid env name", r.Name, r.UpstreamEnv)
			}
			upstream = strings.TrimSpace(getenv(r.UpstreamEnv))
		case r.Upstream == "":
			return fmt.Errorf("route %q: upstream is required", r.Name)
		}

		methods := r.Methods
		if len(methods) == 0 {
			methods = []string{http.MethodGet, http.MethodHead, http.MethodPost}
		}
		r.methods = map[string]bool{}
		for _, m := range methods {
			switch m {
			case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
				r.methods[m] = true
			default:
				return fmt.Errorf("route %q: method %q is not allowed", r.Name, m)
			}
		}

		secret := strings.TrimSpace(getenv(r.CredentialEnv))
		if secret == "" {
			continue // disabled route: answered with 503, never forwarded
		}
		if strings.ContainsAny(secret, "\r\n\x00") {
			return fmt.Errorf("route %q: %s contains control characters", r.Name, r.CredentialEnv)
		}
		if len(secret) < MinSecretLength {
			return fmt.Errorf("route %q: %s is shorter than %d characters", r.Name, r.CredentialEnv, MinSecretLength)
		}
		if r.Inject == InjectTelegramPath && strings.ContainsAny(secret, "/?#% ") {
			return fmt.Errorf("route %q: %s is not a valid Bot API token", r.Name, r.CredentialEnv)
		}
		u, err := parseUpstream(upstream)
		if err != nil {
			return fmt.Errorf("route %q: %w", r.Name, err)
		}
		r.upstreamURL = u
		r.secret = secret
	}
	return nil
}

func parseUpstream(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, errors.New("upstream URL is empty")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid upstream %q: %w", raw, err)
	}
	if u.Scheme != "https" {
		return nil, fmt.Errorf("upstream %q must use https", raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return nil, fmt.Errorf("upstream %q must not carry userinfo, query or fragment", raw)
	}
	host := u.Hostname()
	if host == "" {
		return nil, fmt.Errorf("upstream %q has no host", raw)
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return nil, fmt.Errorf("upstream %q must use a hostname, not an IP literal", raw)
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	u.RawPath = ""
	return u, nil
}

var hopByHop = map[string]bool{
	"connection": true, "proxy-connection": true, "keep-alive": true, "proxy-authenticate": true,
	"proxy-authorization": true, "te": true, "trailer": true, "transfer-encoding": true, "upgrade": true,
	"host": true,
}

func isHopByHop(h string) bool { return hopByHop[strings.ToLower(h)] }
