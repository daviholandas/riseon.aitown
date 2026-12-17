package credgateway

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

const keyKind = "PRIVATE KEY"

// pemText builds a PEM block at runtime so no source line carries a literal private-key header.
func pemText(kind, body string) string {
	return "-----" + "BEGIN " + kind + "-----\n" + body + "-----" + "END " + kind + "-----\n"
}

func noopUpstream(http.ResponseWriter, *http.Request) {}

func newTestApp(t *testing.T, key *rsa.PrivateKey) *githubApp {
	t.Helper()
	app, err := newGitHubApp(testAppID, testInstallationID, b64str(pkcs1PEM(key)))
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func TestGitHubAppJWTIsRS256SignedByTheAppKey(t *testing.T) {
	app := newTestApp(t, testKey(0))
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	jwt, err := app.signJWT(now)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("jwt %q", jwt)
	}
	hdr, _ := base64.RawURLEncoding.DecodeString(parts[0])
	if string(hdr) != `{"alg":"RS256","typ":"JWT"}` {
		t.Fatalf("header %s", hdr)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatal(err)
	}
	if claims["iss"] != testAppID || int64(claims["iat"].(float64)) != now.Add(-time.Minute).Unix() || int64(claims["exp"].(float64)) != now.Add(9*time.Minute).Unix() {
		t.Fatalf("claims %v", claims)
	}
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&testKey(0).PublicKey, crypto.SHA256, sum[:], sig); err != nil {
		t.Fatalf("signature does not verify with the App public key: %v", err)
	}
	// A different key, or a tampered payload, must not verify.
	if rsa.VerifyPKCS1v15(&testKey(1).PublicKey, crypto.SHA256, sum[:], sig) == nil {
		t.Fatal("signature verifies under another key")
	}
	tampered := sha256.Sum256([]byte(parts[0] + "." + b64url([]byte(`{"iss":"1","iat":0,"exp":9999999999}`))))
	if rsa.VerifyPKCS1v15(&testKey(0).PublicKey, crypto.SHA256, tampered[:], sig) == nil {
		t.Fatal("signature verifies over a tampered payload")
	}
}

func TestParseAppPrivateKey(t *testing.T) {
	k := testKey(0)
	wrapped := func(s string) string { // base64 wrapped at 64 columns with CRLF, as some secret stores store it
		var b strings.Builder
		for len(s) > 64 {
			b.WriteString(s[:64] + "\r\n")
			s = s[64:]
		}
		return b.String() + s
	}
	good := map[string]string{
		"pkcs1":            b64str(pkcs1PEM(k)),
		"pkcs8":            b64str(pkcs8PEM(k)),
		"wrapped":          wrapped(b64str(pkcs1PEM(k))),
		"unpadded":         strings.TrimRight(b64str(pkcs1PEM(k)), "="),
		"trailing newline": b64str(pkcs1PEM(k) + "\n\n"),
	}
	for name, raw := range good {
		t.Run("good "+name, func(t *testing.T) {
			got, _, err := parseAppPrivateKey(raw)
			if err != nil || !got.Equal(k) {
				t.Fatalf("err %v", err)
			}
		})
	}
	other := pkcs1PEM(testKey(1))
	bad := map[string]string{
		"empty":            "",
		"raw pem":          pkcs1PEM(k),
		"not base64":       "%%%%",
		"plain text":       b64str("hello"),
		"two blocks":       b64str(pkcs1PEM(k) + other),
		"trailing garbage": b64str(pkcs1PEM(k) + "garbage"),
		"encrypted pkcs8":  b64str(pemText("ENCRYPTED "+keyKind, "AAAA\n")),
		"legacy encrypted": b64str(pemText("RSA "+keyKind, "Proc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,00\n\nAAAA\n")),
		"public key":       b64str(pemText("PUBLIC KEY", "AAAA\n")),
		"corrupt der":      b64str(pemText("RSA "+keyKind, "AAAA\n")),
		"oversized":        b64str(strings.Repeat("A", githubMaxPEMBytes+1)),
	}
	for name, raw := range bad {
		t.Run("bad "+name, func(t *testing.T) {
			_, _, err := parseAppPrivateKey(raw)
			if err == nil {
				t.Fatal("expected an error")
			}
			if raw != "" && (strings.Contains(err.Error(), raw) || strings.Contains(err.Error(), "AAAA")) {
				t.Fatalf("error echoes the key material: %v", err)
			}
		})
	}
}

func TestGitHubAppRejectsWeakAndOversizedKeys(t *testing.T) {
	// 1024-bit keys are below GitHub's 2048-bit minimum.
	weak, err := rsaGenerate(1024)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := parseAppPrivateKey(b64str(pkcs1PEM(weak))); err == nil || !strings.Contains(err.Error(), "between 2048 and 16384 bits") {
		t.Fatalf("1024-bit key: %v", err)
	}
}

