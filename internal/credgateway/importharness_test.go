package credgateway

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testAppID          = "123456"
	testInstallationID = "7890123"
	// publicGitHubIP is what DNS "returns" for api.github.com in the harness.
	publicGitHubIP = "140.82.112.5"
)

var (
	testKeyOnce sync.Once
	testKeys    [2]*rsa.PrivateKey
)

// testKey returns one of two stable RSA-2048 keys (index 1 is a different, "wrong" key).
func testKey(i int) *rsa.PrivateKey {
	testKeyOnce.Do(func() {
		for n := range testKeys {
			k, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				panic(err)
			}
			testKeys[n] = k
		}
	})
	return testKeys[i]
}

func rsaGenerate(bits int) (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, bits) }

func pkcs1PEM(k *rsa.PrivateKey) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
}

func pkcs8PEM(k any) string {
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		panic(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

func b64str(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// testKeyB64 is the dotenv-safe form of the App key: base64 of the PKCS#1 PEM.
func testKeyB64() string { return b64str(pkcs1PEM(testKey(0))) }

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// verifyJWT checks the App JWT exactly as GitHub would: RS256 over header.payload, iss, a short validity window.
func (f *fakeGitHub) verifyJWT(tok string) string {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return "malformed jwt"
	}
	hdr, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || string(hdr) != `{"alg":"RS256","typ":"JWT"}` {
		return "bad jwt header"
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return "bad jwt signature encoding"
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(f.pub, crypto.SHA256, sum[:], sig); err != nil {
		return "jwt signature does not verify"
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "bad jwt payload encoding"
	}
	var claims struct {
		Iss string `json:"iss"`
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
	}
	if err := json.Unmarshal(raw, &claims); err != nil {
		return "bad jwt claims"
	}
	now := f.clock.Now().Unix()
	switch {
	case claims.Iss != testAppID:
		return "wrong iss"
	case claims.Iat > now || now-claims.Iat > 300:
		return "iat outside the allowed window"
	case claims.Exp <= now || claims.Exp-now > 600:
		return "exp outside the allowed window"
	}
	return ""
}

// importHarness runs the migration route end to end: gateway -> fake GitHub (token) and fake Forgejo (import).
type importHarness struct {
	t         *testing.T
	gw        *Gateway
	app       *githubApp
	github    *fakeGitHub
	clock     *fakeClock
	forgejo   *seen
	audit     *bytes.Buffer
	githubIP  string
	forgejoIP string

	mu     sync.Mutex
	bodies [][]byte
}

// migrationEnvNames are every environment variable of the migration route.
var migrationEnvNames = []string{
	"AITOWN_FORGEJO_IMPORT_TOKEN", "AITOWN_IMPORT_GITHUB_APP_ID", "AITOWN_IMPORT_GITHUB_INSTALLATION_ID",
	"AITOWN_IMPORT_GITHUB_APP_PRIVATE_KEY", "AITOWN_FORGEJO_IMPORT_ORG",
}

func migrationEnv() map[string]string {
	return map[string]string{
		"FORGEJO_UP":                           "https://forgejo.example.com",
		"AITOWN_FORGEJO_IMPORT_TOKEN":          importerToken,
		"AITOWN_IMPORT_GITHUB_APP_ID":          testAppID,
		"AITOWN_IMPORT_GITHUB_INSTALLATION_ID": testInstallationID,
		"AITOWN_IMPORT_GITHUB_APP_PRIVATE_KEY": testKeyB64(),
		"AITOWN_FORGEJO_IMPORT_ORG":            importOrg,
		"OPENAI_API_KEY":                       openaiKey,
	}
}

func migrationRoute() Route {
	return Route{
		Name: "forgejo-import", UpstreamEnv: "FORGEJO_UP", CredentialEnv: "AITOWN_FORGEJO_IMPORT_TOKEN", Inject: InjectToken,
		Migration: &Migration{
			GitHubApp: GitHubApp{
				AppIDEnv: "AITOWN_IMPORT_GITHUB_APP_ID", InstallationIDEnv: "AITOWN_IMPORT_GITHUB_INSTALLATION_ID",
				PrivateKeyEnv: "AITOWN_IMPORT_GITHUB_APP_PRIVATE_KEY",
			},
			OrganizationEnv: "AITOWN_FORGEJO_IMPORT_ORG",
		},
	}
}

func newImportHarness(t *testing.T, upstream http.HandlerFunc, env map[string]string, forgejoIP string, tweak func(*Route)) *importHarness {
	t.Helper()
	h := &importHarness{t: t, forgejo: &seen{}, clock: newFakeClock(), githubIP: publicGitHubIP, forgejoIP: forgejoIP}
	h.github = newFakeGitHub(t, h.clock)
	forgejo := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.bodies = append(h.bodies, b)
		h.mu.Unlock()
		// The recorded body is handed back to the upstream handler, which may read it too.
		r.Body = io.NopCloser(bytes.NewReader(b))
		h.forgejo.add(r.Clone(context.Background()))
		upstream(w, r)
	}))
	t.Cleanup(forgejo.Close)

	mr := migrationRoute()
	if tweak != nil {
		tweak(&mr)
	}
	cfg := &Config{Routes: []Route{
		{Name: "openai", Upstream: "https://example.com", CredentialEnv: "OPENAI_API_KEY", Inject: InjectBearer},
		mr,
	}}
	if err := cfg.Resolve(func(k string) string { return env[k] }); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(forgejo.Certificate())
	// Both fake servers present the httptest certificate (valid for example.com), so verification is pinned to
	// that name; the Host header the fake GitHub sees is still the real api.github.com.
	gw, err := New(cfg, &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12, ServerName: "example.com"})
	if err != nil {
		t.Fatal(err)
	}
	gw.LookupNetIP = func(_ context.Context, _, host string) ([]netip.Addr, error) {
		if host == "api.github.com" {
			return []netip.Addr{netip.MustParseAddr(h.githubIP)}, nil
		}
		return []netip.Addr{netip.MustParseAddr(h.forgejoIP)}, nil
	}
	gw.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		target := forgejo.Listener.Addr().String()
		if strings.HasPrefix(addr, h.githubIP+":") {
			target = h.github.srv.Listener.Addr().String()
		}
		var d net.Dialer
		return d.DialContext(ctx, network, target)
	}
	h.audit = &bytes.Buffer{}
	gw.Audit = h.audit
	h.gw = gw
	if m := gw.routes["forgejo-import"].Migration; m != nil && m.app != nil {
		h.app = m.app
		h.app.now = h.clock.Now
	}
	return h
}

