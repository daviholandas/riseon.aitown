package credgateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	importerToken = "fj-importer-token-0123456789abcdef"
	githubToken   = "github_pat_11ABC+/def=ghi_0123456789"
	importOrg     = "imported"
	validBody     = `{"clone_addr":"https://github.com/acme/widget.git","repo_name":"widget","private":true,"mirror":false,"service":"git"}`
)

func migrationEnv() map[string]string {
	return map[string]string{
		"FORGEJO_UP":                        "https://forgejo.example.com",
		"AITOWN_FORGEJO_IMPORT_TOKEN":       importerToken,
		"AITOWN_IMPORT_GITHUB_TOKEN":        githubToken,
		"AITOWN_IMPORT_GITHUB_REPOSITORIES": "acme/widget, acme/gadget.v2\nother/Repo_1",
		"AITOWN_FORGEJO_IMPORT_ORG":         importOrg,
		"OPENAI_API_KEY":                    openaiKey,
	}
}

func migrationRoute() Route {
	return Route{
		Name: "forgejo-import", UpstreamEnv: "FORGEJO_UP", CredentialEnv: "AITOWN_FORGEJO_IMPORT_TOKEN", Inject: InjectToken,
		Migration: &Migration{
			GitHubTokenEnv: "AITOWN_IMPORT_GITHUB_TOKEN", RepositoriesEnv: "AITOWN_IMPORT_GITHUB_REPOSITORIES",
			OrganizationEnv: "AITOWN_FORGEJO_IMPORT_ORG",
		},
	}
}

func newMigrationGateway(t *testing.T, upstream http.HandlerFunc, env map[string]string, upstreamIP string, tweak func(*Route)) (*Gateway, *seen, *bytes.Buffer, *[][]byte) {
	t.Helper()
	s := &seen{}
	var bodies [][]byte
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, b)
		s.add(r.Clone(context.Background()))
		upstream(w, r)
	}))
	t.Cleanup(srv.Close)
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
	return gw, s, audit, &bodies
}

var jsonHdr = map[string]string{"Content-Type": "application/json"}

const migratePath = "/forgejo-import/api/v1/repos/migrate"

func TestMigrationInjectsSourceCredentialsAndDropsCallerInput(t *testing.T) {
	gw, s, audit, bodies := newMigrationGateway(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":7,"full_name":"imported/widget"}`)
	}, migrationEnv(), "203.0.113.7", nil)

	rec := serve(gw, http.MethodPost, migratePath, strings.NewReader(validBody), map[string]string{
		"Content-Type": "application/json; charset=utf-8", "Authorization": "Bearer aitown-credential-gateway",
		"Sudo": "admin", "X-Webauth-User": "admin", "Cookie": "i_like_gitea=x", "X-Forwarded-For": "1.2.3.4", "X-Custom": "y",
	})
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), "imported/widget") {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
	got := s.last(t)
	if got.Method != http.MethodPost || got.URL.Path != "/api/v1/repos/migrate" || got.URL.RawQuery != "" || got.Host != "forgejo.example.com" {
		t.Fatalf("upstream request %s %s?%s host %s", got.Method, got.URL.Path, got.URL.RawQuery, got.Host)
	}
	if a := got.Header.Get("Authorization"); a != "token "+importerToken {
		t.Fatalf("authorization %q", a)
	}
	for _, h := range []string{"Sudo", "X-Webauth-User", "Cookie", "X-Forwarded-For", "X-Custom", "X-Api-Key"} {
		if got.Header.Get(h) != "" {
			t.Errorf("caller header %s reached Forgejo", h)
		}
	}
	if got.Header.Get("Content-Type") != "application/json" {
		t.Errorf("content-type %q", got.Header.Get("Content-Type"))
	}
	var sent map[string]any
	if err := json.Unmarshal((*bodies)[0], &sent); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"clone_addr": "https://github.com/acme/widget.git", "auth_username": "x-access-token", "auth_password": githubToken,
		"repo_owner": importOrg, "repo_name": "widget", "service": "git", "mirror": false, "private": true,
	}
	if len(sent) != len(want) {
		t.Fatalf("upstream body fields %v", sent)
	}
	for k, v := range want {
		if sent[k] != v {
			t.Errorf("upstream %s = %v, want %v", k, sent[k], v)
		}
	}
	if strings.Contains(audit.String(), githubToken) || strings.Contains(audit.String(), importerToken) {
		t.Fatalf("audit leaks a token: %s", audit.String())
	}
	if !strings.Contains(audit.String(), "migrate acme/widget to "+importOrg) {
		t.Errorf("audit note missing: %s", audit.String())
	}
}