func TestMigrationMintsRepositoryScopedReadOnlyToken(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	if rec := h.importRepo("acme", "widget"); rec.Code != http.StatusOK {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
	// Live authorization (a metadata-only token scoped to the repository, revoked at once), then the contents token.
	calls := h.github.mints()
	if len(calls) != 2 || calls[0].Kind != "metadata" || calls[1].Kind != "contents" {
		t.Fatalf("mints %v", calls)
	}
	for _, c := range calls {
		if c.JWTErr != "" {
			t.Fatalf("App JWT rejected: %s", c.JWTErr)
		}
		if c.Host != "api.github.com" || c.Path != "/app/installations/"+testInstallationID+"/access_tokens" {
			t.Fatalf("minted at %s%s", c.Host, c.Path)
		}
		if c.Header.Get("Accept") != "application/vnd.github+json" || c.Header.Get("X-GitHub-Api-Version") == "" || c.Header.Get("User-Agent") != "aitown-credential-gateway" {
			t.Errorf("headers %v", c.Header)
		}
		for k := range c.Header {
			switch http.CanonicalHeaderKey(k) {
			case "Authorization", "Accept", "X-Github-Api-Version", "User-Agent", "Content-Type", "Content-Length", "Accept-Encoding":
			default:
				t.Errorf("unexpected header %s sent to GitHub", k)
			}
		}
		if strings.Contains(c.Header.Get("Authorization"), importerToken) {
			t.Fatal("Forgejo importer token sent to GitHub")
		}
	}
	check, contents := calls[0], calls[1]
	wantJSON := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	if got, want := wantJSON(check.Body), wantJSON(map[string]any{"repositories": []any{"widget"}, "permissions": map[string]any{"metadata": "read"}}); got != want {
		t.Fatalf("check request %s, want exactly %s", got, want)
	}
	// The clone token is bound to the repository id GitHub just reported, never to a name that could move.
	if got, want := wantJSON(contents.Body), wantJSON(map[string]any{"repository_ids": []any{101}, "permissions": map[string]any{"contents": "read"}}); got != want {
		t.Fatalf("token request %s, want exactly %s", got, want)
	}
	if rv := h.github.revokes(); len(rv) != 1 || rv[0] != check.Token {
		t.Fatalf("the single-use check token was not revoked: %v", rv)
	}
	if tok := h.lastToken(); tok != contents.Token || tok == check.Token {
		t.Fatalf("Forgejo received %q, GitHub issued contents token %q", tok, contents.Token)
	}
	if got := h.forgejo.last(t).Header.Get("Authorization"); strings.Contains(got, contents.JWT) || strings.Contains(got, testKeyB64()) {
		t.Fatalf("App JWT or key reached Forgejo: %q", got)
	}
	if h.app.apiBase != "https://api.github.com" || GitHubAPIBase != "https://api.github.com" {
		t.Fatalf("API base %q is not the fixed GitHub origin", h.app.apiBase)
	}
	if o := h.github.otherRequests(); len(o) != 0 {
		t.Fatalf("unexpected GitHub requests: %v", o)
	}
}

func TestGitHubAppTokenIsCachedPerRepositoryAndRefreshedBeforeExpiry(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	mustImport := func(owner, repo string) string {
		t.Helper()
		if rec := h.importRepo(owner, repo); rec.Code != http.StatusOK {
			t.Fatalf("%s/%s: %d %s", owner, repo, rec.Code, rec.Body)
		}
		return h.lastToken()
	}
	first := mustImport("acme", "widget")
	// The token is reused, but authorization is checked live again (one more single-use check mint).
	if again := mustImport("acme", "widget"); again != first || h.github.contentsCount() != 1 || h.github.kindCount("metadata") != 2 {
		t.Fatalf("token not reused or not re-authorised: %d contents, %d checks", h.github.contentsCount(), h.github.kindCount("metadata"))
	}
	// A different repository gets its own token, scoped to that repository only.
	gadget := mustImport("acme", "gadget.v2")
	if gadget == first || h.github.contentsCount() != 2 {
		t.Fatalf("repository tokens are shared: %d mints", h.github.contentsCount())
	}
	repo1 := mustImport("acme", "Repo_1")
	if repo1 == first || repo1 == gadget || h.github.contentsCount() != 3 {
		t.Fatalf("repository tokens are shared: %d mints", h.github.contentsCount())
	}
	for _, c := range h.github.mintsOf("contents") {
		if ids := c.RepoIDs; len(ids) != 1 {
			t.Fatalf("token request not scoped to one repository id: %v", c.Body)
		}
	}
	if !strings.Contains(first, "widget") || strings.Contains(gadget, "widget") {
		t.Fatalf("token for one repository carried over to another: %q %q", first, gadget)
	}

	// 29 minutes in, 31 minutes remain: still safely valid.
	h.clock.Advance(29 * time.Minute)
	if got := mustImport("acme", "widget"); got != first || h.github.contentsCount() != 3 {
		t.Fatalf("token refreshed too early: %d mints", h.github.contentsCount())
	}
	// Two minutes later less than the safety margin remains: refreshed before it could expire mid-clone.
	h.clock.Advance(2 * time.Minute)
	refreshed := mustImport("acme", "widget")
	if refreshed == first || h.github.contentsCount() != 4 {
		t.Fatalf("token not refreshed inside the margin: %d mints", h.github.contentsCount())
	}
	// Other repositories refresh independently, and only on their own schedule.
	if got := mustImport("acme", "gadget.v2"); got == gadget || h.github.contentsCount() != 5 {
		t.Fatalf("gadget not refreshed: %d mints", h.github.contentsCount())
	}
	// Past the original expiry the old token is never handed out again.
	h.clock.Advance(time.Hour)
	for _, repo := range [][2]string{{"acme", "widget"}, {"acme", "gadget.v2"}, {"acme", "Repo_1"}} {
		if got := mustImport(repo[0], repo[1]); got == first || got == gadget || got == repo1 || got == refreshed {
			t.Fatalf("expired token reused for %v", repo)
		}
	}
	for _, c := range h.github.mints() {
		if c.JWTErr != "" {
			t.Fatalf("JWT rejected: %s", c.JWTErr)
		}
	}
}

func TestGitHubAppConcurrentRequestsShareOneContentsMintPerRepository(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	h.github.delay = 40 * time.Millisecond // keep the first mint in flight while the others arrive
	repos := [][2]string{{"acme", "widget"}, {"acme", "gadget.v2"}, {"acme", "Repo_1"}}
	const perRepo = 12
	var wg sync.WaitGroup
	codes := make(chan int, perRepo*len(repos))
	for _, rp := range repos {
		for i := 0; i < perRepo; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				codes <- h.importRepo(rp[0], rp[1]).Code
			}()
		}
	}
	wg.Wait()
	close(codes)
	for c := range codes {
		if c != http.StatusOK {
			t.Fatalf("status %d", c)
		}
	}
	// Every import is authorised on its own; only the long-lived contents token is shared.
	if n := h.github.contentsCount(); n != len(repos) {
		t.Fatalf("%d contents mints for %d repositories", n, len(repos))
	}
	if n := h.github.kindCount("metadata"); n != perRepo*len(repos) {
		t.Fatalf("%d live authorizations for %d imports", n, perRepo*len(repos))
	}
	tokens := map[string]map[string]bool{}
	for _, b := range h.sentBodies() {
		var sent migrationRequest
		if err := json.Unmarshal(b, &sent); err != nil {
			t.Fatal(err)
		}
		if tokens[sent.RepoName] == nil {
			tokens[sent.RepoName] = map[string]bool{}
		}
		tokens[sent.RepoName][sent.AuthPassword] = true
	}
	seenTokens := map[string]string{}
	for repo, set := range tokens {
		if len(set) != 1 {
			t.Fatalf("%s used %d different tokens", repo, len(set))
		}
		for tok := range set {
			if other, dup := seenTokens[tok]; dup {
				t.Fatalf("one token served %s and %s", repo, other)
			}
			seenTokens[tok] = repo
		}
	}
}

