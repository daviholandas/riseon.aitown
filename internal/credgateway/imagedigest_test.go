package credgateway

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func makeOCIIndex(t *testing.T, platforms ...[3]string) ([]byte, string) {
	t.Helper()
	manifests := make([]map[string]any, 0, len(platforms))
	for _, p := range platforms {
		plat := map[string]any{"os": p[0], "architecture": p[1]}
		if p[2] != "" {
			plat["variant"] = p[2]
		}
		manifests = append(manifests, map[string]any{
			"mediaType": "application/vnd.oci.image.manifest.v1+json",
			"digest":    "sha256:" + strings.Repeat("a", 64),
			"size":      123,
			"platform":  plat,
		})
	}
	body, err := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.index.v1+json",
		"manifests":     manifests,
	})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	return body, "sha256:" + hex.EncodeToString(sum[:])
}

func makeSingleManifest(t *testing.T, mediaType string) ([]byte, string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     mediaType,
		"config":        map[string]any{"digest": "sha256:" + strings.Repeat("b", 64), "size": 50},
		"layers":        []any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	return body, "sha256:" + hex.EncodeToString(sum[:])
}

type fakeDigestHarness struct {
	gw     *Gateway
	audit  *bytes.Buffer
	hits   *atomic.Int32
	server *httptest.Server
}

func newTestRegistryCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-registries"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA:                  true,
		BasicConstraintsValid: true,
		DNSNames: []string{
			"registry-1.docker.io",
			"auth.docker.io",
			"mcr.microsoft.com",
			"ghcr.io",
			"quay.io",
			"registry.k8s.io",
			"us-central1-docker.pkg.dev",
			"gcr.io",
			"public.ecr.aws",
		},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool
}

func newImageDigestTestGateway(t *testing.T, handler http.HandlerFunc, upstreamIP string) *fakeDigestHarness {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		handler(w, r)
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
		Routes: []Route{{
			Name:    "image-digest",
			Inject:  InjectImageDigest,
			Methods: []string{http.MethodPost},
			Paths:   []string{"/resolve"},
		}},
	}
	if err := cfg.Resolve(func(string) string { return "" }); err != nil {
		t.Fatalf("resolve config: %v", err)
	}
	gw, err := New(cfg, &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatalf("new gateway: %v", err)
	}
	ip := netip.MustParseAddr(upstreamIP)
	gw.LookupNetIP = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{ip}, nil
	}
	target := srv.Listener.Addr().String()
	gw.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, target)
	}
	var audit bytes.Buffer
	gw.Audit = &audit
	return &fakeDigestHarness{gw: gw, audit: &audit, hits: &hits, server: srv}
}

func postDigest(gw *Gateway, body string, hdr map[string]string) *httptest.ResponseRecorder {
	return serve(gw, http.MethodPost, "/image-digest/resolve", strings.NewReader(body), hdr)
}

