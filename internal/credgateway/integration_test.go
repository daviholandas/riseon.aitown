package credgateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	integrationPath = "/forgejo-import/integration"
	refreshPath     = "/forgejo-import/refresh"
)

func keysOf(m map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestIntegrationStatusSchemaIsExactAndWhitelisted(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	h.github.with(func(f *fakeGitHub) {
		f.listJunk = true
		f.repos = append(f.repos,
			fakeRepo{ID: 104, Owner: "acme", Name: "riseon.aitown", Private: true, Default: "main"},
			fakeRepo{ID: 110, Owner: "acme", Name: "old.thing", Archived: true, Default: "bad branch\nname"},
			fakeRepo{ID: 111, Owner: "acme", Name: "public-docs", Default: "main"},
		)
	})
	rec := h.integrationRaw(http.MethodGet)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %v", rec.Code, rec.Header())
	}
	var raw map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if got, want := keysOf(raw), []string{"app", "installation", "last_checked_at", "repositories", "repository_count", "status"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("top-level keys %v, want %v", got, want)
	}
	if got, want := keysOf(raw["app"].(map[string]any)), []string{"id", "name", "slug", "url"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("app keys %v", got)
	}
	if got, want := keysOf(raw["installation"].(map[string]any)), []string{"account", "id", "repository_selection", "settings_url"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("installation keys %v", got)
	}
	repos := raw["repositories"].([]any)
	if got, want := keysOf(repos[0].(map[string]any)), []string{"archived", "block_reason", "blocked", "clone_url", "default_branch", "full_name", "id", "name", "private"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("repository keys %v", got)
	}

	var st IntegrationStatus
	_ = json.Unmarshal(rec.Body.Bytes(), &st)
	appID, instID := int64(123456), int64(7890123)
	if st.Status != "connected" || st.App != (IntegrationApp{ID: appID, Name: "AI Town Factory Import", Slug: "aitown-factory", URL: "https://github.com/apps/aitown-factory"}) {
		t.Fatalf("status %q app %+v", st.Status, st.App)
	}
	if st.Installation != (IntegrationInstallation{ID: instID, Account: "acme", RepositorySelection: "selected",
		SettingsURL: fmt.Sprintf("https://github.com/organizations/acme/settings/installations/%d", instID)}) {
		t.Fatalf("installation %+v", st.Installation)
	}
	if _, err := time.Parse(time.RFC3339, st.LastCheckedAt); err != nil || st.Error != "" || st.RepositoryCount != 6 || len(st.Repositories) != 6 {
		t.Fatalf("count %d, checked %q, error %q", st.RepositoryCount, st.LastCheckedAt, st.Error)
	}
	// Sorted by name, clone URL built from the validated name (never GitHub's), blocked repositories listed but flagged.
	var names []string
	for _, r := range st.Repositories {
		names = append(names, r.FullName)
		if r.CloneURL != "https://github.com/"+r.FullName+".git" || r.Name != strings.TrimPrefix(r.FullName, "acme/") {
			t.Fatalf("repository %+v", r)
		}
	}
	if want := []string{"acme/gadget.v2", "acme/old.thing", "acme/public-docs", "acme/Repo_1", "acme/riseon.aitown", "acme/widget"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("repositories %v", names)
	}
	infra := findRepo(&st, "acme/riseon.aitown")
	if !infra.Blocked || infra.BlockReason != BlockReasonInfrastructure || !infra.Private || infra.ID != 104 {
		t.Fatalf("infrastructure repository %+v", infra)
	}
	if w := findRepo(&st, "acme/widget"); w.Blocked || w.BlockReason != "" || !w.Private || w.Archived || w.DefaultBranch != "main" || w.ID != 101 {
		t.Fatalf("widget %+v", w)
	}
	if o := findRepo(&st, "acme/old.thing"); !o.Archived || o.DefaultBranch != "" {
		t.Fatalf("archived repository with a hostile default branch %+v", o)
	}
	if p := findRepo(&st, "acme/public-docs"); p.Private {
		t.Fatalf("public repository %+v", p)
	}
	// Nothing GitHub sent beyond the whitelist (temp_clone_token, owner objects, foreign URLs, App secrets) appears.
	body := rec.Body.String()
	for _, leak := range []string{"temp_clone_token", "must_not_leak", "must-not-leak", "evil.example", "ssh_url", "description", "client_secret", "avatar", "\\u0007"} {
		if strings.Contains(body, leak) {
			t.Fatalf("response contains %q: %s", leak, body)
		}
	}
	assertNoSecrets(t, h, body)
}