func TestGitHubAppRefreshUnderConcurrencyNeverHandsOutAnExpiringToken(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	if rec := h.importRepo("acme", "widget"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	first := h.lastToken()
	h.clock.Advance(55 * time.Minute) // 5 minutes left: inside the margin
	h.github.delay = 30 * time.Millisecond
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.importRepo("acme", "widget")
		}()
	}
	wg.Wait()
	if h.github.contentsCount() != 2 {
		t.Fatalf("%d contents mints, want 1 initial + 1 refresh", h.github.contentsCount())
	}
	for _, b := range h.sentBodies()[1:] {
		var sent migrationRequest
		_ = json.Unmarshal(b, &sent)
		if sent.AuthPassword == first {
			t.Fatal("an about-to-expire token was handed to Forgejo")
		}
	}
}

// onlyContents applies a response mutation to contents mints only (the live check mint stays valid).
func onlyContents(f func(m map[string]any)) func(m map[string]any, c *mintCall) {
	return func(m map[string]any, c *mintCall) {
		if c.Kind == "contents" {
			f(m)
		}
	}
}

func TestGitHubAppRejectsOverbroadOrMismatchedTokens(t *testing.T) {
	repo := func(id int, name, full string) []map[string]any {
		return []map[string]any{{"id": id, "name": name, "full_name": full}}
	}
	cases := []struct {
		name       string
		mutate     func(m map[string]any)
		wantRevoke bool
	}{
		{"extra write permission", func(m map[string]any) {
			m["permissions"] = map[string]string{"contents": "read", "metadata": "read", "administration": "write"}
		}, true},
		{"extra read permission", func(m map[string]any) {
			m["permissions"] = map[string]string{"contents": "read", "pull_requests": "read"}
		}, true},
		{"contents write", func(m map[string]any) { m["permissions"] = map[string]string{"contents": "write"} }, true},
		{"no contents", func(m map[string]any) { m["permissions"] = map[string]string{"metadata": "read"} }, true},
		{"no permissions", func(m map[string]any) { delete(m, "permissions") }, true},
		{"all repositories", func(m map[string]any) { m["repository_selection"] = "all" }, true},
		{"no selection", func(m map[string]any) { delete(m, "repository_selection") }, true},
		{"no repositories", func(m map[string]any) { delete(m, "repositories") }, true},
		{"empty repositories", func(m map[string]any) { m["repositories"] = []any{} }, true},
		{"two repositories", func(m map[string]any) {
			m["repositories"] = []map[string]any{{"id": 101, "name": "widget", "full_name": "acme/widget"}, {"id": 102, "name": "gadget.v2", "full_name": "acme/gadget.v2"}}
		}, true},
		{"other repository", func(m map[string]any) { m["repositories"] = repo(102, "gadget.v2", "acme/gadget.v2") }, true},
		{"other owner", func(m map[string]any) { m["repositories"] = repo(101, "widget", "evil/widget") }, true},
		{"other id for the right name", func(m map[string]any) { m["repositories"] = repo(555, "widget", "acme/widget") }, true},
		{"no id", func(m map[string]any) {
			m["repositories"] = []map[string]any{{"name": "widget", "full_name": "acme/widget"}}
		}, true},
		{"infrastructure repository", func(m map[string]any) { m["repositories"] = repo(104, "riseon.aitown", "acme/riseon.aitown") }, true},
		{"expired", func(m map[string]any) { m["expires_at"] = "2026-12-17T11:59:00Z" }, true},
		{"expires inside the margin", func(m map[string]any) { m["expires_at"] = "2026-12-17T12:05:00Z" }, true},
		{"expires far away", func(m map[string]any) { m["expires_at"] = "2026-12-19T12:00:00Z" }, true},
		{"no expiry", func(m map[string]any) { delete(m, "expires_at") }, true},
		{"unparseable expiry", func(m map[string]any) { m["expires_at"] = "tomorrow" }, true},
		{"empty token", func(m map[string]any) { m["token"] = "" }, false},
		{"no token", func(m map[string]any) { delete(m, "token") }, false},
		{"token with space", func(m map[string]any) { m["token"] = "ghs_has a space_0123456789" }, false},
		{"token with quote", func(m map[string]any) { m["token"] = `ghs_has"quote_0123456789` }, false},
		{"token with newline", func(m map[string]any) { m["token"] = "ghs_line\nbreak_0123456789" }, false},
		{"token too short", func(m map[string]any) { m["token"] = "ghs_1" }, false},
		{"token too long", func(m map[string]any) { m["token"] = "ghs_" + strings.Repeat("a", githubMaxTokenLen) }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
			h.github.mutate = onlyContents(tc.mutate)
			rec := h.importRepo("acme", "widget")
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("status %d %s", rec.Code, rec.Body)
			}
			var failure map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &failure); err != nil || failure["code"] != MigrationSourceAuthCode ||
				!strings.Contains(failure["error"], "acme/widget") {
				t.Fatalf("failure body %q", rec.Body)
			}
			if h.forgejo.count() != 0 {
				t.Fatal("Forgejo was contacted with an unverified token")
			}
			check, issued := h.github.mintsOf("metadata")[0].Token, h.github.mintsOf("contents")[0].Token
			rv := h.github.revokes()
			want := []string{check}
			if tc.wantRevoke {
				want = append(want, issued)
			}
			if fmt.Sprint(rv) != fmt.Sprint(want) {
				t.Fatalf("revoked %v, want %v (the check token and, when it is verifiable, the refused token)", rv, want)
			}
			for _, secret := range []string{issued, h.github.mintsOf("contents")[0].JWT, testKeyB64(), pkcs1PEM(testKey(0))} {
				if secret != "" && (strings.Contains(rec.Body.String(), secret) || strings.Contains(h.audit.String(), secret)) {
					t.Fatalf("a secret leaked through the failure: %s | %s", rec.Body, h.audit)
				}
			}
			if !strings.Contains(h.audit.String(), `"status":502`) || !strings.Contains(h.audit.String(), "github app token for acme/widget") {
				t.Fatalf("failure not audited: %s", h.audit)
			}
			if h.app.cachedTokens() != 0 {
				t.Fatal("a refused token was cached")
			}
		})
	}
}