func TestImageDigestConfigValidationAndIsolation(t *testing.T) {
	// Shipped routes.yaml enables image-digest without credentials.
	routesPath := filepath.Join("..", "..", "nodes", "bright", "credential-gateway", "routes.yaml")
	cfg, err := LoadConfig(routesPath, func(string) string { return "" })
	if err != nil {
		t.Fatalf("load routes.yaml: %v", err)
	}
	found := false
	for _, r := range cfg.Routes {
		if r.Name == "image-digest" {
			found = true
			if r.Inject != InjectImageDigest || !r.Enabled() {
				t.Fatalf("unexpected image-digest route: %+v", r)
			}
		}
	}
	if !found {
		t.Fatal("routes.yaml must include image-digest")
	}

	// notify-routes.yaml must not expose image-digest.
	notifyPath := filepath.Join("..", "..", "nodes", "bright", "credential-gateway", "notify-routes.yaml")
	ncfg, err := LoadConfig(notifyPath, func(string) string { return "" })
	if err != nil {
		t.Fatalf("load notify-routes.yaml: %v", err)
	}
	for _, r := range ncfg.Routes {
		if r.Name == "image-digest" || r.Inject == InjectImageDigest {
			t.Fatal("notify-routes.yaml must not expose image-digest")
		}
	}

	bad := []struct {
		name string
		mut  func(*Route)
	}{
		{"credential_env", func(r *Route) { r.CredentialEnv = "SOME_KEY" }},
		{"upstream", func(r *Route) { r.Upstream = "https://example.com" }},
		{"upstream_env", func(r *Route) { r.UpstreamEnv = "UPSTREAM" }},
		{"header", func(r *Route) { r.Header = "X-Foo" }},
		{"caller_key", func(r *Route) { r.CallerKeyEnv = "CALLER_KEY" }},
		{"chat_id", func(r *Route) { r.ChatIDEnv = "CHAT_ID" }},
		{"tailnet", func(r *Route) { r.Tailnet = true }},
		{"direct_oauth", func(r *Route) { r.DirectOAuth = true }},
		{"hosts", func(r *Route) { r.Hosts = []string{"alias"} }},
		{"query_params", func(r *Route) { r.QueryParams = []string{"q"} }},
		{"strip_betas", func(r *Route) { r.StripBetas = []string{"beta"} }},
		{"ca_env", func(r *Route) { r.CAEnv = "CA_PEM" }},
		{"get_method", func(r *Route) { r.Methods = []string{http.MethodGet} }},
		{"wrong_path", func(r *Route) { r.Paths = []string{"/other"} }},
		{"two_paths", func(r *Route) { r.Paths = []string{"/resolve", "/other"} }},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			r := Route{Name: "image-digest", Inject: InjectImageDigest, Methods: []string{http.MethodPost}, Paths: []string{"/resolve"}}
			tc.mut(&r)
			c := &Config{Routes: []Route{r}}
			if err := c.Resolve(func(string) string { return "" }); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestImageDigestAllRegistriesAndTokenFlows(t *testing.T) {
	indexBody, indexDigest := makeOCIIndex(t,
		[3]string{"linux", "amd64", ""},
		[3]string{"linux", "arm64", "v8"},
		[3]string{"unknown", "unknown", ""}, // BuildKit attestation entry must be filtered out
	)
	singleBody, singleDigest := makeSingleManifest(t, "application/vnd.docker.distribution.manifest.v2+json")

	cases := []struct {
		name       string
		image      string
		tag        string
		wantRef    string
		wantHost   string
		wantRepo   string
		wantDigest string
		wantMedia  string
		wantPlats  []string
		handler    func(t *testing.T) http.HandlerFunc
	}{
		{
			name:       "docker hub shorthand with anonymous token",
			image:      "alpine",
			tag:        "3.21",
			wantRef:    "docker.io/library/alpine@" + indexDigest,
			wantHost:   "docker.io",
			wantRepo:   "library/alpine",
			wantDigest: indexDigest,
			wantMedia:  "application/vnd.oci.image.index.v1+json",
			wantPlats:  []string{"linux/amd64", "linux/arm64/v8"},
			handler: func(t *testing.T) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodGet {
						t.Errorf("expected GET, got %s", r.Method)
					}
					if strings.Contains(r.Header.Get("Authorization"), "caller-secret") || r.Header.Get("Cookie") != "" {
						t.Errorf("caller credentials leaked upstream")
					}
					switch r.Host {
					case "registry-1.docker.io":
						if r.URL.Path != "/v2/library/alpine/manifests/3.21" {
							t.Errorf("unexpected manifest path: %s", r.URL.Path)
						}
						if !strings.Contains(r.Header.Get("Accept"), "application/vnd.oci.image.index.v1+json") ||
							!strings.Contains(r.Header.Get("Accept"), "application/vnd.docker.distribution.manifest.list.v2+json") {
							t.Errorf("missing OCI/Docker index Accept header: %s", r.Header.Get("Accept"))
						}
						if r.Header.Get("Authorization") == "" {
							w.Header().Set("WWW-Authenticate", `Bearer realm="https://auth.docker.io/token",service="registry.docker.io",scope="repository:library/alpine:pull"`)
							w.WriteHeader(http.StatusUnauthorized)
							return
						}
						if r.Header.Get("Authorization") != "Bearer anon-docker-tok" {
							w.WriteHeader(http.StatusForbidden)
							return
						}
						w.Header().Set("Content-Type", "application/vnd.oci.image.index.v1+json")
						w.Header().Set("Docker-Content-Digest", indexDigest)
						_, _ = w.Write(indexBody)
					case "auth.docker.io":
						if r.URL.Path != "/token" || r.Header.Get("Authorization") != "" {
							t.Errorf("unexpected auth request: %s auth=%q", r.URL.String(), r.Header.Get("Authorization"))
						}
						if r.URL.Query().Get("scope") != "repository:library/alpine:pull" {
							t.Errorf("unexpected scope: %s", r.URL.Query().Get("scope"))
						}
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.WriteString(w, `{"token":"anon-docker-tok"}`)
					default:
						t.Errorf("unexpected host: %s", r.Host)
						w.WriteHeader(http.StatusNotFound)
					}
				}
			},
		},
		{
			name:       "mcr direct manifest",
			image:      "mcr.microsoft.com/dotnet/runtime",
			tag:        "10.0",
			wantRef:    "mcr.microsoft.com/dotnet/runtime@" + singleDigest,
			wantHost:   "mcr.microsoft.com",
			wantRepo:   "dotnet/runtime",
			wantDigest: singleDigest,
			wantMedia:  "application/vnd.docker.distribution.manifest.v2+json",
			wantPlats:  []string{},
			handler: func(t *testing.T) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if r.Host != "mcr.microsoft.com" || r.URL.Path != "/v2/dotnet/runtime/manifests/10.0" {
						t.Errorf("unexpected MCR request: %s%s", r.Host, r.URL.Path)
					}
					w.Header().Set("Content-Type", "application/vnd.docker.distribution.manifest.v2+json")
					w.Header().Set("Docker-Content-Digest", singleDigest)
					_, _ = w.Write(singleBody)
				}
			},
		},
		{
			name:       "ghcr anonymous token",
			image:      "ghcr.io/octo-org/example",
			tag:        "1.2.3",
			wantRef:    "ghcr.io/octo-org/example@" + indexDigest,
			wantHost:   "ghcr.io",
			wantRepo:   "octo-org/example",
			wantDigest: indexDigest,
			wantMedia:  "application/vnd.oci.image.index.v1+json",
			wantPlats:  []string{"linux/amd64", "linux/arm64/v8"},
			handler: func(t *testing.T) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if r.Host != "ghcr.io" {
						t.Errorf("unexpected host %s", r.Host)
					}
					if r.URL.Path == "/token" {
						_, _ = io.WriteString(w, `{"token":"ghcr-anon"}`)
						return
					}
					if r.Header.Get("Authorization") != "Bearer ghcr-anon" {
						w.Header().Set("WWW-Authenticate", `Bearer realm="https://ghcr.io/token",service="ghcr.io",scope="repository:octo-org/example:pull"`)
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					w.Header().Set("Docker-Content-Digest", indexDigest)
					_, _ = w.Write(indexBody)
				}
			},
		},
		{
			name:       "quay anonymous token with access_token field",
			image:      "quay.io/octo-org/example",
			tag:        "v2.0.0",
			wantRef:    "quay.io/octo-org/example@" + indexDigest,
			wantHost:   "quay.io",
			wantRepo:   "octo-org/example",
			wantDigest: indexDigest,
			wantMedia:  "application/vnd.oci.image.index.v1+json",
			wantPlats:  []string{"linux/amd64", "linux/arm64/v8"},
			handler: func(t *testing.T) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/v2/auth" {
						_, _ = io.WriteString(w, `{"access_token":"quay-anon"}`)
						return
					}
					if r.Header.Get("Authorization") != "Bearer quay-anon" {
						w.Header().Set("WWW-Authenticate", `Bearer realm="https://quay.io/v2/auth",service="quay.io",scope="repository:octo-org/example:pull"`)
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					w.Header().Set("Docker-Content-Digest", indexDigest)
					_, _ = w.Write(indexBody)
				}
			},
		},
		{
			name:       "registry.k8s.io single-hop redirect to regional pkg.dev",
			image:      "registry.k8s.io/pause",
			tag:        "3.10",
			wantRef:    "registry.k8s.io/pause@" + indexDigest,
			wantHost:   "registry.k8s.io",
			wantRepo:   "pause",
			wantDigest: indexDigest,
			wantMedia:  "application/vnd.oci.image.index.v1+json",
			wantPlats:  []string{"linux/amd64", "linux/arm64/v8"},
			handler: func(t *testing.T) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					switch r.Host {
					case "registry.k8s.io":
						w.Header().Set("Location", "https://us-central1-docker.pkg.dev/v2/k8s-artifacts-prod/images/pause/manifests/3.10?rid=abc123")
						w.WriteHeader(http.StatusTemporaryRedirect)
					case "us-central1-docker.pkg.dev":
						if r.URL.Path != "/v2/k8s-artifacts-prod/images/pause/manifests/3.10" || r.URL.Query().Get("rid") != "abc123" {
							t.Errorf("unexpected redirected URL: %s", r.URL.String())
						}
						w.Header().Set("Docker-Content-Digest", indexDigest)
						_, _ = w.Write(indexBody)
					default:
						t.Errorf("unexpected host %s", r.Host)
						w.WriteHeader(http.StatusNotFound)
					}
				}
			},
		},
		{
			name:       "gcr.io distroless",
			image:      "gcr.io/distroless/static-debian12",
			tag:        "nonroot",
			wantRef:    "gcr.io/distroless/static-debian12@" + indexDigest,
			wantHost:   "gcr.io",
			wantRepo:   "distroless/static-debian12",
			wantDigest: indexDigest,
			wantMedia:  "application/vnd.oci.image.index.v1+json",
			wantPlats:  []string{"linux/amd64", "linux/arm64/v8"},
			handler: func(t *testing.T) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if r.Host != "gcr.io" || r.URL.Path != "/v2/distroless/static-debian12/manifests/nonroot" {
						t.Errorf("unexpected gcr.io request: %s%s", r.Host, r.URL.Path)
					}
					w.Header().Set("Docker-Content-Digest", indexDigest)
					_, _ = w.Write(indexBody)
				}
			},
		},
		{
			name:       "public.ecr.aws token with scope=aws and no digest header",
			image:      "public.ecr.aws/docker/library/alpine",
			tag:        "3.21",
			wantRef:    "public.ecr.aws/docker/library/alpine@" + indexDigest,
			wantHost:   "public.ecr.aws",
			wantRepo:   "docker/library/alpine",
			wantDigest: indexDigest,
			wantMedia:  "application/vnd.oci.image.index.v1+json",
			wantPlats:  []string{"linux/amd64", "linux/arm64/v8"},
			handler: func(t *testing.T) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/token/" {
						if r.URL.Query().Get("scope") != "aws" {
							t.Errorf("expected scope=aws, got %s", r.URL.Query().Get("scope"))
						}
						_, _ = io.WriteString(w, `{"token":"ecr-anon"}`)
						return
					}
					if r.Header.Get("Authorization") != "Bearer ecr-anon" {
						w.Header().Set("WWW-Authenticate", `Bearer realm="https://public.ecr.aws/token/",service="public.ecr.aws",scope="aws"`)
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					// Intentionally omit Docker-Content-Digest: matches real public.ecr.aws GET behavior.
					w.Header().Set("Content-Type", "application/vnd.oci.image.index.v1+json")
					_, _ = w.Write(indexBody)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newImageDigestTestGateway(t, tc.handler(t), "198.51.100.10")
			reqBody, _ := json.Marshal(map[string]string{"image": tc.image, "tag": tc.tag})
			rec := postDigest(h.gw, string(reqBody), map[string]string{
				"Authorization": "Bearer caller-secret",
				"Cookie":        "session=secret",
			})
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			var got ImageDigestResult
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if got.Reference != tc.wantRef || got.Registry != tc.wantHost || got.Repository != tc.wantRepo ||
				got.Tag != tc.tag || got.Digest != tc.wantDigest || got.MediaType != tc.wantMedia ||
				!reflect.DeepEqual(got.Platforms, tc.wantPlats) || got.Cached {
				t.Fatalf("unexpected result: %+v", got)
			}

			// Second request must hit the cache with zero additional upstream calls.
			hitsBefore := h.hits.Load()
			rec2 := postDigest(h.gw, string(reqBody), nil)
			if rec2.Code != http.StatusOK {
				t.Fatalf("cached status=%d body=%s", rec2.Code, rec2.Body.String())
			}
			var got2 ImageDigestResult
			if err := json.Unmarshal(rec2.Body.Bytes(), &got2); err != nil {
				t.Fatalf("decode cached: %v", err)
			}
			if !got2.Cached || h.hits.Load() != hitsBefore {
				t.Fatalf("expected cache hit with no upstream call (cached=%v hits %d->%d)", got2.Cached, hitsBefore, h.hits.Load())
			}

			// Audit log must record host and result only, never the repository or tag.
			auditText := h.audit.String()
			if !strings.Contains(auditText, `"host":"`+tc.wantHost+`"`) || !strings.Contains(auditText, `"result":"ok"`) || !strings.Contains(auditText, `"result":"cache_hit"`) {
				t.Errorf("audit missing host/result: %s", auditText)
			}
			if strings.Contains(auditText, tc.wantRepo) || strings.Contains(auditText, `"tag"`) {
				t.Errorf("audit leaked repository or tag: %s", auditText)
			}
		})
	}
}

