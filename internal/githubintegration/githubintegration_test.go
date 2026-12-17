package githubintegration

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func testKey(t *testing.T, bits int) (*rsa.PrivateKey, []byte) {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatal(err)
	}
	return k, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)})
}

func TestParsePrivateKey(t *testing.T) {
	k, pkcs1 := testKey(t, 2048)
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	pkcs8 := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	for name, raw := range map[string][]byte{"pkcs1": pkcs1, "pkcs8": pkcs8, "padded": append(append([]byte("\n "), pkcs1...), "\n\n"...)} {
		key, err := ParsePrivateKey(raw)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if strings.Contains(fmt.Sprintf("%v %+v %#v %s", key, key, key, key), "MII") {
			t.Fatalf("%s: formatting leaks key material", name)
		}
	}
	_, small := testKey(t, 1024)
	for name, raw := range map[string][]byte{
		"empty": nil, "garbage": []byte("secret-garbage"), "small": small,
		"two keys":  append(append([]byte{}, pkcs1...), pkcs1...),
		"trailing":  append(append([]byte{}, pkcs1...), "leftover-text"...),
		"oversize":  append(append([]byte{}, pkcs1...), []byte(strings.Repeat(" ", MaxPrivateKeyBytes))...),
		"encrypted": pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Headers: map[string]string{"Proc-Type": "4,ENCRYPTED"}, Bytes: []byte("x")}),
		"cert":      pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("x")}),
	} {
		_, err := ParsePrivateKey(raw)
		if !errors.Is(err, ErrInvalidPrivateKey) {
			t.Fatalf("%s accepted or wrong error: %v", name, err)
		}
		for _, leak := range []string{"secret-garbage", "leftover-text", "asn1", "x509"} {
			if strings.Contains(err.Error(), leak) {
				t.Fatalf("%s: error leaks %q", name, leak)
			}
		}
	}
}

func TestReadBoundedRejectsOversize(t *testing.T) {
	if _, err := ReadBounded(strings.NewReader(strings.Repeat("A", MaxPrivateKeyBytes+1))); err == nil || strings.Contains(err.Error(), "AAAA") {
		t.Fatalf("oversize accepted or echoed: %v", err)
	}
	if raw, err := ReadBounded(strings.NewReader(strings.Repeat("A", MaxPrivateKeyBytes))); err != nil || len(raw) != MaxPrivateKeyBytes {
		t.Fatalf("exactly 64 KiB must be accepted: %v", err)
	}
}

func TestAppJWT(t *testing.T) {
	k, raw := testKey(t, 2048)
	key, _ := ParsePrivateKey(raw)
	now := time.Unix(1_800_000_000, 0)
	tok, err := key.AppJWT("123456", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := key.AppJWT("abc", now); err == nil {
		t.Fatal("non-numeric app id signed")
	}
	if err := verifyJWT(tok, &k.PublicKey, "123456", now); err != nil {
		t.Fatal(err)
	}
}

func verifyJWT(tok string, pub *rsa.PublicKey, appID string, now time.Time) error {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return errors.New("not a JWT")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return err
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig); err != nil {
		return err
	}
	hdr, _ := base64.RawURLEncoding.DecodeString(parts[0])
	body, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var h map[string]string
	var c struct {
		Iat, Exp int64
		Iss      string
	}
	if json.Unmarshal(hdr, &h) != nil || h["alg"] != "RS256" || json.Unmarshal(body, &c) != nil {
		return errors.New("bad header or claims")
	}
	if c.Iss != appID || c.Iat != now.Unix()-60 || c.Exp-now.Unix() != 540 || c.Exp-now.Unix() >= 600 {
		return fmt.Errorf("bad claims %+v", c)
	}
	return nil
}