func TestGitHubAppRejectsOverbroadLiveAuthorizationTokens(t *testing.T) {
	cases := map[string]func(m map[string]any){
		"contents granted to the check token": func(m map[string]any) {
			m["permissions"] = map[string]string{"contents": "read", "metadata": "read"}
		},
		"write granted to the check token": func(m map[string]any) { m["permissions"] = map[string]string{"metadata": "write"} },
		"all repositories":                 func(m map[string]any) { m["repository_selection"] = "all" },
		"other repository": func(m map[string]any) {
			m["repositories"] = []map[string]any{{"id": 102, "name": "gadget.v2", "full_name": "acme/gadget.v2"}}
		},
		"no id": func(m map[string]any) {
			m["repositories"] = []map[string]any{{"name": "widget", "full_name": "acme/widget"}}
		},
		"no repositories": func(m map[string]any) { delete(m, "repositories") },
		"infrastructure repository": func(m map[string]any) {
			m["repositories"] = []map[string]any{{"id": 104, "name": "riseon.aitown", "full_name": "acme/riseon.aitown"}}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
			h.github.mutate = func(m map[string]any, c *mintCall) {
				if c.Kind == "metadata" {
					mutate(m)
				}
			}
			rec := h.importRepo("acme", "widget")
			if rec.Code != http.StatusBadGateway || h.forgejo.count() != 0 || h.github.contentsCount() != 0 {
				t.Fatalf("status %d, forgejo %d, contents mints %d", rec.Code, h.forgejo.count(), h.github.contentsCount())
			}
			if rv := h.github.revokes(); len(rv) != 1 || rv[0] != h.github.mints()[0].Token {
				t.Fatalf("the refused check token was not revoked: %v", rv)
			}
		})
	}
}

