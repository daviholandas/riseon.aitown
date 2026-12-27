package credgateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"testing"
)

const sourceRefsTestPath = "/forgejo-import" + SourceRefsPath

func sourceRefsBody(owner, repo string) string {
	return `{"clone_addr":"https://github.com/` + owner + `/` + repo + `.git","repo_name":"` + repo + `"}`
}

func sourceRefsHarness(t *testing.T, refs *fakeSourceRefs) *importHarness {
	t.Helper()
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	h.github.with(func(f *fakeGitHub) { f.refs = refs })
	return h
}

func widgetRefs() *fakeSourceRefs {
	return &fakeSourceRefs{
		Owner: "acme", Repo: "widget", Private: true, Default: "master",
		Branches: []fakeSourceRef{
			{Name: "master", SHA: strings.Repeat("a", 40), Protected: true},
			{Name: "feature/one", SHA: strings.Repeat("b", 40)},
		},
		Tags: []fakeSourceRef{{Name: "v1.0.0", SHA: strings.Repeat("c", 40)}},
	}
}

// The endpoint is the read-only evidence of an import: it answers with a fixed whitelist of validated refs, it
// never proxies or writes anything, and no token, key or raw GitHub body reaches the caller or the audit log.
func TestSourceRefsReturnsSanitizedRefsAndTouchesNothing(t *testing.T) {
	h := sourceRefsHarness(t, widgetRefs())
	rec := serve(h.gw, http.MethodPost, sourceRefsTestPath, strings.NewReader(sourceRefsBody("acme", "widget")), jsonHdr)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	var raw map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if got, want := keysOf(raw), []string{"branches", "default_branch", "private", "repository", "tags", "truncated"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("top-level keys %v, want %v", got, want)
	}
	if got, want := keysOf(raw["branches"].([]any)[0].(map[string]any)), []string{"name", "protected", "sha"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("branch keys %v, want %v", got, want)
	}
	if got, want := keysOf(raw["tags"].([]any)[0].(map[string]any)), []string{"name", "sha"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tag keys %v, want %v", got, want)
	}
	var refs SourceRefs
	if err := json.Unmarshal(rec.Body.Bytes(), &refs); err != nil {
		t.Fatal(err)
	}
	want := SourceRefs{
		Repository: "acme/widget", Private: true, DefaultBranch: "master", Truncated: false,
		Branches: []SourceBranch{
			{SourceRef: SourceRef{Name: "feature/one", SHA: strings.Repeat("b", 40)}},
			{SourceRef: SourceRef{Name: "master", SHA: strings.Repeat("a", 40)}, Protected: true},
		},
		Tags: []SourceRef{{Name: "v1.0.0", SHA: strings.Repeat("c", 40)}},
	}
	if !reflect.DeepEqual(refs, want) {
		t.Fatalf("refs %+v, want %+v", refs, want)
	}

	if bodies := h.sentBodies(); len(bodies) != 0 {
		t.Fatalf("the read-only endpoint reached Forgejo: %q", bodies)
	}
	mints := h.github.mintsOf("contents")
	if len(mints) != 1 || mints[0].Repo != "widget" {
		t.Fatalf("contents mints %+v", mints)
	}
	secrets := append(h.github.issuedTokens(), importerToken, testKeyB64(), "ghs_temp_clone_token_must_not_leak_0123456789")
	for _, secret := range secrets {
		for _, text := range []string{rec.Body.String(), h.audit.String()} {
			if strings.Contains(text, secret) {
				t.Fatalf("secret %.14q… leaked in %.200q", secret, text)
			}
		}
	}
	if !strings.Contains(h.audit.String(), `"path":"/source-refs"`) || !strings.Contains(h.audit.String(), "source refs acme/widget") {
		t.Fatalf("audit line %s", h.audit.String())
	}
}

// Only an authorised POST of a repository that currently belongs to the installation is answered.
func TestSourceRefsRefusesEverythingElse(t *testing.T) {
	h := sourceRefsHarness(t, widgetRefs())
	valid := sourceRefsBody("acme", "widget")
	cases := []struct {
		name, method, target, body string
		hdr                        map[string]string
		want                       int
		code                       string
	}{
		{"get", http.MethodGet, sourceRefsTestPath, "", jsonHdr, http.StatusMethodNotAllowed, ""},
		{"put", http.MethodPut, sourceRefsTestPath, valid, jsonHdr, http.StatusMethodNotAllowed, ""},
		{"query parameters", http.MethodPost, sourceRefsTestPath + "?repo=acme/widget", valid, jsonHdr, http.StatusBadRequest, ""},
		{"no json content type", http.MethodPost, sourceRefsTestPath, valid, nil, http.StatusUnsupportedMediaType, ""},
		{"unknown field", http.MethodPost, sourceRefsTestPath, `{"clone_addr":"https://github.com/acme/widget","repo_name":"widget","ref":"master"}`, jsonHdr, http.StatusBadRequest, ""},
		{"caller credentials", http.MethodPost, sourceRefsTestPath, `{"clone_addr":"https://github.com/acme/widget","repo_name":"widget","auth_token":"ghp_x"}`, jsonHdr, http.StatusForbidden, ""},
		{"not a github source", http.MethodPost, sourceRefsTestPath, `{"clone_addr":"https://gitlab.com/acme/widget","repo_name":"widget"}`, jsonHdr, http.StatusBadRequest, ""},
		{"repo name mismatch", http.MethodPost, sourceRefsTestPath, `{"clone_addr":"https://github.com/acme/widget","repo_name":"gadget"}`, jsonHdr, http.StatusBadRequest, ""},
		{"infrastructure repository", http.MethodPost, sourceRefsTestPath, sourceRefsBody("acme", "riseon.aitown"), jsonHdr, http.StatusForbidden, ""},
		{"outside the installation", http.MethodPost, sourceRefsTestPath, sourceRefsBody("acme", "newrepo"), jsonHdr, http.StatusForbidden, MigrationSourceDeniedCode},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := serve(h.gw, tc.method, tc.target, strings.NewReader(tc.body), tc.hdr)
			if rec.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.want, rec.Body)
			}
			if tc.code != "" && !strings.Contains(rec.Body.String(), `"code":"`+tc.code+`"`) {
				t.Fatalf("body %s does not carry code %s", rec.Body, tc.code)
			}
		})
	}
	if bodies := h.sentBodies(); len(bodies) != 0 {
		t.Fatalf("a refused request reached Forgejo: %q", bodies)
	}
	if h.github.contentsCount() != 0 {
		t.Fatalf("a contents token was minted for a refused request: %d", h.github.contentsCount())
	}
}

