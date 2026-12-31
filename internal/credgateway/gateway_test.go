package credgateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	anthropicKey       = "sk-ant-api03-real-anthropic-secret-0123456789"
	openaiKey          = "sk-proj-real-openai-secret-0123456789"
	telegramToken      = "123456789:AAreal-telegram-bot-token-abcdef"
	minimaxKey         = "sk-api-real-minimax-secret-0123456789"
	victoriametricsTok = "victoriametrics-real-readonly-token-0123"
)

type seen struct {
	mu   sync.Mutex
	reqs []*http.Request
}

func (s *seen) add(r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reqs = append(s.reqs, r)
}

func (s *seen) last(t *testing.T) *http.Request {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.reqs) == 0 {
		t.Fatal("upstream saw no request")
	}
	return s.reqs[len(s.reqs)-1]
}

func (s *seen) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.reqs)
}

// newTestGateway wires every route to one TLS upstream. upstreamIP is what DNS "returns" for the upstream host.
func newTestGateway(t *testing.T, upstream http.HandlerFunc, env map[string]string, upstreamIP string) (*Gateway, *seen, *bytes.Buffer) {
	t.Helper()
	s := &seen{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.add(r.Clone(context.Background()))
		upstream(w, r)
	}))
	t.Cleanup(srv.Close)

	cfg := &Config{Routes: []Route{
		{Name: "anthropic", Upstream: "https://example.com", CredentialEnv: "ANTHROPIC_API_KEY", Inject: InjectHeader, Header: "x-api-key"},
		{Name: "openai", Upstream: "https://example.com/base", CredentialEnv: "OPENAI_API_KEY", Inject: InjectBearer},
		{Name: "google", Upstream: "https://example.com", CredentialEnv: "GOOGLE_API_KEY", Inject: InjectHeader, Header: "x-goog-api-key"},
		{Name: "minimax", Upstream: "https://example.com", CredentialEnv: "MINIMAX_API_KEY", Inject: InjectBearer,
			StripBetas: []string{"fine-grained-tool-streaming-2025-05-14", "context-1m-2025-08-07"}},
		{Name: "telegram", Upstream: "https://example.com", CredentialEnv: "TELEGRAM_BOT_TOKEN", Inject: InjectTelegramPath},
		{Name: "victoriametrics", UpstreamEnv: "AITOWN_VICTORIAMETRICS_UPSTREAM", CredentialEnv: "AITOWN_VM_READ_TOKEN", Inject: InjectBearer,
			Methods: []string{http.MethodGet, http.MethodHead}, Tailnet: true},
	}}
	if err := cfg.Resolve(func(k string) string { return env[k] }); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	gw, err := New(cfg, &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}
	ip := netip.MustParseAddr(upstreamIP)
	gw.LookupNetIP = func(context.Context, string, string) ([]netip.Addr, error) { return []netip.Addr{ip}, nil }
	target := srv.Listener.Addr().String()
	gw.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, target)
	}
	audit := &bytes.Buffer{}
	gw.Audit = audit
	return gw, s, audit
}

func defaultEnv() map[string]string {
	return map[string]string{
		"ANTHROPIC_API_KEY":               anthropicKey,
		"OPENAI_API_KEY":                  openaiKey,
		"MINIMAX_API_KEY":                 minimaxKey,
		"TELEGRAM_BOT_TOKEN":              telegramToken,
		"AITOWN_VM_READ_TOKEN":            victoriametricsTok,
		"AITOWN_VICTORIAMETRICS_UPSTREAM": "https://example.com",
	}
}

func serve(gw *Gateway, method, target string, body io.Reader, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, body)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	gw.ServeHTTP(rec, req)
	return rec
}

func TestBearerInjectionStripsCallerCredentials(t *testing.T) {
	gw, s, audit := newTestGateway(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }, defaultEnv(), "203.0.113.7")
	rec := serve(gw, http.MethodPost, "/openai/v1/chat/completions?key=leak&stream=true", strings.NewReader(`{}`), map[string]string{
		"Authorization": "Bearer aitown-credential-gateway", "X-Api-Key": "x", "Cookie": "a=b", "X-Forwarded-For": "1.2.3.4",
	})
	if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
	got := s.last(t)
	if got.URL.Path != "/base/v1/chat/completions" {
		t.Errorf("upstream path %q", got.URL.Path)
	}
	if got.URL.Query().Get("key") != "" || got.URL.Query().Get("stream") != "true" {
		t.Errorf("query not sanitized: %q", got.URL.RawQuery)
	}
	if got.Header.Get("Authorization") != "Bearer "+openaiKey {
		t.Errorf("authorization not injected: %q", got.Header.Get("Authorization"))
	}
	for _, h := range []string{"X-Api-Key", "Cookie", "X-Forwarded-For"} {
		if got.Header.Get(h) != "" {
			t.Errorf("%s forwarded upstream", h)
		}
	}
	if strings.Contains(audit.String(), openaiKey) {
		t.Fatal("audit log contains the credential")
	}
}