func TestGitHubAppFailuresFailClosedWithoutLeaks(t *testing.T) {
	huge := `{"token":"` + strings.Repeat("a", githubMaxResponse) + `"}`
	cases := []struct {
		name     string
		status   int
		raw      string
		location string
		want     string // fragment of the audited reason
	}{
		{"unauthorized", http.StatusUnauthorized, `{"message":"Bad credentials"}`, "", "rejected the App JWT"},
		{"forbidden", http.StatusForbidden, `{"message":"rate limited"}`, "", "refused the request"},
		{"installation missing", http.StatusNotFound, `{"message":"Not Found"}`, "", "installation not found"},
		{"server error", http.StatusInternalServerError, `oops`, "", "HTTP 500"},
		{"bad gateway", http.StatusBadGateway, ``, "", "HTTP 502"},
		{"200 instead of 201", http.StatusOK, fmt.Sprintf("{%q:%q}", "token", "ghs_unexpected_"+strings.Repeat("0", 10)), "", "HTTP 200"},
		{"redirect", http.StatusTemporaryRedirect, ``, "https://evil.example/steal", "HTTP 307"},
		{"empty body", http.StatusCreated, ``, "", "not valid JSON"},
		{"html body", http.StatusCreated, `<html>`, "", "not valid JSON"},
		{"json array", http.StatusCreated, `[]`, "", "not valid JSON"},
		{"empty object", http.StatusCreated, `{}`, "", "malformed token"},
		{"oversized", http.StatusCreated, huge, "", "too large"},
	}
	for _, kind := range []string{"metadata", "contents"} { // the live check and the contents mint fail alike
		for _, tc := range cases {
			t.Run(kind+" "+tc.name, func(t *testing.T) {
				h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
				h.github.onlyKind = kind
				h.github.status, h.github.raw, h.github.location = tc.status, &tc.raw, tc.location
				if tc.location != "" {
					h.github.raw = nil
				}
				rec := h.importRepo("acme", "widget")
				if rec.Code != http.StatusBadGateway || h.forgejo.count() != 0 {
					t.Fatalf("status %d, forgejo requests %d", rec.Code, h.forgejo.count())
				}
				if !strings.Contains(h.audit.String(), tc.want) {
					t.Fatalf("audit %s lacks %q", h.audit, tc.want)
				}
				if strings.Contains(rec.Body.String(), "ghs_unexpected") || strings.Contains(h.audit.String(), "ghs_unexpected") ||
					strings.Contains(h.audit.String(), "evil.example") {
					t.Fatalf("upstream error text leaked: %s | %s", rec.Body, h.audit)
				}
				if o := h.github.otherRequests(); len(o) != 0 {
					t.Fatalf("unexpected GitHub requests: %v", o)
				}
			})
		}
	}
}

func TestGitHubAppEndpointFailuresFailClosed(t *testing.T) {
	cases := map[string]func(f *fakeGitHub){
		"installation server error": func(f *fakeGitHub) { f.installStatus = http.StatusInternalServerError },
		"installation rate limited": func(f *fakeGitHub) { f.installStatus = http.StatusForbidden },
		"installation bad creds":    func(f *fakeGitHub) { f.installStatus = http.StatusUnauthorized },
	}
	for name, set := range cases {
		t.Run(name, func(t *testing.T) {
			h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
			h.github.with(set)
			rec := h.importRepo("acme", "widget")
			if rec.Code != http.StatusBadGateway || h.forgejo.count() != 0 || h.github.count() != 0 {
				t.Fatalf("status %d, forgejo %d, mints %d", rec.Code, h.forgejo.count(), h.github.count())
			}
			var failure map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &failure); err != nil || failure["code"] != MigrationSourceAuthCode {
				t.Fatalf("failure body %q", rec.Body)
			}
		})
	}
}