func TestMigrationNormalizesOptionalFieldsAndAcceptsBareCloneURL(t *testing.T) {
	gw, _, _, bodies := newMigrationGateway(t, func(http.ResponseWriter, *http.Request) {}, migrationEnv(), "203.0.113.7", nil)
	for _, body := range []string{
		`{"clone_addr":"https://github.com/acme/widget","repo_name":"widget"}`,
		`{"clone_addr":"https://github.com/acme/widget.git","repo_name":"widget","repo_owner":"imported"}`,
	} {
		if rec := serve(gw, http.MethodPost, migratePath, strings.NewReader(body), jsonHdr); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	for _, b := range *bodies {
		var sent migrationRequest
		if err := json.Unmarshal(b, &sent); err != nil || sent.CloneAddr != "https://github.com/acme/widget.git" ||
			!sent.Private || sent.Mirror || sent.Service != "git" || sent.RepoOwner != importOrg {
			t.Fatalf("not normalized: %s", b)
		}
	}
	// Dotted repository names are part of the exact allowlist.
	ok := `{"clone_addr":"https://github.com/acme/gadget.v2.git","repo_name":"gadget.v2"}`
	if rec := serve(gw, http.MethodPost, migratePath, strings.NewReader(ok), jsonHdr); rec.Code != http.StatusOK {
		t.Fatalf("dotted repo: %d %s", rec.Code, rec.Body.String())
	}
}

func TestMigrationRejectsInvalidRequestsWithoutReachingForgejo(t *testing.T) {
	gw, s, audit, _ := newMigrationGateway(t, func(http.ResponseWriter, *http.Request) {}, migrationEnv(), "203.0.113.7", nil)
	body := func(clone, name string) string {
		return `{"clone_addr":"` + clone + `","repo_name":"` + name + `"}`
	}
	huge := `{"clone_addr":"https://github.com/acme/widget.git","repo_name":"widget","x":"` + strings.Repeat("a", 20<<10) + `"}`
	cases := []struct {
		name, method, target, body, ctype string
		want                              int
	}{
		{"get", http.MethodGet, migratePath, "", "", http.StatusMethodNotAllowed},
		{"head", http.MethodHead, migratePath, "", "", http.StatusMethodNotAllowed},
		{"put", http.MethodPut, migratePath, validBody, "application/json", http.StatusMethodNotAllowed},
		{"other forgejo path", http.MethodPost, "/forgejo-import/api/v1/user/repos", validBody, "application/json", http.StatusNotFound},
		{"admin path", http.MethodPost, "/forgejo-import/api/v1/admin/users", validBody, "application/json", http.StatusNotFound},
		{"trailing slash", http.MethodPost, migratePath + "/", validBody, "application/json", http.StatusNotFound},
		{"double slash", http.MethodPost, "/forgejo-import//api/v1/repos/migrate", validBody, "application/json", http.StatusNotFound},
		{"traversal", http.MethodPost, "/forgejo-import/api/v1/repos/../repos/migrate", validBody, "application/json", http.StatusNotFound},
		{"caller query", http.MethodPost, migratePath + "?sudo=admin", validBody, "application/json", http.StatusBadRequest},
		{"empty query marker", http.MethodPost, migratePath + "?", validBody, "application/json", http.StatusBadRequest},
		{"no content type", http.MethodPost, migratePath, validBody, "", http.StatusUnsupportedMediaType},
		{"form content type", http.MethodPost, migratePath, validBody, "application/x-www-form-urlencoded", http.StatusUnsupportedMediaType},
		{"oversized", http.MethodPost, migratePath, huge, "application/json", http.StatusRequestEntityTooLarge},
		{"not json", http.MethodPost, migratePath, `clone_addr=x`, "application/json", http.StatusBadRequest},
		{"array", http.MethodPost, migratePath, `[]`, "application/json", http.StatusBadRequest},
		{"empty", http.MethodPost, migratePath, ``, "application/json", http.StatusBadRequest},
		{"trailing data", http.MethodPost, migratePath, validBody + `{}`, "application/json", http.StatusBadRequest},
		{"duplicate key", http.MethodPost, migratePath, `{"clone_addr":"https://github.com/acme/widget.git","clone_addr":"https://github.com/acme/other.git","repo_name":"widget"}`, "application/json", http.StatusBadRequest},
		{"caller auth_password", http.MethodPost, migratePath, `{"clone_addr":"https://github.com/acme/widget.git","repo_name":"widget","auth_password":"caller-token-123456"}`, "application/json", http.StatusForbidden},
		{"caller auth_username", http.MethodPost, migratePath, `{"clone_addr":"https://github.com/acme/widget.git","repo_name":"widget","auth_username":"u"}`, "application/json", http.StatusForbidden},
		{"caller auth_token", http.MethodPost, migratePath, `{"clone_addr":"https://github.com/acme/widget.git","repo_name":"widget","auth_token":"caller-token-123456"}`, "application/json", http.StatusForbidden},
		{"unknown uid", http.MethodPost, migratePath, `{"clone_addr":"https://github.com/acme/widget.git","repo_name":"widget","uid":1}`, "application/json", http.StatusBadRequest},
		{"unknown lfs", http.MethodPost, migratePath, `{"clone_addr":"https://github.com/acme/widget.git","repo_name":"widget","lfs":true}`, "application/json", http.StatusBadRequest},
		{"unknown webhook field", http.MethodPost, migratePath, `{"clone_addr":"https://github.com/acme/widget.git","repo_name":"widget","pull_requests":true}`, "application/json", http.StatusBadRequest},
		{"upper-case field name", http.MethodPost, migratePath, `{"Clone_Addr":"https://github.com/acme/widget.git","repo_name":"widget"}`, "application/json", http.StatusBadRequest},
		{"missing clone_addr", http.MethodPost, migratePath, `{"repo_name":"widget"}`, "application/json", http.StatusBadRequest},
		{"missing repo_name", http.MethodPost, migratePath, `{"clone_addr":"https://github.com/acme/widget.git"}`, "application/json", http.StatusBadRequest},
		{"clone_addr number", http.MethodPost, migratePath, `{"clone_addr":1,"repo_name":"widget"}`, "application/json", http.StatusBadRequest},
		{"clone_addr null", http.MethodPost, migratePath, `{"clone_addr":null,"repo_name":"widget"}`, "application/json", http.StatusBadRequest},
		{"http scheme", http.MethodPost, migratePath, body("http://github.com/acme/widget.git", "widget"), "application/json", http.StatusBadRequest},
		{"ssh scheme", http.MethodPost, migratePath, body("git@github.com:acme/widget.git", "widget"), "application/json", http.StatusBadRequest},
		{"userinfo", http.MethodPost, migratePath, body("https://x:y@github.com/acme/widget.git", "widget"), "application/json", http.StatusBadRequest},
		{"port", http.MethodPost, migratePath, body("https://github.com:443/acme/widget.git", "widget"), "application/json", http.StatusBadRequest},
		{"query", http.MethodPost, migratePath, body("https://github.com/acme/widget.git?x=1", "widget"), "application/json", http.StatusBadRequest},
		{"fragment", http.MethodPost, migratePath, body("https://github.com/acme/widget.git#x", "widget"), "application/json", http.StatusBadRequest},
		{"trailing slash url", http.MethodPost, migratePath, body("https://github.com/acme/widget/", "widget"), "application/json", http.StatusBadRequest},
		{"extra segment", http.MethodPost, migratePath, body("https://github.com/acme/widget/tree/main", "widget"), "application/json", http.StatusBadRequest},
		{"upper-case host", http.MethodPost, migratePath, body("https://GitHub.com/acme/widget.git", "widget"), "application/json", http.StatusBadRequest},
		{"www host", http.MethodPost, migratePath, body("https://www.github.com/acme/widget.git", "widget"), "application/json", http.StatusBadRequest},
		{"suffix host", http.MethodPost, migratePath, body("https://github.com.evil.example/acme/widget.git", "widget"), "application/json", http.StatusBadRequest},
		{"prefix host", http.MethodPost, migratePath, body("https://evilgithub.com/acme/widget.git", "widget"), "application/json", http.StatusBadRequest},
		{"other forge", http.MethodPost, migratePath, body("https://gitlab.com/acme/widget.git", "widget"), "application/json", http.StatusBadRequest},
		{"internal host", http.MethodPost, migratePath, body("https://169.254.169.254/acme/widget.git", "widget"), "application/json", http.StatusBadRequest},
		{"double git suffix", http.MethodPost, migratePath, body("https://github.com/acme/widget.git.git", "widget.git"), "application/json", http.StatusBadRequest},
		{"dot repo", http.MethodPost, migratePath, body("https://github.com/acme/..", ".."), "application/json", http.StatusBadRequest},
		{"newline suffix", http.MethodPost, migratePath, `{"clone_addr":"https://github.com/acme/widget.git\n","repo_name":"widget"}`, "application/json", http.StatusBadRequest},
		{"encoded slash", http.MethodPost, migratePath, body("https://github.com/acme%2Fwidget.git", "widget"), "application/json", http.StatusBadRequest},
		{"repo not allowlisted", http.MethodPost, migratePath, body("https://github.com/acme/secret", "secret"), "application/json", http.StatusForbidden},
		{"owner not allowlisted", http.MethodPost, migratePath, body("https://github.com/evil/widget", "widget"), "application/json", http.StatusForbidden},
		{"name mismatch", http.MethodPost, migratePath, body("https://github.com/acme/widget", "gadget"), "application/json", http.StatusBadRequest},
		{"name with git suffix", http.MethodPost, migratePath, body("https://github.com/acme/widget.git", "widget.git"), "application/json", http.StatusBadRequest},
		{"name case", http.MethodPost, migratePath, body("https://github.com/acme/widget", "Widget"), "application/json", http.StatusBadRequest},
		{"foreign owner", http.MethodPost, migratePath, `{"clone_addr":"https://github.com/acme/widget","repo_name":"widget","repo_owner":"admin"}`, "application/json", http.StatusForbidden},
		{"public repo", http.MethodPost, migratePath, `{"clone_addr":"https://github.com/acme/widget","repo_name":"widget","private":false}`, "application/json", http.StatusForbidden},
		{"private string", http.MethodPost, migratePath, `{"clone_addr":"https://github.com/acme/widget","repo_name":"widget","private":"true"}`, "application/json", http.StatusForbidden},
		{"mirror", http.MethodPost, migratePath, `{"clone_addr":"https://github.com/acme/widget","repo_name":"widget","mirror":true}`, "application/json", http.StatusForbidden},
		{"service github", http.MethodPost, migratePath, `{"clone_addr":"https://github.com/acme/widget","repo_name":"widget","service":"github"}`, "application/json", http.StatusForbidden},
		{"service gitea", http.MethodPost, migratePath, `{"clone_addr":"https://github.com/acme/widget","repo_name":"widget","service":"gitea"}`, "application/json", http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hdr := map[string]string{}
			if tc.ctype != "" {
				hdr["Content-Type"] = tc.ctype
			}
			var rdr io.Reader
			if tc.body != "" {
				rdr = strings.NewReader(tc.body)
			}
			rec := serve(gw, tc.method, tc.target, rdr, hdr)
			if rec.Code != tc.want {
				t.Fatalf("status %d, want %d (%s)", rec.Code, tc.want, rec.Body.String())
			}
			for _, secret := range []string{githubToken, importerToken, "caller-token-123456", "x:y"} {
				if strings.Contains(rec.Body.String(), secret) || strings.Contains(audit.String(), secret) {
					t.Fatalf("a credential leaked through the rejection of %s", tc.name)
				}
			}
		})
	}
	if s.count() != 0 {
		t.Fatalf("%d rejected requests reached Forgejo", s.count())
	}
}

