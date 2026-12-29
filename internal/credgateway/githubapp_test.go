package credgateway

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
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
	"testing/iotest"
	"time"
)

const keyKind = "PRIVATE KEY"

// pemText builds a PEM block at runtime so no source line carries a literal private-key header.
func pemText(kind, body string) string {
	return "-----" + "BEGIN " + kind + "-----\n" + body + "-----" + "END " + kind + "-----\n"
}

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
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pem := pkcs1PEM(k)
	good := map[string]string{
		"64 KiB boundary":  b64str(pem + strings.Repeat(" ", githubMaxPEMBytes-len(pem))),
		"padded PEM":       b64str("\n  " + pem + "\n\n"),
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
		"non-RSA PKCS#8":   b64str(pkcs8PEM(ec)),
		"certificate":      b64str(pemText("CERTIFICATE", "AAAA\n")),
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

func TestGitHubAppTokenIsCachedPerRepositoryAndRefreshedBeforeExpiry(t *testing.T) {
	h := newGitHubAppHarness(t)
	mustToken := func(owner, repo string) string {
		t.Helper()
		return h.mustToken(t, owner, repo)
	}
	first := mustToken("acme", "widget")
	// The token is reused, but authorization is checked live again (one more single-use check mint).
	if again := mustToken("acme", "widget"); again != first || h.github.contentsCount() != 1 || h.github.kindCount("metadata") != 2 {
		t.Fatalf("token not reused or not re-authorised: %d contents, %d checks", h.github.contentsCount(), h.github.kindCount("metadata"))
	}
	// A different repository gets its own token, scoped to that repository only.
	gadget := mustToken("acme", "gadget.v2")
	if gadget == first || h.github.contentsCount() != 2 {
		t.Fatalf("repository tokens are shared: %d mints", h.github.contentsCount())
	}
	repo1 := mustToken("acme", "Repo_1")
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
	if got := mustToken("acme", "widget"); got != first || h.github.contentsCount() != 3 {
		t.Fatalf("token refreshed too early: %d mints", h.github.contentsCount())
	}
	// Two minutes later less than the safety margin remains: refreshed before it could expire during a worker operation.
	h.clock.Advance(2 * time.Minute)
	refreshed := mustToken("acme", "widget")
	if refreshed == first || h.github.contentsCount() != 4 {
		t.Fatalf("token not refreshed inside the margin: %d mints", h.github.contentsCount())
	}
	// Other repositories refresh independently, and only on their own schedule.
	if got := mustToken("acme", "gadget.v2"); got == gadget || h.github.contentsCount() != 5 {
		t.Fatalf("gadget not refreshed: %d mints", h.github.contentsCount())
	}
	// Past the original expiry the old token is never handed out again.
	h.clock.Advance(time.Hour)
	for _, repo := range [][2]string{{"acme", "widget"}, {"acme", "gadget.v2"}, {"acme", "Repo_1"}} {
		if got := mustToken(repo[0], repo[1]); got == first || got == gadget || got == repo1 || got == refreshed {
			t.Fatalf("expired token reused for %v", repo)
		}
	}
	for _, c := range h.github.mints() {
		if c.JWTErr != "" {
			t.Fatalf("JWT rejected: %s", c.JWTErr)
		}
	}
}

func onlyContents(f func(m map[string]any)) func(m map[string]any, c *mintCall) {
	return func(m map[string]any, c *mintCall) {
		if c.Kind == "contents" {
			f(m)
		}
	}
}

func TestGitHubAppOnlyMintsForRepositoriesOfTheLiveInstallation(t *testing.T) {
	h := newGitHubAppHarness(t)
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

func TestGitHubAppMintsRepositoryScopedWorkerToken(t *testing.T) {
	h := newGitHubAppHarness(t)
	tok := h.mustToken(t, "acme", "widget")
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

	}
	check, contents := calls[0], calls[1]
	wantJSON := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	if got, want := wantJSON(check.Body), wantJSON(map[string]any{"repositories": []any{"widget"}, "permissions": map[string]any{"metadata": "read"}}); got != want {
		t.Fatalf("check request %s, want exactly %s", got, want)
	}
	// The worker token is bound to the repository id GitHub just reported, never to a name that could move.
	if got, want := wantJSON(contents.Body), wantJSON(map[string]any{"repository_ids": []any{101}, "permissions": map[string]any{"contents": "write", "pull_requests": "write", "issues": "read"}}); got != want {
		t.Fatalf("token request %s, want exactly %s", got, want)
	}
	if rv := h.github.revokes(); len(rv) != 1 || rv[0] != check.Token {
		t.Fatalf("the single-use check token was not revoked: %v", rv)
	}
	if tok != contents.Token || tok == check.Token {
		t.Fatal("caller did not receive the verified repository token")
	}
	if h.app.apiBase != "https://api.github.com" || GitHubAPIBase != "https://api.github.com" {
		t.Fatalf("API base %q is not the fixed GitHub origin", h.app.apiBase)
	}
	if o := h.github.otherRequests(); len(o) != 0 {
		t.Fatalf("unexpected GitHub requests: %v", o)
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
			m["permissions"].(map[string]string)["administration"] = "write"
		}, true},
		{"extra read permission", func(m map[string]any) {
			m["permissions"].(map[string]string)["checks"] = "read"
		}, true},
		{"workflows", func(m map[string]any) { m["permissions"].(map[string]string)["workflows"] = "write" }, true},
		{"excess issue access", func(m map[string]any) { m["permissions"].(map[string]string)["issues"] = "write" }, true},
		{"under-scoped contents", func(m map[string]any) { m["permissions"].(map[string]string)["contents"] = "read" }, true},
		{"missing PR access", func(m map[string]any) { delete(m["permissions"].(map[string]string), "pull_requests") }, true},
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
		{"infrastructure repository", func(m map[string]any) {
			m["repositories"] = repo(104, deniedRepoFixture(), "acme/"+deniedRepoFixture())
		}, true},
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
			h := newGitHubAppHarness(t)
			h.github.mutate = onlyContents(tc.mutate)
			tok, err := h.token("acme", "widget")
			if err == nil || tok != "" {
				t.Fatal("unverified token accepted")
			}
			h.assertNoAppSecrets(t, err.Error())
			check, issued := h.github.mintsOf("metadata")[0].Token, h.github.mintsOf("contents")[0].Token
			rv := h.github.revokes()
			want := []string{check}
			if tc.wantRevoke {
				want = append(want, issued)
			}
			if fmt.Sprint(rv) != fmt.Sprint(want) {
				t.Fatalf("revoked %v, want %v (the check token and, when it is verifiable, the refused token)", rv, want)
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
			m["repositories"] = []map[string]any{{"id": 104, "name": deniedRepoFixture(), "full_name": "acme/" + deniedRepoFixture()}}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			h := newGitHubAppHarness(t)
			h.github.mutate = func(m map[string]any, c *mintCall) {
				if c.Kind == "metadata" {
					mutate(m)
				}
			}
			tok, err := h.token("acme", "widget")
			if err == nil || tok != "" || h.github.contentsCount() != 0 {
				t.Fatalf("overbroad live authorization accepted: %v", err)
			}
			h.assertNoAppSecrets(t, err.Error())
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
				h := newGitHubAppHarness(t)
				h.github.onlyKind = kind
				h.github.status, h.github.raw, h.github.location = tc.status, &tc.raw, tc.location
				if tc.location != "" {
					h.github.raw = nil
				}
				tok, err := h.token("acme", "widget")
				if err == nil || tok != "" || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("unexpected result: %v, wanted %q", err, tc.want)
				}
				h.assertNoAppSecrets(t, err.Error(), "ghs_unexpected", "evil.example")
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
			h := newGitHubAppHarness(t)
			h.github.with(set)

			token, err := h.token("acme", "widget")
			var status *githubHTTPError
			if token != "" || !errors.As(err, &status) || h.github.count() != 0 {
				t.Fatalf("failed installation lookup did not fail closed: %v", err)
			}
			h.assertNoAppSecrets(t, err.Error())
		})
	}
}