func TestGitHubAppFailedMintBacksOffAndRecovers(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	h.github.status = http.StatusInternalServerError
	if rec := h.importRepo("acme", "widget"); rec.Code != http.StatusBadGateway {
		t.Fatalf("status %d", rec.Code)
	}
	h.github.status = 0
	hits := h.github.hits()
	for i := 0; i < 10; i++ {
		if rec := h.importRepo("acme", "widget"); rec.Code != http.StatusBadGateway {
			t.Fatal("failed authentication retried before the backoff expired")
		}
	}
	if h.github.hits() != hits {
		t.Fatal("a looping caller caused repeated GitHub requests")
	}
	h.clock.Advance(githubFailureBackoff)
	rec := h.importRepo("acme", "widget")
	if rec.Code != http.StatusOK || h.github.contentsCount() != 1 {
		t.Fatalf("no recovery after a failed mint: %d, %d contents mints", rec.Code, h.github.contentsCount())
	}
	// A refresh that fails must not fall back to the token that is about to expire.
	h.clock.Advance(55 * time.Minute)
	old := h.lastToken()
	h.github.onlyKind, h.github.status = "contents", http.StatusBadGateway
	if rec := h.importRepo("acme", "widget"); rec.Code != http.StatusBadGateway {
		t.Fatalf("expiring token reused after a failed refresh: %d", rec.Code)
	}
	if got := len(h.sentBodies()); got != 1 {
		t.Fatalf("Forgejo saw %d requests", got)
	}
	h.github.status = 0
	h.clock.Advance(githubFailureBackoff)
	if rec := h.importRepo("acme", "widget"); rec.Code != http.StatusOK || h.lastToken() == old {
		t.Fatalf("refresh did not recover: %d", rec.Code)
	}
}

func TestGitHubAppWrongKeyIsRejectedByGitHubAndNeverLeaks(t *testing.T) {
	env := migrationEnv()
	env["AITOWN_IMPORT_GITHUB_APP_PRIVATE_KEY"] = b64str(pkcs1PEM(testKey(1))) // a valid key, but not the App's
	h := newImportHarness(t, noopUpstream, env, "203.0.113.7", nil)
	rec := h.importRepo("acme", "widget")
	if rec.Code != http.StatusBadGateway || h.forgejo.count() != 0 {
		t.Fatalf("status %d", rec.Code)
	}
	jwts := h.github.jwtsSeen()
	if len(jwts) == 0 || h.github.verifyJWT(jwts[0]) == "" {
		t.Fatal("the fake GitHub accepted a JWT signed by the wrong key")
	}
	// The fake GitHub echoes the JWT, and both key encodings, in its 401 message; none may come back out.
	jwt := jwts[0]
	forbidden := []string{jwt, strings.Split(jwt, ".")[2], strings.Split(jwt, ".")[1], b64str(pkcs1PEM(testKey(0))),
		b64str(pkcs1PEM(testKey(1))), pkcs1PEM(testKey(1))}
	for _, f := range forbidden {
		if strings.Contains(rec.Body.String(), f) || strings.Contains(h.audit.String(), f) {
			t.Fatalf("secret %.12q… leaked: %s | %s", f, rec.Body, h.audit)
		}
	}
	if !strings.Contains(h.audit.String(), "rejected the App JWT") {
		t.Fatalf("audit %s", h.audit)
	}
}