func TestImageDigestInputRefusals(t *testing.T) {
	h := newImageDigestTestGateway(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("refused request must not reach upstream: %s", r.URL.String())
		w.WriteHeader(http.StatusInternalServerError)
	}, "198.51.100.10")

	badBodies := []struct {
		name string
		body string
	}{
		{"unknown registry", `{"image":"evil.example/app","tag":"1.0"}`},
		{"subdomain spoof", `{"image":"evil.ghcr.io/octo-org/example","tag":"1.0"}`},
		{"localhost", `{"image":"localhost/app","tag":"1.0"}`},
		{"ip literal", `{"image":"127.0.0.1/app","tag":"1.0"}`},
		{"metadata ip", `{"image":"169.254.169.254/latest","tag":"1.0"}`},
		{"gcr outside distroless", `{"image":"gcr.io/other-project/app","tag":"1.0"}`},
		{"inline tag", `{"image":"alpine:3.21","tag":"3.21"}`},
		{"inline digest", `{"image":"alpine@sha256:` + strings.Repeat("a", 64) + `","tag":"3.21"}`},
		{"port", `{"image":"ghcr.io:443/octo-org/example","tag":"1.0"}`},
		{"scheme", `{"image":"https://ghcr.io/octo-org/example","tag":"1.0"}`},
		{"userinfo", `{"image":"user:pass@ghcr.io/octo-org/example","tag":"1.0"}`},
		{"percent encoding", `{"image":"ghcr.io/octo-org/%65xample","tag":"1.0"}`},
		{"traversal in image", `{"image":"ghcr.io/octo-org/../other","tag":"1.0"}`},
		{"traversal in tag", `{"image":"alpine","tag":"1..2"}`},
		{"double slash", `{"image":"ghcr.io//octo-org/example","tag":"1.0"}`},
		{"uppercase repo", `{"image":"ghcr.io/Octo-Org/Example","tag":"1.0"}`},
		{"uppercase registry", `{"image":"GHCR.io/octo-org/example","tag":"1.0"}`},
		{"too many segments", `{"image":"ghcr.io/a/b/c/d/e","tag":"1.0"}`},
		{"image too long", `{"image":"ghcr.io/` + strings.Repeat("a", 200) + `","tag":"1.0"}`},
		{"repo too long", `{"image":"ghcr.io/` + strings.Repeat("a", 129) + `","tag":"1.0"}`},
		{"tag too long", `{"image":"alpine","tag":"` + strings.Repeat("a", 129) + `"}`},
		{"tag starts with dash", `{"image":"alpine","tag":"-1.0"}`},
		{"tag with slash", `{"image":"alpine","tag":"1.0/../../etc"}`},
		{"missing tag", `{"image":"alpine","tag":""}`},
		{"missing image", `{"image":"","tag":"3.21"}`},
		{"whitespace in image", `{"image":"alpine ","tag":"3.21"}`},
		{"extra field url", `{"image":"alpine","tag":"3.21","url":"https://evil.example"}`},
		{"extra field method", `{"image":"alpine","tag":"3.21","method":"PUT"}`},
		{"extra field headers", `{"image":"alpine","tag":"3.21","headers":{"X-A":"b"}}`},
		{"trailing json", `{"image":"alpine","tag":"3.21"}{}`},
	}

	for _, tc := range badBodies {
		t.Run(tc.name, func(t *testing.T) {
			rec := postDigest(h.gw, tc.body, nil)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("got %d (%s), want 400", rec.Code, rec.Body.String())
			}
			var msg map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &msg); err != nil || msg["error"] == "" {
				t.Errorf("expected non-empty JSON error, got %q", rec.Body.String())
			}
		})
	}

	// Wrong HTTP method, path, query params, Content-Encoding, oversized body.
	if rec := serve(h.gw, http.MethodGet, "/image-digest/resolve", nil, nil); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET got %d, want 405", rec.Code)
	}
	if rec := serve(h.gw, http.MethodPost, "/image-digest/other", strings.NewReader(`{}`), nil); rec.Code != http.StatusNotFound {
		t.Errorf("other path got %d, want 404", rec.Code)
	}
	if rec := serve(h.gw, http.MethodPost, "/image-digest/resolve?foo=bar", strings.NewReader(`{"image":"alpine","tag":"3.21"}`), nil); rec.Code != http.StatusBadRequest {
		t.Errorf("query got %d, want 400", rec.Code)
	}
	if rec := postDigest(h.gw, `{"image":"alpine","tag":"3.21"}`, map[string]string{"Content-Encoding": "gzip"}); rec.Code != http.StatusBadRequest {
		t.Errorf("gzip got %d, want 400", rec.Code)
	}
	huge := `{"image":"` + strings.Repeat("a", imageDigestMaxReqBytes+10) + `","tag":"1.0"}`
	if rec := postDigest(h.gw, huge, nil); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("huge body got %d, want 413", rec.Code)
	}
	if h.hits.Load() != 0 {
		t.Fatalf("refused requests hit upstream %d times", h.hits.Load())
	}
}