func TestIntegrationUsesAShortLivedMetadataOnlyDiscoveryTokenAndRevokesIt(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	h.integration(http.MethodGet)
	mints := h.github.mints()
	if len(mints) != 1 || mints[0].Kind != "catalog" {
		t.Fatalf("mints %v", mints)
	}
	body, _ := json.Marshal(mints[0].Body)
	if string(body) != `{"permissions":{"metadata":"read"}}` {
		t.Fatalf("discovery token requested with %s", body)
	}
	if rv := h.github.revokes(); len(rv) != 1 || rv[0] != mints[0].Token {
		t.Fatalf("the discovery token was not revoked right after the listing: %v", rv)
	}
	if h.app.cachedTokens() != 0 {
		t.Fatal("the status endpoint cached a token")
	}
	if h.github.contentsCount() != 0 || h.forgejo.count() != 0 {
		t.Fatal("status read minted a contents token or reached Forgejo")
	}
	if o := h.github.otherRequests(); len(o) != 0 {
		t.Fatalf("unexpected GitHub requests %v", o)
	}
}

func TestIntegrationCatalogPagination(t *testing.T) {
	for _, n := range []int{0, 1, 99, 100, 101, 200, 203, 250} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
			h.github.with(func(f *fakeGitHub) {
				f.repos = nil
				for i := 0; i < n; i++ {
					f.repos = append(f.repos, fakeRepo{ID: int64(1000 + i), Owner: "acme", Name: fmt.Sprintf("repo-%04d", i), Private: true, Default: "main"})
				}
			})
			st := h.integration(http.MethodGet)
			if st.Status != "connected" || st.RepositoryCount != n || len(st.Repositories) != n {
				t.Fatalf("%d repositories listed as %d (%s %q)", n, st.RepositoryCount, st.Status, st.Error)
			}
			seen := map[int64]bool{}
			for _, r := range st.Repositories {
				if seen[r.ID] {
					t.Fatalf("duplicate repository %d", r.ID)
				}
				seen[r.ID] = true
			}
			wantCalls := n/githubCatalogPageSize + 1
			if h.github.listCalls != wantCalls {
				t.Fatalf("%d list pages, want %d", h.github.listCalls, wantCalls)
			}
			if st.Repositories == nil || (n == 0 && string(jsonBytes(st.Repositories)) != "[]") {
				t.Fatalf("empty catalog must serialise as []")
			}
		})
	}
}

func jsonBytes(v any) []byte { b, _ := json.Marshal(v); return b }

func TestIntegrationCatalogDropsEntriesThatAreNotRepositoriesOfTheAccount(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	h.github.with(func(f *fakeGitHub) {
		f.repos = append(f.repos,
			fakeRepo{ID: 301, Owner: "evil", Name: "widget"},            // foreign owner
			fakeRepo{ID: 302, Owner: "acme", Name: "bad name"},          // not a repository name
			fakeRepo{ID: 303, Owner: "acme", Name: "x.git"},             // git suffix
			fakeRepo{ID: 101, Owner: "acme", Name: "widget"},            // duplicate id
			fakeRepo{ID: 0, Owner: "acme", Name: "zero"},                // no id
			fakeRepo{ID: 304, Owner: "ACME", Name: "ok-different-case"}, // GitHub identity is case-insensitive
		)
	})
	st := h.integration(http.MethodGet)
	var names []string
	for _, r := range st.Repositories {
		names = append(names, r.FullName)
	}
	if want := []string{"acme/gadget.v2", "ACME/ok-different-case", "acme/Repo_1", "acme/widget"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("repositories %v", names)
	}
}