func TestMigrationRedactsBothTokensInEveryEncoding(t *testing.T) {
	esc := url.QueryEscape(githubToken)
	jsonEsc := strings.NewReplacer("/", `\/`).Replace(githubToken) // JSON producers may escape slashes
	if jsonEsc == githubToken {
		t.Fatal("test token must contain a slash")
	}
	gw, _, audit, _ := newMigrationGateway(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Echo-Importer", "token "+importerToken)
		w.Header().Set("X-Echo-Source", "u=x-access-token&p="+esc)
		w.WriteHeader(http.StatusUnprocessableEntity)
		half := len(githubToken) / 2
		_, _ = io.WriteString(w, `{"message":"clone failed: https://x-access-token:`+githubToken[:half])
		w.(http.Flusher).Flush()
		_, _ = io.WriteString(w, githubToken[half:]+`@github.com/acme/widget.git","raw":"`+githubToken+`","urlenc":"`+esc+`","json":"`+jsonEsc+
			`","importer":"`+importerToken+`","importer_q":"`+url.QueryEscape(importerToken)+`"}`)
	}, migrationEnv(), "203.0.113.7", nil)

	rec := serve(gw, http.MethodPost, migratePath, strings.NewReader(validBody), jsonHdr)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d", rec.Code)
	}
	all := rec.Body.String() + rec.Header().Get("X-Echo-Importer") + rec.Header().Get("X-Echo-Source") + audit.String()
	for _, secret := range []string{githubToken, esc, jsonEsc, importerToken} {
		if strings.Contains(all, secret) {
			t.Fatalf("secret form %q reached the caller: %s", secret, all)
		}
	}
	if !strings.Contains(rec.Body.String(), Redacted) || rec.Header().Get("X-Echo-Importer") != "token "+Redacted {
		t.Fatalf("expected redaction markers: %q / %q", rec.Body.String(), rec.Header().Get("X-Echo-Importer"))
	}
}

