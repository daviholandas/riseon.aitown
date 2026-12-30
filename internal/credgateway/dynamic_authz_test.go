package credgateway

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func mustDeny(t *testing.T, h *githubAppHarness, owner, repo, wantReason string) {
	t.Helper()
	token, err := h.token(owner, repo)
	var denied *authzError
	if token != "" || !errors.As(err, &denied) || !strings.Contains(err.Error(), wantReason) {
		t.Fatalf("expected denial containing %q, got %v", wantReason, err)
	}
	h.assertNoAppSecrets(t, err.Error())
}

func TestDynamicAuthorizationFollowsInstallationMembership(t *testing.T) {
	h := newGitHubAppHarness(t)
	mustDeny(t, h, "acme", "newrepo", "not accessible")
	if h.github.contentsCount() != 0 {
		t.Fatal("worker token minted outside the installation")
	}

	h.github.addRepo(fakeRepo{ID: 201, Owner: "acme", Name: "newrepo"})
	first := h.mustToken(t, "acme", "newrepo")
	if h.app.cachedTokens() != 1 {
		t.Fatal("token was not cached")
	}
	h.github.removeRepo("newrepo")
	mustDeny(t, h, "acme", "newrepo", "not accessible")
	if h.app.cachedTokens() != 0 || !slices.Contains(h.github.revokes(), first) {
		t.Fatal("the removed repository's token was not invalidated and revoked")
	}

	h.github.addRepo(fakeRepo{ID: 201, Owner: "acme", Name: "newrepo"})
	if h.mustToken(t, "acme", "newrepo") == first {
		t.Fatal("re-added repository reused a revoked token")
	}
	h.mustToken(t, "acme", "widget")
}

func TestDynamicAuthorizationIgnoresTheLegacyRepositoryListEnvironment(t *testing.T) {
	t.Setenv("AITOWN_IMPORT_GITHUB_REPOSITORIES", "acme/widget, acme/secret")
	h := newGitHubAppHarness(t)
	h.mustToken(t, "acme", "gadget.v2")
	mustDeny(t, h, "acme", "secret", "not accessible")
}

func TestDynamicAuthorizationRepositoryRemovedAfterTokenWasCached(t *testing.T) {
	h := newGitHubAppHarness(t)
	first := h.mustToken(t, "acme", "widget")
	h.clock.Advance(5 * time.Minute)
	h.github.removeRepo("widget")
	mustDeny(t, h, "acme", "widget", "not accessible")
	if h.github.contentsCount() != 1 || !slices.Contains(h.github.revokes(), first) {
		t.Fatal("removal allowed a worker token or skipped revocation")
	}
	before := h.github.kindCount("metadata")
	mustDeny(t, h, "acme", "widget", "not accessible")
	if h.github.kindCount("metadata") != before+1 {
		t.Fatal("a denial was served without checking GitHub again")
	}
}

func TestDynamicAuthorizationOwnerMismatchFailsClosed(t *testing.T) {
	h := newGitHubAppHarness(t)
	mustDeny(t, h, "evil", "widget", "owner does not match")
	h.mustToken(t, "acme", "widget")
	h.github.with(func(f *fakeGitHub) { f.account = "newowner" })
	mustDeny(t, h, "acme", "widget", "owner does not match")
	if h.app.cachedTokens() != 0 {
		t.Fatal("token survived an account change")
	}
	h = newGitHubAppHarness(t)
	h.github.mutate = func(m map[string]any, _ *mintCall) {
		m["repositories"] = []map[string]any{{"id": 101, "name": "widget", "full_name": "evil/widget"}}
	}
	token, err := h.token("acme", "widget")
	if token != "" || err == nil || h.github.contentsCount() != 0 {
		t.Fatal("foreign repository authorized or a worker token minted")
	}
}

func TestDynamicAuthorizationSuspendedInstallationFailsClosedAndRecovers(t *testing.T) {
	h := newGitHubAppHarness(t)
	widget := h.mustToken(t, "acme", "widget")
	gadget := h.mustToken(t, "acme", "gadget.v2")
	if h.app.cachedTokens() != 2 {
		t.Fatal("both repository tokens must be cached")
	}
	h.github.with(func(f *fakeGitHub) { f.suspended = true })
	mustDeny(t, h, "acme", "widget", "suspended")
	revoked := h.github.revokes()
	if h.app.cachedTokens() != 0 || !slices.Contains(revoked, widget) || !slices.Contains(revoked, gadget) {
		t.Fatal("cached tokens survived suspension")
	}
	mustDeny(t, h, "acme", "gadget.v2", "suspended")
	h.github.with(func(f *fakeGitHub) { f.suspended = false })
	h.mustToken(t, "acme", "widget")
}

