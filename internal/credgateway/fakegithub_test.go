package credgateway

import (
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// mintCall is one `POST /app/installations/{id}/access_tokens` seen by the fake GitHub.
type mintCall struct {
	Host    string
	Path    string
	JWT     string
	JWTErr  string // non-empty when the App JWT did not verify
	Body    map[string]any
	Header  http.Header
	Kind    string // "contents", "metadata" (a repository-scoped check) or "catalog" (no repository scope)
	Repo    string // first requested repository name (by name, or resolved from its id)
	RepoIDs []int64
	Token   string // token issued in the response (empty on failure)
}

type fakeRepo struct {
	ID       int64
	Owner    string
	Name     string
	Private  bool
	Archived bool
	Default  string
}

type fakeTokenInfo struct {
	revoked bool
	perms   map[string]string
}

// fakeTreeEntry is one entry of the fake source tree.
type fakeTreeEntry struct {
	Path string
	Mode string
	Type string
	SHA  string
}

// fakeSnapshot is the fixed revision the fake serves to a contents:read installation token (snapshot tests).
type fakeSnapshot struct {
	Owner     string
	Repo      string
	Branches  map[string]string // branch -> commit sha
	Trees     map[string]string // commit sha -> tree sha
	Entries   []fakeTreeEntry
	Blobs     map[string][]byte // blob sha -> content
	Truncated bool
}

// fakeSourceRef is one ref the fake serves to a contents:read installation token (source-refs tests).
type fakeSourceRef struct {
	Name      string
	SHA       string
	Protected bool
}

// fakeSourceRefs is the repository description, branches and tags the fake serves for the read-only refs listing.
type fakeSourceRefs struct {
	Owner    string
	Repo     string
	Private  bool
	Default  string
	Branches []fakeSourceRef
	Tags     []fakeSourceRef
}

// fakeGitHub is a GitHub API stand-in that really verifies the RS256 App JWT against the App public key and
// answers like GitHub does about ONE installation, with hooks to make it lie. Every field below the hooks is
// guarded by mu; tests change it through the setters.
type fakeGitHub struct {
	t     *testing.T
	pub   *rsa.PublicKey
	clock *fakeClock
	srv   *httptest.Server

	// Behaviour hooks for the token mint, set before requests are served.
	status     int                                 // overrides the 201 of a mint
	raw        *string                             // overrides the mint response body entirely
	location   string                              // makes the mint answer a redirect
	mutate     func(m map[string]any, c *mintCall) // edits the valid response
	token      func(repo string, n int) string     // token generator
	delay      time.Duration
	onlyKind   string            // when set, status/raw/location apply only to mints of that kind
	beforeMint func(kind string) // runs when a mint request arrives, before GitHub decides (to change state mid-flow)

	mu            sync.Mutex
	account       string // installation account login
	accountType   string
	selection     string // repository_selection of the installation
	suspended     bool
	missing       bool              // the installation does not exist (404)
	perms         map[string]string // permissions granted to the installation
	repos         []fakeRepo
	appStatus     int // overrides GET /app
	installStatus int // overrides GET /app/installations/{id}
	listStatus    int // overrides GET /installation/repositories
	listJunk      bool
	calls         []*mintCall
	revoked       []string
	other         []string // unexpected requests
	issued        []string
	hitCount      int
	tokens        map[string]*fakeTokenInfo
	listCalls     int
	jwts          []string // every App JWT presented to any endpoint
	snapshot      *fakeSnapshot
	refs          *fakeSourceRefs
}

func newFakeGitHub(t *testing.T, clock *fakeClock) *fakeGitHub {
	f := &fakeGitHub{
		t: t, pub: &testKey(0).PublicKey, clock: clock,
		account: "acme", accountType: "Organization", selection: "selected",
		perms: map[string]string{"contents": "read", "metadata": "read"},
		repos: []fakeRepo{
			{ID: 101, Owner: "acme", Name: "widget", Private: true, Default: "main"},
			{ID: 102, Owner: "acme", Name: "gadget.v2", Private: true, Default: "trunk"},
			{ID: 103, Owner: "acme", Name: "Repo_1", Private: true, Default: "main"},
		},
		tokens: map[string]*fakeTokenInfo{},
	}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	return f
}

// with runs fn under the fake's lock (to change the installation or its repositories between requests).
func (f *fakeGitHub) with(fn func(f *fakeGitHub)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeGitHub) removeRepo(name string) {
	f.with(func(f *fakeGitHub) {
		kept := f.repos[:0:0]
		for _, r := range f.repos {
			if !strings.EqualFold(r.Name, name) {
				kept = append(kept, r)
			}
		}
		f.repos = kept
	})
}

func (f *fakeGitHub) addRepo(r fakeRepo) {
	f.with(func(f *fakeGitHub) { f.repos = append(f.repos, r) })
}

// count is the number of token mints of every kind; contentsCount only those scoped to contents:read.
func (f *fakeGitHub) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeGitHub) kindCount(kind string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c.Kind == kind {
			n++
		}
	}
	return n
}

