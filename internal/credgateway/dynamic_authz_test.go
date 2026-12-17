package credgateway

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func mustDeny(t *testing.T, h *importHarness, owner, repo, wantReason string) {
	t.Helper()
	before := h.forgejo.count()
	rec := h.importRepo(owner, repo)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("%s/%s: status %d %s, want 403", owner, repo, rec.Code, rec.Body)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["code"] != MigrationSourceDeniedCode ||
		!strings.Contains(body["error"], wantReason) || !strings.Contains(body["error"], owner+"/"+repo) {
		t.Fatalf("%s/%s: denial body %q, want reason %q", owner, repo, rec.Body, wantReason)
	}
	if h.forgejo.count() != before {
		t.Fatalf("%s/%s: Forgejo was contacted for a denied import", owner, repo)
	}
	if !strings.Contains(h.audit.String(), `"status":403`) || !strings.Contains(h.audit.String(), wantReason) {
		t.Fatalf("denial not audited: %s", h.audit)
	}
	assertNoSecrets(t, h, rec.Body.String())
}

// assertNoSecrets fails when a caller-visible or audited text holds a token, a JWT or the App key.
func assertNoSecrets(t *testing.T, h *importHarness, texts ...string) {
	t.Helper()
	secrets := append(h.github.issuedTokens(), h.github.jwtsSeen()...)
	secrets = append(secrets, testKeyB64(), pkcs1PEM(testKey(0)), importerToken)
	for _, s := range secrets {
		if s == "" {
			continue
		}
		for _, text := range append(texts, h.audit.String()) {
			if strings.Contains(text, s) {
				t.Fatalf("secret %.14q… leaked in %.200q", s, text)
			}
		}
	}
}

func TestDynamicAuthorizationFollowsInstallationMembership(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	// Not in the installation yet: denied before Forgejo and before any contents token.
	mustDeny(t, h, "acme", "newrepo", "not accessible")
	if h.github.contentsCount() != 0 {
		t.Fatal("a contents token was minted for a repository outside the installation")
	}
	// The App owner adds it in GitHub: importable at once, no configuration change.
	h.github.addRepo(fakeRepo{ID: 201, Owner: "acme", Name: "newrepo", Private: true, Default: "main"})
	if rec := h.importRepo("acme", "newrepo"); rec.Code != http.StatusOK {
		t.Fatalf("newly added repository: %d %s", rec.Code, rec.Body)
	}
	// Removed again: denied at once, even though a still-valid contents token is cached.
	first := h.lastToken()
	if h.app.cachedTokens() != 1 {
		t.Fatalf("cached tokens %d", h.app.cachedTokens())
	}
	h.github.removeRepo("newrepo")
	mustDeny(t, h, "acme", "newrepo", "not accessible")
	if h.app.cachedTokens() != 0 {
		t.Fatal("the cached token of a removed repository survived")
	}
	if rv := h.github.revokes(); rv[len(rv)-1] != first {
		t.Fatalf("the cached contents token of the removed repository was not revoked: %v", rv)
	}
	// Re-added (same repository): a brand new token is minted, never the invalidated one.
	h.github.addRepo(fakeRepo{ID: 201, Owner: "acme", Name: "newrepo", Private: true})
	if rec := h.importRepo("acme", "newrepo"); rec.Code != http.StatusOK || h.lastToken() == first {
		t.Fatalf("re-added repository: %d, reused the revoked token: %v", rec.Code, h.lastToken() == first)
	}
	// Other repositories keep working throughout.
	if rec := h.importRepo("acme", "widget"); rec.Code != http.StatusOK {
		t.Fatalf("unrelated repository: %d %s", rec.Code, rec.Body)
	}
}

func TestDynamicAuthorizationIgnoresTheLegacyRepositoryListEnvironment(t *testing.T) {
	env := migrationEnv()
	env["AITOWN_IMPORT_GITHUB_REPOSITORIES"] = "acme/widget, acme/secret" // read by nothing any more
	h := newImportHarness(t, noopUpstream, env, "203.0.113.7", nil)
	if rec := h.importRepo("acme", "gadget.v2"); rec.Code != http.StatusOK { // not in the old list, in the installation
		t.Fatalf("installation repository outside the legacy list: %d %s", rec.Code, rec.Body)
	}
	mustDeny(t, h, "acme", "secret", "not accessible") // in the old list, not in the installation
}

