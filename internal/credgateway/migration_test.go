package credgateway

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	importerToken = "fj-importer-token-0123456789abcdef"
	importOrg     = "imported"
	validBody     = `{"clone_addr":"https://github.com/acme/widget.git","repo_name":"widget","private":true,"mirror":false,"service":"git"}`
)

var jsonHdr = map[string]string{"Content-Type": "application/json"}

const migratePath = "/forgejo-import/api/v1/repos/migrate"

func TestMigrationInjectsSourceCredentialsAndDropsCallerInput(t *testing.T) {
	h := newImportHarness(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":7,"full_name":"imported/widget"}`)
	}, migrationEnv(), "203.0.113.7", nil)

	rec := serve(h.gw, http.MethodPost, migratePath, strings.NewReader(validBody), map[string]string{
		"Content-Type": "application/json; charset=utf-8", "Authorization": "Bearer aitown-credential-gateway",
		"Sudo": "admin", "X-Webauth-User": "admin", "Cookie": "i_like_gitea=x", "X-Forwarded-For": "1.2.3.4", "X-Custom": "y",
	})
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), "imported/widget") {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
	got := h.forgejo.last(t)
	if got.Method != http.MethodPost || got.URL.Path != "/api/v1/repos/migrate" || got.URL.RawQuery != "" || got.Host != "forgejo.example.com" {
		t.Fatalf("upstream request %s %s?%s host %s", got.Method, got.URL.Path, got.URL.RawQuery, got.Host)
	}
	if a := got.Header.Get("Authorization"); a != "token "+importerToken {
		t.Fatalf("authorization %q", a)
	}
	for _, name := range []string{"Sudo", "X-Webauth-User", "Cookie", "X-Forwarded-For", "X-Custom", "X-Api-Key"} {
		if got.Header.Get(name) != "" {
			t.Errorf("caller header %s reached Forgejo", name)
		}
	}
	if got.Header.Get("Content-Type") != "application/json" {
		t.Errorf("content-type %q", got.Header.Get("Content-Type"))
	}
	var token []string
	for _, c := range h.github.mintsOf("contents") {
		token = append(token, c.Token)
	}
	if len(token) != 1 {
		t.Fatalf("issued contents tokens %v", token)
	}
	var sent map[string]any
	if err := json.Unmarshal(h.sentBodies()[0], &sent); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"clone_addr": "https://github.com/acme/widget.git", "auth_username": "x-access-token", "auth_password": token[0],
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
	if strings.Contains(h.audit.String(), token[0]) || strings.Contains(h.audit.String(), importerToken) {
		t.Fatalf("audit leaks a token: %s", h.audit.String())
	}
	if !strings.Contains(h.audit.String(), "migrate acme/widget to "+importOrg) {
		t.Errorf("audit note missing: %s", h.audit.String())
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
	h := newImportHarness(t, func(http.ResponseWriter, *http.Request) {}, migrationEnv(), "203.0.113.7", nil)
	gw, s, audit := h.gw, h.forgejo, h.audit
	body := func(clone, name string) string {
		return `{"clone_addr":"` + clone + `","repo_name":"` + name + `"}`
	}
	huge := `{"clone_addr":"https://github.com/acme/widget.git","repo_name":"widget","x":"` + strings.Repeat("a", 20<<10) + `"}`
	cases := []struct {
		name, method, target, body, ctype string
		want                              int
	}{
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
		{"deny-listed repository", http.MethodPost, migratePath, body("https://github.com/acme/riseon.aitown", "riseon.aitown"), "application/json", http.StatusForbidden},
		{"get", http.MethodGet, migratePath, "", "", http.StatusMethodNotAllowed},
		{"delete", http.MethodDelete, migratePath, "", "", http.StatusMethodNotAllowed},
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
			for _, secret := range []string{"ghs_", testKeyB64(), importerToken, "caller-token-123456", "x:y"} {
				if strings.Contains(rec.Body.String(), secret) || strings.Contains(audit.String(), secret) {
					t.Fatalf("a credential leaked through the rejection of %s", tc.name)
				}
			}
		})
	}
	if s.count() != 0 {
		t.Fatalf("%d rejected requests reached Forgejo", s.count())
	}
	if h.github.hits() != 0 {
		t.Fatalf("%d rejected requests reached GitHub", h.github.hits())
	}
}

