package egressproxy

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func baseTestConfig() Config {
	cfg := Config{
		AllowedPorts: PortPolicy{
			Connect: []int{443},
			HTTP:    []int{80},
		},
		MaxConcurrentTunnels: 4,
		DialTimeoutSeconds:   2,
		IdleTimeoutSeconds:   5,
		AllowedDomains: []string{
			"proxy.golang.org",
			"registry.npmjs.org",
			"github.com",
		},
		AllowedTailnetHosts: []string{
			"forge.internal.example.com",
		},
	}
	if err := ValidateConfig(&cfg); err != nil {
		panic(err)
	}
	return cfg
}

func TestConfigValidationRejectsWildcardsAndRawIPs(t *testing.T) {
	badConfigs := []struct {
		name string
		cfg  Config
	}{
		{"empty domains", Config{}},
		{"catchall star", Config{AllowedDomains: []string{"*"}}},
		{"catchall star-dot", Config{AllowedDomains: []string{"*."}}},
		{"single-label wildcard", Config{AllowedDomains: []string{"*.com"}}},
		{"mid wildcard", Config{AllowedDomains: []string{"foo.*.org"}}},
		{"raw IP", Config{AllowedDomains: []string{"1.1.1.1"}}},
		{"wildcard in tailnet host", Config{AllowedDomains: []string{"pypi.org"}, AllowedTailnetHosts: []string{"*.internal.example.com"}}},
		{"bad port", Config{AllowedDomains: []string{"pypi.org"}, AllowedPorts: PortPolicy{Connect: []int{70000}}}},
	}
	for _, tc := range badConfigs {
		t.Run(tc.name, func(t *testing.T) {
			cfg := tc.cfg
			if err := ValidateConfig(&cfg); err == nil {
				t.Fatalf("expected validation error for %s, got nil", tc.name)
			}
		})
	}
}

func TestIsBlockedIPMatrix(t *testing.T) {
	cases := []struct {
		ip           string
		allowTailnet bool
		blocked      bool
	}{
		{"127.0.0.1", false, true},
		{"::1", false, true},
		{"10.0.0.5", false, true},
		{"172.16.0.12", false, true},
		{"192.168.1.50", false, true},
		{"169.254.169.254", false, true},
		{"fe80::1", false, true},
		{"fc00::1", false, true},
		{"0.0.0.0", false, true},
		{"255.255.255.255", false, true},
		{"100.64.0.10", false, true},
		{"100.64.0.10", true, false},
		{"93.184.216.34", false, false},
		{"2606:4700:4700::1111", false, false},
	}
	for _, tc := range cases {
		addr := netip.MustParseAddr(tc.ip)
		got := IsBlockedIP(addr, tc.allowTailnet)
		if got != tc.blocked {
			t.Errorf("IsBlockedIP(%s, allowTailnet=%v) = %v, want %v", tc.ip, tc.allowTailnet, got, tc.blocked)
		}
	}
}

func startLocalEchoServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen echo: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				_, _ = io.Copy(c, c)
			}(conn)
		}
	}()
	return ln.Addr().String()
}

func TestConnectAllowsPackageRegistryAndBlocksUnauthorized(t *testing.T) {
	echoAddr := startLocalEchoServer(t)
	var auditBuf bytes.Buffer
	px, err := New(baseTestConfig())
	if err != nil {
		t.Fatal(err)
	}
	px.AuditWriter = &auditBuf
	px.LookupNetIP = func(_ context.Context, _, host string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	px.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, echoAddr)
	}

	ts := httptest.NewServer(px)
	defer ts.Close()
	proxyAddr := strings.TrimPrefix(ts.URL, "http://")

	// Allowed CONNECT to allowlisted package registry on port 443
	conn, err := net.Dial("tcp", proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = io.WriteString(conn, "CONNECT proxy.golang.org:443 HTTP/1.1\r\nHost: proxy.golang.org:443\r\n\r\n")
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatalf("read CONNECT response: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on CONNECT proxy.golang.org:443, got %d", resp.StatusCode)
	}
	_, _ = io.WriteString(conn, "ping-pkg\n")
	line, err := br.ReadString('\n')
	if err != nil || line != "ping-pkg\n" {
		t.Fatalf("expected echoed payload, got %q (err=%v)", line, err)
	}

	// Blocked requests: unapproved domain, unapproved port, raw IP
	blockedTargets := []string{
		"evil.example.com:443",
		"github.com:22",
		"1.1.1.1:443",
	}
	for _, target := range blockedTargets {
		c2, dErr := net.Dial("tcp", proxyAddr)
		if dErr != nil {
			t.Fatal(dErr)
		}
		_, _ = io.WriteString(c2, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n")
		r2, rErr := http.ReadResponse(bufio.NewReader(c2), &http.Request{Method: http.MethodConnect})
		_ = c2.Close()
		if rErr != nil {
			t.Fatalf("read blocked response for %s: %v", target, rErr)
		}
		if r2.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 for %s, got %d", target, r2.StatusCode)
		}
	}
}