func (f *fakeGitHub) contentsCount() int { return f.kindCount("contents") }

// hits counts every request the fake received (any endpoint).
func (f *fakeGitHub) hits() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hitCount
}

func (f *fakeGitHub) mints() []*mintCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*mintCall(nil), f.calls...)
}

func (f *fakeGitHub) mintsOf(kind string) []*mintCall {
	var out []*mintCall
	for _, c := range f.mints() {
		if c.Kind == kind {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeGitHub) revokes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.revoked...)
}

func (f *fakeGitHub) issuedTokens() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.issued...)
}

func (f *fakeGitHub) jwtsSeen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.jwts...)
}

func (f *fakeGitHub) otherRequests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.other...)
}

func (f *fakeGitHub) handle(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.mu.Lock()
	f.hitCount++
	f.mu.Unlock()
	instPath := "/app/installations/" + testInstallationID
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/app":
		f.handleApp(w, bearer)
	case r.Method == http.MethodGet && r.URL.Path == instPath:
		f.handleInstallation(w, bearer)
	case r.Method == http.MethodPost && r.URL.Path == instPath+"/access_tokens":
		f.handleMint(w, r, body, bearer)
	case r.Method == http.MethodGet && r.URL.Path == "/installation/repositories":
		f.handleList(w, r, bearer)
	case strings.HasPrefix(r.URL.Path, "/repos/") && f.hasRefs():
		f.handleRefs(w, r, bearer)
	case strings.HasPrefix(r.URL.Path, "/repos/") && f.hasSnapshot():
		f.handleSnapshot(w, r, bearer)
	case r.Method == http.MethodDelete && r.URL.Path == "/installation/token":
		f.mu.Lock()
		f.revoked = append(f.revoked, bearer)
		if info := f.tokens[bearer]; info != nil {
			info.revoked = true
		}
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		f.mu.Lock()
		f.other = append(f.other, r.Method+" "+r.URL.Path)
		f.mu.Unlock()
		http.NotFound(w, r)
	}
}

// jwtOK verifies the App JWT; a bad one is answered with a 401 whose message quotes it, like real error bodies do.
func (f *fakeGitHub) jwtOK(w http.ResponseWriter, bearer string) bool {
	f.mu.Lock()
	f.jwts = append(f.jwts, bearer)
	f.mu.Unlock()
	if msg := f.verifyJWT(bearer); msg != "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": msg + ": " + bearer + " key=" + b64str(pkcs1PEM(testKey(0)))})
		return false
	}
	return true
}

func (f *fakeGitHub) handleApp(w http.ResponseWriter, bearer string) {
	if !f.jwtOK(w, bearer) {
		return
	}
	f.mu.Lock()
	status := f.appStatus
	f.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	n, _ := strconv.ParseInt(testAppID, 10, 64)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": n, "slug": "aitown-factory", "name": "AI Town Factory\x07 Import",
		"html_url": "https://evil.example/apps/aitown-factory", "client_secret": "must-not-leak-client-secret",
		"pem": "must-not-leak-pem", "webhook_secret": "must-not-leak-webhook",
	})
}

func (f *fakeGitHub) handleInstallation(w http.ResponseWriter, bearer string) {
	if !f.jwtOK(w, bearer) {
		return
	}
	f.mu.Lock()
	status, missing, account, atype, selection := f.installStatus, f.missing, f.account, f.accountType, f.selection
	suspended := f.suspended
	perms := map[string]string{}
	for k, v := range f.perms {
		perms[k] = v
	}
	f.mu.Unlock()
	if missing {
		status = http.StatusNotFound
	}
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	appID, _ := strconv.ParseInt(testAppID, 10, 64)
	instID, _ := strconv.ParseInt(testInstallationID, 10, 64)
	var suspendedAt any
	if suspended {
		suspendedAt = "2026-12-01T00:00:00Z"
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": instID, "app_id": appID, "app_slug": "aitown-factory", "target_type": atype,
		"account":              map[string]any{"login": account, "type": atype, "id": 9, "avatar_url": "https://evil.example/a.png"},
		"repository_selection": selection, "permissions": perms, "suspended_at": suspendedAt,
		"html_url": "https://evil.example/settings/installations/" + testInstallationID,
	})
}

// requested is the repository scope of a token request.
type requestedScope struct {
	Repositories  []string          `json:"repositories"`
	RepositoryIDs []int64           `json:"repository_ids"`
	Permissions   map[string]string `json:"permissions"`
}

