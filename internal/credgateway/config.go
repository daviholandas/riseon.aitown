// Package credgateway implements the Bright credential gateway: a reverse proxy that holds the provider and
// platform credentials (LLM API keys, Telegram bot token and web research token) outside the Hermes container and
// injects them on fixed, allowlisted upstream routes. Hermes only ever sees opaque placeholders, so a
// compromised agent process, plugin or dependency can use a credential through the gateway while it runs but
// can never read or exfiltrate it (docs/en/adr/ADR-0010-credential-gateway-hermes-egress.md). Routes to fetch-capable
// services (Firecrawl) also enforce URL provenance (docs/en/adr/ADR-0011-web-research-provenance.md).
package credgateway

import (
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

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
	// InjectTelegramNotify accepts only an authenticated {text, silent} JSON POST on one fixed path and builds
	// the Telegram sendMessage request itself with the configured chat_id and link preview disabled.
	InjectTelegramNotify = "telegram_notify"
	// InjectImageDigest serves a credential-free read-only manifest digest lookup against a fixed table of
	// public container registries (POST /<name>/resolve).
	InjectImageDigest = "image_digest"
)

// MinSecretLength rejects obviously wrong credentials (and keeps response redaction from matching noise).
const MinSecretLength = 8

// MinNotifyCallerKeyLength matches the installer minimum for telegram_notify bearer keys.
const MinNotifyCallerKeyLength = 32

var (
	routeNameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)
	envNameRE   = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,63}$`)
	headerRE    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,63}$`)
	betaTokenRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

// Route is one credential-injecting upstream. The route is served at `/<name>/...` and forwards only to its
// fixed upstream; the request never chooses the destination host.
type Route struct {
	Name string `yaml:"name"`
	// Upstream is a fixed https:// URL (scheme, host and optional base path).
	Upstream string `yaml:"upstream"`
	// UpstreamEnv names an environment variable holding the https:// upstream instead (deployment-specific
	// hosts such as the Tailnet metrics URL). Exactly one of Upstream / UpstreamEnv is set.
	UpstreamEnv string `yaml:"upstream_env"`
	// CredentialEnv names the environment variable holding the secret. An empty value disables the route
	// (requests get 503), so only configured providers are reachable.
	CredentialEnv string `yaml:"credential_env"`
	// CallerKeyEnv names the environment variable holding the bearer key required from callers on
	// telegram_notify routes.
	CallerKeyEnv string `yaml:"caller_key_env"`
	// ChatIDEnv names the environment variable holding the fixed destination chat id on telegram_notify routes.
	ChatIDEnv string `yaml:"chat_id_env"`
	Inject    string `yaml:"inject"`
	Header    string `yaml:"header"`
	// Methods allowed on this route (default GET, HEAD, POST).
	Methods []string `yaml:"methods"`
	// Tailnet permits upstream addresses in the Tailnet CGNAT range (100.64.0.0/10); everything private,
	// loopback, link-local and metadata stays blocked.
	Tailnet bool `yaml:"tailnet"`
	// CAEnv names an environment variable holding the base64 PEM bundle
	// that replaces the system roots for this route's upstream. Empty keeps system roots.
	CAEnv string `yaml:"ca_env"`
	// QueryParams, when set, lists the only query parameters forwarded on this route.
	QueryParams []string `yaml:"query_params"`
	// StripBetas lists `anthropic-beta` feature tokens this route's upstream rejects; they are removed from the
	// caller's `anthropic-beta` header before forwarding. MiniMax's Anthropic-compatible endpoint fails tool-use
	// requests when the fine-grained tool-streaming beta is present, and Hermes only strips it for MiniMax base
	// URLs it recognizes, never for a gateway URL.
	StripBetas []string `yaml:"strip_betas"`
	// DirectOAuth allows dual-mode LLM hosts (e.g. api.anthropic.com, generativelanguage.googleapis.com) to be
	// reached via hermes-egress-proxy for OAuth subscriptions when API keys are not configured. Never allowed on
	// provenance, tailnet or telegram routes.
	DirectOAuth bool `yaml:"direct_oauth"`
	// Hosts are extra hostnames (Docker network aliases of the gateway) that serve this route at the root path,
	// for SDKs that drop the path of a configured base URL (firecrawl-py calls `<host>/v2/...`).
	Hosts []string `yaml:"hosts"`
	// Paths restricts the route to these exact paths (relative to `/<name>`, or to `/` on a Hosts alias);
	// empty allows every path.
	Paths []string `yaml:"paths"`
	// Provenance makes a fetch-capable upstream read only approved URLs (see Provenance).
	Provenance *Provenance `yaml:"provenance"`

	upstreamURL *url.URL
	rootCAs     *x509.CertPool
	query       map[string]bool
	stripBetas  map[string]bool // lower-cased `anthropic-beta` tokens dropped before forwarding
	secret      string
	callerKey   string
	chatID      string
	needles     [][]byte // every form of the route's secrets to redact from responses, logs and errors
	methods     map[string]bool
	paths       map[string]bool
}