func TestIntegrationCatalogTooLargeIsUnavailableNotTruncated(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	h.github.with(func(f *fakeGitHub) {
		f.repos = nil
		for i := 0; i < githubCatalogMaxPages*githubCatalogPageSize+1; i++ {
			f.repos = append(f.repos, fakeRepo{ID: int64(1 + i), Owner: "acme", Name: fmt.Sprintf("r%d", i)})
		}
	})
	st := h.integration(http.MethodGet)
	if st.Status != "unavailable" || st.Error != errCatalogTooLarge || len(st.Repositories) != 0 {
		t.Fatalf("%q %q %d", st.Status, st.Error, len(st.Repositories))
	}
	// Exactly at the limit still works.
	h.github.with(func(f *fakeGitHub) { f.repos = f.repos[:githubCatalogMaxPages*githubCatalogPageSize] })
	h.clock.Advance(time.Minute)
	if st := h.integration(http.MethodPost); st.Status != "connected" || st.RepositoryCount != githubCatalogMaxPages*githubCatalogPageSize {
		t.Fatalf("%q %d", st.Status, st.RepositoryCount)
	}
}

func TestIntegrationStatuses(t *testing.T) {
	cases := []struct {
		name   string
		change func(f *fakeGitHub)
		status string
		err    string
		repos  int
	}{
		{"connected", func(f *fakeGitHub) {}, "connected", "", 3},
		{"connected without repositories", func(f *fakeGitHub) { f.repos = nil }, "connected", "", 0},
		{"suspended", func(f *fakeGitHub) { f.suspended = true }, "suspended", "GitHub App installation is suspended", 0},
		{"all repositories", func(f *fakeGitHub) { f.selection = "all" }, "permissions_missing",
			"GitHub App installation must be limited to selected repositories (all repositories is not allowed)", 0},
		{"no contents", func(f *fakeGitHub) { f.perms = map[string]string{"metadata": "read"} }, "permissions_missing",
			"GitHub App installation lacks the contents:read permission", 0},
		{"app rejected", func(f *fakeGitHub) { f.appStatus = http.StatusUnauthorized }, "unavailable", errCredentials, 0},
		{"app server error", func(f *fakeGitHub) { f.appStatus = http.StatusInternalServerError }, "unavailable", errGitHubDown, 0},
		{"installation uninstalled", func(f *fakeGitHub) { f.missing = true }, "unavailable", errInstallationGone, 0},
		{"installation server error", func(f *fakeGitHub) { f.installStatus = http.StatusBadGateway }, "unavailable", errGitHubDown, 0},
		{"installation rate limited", func(f *fakeGitHub) { f.installStatus = http.StatusForbidden }, "unavailable", errGitHubDown, 0},
		{"catalog server error", func(f *fakeGitHub) { f.listStatus = http.StatusInternalServerError }, "unavailable", errGitHubDown, 0},
		{"catalog forbidden", func(f *fakeGitHub) { f.listStatus = http.StatusForbidden }, "unavailable", errGitHubDown, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
			h.github.with(tc.change)
			rec := h.integrationRaw(http.MethodGet)
			if rec.Code != http.StatusOK {
				t.Fatalf("an integration problem is a status, not an HTTP error: %d %s", rec.Code, rec.Body)
			}
			var st IntegrationStatus
			_ = json.Unmarshal(rec.Body.Bytes(), &st)
			if st.Status != tc.status || st.Error != tc.err || st.RepositoryCount != tc.repos || len(st.Repositories) != tc.repos {
				t.Fatalf("got %q %q %d, want %q %q %d", st.Status, st.Error, st.RepositoryCount, tc.status, tc.err, tc.repos)
			}
			// Problems never list repositories, and the shape stays complete for the UI.
			if st.Repositories == nil || st.App.ID != 123456 || st.Installation.ID != 7890123 || st.LastCheckedAt == "" {
				t.Fatalf("incomplete shape %s", rec.Body)
			}
			assertNoSecrets(t, h, rec.Body.String())
			for _, leak := range []string{"Bad credentials", "evil.example"} {
				if strings.Contains(rec.Body.String(), leak) {
					t.Fatalf("GitHub error text leaked: %s", rec.Body)
				}
			}
		})
	}
}