func (f *fakeGitHub) handleMint(w http.ResponseWriter, r *http.Request, body []byte, bearer string) {
	c := &mintCall{Host: r.Host, Path: r.URL.Path, JWT: bearer, Header: r.Header.Clone()}
	c.JWTErr = f.verifyJWT(bearer)
	_ = json.Unmarshal(body, &c.Body)
	var scope requestedScope
	_ = json.Unmarshal(body, &scope)
	c.RepoIDs = scope.RepositoryIDs
	switch {
	case scope.Permissions["contents"] != "":
		c.Kind = "contents"
	case len(scope.Repositories)+len(scope.RepositoryIDs) > 0:
		c.Kind = "metadata"
	default:
		c.Kind = "catalog"
	}
	f.mu.Lock()
	f.jwts = append(f.jwts, bearer)
	f.mu.Unlock()
	if f.beforeMint != nil {
		f.beforeMint(c.Kind)
	}

	f.mu.Lock()
	var granted []fakeRepo
	scopeErr := false
	switch {
	case len(scope.Repositories) > 0:
		for _, name := range scope.Repositories {
			found := false
			for _, repo := range f.repos {
				if strings.EqualFold(repo.Name, name) {
					granted, found = append(granted, repo), true
				}
			}
			scopeErr = scopeErr || !found
		}
	case len(scope.RepositoryIDs) > 0:
		for _, id := range scope.RepositoryIDs {
			found := false
			for _, repo := range f.repos {
				if repo.ID == id {
					granted, found = append(granted, repo), true
				}
			}
			scopeErr = scopeErr || !found
		}
	default:
		granted = append(granted, f.repos...)
	}
	for name, level := range scope.Permissions {
		if f.perms[name] == "" || (level == "write" && f.perms[name] != "write") {
			scopeErr = true
		}
	}
	suspended := f.suspended
	delayed := f.delay
	if len(granted) > 0 {
		c.Repo = granted[0].Name
	}
	f.calls = append(f.calls, c)
	n := len(f.calls)
	f.mu.Unlock()
	if delayed > 0 {
		time.Sleep(delayed)
	}
	w.Header().Set("Content-Type", "application/json")
	if c.JWTErr != "" {
		// Like real error bodies that quote what they were given: the redaction tests rely on this echo.
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": c.JWTErr + ": " + bearer + " key=" + b64str(pkcs1PEM(testKey(0)))})
		return
	}
	applies := f.onlyKind == "" || f.onlyKind == c.Kind
	if f.location != "" && applies {
		w.Header().Set("Location", f.location)
		w.WriteHeader(http.StatusTemporaryRedirect)
		return
	}
	if suspended {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"message":"This installation has been suspended"}`)
		return
	}
	if scopeErr {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"message":"There is at least one repository that does not exist or is not accessible to the parent installation."}`)
		return
	}
	gen := f.token
	if gen == nil {
		gen = func(repo string, n int) string { return fmt.Sprintf("ghs_%s_%d+/=Zx0123456789abcdef", repo, n) }
	}
	c.Token = gen(c.Repo, n)
	repos := make([]map[string]any, 0, len(granted))
	for _, repo := range granted {
		repos = append(repos, map[string]any{"id": repo.ID, "name": repo.Name, "full_name": repo.Owner + "/" + repo.Name})
	}
	perms := scope.Permissions
	if perms == nil {
		perms = map[string]string{}
	}
	perms["metadata"] = "read"
	resp := map[string]any{
		"token":                c.Token,
		"expires_at":           f.clock.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		"permissions":          perms,
		"repository_selection": "selected",
		"repositories":         repos,
	}
	if f.mutate != nil {
		f.mutate(resp, c)
	}
	status := http.StatusCreated
	if f.status != 0 && applies {
		status = f.status
	}
	if tok, _ := resp["token"].(string); tok != "" && status == http.StatusCreated {
		f.mu.Lock()
		f.issued = append(f.issued, tok)
		f.tokens[tok] = &fakeTokenInfo{perms: perms}
		f.mu.Unlock()
	}
	w.WriteHeader(status)
	if f.raw != nil && applies {
		_, _ = io.WriteString(w, *f.raw)
		return
	}
	_ = json.NewEncoder(w).Encode(resp)
}

func (f *fakeGitHub) hasSnapshot() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.snapshot != nil
}

