package credgateway

import (
	"crypto/rsa"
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
	Kind    string // "contents" (worker) or "metadata" (repository-scoped check)
	Repo    string // first requested repository name (by name, or resolved from its id)
	RepoIDs []int64
	Token   string // token issued in the response (empty on failure)
}

type fakeRepo struct {
	ID    int64
	Owner string
	Name  string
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
	installStatus int // overrides GET /app/installations/{id}
	calls         []*mintCall
	revoked       []string
	other         []string // unexpected requests
	issued        []string
	hitCount      int
	jwts          []string // every App JWT presented to any endpoint
}

func newFakeGitHub(t *testing.T, clock *fakeClock) *fakeGitHub {
	f := &fakeGitHub{
		t: t, pub: &testKey(0).PublicKey, clock: clock,
		account: "acme", accountType: "Organization", selection: "selected",
		perms: workerGitHubPermissions(),
		repos: []fakeRepo{
			{ID: 101, Owner: "acme", Name: "widget"},
			{ID: 102, Owner: "acme", Name: "gadget.v2"},
			{ID: 103, Owner: "acme", Name: "Repo_1"},
		},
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
	case r.Method == http.MethodGet && r.URL.Path == instPath:
		f.handleInstallation(w, bearer)
	case r.Method == http.MethodPost && r.URL.Path == instPath+"/access_tokens":
		f.handleMint(w, r, body, bearer)
	case r.Method == http.MethodDelete && r.URL.Path == "/installation/token":
		f.mu.Lock()
		f.revoked = append(f.revoked, bearer)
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
		c.Kind = "unscoped"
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
		if name != "metadata" && (f.perms[name] == "" || (level == "write" && f.perms[name] != "write")) {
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
		f.mu.Unlock()
	}
	w.WriteHeader(status)
	if f.raw != nil && applies {
		_, _ = io.WriteString(w, *f.raw)
		return
	}
	_ = json.NewEncoder(w).Encode(resp)
}