func TestMigrationRedactsBothTokensInEveryEncoding(t *testing.T) {
	var h *importHarness
	h = newImportHarness(t, func(w http.ResponseWriter, _ *http.Request) {
		// Forgejo (or git) echoing the minted clone password back in every shape.
		tok := h.lastToken()
		esc := url.QueryEscape(tok)
		jsonEsc := strings.NewReplacer("/", `\/`).Replace(tok) // JSON producers may escape slashes
		w.Header().Set("X-Echo-Importer", "token "+importerToken)
		w.Header().Set("X-Echo-Source", "u=x-access-token&p="+esc)
		w.WriteHeader(http.StatusUnprocessableEntity)
		half := len(tok) / 2
		_, _ = io.WriteString(w, `{"message":"clone failed: https://x-access-token:`+tok[:half])
		w.(http.Flusher).Flush()
		_, _ = io.WriteString(w, tok[half:]+`@github.com/acme/widget.git","raw":"`+tok+`","urlenc":"`+esc+`","json":"`+jsonEsc+
			`","basic":"`+base64.StdEncoding.EncodeToString([]byte("x-access-token:"+tok))+
			`","importer":"`+importerToken+`","importer_q":"`+url.QueryEscape(importerToken)+`"}`)
	}, migrationEnv(), "203.0.113.7", nil)

	rec := h.post(validBody)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d", rec.Code)
	}
	tok := h.lastToken()
	esc := url.QueryEscape(tok)
	jsonEsc := strings.NewReplacer("/", `\/`).Replace(tok)
	if jsonEsc == tok {
		t.Fatal("test token must contain a slash")
	}
	all := rec.Body.String() + rec.Header().Get("X-Echo-Importer") + rec.Header().Get("X-Echo-Source") + h.audit.String()
	for _, secret := range []string{tok, esc, jsonEsc, base64.StdEncoding.EncodeToString([]byte("x-access-token:" + tok)), importerToken} {
		if strings.Contains(all, secret) {
			t.Fatalf("secret form %q reached the caller: %s", secret, all)
		}
	}
	if !strings.Contains(rec.Body.String(), Redacted) || rec.Header().Get("X-Echo-Importer") != "token "+Redacted ||
		rec.Header().Get("X-Echo-Source") != "u=x-access-token&p="+Redacted {
		t.Fatalf("expected redaction markers: %q / %v", rec.Body.String(), rec.Header())
	}
}

func TestMigrationRefusesUpstreamRedirects(t *testing.T) {
	var h *importHarness
	h = newImportHarness(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "https://evil.example/?t="+url.QueryEscape(h.lastToken()))
		w.WriteHeader(http.StatusTemporaryRedirect)
	}, migrationEnv(), "203.0.113.7", nil)
	gw, s, audit := h.gw, h.forgejo, h.audit
	rec := serve(gw, http.MethodPost, migratePath, strings.NewReader(validBody), jsonHdr)
	if rec.Code != http.StatusBadGateway || rec.Header().Get("Location") != "" {
		t.Fatalf("redirect not refused: %d %v", rec.Code, rec.Header())
	}
	if s.count() != 1 {
		t.Fatalf("redirect was followed: %d requests", s.count())
	}
	if strings.Contains(audit.String(), h.lastToken()) {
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
	for _, k := range migrationEnvNames {
		delete(env, k)
	}
	h := newImportHarness(t, func(w http.ResponseWriter, _ *http.Request) {}, env, "203.0.113.7", nil)
	gw, s := h.gw, h.forgejo
	rec := serve(gw, http.MethodPost, migratePath, strings.NewReader(validBody), jsonHdr)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "AITOWN_FORGEJO_IMPORT_TOKEN") {
		t.Fatalf("disabled route: %d %s", rec.Code, rec.Body.String())
	}
	if s.count() != 0 || h.github.hits() != 0 {
		t.Fatal("disabled route forwarded or reached GitHub")
	}
	if got := gw.EnabledRoutes(); len(got) != 1 || got[0] != "openai" {
		t.Fatalf("enabled routes %v", got)
	}
	if rec := serve(gw, http.MethodPost, "/openai/v1/chat", strings.NewReader(`{}`), nil); rec.Code != http.StatusOK {
		t.Fatalf("openai broke: %d", rec.Code)
	}
}