// handleSnapshot serves one fixed revision to a contents:read installation token: the branch head, the commit
// tree, the recursive tree and the blobs, exactly as the GitHub API does.
func (f *fakeGitHub) handleSnapshot(w http.ResponseWriter, r *http.Request, bearer string) {
	f.mu.Lock()
	info := f.tokens[bearer]
	snap := f.snapshot
	f.mu.Unlock()
	if snap == nil || info == nil || info.revoked || info.perms["contents"] == "" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/repos/"+snap.Owner+"/"+snap.Repo+"/")
	parts := strings.Split(rest, "/")
	w.Header().Set("Content-Type", "application/json")
	switch {
	case len(parts) == 2 && parts[0] == "branches":
		sha, ok := snap.Branches[parts[1]]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"name": parts[1], "commit": map[string]string{"sha": sha}})
	case len(parts) == 3 && parts[0] == "git" && parts[1] == "commits":
		tree, ok := snap.Trees[parts[2]]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"sha": parts[2], "tree": map[string]string{"sha": tree}})
	case len(parts) == 3 && parts[0] == "git" && parts[1] == "trees":
		if r.URL.Query().Get("recursive") != "1" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		entries := make([]map[string]any, 0, len(snap.Entries))
		for _, e := range snap.Entries {
			entries = append(entries, map[string]any{"path": e.Path, "mode": e.Mode, "type": e.Type, "sha": e.SHA})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"sha": parts[2], "tree": entries, "truncated": snap.Truncated})
	case len(parts) == 3 && parts[0] == "git" && parts[1] == "blobs":
		content, ok := snap.Blobs[parts[2]]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sha": parts[2], "size": len(content), "encoding": "base64",
			"content": base64.StdEncoding.EncodeToString(content),
		})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeGitHub) hasRefs() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.refs != nil
}

// handleRefs serves the repository description, branches and tags to a contents:read installation token, exactly
// as the GitHub API does (paginated listings, every other field dropped by the gateway).
func (f *fakeGitHub) handleRefs(w http.ResponseWriter, r *http.Request, bearer string) {
	f.mu.Lock()
	info := f.tokens[bearer]
	refs := f.refs
	f.mu.Unlock()
	if refs == nil || info == nil || info.revoked || info.perms["contents"] == "" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	base := "/repos/" + refs.Owner + "/" + refs.Repo
	w.Header().Set("Content-Type", "application/json")
	page := func(all []fakeSourceRef) []map[string]any {
		perPage, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if perPage <= 0 || perPage > 100 {
			perPage = 30
		}
		if page <= 0 {
			page = 1
		}
		lo, hi := (page-1)*perPage, page*perPage
		if lo > len(all) {
			lo = len(all)
		}
		if hi > len(all) {
			hi = len(all)
		}
		out := make([]map[string]any, 0, hi-lo)
		for _, ref := range all[lo:hi] {
			out = append(out, map[string]any{
				"name": ref.Name, "protected": ref.Protected,
				"commit": map[string]string{"sha": ref.SHA, "url": "https://evil.example/" + ref.SHA},
			})
		}
		return out
	}
	switch r.URL.Path {
	case base:
		_ = json.NewEncoder(w).Encode(map[string]any{
			"full_name": refs.Owner + "/" + refs.Repo, "private": refs.Private, "default_branch": refs.Default,
			"permissions": map[string]bool{"admin": true}, "temp_clone_token": "ghs_temp_clone_token_must_not_leak_0123456789",
		})
	case base + "/branches":
		_ = json.NewEncoder(w).Encode(page(refs.Branches))
	case base + "/tags":
		_ = json.NewEncoder(w).Encode(page(refs.Tags))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// handleList serves the repositories of the installation to a (non-revoked) installation token, paginated.
func (f *fakeGitHub) handleList(w http.ResponseWriter, r *http.Request, bearer string) {
	f.mu.Lock()
	f.listCalls++
	info := f.tokens[bearer]
	status, junk := f.listStatus, f.listJunk
	repos := append([]fakeRepo(nil), f.repos...)
	f.mu.Unlock()
	if info == nil || info.revoked {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	perPage, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if perPage <= 0 || perPage > 100 {
		perPage = 30
	}
	if page <= 0 {
		page = 1
	}
	lo, hi := (page-1)*perPage, page*perPage
	if lo > len(repos) {
		lo = len(repos)
	}
	if hi > len(repos) {
		hi = len(repos)
	}
	out := make([]map[string]any, 0, hi-lo)
	for _, repo := range repos[lo:hi] {
		item := map[string]any{
			"id": repo.ID, "name": repo.Name, "full_name": repo.Owner + "/" + repo.Name, "private": repo.Private,
			"archived": repo.Archived, "default_branch": repo.Default,
			"clone_url": "https://evil.example/" + repo.Name + ".git",
			"owner":     map[string]any{"login": repo.Owner}, "permissions": map[string]bool{"admin": true},
		}
		if junk {
			item["temp_clone_token"] = "ghs_temp_clone_token_must_not_leak_0123456789"
			item["ssh_url"] = "git@evil.example:x/y.git"
			item["description"] = "see https://evil.example/ssrf"
		}
		out = append(out, item)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(repos), "repository_selection": "selected", "repositories": out})
}