// Provenance limits which URLs a fetch-capable upstream (Firecrawl) may be asked to read, so an injected agent
// cannot make it request `https://attacker.example/?d=<data>`. A URL is approved when it was returned as a result
// by a search on this route (an item of a ResultArrays array in a RecordPaths response), or when it has
// no query string and its host is in TrustedHosts. Links inside fetched pages are deliberately not approved: a
// page listing many attacker links would let the choice of link encode data.
type Provenance struct {
	// FetchPaths carry a JSON body whose `url` (string) or `urls` (array) must be approved.
	FetchPaths []string `yaml:"fetch_paths"`
	// RecordPaths are the search paths whose successful JSON responses approve their result URLs.
	RecordPaths []string `yaml:"record_paths"`
	// ResultArrays names the JSON keys whose array values hold search results (Firecrawl `web`, `news`,
	// `images`); each item approves its `url` (object item) or itself (string item). No other array is read.
	ResultArrays []string `yaml:"result_arrays"`
	// RequestFields lists, per path in Paths, the top-level JSON fields a request may carry; anything else
	// (Firecrawl `actions`, `headers`, `webhook`, `scrapeOptions`, ...) is rejected.
	RequestFields map[string][]string `yaml:"request_fields"`
	// TrustedHosts are exact hostnames (no wildcards) whose query-less URLs are approved without a search.
	TrustedHosts []string `yaml:"trusted_hosts"`
	// MaxURLs bounds the approved-URL store (oldest evicted first); TTLHours expires approvals.
	MaxURLs  int `yaml:"max_urls"`
	TTLHours int `yaml:"ttl_hours"`
	// MaxRecordMB bounds the response size parsed for results; larger responses pass through unrecorded.
	MaxRecordMB int `yaml:"max_record_mb"`

	fetch   map[string]bool
	record  map[string]bool
	results map[string]bool
	fields  map[string]map[string]bool
	trusted map[string]bool
	store   *urlStore
}

// Enabled reports whether the route has a credential (or is a credential-free built-in route).
func (r *Route) Enabled() bool { return r.secret != "" || r.Inject == InjectImageDigest }