func TestIntegrationUnauthorizedGitHubResponseNeverLeaksJWTOrKey(t *testing.T) {
	env := migrationEnv()
	env["AITOWN_IMPORT_GITHUB_APP_PRIVATE_KEY"] = b64str(pkcs1PEM(testKey(1))) // not the App's key
	h := newImportHarness(t, noopUpstream, env, "203.0.113.7", nil)
	rec := h.integrationRaw(http.MethodGet)
	var st IntegrationStatus
	_ = json.Unmarshal(rec.Body.Bytes(), &st)
	if rec.Code != http.StatusOK || st.Status != "unavailable" || st.Error != errCredentials {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for _, f := range append(h.github.jwtsSeen(), b64str(pkcs1PEM(testKey(1))), b64str(pkcs1PEM(testKey(0)))) {
		if strings.Contains(rec.Body.String(), f) || strings.Contains(h.audit.String(), f) {
			t.Fatalf("secret leaked: %s | %s", rec.Body, h.audit)
		}
	}
}

func TestIntegrationSuspendedInstallationRevokesCachedImportTokens(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	if rec := h.importRepo("acme", "widget"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	tok := h.lastToken()
	h.github.with(func(f *fakeGitHub) { f.suspended = true })
	if st := h.integration(http.MethodPost); st.Status != "suspended" {
		t.Fatalf("status %q", st.Status)
	}
	if h.app.cachedTokens() != 0 || !contains(h.github.revokes(), tok) {
		t.Fatalf("cached import tokens survived a suspended installation (cached %d)", h.app.cachedTokens())
	}
}

func TestIntegrationCacheIsShortAndRefreshIsFresh(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	first := h.integration(http.MethodGet)
	if again := h.integration(http.MethodGet); again.LastCheckedAt != first.LastCheckedAt || h.github.count() != 1 {
		t.Fatalf("second read was not served from the cache: %d catalog mints", h.github.count())
	}
	h.github.addRepo(fakeRepo{ID: 401, Owner: "acme", Name: "fresh", Private: true})
	h.clock.Advance(10 * time.Second)
	if st := h.integration(http.MethodGet); st.RepositoryCount != 3 {
		t.Fatalf("cache expired too early: %d", st.RepositoryCount)
	}
	// A forced refresh is fresh (the 30 seconds TTL has not passed) ...
	if st := h.integration(http.MethodPost); st.RepositoryCount != 4 || findRepo(st, "acme/fresh") == nil {
		t.Fatalf("refresh served a stale catalog: %d", st.RepositoryCount)
	}
	// ... and the cache it refilled serves the next read.
	if st := h.integration(http.MethodGet); st.RepositoryCount != 4 {
		t.Fatalf("read after refresh: %d", st.RepositoryCount)
	}
	// Refreshes in the same second are coalesced so a looping caller cannot drain the API quota.
	before := h.github.count()
	for i := 0; i < 5; i++ {
		h.integration(http.MethodPost)
	}
	if h.github.count() != before {
		t.Fatalf("forced refreshes were not coalesced: %d extra mints", h.github.count()-before)
	}
	// TTL: after 30 seconds a plain read refetches.
	h.github.removeRepo("fresh")
	h.clock.Advance(31 * time.Second)
	if st := h.integration(http.MethodGet); st.RepositoryCount != 3 {
		t.Fatalf("expired cache served: %d", st.RepositoryCount)
	}
	// Problems are cached for less time, so recovery shows quickly.
	h.github.with(func(f *fakeGitHub) { f.installStatus = http.StatusInternalServerError })
	h.clock.Advance(31 * time.Second)
	if st := h.integration(http.MethodGet); st.Status != "unavailable" {
		t.Fatalf("status %q", st.Status)
	}
	h.github.with(func(f *fakeGitHub) { f.installStatus = 0 })
	h.clock.Advance(11 * time.Second)
	if st := h.integration(http.MethodGet); st.Status != "connected" {
		t.Fatalf("status %q after recovery", st.Status)
	}
}

func TestIntegrationConcurrentReadsShareOneFetch(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	h.github.delay = 30 * time.Millisecond
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if rec := h.integrationRaw(http.MethodGet); rec.Code != http.StatusOK {
				t.Errorf("status %d", rec.Code)
			}
		}()
	}
	wg.Wait()
	if h.github.count() != 1 {
		t.Fatalf("%d catalog fetches for 20 concurrent reads", h.github.count())
	}
}

