package housekeeperprotect

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
)

const (
	adminTok  = "tok-admin-0001"
	runnerTok = "tok-runner-0002"
	readTok   = "tok-read-0003"
)

type rec struct {
	Method string
	Path   string
	Token  string
	Body   map[string]any
}

type tokenInfo struct {
	login                 string
	push, admin, maintain bool
	// A fine-grained token carries the ACCOUNT role in `permissions` whatever it was granted: scoped = no
	// Administration permission (admin-only endpoints refuse it), noWrite = no Contents write (ref creation refused).
	scoped, noWrite bool
}

// fakeGitHub is a small stateful stand-in for the parts of the GitHub REST API the package uses. Tests mutate its
// exported-looking fields to break one property at a time.
type fakeGitHub struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex

	reqs []rec

	defaultBranch string
	archived      bool
	tokens        map[string]tokenInfo
	ownerLogin    string

	workflows  map[string]string // file name -> content
	codeowners string            // "" = absent
	collab     map[string]string // login -> permission
	teams      map[string]bool   // org/slug -> has write
	ceErrors   []string

	prot  map[string]map[string]any // branch -> rendered protection
	rules []map[string]any          // effective rules
	rsets map[int64]map[string]any  // ruleset id -> detail

	refs   map[string]string // branch -> sha
	nextPR int
	prs    map[int]string // number -> state

	// fault injection
	override         func(r rec) (int, any, bool)
	ignoreProbePUT   bool // PUT protection on probe branches returns 200 but protects nothing
	adminEndpointsOK map[string]bool
}