type fakeGitHub struct {
	mu            sync.Mutex
	appID         int64
	pub           *rsa.PublicKey
	installations []map[string]any
	methods       []string
	paths         []string
	override      func(w http.ResponseWriter, r *http.Request) bool
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.methods = append(f.methods, r.Method)
	f.paths = append(f.paths, r.URL.Path)
	f.mu.Unlock()
	if f.override != nil && f.override(w, r) {
		return
	}
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if err := verifyJWT(tok, f.pub, fmt.Sprint(f.appID), time.Unix(1_800_000_000, 0)); err != nil {
		http.Error(w, `{"message":"A JSON web token could not be decoded"}`, http.StatusUnauthorized)
		return
	}
	if r.Header.Get("Accept") != "application/vnd.github+json" || r.Header.Get("X-GitHub-Api-Version") == "" {
		http.Error(w, "headers", http.StatusBadRequest)
		return
	}
	switch r.URL.Path {
	case "/app":
		_ = json.NewEncoder(w).Encode(map[string]any{"id": f.appID, "slug": "factory-import", "name": "Factory import", "owner": map[string]any{"login": "acme"}})
	case "/app/installations":
		if r.URL.Query().Get("per_page") != "100" {
			http.Error(w, "per_page", http.StatusBadRequest)
			return
		}
		var page int
		fmt.Sscan(r.URL.Query().Get("page"), &page)
		lo, hi := (page-1)*100, page*100
		if lo > len(f.installations) {
			lo = len(f.installations)
		}
		if hi > len(f.installations) {
			hi = len(f.installations)
		}
		_ = json.NewEncoder(w).Encode(f.installations[lo:hi])
	default:
		http.NotFound(w, r)
	}
}

func installationJSON(id int64, appID int64, login, selection string, perms map[string]string, suspended bool) map[string]any {
	m := map[string]any{"id": id, "app_id": appID, "account": map[string]any{"login": login, "type": "Organization"}, "repository_selection": selection, "permissions": perms, "suspended_at": nil}
	if suspended {
		m["suspended_at"] = "2026-01-01T00:00:00Z"
	}
	return m
}

func startFake(t *testing.T, f *fakeGitHub) *Client {
	t.Helper()
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	return NewClientForTesting(srv.URL, srv.Client(), func() time.Time { return time.Unix(1_800_000_000, 0) })
}

func TestDiscoveryAgainstFakeGitHub(t *testing.T) {
	k, raw := testKey(t, 2048)
	key, _ := ParsePrivateKey(raw)
	f := &fakeGitHub{appID: 4242, pub: &k.PublicKey}
	read := map[string]string{"contents": "read", "metadata": "read"}
	// 250 installations force three pages; the usable one is on the last page.
	for i := 0; i < 249; i++ {
		f.installations = append(f.installations, installationJSON(int64(1000+i), 4242, fmt.Sprintf("user%03d", i), "all", read, false))
	}
	f.installations = append(f.installations, installationJSON(7, 4242, "zeta", "selected", read, false))
	f.installations = append(f.installations, installationJSON(9, 9999, "other-app", "selected", read, false)) // foreign app: ignored
	c := startFake(t, f)
	app, err := c.VerifyApp(context.Background(), "4242", key)
	if err != nil || app.ID != 4242 || app.Slug != "factory-import" || app.OwnerLogin != "acme" {
		t.Fatalf("verify: %+v %v", app, err)
	}
	all, err := c.ListInstallations(context.Background(), "4242", key)
	if err != nil || len(all) != 250 {
		t.Fatalf("pagination: %d %v", len(all), err)
	}
	chosen, err := SelectInstallation(all, "", 0)
	if err != nil || chosen.ID != 7 || chosen.AccountLogin != "zeta" {
		t.Fatalf("single eligible installation must be auto-selected: %+v %v", chosen, err)
	}
	for _, m := range f.methods {
		if m != http.MethodGet {
			t.Fatalf("discovery issued %s; only GET is allowed", m)
		}
	}
	for _, p := range f.paths {
		if p != "/app" && p != "/app/installations" {
			t.Fatalf("unexpected path %s", p)
		}
	}
	if len(f.paths) != 4 {
		t.Fatalf("expected /app plus three installation pages, got %v", f.paths)
	}
}