func TestGitHubAppScrubRemovesKeyJWTAndTokenInEveryForm(t *testing.T) {
	app := newTestApp(t, testKey(0))
	jwt, err := app.signJWT(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	pemText := pkcs1PEM(testKey(0))
	token := "ghs_tok/with+chars=0123456789"
	jsonPEM, _ := json.Marshal(pemText)
	forms := []string{
		jwt, strings.Split(jwt, ".")[2], b64str(pemText), pemText, string(jsonPEM), url.QueryEscape(pemText),
		token, url.QueryEscape(token), b64str("x-access-token:" + token),
	}
	for _, f := range forms {
		got := app.scrub("before "+f+" after", jwt, token)
		if strings.Contains(got, f) || !strings.Contains(got, Redacted) {
			t.Errorf("form %.20q… not scrubbed: %q", f, got)
		}
	}
}

func TestMigrationStaticRedactionCoversTheAppKey(t *testing.T) {
	h := newImportHarness(t, func(w http.ResponseWriter, _ *http.Request) {
		// A misbehaving Forgejo reflecting configuration it should never have.
		_, _ = io.WriteString(w, fmt.Sprintf("%q %q", pkcs1PEM(testKey(0)), testKeyB64()))
	}, migrationEnv(), "203.0.113.7", nil)
	rec := h.importRepo("acme", "widget")
	for _, f := range []string{testKeyB64(), pemText("RSA "+keyKind, "")[:20]} {
		if strings.Contains(rec.Body.String(), f) {
			t.Fatalf("key material reflected: %s", rec.Body)
		}
	}
}

func TestGitHubAppAcceptsLongStatelessTokensAndRedactsAcrossChunks(t *testing.T) {
	// Stateless installation tokens (ghs_<app id>_<JWT>) are variable length and far above the PAT shape.
	long := func(repo string, n int) string {
		seg := strings.Repeat(fmt.Sprintf("eyJ%s%d", repo, n), 150)
		return "ghs_" + testAppID + "_" + seg + "." + seg + "." + seg
	}
	var h *importHarness
	h = newImportHarness(t, func(w http.ResponseWriter, _ *http.Request) {
		tok := h.lastToken()
		w.WriteHeader(http.StatusUnprocessableEntity)
		for i := 0; i < len(tok); i += 777 { // split the secret over many flushed chunks
			end := i + 777
			if end > len(tok) {
				end = len(tok)
			}
			_, _ = io.WriteString(w, tok[i:end])
			w.(http.Flusher).Flush()
		}
		_, _ = io.WriteString(w, " tail "+url.QueryEscape(tok))
	}, migrationEnv(), "203.0.113.7", nil)
	h.github.token = long
	tok := long("widget", 2) // the first mint is the single-use authorization check, the second the contents token
	if len(tok) <= 512 || len(tok) >= githubMaxTokenLen {
		t.Fatalf("test token length %d must exceed the old 512 limit and stay below the new bound", len(tok))
	}
	rec := h.importRepo("acme", "widget")
	if rec.Code != http.StatusUnprocessableEntity || h.lastToken() != tok {
		t.Fatalf("long token not accepted and injected: %d (%d bytes sent)", rec.Code, len(h.lastToken()))
	}
	if strings.Contains(rec.Body.String(), tok[:200]) || strings.Contains(rec.Body.String(), url.QueryEscape(tok)[:200]) ||
		!strings.Contains(rec.Body.String(), Redacted+" tail "+Redacted) {
		t.Fatalf("long token echo not redacted: %.300s", rec.Body)
	}
	if strings.Contains(h.audit.String(), tok[:100]) {
		t.Fatal("audit leaks the long token")
	}
}

func TestMigrationDeniesInfrastructureRepositories(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	// The installation itself selects the infrastructure repositories: the deny list still wins, with no GitHub call.
	h.github.addRepo(fakeRepo{ID: 104, Owner: "acme", Name: "riseon.aitown", Private: true})
	h.github.addRepo(fakeRepo{ID: 105, Owner: "acme", Name: "riseon.aitownvps", Private: true})
	h.github.addRepo(fakeRepo{ID: 106, Owner: "acme", Name: "riseon.governance-hermes-plugin", Private: true})
	for _, repo := range [][2]string{
		{"acme", "riseon.aitownvps"}, {"Acme", "Riseon.AitownVps"}, {"other", "riseon.aitown"}, {"other", "RISEON.AITOWN"},
		{"acme", "riseon.governance-hermes-plugin"}, {"acme", "RISEON.GOVERNANCE-HERMES-PLUGIN"},
		{"unlisted", "riseon.aitown"}, {"unlisted", "Riseon.AitownVPS"},
	} {
		rec := h.importRepo(repo[0], repo[1])
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "deny list") {
			t.Fatalf("%v: status %d %s", repo, rec.Code, rec.Body)
		}
	}
	if h.github.hits() != 0 || h.forgejo.count() != 0 {
		t.Fatalf("a denied repository reached GitHub (%d) or Forgejo (%d)", h.github.hits(), h.forgejo.count())
	}
	if rec := h.importRepo("acme", "widget"); rec.Code != http.StatusOK {
		t.Fatalf("allowed repository: %d %s", rec.Code, rec.Body)
	}
	// The token source refuses them as well, whatever the installation selects.
	hitsBefore := h.github.hits()
	app := newTestApp(t, testKey(0))
	app.attach(h.gw.routes["forgejo-import"].Migration.app.client)
	for _, repo := range [][2]string{{"acme", "riseon.aitown"}, {"acme", "RISEON.AITOWNVPS"}, {"x", "Riseon.Governance-Hermes-Plugin"}} {
		if _, _, err := app.token(context.Background(), repo[0], repo[1]); err == nil || !strings.Contains(err.Error(), "denylist") {
			t.Fatalf("%v: %v", repo, err)
		}
	}
	if h.github.hits() != hitsBefore {
		t.Fatalf("token source reached GitHub for a denied repository")
	}
}

func TestMigrationGitSuffixCaseCannotBypassRepositoryPolicy(t *testing.T) {
	for _, source := range []string{"https://github.com/acme/widget.git", "https://github.com/acme/widget.GIT"} {
		_, repo, ok := splitMigrationRepo(migrationCloneRE, source, true)
		if !ok || repo != "widget" {
			t.Fatal("Git suffix was not normalized consistently")
		}
	}
	if _, _, ok := splitMigrationRepo(migrationSlugRE, "acme/widget.GIT", false); ok {
		t.Fatal("repository slug accepted a Git suffix that bootstrap rejects")
	}
}

func TestGitHubAppOnlyMintsForRepositoriesOfTheLiveInstallation(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	var az *authzError
	if _, _, err := h.app.token(context.Background(), "acme", "other-repo"); !errors.As(err, &az) || az.global {
		t.Fatalf("repository outside the installation: %v", err)
	}
	if _, _, err := h.app.token(context.Background(), "evil", "widget"); !errors.As(err, &az) || !strings.Contains(err.Error(), "owner") {
		t.Fatalf("foreign owner: %v", err)
	}
	if h.github.contentsCount() != 0 {
		t.Fatal("GitHub was asked for a contents token outside the installation")
	}
	// Owner and repository case is not significant for GitHub identity.
	if tok, _, err := h.app.token(context.Background(), "ACME", "Widget"); err != nil || tok == "" {
		t.Fatalf("case-insensitive identity: %v", err)
	}
}

