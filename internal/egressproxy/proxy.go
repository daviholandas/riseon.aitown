package egressproxy

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	errBlockedResolvedIP = errors.New("resolved IP address is blocked by SSRF/private-network policy")
	errNoResolvedIPs     = errors.New("DNS resolution returned no IP addresses")
)

type tailnetCtxKey struct{}

// Proxy implements an L7 domain-allowlisted HTTP/CONNECT egress proxy.
type Proxy struct {
	cfg           Config
	sem           chan struct{}
	auditMu       sync.Mutex
	LookupNetIP   func(ctx context.Context, network, host string) ([]netip.Addr, error)
	DialContext   func(ctx context.Context, network, addr string) (net.Conn, error)
	AuditWriter   io.Writer
	httpTransport *http.Transport
}

// New constructs a Proxy from a validated Config.
func New(cfg Config) (*Proxy, error) {
	if err := ValidateConfig(&cfg); err != nil {
		return nil, err
	}
	p := &Proxy{
		cfg:         cfg,
		sem:         make(chan struct{}, cfg.MaxConcurrentTunnels),
		AuditWriter: os.Stdout,
	}
	p.httpTransport = &http.Transport{
		Proxy:               nil,
		DisableKeepAlives:   true,
		ForceAttemptHTTP2:   false,
		IdleConnTimeout:     time.Duration(cfg.IdleTimeoutSeconds) * time.Second,
		TLSHandshakeTimeout: time.Duration(cfg.DialTimeoutSeconds) * time.Second,
		DialContext: func(ctx context.Context, _ string, addr string) (net.Conn, error) {
			host, portStr, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("invalid target address %q: %w", addr, err)
			}
			port, err := strconv.Atoi(portStr)
			if err != nil {
				return nil, fmt.Errorf("invalid port %q: %w", portStr, err)
			}
			allowTailnet, _ := ctx.Value(tailnetCtxKey{}).(bool)
			return p.resolveAndDial(ctx, host, port, allowTailnet)
		},
	}
	return p, nil
}

// ServeHTTP handles health checks, HTTPS CONNECT tunnels, and plain HTTP GET/HEAD requests.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Host == "" && r.URL.Path == "/healthz" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
		return
	}

	if r.Method == http.MethodConnect {
		p.handleConnect(w, r)
		return
	}

	p.handleHTTP(w, r)
}

func (p *Proxy) handleConnect(w http.ResponseWriter, r *http.Request) {
	target := strings.TrimSpace(r.Host)
	if target == "" {
		target = strings.TrimSpace(r.URL.Host)
	}
	host, portStr, err := net.SplitHostPort(target)
	if err != nil {
		p.logAudit("deny", r.Method, target, 0, "invalid_connect_authority")
		http.Error(w, "invalid CONNECT authority", http.StatusForbidden)
		return
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		p.logAudit("deny", r.Method, host, 0, "invalid_port")
		http.Error(w, "invalid destination port", http.StatusForbidden)
		return
	}
	if !p.cfg.AllowConnectPort(port) {
		p.logAudit("deny", r.Method, host, port, "port_not_allowlisted")
		http.Error(w, "destination port not allowlisted", http.StatusForbidden)
		return
	}
	allowed, allowTailnet, reason := p.cfg.MatchHost(host)
	if !allowed {
		p.logAudit("deny", r.Method, host, port, reason)
		http.Error(w, "destination domain not allowlisted", http.StatusForbidden)
		return
	}

	select {
	case p.sem <- struct{}{}:
		defer func() { <-p.sem }()
	default:
		p.logAudit("deny", r.Method, host, port, "concurrency_limit")
		http.Error(w, "proxy concurrency limit reached", http.StatusTooManyRequests)
		return
	}

	upstream, err := p.resolveAndDial(r.Context(), host, port, allowTailnet)
	if err != nil {
		if errors.Is(err, errBlockedResolvedIP) {
			p.logAudit("deny", r.Method, host, port, "blocked_resolved_ip")
			http.Error(w, "resolved IP blocked by policy", http.StatusForbidden)
			return
		}
		p.logAudit("deny", r.Method, host, port, "upstream_dial_failed")
		http.Error(w, "upstream dial failed", http.StatusBadGateway)
		return
	}
	defer func() { _ = upstream.Close() }()

	hj, ok := w.(http.Hijacker)
	if !ok {
		p.logAudit("deny", r.Method, host, port, "hijack_unsupported")
		http.Error(w, "tunnel hijack unsupported", http.StatusInternalServerError)
		return
	}
	clientConn, buf, err := hj.Hijack()
	if err != nil {
		p.logAudit("deny", r.Method, host, port, "hijack_failed")
		return
	}
	defer func() { _ = clientConn.Close() }()

	if _, err := io.WriteString(clientConn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		p.logAudit("deny", r.Method, host, port, "handshake_write_failed")
		return
	}
	p.logAudit("allow", r.Method, host, port, reason)

	idleTimeout := time.Duration(p.cfg.IdleTimeoutSeconds) * time.Second
	wrappedClient := &idleTimeoutConn{Conn: clientConn, timeout: idleTimeout}
	wrappedUpstream := &idleTimeoutConn{Conn: upstream, timeout: idleTimeout}

	if err := flushBufferedReader(buf, wrappedUpstream); err != nil {
		return
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(wrappedUpstream, wrappedClient)
		_ = clientConn.Close()
		_ = upstream.Close()
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(wrappedClient, wrappedUpstream)
		_ = upstream.Close()
		_ = clientConn.Close()
	}()
	wg.Wait()
}