func TestIntegrationDiscoveryTokenIsVerified(t *testing.T) {
	cases := map[string]func(m map[string]any){
		"all repositories":   func(m map[string]any) { m["repository_selection"] = "all" },
		"contents too":       func(m map[string]any) { m["permissions"] = map[string]string{"metadata": "read", "contents": "read"} },
		"write":              func(m map[string]any) { m["permissions"] = map[string]string{"metadata": "write"} },
		"malformed token":    func(m map[string]any) { m["token"] = "short" },
		"about to expire":    func(m map[string]any) { m["expires_at"] = "2026-12-17T12:01:00Z" },
		"implausible expiry": func(m map[string]any) { m["expires_at"] = "2027-12-17T12:01:00Z" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
			h.github.mutate = func(m map[string]any, _ *mintCall) { mutate(m) }
			st := h.integration(http.MethodGet)
			if st.Status != "unavailable" || len(st.Repositories) != 0 || h.github.listCalls != 0 {
				t.Fatalf("an unusable discovery token was used: %q, %d list calls", st.Status, h.github.listCalls)
			}
			if name != "malformed token" && len(h.github.revokes()) != 1 {
				t.Fatalf("refused discovery token not revoked: %v", h.github.revokes())
			}
		})
	}
}

func TestIntegrationClientUsesSSRFCheckedDialer(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "10.0.0.5", "169.254.169.254", "100.64.1.2", "::1"} {
		t.Run(ip, func(t *testing.T) {
			h := newImportHarness(t, noopUpstream, migrationEnv(), "100.64.9.9", func(r *Route) { r.Tailnet = true })
			h.githubIP = ip
			rec := h.integrationRaw(http.MethodGet)
			var st IntegrationStatus
			_ = json.Unmarshal(rec.Body.Bytes(), &st)
			if rec.Code != http.StatusOK || st.Status != "unavailable" || st.Error != errGitHubDown || h.github.hits() != 0 {
				t.Fatalf("%d %s (github hits %d)", rec.Code, rec.Body, h.github.hits())
			}
			if strings.Contains(rec.Body.String(), ip) {
				t.Fatalf("blocked address leaked to the caller: %s", rec.Body)
			}
		})
	}
}