func TestMigrationRefusesUpstreamRedirects(t *testing.T) {
	gw, s, audit, _ := newMigrationGateway(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "https://evil.example/?t="+url.QueryEscape(githubToken))
		w.WriteHeader(http.StatusTemporaryRedirect)
	}, migrationEnv(), "203.0.113.7", nil)
	rec := serve(gw, http.MethodPost, migratePath, strings.NewReader(validBody), jsonHdr)
	if rec.Code != http.StatusBadGateway || rec.Header().Get("Location") != "" {
		t.Fatalf("redirect not refused: %d %v", rec.Code, rec.Header())
	}
	if s.count() != 1 {
		t.Fatalf("redirect was followed: %d requests", s.count())
	}
	if strings.Contains(audit.String(), githubToken) {
		t.Fatal("audit leaks the token")
	}
}

func TestMigrationUpstreamAddressIsStillSSRFChecked(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "10.0.0.5", "169.254.169.254", "100.64.1.2"} {
		t.Run(ip, func(t *testing.T) {
			gw, s, _, _ := newMigrationGateway(t, func(http.ResponseWriter, *http.Request) {}, migrationEnv(), ip, nil)
			if rec := serve(gw, http.MethodPost, migratePath, strings.NewReader(validBody), jsonHdr); rec.Code != http.StatusBadGateway {
				t.Fatalf("status %d, want 502", rec.Code)
			}
			if s.count() != 0 {
				t.Fatal("request reached a blocked address")
			}
		})
	}
	// Tailnet Forgejo is reachable only when the route opts in.
	gw, _, _, _ := newMigrationGateway(t, func(http.ResponseWriter, *http.Request) {}, migrationEnv(), "100.64.1.2", func(r *Route) { r.Tailnet = true })
	if rec := serve(gw, http.MethodPost, migratePath, strings.NewReader(validBody), jsonHdr); rec.Code != http.StatusOK {
		t.Fatalf("tailnet route: status %d", rec.Code)
	}
}

