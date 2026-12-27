package credgateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/egressproxy"
)

// Redacted replaces any echo of a credential in upstream responses and in logs.
const Redacted = "[REDACTED]"

// filterBetas drops the listed (lower-cased) feature tokens from a comma-separated `anthropic-beta` value.
func filterBetas(value string, drop map[string]bool) string {
	kept := make([]string, 0, 4)
	for _, token := range strings.Split(value, ",") {
		token = strings.TrimSpace(token)
		if token == "" || drop[strings.ToLower(token)] {
			continue
		}
		kept = append(kept, token)
	}
	return strings.Join(kept, ",")
}

// Inbound headers that may carry a caller-side credential, identity or routing hint. They are always dropped:
// the gateway is the only party that authenticates upstream, with the route's own credential.
var strippedRequestHeaders = []string{
	"Authorization", "Proxy-Authorization", "X-Api-Key", "X-Goog-Api-Key", "Api-Key", "Cookie",
	"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip",
}

// Query parameters that may carry a credential (Gemini `?key=`, OAuth-style `?access_token=`); always dropped.
var strippedQueryParams = []string{"key", "api_key", "apikey", "access_token", "token"}

var telegramPathRE = regexp.MustCompile(`^/(file/)?bot[^/]+/(.+)$`)

type routeCtxKey struct{}

// Gateway is the credential-injecting reverse proxy.
type Gateway struct {
	routes  map[string]*Route
	byHost  map[string]*Route
	maxBody int64
	sem     chan struct{}
	proxy   *httputil.ReverseProxy

	// LookupNetIP and DialContext are overridable for tests.
	LookupNetIP func(ctx context.Context, network, host string) ([]netip.Addr, error)
	DialContext func(ctx context.Context, network, addr string) (net.Conn, error)
	// Audit receives one JSON line per request (never headers, bodies or credentials).
	Audit   io.Writer
	auditMu sync.Mutex
	dialTO  time.Duration
}