func TestDynamicAuthorizationRequiresSelectedRepositoriesAndWorkerPermissions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*fakeGitHub)
		reason string
	}{
		{"all repositories", func(f *fakeGitHub) { f.selection = "all" }, "must be limited to selected repositories"},
		{"no selection", func(f *fakeGitHub) { f.selection = "" }, "must be limited to selected repositories"},
		{"no contents permission", func(f *fakeGitHub) { delete(f.perms, "contents") }, "lacks the contents:write permission"},
		{"contents none", func(f *fakeGitHub) { f.perms["contents"] = "" }, "lacks the contents:write permission"},
		{"contents read", func(f *fakeGitHub) { f.perms["contents"] = "read" }, "lacks the contents:write permission"},
		{"pull requests read", func(f *fakeGitHub) { f.perms["pull_requests"] = "read" }, "lacks the pull_requests:write permission"},
		{"issues missing", func(f *fakeGitHub) { delete(f.perms, "issues") }, "lacks the issues:read permission"},
		{"workflows", func(f *fakeGitHub) { f.perms["workflows"] = "write" }, "prohibited workflows permission"},
		{"administration", func(f *fakeGitHub) { f.perms["administration"] = "read" }, "prohibited administration permission"},
		{"installation uninstalled", func(f *fakeGitHub) { f.missing = true }, "installation was not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newGitHubAppHarness(t)
			h.mustToken(t, "acme", "widget")
			h.github.with(tc.change)
			mints := h.github.count()
			mustDeny(t, h, "acme", "widget", tc.reason)
			if h.github.count() != mints || h.app.cachedTokens() != 0 {
				t.Fatal("an unusable installation minted or kept a worker token")
			}
		})
	}

	h := newGitHubAppHarness(t)
	h.github.with(func(f *fakeGitHub) { f.perms["issues"] = "write" })
	h.mustToken(t, "acme", "widget")
	if got := h.github.mintsOf("contents")[0].Body["permissions"]; got.(map[string]any)["issues"] != "read" {
		t.Fatal("a broader installation grant widened the worker token")
	}
}

func TestDynamicAuthorizationBindsTheTokenToTheRepositoryID(t *testing.T) {
	h := newGitHubAppHarness(t)
	first := h.mustToken(t, "acme", "widget")
	if c := h.github.mintsOf("contents")[0]; len(c.RepoIDs) != 1 || c.RepoIDs[0] != 101 || c.Body["repositories"] != nil {
		t.Fatal("worker token not bound exclusively to the repository ID")
	}
	h.github.removeRepo("widget")
	h.github.addRepo(fakeRepo{ID: 777, Owner: "acme", Name: "widget"})
	if h.mustToken(t, "acme", "widget") == first {
		t.Fatal("re-created repository reused the old token")
	}
	mints := h.github.mintsOf("contents")
	if len(mints) != 2 || len(mints[1].RepoIDs) != 1 || mints[1].RepoIDs[0] != 777 {
		t.Fatal("new token not bound to the new repository ID")
	}
	if !slices.Contains(h.github.revokes(), first) {
		t.Fatal("the token of the replaced repository was not revoked")
	}
}

func TestDynamicAuthorizationRepositoryRemovedBetweenCheckAndMint(t *testing.T) {
	h := newGitHubAppHarness(t)
	h.github.beforeMint = func(kind string) {
		if kind == "contents" {
			h.github.removeRepo("widget")
		}
	}
	mustDeny(t, h, "acme", "widget", "not accessible")
	if h.app.cachedTokens() != 0 || h.github.contentsCount() != 1 {
		t.Fatal("repository vanished during mint but the result was cached or the mint was not reached")
	}
}

func TestDynamicAuthorizationFailedCheckNeverReturnsACachedToken(t *testing.T) {
	h := newGitHubAppHarness(t)
	h.mustToken(t, "acme", "widget")
	h.github.onlyKind, h.github.status = "metadata", http.StatusInternalServerError
	token, err := h.token("acme", "widget")
	var failure *githubHTTPError
	if token != "" || !errors.As(err, &failure) || failure.status != http.StatusInternalServerError || h.github.contentsCount() != 1 {
		t.Fatal("a failed live check reused a cached token or reached a worker mint")
	}
}
