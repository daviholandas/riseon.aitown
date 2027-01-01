package credgateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// newDigestSocketGateway wires one fake TLS upstream that plays both the mcr registry and the openai upstream, so
// the socket can be proven to serve the digest lookup and to refuse a credential route that the main listener
// serves.
func newDigestSocketGateway(t *testing.T) (*Gateway, *atomic.Int32, *bytes.Buffer) {
	t.Helper()
	indexBody, indexDigest := makeOCIIndex(t, [3]string{"linux", "amd64", ""})
	var chatHits atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/base/") {
			chatHits.Add(1)
			_, _ = io.WriteString(w, "ok")
			return
		}
		if r.URL.Path == "/v2/dotnet/runtime/manifests/10.0" {
			w.Header().Set("Content-Type", "application/vnd.oci.image.index.v1+json")
			w.Header().Set("Docker-Content-Digest", indexDigest)
			_, _ = w.Write(indexBody)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	tlsCert, pool := newTestRegistryCert(t)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{tlsCert}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	cfg := &Config{
		MaxRequestBodyMB:             1,
		MaxConcurrent:                8,
		DialTimeoutSeconds:           5,
		ResponseHeaderTimeoutSeconds: 5,
		Routes: []Route{
			// The upstream host must be one of the SANs of the test registry certificate: the proxy verifies it.
			{Name: "openai", Upstream: "https://quay.io/base", CredentialEnv: "OPENAI_API_KEY", Inject: InjectBearer},
			{Name: "image-digest", Inject: InjectImageDigest, Methods: []string{http.MethodPost}, Paths: []string{"/resolve"}},
		},
	}
	if err := cfg.Resolve(func(k string) string {
		if k == "OPENAI_API_KEY" {
			return openaiKey
		}
		return ""
	}); err != nil {
		t.Fatalf("resolve config: %v", err)
	}
	gw, err := New(cfg, &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatalf("new gateway: %v", err)
	}
	ip := netip.MustParseAddr("198.51.100.10")
	gw.LookupNetIP = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{ip}, nil
	}
	target := srv.Listener.Addr().String()
	gw.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, target)
	}
	audit := &bytes.Buffer{}
	gw.Audit = audit
	return gw, &chatHits, audit
}

func serveSocket(h http.Handler, method, target string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, body)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestDigestSocketServesOnlyResolve(t *testing.T) {
	gw, chatHits, _ := newDigestSocketGateway(t)
	socket := gw.DigestSocketHandler()

	// The lookup itself works on the socket, with the same validation and limits as the main listener.
	rec := serveSocket(socket, http.MethodPost, "/image-digest/resolve",
		strings.NewReader(`{"image":"mcr.microsoft.com/dotnet/runtime","tag":"10.0"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve on the socket = %d (%s)", rec.Code, rec.Body.String())
	}
	var res ImageDigestResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("resolve answer: %v", err)
	}
	if !strings.HasPrefix(res.Reference, "mcr.microsoft.com/dotnet/runtime@sha256:") {
		t.Fatalf("reference = %q", res.Reference)
	}

	// A credential route that the main listener serves is 404 on the socket, and nothing reaches its upstream.
	rec = serveSocket(socket, http.MethodPost, "/openai/v1/chat/completions", strings.NewReader(`{}`))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("credential route on the socket = %d (%s)", rec.Code, rec.Body.String())
	}
	if chatHits.Load() != 0 {
		t.Fatalf("the credential route was proxied from the socket: %d upstream hits", chatHits.Load())
	}
	rec = serve(gw, http.MethodPost, "/openai/v1/chat/completions", strings.NewReader(`{}`), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("the same route on the main listener = %d (%s)", rec.Code, rec.Body.String())
	}
	if chatHits.Load() != 1 {
		t.Fatalf("the main listener did not reach its upstream: %d hits", chatHits.Load())
	}

	// Every other method or path is 404, healthz included.
	for _, tc := range [...]struct{ method, target string }{
		{http.MethodGet, "/image-digest/resolve"},
		{http.MethodPost, "/image-digest/other"},
		{http.MethodPost, "/healthz"},
		{http.MethodPost, "/"},
	} {
		rec = serveSocket(socket, tc.method, tc.target, strings.NewReader(`{}`))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s on the socket = %d, want 404", tc.method, tc.target, rec.Code)
		}
	}

	// The resolve handler keeps its own limits on the socket.
	rec = serveSocket(socket, http.MethodPost, "/image-digest/resolve?foo=bar",
		strings.NewReader(`{"image":"mcr.microsoft.com/dotnet/runtime","tag":"10.0"}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("query on the socket = %d, want 400", rec.Code)
	}
	rec = serveSocket(socket, http.MethodPost, "/image-digest/resolve",
		strings.NewReader(`{"image":"mcr.microsoft.com/`+strings.Repeat("a", imageDigestMaxReqBytes)+`","tag":"1.0"}`))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body on the socket = %d, want 413", rec.Code)
	}
	rec = serveSocket(socket, http.MethodPost, "/image-digest/resolve",
		strings.NewReader(`{"image":"mcr.microsoft.com/dotnet/runtime","tag":"10.0","extra":1}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field on the socket = %d, want 400", rec.Code)
	}
}

func TestListenDigestSocket(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "digest.sock")

	ln, err := ListenDigestSocket(path)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}
	if info.Mode()&os.ModeSocket == 0 || info.Mode().Perm() != 0o660 {
		t.Fatalf("socket mode = %v, want a socket with 0660", info.Mode())
	}
	_ = ln.Close()

	// The socket left behind by a stopped gateway is stale and is replaced.
	ln, err = ListenDigestSocket(path)
	if err != nil {
		t.Fatalf("listen over a stale socket: %v", err)
	}
	_ = ln.Close()

	// A path that exists and is not a socket is refused, not unlinked.
	regular := filepath.Join(dir, "not-a-socket")
	if err := os.WriteFile(regular, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ListenDigestSocket(regular); err == nil {
		t.Fatal("ListenDigestSocket accepted a path that is not a socket")
	}
	data, err := os.ReadFile(regular)
	if err != nil || string(data) != "data" {
		t.Fatalf("the refused path was modified: %q (%v)", data, err)
	}
}

// TestDigestSocketServesRealUnixRequests runs the socket handler on a real Unix socket, as the agent runtime
// reaches it, instead of through a recorder.
func TestDigestSocketServesRealUnixRequests(t *testing.T) {
	gw, _, _ := newDigestSocketGateway(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "digest.sock")
	ln, err := ListenDigestSocket(path)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := &http.Server{Handler: gw.DigestSocketHandler(), ReadHeaderTimeout: 10 * time.Second}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		<-done
	})

	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		},
	}
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	resp, err := client.Post("http://aitown-credential-gateway/image-digest/resolve",
		"application/json", strings.NewReader(`{"image":"mcr.microsoft.com/dotnet/runtime","tag":"10.0"}`))
	if err != nil {
		t.Fatalf("post over the socket: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resolve over the socket = %d", resp.StatusCode)
	}
	resp, err = client.Post("http://aitown-credential-gateway/openai/v1/chat/completions",
		"application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("post over the socket: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("credential route over the socket = %d, want 404", resp.StatusCode)
	}
}