func TestConnectBlocksDNSRebindingSSRF(t *testing.T) {
	var dialed atomic.Int32
	rebindingIPs := []string{
		"169.254.169.254",
		"127.0.0.1",
		"10.0.0.5",
		"100.64.0.10", // Tailnet CGNAT must stay blocked for public allowlisted domains
	}
	for _, badIP := range rebindingIPs {
		t.Run(badIP, func(t *testing.T) {
			px, err := New(baseTestConfig())
			if err != nil {
				t.Fatal(err)
			}
			px.AuditWriter = io.Discard
			px.LookupNetIP = func(_ context.Context, _, _ string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr(badIP)}, nil
			}
			px.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
				dialed.Add(1)
				return nil, net.ErrClosed
			}
			ts := httptest.NewServer(px)
			defer ts.Close()

			c, err := net.Dial("tcp", strings.TrimPrefix(ts.URL, "http://"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = c.Close() }()
			_, _ = io.WriteString(c, "CONNECT proxy.golang.org:443 HTTP/1.1\r\nHost: proxy.golang.org:443\r\n\r\n")
			resp, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: http.MethodConnect})
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("expected 403 on DNS rebinding IP %s, got %d", badIP, resp.StatusCode)
			}
		})
	}
	if dialed.Load() != 0 {
		t.Fatalf("expected zero upstream dial attempts for blocked SSRF IPs, got %d", dialed.Load())
	}
}

func TestTailnetAllowedHostPermitsCGNATOnlyForExplicitHost(t *testing.T) {
	echoAddr := startLocalEchoServer(t)
	px, err := New(baseTestConfig())
	if err != nil {
		t.Fatal(err)
	}
	px.AuditWriter = io.Discard
	var returnBadLoopback atomic.Bool
	px.LookupNetIP = func(_ context.Context, _, _ string) ([]netip.Addr, error) {
		if returnBadLoopback.Load() {
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("100.64.0.20")}, nil
	}
	px.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, echoAddr)
	}

	ts := httptest.NewServer(px)
	defer ts.Close()
	proxyAddr := strings.TrimPrefix(ts.URL, "http://")

	// Explicit Tailnet host resolving to 100.64.0.20 succeeds
	c1, err := net.Dial("tcp", proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(c1, "CONNECT forge.internal.example.com:443 HTTP/1.1\r\nHost: forge.internal.example.com:443\r\n\r\n")
	r1, err := http.ReadResponse(bufio.NewReader(c1), &http.Request{Method: http.MethodConnect})
	_ = c1.Close()
	if err != nil || r1.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for allowlisted Tailnet host on CGNAT, got status=%v err=%v", r1, err)
	}

	// Same host resolving to loopback 127.0.0.1 must still be blocked
	returnBadLoopback.Store(true)
	c2, err := net.Dial("tcp", proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(c2, "CONNECT forge.internal.example.com:443 HTTP/1.1\r\nHost: forge.internal.example.com:443\r\n\r\n")
	r2, err := http.ReadResponse(bufio.NewReader(c2), &http.Request{Method: http.MethodConnect})
	_ = c2.Close()
	if err != nil || r2.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 when Tailnet host resolves to loopback, got status=%v err=%v", r2, err)
	}
}

func TestPlainHTTPGetAllowedAndPostRejected(t *testing.T) {
	upstreamHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok-http")
	}))
	defer upstreamHTTP.Close()
	upAddr := strings.TrimPrefix(upstreamHTTP.URL, "http://")

	px, err := New(baseTestConfig())
	if err != nil {
		t.Fatal(err)
	}
	px.AuditWriter = io.Discard
	px.LookupNetIP = func(_ context.Context, _, _ string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	px.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, upAddr)
	}

	ts := httptest.NewServer(px)
	defer ts.Close()
	proxyURL, _ := url.Parse(ts.URL)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}

	// Allowed GET to allowlisted domain
	res, err := client.Get("http://proxy.golang.org/index.txt")
	if err != nil {
		t.Fatalf("GET through proxy failed: %v", err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || string(body) != "ok-http" {
		t.Fatalf("unexpected GET response: %d %q", res.StatusCode, string(body))
	}

	// Rejected POST on allowlisted domain
	resPost, err := client.Post("http://proxy.golang.org/upload", "text/plain", strings.NewReader("payload"))
	if err != nil {
		t.Fatalf("POST through proxy failed: %v", err)
	}
	_ = resPost.Body.Close()
	if resPost.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for POST over plain HTTP proxy, got %d", resPost.StatusCode)
	}

	// Rejected GET to non-allowlisted domain
	resBad, err := client.Get("http://evil.example.com/secret")
	if err != nil {
		t.Fatalf("blocked GET returned transport err: %v", err)
	}
	_ = resBad.Body.Close()
	if resBad.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed HTTP host, got %d", resBad.StatusCode)
	}
}

