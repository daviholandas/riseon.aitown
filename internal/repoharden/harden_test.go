package repoharden

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHardenForgejoAndGitHub(t *testing.T) {
	var seenAuth string
	var seenPath string
	var body map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		seenPath = r.Method + " " + r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	res, err := Harden(context.Background(), Options{
		Provider:       "forgejo",
		BaseURL:        srv.URL,
		Token:          "fj-tok",
		Owner:          "example-org",
		Repo:           "sample-app",
		Branch:         "main",
		RequiredChecks: []string{"ci/verify"},
	})
	if err != nil {
		t.Fatalf("Forgejo Harden failed: %v", err)
	}
	if res.Status != "protected" || seenAuth != "token fj-tok" || seenPath != "POST /api/v1/repos/example-org/sample-app/branch_protections" {
		t.Fatalf("unexpected Forgejo harden result: %+v auth=%q path=%q", res, seenAuth, seenPath)
	}

	resGH, err := Harden(context.Background(), Options{
		Provider:       "github",
		BaseURL:        srv.URL,
		Token:          "gh-tok",
		Owner:          "example-org",
		Repo:           "sample-app",
		Branch:         "main",
		RequiredChecks: []string{"validate"},
	})
	if err != nil {
		t.Fatalf("GitHub Harden failed: %v", err)
	}
	if resGH.Status != "protected" || seenAuth != "Bearer gh-tok" || seenPath != "PUT /repos/example-org/sample-app/branches/main/protection" {
		t.Fatalf("unexpected GitHub harden result: %+v auth=%q path=%q", resGH, seenAuth, seenPath)
	}
}

type recorded struct {
	method, path string
	body         map[string]any
}