func TestImageDigestSecurityRefusals(t *testing.T) {
	indexBody, indexDigest := makeOCIIndex(t, [3]string{"linux", "amd64", ""})

	// Private, loopback, link-local metadata, and Tailnet IPs must all be refused.
	for _, ip := range []string{"127.0.0.1", "10.0.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.5"} {
		t.Run("blocked_ip_"+ip, func(t *testing.T) {
			h := newImageDigestTestGateway(t, func(w http.ResponseWriter, r *http.Request) {
				t.Error("blocked IP must not be dialed")
				w.WriteHeader(http.StatusOK)
			}, ip)
			rec := postDigest(h.gw, `{"image":"mcr.microsoft.com/dotnet/runtime","tag":"10.0"}`, nil)
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("ip %s got %d (%s), want 502", ip, rec.Code, rec.Body.String())
			}
		})
	}

	// Token challenge hijack refusals (wrong host, wrong path, elevated scope).
	authCases := []struct {
		name      string
		challenge string
		wantCode  int
	}{
		{"evil realm", `Bearer realm="https://evil.example/token",service="ghcr.io",scope="repository:octo-org/example:pull"`, http.StatusBadGateway},
		{"wrong path", `Bearer realm="https://ghcr.io/other",service="ghcr.io",scope="repository:octo-org/example:pull"`, http.StatusBadGateway},
		{"push scope", `Bearer realm="https://ghcr.io/token",service="ghcr.io",scope="repository:octo-org/example:pull,push"`, http.StatusBadGateway},
		{"other repo scope", `Bearer realm="https://ghcr.io/token",service="ghcr.io",scope="repository:other/repo:pull"`, http.StatusBadGateway},
		{"http scheme", `Bearer realm="http://ghcr.io/token",service="ghcr.io",scope="repository:octo-org/example:pull"`, http.StatusBadGateway},
		{"basic auth", `Basic realm="ghcr.io"`, http.StatusForbidden},
	}
	for _, tc := range authCases {
		t.Run("auth_"+tc.name, func(t *testing.T) {
			h := newImageDigestTestGateway(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v2/octo-org/example/manifests/1.0" {
					t.Errorf("unexpected token call to %s%s", r.Host, r.URL.Path)
				}
				w.Header().Set("WWW-Authenticate", tc.challenge)
				w.WriteHeader(http.StatusUnauthorized)
			}, "198.51.100.10")
			rec := postDigest(h.gw, `{"image":"ghcr.io/octo-org/example","tag":"1.0"}`, nil)
			if rec.Code != tc.wantCode {
				t.Fatalf("got %d (%s), want %d", rec.Code, rec.Body.String(), tc.wantCode)
			}
		})
	}

	// 401 on a registry with no authHost is refused without any token call.
	t.Run("auth_on_mcr_refused", func(t *testing.T) {
		h := newImageDigestTestGateway(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="https://mcr.microsoft.com/token",service="mcr.microsoft.com",scope="repository:dotnet/runtime:pull"`)
			w.WriteHeader(http.StatusUnauthorized)
		}, "198.51.100.10")
		rec := postDigest(h.gw, `{"image":"mcr.microsoft.com/dotnet/runtime","tag":"10.0"}`, nil)
		if rec.Code != http.StatusForbidden || h.hits.Load() != 1 {
			t.Fatalf("got %d hits=%d, want 403 hits=1", rec.Code, h.hits.Load())
		}
	})

	// Redirect refusals.
	redirectCases := []struct {
		name     string
		image    string
		location string
	}{
		{"redirect on ghcr refused", "ghcr.io/octo-org/example", "https://us-central1-docker.pkg.dev/v2/k8s-artifacts-prod/images/pause/manifests/3.10"},
		{"k8s redirect to evil host", "registry.k8s.io/pause", "https://evil.example/v2/k8s-artifacts-prod/images/pause/manifests/3.10"},
		{"k8s redirect wrong path", "registry.k8s.io/pause", "https://us-central1-docker.pkg.dev/v2/other/images/pause/manifests/3.10"},
		{"k8s redirect unexpected query", "registry.k8s.io/pause", "https://us-central1-docker.pkg.dev/v2/k8s-artifacts-prod/images/pause/manifests/3.10?extra=1"},
		{"k8s redirect http downgrade", "registry.k8s.io/pause", "http://us-central1-docker.pkg.dev/v2/k8s-artifacts-prod/images/pause/manifests/3.10"},
		{"k8s redirect chain", "registry.k8s.io/pause", "https://us-central1-docker.pkg.dev/v2/k8s-artifacts-prod/images/pause/manifests/3.10"},
	}
	for _, tc := range redirectCases {
		t.Run("redirect_"+tc.name, func(t *testing.T) {
			h := newImageDigestTestGateway(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Location", tc.location)
				w.WriteHeader(http.StatusTemporaryRedirect)
			}, "198.51.100.10")
			rec := postDigest(h.gw, `{"image":"`+tc.image+`","tag":"3.10"}`, nil)
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("got %d (%s), want 502", rec.Code, rec.Body.String())
			}
		})
	}

	// Digest mismatch, non-sha256 header, invalid media type, oversized manifest, 404.
	t.Run("digest_mismatch", func(t *testing.T) {
		h := newImageDigestTestGateway(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Docker-Content-Digest", "sha256:"+strings.Repeat("0", 64))
			_, _ = w.Write(indexBody)
		}, "198.51.100.10")
		rec := postDigest(h.gw, `{"image":"mcr.microsoft.com/dotnet/runtime","tag":"10.0"}`, nil)
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "mismatch") {
			t.Fatalf("got %d (%s), want 502 mismatch", rec.Code, rec.Body.String())
		}
	})
	t.Run("invalid_digest_header", func(t *testing.T) {
		h := newImageDigestTestGateway(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Docker-Content-Digest", "md5:1234")
			_, _ = w.Write(indexBody)
		}, "198.51.100.10")
		rec := postDigest(h.gw, `{"image":"mcr.microsoft.com/dotnet/runtime","tag":"10.0"}`, nil)
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("got %d (%s), want 502", rec.Code, rec.Body.String())
		}
	})
	t.Run("invalid_media_type", func(t *testing.T) {
		h := newImageDigestTestGateway(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `{"mediaType":"text/html"}`)
		}, "198.51.100.10")
		rec := postDigest(h.gw, `{"image":"mcr.microsoft.com/dotnet/runtime","tag":"10.0"}`, nil)
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("got %d (%s), want 502", rec.Code, rec.Body.String())
		}
	})
	t.Run("oversized_manifest", func(t *testing.T) {
		big := bytes.Repeat([]byte(" "), imageDigestMaxManifestBytes+16)
		h := newImageDigestTestGateway(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(big)
		}, "198.51.100.10")
		rec := postDigest(h.gw, `{"image":"mcr.microsoft.com/dotnet/runtime","tag":"10.0"}`, nil)
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "2 MiB") {
			t.Fatalf("got %d (%s), want 502 size limit", rec.Code, rec.Body.String())
		}
	})
	t.Run("not_found", func(t *testing.T) {
		h := newImageDigestTestGateway(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		}, "198.51.100.10")
		rec := postDigest(h.gw, `{"image":"mcr.microsoft.com/dotnet/runtime","tag":"missing"}`, nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("got %d (%s), want 404", rec.Code, rec.Body.String())
		}
	})

	// Rate limit returns 429 after burst is exhausted.
	t.Run("rate_limit", func(t *testing.T) {
		h := newImageDigestTestGateway(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Docker-Content-Digest", indexDigest)
			_, _ = w.Write(indexBody)
		}, "198.51.100.10")
		fixed := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		h.gw.digest.now = func() time.Time { return fixed }
		h.gw.digest.lastRef = fixed
		for i := 0; i < imageDigestRateBurst; i++ {
			tag := "v" + strings.Repeat("1", i+1)
			rec := postDigest(h.gw, `{"image":"mcr.microsoft.com/dotnet/runtime","tag":"`+tag+`"}`, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("req %d got %d (%s), want 200", i, rec.Code, rec.Body.String())
			}
		}
		rec := postDigest(h.gw, `{"image":"mcr.microsoft.com/dotnet/runtime","tag":"overflow"}`, nil)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("overflow got %d (%s), want 429", rec.Code, rec.Body.String())
		}
	})
}