// New builds a Gateway from a resolved Config. tlsConfig may be nil (system roots, TLS >= 1.2).
func New(cfg *Config, tlsConfig *tls.Config) (*Gateway, error) {
	if cfg == nil {
		return nil, errors.New("config cannot be nil")
	}
	g := &Gateway{
		routes:  map[string]*Route{},
		byHost:  map[string]*Route{},
		maxBody: int64(cfg.MaxRequestBodyMB) << 20,
		sem:     make(chan struct{}, cfg.MaxConcurrent),
		Audit:   os.Stdout,
		dialTO:  time.Duration(cfg.DialTimeoutSeconds) * time.Second,
	}
	for i := range cfg.Routes {
		r := &cfg.Routes[i]
		g.routes[r.Name] = r
		for _, h := range r.Hosts {
			g.byHost[h] = r
		}
	}
	if tlsConfig == nil {
		tlsConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	transport := &http.Transport{
		Proxy:                 nil, // never chained through an ambient proxy
		DialContext:           g.dialUpstream,
		TLSClientConfig:       tlsConfig,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   g.dialTO,
		ResponseHeaderTimeout: time.Duration(cfg.ResponseHeaderTimeoutSeconds) * time.Second,
		DisableCompression:    true, // responses stay plain so credential echoes can be redacted
	}
	// Routes with their own CA get a dedicated transport so their trust never widens (or leaks into) other routes.
	byRoute := map[string]*http.Transport{}
	for name, r := range g.routes {
		if r.rootCAs != nil {
			t := transport.Clone()
			t.TLSClientConfig = tlsConfig.Clone()
			t.TLSClientConfig.RootCAs = r.rootCAs
			byRoute[name] = t
		}
	}
	// The GitHub App client shares the SSRF-checked resolver but never a route's Tailnet allowance or custom CA.
	for i := range cfg.Routes {
		r := &cfg.Routes[i]
		if m := r.Migration; m != nil && m.app != nil {
			t := transport.Clone()
			t.DialContext = g.dialPublic
			t.TLSClientConfig = tlsConfig.Clone()
			t.ResponseHeaderTimeout = githubRequestTimeout
			m.app.attach(&http.Client{
				Transport:     t,
				Timeout:       githubRequestTimeout,
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			})
			// The snapshot importer writes to the route's own Forgejo upstream with the route's own credential:
			// it may reach the Tailnet (like the route) and nothing else private.
			fj := transport.Clone()
			tailnet := r.Tailnet
			fj.DialContext = func(ctx context.Context, _, addr string) (net.Conn, error) {
				return g.dialChecked(ctx, addr, tailnet)
			}
			fj.TLSClientConfig = tlsConfig.Clone()
			fj.ResponseHeaderTimeout = forgejoRequestTimeout
			m.attachForgejo(&http.Client{
				Transport:     fj,
				Timeout:       forgejoRequestTimeout,
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			}, r.upstreamURL, r.secret)
		}
	}
	// The activation client may reach the Tailnet (like its route) and nothing else private, and never follows redirects.
	for i := range cfg.Routes {
		r := &cfg.Routes[i]
		wa := r.WoodpeckerActivate
		if wa == nil || !r.Enabled() {
			continue
		}
		t := transport.Clone()
		tailnet := r.Tailnet
		t.DialContext = func(ctx context.Context, _, addr string) (net.Conn, error) {
			return g.dialChecked(ctx, addr, tailnet)
		}
		t.TLSClientConfig = tlsConfig.Clone()
		t.ResponseHeaderTimeout = woodpeckerAPITimeout
		wa.client = &http.Client{
			Transport:     t,
			Timeout:       woodpeckerAPITimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
		wa.upstream = r.upstreamURL
	}
	g.proxy = &httputil.ReverseProxy{
		Rewrite:        g.rewrite,
		Transport:      &routeTransport{fallback: transport, byRoute: byRoute},
		FlushInterval:  -1, // stream SSE / chunked LLM responses immediately
		ModifyResponse: g.modifyResponse,
		ErrorHandler:   g.errorHandler,
	}
	return g, nil
}

type routeTransport struct {
	fallback *http.Transport
	byRoute  map[string]*http.Transport
}

func (t *routeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if rr, _ := r.Context().Value(routeCtxKey{}).(*routedRequest); rr != nil {
		if own, ok := t.byRoute[rr.route.Name]; ok {
			return own.RoundTrip(r)
		}
	}
	return t.fallback.RoundTrip(r)
}

// EnabledRoutes lists the routes that have a credential (names only).
func (g *Gateway) EnabledRoutes() []string {
	var out []string
	for name, r := range g.routes {
		if r.Enabled() {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if r.Method == http.MethodGet && r.URL.Path == "/healthz" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "routes": g.EnabledRoutes()})
		return
	}
	// Reverse proxy only: no CONNECT tunnels, no absolute-form (forward proxy) requests, no protocol upgrades.
	if r.Method == http.MethodConnect || r.URL.IsAbs() || r.URL.Host != "" || r.Header.Get("Upgrade") != "" {
		g.reject(w, r, start, "", http.StatusBadRequest, "unsupported request form")
		return
	}
	name, rest := g.routeFor(r)
	route, ok := g.routes[name]
	if !ok {
		g.reject(w, r, start, "", http.StatusNotFound, "unknown route")
		return
	}
	if !route.Enabled() {
		if route.Migration != nil && (rest == IntegrationPath || rest == RefreshPath) {
			// An unconfigured integration is a status, not an outage: the UI shows it instead of an error.
			g.serveIntegration(w, r, start, route, rest)
			return
		}
		g.reject(w, r, start, name, http.StatusServiceUnavailable, route.disabledMessage())
		return
	}
	if route.WoodpeckerActivate != nil { // answered here, never proxied
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			g.reject(w, r, start, name, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if rest != WoodpeckerActivatePath {
			g.reject(w, r, start, name, http.StatusNotFound, "path not allowed")
			return
		}
		g.serveWoodpeckerActivate(w, r, start, route)
		return
	}
	if !route.methods[r.Method] {
		g.reject(w, r, start, name, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	upstreamPath, err := route.upstreamPath(rest)
	if err != nil {
		g.reject(w, r, start, name, http.StatusNotFound, err.Error())
		return
	}
	if len(route.paths) > 0 && !route.paths[rest] {
		g.reject(w, r, start, name, http.StatusNotFound, "path not allowed")
		return
	}
	if route.Migration != nil {
		switch rest {
		case IntegrationPath, RefreshPath:
			g.serveIntegration(w, r, start, route, rest) // answered here, never proxied
			return
		case SnapshotPath:
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", http.MethodPost)
				g.reject(w, r, start, name, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
			g.serveSnapshot(w, r, start, route, rest) // answered here, never proxied
			return
		case SourceRefsPath:
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", http.MethodPost)
				g.reject(w, r, start, name, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
			g.serveSourceRefs(w, r, start, route, rest) // answered here, never proxied
			return
		default: // MigrationPath is the only other path; each path has exactly one method
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", http.MethodPost)
				g.reject(w, r, start, name, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
		}
	}
	select {
	case g.sem <- struct{}{}:
		defer func() { <-g.sem }()
	default:
		g.reject(w, r, start, name, http.StatusServiceUnavailable, "too many concurrent requests")
		return
	}
	if r.ContentLength > g.maxBody {
		g.reject(w, r, start, name, http.StatusRequestEntityTooLarge, "request body too large")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, g.maxBody)

	rr := &routedRequest{route: route, path: upstreamPath, rest: rest}
	if route.Migration != nil {
		if !g.checkMigrationRequest(w, r, start, rr) {
			return
		}
	} else if pv := route.Provenance; pv != nil {
		if !g.checkProvenanceRequest(w, r, start, rr, pv) {
			return
		}
	}
	rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	ctx := context.WithValue(r.Context(), routeCtxKey{}, rr)
	g.proxy.ServeHTTP(rec, r.WithContext(ctx))
	detail := rec.errText
	if rr.note != "" {
		detail = strings.TrimSpace(rr.note + " " + detail)
	}
	g.audit(name, r.Method, route.logPath(rest), rec.status, start, detail)
}

type routedRequest struct {
	route *Route
	path  string
	rest  string
	note  string // audit detail: hosts read, results recorded (never full URLs or bodies)
	// dynamic holds the redaction needles of per-request secrets (the minted GitHub installation token), applied
	// on top of the route's static needles to everything echoed back or logged for this request.
	dynamic [][]byte
}

func (rr *routedRequest) redact(s string) string {
	s = rr.route.redact(s)
	for _, n := range rr.dynamic {
		s = strings.ReplaceAll(s, string(n), Redacted)
	}
	return s
}

func (rr *routedRequest) redactBody(body io.ReadCloser) io.ReadCloser {
	body = rr.route.redactBody(body)
	for _, n := range rr.dynamic {
		body = newRedactingBody(body, n, []byte(Redacted))
	}
	return body
}

// checkProvenanceRequest buffers and validates the JSON body of a request on a provenance route: only the
// allowed top-level fields, and for fetch paths only approved URLs. It writes the rejection itself.
func (g *Gateway) checkProvenanceRequest(w http.ResponseWriter, r *http.Request, start time.Time, rr *routedRequest, pv *Provenance) bool {
	name := rr.route.Name
	if r.URL.RawQuery != "" {
		g.reject(w, r, start, name, http.StatusBadRequest, "query parameters are not allowed on this route")
		return false
	}
	if ce := r.Header.Get("Content-Encoding"); ce != "" && !strings.EqualFold(ce, "identity") {
		g.reject(w, r, start, name, http.StatusBadRequest, "encoded request bodies are not allowed on this route")
		return false
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			g.reject(w, r, start, name, http.StatusRequestEntityTooLarge, "request body too large")
		} else {
			g.reject(w, r, start, name, http.StatusBadRequest, "unreadable request body")
		}
		return false
	}
	hosts, err := pv.checkRequest(rr.rest, body)
	if errors.Is(err, errProvenance) {
		msg := "aitown credential gateway: " + strings.TrimPrefix(err.Error(), errProvenance.Error()+": ") +
			" is not approved for reading. Read pages returned by web_search, or pages without a query string on " +
			"trusted documentation hosts (ADR-0011)."
		writeJSON(w, http.StatusForbidden, map[string]any{"success": false, "error": msg})
		g.audit(name, r.Method, rr.route.logPath(rr.rest), http.StatusForbidden, start, "provenance denied: "+err.Error())
		return false
	}
	if err != nil {
		g.reject(w, r, start, name, http.StatusBadRequest, err.Error())
		return false
	}
	if len(hosts) > 0 {
		rr.note = "read " + strings.Join(hosts, ",")
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	return true
}

// disabledMessage is the 503 reason of a route without credential; it names variables, never values.
func (r *Route) disabledMessage() string {
	if r.Migration != nil {
		return "credential not configured: the migration route needs " + strings.Join(r.secretEnvNames(), ", ")
	}
	return "credential not configured"
}

// routeFor selects the route: by Host alias (whole path), else by the first path segment.
func (g *Gateway) routeFor(r *http.Request) (name, rest string) {
	host := strings.ToLower(r.Host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if route, ok := g.byHost[host]; ok {
		rest = r.URL.Path
		if !strings.HasPrefix(rest, "/") {
			rest = "/" + rest
		}
		return route.Name, rest
	}
	return splitRoute(r.URL.Path)
}

func splitRoute(p string) (name, rest string) {
	p = strings.TrimPrefix(p, "/")
	name, rest, _ = strings.Cut(p, "/")
	return name, "/" + rest
}

// upstreamPath maps the path after `/<route>` to the upstream path, injecting the Telegram token.
func (r *Route) upstreamPath(rest string) (string, error) {
	if strings.Contains(rest, "..") {
		return "", errors.New("path traversal rejected")
	}
	if r.Inject == InjectTelegramPath {
		m := telegramPathRE.FindStringSubmatch(rest)
		if m == nil {
			return "", errors.New("not a Bot API path")
		}
		return r.upstreamURL.Path + "/" + m[1] + "bot" + r.secret + "/" + m[2], nil
	}
	return r.upstreamURL.Path + rest, nil
}

// logPath never contains the Telegram placeholder/token segment.
func (r *Route) logPath(rest string) string {
	if r.Inject == InjectTelegramPath {
		if m := telegramPathRE.FindStringSubmatch(rest); m != nil {
			return "/" + m[1] + "bot***/" + m[2]
		}
	}
	return rest
}

func (g *Gateway) rewrite(pr *httputil.ProxyRequest) {
	rr, _ := pr.In.Context().Value(routeCtxKey{}).(*routedRequest)
	route := rr.route
	q := pr.In.URL.Query()
	for _, k := range strippedQueryParams {
		q.Del(k)
	}
	if route.query != nil {
		for k := range q {
			if !route.query[k] {
				q.Del(k)
			}
		}
	}
	pr.Out.URL = &url.URL{
		Scheme:   route.upstreamURL.Scheme,
		Host:     route.upstreamURL.Host,
		Path:     rr.path,
		RawQuery: q.Encode(),
	}
	pr.Out.Host = route.upstreamURL.Host
	for _, h := range strippedRequestHeaders {
		pr.Out.Header.Del(h)
	}
	if len(route.stripBetas) > 0 && pr.Out.Header.Get("Anthropic-Beta") != "" {
		if kept := filterBetas(pr.Out.Header.Get("Anthropic-Beta"), route.stripBetas); kept == "" {
			pr.Out.Header.Del("Anthropic-Beta")
		} else {
			pr.Out.Header.Set("Anthropic-Beta", kept)
		}
	}
	if route.Migration != nil {
		// Nothing the caller sent is forwarded: Forgejo honours headers such as Sudo or reverse-proxy auth.
		pr.Out.Header = http.Header{
			"Content-Type": {"application/json"},
			"Accept":       {"application/json"},
			"User-Agent":   {"aitown-credential-gateway"},
		}
		pr.Out.URL.RawQuery = ""
	}
	pr.Out.Header.Set("Accept-Encoding", "identity")
	switch route.Inject {
	case InjectToken:
		pr.Out.Header.Set("Authorization", "token "+route.secret)
	case InjectBearer:
		pr.Out.Header.Set("Authorization", "Bearer "+route.secret)
	case InjectHeader:
		pr.Out.Header.Set(route.Header, route.secret)
	}
}

func (g *Gateway) modifyResponse(resp *http.Response) error {
	rr, _ := resp.Request.Context().Value(routeCtxKey{}).(*routedRequest)
	if rr == nil {
		return errors.New("response without route context")
	}
	if rr.route.Migration != nil && resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return errors.New("upstream redirect refused")
	}
	for k, vals := range resp.Header {
		for i, v := range vals {
			resp.Header[k][i] = rr.redact(v)
		}
	}
	resp.Header.Del("Set-Cookie")
	if pv := rr.route.Provenance; pv != nil && pv.record[rr.rest] && resp.StatusCode == http.StatusOK {
		if err := recordFromResponse(resp, pv, rr); err != nil {
			return err
		}
	}
	resp.Body = rr.redactBody(resp.Body)
	// Redaction may change the length; let the server re-frame the body.
	resp.Header.Del("Content-Length")
	resp.ContentLength = -1
	return nil
}

// recordFromResponse buffers a search response (up to MaxRecordMB) and approves its result URLs. A larger
// response is passed through unchanged and approves nothing.
func recordFromResponse(resp *http.Response, pv *Provenance, rr *routedRequest) error {
	limit := int64(pv.MaxRecordMB) << 20
	buf, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return fmt.Errorf("read search response: %w", err)
	}
	if int64(len(buf)) > limit {
		resp.Body = &joinedBody{Reader: io.MultiReader(bytes.NewReader(buf), resp.Body), closer: resp.Body}
		rr.note = "search response too large to record"
		return nil
	}
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(buf))
	rr.note = fmt.Sprintf("recorded %d result urls", pv.recordResults(buf))
	return nil
}

type joinedBody struct {
	io.Reader
	closer io.Closer
}

func (j *joinedBody) Close() error { return j.closer.Close() }

func (g *Gateway) errorHandler(w http.ResponseWriter, r *http.Request, err error) {
	status := http.StatusBadGateway
	msg := "upstream unavailable"
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		status, msg = http.StatusRequestEntityTooLarge, "request body too large"
	}
	if rec, ok := w.(*statusRecorder); ok {
		text := err.Error()
		if rr, _ := r.Context().Value(routeCtxKey{}).(*routedRequest); rr != nil {
			text = rr.redact(text)
		}
		rec.errText = text
	}
	writeJSON(w, status, map[string]string{"error": msg})
}

// dialUpstream resolves the upstream host itself and refuses private, loopback, link-local and metadata
// addresses (and the Tailnet range unless the route allows it), so DNS rebinding cannot reach the Hub.
func (g *Gateway) dialUpstream(ctx context.Context, _, addr string) (net.Conn, error) {
	allowTailnet := false
	if rr, _ := ctx.Value(routeCtxKey{}).(*routedRequest); rr != nil {
		allowTailnet = rr.route.Tailnet
	}
	return g.dialChecked(ctx, addr, allowTailnet)
}

// dialPublic is the dialer of the GitHub API client: public addresses only, whatever the route being served
// allows (a Tailnet route never widens what the App key and the installation tokens can reach).
func (g *Gateway) dialPublic(ctx context.Context, _, addr string) (net.Conn, error) {
	return g.dialChecked(ctx, addr, false)
}

func (g *Gateway) dialChecked(ctx context.Context, addr string, allowTailnet bool) (net.Conn, error) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		return nil, fmt.Errorf("invalid port %q", portStr)
	}
	lookup := g.LookupNetIP
	if lookup == nil {
		lookup = net.DefaultResolver.LookupNetIP
	}
	dial := g.DialContext
	if dial == nil {
		d := &net.Dialer{Timeout: g.dialTO}
		dial = d.DialContext
	}
	opCtx, cancel := context.WithTimeout(ctx, g.dialTO)
	defer cancel()
	addrs, err := lookup(opCtx, "ip", host)
	if err != nil {
		return nil, fmt.Errorf("lookup %s: %w", host, err)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("lookup %s: no addresses", host)
	}
	for _, a := range addrs {
		if egressproxy.IsBlockedIP(a.Unmap(), allowTailnet) {
			return nil, fmt.Errorf("upstream %s resolved to blocked address %s", host, a.Unmap())
		}
	}
	var lastErr error
	for _, a := range addrs {
		conn, err := dial(ctx, "tcp", net.JoinHostPort(a.Unmap().String(), strconv.Itoa(port)))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func (g *Gateway) reject(w http.ResponseWriter, r *http.Request, start time.Time, route string, status int, reason string) {
	writeJSON(w, status, map[string]string{"error": reason})
	path := "-"
	if rt, ok := g.routes[route]; ok {
		_, rest := g.routeFor(r)
		path = rt.logPath(rest)
	}
	g.audit(route, r.Method, path, status, start, reason)
}

func (g *Gateway) audit(route, method, path string, status int, start time.Time, detail string) {
	if g.Audit == nil {
		return
	}
	line, _ := json.Marshal(map[string]any{
		"ts":          time.Now().UTC().Format(time.RFC3339Nano),
		"component":   "credential-gateway",
		"route":       route,
		"method":      method,
		"path":        path,
		"status":      status,
		"duration_ms": time.Since(start).Milliseconds(),
		"detail":      detail,
	})
	g.auditMu.Lock()
	defer g.auditMu.Unlock()
	_, _ = g.Audit.Write(append(line, '\n'))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type statusRecorder struct {
	http.ResponseWriter
	status  int
	wrote   bool
	errText string
}

func (s *statusRecorder) WriteHeader(code int) {
	if !s.wrote {
		s.status, s.wrote = code, true
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if !s.wrote {
		s.wrote = true
	}
	return s.ResponseWriter.Write(b)
}

// Flush keeps streaming (SSE) responses flowing through the recorder.
func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// redactingBody replaces every occurrence of secret in a streamed body. It holds back only the shortest tail
// that could still be the start of the secret, so ordinary streaming chunks are passed through immediately.
type redactingBody struct {
	src     io.ReadCloser
	secret  []byte
	repl    []byte
	buf     []byte
	pending []byte
	carry   []byte
	err     error
}

func newRedactingBody(src io.ReadCloser, secret, repl []byte) io.ReadCloser {
	return &redactingBody{src: src, secret: secret, repl: repl, buf: make([]byte, 32<<10)}
}

func (r *redactingBody) Read(p []byte) (int, error) {
	for len(r.pending) == 0 {
		if r.err != nil {
			if len(r.carry) > 0 {
				r.pending, r.carry = r.carry, nil
				break
			}
			return 0, r.err
		}
		n, err := r.src.Read(r.buf)
		if n > 0 {
			data := make([]byte, 0, len(r.carry)+n)
			data = append(append(data, r.carry...), r.buf[:n]...)
			data = bytes.ReplaceAll(data, r.secret, r.repl)
			k := heldSuffix(data, r.secret)
			r.pending = data[:len(data)-k]
			r.carry = append([]byte(nil), data[len(data)-k:]...)
		}
		if err != nil {
			r.err = err
		}
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	return n, nil
}

func (r *redactingBody) Close() error { return r.src.Close() }

// heldSuffix is the length of the longest proper prefix of secret that data ends with.
func heldSuffix(data, secret []byte) int {
	max := len(secret) - 1
	if max > len(data) {
		max = len(data)
	}
	for k := max; k > 0; k-- {
		if bytes.Equal(data[len(data)-k:], secret[:k]) {
			return k
		}
	}
	return 0
}