func TestGitHubAppClientUsesSSRFCheckedDialerEvenOnTailnetRoutes(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "10.0.0.5", "192.168.1.5", "169.254.169.254", "100.64.1.2", "::1"} {
		t.Run(ip, func(t *testing.T) {
			h := newImportHarness(t, noopUpstream, migrationEnv(), "100.64.9.9", func(r *Route) { r.Tailnet = true })
			h.githubIP = ip
			rec := h.importRepo("acme", "widget")
			if rec.Code != http.StatusBadGateway || h.github.hits() != 0 || h.forgejo.count() != 0 {
				t.Fatalf("status %d, github %d, forgejo %d", rec.Code, h.github.hits(), h.forgejo.count())
			}
			if !strings.Contains(h.audit.String(), "blocked address") {
				t.Fatalf("audit %s", h.audit)
			}
		})
	}
	// The Tailnet Forgejo upstream stays reachable on the opted-in route while GitHub does not widen.
	h := newImportHarness(t, noopUpstream, migrationEnv(), "100.64.9.9", func(r *Route) { r.Tailnet = true })
	if rec := h.importRepo("acme", "widget"); rec.Code != http.StatusOK {
		t.Fatalf("tailnet Forgejo with public GitHub: %d %s", rec.Code, rec.Body)
	}
}

func TestMigrationHasNoPersonalAccessTokenFallback(t *testing.T) {
	// A leftover PAT in the environment neither enables the route nor ever reaches Forgejo.
	env := map[string]string{"AITOWN_IMPORT_GITHUB_TOKEN": "github_pat_legacy_0123456789", "FORGEJO_UP": "https://forgejo.example.com"}
	cfg := &Config{Routes: []Route{migrationRoute()}}
	if err := cfg.Resolve(func(k string) string { return env[k] }); err != nil || cfg.Routes[0].Enabled() {
		t.Fatalf("a PAT alone enabled the route: %v", err)
	}
	full := migrationEnv()
	full["AITOWN_IMPORT_GITHUB_TOKEN"] = "github_pat_legacy_0123456789"
	h := newImportHarness(t, noopUpstream, full, "203.0.113.7", nil)
	if rec := h.importRepo("acme", "widget"); rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if tok := h.lastToken(); tok == "github_pat_legacy_0123456789" || tok != h.github.mintsOf("contents")[0].Token {
		t.Fatalf("clone password %q is not the minted installation token", tok)
	}
	// And with the GitHub App failing, there is no silent downgrade to the PAT.
	h2 := newImportHarness(t, noopUpstream, full, "203.0.113.7", nil)
	h2.github.status = http.StatusInternalServerError
	if rec := h2.importRepo("acme", "widget"); rec.Code != http.StatusBadGateway || h2.forgejo.count() != 0 {
		t.Fatalf("PAT fallback happened: %d", rec.Code)
	}
}

func TestMigrationRouteVendsNoTokensToCallers(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	for _, tc := range []struct{ method, target string }{
		{http.MethodPost, "/forgejo-import/app/installations/" + testInstallationID + "/access_tokens"},
		{http.MethodPost, "/forgejo-import/installation/token"},
		{http.MethodGet, "/forgejo-import/installation/repositories"},
		{http.MethodGet, "/forgejo-import/app"},
		{http.MethodPost, "/forgejo-import/token"},
		{http.MethodGet, "/forgejo-import/healthz"},
	} {
		rec := serve(h.gw, tc.method, tc.target, strings.NewReader(`{"repositories":["widget"]}`), jsonHdr)
		if rec.Code < 400 || strings.Contains(rec.Body.String(), "ghs_") {
			t.Fatalf("%s %s: %d %s", tc.method, tc.target, rec.Code, rec.Body)
		}
	}
	rec := serve(h.gw, http.MethodGet, "/healthz", nil, nil)
	if strings.Contains(rec.Body.String(), "ghs_") || strings.Contains(rec.Body.String(), testKeyB64()) {
		t.Fatalf("healthz leaks: %s", rec.Body)
	}
	if h.github.hits() != 0 || h.forgejo.count() != 0 {
		t.Fatal("non-import requests reached an upstream")
	}
	// Only the import response reaches the caller, and it holds no GitHub token.
	rec = h.importRepo("acme", "widget")
	if rec.Code != http.StatusOK {
		t.Fatalf("import response: %d %s", rec.Code, rec.Body)
	}
	for _, tok := range h.github.issuedTokens() {
		if strings.Contains(rec.Body.String(), tok) {
			t.Fatalf("import response holds a GitHub token: %s", rec.Body)
		}
	}
}