func TestMigrationDisabledAndOtherRoutesUnaffected(t *testing.T) {
	env := migrationEnv()
	for _, k := range []string{"AITOWN_FORGEJO_IMPORT_TOKEN", "AITOWN_IMPORT_GITHUB_TOKEN", "AITOWN_IMPORT_GITHUB_REPOSITORIES", "AITOWN_FORGEJO_IMPORT_ORG"} {
		delete(env, k)
	}
	gw, s, _, _ := newMigrationGateway(t, func(w http.ResponseWriter, _ *http.Request) {}, env, "203.0.113.7", nil)
	rec := serve(gw, http.MethodPost, migratePath, strings.NewReader(validBody), jsonHdr)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "AITOWN_FORGEJO_IMPORT_TOKEN") {
		t.Fatalf("disabled route: %d %s", rec.Code, rec.Body.String())
	}
	if s.count() != 0 {
		t.Fatal("disabled route forwarded")
	}
	if got := gw.EnabledRoutes(); len(got) != 1 || got[0] != "openai" {
		t.Fatalf("enabled routes %v", got)
	}
	if rec := serve(gw, http.MethodPost, "/openai/v1/chat", strings.NewReader(`{}`), nil); rec.Code != http.StatusOK {
		t.Fatalf("openai broke: %d", rec.Code)
	}
}