func flushBufferedReader(buf *bufio.ReadWriter, dst net.Conn) error {
	if buf == nil || buf.Reader == nil || buf.Reader.Buffered() == 0 {
		return nil
	}
	n := buf.Reader.Buffered()
	pending := make([]byte, n)
	if _, err := io.ReadFull(buf.Reader, pending); err != nil {
		return err
	}
	_, err := dst.Write(pending)
	return err
}

func (p *Proxy) handleHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		p.logAudit("deny", r.Method, r.Host, 0, "method_not_allowed")
		http.Error(w, "only GET and HEAD allowed for plain HTTP proxy requests", http.StatusForbidden)
		return
	}
	if !strings.EqualFold(r.URL.Scheme, "http") || strings.TrimSpace(r.URL.Host) == "" {
		p.logAudit("deny", r.Method, r.Host, 0, "invalid_proxy_url")
		http.Error(w, "absolute http:// URL required", http.StatusForbidden)
		return
	}

	host, port, err := parseHostPort(r.URL.Host, 80)
	if err != nil {
		p.logAudit("deny", r.Method, r.URL.Host, 0, "invalid_http_host")
		http.Error(w, "invalid target host", http.StatusForbidden)
		return
	}
	if !p.cfg.AllowHTTPPort(port) {
		p.logAudit("deny", r.Method, host, port, "port_not_allowlisted")
		http.Error(w, "destination port not allowlisted", http.StatusForbidden)
		return
	}
	allowed, allowTailnet, reason := p.cfg.MatchHost(host)
	if !allowed {
		p.logAudit("deny", r.Method, host, port, reason)
		http.Error(w, "destination domain not allowlisted", http.StatusForbidden)
		return
	}

	// Plain HTTP shares the CONNECT budget: otherwise downloads can bypass it.
	select {
	case p.sem <- struct{}{}:
		defer func() { <-p.sem }()
	default:
		p.logAudit("deny", r.Method, host, port, "concurrency_limit")
		http.Error(w, "proxy concurrency limit reached", http.StatusTooManyRequests)
		return
	}

	outCtx := context.WithValue(r.Context(), tailnetCtxKey{}, allowTailnet)
	outReq := r.Clone(outCtx)
	outReq.RequestURI = ""
	stripHopByHopHeaders(outReq.Header)

	resp, err := p.httpTransport.RoundTrip(outReq)
	if err != nil {
		if errors.Is(err, errBlockedResolvedIP) {
			p.logAudit("deny", r.Method, host, port, "blocked_resolved_ip")
			http.Error(w, "resolved IP blocked by policy", http.StatusForbidden)
			return
		}
		p.logAudit("deny", r.Method, host, port, "upstream_http_failed")
		http.Error(w, "upstream request failed", http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }()

	p.logAudit("allow", r.Method, host, port, reason)
	stripHopByHopHeaders(resp.Header)
	copyHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (p *Proxy) resolveAndDial(ctx context.Context, host string, port int, allowTailnet bool) (net.Conn, error) {
	lookupFn := p.LookupNetIP
	if lookupFn == nil {
		lookupFn = net.DefaultResolver.LookupNetIP
	}
	dialFn := p.DialContext
	if dialFn == nil {
		dialer := &net.Dialer{Timeout: time.Duration(p.cfg.DialTimeoutSeconds) * time.Second}
		dialFn = dialer.DialContext
	}

	dialTimeout := time.Duration(p.cfg.DialTimeoutSeconds) * time.Second
	opCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()

	addrs, err := lookupFn(opCtx, "ip", host)
	if err != nil {
		return nil, fmt.Errorf("lookup %s: %w", host, err)
	}
	if len(addrs) == 0 {
		return nil, errNoResolvedIPs
	}

	validated := make([]netip.Addr, 0, len(addrs))
	for _, a := range addrs {
		unmapped := a.Unmap()
		if IsBlockedIP(unmapped, allowTailnet) {
			return nil, fmt.Errorf("%w: %s resolved to %s", errBlockedResolvedIP, host, unmapped)
		}
		validated = append(validated, unmapped)
	}

	var lastErr error
	for _, ip := range validated {
		targetAddr := net.JoinHostPort(ip.String(), strconv.Itoa(port))
		conn, dialErr := dialFn(opCtx, "tcp", targetAddr)
		if dialErr == nil {
			if err := limitTCPBuffers(conn); err != nil {
				_ = conn.Close()
				return nil, fmt.Errorf("limit upstream socket buffers: %w", err)
			}
			return conn, nil
		}
		lastErr = dialErr
	}
	if lastErr == nil {
		lastErr = errors.New("no reachable IP addresses")
	}
	return nil, lastErr
}

func parseHostPort(hostPort string, defaultPort int) (string, int, error) {
	if strings.Contains(hostPort, ":") {
		if !strings.HasPrefix(hostPort, "[") || strings.Contains(hostPort, "]:") {
			h, pStr, err := net.SplitHostPort(hostPort)
			if err != nil {
				return "", 0, err
			}
			p, err := strconv.Atoi(pStr)
			if err != nil || p <= 0 || p > 65535 {
				return "", 0, fmt.Errorf("invalid port %q", pStr)
			}
			return h, p, nil
		}
	}
	h := strings.TrimPrefix(hostPort, "[")
	h = strings.TrimSuffix(h, "]")
	if h == "" {
		return "", 0, errors.New("empty host")
	}
	return h, defaultPort, nil
}

func stripHopByHopHeaders(h http.Header) {
	for _, k := range []string{
		"Connection",
		"Proxy-Connection",
		"Keep-Alive",
		"Proxy-Authenticate",
		"Proxy-Authorization",
		"Te",
		"Trailers",
		"Transfer-Encoding",
		"Upgrade",
	} {
		h.Del(k)
	}
}

func copyHeaders(dst, src http.Header) {
	for k, vals := range src {
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

func (p *Proxy) logAudit(action, method, host string, port int, reason string) {
	w := p.AuditWriter
	if w == nil {
		return
	}
	entry := map[string]any{
		"ts":     time.Now().UTC().Format(time.RFC3339),
		"action": action,
		"method": method,
		"host":   host,
		"port":   port,
		"reason": reason,
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return
	}
	p.auditMu.Lock()
	defer p.auditMu.Unlock()
	_, _ = w.Write(append(raw, '\n'))
}

type idleTimeoutConn struct {
	net.Conn
	timeout time.Duration
}

func (c *idleTimeoutConn) Read(b []byte) (int, error) {
	if c.timeout > 0 {
		_ = c.Conn.SetReadDeadline(time.Now().Add(c.timeout))
	}
	return c.Conn.Read(b)
}

func (c *idleTimeoutConn) Write(b []byte) (int, error) {
	if c.timeout > 0 {
		_ = c.Conn.SetWriteDeadline(time.Now().Add(c.timeout))
	}
	return c.Conn.Write(b)
}