func TestHeaderInjection(t *testing.T) {
	gw, s, _ := newTestGateway(t, func(w http.ResponseWriter, _ *http.Request) {}, defaultEnv(), "203.0.113.7")
	rec := serve(gw, http.MethodPost, "/anthropic/v1/messages", strings.NewReader(`{}`), map[string]string{"X-Api-Key": "aitown-credential-gateway"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	got := s.last(t)
	if got.Header.Get("X-Api-Key") != anthropicKey || got.Header.Get("Authorization") != "" {
		t.Fatalf("headers %v", got.Header)
	}
	if got.Host != "example.com" {
		t.Errorf("host %q", got.Host)
	}
}

func TestRouteStripBetas(t *testing.T) {
	gw, s, _ := newTestGateway(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }, defaultEnv(), "203.0.113.7")
	const toolStreaming = "fine-grained-tool-streaming-2025-05-14"

	// The route's upstream gets Bearer and only the betas it accepts: the caller's own key and the rejected
	// betas never reach it (Hermes sends x-api-key and both betas for a gateway URL it cannot recognize).
	rec := serve(gw, http.MethodPost, "/minimax/anthropic/v1/messages", strings.NewReader(`{}`), map[string]string{
		"X-Api-Key":      "aitown-credential-gateway",
		"Anthropic-Beta": "interleaved-thinking-2025-05-14, " + toolStreaming + ",context-1m-2025-08-07",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	got := s.last(t)
	if got.URL.Path != "/anthropic/v1/messages" {
		t.Errorf("upstream path %q", got.URL.Path)
	}
	if got.Header.Get("Authorization") != "Bearer "+minimaxKey || got.Header.Get("X-Api-Key") != "" {
		t.Errorf("headers %v", got.Header)
	}
	if got.Header.Get("Anthropic-Beta") != "interleaved-thinking-2025-05-14" {
		t.Errorf("anthropic-beta %q", got.Header.Get("Anthropic-Beta"))
	}

	// Every token stripped: the header is removed, not forwarded empty.
	rec = serve(gw, http.MethodPost, "/minimax/anthropic/v1/messages", strings.NewReader(`{}`), map[string]string{"Anthropic-Beta": toolStreaming})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if _, ok := s.last(t).Header["Anthropic-Beta"]; ok {
		t.Error("empty anthropic-beta forwarded")
	}

	// Routes without strip_betas forward the caller's betas untouched.
	rec = serve(gw, http.MethodPost, "/anthropic/v1/messages", strings.NewReader(`{}`), map[string]string{"Anthropic-Beta": toolStreaming})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if got := s.last(t).Header.Get("Anthropic-Beta"); got != toolStreaming {
		t.Errorf("anthropic-beta %q", got)
	}
}

func TestTelegramPathTokenInjection(t *testing.T) {
	gw, s, audit := newTestGateway(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true,"result":{"file_path":"photos/x.jpg"}}`)
	}, defaultEnv(), "203.0.113.7")
	for target, want := range map[string]string{
		"/telegram/bot0:aitown-credential-gateway/getUpdates":        "/bot" + telegramToken + "/getUpdates",
		"/telegram/file/bot0:aitown-credential-gateway/photos/x.jpg": "/file/bot" + telegramToken + "/photos/x.jpg",
	} {
		rec := serve(gw, http.MethodGet, target, nil, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", target, rec.Code)
		}
		if got := s.last(t).URL.Path; got != want {
			t.Errorf("%s: upstream path %q, want %q", target, got, want)
		}
	}
	if rec := serve(gw, http.MethodGet, "/telegram/getUpdates", nil, nil); rec.Code != http.StatusNotFound {
		t.Errorf("non Bot API path: %d", rec.Code)
	}
	if strings.Contains(audit.String(), telegramToken) || strings.Contains(audit.String(), "aitown-credential-gateway") {
		t.Fatalf("audit log leaks the path token: %s", audit.String())
	}
}

func TestRejections(t *testing.T) {
	gw, s, _ := newTestGateway(t, func(w http.ResponseWriter, _ *http.Request) {}, defaultEnv(), "203.0.113.7")
	cases := []struct {
		name, method, target string
		hdr                  map[string]string
		want                 int
	}{
		{"unknown route", http.MethodGet, "/evil/x", nil, http.StatusNotFound},
		{"route without credential", http.MethodPost, "/google/v1beta/models", nil, http.StatusServiceUnavailable},
		{"read-only route", http.MethodPost, "/victoriametrics/api/repos", nil, http.StatusMethodNotAllowed},
		{"method not allowed", http.MethodDelete, "/openai/v1/files/x", nil, http.StatusMethodNotAllowed},
		{"connect", http.MethodConnect, "example.com:443", nil, http.StatusBadRequest},
		{"absolute form", http.MethodGet, "http://example.com/openai/v1/models", nil, http.StatusBadRequest},
		{"upgrade", http.MethodGet, "/openai/v1/realtime", map[string]string{"Upgrade": "websocket", "Connection": "Upgrade"}, http.StatusBadRequest},
		{"traversal", http.MethodGet, "/openai/v1/../../x", nil, http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if rec := serve(gw, tc.method, tc.target, nil, tc.hdr); rec.Code != tc.want {
				t.Fatalf("status %d, want %d (%s)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
	if s.count() != 0 {
		t.Fatalf("rejected requests reached the upstream (%d)", s.count())
	}
}

func TestResponseRedactsCredentialEchoes(t *testing.T) {
	gw, _, _ := newTestGateway(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Debug", "key="+openaiKey)
		w.Header().Set("Content-Length", "999")
		f := w.(http.Flusher)
		half := len(openaiKey) / 2
		_, _ = io.WriteString(w, `{"error":"Incorrect API key provided: `+openaiKey[:half])
		f.Flush()
		_, _ = io.WriteString(w, openaiKey[half:]+`"}`)
	}, defaultEnv(), "203.0.113.7")
	rec := serve(gw, http.MethodGet, "/openai/v1/models", nil, nil)
	if strings.Contains(rec.Body.String(), openaiKey) || strings.Contains(rec.Header().Get("X-Debug"), openaiKey) {
		t.Fatalf("credential echoed to the caller: %q / %q", rec.Body.String(), rec.Header().Get("X-Debug"))
	}
	if !strings.Contains(rec.Body.String(), Redacted) {
		t.Fatalf("expected redaction marker: %q", rec.Body.String())
	}
}

func TestStreamingIsNotBuffered(t *testing.T) {
	release := make(chan struct{})
	gw, _, _ := newTestGateway(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message_start\ndata: {}\n\n")
		w.(http.Flusher).Flush()
		<-release
		_, _ = io.WriteString(w, "event: message_stop\ndata: {}\n\n")
	}, defaultEnv(), "203.0.113.7")
	srv := httptest.NewServer(gw)
	defer srv.Close()
	resp, err := http.Post(srv.URL+"/anthropic/v1/messages", "application/json", strings.NewReader(`{"stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	lines := make(chan string, 8)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	select {
	case l := <-lines:
		if l != "event: message_start" {
			t.Fatalf("first line %q", l)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("first SSE event was buffered by the gateway")
	}
	close(release)
}

func TestUpstreamResolvingToPrivateAddressIsRefused(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "10.0.0.5", "169.254.169.254", "100.64.1.2"} {
		t.Run(ip, func(t *testing.T) {
			gw, s, _ := newTestGateway(t, func(w http.ResponseWriter, _ *http.Request) {}, defaultEnv(), ip)
			if rec := serve(gw, http.MethodGet, "/openai/v1/models", nil, nil); rec.Code != http.StatusBadGateway {
				t.Fatalf("status %d, want 502", rec.Code)
			}
			if s.count() != 0 {
				t.Fatal("request reached a blocked address")
			}
		})
	}
	// Tailnet addresses are allowed only for routes that opt in (metrics on the Tailnet).
	gw, s, _ := newTestGateway(t, func(w http.ResponseWriter, _ *http.Request) {}, defaultEnv(), "100.64.1.2")
	if rec := serve(gw, http.MethodGet, "/victoriametrics/api/repos/1/pipelines", nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("tailnet route: status %d", rec.Code)
	}
	if got := s.last(t).Header.Get("Authorization"); got != "Bearer "+victoriametricsTok {
		t.Fatalf("victoriametrics auth %q", got)
	}
}

func TestRequestBodyLimit(t *testing.T) {
	gw, s, _ := newTestGateway(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.Copy(io.Discard, r.Body) }, defaultEnv(), "203.0.113.7")
	gw.maxBody = 16
	if rec := serve(gw, http.MethodPost, "/openai/v1/chat/completions", strings.NewReader(strings.Repeat("x", 64)), nil); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, want 413", rec.Code)
	}
	if s.count() != 0 {
		t.Fatal("oversized body reached the upstream")
	}
}

func TestConfigValidation(t *testing.T) {
	env := func(k string) string {
		return map[string]string{"K": "long-enough-secret", "SHORT": "abc", "U": "http://plain.example"}[k]
	}
	bad := map[string]Route{
		"plain http":     {Name: "a", Upstream: "http://api.example.com", CredentialEnv: "K", Inject: InjectBearer},
		"ip literal":     {Name: "a", Upstream: "https://1.2.3.4", CredentialEnv: "K", Inject: InjectBearer},
		"userinfo":       {Name: "a", Upstream: "https://u:p@api.example.com", CredentialEnv: "K", Inject: InjectBearer},
		"query":          {Name: "a", Upstream: "https://api.example.com?x=1", CredentialEnv: "K", Inject: InjectBearer},
		"short secret":   {Name: "a", Upstream: "https://api.example.com", CredentialEnv: "SHORT", Inject: InjectBearer},
		"both upstreams": {Name: "a", Upstream: "https://api.example.com", UpstreamEnv: "U", CredentialEnv: "K", Inject: InjectBearer},
		"env upstream":   {Name: "a", UpstreamEnv: "U", CredentialEnv: "K", Inject: InjectBearer},
		"header missing": {Name: "a", Upstream: "https://api.example.com", CredentialEnv: "K", Inject: InjectHeader},
		"hop header":     {Name: "a", Upstream: "https://api.example.com", CredentialEnv: "K", Inject: InjectHeader, Header: "Connection"},
		"bad inject":     {Name: "a", Upstream: "https://api.example.com", CredentialEnv: "K", Inject: "query"},
		"bad name":       {Name: "A/b", Upstream: "https://api.example.com", CredentialEnv: "K", Inject: InjectBearer},
		"bad method":     {Name: "a", Upstream: "https://api.example.com", CredentialEnv: "K", Inject: InjectBearer, Methods: []string{"CONNECT"}},
		"bad beta":       {Name: "a", Upstream: "https://api.example.com", CredentialEnv: "K", Inject: InjectBearer, StripBetas: []string{"a,b"}},
		"empty beta":     {Name: "a", Upstream: "https://api.example.com", CredentialEnv: "K", Inject: InjectBearer, StripBetas: []string{""}},
	}
	for name, r := range bad {
		t.Run(name, func(t *testing.T) {
			cfg := &Config{Routes: []Route{r}}
			if err := cfg.Resolve(env); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "routes.yaml")
	if err := os.WriteFile(path, []byte("routes:\n  - name: a\n    upstream: https://api.example.com\n    credential_env: K\n    inject: bearer\n    upstream_host_override: evil\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path, env); err == nil {
		t.Fatal("unknown fields must be rejected")
	}
}

func TestRepoRoutesFileLoads(t *testing.T) {
	cfg, err := LoadConfig(filepath.Join("..", "..", "nodes", "bright", "credential-gateway", "routes.yaml"), func(string) string { return "" })
	if err != nil {
		t.Fatalf("nodes/bright/credential-gateway/routes.yaml: %v", err)
	}
	if len(cfg.Routes) == 0 {
		t.Fatal("no routes")
	}
	for _, r := range cfg.Routes {
		if r.Inject == InjectImageDigest {
			if !r.Enabled() {
				t.Fatalf("credential-free route %s must be enabled", r.Name)
			}
			continue
		}
		if r.Enabled() {
			t.Fatalf("route %s enabled without a credential", r.Name)
		}
	}
}

func TestRedactingBodyAcrossChunkBoundaries(t *testing.T) {
	secret := []byte("s3cr3t-value-xyz")
	input := "a" + string(secret) + "b" + string(secret[:5]) + "c" + string(secret) + string(secret) + string(secret[:7])
	for chunk := 1; chunk <= len(input); chunk++ {
		r := newRedactingBody(io.NopCloser(&chunkReader{data: []byte(input), n: chunk}), secret, []byte(Redacted))
		out, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		want := "a" + Redacted + "b" + string(secret[:5]) + "c" + Redacted + Redacted + string(secret[:7])
		if string(out) != want {
			t.Fatalf("chunk %d: got %q want %q", chunk, out, want)
		}
	}
}

type chunkReader struct {
	data []byte
	n    int
}

func (c *chunkReader) Read(p []byte) (int, error) {
	if len(c.data) == 0 {
		return 0, io.EOF
	}
	n := c.n
	if n > len(c.data) {
		n = len(c.data)
	}
	if n > len(p) {
		n = len(p)
	}
	copy(p, c.data[:n])
	c.data = c.data[n:]
	return n, nil
}