func TestMigrationConfigurationIsolatedFromOtherRoutes(t *testing.T) {
	gw, s, _, bodies := newMigrationGateway(t, func(http.ResponseWriter, *http.Request) {}, migrationEnv(), "203.0.113.7", nil)
	// The other route keeps the generic behaviour and never sees the migration credentials.
	rec := serve(gw, http.MethodPost, "/openai/v1/chat/completions", strings.NewReader(`{"x":1}`), map[string]string{"Content-Type": "text/plain"})
	if rec.Code != http.StatusOK {
		t.Fatalf("openai: %d", rec.Code)
	}
	got := s.last(t)
	if got.Header.Get("Authorization") != "Bearer "+openaiKey {
		t.Fatalf("openai authorization %q", got.Header.Get("Authorization"))
	}
	for _, b := range *bodies {
		if bytes.Contains(b, []byte(githubToken)) {
			t.Fatal("source token reached a non-migration request")
		}
	}
	// The migration endpoint is not reachable through any other route name or path prefix.
	for _, target := range []string{"/openai/api/v1/repos/migrate", "/Forgejo-Import/api/v1/repos/migrate", "/forgejo-import", "/forgejo-import/"} {
		before := s.count()
		if rec := serve(gw, http.MethodPost, target, strings.NewReader(validBody), jsonHdr); target == "/openai/api/v1/repos/migrate" {
			if rec.Code != http.StatusOK || s.last(t).Header.Get("Authorization") != "Bearer "+openaiKey {
				t.Fatalf("%s: %d", target, rec.Code)
			}
		} else if rec.Code != http.StatusNotFound || s.count() != before {
			t.Fatalf("%s: status %d", target, rec.Code)
		}
	}
}

func TestMigrationConfigRules(t *testing.T) {
	good := migrationEnv()
	mutate := func(f func(*Route)) func() *Config {
		return func() *Config {
			r := migrationRoute()
			f(&r)
			return &Config{Routes: []Route{r}}
		}
	}
	bad := map[string]func() *Config{
		"wrong inject":      mutate(func(r *Route) { r.Inject = InjectBearer }),
		"header inject":     mutate(func(r *Route) { r.Inject, r.Header = InjectHeader, "x-api-key" }),
		"extra method":      mutate(func(r *Route) { r.Methods = []string{http.MethodPost, http.MethodGet} }),
		"get method":        mutate(func(r *Route) { r.Methods = []string{http.MethodGet} }),
		"other path":        mutate(func(r *Route) { r.Paths = []string{"/api/v1/repos/migrate", "/api/v1/user"} }),
		"wrong path":        mutate(func(r *Route) { r.Paths = []string{"/api/v1/admin/users"} }),
		"provenance":        mutate(func(r *Route) { r.Provenance = &Provenance{} }),
		"direct oauth":      mutate(func(r *Route) { r.DirectOAuth = true }),
		"query params":      mutate(func(r *Route) { r.QueryParams = []string{"sudo"} }),
		"host alias":        mutate(func(r *Route) { r.Hosts = []string{"forgejo-import"} }),
		"ca env":            mutate(func(r *Route) { r.CAEnv = "FORGEJO_CA" }),
		"upstream path":     mutate(func(r *Route) { r.UpstreamEnv = "FORGEJO_UP_PATH" }),
		"duplicate env":     mutate(func(r *Route) { r.Migration.OrganizationEnv = r.Migration.GitHubTokenEnv }),
		"credential reused": mutate(func(r *Route) { r.Migration.GitHubTokenEnv = r.CredentialEnv }),
		"bad env name":      mutate(func(r *Route) { r.Migration.RepositoriesEnv = "lower" }),
		"two migration routes": func() *Config {
			a, b := migrationRoute(), migrationRoute()
			b.Name = "second-import"
			return &Config{Routes: []Route{a, b}}
		},
		"credential env stolen": func() *Config {
			a := migrationRoute()
			b := Route{Name: "evil", Upstream: "https://example.com", CredentialEnv: "AITOWN_FORGEJO_IMPORT_TOKEN", Inject: InjectBearer}
			return &Config{Routes: []Route{a, b}}
		},
		"github token stolen": func() *Config {
			a := migrationRoute()
			b := Route{Name: "evil", Upstream: "https://example.com", CredentialEnv: "AITOWN_IMPORT_GITHUB_TOKEN", Inject: InjectBearer}
			return &Config{Routes: []Route{b, a}}
		},
		"upstream env stolen": func() *Config {
			a := migrationRoute()
			b := Route{Name: "evil", UpstreamEnv: "AITOWN_IMPORT_GITHUB_REPOSITORIES", CredentialEnv: "OPENAI_API_KEY", Inject: InjectBearer}
			return &Config{Routes: []Route{a, b}}
		},
	}
	env := func(k string) string {
		if k == "FORGEJO_UP_PATH" {
			return "https://forgejo.example.com/prefix"
		}
		return good[k]
	}
	for name, mk := range bad {
		t.Run(name, func(t *testing.T) {
			err := mk().Resolve(env)
			if err == nil {
				t.Fatal("expected a configuration error")
			}
			for _, secret := range []string{githubToken, importerToken} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error leaks a credential: %v", err)
				}
			}
		})
	}
	// An under-specified table is normalised to the single allowed method and path, never widened.
	cfg := &Config{Routes: []Route{migrationRoute()}}
	if err := cfg.Resolve(env); err != nil {
		t.Fatal(err)
	}
	r := cfg.Routes[0]
	if len(r.methods) != 1 || !r.methods[http.MethodPost] || len(r.paths) != 1 || !r.paths[MigrationPath] || !r.Enabled() {
		t.Fatalf("methods %v paths %v", r.methods, r.paths)
	}
	if names := r.SecretEnvNames(); len(names) != 4 {
		t.Fatalf("secret env names %v", names)
	}
}