func TestMigrationConfigurationIsolatedFromOtherRoutes(t *testing.T) {
	h := newImportHarness(t, func(http.ResponseWriter, *http.Request) {}, migrationEnv(), "203.0.113.7", nil)
	gw, s := h.gw, h.forgejo
	// A token minted earlier for the migration route must not appear on another route's traffic.
	if rec := h.post(validBody); rec.Code != http.StatusOK {
		t.Fatalf("migration: %d", rec.Code)
	}
	minted := h.github.issuedTokens()
	// The other route keeps the generic behaviour and never sees the migration credentials.
	rec := serve(gw, http.MethodPost, "/openai/v1/chat/completions", strings.NewReader(`{"x":1}`), map[string]string{"Content-Type": "text/plain"})
	if rec.Code != http.StatusOK {
		t.Fatalf("openai: %d", rec.Code)
	}
	got := s.last(t)
	if got.Header.Get("Authorization") != "Bearer "+openaiKey {
		t.Fatalf("openai authorization %q", got.Header.Get("Authorization"))
	}
	for _, b := range h.sentBodies()[1:] {
		for _, tok := range minted {
			if bytes.Contains(b, []byte(tok)) {
				t.Fatal("source token reached a non-migration request")
			}
		}
	}
	if bytes.Contains([]byte(s.last(t).Header.Get("Authorization")), []byte(minted[0])) {
		t.Fatal("source token used as another route's credential")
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
		"extra method":      mutate(func(r *Route) { r.Methods = []string{http.MethodPost, http.MethodGet, http.MethodPut} }),
		"post only":         mutate(func(r *Route) { r.Methods = []string{http.MethodPost} }),
		"duplicate method":  mutate(func(r *Route) { r.Methods = []string{http.MethodPost, http.MethodPost} }),
		"missing path":      mutate(func(r *Route) { r.Paths = []string{MigrationPath, IntegrationPath} }),
		"duplicate path":    mutate(func(r *Route) { r.Paths = []string{MigrationPath, MigrationPath, IntegrationPath} }),
		"migrate only":      mutate(func(r *Route) { r.Paths = []string{MigrationPath} }),
		"extra path":        mutate(func(r *Route) { r.Paths = []string{MigrationPath, IntegrationPath, RefreshPath, "/api/v1/user"} }),
		"get method":        mutate(func(r *Route) { r.Methods = []string{http.MethodGet} }),
		"other path":        mutate(func(r *Route) { r.Paths = []string{"/api/v1/repos/migrate", "/api/v1/user"} }),
		"wrong path":        mutate(func(r *Route) { r.Paths = []string{"/api/v1/admin/users"} }),
		"provenance":        mutate(func(r *Route) { r.Provenance = &Provenance{} }),
		"direct oauth":      mutate(func(r *Route) { r.DirectOAuth = true }),
		"query params":      mutate(func(r *Route) { r.QueryParams = []string{"sudo"} }),
		"host alias":        mutate(func(r *Route) { r.Hosts = []string{"forgejo-import"} }),
		"ca env":            mutate(func(r *Route) { r.CAEnv = "FORGEJO_CA" }),
		"upstream path":     mutate(func(r *Route) { r.UpstreamEnv = "FORGEJO_UP_PATH" }),
		"duplicate env":     mutate(func(r *Route) { r.Migration.OrganizationEnv = r.Migration.GitHubApp.AppIDEnv }),
		"key env duplicate": mutate(func(r *Route) { r.Migration.GitHubApp.PrivateKeyEnv = r.Migration.GitHubApp.InstallationIDEnv }),
		"credential reused": mutate(func(r *Route) { r.Migration.GitHubApp.PrivateKeyEnv = r.CredentialEnv }),
		"bad env name":      mutate(func(r *Route) { r.Migration.OrganizationEnv = "lower" }),
		"bad app env name":  mutate(func(r *Route) { r.Migration.GitHubApp.AppIDEnv = "lower" }),
		"no github app":     mutate(func(r *Route) { r.Migration.GitHubApp = GitHubApp{} }),
		"no key env":        mutate(func(r *Route) { r.Migration.GitHubApp.PrivateKeyEnv = "" }),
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
		"app key stolen": func() *Config {
			a := migrationRoute()
			b := Route{Name: "evil", Upstream: "https://example.com", CredentialEnv: "AITOWN_IMPORT_GITHUB_APP_PRIVATE_KEY", Inject: InjectBearer}
			return &Config{Routes: []Route{b, a}}
		},
		"app id stolen": func() *Config {
			a := migrationRoute()
			b := Route{Name: "evil", UpstreamEnv: "AITOWN_IMPORT_GITHUB_APP_ID", CredentialEnv: "OPENAI_API_KEY", Inject: InjectBearer}
			return &Config{Routes: []Route{a, b}}
		},
		"upstream env stolen": func() *Config {
			a := migrationRoute()
			b := Route{Name: "evil", UpstreamEnv: "AITOWN_FORGEJO_IMPORT_ORG", CredentialEnv: "OPENAI_API_KEY", Inject: InjectBearer}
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
			for _, secret := range []string{testKeyB64(), importerToken} {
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
	if len(r.methods) != 2 || !r.methods[http.MethodPost] || !r.methods[http.MethodGet] || len(r.paths) != 5 ||
		!r.paths[MigrationPath] || !r.paths[SnapshotPath] || !r.paths[SourceRefsPath] || !r.paths[IntegrationPath] ||
		!r.paths[RefreshPath] || !r.Enabled() {
		t.Fatalf("methods %v paths %v", r.methods, r.paths)
	}
	// Five variables: the importer credential, the three GitHub App values and the Forgejo organization. There is
	// no repository list any more.
	if names := r.SecretEnvNames(); len(names) != 5 {
		t.Fatalf("secret env names %v", names)
	}
	for _, n := range r.SecretEnvNames() {
		if strings.Contains(n, "REPOSITORIES") {
			t.Fatalf("repository list env %s still belongs to the route", n)
		}
	}
	// The explicit table (any order) is accepted and normalised to exactly the same route.
	explicit := migrationRoute()
	explicit.Methods = []string{http.MethodPost, http.MethodGet}
	explicit.Paths = []string{RefreshPath, MigrationPath, SnapshotPath, SourceRefsPath, IntegrationPath}
	ecfg := &Config{Routes: []Route{explicit}}
	if err := ecfg.Resolve(env); err != nil || len(ecfg.Routes[0].paths) != 5 || len(ecfg.Routes[0].methods) != 2 {
		t.Fatalf("explicit table: %v", err)
	}
}

func TestMigrationEnvironmentValidation(t *testing.T) {
	const (
		appID   = "AITOWN_IMPORT_GITHUB_APP_ID"
		instID  = "AITOWN_IMPORT_GITHUB_INSTALLATION_ID"
		keyEnv  = "AITOWN_IMPORT_GITHUB_APP_PRIVATE_KEY"
		repoEnv = "AITOWN_IMPORT_GITHUB_REPOSITORIES" // the removed static allowlist: never read
		orgEnv  = "AITOWN_FORGEJO_IMPORT_ORG"
		impEnv  = "AITOWN_FORGEJO_IMPORT_TOKEN"
	)
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct {
		set     map[string]string
		unset   []string
		wantErr string // "" means the route loads
		enabled bool
	}{
		"all unset":                       {unset: migrationEnvNames},
		"complete":                        {enabled: true},
		"importer only":                   {unset: []string{appID, instID, keyEnv, orgEnv}, wantErr: appID + ", " + instID + ", " + keyEnv + ", " + orgEnv},
		"app only":                        {unset: []string{impEnv, orgEnv}, wantErr: impEnv + ", " + orgEnv},
		"no importer":                     {unset: []string{impEnv}, wantErr: impEnv},
		"no app id":                       {unset: []string{appID}, wantErr: appID},
		"no installation id":              {unset: []string{instID}, wantErr: instID},
		"no key":                          {unset: []string{keyEnv}, wantErr: keyEnv},
		"repository list is not required": {unset: []string{repoEnv}, enabled: true},
		"repository list is ignored":      {set: map[string]string{repoEnv: "acme/*, not a repo"}, enabled: true},
		"no org":                          {unset: []string{orgEnv}, wantErr: orgEnv},
		"legacy token only":               {set: map[string]string{"AITOWN_IMPORT_GITHUB_TOKEN": "github_pat_legacy_0123456789"}, unset: []string{appID, instID, keyEnv}, wantErr: appID + ", " + instID + ", " + keyEnv},
		"key is credential":               {set: map[string]string{keyEnv: importerToken}, wantErr: "different credentials"},
		"app id letters":                  {set: map[string]string{appID: "Iv1.abc"}, wantErr: "app id must be a positive number"},
		"app id zero":                     {set: map[string]string{appID: "0"}, wantErr: "app id must be a positive number"},
		"app id negative":                 {set: map[string]string{appID: "-5"}, wantErr: "app id must be a positive number"},
		"app id spaced":                   {set: map[string]string{appID: "12 34"}, wantErr: "app id must be a positive number"},
		"installation id":                 {set: map[string]string{instID: "abc"}, wantErr: "installation id must be a positive number"},
		"key raw pem":                     {set: map[string]string{keyEnv: pkcs1PEM(testKey(0))}, wantErr: "base64-encoded PEM"},
		"key not base64":                  {set: map[string]string{keyEnv: "!!!not base64!!!"}, wantErr: "base64-encoded PEM"},
		"key not pem":                     {set: map[string]string{keyEnv: b64str("just some text, not a key")}, wantErr: "exactly one PEM block"},
		"key ecdsa":                       {set: map[string]string{keyEnv: b64str(pkcs8PEM(ecKey))}, wantErr: "must be an RSA key"},
		"app id overflow":                 {set: map[string]string{appID: "99999999999999999999"}, wantErr: "app id must be a positive number"},
		"slash in org":                    {set: map[string]string{orgEnv: "a/b"}, wantErr: "organization name"},
		"short importer":                  {set: map[string]string{impEnv: "abc"}, wantErr: "shorter"},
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
				for _, secret := range []string{testKeyB64(), pkcs1PEM(testKey(0)), importerToken, "github_pat_legacy_0123456789"} {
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
    methods: [GET, POST]
    paths: [/api/v1/repos/migrate, /api/v1/repos/snapshot, /source-refs, /integration, /refresh]
    migration:
      github_app:
        app_id_env: AITOWN_IMPORT_GITHUB_APP_ID
        installation_id_env: AITOWN_IMPORT_GITHUB_INSTALLATION_ID
        private_key_env: AITOWN_IMPORT_GITHUB_APP_PRIVATE_KEY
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
	// The static repository allowlist schema is gone: it is an unknown field, never silently honoured.
	withRepos := strings.Replace(yaml, "organization_env: AITOWN_FORGEJO_IMPORT_ORG", "organization_env: AITOWN_FORGEJO_IMPORT_ORG\n      repositories_env: AITOWN_IMPORT_GITHUB_REPOSITORIES", 1)
	if err := os.WriteFile(path, []byte(withRepos), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path, func(k string) string { return env[k] }); err == nil || !strings.Contains(err.Error(), "repositories_env") {
		t.Fatalf("repositories_env must be rejected: %v", err)
	}
	// The personal-access-token schema is gone: it is an unknown field, not a fallback.
	legacy := strings.Replace(yaml, `      github_app:
        app_id_env: AITOWN_IMPORT_GITHUB_APP_ID
        installation_id_env: AITOWN_IMPORT_GITHUB_INSTALLATION_ID
        private_key_env: AITOWN_IMPORT_GITHUB_APP_PRIVATE_KEY
`, "      github_token_env: AITOWN_IMPORT_GITHUB_TOKEN\n", 1)
	if legacy == yaml {
		t.Fatal("test fixture not rewritten")
	}
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path, func(k string) string { return env[k] }); err == nil || !strings.Contains(err.Error(), "github_token_env") {
		t.Fatalf("github_token_env must be rejected: %v", err)
	}
	// A route without github_app is not valid either.
	missing := strings.Replace(yaml, `      github_app:
        app_id_env: AITOWN_IMPORT_GITHUB_APP_ID
        installation_id_env: AITOWN_IMPORT_GITHUB_INSTALLATION_ID
        private_key_env: AITOWN_IMPORT_GITHUB_APP_PRIVATE_KEY
`, "", 1)
	if err := os.WriteFile(path, []byte(missing), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path, func(k string) string { return env[k] }); err == nil {
		t.Fatal("a migration route without github_app must be rejected")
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
	gw, _, _, _ := newMigrationGateway(t, func(http.ResponseWriter, *http.Request) {}, migrationEnv(), "203.0.113.7", nil)
	body := `{"clone_addr":"https://github.com/Acme/widget.git","repo_name":"widget"}`
	if rec := serve(gw, http.MethodPost, migratePath, strings.NewReader(body), jsonHdr); rec.Code != http.StatusOK {
		t.Fatalf("GitHub identity case should match the installation repository: %d", rec.Code)
	}
}