func TestDiscoveryFailuresAreGenericAndSafe(t *testing.T) {
	k, raw := testKey(t, 2048)
	key, _ := ParsePrivateKey(raw)
	_, otherRaw := testKey(t, 2048)
	otherKey, _ := ParsePrivateKey(otherRaw)

	f := &fakeGitHub{appID: 4242, pub: &k.PublicKey}
	c := startFake(t, f)
	_, err := c.VerifyApp(context.Background(), "4242", otherKey)
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("wrong key must be rejected as 401: %v", err)
	}
	if strings.Contains(err.Error(), "JSON web token") {
		t.Fatalf("GitHub response body echoed: %v", err)
	}
	if _, err := c.VerifyApp(context.Background(), "1", key); err == nil {
		t.Fatal("wrong app id accepted")
	}

	// A server reporting a different app id than asked.
	f2 := &fakeGitHub{appID: 4242, pub: &k.PublicKey, override: func(w http.ResponseWriter, r *http.Request) bool {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 77, "slug": "x"})
		return true
	}}
	if _, err := startFake(t, f2).VerifyApp(context.Background(), "4242", key); err == nil {
		t.Fatal("mismatched app id in response accepted")
	}

	// Redirects are never followed (a redirect target could be an attacker-controlled host).
	hits := 0
	trap := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer trap.Close()
	f3 := &fakeGitHub{appID: 4242, pub: &k.PublicKey, override: func(w http.ResponseWriter, r *http.Request) bool {
		http.Redirect(w, r, trap.URL+"/steal", http.StatusFound)
		return true
	}}
	_, err = startFake(t, f3).VerifyApp(context.Background(), "4242", key)
	if err == nil || hits != 0 || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("redirect followed or accepted: hits=%d err=%v", hits, err)
	}

	// Non-JSON, oversize and server errors.
	for name, h := range map[string]func(http.ResponseWriter, *http.Request) bool{
		"html": func(w http.ResponseWriter, r *http.Request) bool {
			fmt.Fprint(w, "<html>secret-page</html>")
			return true
		},
		"huge": func(w http.ResponseWriter, r *http.Request) bool {
			fmt.Fprint(w, strings.Repeat(" ", maxResponseBytes+10))
			return true
		},
		"500":      func(w http.ResponseWriter, r *http.Request) bool { http.Error(w, "secret-body", 500); return true },
		"429":      func(w http.ResponseWriter, r *http.Request) bool { http.Error(w, "secret-body", 429); return true },
		"404":      func(w http.ResponseWriter, r *http.Request) bool { http.Error(w, "secret-body", 404); return true },
		"truncate": func(w http.ResponseWriter, r *http.Request) bool { fmt.Fprint(w, `{"id":`); return true },
	} {
		_, err := startFake(t, &fakeGitHub{appID: 4242, pub: &k.PublicKey, override: h}).VerifyApp(context.Background(), "4242", key)
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("%s: %v", name, err)
		}
	}

	// A TLS endpoint the client does not trust is a network/TLS failure, without URL or detail.
	untrusted := httptest.NewTLSServer(f)
	defer untrusted.Close()
	_, err = NewClientForTesting(untrusted.URL, &http.Client{}, nil).VerifyApp(context.Background(), "4242", key)
	if err == nil || strings.Contains(err.Error(), untrusted.URL) {
		t.Fatalf("untrusted TLS accepted or URL echoed: %v", err)
	}

	// Cancellation surfaces as the context error.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.VerifyApp(ctx, "4242", key); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}

	// More than 1000 installations is refused rather than silently truncated.
	big := &fakeGitHub{appID: 4242, pub: &k.PublicKey}
	for i := 0; i < 1000; i++ {
		big.installations = append(big.installations, installationJSON(int64(i+1), 4242, fmt.Sprintf("u%d", i), "all", nil, false))
	}
	if _, err := startFake(t, big).ListInstallations(context.Background(), "4242", key); err == nil {
		t.Fatal("unbounded pagination")
	}
}