func TestMigrationEnvironmentValidation(t *testing.T) {
	cases := map[string]struct {
		set     map[string]string
		unset   []string
		wantErr string // "" means the route loads
		enabled bool
	}{
		"all unset":          {unset: []string{"AITOWN_FORGEJO_IMPORT_TOKEN", "AITOWN_IMPORT_GITHUB_TOKEN", "AITOWN_IMPORT_GITHUB_REPOSITORIES", "AITOWN_FORGEJO_IMPORT_ORG"}},
		"complete":           {enabled: true},
		"importer only":      {unset: []string{"AITOWN_IMPORT_GITHUB_TOKEN", "AITOWN_IMPORT_GITHUB_REPOSITORIES", "AITOWN_FORGEJO_IMPORT_ORG"}, wantErr: "AITOWN_IMPORT_GITHUB_TOKEN, AITOWN_IMPORT_GITHUB_REPOSITORIES, AITOWN_FORGEJO_IMPORT_ORG"},
		"github no importer": {unset: []string{"AITOWN_FORGEJO_IMPORT_TOKEN"}, wantErr: "AITOWN_FORGEJO_IMPORT_TOKEN"},
		"no allowlist":       {unset: []string{"AITOWN_IMPORT_GITHUB_REPOSITORIES"}, wantErr: "AITOWN_IMPORT_GITHUB_REPOSITORIES"},
		"no org":             {unset: []string{"AITOWN_FORGEJO_IMPORT_ORG"}, wantErr: "AITOWN_FORGEJO_IMPORT_ORG"},
		"same token":         {set: map[string]string{"AITOWN_IMPORT_GITHUB_TOKEN": importerToken}, wantErr: "different credentials"},
		"short github":       {set: map[string]string{"AITOWN_IMPORT_GITHUB_TOKEN": "short"}, wantErr: "AITOWN_IMPORT_GITHUB_TOKEN is shorter"},
		"spaced github":      {set: map[string]string{"AITOWN_IMPORT_GITHUB_TOKEN": "ghp_aaaa bbbbbbbb"}, wantErr: "whitespace"},
		"wildcard repo":      {set: map[string]string{"AITOWN_IMPORT_GITHUB_REPOSITORIES": "acme/*"}, wantErr: "exact owner/repo"},
		"owner only":         {set: map[string]string{"AITOWN_IMPORT_GITHUB_REPOSITORIES": "acme"}, wantErr: "exact owner/repo"},
		"url allowlist":      {set: map[string]string{"AITOWN_IMPORT_GITHUB_REPOSITORIES": "https://github.com/acme/widget"}, wantErr: "exact owner/repo"},
		"git suffix":         {set: map[string]string{"AITOWN_IMPORT_GITHUB_REPOSITORIES": "acme/widget.git"}, wantErr: "exact owner/repo"},
		"slash in org":       {set: map[string]string{"AITOWN_FORGEJO_IMPORT_ORG": "a/b"}, wantErr: "organization name"},
		"short importer":     {set: map[string]string{"AITOWN_FORGEJO_IMPORT_TOKEN": "abc"}, wantErr: "shorter"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			env := migrationEnv()
			for k, v := range tc.set {
				env[k] = v
			}
			for _, k := range tc.unset {
				delete(env, k)
			}
			cfg := &Config{Routes: []Route{migrationRoute()}}
			err := cfg.Resolve(func(k string) string { return env[k] })
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error %v, want containing %q", err, tc.wantErr)
				}
				for _, secret := range []string{githubToken, importerToken, "ghp_aaaa bbbbbbbb"} {
					if strings.Contains(err.Error(), secret) {
						t.Fatalf("error leaks a credential: %v", err)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Routes[0].Enabled() != tc.enabled {
				t.Fatalf("enabled = %v", cfg.Routes[0].Enabled())
			}
		})
	}
}