// newMigrationGateway is the original helper shape, now backed by the full harness.
func newMigrationGateway(t *testing.T, upstream http.HandlerFunc, env map[string]string, upstreamIP string, tweak func(*Route)) (*Gateway, *seen, *bytes.Buffer, *[][]byte) {
	t.Helper()
	h := newImportHarness(t, upstream, env, upstreamIP, tweak)
	return h.gw, h.forgejo, h.audit, &h.bodies
}

func (h *importHarness) post(body string) *httptest.ResponseRecorder {
	return serve(h.gw, http.MethodPost, migratePath, strings.NewReader(body), jsonHdr)
}

func (h *importHarness) importRepo(owner, repo string) *httptest.ResponseRecorder {
	return h.post(`{"clone_addr":"https://github.com/` + owner + `/` + repo + `.git","repo_name":"` + repo + `"}`)
}

// sentBodies are the bodies Forgejo received.
func (h *importHarness) sentBodies() [][]byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([][]byte(nil), h.bodies...)
}

// lastToken is the clone password of the last migration Forgejo received.
func (h *importHarness) lastToken() string {
	b := h.sentBodies()
	if len(b) == 0 {
		h.t.Fatal("forgejo saw no request")
	}
	var sent migrationRequest
	if err := json.Unmarshal(b[len(b)-1], &sent); err != nil {
		h.t.Fatal(err)
	}
	return sent.AuthPassword
}

// integration calls GET /integration (or POST /refresh) and decodes the status.
func (h *importHarness) integration(method string) *IntegrationStatus {
	h.t.Helper()
	rec := h.integrationRaw(method)
	if rec.Code != http.StatusOK {
		h.t.Fatalf("%s integration: %d %s", method, rec.Code, rec.Body)
	}
	var st IntegrationStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		h.t.Fatalf("integration body %q: %v", rec.Body, err)
	}
	return &st
}

func (h *importHarness) integrationRaw(method string) *httptest.ResponseRecorder {
	if method == http.MethodPost {
		return serve(h.gw, http.MethodPost, "/forgejo-import/refresh", nil, nil)
	}
	return serve(h.gw, http.MethodGet, "/forgejo-import/integration", nil, nil)
}