func TestIntegrationMethodPathAndInputEnforcement(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	cases := []struct {
		name, method, target, body, ctype string
		want                              int
	}{
		{"get integration", http.MethodGet, integrationPath, "", "", http.StatusOK},
		{"post refresh empty", http.MethodPost, refreshPath, "", "", http.StatusOK},
		{"post refresh empty object", http.MethodPost, refreshPath, "{}", "application/json", http.StatusOK},
		{"post refresh spaced object", http.MethodPost, refreshPath, " { } \n", "application/json; charset=utf-8", http.StatusOK},
		{"post integration", http.MethodPost, integrationPath, "{}", "application/json", http.StatusMethodNotAllowed},
		{"get refresh", http.MethodGet, refreshPath, "", "", http.StatusMethodNotAllowed},
		{"put integration", http.MethodPut, integrationPath, "", "", http.StatusMethodNotAllowed},
		{"delete refresh", http.MethodDelete, refreshPath, "", "", http.StatusMethodNotAllowed},
		{"patch integration", http.MethodPatch, integrationPath, "", "", http.StatusMethodNotAllowed},
		{"head integration", http.MethodHead, integrationPath, "", "", http.StatusMethodNotAllowed},
		{"get migrate", http.MethodGet, migratePath, "", "", http.StatusMethodNotAllowed},
		{"query on integration", http.MethodGet, integrationPath + "?x=1", "", "", http.StatusBadRequest},
		{"empty query marker", http.MethodGet, integrationPath + "?", "", "", http.StatusBadRequest},
		{"query on refresh", http.MethodPost, refreshPath + "?force=1", "", "", http.StatusBadRequest},
		{"body on get", http.MethodGet, integrationPath, `{"x":1}`, "application/json", http.StatusBadRequest},
		{"unknown field", http.MethodPost, refreshPath, `{"installation_id":1}`, "application/json", http.StatusBadRequest},
		{"token field", http.MethodPost, refreshPath, `{"token":"x"}`, "application/json", http.StatusBadRequest},
		{"null body", http.MethodPost, refreshPath, `null`, "application/json", http.StatusBadRequest},
		{"array body", http.MethodPost, refreshPath, `[]`, "application/json", http.StatusBadRequest},
		{"not json", http.MethodPost, refreshPath, `x`, "application/json", http.StatusBadRequest},
		{"trailing data", http.MethodPost, refreshPath, `{}{}`, "application/json", http.StatusBadRequest},
		{"duplicate keys", http.MethodPost, refreshPath, `{"a":1,"a":2}`, "application/json", http.StatusBadRequest},
		{"wrong content type", http.MethodPost, refreshPath, `{}`, "text/plain", http.StatusUnsupportedMediaType},
		{"oversized", http.MethodPost, refreshPath, `{"x":"` + strings.Repeat("a", 2<<10) + `"}`, "application/json", http.StatusRequestEntityTooLarge},
		{"unknown path", http.MethodGet, "/forgejo-import/status", "", "", http.StatusNotFound},
		{"trailing slash", http.MethodGet, integrationPath + "/", "", "", http.StatusNotFound},
		{"sub path", http.MethodGet, integrationPath + "/x", "", "", http.StatusNotFound},
		{"refresh sub path", http.MethodPost, refreshPath + "/x", "{}", "application/json", http.StatusNotFound},
		{"case", http.MethodGet, "/forgejo-import/Integration", "", "", http.StatusNotFound},
		{"traversal", http.MethodGet, "/forgejo-import/integration/../refresh", "", "", http.StatusNotFound},
		{"double slash", http.MethodGet, "/forgejo-import//integration", "", "", http.StatusNotFound},
		{"other route", http.MethodGet, "/openai/integration", "", "", http.StatusOK}, // the openai route proxies everything
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hdr := map[string]string{}
			if tc.ctype != "" {
				hdr["Content-Type"] = tc.ctype
			}
			var rec *httptest.ResponseRecorder
			if tc.body != "" {
				rec = serve(h.gw, tc.method, tc.target, strings.NewReader(tc.body), hdr)
			} else {
				rec = serve(h.gw, tc.method, tc.target, nil, hdr)
			}
			if rec.Code != tc.want {
				t.Fatalf("status %d, want %d (%s)", rec.Code, tc.want, rec.Body)
			}
			assertNoSecrets(t, h, rec.Body.String())
			h.clock.Advance(time.Minute) // forced refreshes are coalesced per second: keep the cases independent
		})
	}
	if h.forgejo.count() != 1 { // only the "other route" case: the openai route shares the fake upstream
		t.Fatalf("%d integration requests reached the upstream", h.forgejo.count())
	}
	if o := h.github.otherRequests(); len(o) != 0 {
		t.Fatalf("unexpected GitHub requests %v", o)
	}
}