func recordingServer(t *testing.T, status func(method, path string) int) (*httptest.Server, *[]recorded) {
	t.Helper()
	var calls []recorded
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		calls = append(calls, recorded{method: r.Method, path: r.URL.Path, body: body})
		code := http.StatusOK
		if status != nil {
			code = status(r.Method, r.URL.Path)
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func strList(t *testing.T, v any) []string {
	t.Helper()
	raw, ok := v.([]any)
	if !ok {
		t.Fatalf("expected a JSON array, got %#v", v)
	}
	out := make([]string, 0, len(raw))
	for _, e := range raw {
		out = append(out, e.(string))
	}
	return out
}

func TestForgejoDefaultPayloadHasNoWhitelistsAndWarns(t *testing.T) {
	srv, calls := recordingServer(t, nil)
	res, err := Harden(context.Background(), Options{Provider: "forgejo", BaseURL: srv.URL, Token: "t", Owner: "o", Repo: "r"})
	if err != nil {
		t.Fatal(err)
	}
	body := (*calls)[0].body
	for _, k := range []string{"enable_approvals_whitelist", "enable_merge_whitelist", "require_signed_commits"} {
		if _, present := body[k]; present {
			t.Fatalf("%s must be omitted by default: %v", k, body)
		}
	}
	if len(res.Warnings) != 2 || len(res.Applied) != 0 {
		t.Fatalf("expected two weaker-than-intended warnings, got %+v", res)
	}
}

func TestForgejoApprovalAndMergeWhitelistsExcludeAgentBots(t *testing.T) {
	srv, calls := recordingServer(t, nil)
	res, err := Harden(context.Background(), Options{
		Provider: "forgejo", BaseURL: srv.URL, Token: "t", Owner: "o", Repo: "r",
		RequiredChecks:          []string{"ci/verify"},
		ApprovalsWhitelistUsers: []string{"maintainer-a"},
		ApprovalsWhitelistTeams: []string{"maintainers"},
		MergeWhitelistUsers:     []string{"maintainer-a"},
		AgentBots:               []string{"engineer-bot", "reviewer-bot", "lead-bot"},
		RequireSignedCommits:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	body := (*calls)[0].body
	if body["enable_approvals_whitelist"] != true || body["enable_merge_whitelist"] != true || body["require_signed_commits"] != true {
		t.Fatalf("whitelists/signing not enabled: %v", body)
	}
	if got := strList(t, body["approvals_whitelist_username"]); len(got) != 1 || got[0] != "maintainer-a" {
		t.Fatalf("approvals_whitelist_username = %v", got)
	}
	if got := strList(t, body["approvals_whitelist_teams"]); len(got) != 1 || got[0] != "maintainers" {
		t.Fatalf("approvals_whitelist_teams = %v", got)
	}
	if got := strList(t, body["merge_whitelist_usernames"]); len(got) != 1 || got[0] != "maintainer-a" {
		t.Fatalf("merge_whitelist_usernames = %v", got)
	}
	if got := strList(t, body["merge_whitelist_teams"]); len(got) != 0 {
		t.Fatalf("empty team list must be an empty array, got %v", got)
	}
	if body["enable_push"] != false {
		t.Fatalf("direct pushes must stay disabled: %v", body)
	}
	if len(res.Warnings) != 0 || len(res.Applied) != 3 {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestWhitelistsRejectAgentBotsBeforeAnyRequest(t *testing.T) {
	srv, calls := recordingServer(t, nil)
	for name, opts := range map[string]Options{
		"approvals": {ApprovalsWhitelistUsers: []string{"Engineer-Bot"}},
		"merge":     {MergeWhitelistUsers: []string{"maintainer-a", "engineer-bot"}},
		"empty":     {MergeWhitelistUsers: []string{" "}},
	} {
		opts.Provider, opts.BaseURL, opts.Token, opts.Owner, opts.Repo = "forgejo", srv.URL, "t", "o", "r"
		opts.AgentBots = []string{"engineer-bot"}
		if _, err := Harden(context.Background(), opts); err == nil {
			t.Fatalf("%s: expected an error", name)
		}
	}
	if len(*calls) != 0 {
		t.Fatalf("no request may be sent when validation fails, got %d", len(*calls))
	}
}

func TestForgejoRuleExistsFallsBackToPatchKeepingFields(t *testing.T) {
	srv, calls := recordingServer(t, func(method, _ string) int {
		if method == http.MethodPost {
			return http.StatusConflict
		}
		return http.StatusOK
	})
	_, err := Harden(context.Background(), Options{
		Provider: "forgejo", BaseURL: srv.URL, Token: "t", Owner: "o", Repo: "r",
		ApprovalsWhitelistUsers: []string{"maintainer-a"}, MergeWhitelistUsers: []string{"maintainer-a"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 2 || (*calls)[1].method != http.MethodPatch || (*calls)[1].path != "/api/v1/repos/o/r/branch_protections/main" {
		t.Fatalf("unexpected calls: %+v", *calls)
	}
	if (*calls)[1].body["enable_merge_whitelist"] != true {
		t.Fatalf("PATCH lost the merge whitelist: %v", (*calls)[1].body)
	}
}

func TestGitHubCodeOwnersLinearHistoryAndSignaturesEndpoint(t *testing.T) {
	srv, calls := recordingServer(t, nil)
	res, err := Harden(context.Background(), Options{
		Provider: "github", BaseURL: srv.URL, Token: "gh", Owner: "o", Repo: "r", Branch: "main",
		RequireCodeOwnerReviews: true, RequireLinearHistory: true, RequireSignedCommits: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 2 {
		t.Fatalf("expected PUT protection then POST required_signatures, got %+v", *calls)
	}
	put, post := (*calls)[0], (*calls)[1]
	if put.method != http.MethodPut || put.path != "/repos/o/r/branches/main/protection" {
		t.Fatalf("unexpected protection call: %+v", put)
	}
	reviews := put.body["required_pull_request_reviews"].(map[string]any)
	if reviews["require_code_owner_reviews"] != true || put.body["required_linear_history"] != true {
		t.Fatalf("code owners / linear history missing: %v", put.body)
	}
	if _, inBody := put.body["required_signatures"]; inBody {
		t.Fatalf("required_signatures is a separate endpoint, not part of the PUT body")
	}
	if post.method != http.MethodPost || post.path != "/repos/o/r/branches/main/protection/required_signatures" {
		t.Fatalf("unexpected signatures call: %+v", post)
	}
	if len(res.Applied) != 3 {
		t.Fatalf("unexpected applied controls: %+v", res)
	}
}

func TestGitHubDefaultsStayUnchangedAndRejectForgejoWhitelists(t *testing.T) {
	srv, calls := recordingServer(t, nil)
	if _, err := Harden(context.Background(), Options{Provider: "github", BaseURL: srv.URL, Token: "gh", Owner: "o", Repo: "r"}); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 {
		t.Fatalf("signatures endpoint must be opt-in, got %d calls", len(*calls))
	}
	body := (*calls)[0].body
	if _, present := body["required_linear_history"]; present {
		t.Fatalf("linear history must be opt-in: %v", body)
	}
	if _, err := Harden(context.Background(), Options{
		Provider: "github", BaseURL: srv.URL, Token: "gh", Owner: "o", Repo: "r", MergeWhitelistUsers: []string{"maintainer-a"},
	}); err == nil {
		t.Fatal("GitHub must reject Forgejo whitelists instead of silently ignoring them")
	}
}

func TestGitHubSignaturesFailureIsReported(t *testing.T) {
	srv, _ := recordingServer(t, func(method, path string) int {
		if method == http.MethodPost {
			return http.StatusForbidden
		}
		return http.StatusOK
	})
	if _, err := Harden(context.Background(), Options{
		Provider: "github", BaseURL: srv.URL, Token: "gh", Owner: "o", Repo: "r", RequireSignedCommits: true,
	}); err == nil {
		t.Fatal("expected required_signatures failure to surface")
	}
}

func TestDefaultRequiredChecksAreTheSecurityGate(t *testing.T) {
	if got := DefaultRequiredChecks("forgejo"); len(got) != 1 || got[0] != "ci/woodpecker/pr/security" {
		t.Fatalf("Forgejo default must be the Woodpecker PR security context, got %v", got)
	}
	if got := DefaultRequiredChecks("GitHub"); len(got) != 1 || got[0] != "security" {
		t.Fatalf("GitHub default must be the security job, got %v", got)
	}
}

// An empty check list must never silently turn the security gate off: Harden falls back to the provider default.
func TestHardenDefaultsToSecurityContextWhenNoChecksGiven(t *testing.T) {
	for provider, want := range map[string]string{"forgejo": "ci/woodpecker/pr/security", "github": "security"} {
		srv, calls := recordingServer(t, nil)
		_, err := Harden(context.Background(), Options{Provider: provider, BaseURL: srv.URL, Token: "t", Owner: "o", Repo: "r", Branch: "main"})
		srv.Close()
		if err != nil {
			t.Fatalf("%s: %v", provider, err)
		}
		body := (*calls)[0].body
		var contexts []any
		switch provider {
		case "forgejo":
			if body["enable_status_check"] != true {
				t.Fatalf("forgejo status check disabled: %v", body)
			}
			contexts, _ = body["status_check_contexts"].([]any)
		case "github":
			contexts, _ = body["required_status_checks"].(map[string]any)["contexts"].([]any)
		}
		if len(contexts) != 1 || contexts[0] != want {
			t.Fatalf("%s: contexts = %v, want [%s]", provider, contexts, want)
		}
	}
}

// The GitHub payload must close force pushes and deletion explicitly and carry no push restriction or bypass
// allowance, because PUT replaces the whole rule and a hand-made weaker rule must not survive it.
func TestGitHubProtectionPayloadBlocksForcePushDeletionAndBypass(t *testing.T) {
	p, applied := GitHubProtectionPayload(Options{RequiredChecks: []string{"validate"}, RequireReviews: 2, RequireCodeOwnerReviews: true})
	if p["enforce_admins"] != true || p["allow_force_pushes"] != false || p["allow_deletions"] != false {
		t.Fatalf("payload: %v", p)
	}
	if v, present := p["restrictions"]; !present || v != nil {
		t.Fatalf("restrictions must be an explicit null: %v", p)
	}
	rv := p["required_pull_request_reviews"].(map[string]any)
	if rv["required_approving_review_count"] != 2 || rv["require_code_owner_reviews"] != true || rv["dismiss_stale_reviews"] != true {
		t.Fatalf("reviews: %v", rv)
	}
	if _, present := rv["bypass_pull_request_allowances"]; present {
		t.Fatalf("no bypass allowance may be set: %v", rv)
	}
	if len(applied) != 1 || applied[0] != "require_code_owner_reviews" {
		t.Fatalf("applied: %v", applied)
	}
}

func TestGitHubProtectionPayloadZeroReviewsStillRequiresAPullRequest(t *testing.T) {
	p, _ := GitHubProtectionPayload(Options{RequiredChecks: []string{"validate"}, RequireReviews: 0})
	rv, ok := p["required_pull_request_reviews"].(map[string]any)
	if !ok {
		t.Fatalf("a zero approval count must still emit required_pull_request_reviews (a pull request stays required): %v", p)
	}
	if n, present := rv["required_approving_review_count"]; !present || n != 0 {
		t.Fatalf("count must be an explicit 0, got %v", rv)
	}
	if _, present := rv["require_code_owner_reviews"]; present {
		t.Fatalf("code owner review is opt-in: %v", rv)
	}
	if p["enforce_admins"] != true || p["allow_force_pushes"] != false || p["allow_deletions"] != false {
		t.Fatalf("%v", p)
	}
}