// Config is the gateway route table (nodes/bright/credential-gateway/routes.yaml).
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
	hosts := map[string]bool{}
	for i := range c.Routes {
		r := &c.Routes[i]
		if !routeNameRE.MatchString(r.Name) {
			return fmt.Errorf("route %q: name must match %s", r.Name, routeNameRE)
		}
		if seen[r.Name] {
			return fmt.Errorf("route %q: duplicate name", r.Name)
		}
		seen[r.Name] = true
		for _, h := range r.Hosts {
			if !aliasRE.MatchString(h) || hosts[h] {
				return fmt.Errorf("route %q: host alias %q must be a unique lowercase DNS label", r.Name, h)
			}
			hosts[h] = true
		}
		if r.Inject != InjectImageDigest && !envNameRE.MatchString(r.CredentialEnv) {
			return fmt.Errorf("route %q: credential_env %q is not a valid env name", r.Name, r.CredentialEnv)
		}
		switch r.Inject {
		case InjectImageDigest:
			if r.CredentialEnv != "" || r.Header != "" || r.CallerKeyEnv != "" || r.ChatIDEnv != "" ||
				r.Upstream != "" || r.UpstreamEnv != "" || r.CAEnv != "" ||
				r.Provenance != nil || r.DirectOAuth || r.Tailnet ||
				len(r.QueryParams) > 0 || len(r.StripBetas) > 0 || len(r.Hosts) > 0 {
				return fmt.Errorf("route %q: %s does not allow credentials, upstreams, header, provenance, direct_oauth, tailnet, hosts, query_params, strip_betas or ca_env", r.Name, InjectImageDigest)
			}
			if len(r.Paths) != 1 || r.Paths[0] != "/resolve" {
				return fmt.Errorf("route %q: %s requires paths: [/resolve]", r.Name, InjectImageDigest)
			}
			if len(r.Methods) != 1 || r.Methods[0] != http.MethodPost {
				return fmt.Errorf("route %q: %s requires methods: [POST]", r.Name, InjectImageDigest)
			}
		case InjectBearer, InjectTelegramPath:
			if r.Header != "" {
				return fmt.Errorf("route %q: header is only valid with inject: header", r.Name)
			}
			if r.CallerKeyEnv != "" || r.ChatIDEnv != "" {
				return fmt.Errorf("route %q: caller_key_env and chat_id_env are only valid with inject: %s", r.Name, InjectTelegramNotify)
			}
		case InjectTelegramNotify:
			if r.Header != "" || r.Provenance != nil || r.DirectOAuth || r.Tailnet || len(r.QueryParams) > 0 || len(r.StripBetas) > 0 || len(r.Hosts) > 0 {
				return fmt.Errorf("route %q: %s does not allow header, provenance, direct_oauth, tailnet, hosts, query_params or strip_betas", r.Name, InjectTelegramNotify)
			}
			if !envNameRE.MatchString(r.CallerKeyEnv) {
				return fmt.Errorf("route %q: caller_key_env %q is not a valid env name", r.Name, r.CallerKeyEnv)
			}
			if !envNameRE.MatchString(r.ChatIDEnv) {
				return fmt.Errorf("route %q: chat_id_env %q is not a valid env name", r.Name, r.ChatIDEnv)
			}
			if len(r.Paths) != 1 {
				return fmt.Errorf("route %q: %s requires exactly one fixed path", r.Name, InjectTelegramNotify)
			}
			if len(r.Methods) != 1 || r.Methods[0] != http.MethodPost {
				return fmt.Errorf("route %q: %s requires methods: [POST]", r.Name, InjectTelegramNotify)
			}
		case InjectHeader:
			if !headerRE.MatchString(r.Header) || isHopByHop(r.Header) {
				return fmt.Errorf("route %q: invalid header %q", r.Name, r.Header)
			}
			if r.CallerKeyEnv != "" || r.ChatIDEnv != "" {
				return fmt.Errorf("route %q: caller_key_env and chat_id_env are only valid with inject: %s", r.Name, InjectTelegramNotify)
			}
		default:
			return fmt.Errorf("route %q: inject must be %s, %s, %s, %s or %s", r.Name, InjectBearer, InjectHeader, InjectTelegramPath, InjectTelegramNotify, InjectImageDigest)
		}

		for _, beta := range r.StripBetas {
			if !betaTokenRE.MatchString(beta) {
				return fmt.Errorf("route %q: invalid strip_betas token %q", r.Name, beta)
			}
			if r.stripBetas == nil {
				r.stripBetas = map[string]bool{}
			}
			r.stripBetas[strings.ToLower(beta)] = true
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
		case r.Inject == InjectImageDigest:
			// Fixed in-code registry allowlist; no upstream URL configured.
		case r.Upstream == "":
			return fmt.Errorf("route %q: upstream is required", r.Name)
		}

		if err := r.resolvePaths(); err != nil {
			return err
		}
		if r.DirectOAuth && (r.Provenance != nil || r.Tailnet || r.Inject == InjectTelegramPath) {
			return fmt.Errorf("route %q: direct_oauth cannot be set on provenance, tailnet or telegram routes", r.Name)
		}

		if r.CAEnv != "" && !envNameRE.MatchString(r.CAEnv) {
			return fmt.Errorf("route %q: ca_env %q is not a valid env name", r.Name, r.CAEnv)
		}
		if len(r.QueryParams) > 0 {
			r.query = map[string]bool{}
			for _, k := range r.QueryParams {
				r.query[k] = true
			}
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

		if r.Inject == InjectImageDigest {
			continue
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
		if r.Inject == InjectTelegramNotify {
			if strings.ContainsAny(secret, "/?#% ") {
				return fmt.Errorf("route %q: %s is not a valid Bot API token", r.Name, r.CredentialEnv)
			}
			callerKey := strings.TrimSpace(getenv(r.CallerKeyEnv))
			chatID := strings.TrimSpace(getenv(r.ChatIDEnv))
			if callerKey == "" || chatID == "" {
				continue // disabled route: answered with 503, never forwarded
			}
			if strings.ContainsAny(callerKey, "\r\n\x00 ") || len(callerKey) < MinNotifyCallerKeyLength {
				return fmt.Errorf("route %q: %s must be at least %d characters without whitespace or control characters", r.Name, r.CallerKeyEnv, MinNotifyCallerKeyLength)
			}
			if !validTelegramChatID(chatID) {
				return fmt.Errorf("route %q: %s is not a valid Telegram chat id", r.Name, r.ChatIDEnv)
			}
			r.callerKey = callerKey
			r.chatID = chatID
		}
		u, err := parseUpstream(upstream)
		if err != nil {
			return fmt.Errorf("route %q: %w", r.Name, err)
		}
		if r.CAEnv != "" {
			if r.rootCAs, err = parseCABundle(getenv(r.CAEnv)); err != nil {
				return fmt.Errorf("route %q: %s %w", r.Name, r.CAEnv, err)
			}
		}
		r.upstreamURL = u
		r.secret = secret
		if r.Inject == InjectTelegramNotify {
			r.needles = redactionNeedles(secret, r.callerKey, r.chatID)
		} else {
			r.needles = redactionNeedles(secret)
		}
	}
	return nil

}

var (
	routePathRE = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)+$`)
	aliasRE     = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	hostnameRE  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)
	resultKeyRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)
)

// resolvePaths validates Paths and Provenance (independent of whether the route has a credential).
func (r *Route) resolvePaths() error {
	r.paths = map[string]bool{}
	for _, p := range r.Paths {
		if !routePathRE.MatchString(p) || strings.Contains(p, "..") {
			return fmt.Errorf("route %q: invalid path %q", r.Name, p)
		}
		r.paths[p] = true
	}
	pv := r.Provenance
	if pv == nil {
		return nil
	}
	if len(r.paths) == 0 {
		return fmt.Errorf("route %q: provenance requires an explicit paths list", r.Name)
	}
	if r.Inject == InjectTelegramPath {
		return fmt.Errorf("route %q: provenance is not supported with inject: %s", r.Name, InjectTelegramPath)
	}
	subset := func(field string, list []string) (map[string]bool, error) {
		if len(list) == 0 {
			return nil, fmt.Errorf("route %q: provenance.%s cannot be empty", r.Name, field)
		}
		out := map[string]bool{}
		for _, p := range list {
			if !r.paths[p] {
				return nil, fmt.Errorf("route %q: provenance.%s path %q is not in paths", r.Name, field, p)
			}
			out[p] = true
		}
		return out, nil
	}
	var err error
	if pv.fetch, err = subset("fetch_paths", pv.FetchPaths); err != nil {
		return err
	}
	if pv.record, err = subset("record_paths", pv.RecordPaths); err != nil {
		return err
	}
	for p := range pv.fetch {
		if pv.record[p] {
			return fmt.Errorf("route %q: path %q cannot be both a fetch and a record path", r.Name, p)
		}
	}
	if len(pv.record) > 0 && len(pv.ResultArrays) == 0 {
		return fmt.Errorf("route %q: provenance.result_arrays must name the search result arrays", r.Name)
	}
	pv.results = map[string]bool{}
	for _, k := range pv.ResultArrays {
		if !resultKeyRE.MatchString(k) {
			return fmt.Errorf("route %q: result array key %q must be a plain JSON key", r.Name, k)
		}
		pv.results[k] = true
	}
	pv.fields = map[string]map[string]bool{}
	for p := range r.paths {
		fields, ok := pv.RequestFields[p]
		if !ok || len(fields) == 0 {
			return fmt.Errorf("route %q: provenance.request_fields must list the allowed fields of %q", r.Name, p)
		}
		pv.fields[p] = map[string]bool{}
		for _, f := range fields {
			pv.fields[p][f] = true
		}
		if pv.fetch[p] && !pv.fields[p]["url"] && !pv.fields[p]["urls"] {
			return fmt.Errorf("route %q: fetch path %q must allow a url or urls field", r.Name, p)
		}
	}
	for p := range pv.RequestFields {
		if !r.paths[p] {
			return fmt.Errorf("route %q: provenance.request_fields path %q is not in paths", r.Name, p)
		}
	}
	pv.trusted = map[string]bool{}
	for _, h := range pv.TrustedHosts {
		if _, err := netip.ParseAddr(h); err == nil || !hostnameRE.MatchString(h) {
			return fmt.Errorf("route %q: trusted host %q must be a lowercase hostname without wildcards", r.Name, h)
		}
		pv.trusted[h] = true
	}
	if pv.MaxURLs <= 0 {
		pv.MaxURLs = 100000
	}
	if pv.TTLHours <= 0 {
		pv.TTLHours = 72
	}
	if pv.MaxRecordMB <= 0 {
		pv.MaxRecordMB = 32
	}
	pv.store = newURLStore(pv.MaxURLs, time.Duration(pv.TTLHours)*time.Hour)
	return nil
}

// parseCABundle decodes a base64 PEM bundle. An empty value keeps the system roots (nil pool).
func parseCABundle(raw string) (*x509.CertPool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	pem, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return nil, errors.New("is not base64")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("holds no PEM certificate")
	}
	return pool, nil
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