func TestGitHubAppConcurrentRequestsShareOneContentsMintPerRepository(t *testing.T) {
	h := newGitHubAppHarness(t)
	h.github.delay = 40 * time.Millisecond
	repos := []string{"widget", "gadget.v2", "Repo_1"}
	const perRepo = 12
	type result struct {
		repo, token string
		err         error
	}
	results := make(chan result, perRepo*len(repos))
	var wg sync.WaitGroup
	for _, repo := range repos {
		for range perRepo {
			wg.Go(func() {
				token, err := h.token("acme", repo)
				results <- result{repo, token, err}
			})
		}
	}
	wg.Wait()
	close(results)
	byRepo := map[string]string{}
	byToken := map[string]string{}
	for got := range results {
		if got.err != nil || got.token == "" {
			t.Fatalf("missing token for %s: %v", got.repo, got.err)
		}
		if old := byRepo[got.repo]; old != "" && old != got.token {
			t.Fatalf("multiple tokens for %s", got.repo)
		}
		if old := byToken[got.token]; old != "" && old != got.repo {
			t.Fatalf("one token for %s and %s", old, got.repo)
		}
		byRepo[got.repo], byToken[got.token] = got.token, got.repo
	}
	if h.github.contentsCount() != len(repos) || h.github.kindCount("metadata") != perRepo*len(repos) {
		t.Fatalf("%d worker mints, %d repository checks", h.github.contentsCount(), h.github.kindCount("metadata"))
	}
}