func TestDynamicAuthorizationRepositoryRemovedAfterTokenWasCachedIsDeniedBeforeForgejo(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	if rec := h.importRepo("acme", "widget"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	cached := h.lastToken()
	h.clock.Advance(5 * time.Minute) // the cached token is still comfortably valid
	h.github.removeRepo("widget")
	mustDeny(t, h, "acme", "widget", "not accessible")
	if len(h.sentBodies()) != 1 {
		t.Fatal("a cached token carried an import past a removed authorization")
	}
	_ = cached
	// Repeated attempts stay denied and keep asking GitHub (denials are never cached as allows).
	before := h.github.kindCount("metadata")
	mustDeny(t, h, "acme", "widget", "not accessible")
	if h.github.kindCount("metadata") != before+1 {
		t.Fatal("a denial was served without asking GitHub again")
	}
}

func TestDynamicAuthorizationOwnerMismatchFailsClosed(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	// A repository of another owner, even one that exists, is not part of this installation.
	mustDeny(t, h, "evil", "widget", "owner does not match")
	// The installation account changes (transfer / different installation): the old owner fails closed at once.
	if rec := h.importRepo("acme", "widget"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	h.github.with(func(f *fakeGitHub) { f.account = "newowner" })
	mustDeny(t, h, "acme", "widget", "owner does not match")
	if h.app.cachedTokens() != 0 {
		t.Fatal("token survived an account change")
	}
	// A repository that GitHub reports under another owner never gets a token, whatever the installation says.
	h2 := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	h2.github.mutate = func(m map[string]any, c *mintCall) {
		m["repositories"] = []map[string]any{{"id": 101, "name": "widget", "full_name": "evil/widget"}}
	}
	if rec := h2.importRepo("acme", "widget"); rec.Code != http.StatusBadGateway || h2.forgejo.count() != 0 {
		t.Fatalf("token for a foreign owner accepted: %d", rec.Code)
	}
}

func TestDynamicAuthorizationSuspendedInstallationFailsClosedAndRecovers(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	for _, r := range []string{"widget", "gadget.v2"} {
		if rec := h.importRepo("acme", r); rec.Code != http.StatusOK {
			t.Fatal(rec.Code)
		}
	}
	if h.app.cachedTokens() != 2 {
		t.Fatalf("cached tokens %d", h.app.cachedTokens())
	}
	h.github.with(func(f *fakeGitHub) { f.suspended = true })
	mustDeny(t, h, "acme", "widget", "suspended")
	if h.app.cachedTokens() != 0 {
		t.Fatal("cached tokens survived a suspended installation")
	}
	mustDeny(t, h, "acme", "gadget.v2", "suspended")
	h.github.with(func(f *fakeGitHub) { f.suspended = false })
	if rec := h.importRepo("acme", "widget"); rec.Code != http.StatusOK {
		t.Fatalf("no recovery after unsuspending: %d %s", rec.Code, rec.Body)
	}
}

func TestDynamicAuthorizationRequiresSelectedRepositoriesAndContentsPermission(t *testing.T) {
	cases := []struct {
		name   string
		change func(f *fakeGitHub)
		reason string
	}{
		{"all repositories", func(f *fakeGitHub) { f.selection = "all" }, "must be limited to selected repositories"},
		{"no selection", func(f *fakeGitHub) { f.selection = "" }, "must be limited to selected repositories"},
		{"no contents permission", func(f *fakeGitHub) { f.perms = map[string]string{"metadata": "read"} }, "lacks the contents:read permission"},
		{"contents none", func(f *fakeGitHub) { f.perms = map[string]string{"contents": "", "metadata": "read"} }, "lacks the contents:read permission"},
		{"installation uninstalled", func(f *fakeGitHub) { f.missing = true }, "installation was not found"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
			if rec := h.importRepo("acme", "widget"); rec.Code != http.StatusOK {
				t.Fatal(rec.Code)
			}
			h.github.with(tc.change)
			mints := h.github.count()
			mustDeny(t, h, "acme", "widget", tc.reason)
			if h.github.count() != mints {
				t.Fatal("a token was minted for an installation that is not usable")
			}
			if h.app.cachedTokens() != 0 {
				t.Fatal("cached tokens survived")
			}
		})
	}
	// contents:write on the installation is fine: the gateway still asks for (and verifies) read only.
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	h.github.with(func(f *fakeGitHub) { f.perms = map[string]string{"contents": "write", "metadata": "read"} })
	if rec := h.importRepo("acme", "widget"); rec.Code != http.StatusOK {
		t.Fatalf("contents:write installation: %d %s", rec.Code, rec.Body)
	}
	if got := h.github.mintsOf("contents")[0].Body["permissions"]; got == nil || got.(map[string]any)["contents"] != "read" {
		t.Fatalf("token requested with %v", got)
	}
}

func TestDynamicAuthorizationBindsTheTokenToTheRepositoryID(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	if rec := h.importRepo("acme", "widget"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	first := h.lastToken()
	if c := h.github.mintsOf("contents")[0]; len(c.RepoIDs) != 1 || c.RepoIDs[0] != 101 || c.Body["repositories"] != nil {
		t.Fatalf("contents token not bound to the repository id: %v", c.Body)
	}
	// The repository is deleted and a different one is created under the same name: its token never carries over.
	h.github.removeRepo("widget")
	h.github.addRepo(fakeRepo{ID: 777, Owner: "acme", Name: "widget", Private: true})
	if rec := h.importRepo("acme", "widget"); rec.Code != http.StatusOK || h.lastToken() == first {
		t.Fatalf("re-created repository reused the old token: %d", rec.Code)
	}
	if got := h.github.mintsOf("contents"); len(got) != 2 || got[1].RepoIDs[0] != 777 {
		t.Fatalf("new token not bound to the new repository id: %v", got)
	}
	if rv := h.github.revokes(); !contains(rv, first) {
		t.Fatalf("the token of the replaced repository was not revoked: %v", rv)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func TestDynamicAuthorizationRepositoryRemovedBetweenCheckAndMint(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	h.github.beforeMint = func(kind string) {
		if kind == "contents" { // GitHub removes it after the live check passed
			h.github.removeRepo("widget")
		}
	}
	mustDeny(t, h, "acme", "widget", "not accessible")
	if h.forgejo.count() != 0 || h.app.cachedTokens() != 0 {
		t.Fatal("import went ahead on a vanished repository")
	}
}

func TestDynamicAuthorizationFailedCheckNeverReturnsACachedToken(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	if rec := h.importRepo("acme", "widget"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	// GitHub errors during the live check: fail closed (502), never "use the cached token instead".
	h.github.onlyKind = "metadata"
	h.github.status = http.StatusInternalServerError
	if rec := h.importRepo("acme", "widget"); rec.Code != http.StatusBadGateway {
		t.Fatalf("a cached token replaced a failed live check: %d", rec.Code)
	}
	if len(h.sentBodies()) != 1 {
		t.Fatal("Forgejo was contacted while authorization could not be confirmed")
	}
}

func TestDynamicAuthorizationDenialDropsTheCachedStatus(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	st := h.integration(http.MethodGet)
	if st.Status != "connected" || st.RepositoryCount != 3 {
		t.Fatalf("status %+v", st)
	}
	h.github.removeRepo("widget")
	// Still inside the cache TTL, the display may lag (it never authorises anything)...
	if st = h.integration(http.MethodGet); st.RepositoryCount != 3 {
		t.Fatalf("expected the cached catalog inside the TTL, got %d repositories", st.RepositoryCount)
	}
	// ...but the first import that discovers the removal invalidates it, so the next read is fresh.
	mustDeny(t, h, "acme", "widget", "not accessible")
	if st = h.integration(http.MethodGet); st.RepositoryCount != 2 || findRepo(st, "acme/widget") != nil {
		t.Fatalf("the cache kept showing a removed repository: %+v", st)
	}
}

func findRepo(st *IntegrationStatus, full string) *IntegrationRepository {
	for i := range st.Repositories {
		if st.Repositories[i].FullName == full {
			return &st.Repositories[i]
		}
	}
	return nil
}

func TestDynamicAuthorizationUnauthorizedCallersCannotNameTheRepositoryID(t *testing.T) {
	// The caller names only owner/repo through clone_addr; ids, scopes and permissions are never accepted.
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	for _, body := range []string{
		`{"clone_addr":"https://github.com/acme/widget","repo_name":"widget","repository_ids":[102]}`,
		`{"clone_addr":"https://github.com/acme/widget","repo_name":"widget","permissions":{"contents":"write"}}`,
		`{"clone_addr":"https://github.com/acme/widget","repo_name":"widget","installation_id":1}`,
	} {
		if rec := h.post(body); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d", body, rec.Code)
		}
	}
	if h.github.hits() != 0 {
		t.Fatal("a malformed request reached GitHub")
	}
}