func TestHTTPAndConnectShareConcurrencyBudget(t *testing.T) {
	cfg := baseTestConfig()
	cfg.MaxConcurrentTunnels = 1
	px, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	px.AuditWriter = io.Discard
	px.LookupNetIP = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	started := make(chan struct{})
	release := make(chan struct{})
	var dials atomic.Int32
	px.DialContext = func(context.Context, string, string) (net.Conn, error) {
		if dials.Add(1) == 1 {
			close(started)
			<-release
		}
		return nil, net.ErrClosed
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		px.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://proxy.golang.org/first", nil))
	}()
	<-started
	// Always release the upstream even when an assertion fails.
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }); <-done }
	defer unblock()
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodConnect} {
		target := "http://proxy.golang.org/second"
		if method == http.MethodConnect {
			target = "proxy.golang.org:443"
		}
		res := httptest.NewRecorder()
		px.ServeHTTP(res, httptest.NewRequest(method, target, nil))
		if res.Code != http.StatusTooManyRequests {
			t.Errorf("%s status = %d, want 429", method, res.Code)
		}
	}
	health := httptest.NewRecorder()
	px.ServeHTTP(health, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if health.Code != http.StatusOK {
		t.Errorf("health status = %d, want 200", health.Code)
	}
	if dials.Load() != 1 {
		t.Errorf("overload dialed upstream: %d attempts", dials.Load())
	}
	unblock()
	after := httptest.NewRecorder()
	px.ServeHTTP(after, httptest.NewRequest(http.MethodGet, "http://proxy.golang.org/after", nil))
	if after.Code != http.StatusBadGateway || dials.Load() != 2 {
		t.Errorf("slot was not released after upstream failure: status=%d dials=%d", after.Code, dials.Load())
	}
}

// An allowlist that writes `http: []` closes plain HTTP on purpose: only an omitted list falls back to the default.
func TestExplicitlyEmptyPortListStaysClosed(t *testing.T) {
	write := func(name, body string) string {
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	empty, err := LoadConfig(write("empty.yaml", "allowed_ports:\n  connect: [443]\n  http: []\nallowed_domains:\n  - api.github.com\n"))
	if err != nil {
		t.Fatal(err)
	}
	if empty.AllowHTTPPort(80) {
		t.Error("an explicitly empty http list must not allow plain HTTP on port 80")
	}
	if !empty.AllowConnectPort(443) {
		t.Error("connect: [443] must stay allowed")
	}
	omitted, err := LoadConfig(write("omitted.yaml", "allowed_domains:\n  - api.github.com\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !omitted.AllowHTTPPort(80) || !omitted.AllowConnectPort(443) {
		t.Errorf("omitted port lists must fall back to the defaults: %+v", omitted.AllowedPorts)
	}

	// The dispatcher allowlist shipped in the repository: GitHub over TLS only, no plain HTTP.
	shipped, err := LoadConfig(filepath.Join("..", "..", "nodes", "bright", "dispatcher", "egress-allowlist.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if shipped.AllowHTTPPort(80) || !shipped.AllowConnectPort(443) || shipped.AllowConnectPort(80) {
		t.Errorf("dispatcher allowlist ports: %+v", shipped.AllowedPorts)
	}
	allowed := func(host string) bool {
		ok, _, _ := shipped.MatchHost(host)
		return ok
	}
	if len(shipped.AllowedDomains) != 2+140 || !allowed("api.github.com") || !allowed("github.com") ||
		!allowed("productionresultssa0.blob.core.windows.net") || !allowed("productionresultssa19.blob.core.windows.net") ||
		allowed("pipelines.actions.githubusercontent.com") || allowed("productionresultssa20.blob.core.windows.net") ||
		allowed("raw.githubusercontent.com") || allowed("example.com") || allowed("example.blob.core.windows.net") {
		t.Errorf("dispatcher allowlist domains: %v", shipped.AllowedDomains)
	}
	for i := range 210 {
		host := fmt.Sprintf("productionresultssa%d.blob.core.windows.net", i)
		if want := i < 20 || i >= 30 && i < 50 || i >= 100 && i < 200; allowed(host) != want {
			t.Errorf("dispatcher allowlist: %s allowed = %t", host, !want)
		}
	}
}
