package credgateway

import (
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
	"net"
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
	publicGitHubIP = "203.0.113.7"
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

type githubAppHarness struct {
	app      *githubApp
	github   *fakeGitHub
	clock    *fakeClock
	lookupIP string
}

func newGitHubAppHarness(t *testing.T) *githubAppHarness {
	t.Helper()
	return newGitHubAppHarnessWithKey(t, testKeyB64())
}

func newGitHubAppHarnessWithKey(t *testing.T, key string) *githubAppHarness {
	t.Helper()
	clock := newFakeClock()
	git := newFakeGitHub(t, clock)
	h := &githubAppHarness{github: git, clock: clock, lookupIP: publicGitHubIP}
	pool := x509.NewCertPool()
	pool.AddCert(git.srv.Certificate())
	gw, err := New(&Config{DialTimeoutSeconds: 2}, nil)
	if err != nil {
		t.Fatal(err)
	}
	gw.LookupNetIP = func(_ context.Context, _, host string) ([]netip.Addr, error) {
		if host != "api.github.com" {
			t.Errorf("unexpected GitHub lookup: %s", host)
		}
		return []netip.Addr{netip.MustParseAddr(h.lookupIP)}, nil
	}
	gw.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, git.srv.Listener.Addr().String())
	}
	app, err := newGitHubApp(testAppID, testInstallationID, key)
	if err != nil {
		t.Fatal(err)
	}
	app.now = clock.Now
	client := gw.githubAppClient(&tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool, ServerName: "example.com"})
	t.Cleanup(client.CloseIdleConnections)
	app.attach(client)
	h.app = app
	return h
}

func (h *githubAppHarness) token(owner, repo string) (string, error) {
	token, _, err := h.app.token(context.Background(), owner, repo)
	return token, err
}

func (h *githubAppHarness) mustToken(t *testing.T, owner, repo string) string {
	t.Helper()
	token, err := h.token(owner, repo)
	if err != nil || token == "" {
		t.Fatalf("worker token for %s/%s missing: %v", owner, repo, err)
	}
	return token
}

// assertNoAppSecrets checks the App's errors without logging secret material on failure.
func (h *githubAppHarness) assertNoAppSecrets(t *testing.T, message string, extra ...string) {
	t.Helper()
	secrets := append(h.github.issuedTokens(), h.github.jwtsSeen()...)
	secrets = append(secrets, testKeyB64(), pkcs1PEM(testKey(0)))
	for _, secret := range append(secrets, extra...) {
		if secret != "" && strings.Contains(message, secret) {
			t.Fatal("GitHub App result leaked a secret")
		}
	}
}