// A source with more refs than the listing bound is reported as truncated, never cut silently.
func TestSourceRefsPaginatesAndReportsTruncation(t *testing.T) {
	build := func(n int) *fakeSourceRefs {
		refs := &fakeSourceRefs{Owner: "acme", Repo: "widget", Private: true, Default: "b0000"}
		for i := range n {
			refs.Branches = append(refs.Branches, fakeSourceRef{Name: fmt.Sprintf("b%04d", i), SHA: strings.Repeat("d", 40)})
		}
		return refs
	}
	for _, tc := range []struct {
		name              string
		count             int
		wantBranches      int
		wantTruncated     bool
	}{
		{"two pages", 150, 150, false},
		{"beyond the bound", sourceRefsPageSize*sourceRefsMaxPages + 1, sourceRefsPageSize * sourceRefsMaxPages, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := sourceRefsHarness(t, build(tc.count))
			rec := serve(h.gw, http.MethodPost, sourceRefsTestPath, strings.NewReader(sourceRefsBody("acme", "widget")), jsonHdr)
			if rec.Code != http.StatusOK {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			var refs SourceRefs
			if err := json.Unmarshal(rec.Body.Bytes(), &refs); err != nil {
				t.Fatal(err)
			}
			if len(refs.Branches) != tc.wantBranches || refs.Truncated != tc.wantTruncated {
				t.Fatalf("branches %d truncated %t, want %d %t", len(refs.Branches), refs.Truncated, tc.wantBranches, tc.wantTruncated)
			}
			names := make([]string, 0, len(refs.Branches))
			for _, b := range refs.Branches {
				names = append(names, b.Name)
			}
			if !sort.StringsAreSorted(names) {
				t.Fatalf("branches are not sorted: %v", names[:5])
			}
		})
	}
}

// An entry the gateway cannot validate fails the whole read: it never reports a partial listing as evidence.
func TestSourceRefsFailsClosedOnUnusableEntries(t *testing.T) {
	for _, tc := range []struct {
		name string
		refs *fakeSourceRefs
	}{
		{"branch name with control characters", &fakeSourceRefs{Owner: "acme", Repo: "widget", Default: "master",
			Branches: []fakeSourceRef{{Name: "bad\nname", SHA: strings.Repeat("a", 40)}}}},
		{"branch sha that is not a sha", &fakeSourceRefs{Owner: "acme", Repo: "widget", Default: "master",
			Branches: []fakeSourceRef{{Name: "master", SHA: "not-a-sha"}}}},
		{"tag name that is not a ref", &fakeSourceRefs{Owner: "acme", Repo: "widget", Default: "master",
			Tags: []fakeSourceRef{{Name: "refs/../evil", SHA: strings.Repeat("a", 40)}}}},
		{"unusable default branch", &fakeSourceRefs{Owner: "acme", Repo: "widget", Default: "bad branch\nname"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := sourceRefsHarness(t, tc.refs)
			rec := serve(h.gw, http.MethodPost, sourceRefsTestPath, strings.NewReader(sourceRefsBody("acme", "widget")), jsonHdr)
			if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"code":"`+SourceRefsFailedCode+`"`) {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			for _, text := range []string{rec.Body.String(), h.audit.String()} {
				if strings.Contains(text, "bad") || strings.Contains(text, "not-a-sha") || strings.Contains(text, "evil") {
					t.Fatalf("untrusted GitHub text was echoed: %.200q", text)
				}
			}
		})
	}
}

// Without the migration configuration the route is disabled: the endpoint answers 503 and never calls GitHub.
func TestSourceRefsNeedsAConfiguredRoute(t *testing.T) {
	env := migrationEnv()
	for _, name := range migrationEnvNames {
		delete(env, name)
	}
	h := newImportHarness(t, noopUpstream, env, "203.0.113.7", nil)
	rec := serve(h.gw, http.MethodPost, sourceRefsTestPath, strings.NewReader(sourceRefsBody("acme", "widget")), jsonHdr)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if h.github.hits() != 0 || len(h.sentBodies()) != 0 {
		t.Fatalf("an unconfigured route called out: github %d forgejo %d", h.github.hits(), len(h.sentBodies()))
	}
}