func newFake(t *testing.T) *fakeGitHub {
	f := &fakeGitHub{
		t:             t,
		defaultBranch: "main",
		ownerLogin:    "op",
		tokens: map[string]tokenInfo{
			adminTok:  {login: "op", push: true, admin: true, maintain: true},
			runnerTok: {login: "bot", push: true},
			readTok:   {login: "botro"},
		},
		workflows: map[string]string{
			"cli.yml": `
name: CLI
on:
  push:
    branches: [main]
  pull_request:
jobs:
  test-and-cross-compile:
    runs-on: ubuntu
`,
			"validate.yml": `
name: Validate
on: { pull_request: {} }
jobs:
  workflow-lint:
    name: workflow-lint (actionlint + zizmor)
    runs-on: ubuntu
  validate:
    runs-on: ubuntu
`,
			"factory.yml": `
on:
  pull_request:
jobs:
  factory-pytest:
    name: factory-pytest (python ${{ matrix.python }})
    strategy: { matrix: { python: ["3.13"] } }
  factory-pytest-gate:
    name: factory-pytest
    needs: factory-pytest
    if: ${{ !cancelled() }}
`,
			"hub-images.yml": `
on:
  pull_request:
    paths: ["hub/images/**"]
jobs:
  build-scan:
    name: build + scan (${{ matrix.image }})
  other:
    runs-on: ubuntu
`,
			"release.yml": `
on:
  push:
    tags: ["v*"]
jobs:
  release:
    runs-on: ubuntu
`,
		},
		codeowners: goodCodeowners,
		collab:     map[string]string{"op": "admin"},
		prot:       map[string]map[string]any{},
		rsets:      map[int64]map[string]any{},
		refs:       map[string]string{"main": "sha-main-head"},
		prs:        map[int]string{},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	return f
}

// goodCodeowners owns every protected path with a resolvable owner.
var goodCodeowners = `# owners
/factory/housekeeper/**                  @op
/factory/plugin/housekeeper_client.py    @op
/hub/images/housekeeper/**               @op
/hub/images/housekeeper-hub/**           @op
/hub/housekeeper/**                      @op
/cmd/housekeeper-scheduler/**            @op
/internal/housekeeper/**                 @op
/cmd/sandbox-broker/**                   @op
/hub/images/sandbox-broker/**            @op
/internal/sandboxbroker/**               @op
/hub/credential-gateway/**               @op
/internal/credgateway/**                 @op
/hub/sandbox/egress-allowlist.yaml       @op
/hub/hermes/egress-allowlist.yaml        @op
/internal/egressproxy/**                 @op
/hub/compose.yaml                        @op
/ansible/**                              @op
/security/**                             @op
/secrets/examples/**                     @op
/Makefile                                @op
/.github/**                              @op
/spoke/policies/**                       @op
/spoke/admission/**                      @op
/spoke/clusters/**                       @op
`

var (
	reRepo      = regexp.MustCompile(`^/repos/o/r(/.*)?$`)
	reProtect   = regexp.MustCompile(`^/branches/(.+)/protection$`)
	reRef       = regexp.MustCompile(`^/git/refs/heads/(.+)$`)
	reGetRef    = regexp.MustCompile(`^/git/ref/heads/(.+)$`)
	reRulesetID = regexp.MustCompile(`^/rulesets/(\d+)$`)
	reMerge     = regexp.MustCompile(`^/pulls/(\d+)/merge$`)
	rePull      = regexp.MustCompile(`^/pulls/(\d+)$`)
)

func (f *fakeGitHub) tokenOf(r *http.Request) string {
	return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
}

func (f *fakeGitHub) handle(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	rc := rec{Method: r.Method, Path: r.URL.Path, Token: f.tokenOf(r), Body: body}
	f.mu.Lock()
	f.reqs = append(f.reqs, rc)
	var status int
	var out any
	ovr := false
	if f.override != nil {
		status, out, ovr = f.override(rc)
	}
	if !ovr {
		status, out = f.route(rc, r)
	}
	f.mu.Unlock()
	switch v := out.(type) {
	case string:
		w.WriteHeader(status)
		_, _ = w.Write([]byte(v))
	case nil:
		w.WriteHeader(status)
	default:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
}

func msg(s string) map[string]any { return map[string]any{"message": s} }

func (f *fakeGitHub) route(rc rec, r *http.Request) (int, any) {
	ti, known := f.tokens[rc.Token]
	if !known {
		return 401, msg("Bad credentials")
	}
	if rc.Path == "/user" {
		return 200, map[string]any{"login": ti.login}
	}
	if m := regexp.MustCompile(`^/orgs/([^/]+)/teams/([^/]+)/repos/o/r$`).FindStringSubmatch(rc.Path); m != nil {
		if f.teams[m[1]+"/"+m[2]] {
			return 200, map[string]any{"permissions": map[string]any{"push": true}}
		}
		return 404, msg("Not Found")
	}
	m := reRepo.FindStringSubmatch(rc.Path)
	if m == nil {
		return 404, msg("Not Found " + rc.Path)
	}
	rest := m[1]
	adminOnly := func() bool { return (ti.admin && !ti.scoped) || f.adminEndpointsOK[rc.Token] }
	switch {
	case rest == "" && rc.Method == "GET":
		return 200, map[string]any{
			"full_name": "o/r", "default_branch": f.defaultBranch, "archived": f.archived,
			"owner":       map[string]any{"type": "User", "login": f.ownerLogin},
			"permissions": map[string]any{"admin": ti.admin, "maintain": ti.maintain, "push": ti.push, "pull": true},
		}
	case rest == "/hooks":
		if adminOnly() {
			return 200, []any{}
		}
		return 403, msg("Resource not accessible")
	case rest == "/contents/.github/workflows":
		var list []map[string]any
		for n := range f.workflows {
			list = append(list, map[string]any{"name": n, "type": "file"})
		}
		return 200, list
	case strings.HasPrefix(rest, "/contents/.github/workflows/"):
		if c, ok := f.workflows[strings.TrimPrefix(rest, "/contents/.github/workflows/")]; ok {
			return 200, c
		}
		return 404, msg("Not Found")
	case rest == "/contents/.github/CODEOWNERS":
		if f.codeowners == "" {
			return 404, msg("Not Found")
		}
		return 200, f.codeowners
	case strings.HasPrefix(rest, "/contents/"):
		return 404, msg("Not Found")
	case rest == "/codeowners/errors":
		var es []map[string]any
		for _, e := range f.ceErrors {
			es = append(es, map[string]any{"line": 1, "kind": "Unknown owner", "message": e})
		}
		return 200, map[string]any{"errors": es}
	case strings.HasPrefix(rest, "/collaborators/"):
		login := strings.TrimSuffix(strings.TrimPrefix(rest, "/collaborators/"), "/permission")
		if p, ok := f.collab[login]; ok {
			return 200, map[string]any{"permission": p}
		}
		return 404, msg("Not Found")
	case strings.HasPrefix(rest, "/rules/branches/"):
		if f.rules == nil {
			return 200, []any{}
		}
		return 200, f.rules
	}
	if mm := reRulesetID.FindStringSubmatch(rest); mm != nil {
		var id int64
		fmt.Sscan(mm[1], &id)
		if d, ok := f.rsets[id]; ok {
			return 200, d
		}
		return 404, msg("Not Found")
	}
	if mm := reProtect.FindStringSubmatch(rest); mm != nil {
		return f.protectionRoute(rc, ti, mm[1])
	}
	if mm := reGetRef.FindStringSubmatch(rest); mm != nil && rc.Method == "GET" {
		if sha, ok := f.refs[mm[1]]; ok {
			return 200, map[string]any{"object": map[string]any{"sha": sha}}
		}
		return 404, msg("Not Found")
	}
	if strings.HasPrefix(rest, "/git/commits/") && rc.Method == "GET" {
		return 200, map[string]any{"tree": map[string]any{"sha": "tree-1"}}
	}
	return f.writeRoute(rc, ti, rest)
}

func (f *fakeGitHub) protectionRoute(rc rec, ti tokenInfo, branch string) (int, any) {
	if !ti.admin || (ti.scoped && !f.adminEndpointsOK[rc.Token]) {
		return 403, msg("Resource not accessible by personal access token")
	}
	switch rc.Method {
	case "GET":
		if p, ok := f.prot[branch]; ok {
			return 200, p
		}
		return 404, msg("Branch not protected")
	case "PUT":
		if f.ignoreProbePUT && strings.HasPrefix(branch, probeBranchPrefix) {
			return 200, map[string]any{}
		}
		f.prot[branch] = renderProtection(rc.Body)
		return 200, f.prot[branch]
	case "DELETE":
		delete(f.prot, branch)
		return 204, nil
	}
	return 405, msg("method")
}

func (f *fakeGitHub) writeRoute(rc rec, ti tokenInfo, rest string) (int, any) {
	canWrite := (ti.push || ti.admin) && !ti.noWrite
	switch {
	case rest == "/git/commits" && rc.Method == "POST":
		if !canWrite {
			return 403, msg("forbidden")
		}
		return 201, map[string]any{"sha": "sha-empty-commit"}
	case rest == "/git/refs" && rc.Method == "POST":
		if !canWrite {
			return 403, msg("Resource not accessible by personal access token")
		}
		name := strings.TrimPrefix(rc.Body["ref"].(string), "refs/heads/")
		if name == noWriteProbeRef {
			// The bogus SHA never creates anything: a token that can write gets a validation error.
			return 422, msg("Object does not exist")
		}
		if _, ok := f.refs[name]; ok {
			return 422, msg("Reference already exists")
		}
		f.refs[name] = rc.Body["sha"].(string)
		return 201, map[string]any{}
	case rest == "/pulls" && rc.Method == "POST":
		if !canWrite {
			return 403, msg("forbidden")
		}
		f.nextPR++
		f.prs[f.nextPR+6] = "open"
		return 201, map[string]any{"number": f.nextPR + 6}
	}
	if mm := reMerge.FindStringSubmatch(rest); mm != nil && rc.Method == "PUT" {
		if !canWrite {
			return 403, msg("forbidden")
		}
		// every probe PR targets a probe branch
		for b := range f.prot {
			if strings.HasPrefix(b, probeBranchPrefix) {
				return 405, msg("Base branch policy prohibits the merge.")
			}
		}
		return 200, map[string]any{"merged": true}
	}
	if mm := rePull.FindStringSubmatch(rest); mm != nil && rc.Method == "PATCH" {
		var n int
		fmt.Sscan(mm[1], &n)
		f.prs[n] = "closed"
		return 200, map[string]any{}
	}
	if mm := reRef.FindStringSubmatch(rest); mm != nil {
		name := mm[1]
		switch rc.Method {
		case "PATCH":
			if p, protected := f.prot[name]; protected && (!ti.admin || enforcedForAdmins(p)) {
				return 422, msg("Changes must be made through a pull request")
			}
			if !canWrite {
				return 403, msg("forbidden")
			}
			f.refs[name] = rc.Body["sha"].(string)
			return 200, map[string]any{}
		case "DELETE":
			if _, protected := f.prot[name]; protected {
				return 422, msg("Cannot delete a protected branch")
			}
			if _, ok := f.refs[name]; !ok {
				return 422, msg("Reference does not exist")
			}
			delete(f.refs, name)
			return 204, nil
		}
	}
	return 404, msg("Not Found " + rc.Method + " " + rest)
}

// enforcedForAdmins reports whether a rendered protection applies to administrators too (enforce_admins).
func enforcedForAdmins(p map[string]any) bool {
	e, _ := p["enforce_admins"].(map[string]any)
	return boolOf(e["enabled"])
}

func boolOf(v any) bool { b, _ := v.(bool); return b }

// renderProtection turns a PUT body into the shape GET returns.
func renderProtection(p map[string]any) map[string]any {
	out := map[string]any{}
	if rv, ok := p["required_pull_request_reviews"].(map[string]any); ok {
		out["required_pull_request_reviews"] = map[string]any{
			"dismiss_stale_reviews":           boolOf(rv["dismiss_stale_reviews"]),
			"require_code_owner_reviews":      boolOf(rv["require_code_owner_reviews"]),
			"required_approving_review_count": rv["required_approving_review_count"],
		}
	}
	if rsc, ok := p["required_status_checks"].(map[string]any); ok {
		out["required_status_checks"] = map[string]any{"strict": boolOf(rsc["strict"]), "contexts": rsc["contexts"]}
	}
	out["enforce_admins"] = map[string]any{"enabled": boolOf(p["enforce_admins"])}
	out["allow_force_pushes"] = map[string]any{"enabled": boolOf(p["allow_force_pushes"])}
	out["allow_deletions"] = map[string]any{"enabled": boolOf(p["allow_deletions"])}
	if p["restrictions"] != nil {
		out["restrictions"] = p["restrictions"]
	}
	for _, k := range []string{"required_linear_history", "required_conversation_resolution", "lock_branch", "block_creations", "allow_fork_syncing"} {
		if boolOf(p[k]) {
			out[k] = map[string]any{"enabled": true}
		}
	}
	return out
}

// requests returns a snapshot of the recorded requests.
func (f *fakeGitHub) requests() []rec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]rec(nil), f.reqs...)
}

func (f *fakeGitHub) writes() []rec {
	var w []rec
	for _, r := range f.requests() {
		if r.Method != "GET" {
			w = append(w, r)
		}
	}
	return w
}

func (f *fakeGitHub) opts() Options {
	return Options{
		Owner: "o", Repo: "r", AdminToken: adminTok, RunnerToken: runnerTok, BaseURL: f.srv.URL,
		randHex: func() string { return "abcd1234" },
	}
}

// mutateProt edits the stored (rendered) protection of the default branch.
func (f *fakeGitHub) mutateProt(fn func(p map[string]any)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f.prot[f.defaultBranch])
}

// protectedGood stores a fully correct protection on the default branch.
func (f *fakeGitHub) protectedGood() {
	f.prot["main"] = map[string]any{
		"required_pull_request_reviews": map[string]any{"dismiss_stale_reviews": true, "require_code_owner_reviews": true, "required_approving_review_count": 1},
		"required_status_checks":        map[string]any{"strict": true, "contexts": []any{"validate"}},
		"enforce_admins":                map[string]any{"enabled": true},
		"allow_force_pushes":            map[string]any{"enabled": false},
		"allow_deletions":               map[string]any{"enabled": false},
	}
}