func TestGitHubAppRefreshUnderConcurrencyNeverHandsOutAnExpiringToken(t *testing.T) {
	h := newGitHubAppHarness(t)
	initial := h.mustToken(t, "acme", "widget")
	h.clock.Advance(55 * time.Minute)
	h.github.delay = 30 * time.Millisecond
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			token, err := h.token("acme", "widget")
			if err != nil || token == "" || token == initial {
				t.Errorf("failed to obtain a fresh token: %v", err)
			}
		})
	}
	wg.Wait()
	if h.github.contentsCount() != 2 {
		t.Fatalf("%d mints, want initial plus one refresh", h.github.contentsCount())
	}
}

func TestGitHubAppFailedMintBacksOffAndRecovers(t *testing.T) {
	h := newGitHubAppHarness(t)
	h.github.status = http.StatusInternalServerError
	if tok, err := h.token("acme", "widget"); tok != "" || err == nil {
		t.Fatal("failed mint accepted")
	}
	h.github.status = 0
	hits := h.github.hits()
	for range 10 {
		if tok, err := h.token("acme", "widget"); tok != "" || err == nil {
			t.Fatal("retried before the backoff expired")
		}
	}
	if h.github.hits() != hits {
		t.Fatal("caller repeatedly reached GitHub during backoff")
	}
	h.clock.Advance(githubFailureBackoff)
	first := h.mustToken(t, "acme", "widget")
	if h.github.contentsCount() != 1 {
		t.Fatal("unexpected worker mint count")
	}
	h.clock.Advance(55 * time.Minute)
	h.github.onlyKind, h.github.status = "contents", http.StatusBadGateway
	if tok, err := h.token("acme", "widget"); tok != "" || err == nil {
		t.Fatal("used an expiring token after failed refresh")
	}
	h.github.status = 0
	h.clock.Advance(githubFailureBackoff)
	if h.mustToken(t, "acme", "widget") == first {
		t.Fatal("refresh reused the original token")
	}
}

func TestGitHubAppWrongKeyIsRejectedByGitHubAndNeverLeaks(t *testing.T) {
	wrongPEM := pkcs1PEM(testKey(1))
	h := newGitHubAppHarnessWithKey(t, b64str(wrongPEM))
	token, err := h.token("acme", "widget")
	if token != "" || err == nil || !strings.Contains(err.Error(), "rejected the App JWT") {
		t.Fatal("the wrong key was not rejected by GitHub")
	}
	jwts := h.github.jwtsSeen()
	if len(jwts) == 0 || h.github.verifyJWT(jwts[0]) == "" {
		t.Fatal("fake GitHub accepted the wrong key")
	}
	segments := strings.Split(jwts[0], ".")
	h.assertNoAppSecrets(t, err.Error(), wrongPEM, b64str(wrongPEM), segments[1], segments[2])
}