func TestIntegrationCallerHeadersNeverReachGitHub(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	rec := serve(h.gw, http.MethodGet, integrationPath, nil, map[string]string{
		"Authorization": "Bearer caller-secret", "X-Api-Key": "caller-secret", "Cookie": "a=b", "X-Forwarded-For": "1.2.3.4",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for _, c := range h.github.mints() {
		for k, v := range c.Header {
			if strings.Contains(strings.Join(v, ","), "caller-secret") || strings.EqualFold(k, "Cookie") || strings.EqualFold(k, "X-Forwarded-For") {
				t.Fatalf("caller header %s reached GitHub", k)
			}
		}
	}
}

func TestIntegrationNotConfiguredIsAStatusNotAnOutage(t *testing.T) {
	env := migrationEnv()
	for _, k := range migrationEnvNames {
		delete(env, k)
	}
	env["AITOWN_IMPORT_GITHUB_REPOSITORIES"] = "acme/widget" // the legacy list does not configure anything
	h := newImportHarness(t, noopUpstream, env, "203.0.113.7", nil)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		rec := h.integrationRaw(method)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: unconfigured integration answered %d: %s", method, rec.Code, rec.Body)
		}
		var raw map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &raw)
		if got, want := keysOf(raw), []string{"app", "error", "installation", "last_checked_at", "repositories", "repository_count", "status"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("keys %v", got)
		}
		var st IntegrationStatus
		_ = json.Unmarshal(rec.Body.Bytes(), &st)
		if st.Status != "not_configured" || st.Error != errNotConfigured || st.RepositoryCount != 0 || st.Repositories == nil || len(st.Repositories) != 0 || st.LastCheckedAt == "" {
			t.Fatalf("status %+v", st)
		}
		for _, name := range migrationEnvNames { // names and values stay out of the answer
			if strings.Contains(rec.Body.String(), name) {
				t.Fatalf("answer names configuration: %s", rec.Body)
			}
		}
	}
	// The same method/path/input rules apply while unconfigured, and migration itself is still a 503.
	for _, tc := range []struct {
		method, target, body string
		want                 int
	}{
		{http.MethodPost, integrationPath, "", http.StatusMethodNotAllowed},
		{http.MethodGet, refreshPath, "", http.StatusMethodNotAllowed},
		{http.MethodGet, integrationPath + "?x=1", "", http.StatusBadRequest},
		{http.MethodPost, refreshPath, `{"a":1}`, http.StatusBadRequest},
		{http.MethodPost, migratePath, validBody, http.StatusServiceUnavailable},
		{http.MethodGet, migratePath, "", http.StatusServiceUnavailable},
		{http.MethodGet, "/forgejo-import/other", "", http.StatusServiceUnavailable},
	} {
		var rdr *strings.Reader
		var rec *httptest.ResponseRecorder
		if tc.body != "" {
			rdr = strings.NewReader(tc.body)
			rec = serve(h.gw, tc.method, tc.target, rdr, jsonHdr)
		} else {
			rec = serve(h.gw, tc.method, tc.target, nil, nil)
		}
		if rec.Code != tc.want {
			t.Fatalf("%s %s: %d, want %d (%s)", tc.method, tc.target, rec.Code, tc.want, rec.Body)
		}
	}
	if h.github.hits() != 0 || h.forgejo.count() != 0 {
		t.Fatal("an unconfigured route reached an upstream")
	}
	if got := h.gw.EnabledRoutes(); len(got) != 1 || got[0] != "openai" {
		t.Fatalf("enabled routes %v", got)
	}
}

func TestIntegrationAuditNeverHoldsSecretsOrCatalog(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	h.github.with(func(f *fakeGitHub) { f.listJunk = true })
	h.integration(http.MethodGet)
	h.integration(http.MethodGet)
	a := h.audit.String()
	if !strings.Contains(a, "integration connected (live): connected, 3 repositories") || !strings.Contains(a, "integration connected (cached)") {
		t.Fatalf("audit %s", a)
	}
	for _, leak := range []string{"widget", "temp_clone_token", "evil.example"} {
		if strings.Contains(a, leak) {
			t.Fatalf("audit holds %q: %s", leak, a)
		}
	}
	assertNoSecrets(t, h)
}