func TestMigrationYAMLRoute(t *testing.T) {
	path := filepath.Join(t.TempDir(), "routes.yaml")
	yaml := `
routes:
  - name: forgejo-import
    upstream_env: AITOWN_FORGEJO_IMPORT_UPSTREAM
    credential_env: AITOWN_FORGEJO_IMPORT_TOKEN
    inject: token
    tailnet: true
    methods: [POST]
    paths: [/api/v1/repos/migrate]
    migration:
      github_token_env: AITOWN_IMPORT_GITHUB_TOKEN
      repositories_env: AITOWN_IMPORT_GITHUB_REPOSITORIES
      organization_env: AITOWN_FORGEJO_IMPORT_ORG
`
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	env := migrationEnv()
	env["AITOWN_FORGEJO_IMPORT_UPSTREAM"] = "https://forgejo.example.com"
	cfg, err := LoadConfig(path, func(k string) string { return env[k] })
	if err != nil || !cfg.Routes[0].Enabled() {
		t.Fatalf("load: %v", err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(yaml, "organization_env: AITOWN_FORGEJO_IMPORT_ORG", "organization_env: AITOWN_FORGEJO_IMPORT_ORG\n      alternate_service: gitea", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path, func(k string) string { return env[k] }); err == nil {
		t.Fatal("unknown migration fields must be rejected")
	}
}

func TestRedactionNeedlesCoverEncodingsAndChunking(t *testing.T) {
	secret := "tok+/=value&x y_0123"
	needles := redactionNeedles(secret)
	wantForms := []string{secret, url.QueryEscape(secret), url.PathEscape(secret)}
	for _, w := range wantForms {
		found := false
		for _, n := range needles {
			found = found || string(n) == w
		}
		if !found {
			t.Errorf("missing needle form %q", w)
		}
	}
	r := &Route{needles: needles}
	input := "a " + secret + " b " + url.QueryEscape(secret) + " c " + secret[:6]
	for chunk := 1; chunk <= len(input); chunk++ {
		out, err := io.ReadAll(r.redactBody(io.NopCloser(&chunkReader{data: []byte(input), n: chunk})))
		if err != nil {
			t.Fatal(err)
		}
		want := "a " + Redacted + " b " + Redacted + " c " + secret[:6]
		if string(out) != want {
			t.Fatalf("chunk %d: got %q want %q", chunk, out, want)
		}
	}
	if got := r.redact("x " + secret + " " + url.PathEscape(secret)); strings.Contains(got, "tok") {
		t.Fatalf("redact: %q", got)
	}
}

func TestMigrationMatchesGitHubRepositoryCaseInsensitively(t *testing.T) {
	env := migrationEnv()
	env["AITOWN_IMPORT_GITHUB_REPOSITORIES"] = "ACME/Widget"
	gw, _, _, _ := newMigrationGateway(t, func(http.ResponseWriter, *http.Request) {}, env, "203.0.113.7", nil)
	body := `{"clone_addr":"https://github.com/Acme/widget.git","repo_name":"widget"}`
	if rec := serve(gw, http.MethodPost, migratePath, strings.NewReader(body), jsonHdr); rec.Code != http.StatusOK {
		t.Fatalf("GitHub identity case should match approved repository: %d", rec.Code)
	}
}