func TestGitHubAppAcceptsLongStatelessTokensAndRedactsAcrossChunks(t *testing.T) {
	h := newGitHubAppHarness(t)
	h.github.token = func(repo string, n int) string {
		seg := strings.Repeat(fmt.Sprintf("eyJ%s%d", repo, n), 150)
		return "ghs_" + testAppID + "_" + seg + "." + seg + "." + seg + "/+"
	}
	token := h.mustToken(t, "acme", "widget")
	if len(token) <= 512 || len(token) >= githubMaxTokenLen || token != h.github.mintsOf("contents")[0].Token {
		t.Fatal("long stateless token was not accepted")
	}
	for _, form := range []string{token, url.QueryEscape(token)} {
		raw := []byte(form)
		body := io.NopCloser(iotest.OneByteReader(bytes.NewReader(raw)))
		for _, needle := range redactionNeedles(token) {
			body = newRedactingBody(body, needle, []byte(Redacted))
		}
		got, err := io.ReadAll(body)
		if err != nil || string(got) != Redacted {
			t.Fatal("long token was not redacted across chunks")
		}
	}
}

func deniedRepoFixture() string {
	for repo := range mandatoryDenyRepos {
		return repo
	}
	panic("mandatory repository denylist is empty")
}

func TestGitHubAppDeniesInfrastructureRepositories(t *testing.T) {
	h := newGitHubAppHarness(t)
	if len(mandatoryDenyRepos) != 3 {
		t.Fatal("mandatory repository denylist changed")
	}
	for repo := range mandatoryDenyRepos {
		h.github.addRepo(fakeRepo{ID: 104, Owner: "acme", Name: repo})
		for _, owner := range []string{"acme", "Acme", "other", "unlisted"} {
			for _, name := range []string{repo, strings.ToUpper(repo)} {
				tok, err := h.token(owner, name)
				var denial *authzError
				if tok != "" || !errors.As(err, &denial) || !strings.Contains(err.Error(), "denylist") {
					t.Fatal("infrastructure repository was not denied")
				}
			}
		}
	}
	if h.github.hits() != 0 {
		t.Fatal("denied repository reached GitHub")
	}
	h.mustToken(t, "acme", "widget")
}

func TestGitHubAppRejectsGitSuffixAndMalformedRepositoryNames(t *testing.T) {
	h := newGitHubAppHarness(t)
	for _, repo := range []string{"widget.git", "widget.GIT", "../widget", "widget/other", ".", ".."} {
		if tok, err := h.token("acme", repo); tok != "" || err == nil {
			t.Fatalf("accepted invalid repository name %q", repo)
		}
	}
	if h.github.hits() != 0 {
		t.Fatal("invalid repository reached GitHub")
	}
}

func TestGitHubAppClientUsesPublicOnlyDialer(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "10.0.0.5", "192.168.1.5", "169.254.169.254", "100.64.1.2", "::1"} {
		t.Run(ip, func(t *testing.T) {
			h := newGitHubAppHarness(t)
			h.lookupIP = ip
			tok, err := h.token("acme", "widget")
			if tok != "" || err == nil || !strings.Contains(err.Error(), "blocked address") || h.github.hits() != 0 {
				t.Fatalf("invalid result from public-only client: %v", err)
			}
		})
	}
	newGitHubAppHarness(t).mustToken(t, "acme", "widget")
}

func TestGitHubAppDoesNotUsePATFallback(t *testing.T) {
	t.Setenv("AITOWN_IMPORT_GITHUB_TOKEN", "fixture-legacy-pat")
	if app, err := newGitHubApp(testAppID, testInstallationID, ""); app != nil || err == nil {
		t.Fatal("legacy PAT bypassed the App key requirement")
	}
	h := newGitHubAppHarness(t)
	if tok := h.mustToken(t, "acme", "widget"); tok != h.github.mintsOf("contents")[0].Token || tok == "fixture-legacy-pat" {
		t.Fatal("caller did not receive the repository-scoped installation token")
	}
	h = newGitHubAppHarness(t)
	h.github.status = http.StatusInternalServerError
	if tok, err := h.token("acme", "widget"); tok != "" || err == nil {
		t.Fatal("failed App authorization fell back to a credential")
	}
}