func TestProductionClientIsFixedToGitHub(t *testing.T) {
	c := NewClient()
	if c.base.String() != "https://api.github.com" {
		t.Fatalf("production endpoint: %s", c.base)
	}
}

func TestEligibilityAndSelection(t *testing.T) {
	read := map[string]string{"contents": "read", "metadata": "read"}
	mk := func(id int64, login, sel string, perms map[string]string, suspended bool) Installation {
		return Installation{ID: id, AccountLogin: login, AccountType: "Organization", RepositorySelection: sel, Permissions: perms, Suspended: suspended}
	}
	good := mk(1, "Acme", "selected", read, false)
	bad := map[string]Installation{
		"all repos":     mk(2, "all-co", "all", read, false),
		"suspended":     mk(3, "sus-co", "selected", read, true),
		"no contents":   mk(4, "nc-co", "selected", map[string]string{"metadata": "read"}, false),
		"contents none": mk(5, "n-co", "selected", map[string]string{"contents": "none", "metadata": "read"}, false),
	}
	if err := good.Eligible(); err != nil || len(good.Warnings()) != 0 {
		t.Fatal(err)
	}
	// Contents write and unrelated extra grants are accepted (the gateway reduces tokens to Contents: read) but warned about.
	for name, perms := range map[string]map[string]string{
		"contents write": {"contents": "write", "metadata": "read"},
		"extra grants":   {"contents": "read", "pull_requests": "write", "administration": "admin", "issues": "read"},
	} {
		broad := mk(70, "broad-co", "selected", perms, false)
		if err := broad.Eligible(); err != nil {
			t.Fatalf("%s must stay eligible: %v", name, err)
		}
		w := broad.Warnings()
		if len(w) != 1 || !strings.Contains(w[0], "read-only App is recommended") || strings.Contains(w[0], "issues") {
			t.Fatalf("%s warnings: %v", name, w)
		}
	}
	var all []Installation
	for name, inst := range bad {
		if inst.Eligible() == nil {
			t.Fatalf("%s accepted", name)
		}
		all = append(all, inst)
	}
	// Only ineligible installations: explicit error, never a silent fallback.
	if _, err := SelectInstallation(all, "", 0); err == nil || !strings.Contains(err.Error(), "no installation is usable") {
		t.Fatalf("ineligible-only: %v", err)
	}
	if _, err := SelectInstallation(nil, "", 0); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("empty: %v", err)
	}
	// Explicitly choosing an ineligible account names the reason.
	if _, err := SelectInstallation(append(all, good), "ALL-CO", 0); err == nil || !strings.Contains(err.Error(), "all repositories") {
		t.Fatalf("explicit ineligible: %v", err)
	}
	// One eligible among ineligible is auto-selected; account match is case-insensitive.
	all = append(all, good)
	if got, err := SelectInstallation(all, "", 0); err != nil || got.ID != 1 {
		t.Fatalf("auto select: %+v %v", got, err)
	}
	if got, err := SelectInstallation(all, "acme", 0); err != nil || got.ID != 1 {
		t.Fatalf("by account: %+v %v", got, err)
	}
	if got, err := SelectInstallation(all, "", 1); err != nil || got.ID != 1 {
		t.Fatalf("by id: %+v %v", got, err)
	}
	if _, err := SelectInstallation(all, "nobody", 0); err == nil {
		t.Fatal("unknown account accepted")
	}
	if _, err := SelectInstallation(all, "acme", 1); err == nil {
		t.Fatal("account and id together accepted")
	}
	// Two eligible installations are ambiguous and list accounts only.
	two := append(all, mk(10, "beta", "selected", read, false))
	_, err := SelectInstallation(two, "", 0)
	var amb *AmbiguousError
	if !errors.As(err, &amb) || len(amb.Accounts) != 2 || strings.Contains(err.Error(), "10") {
		t.Fatalf("ambiguity: %v", err)
	}
}
