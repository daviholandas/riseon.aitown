package credgateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Served paths of a migration route besides MigrationPath: a combined GitHub App status + repository catalog for
// the factory UI. Both are answered by the gateway itself; nothing is proxied and no token is ever returned.
const (
	// IntegrationPath (GET) serves the cached-short status and catalog.
	IntegrationPath = "/integration"
	// RefreshPath (POST, empty body or `{}`) serves a fresh status and catalog.
	RefreshPath = "/refresh"
)

// Integration statuses.
const (
	statusConnected          = "connected"
	statusNotConfigured      = "not_configured"
	statusUnavailable        = "unavailable"
	statusSuspended          = "suspended"
	statusPermissionsMissing = "permissions_missing"
)

const (
	githubCatalogPageSize = 100
	githubCatalogMaxPages = 50 // 5000 repositories; a larger installation is reported unavailable, never truncated
	// githubCatalogMaxResponse bounds one catalog page (100 repository objects of GitHub carry a lot of fields the
	// gateway discards).
	githubCatalogMaxResponse = 8 << 20
	// githubCatalogTTL / githubCatalogErrorTTL bound how long a status is served from the cache. The cache only
	// feeds the display: authorization is always checked live at import time.
	githubCatalogTTL      = 30 * time.Second
	githubCatalogErrorTTL = 10 * time.Second
	// githubMinRefreshInterval coalesces forced refreshes so a looping caller cannot hammer the GitHub API.
	githubMinRefreshInterval = time.Second
	integrationMaxBody       = 1 << 10

	// BlockReasonInfrastructure is the block_reason of a repository on the mandatory infrastructure deny list.
	BlockReasonInfrastructure = "infrastructure repository: never importable"
)

// IntegrationApp is the GitHub App as GitHub reports it.
type IntegrationApp struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Slug string `json:"slug"`
	URL  string `json:"url"`
}

// IntegrationInstallation is the single configured installation.
type IntegrationInstallation struct {
	ID                  int64  `json:"id"`
	Account             string `json:"account"`
	RepositorySelection string `json:"repository_selection"`
	SettingsURL         string `json:"settings_url"`
}

// IntegrationRepository is one repository of the installation: a fixed whitelist of fields, never a raw GitHub body.
type IntegrationRepository struct {
	ID            int64  `json:"id"`
	FullName      string `json:"full_name"`
	Name          string `json:"name"`
	Private       bool   `json:"private"`
	DefaultBranch string `json:"default_branch"`
	Archived      bool   `json:"archived"`
	CloneURL      string `json:"clone_url"`
	Blocked       bool   `json:"blocked"`
	BlockReason   string `json:"block_reason"`
}

// IntegrationStatus is the body of GET /integration and POST /refresh. Error, when present, is one of a closed set
// of fixed messages: nothing GitHub sent, no value of the configuration and no secret ever appears in it.
type IntegrationStatus struct {
	Status          string                  `json:"status"`
	App             IntegrationApp          `json:"app"`
	Installation    IntegrationInstallation `json:"installation"`
	Repositories    []IntegrationRepository `json:"repositories"`
	RepositoryCount int                     `json:"repository_count"`
	LastCheckedAt   string                  `json:"last_checked_at"`
	Error           string                  `json:"error,omitempty"`
}

// Fixed error messages of IntegrationStatus.Error.
const (
	errNotConfigured    = "GitHub App integration is not configured on the credential gateway"
	errCredentials      = "GitHub rejected the GitHub App credentials"
	errInstallationGone = "GitHub App installation was not found"
	errGitHubDown       = "GitHub is unavailable or rate limited"
	errUnexpected       = "GitHub returned an unexpected response"
	errCatalogTooLarge  = "the installation has too many repositories to list"
)

var (
	githubSlugRE        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,63}$`)
	githubBranchRE      = regexp.MustCompile(`^[A-Za-z0-9._/@+-]{1,255}$`)
	githubAppNameClean  = regexp.MustCompile(`[\x00-\x1f\x7f]`)
	githubMaxAppNameLen = 100
)

func notConfiguredStatus(now time.Time) *IntegrationStatus {
	return &IntegrationStatus{
		Status: statusNotConfigured, Repositories: []IntegrationRepository{},
		LastCheckedAt: now.UTC().Format(time.RFC3339), Error: errNotConfigured,
	}
}

// appResponse is the part of `GET /app` the gateway relies on.
type appResponse struct {
	ID   int64  `json:"id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
}

// catalogPage is the whitelist of `GET /installation/repositories`: every other field GitHub sends (owner
// objects, permissions, temp_clone_token, urls, ...) is dropped by the decoder and never copied anywhere.
type catalogPage struct {
	Repositories []struct {
		ID            int64  `json:"id"`
		Name          string `json:"name"`
		FullName      string `json:"full_name"`
		Private       bool   `json:"private"`
		DefaultBranch string `json:"default_branch"`
		Archived      bool   `json:"archived"`
	} `json:"repositories"`
}

// dropSnapshot forgets the cached status (authorization was removed) and keeps an in-flight fetch from storing
// what it read before the removal.
func (a *githubApp) dropSnapshot() {
	a.snapMu.Lock()
	a.snap, a.snapAt = nil, time.Time{}
	a.snapGen++
	a.snapMu.Unlock()
}

// integration returns the status: from the short cache unless force is set (then a fresh fetch, coalesced when
// the last one is under githubMinRefreshInterval old). fromCache reports which one answered. Concurrent callers
// share one GitHub fetch.
func (a *githubApp) integration(ctx context.Context, force bool) (st *IntegrationStatus, fromCache bool, detail string) {
	a.fetchMu.Lock()
	defer a.fetchMu.Unlock()
	a.snapMu.Lock()
	snap, at, gen := a.snap, a.snapAt, a.snapGen
	a.snapMu.Unlock()
	if snap != nil {
		age := a.now().Sub(at)
		ttl := githubCatalogTTL
		if snap.Status != statusConnected {
			ttl = githubCatalogErrorTTL
		}
		switch {
		case age >= 0 && !force && age < ttl:
			return snap, true, ""
		case age >= 0 && force && age < githubMinRefreshInterval:
			return snap, true, ""
		}
	}
	st, detail = a.fetchIntegration(ctx)
	if ctx.Err() != nil {
		return st, false, detail // never cache a fetch aborted by its caller
	}
	a.snapMu.Lock()
	if a.snapGen == gen {
		a.snap, a.snapAt = st, a.now()
	}
	a.snapMu.Unlock()
	return st, false, detail
}

// fetchIntegration reads the live App, installation and repository catalog. detail is a scrubbed audit line.
func (a *githubApp) fetchIntegration(ctx context.Context) (*IntegrationStatus, string) {
	st := &IntegrationStatus{
		Repositories: []IntegrationRepository{}, LastCheckedAt: a.now().UTC().Format(time.RFC3339),
		App:          IntegrationApp{ID: a.appIDNum},
		Installation: IntegrationInstallation{ID: a.installationIDNum},
	}
	fail := func(status, msg string, err error) (*IntegrationStatus, string) {
		st.Status, st.Error = status, msg
		detail := msg
		if err != nil {
			detail = msg + ": " + a.scrub(err.Error())
		}
		return st, detail
	}

	raw, err := a.callJWT(ctx, http.MethodGet, "/app", nil, http.StatusOK, githubMaxResponse)
	if err != nil {
		return failFromError(fail, err)
	}
	var app appResponse
	if json.Unmarshal(raw, &app) != nil || app.ID != a.appIDNum {
		return fail(statusUnavailable, errUnexpected, errors.New("GitHub /app does not describe the configured App"))
	}
	st.App.Name = cleanName(app.Name)
	if githubSlugRE.MatchString(app.Slug) {
		st.App.Slug = app.Slug
		st.App.URL = "https://github.com/apps/" + app.Slug
	}

	inst, err := a.installation(ctx)
	if err != nil {
		return failFromError(fail, err)
	}
	st.Installation.Account = inst.Account.Login
	st.Installation.RepositorySelection = inst.RepositorySelection
	st.Installation.SettingsURL = installationSettingsURL(inst)
	if status, reason := inst.problem(); status != "" {
		a.dropAllTokens(ctx) // a suspended or unusable installation authorises nothing: no token may outlive it
		return fail(status, reason, nil)
	}

	repos, err := a.catalog(ctx, inst.Account.Login)
	if err != nil {
		return failFromError(fail, err)
	}
	st.Repositories, st.RepositoryCount, st.Status = repos, len(repos), statusConnected
	return st, fmt.Sprintf("connected, %d repositories", len(repos))
}

type failFunc = func(status, msg string, err error) (*IntegrationStatus, string)

// failFromError maps an internal failure to a status and one of the fixed messages.
func failFromError(fail failFunc, err error) (*IntegrationStatus, string) {
	var az *authzError
	var he *githubHTTPError
	var te *githubTransportError
	switch {
	case errors.Is(err, errCatalogLimit):
		return fail(statusUnavailable, errCatalogTooLarge, err)
	case errors.As(err, &az):
		return fail(statusUnavailable, errInstallationGone, err)
	case errors.As(err, &he) && he.status == http.StatusUnauthorized:
		return fail(statusUnavailable, errCredentials, err)
	case errors.As(err, &he), errors.As(err, &te):
		return fail(statusUnavailable, errGitHubDown, err)
	}
	return fail(statusUnavailable, errUnexpected, err)
}

var errCatalogLimit = errors.New("the installation lists more repositories than the catalog limit")

func cleanName(s string) string {
	s = strings.TrimSpace(githubAppNameClean.ReplaceAllString(s, ""))
	if r := []rune(s); len(r) > githubMaxAppNameLen {
		s = string(r[:githubMaxAppNameLen])
	}
	return s
}

// installationSettingsURL is built from the validated account and installation id, never taken from GitHub.
func installationSettingsURL(inst *installationResponse) string {
	if inst.Account.Type == "Organization" {
		return fmt.Sprintf("https://github.com/organizations/%s/settings/installations/%d", inst.Account.Login, inst.ID)
	}
	return fmt.Sprintf("https://github.com/settings/installations/%d", inst.ID)
}

// catalog lists the repositories of the installation with a short-lived, metadata-only token that is revoked as
// soon as the listing is read. Entries that do not look like a repository of the installation account are dropped.
func (a *githubApp) catalog(ctx context.Context, account string) ([]IntegrationRepository, error) {
	resp, err := a.mintToken(ctx, tokenRequest{Permissions: map[string]string{"metadata": "read"}}, githubCatalogMaxResponse)
	if err != nil {
		return nil, err
	}
	defer a.revoke(ctx, resp.Token)
	if !validTokenValue(resp.Token) || resp.Selection != "selected" || verifyTokenPermissions(resp.Permissions, "metadata") != nil {
		return nil, errors.New(a.scrub("GitHub returned an unusable discovery token", resp.Token))
	}
	if _, err := verifyExpiry(resp.ExpiresAt, a.now()); err != nil {
		return nil, err
	}
	out := []IntegrationRepository{}
	seen := map[int64]bool{}
	for page := 1; ; page++ {
		path := fmt.Sprintf("/installation/repositories?per_page=%d&page=%d", githubCatalogPageSize, page)
		raw, err := a.call(ctx, http.MethodGet, path, resp.Token, nil, http.StatusOK, githubCatalogMaxResponse)
		if err != nil {
			var he *githubHTTPError
			if errors.As(err, &he) {
				return nil, he
			}
			return nil, a.scrubbed(err, resp.Token)
		}
		var p catalogPage
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, errors.New("GitHub repository list is not valid JSON")
		}
		if page > githubCatalogMaxPages { // one probe past the limit: more repositories than the catalog may hold
			if len(p.Repositories) > 0 {
				return nil, errCatalogLimit
			}
			break
		}
		for _, r := range p.Repositories {
			owner, name, ok := splitMigrationRepo(migrationSlugRE, r.FullName, false)
			if !ok || r.ID <= 0 || seen[r.ID] || name != r.Name || !strings.EqualFold(owner, account) {
				continue
			}
			seen[r.ID] = true
			repo := IntegrationRepository{
				ID: r.ID, FullName: r.FullName, Name: r.Name, Private: r.Private, Archived: r.Archived,
				CloneURL: "https://github.com/" + r.FullName + ".git",
			}
			if githubBranchRE.MatchString(r.DefaultBranch) {
				repo.DefaultBranch = r.DefaultBranch
			}
			if isDeniedRepo(r.Name) {
				repo.Blocked, repo.BlockReason = true, BlockReasonInfrastructure
			}
			out = append(out, repo)
		}
		if len(p.Repositories) < githubCatalogPageSize {
			break
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].FullName) < strings.ToLower(out[j].FullName) })
	return out, nil
}

// serveIntegration answers GET /integration and POST /refresh. It writes the response itself.
func (g *Gateway) serveIntegration(w http.ResponseWriter, r *http.Request, start time.Time, route *Route, rest string) {
	name := route.Name
	wantMethod := http.MethodGet
	if rest == RefreshPath {
		wantMethod = http.MethodPost
	}
	if r.Method != wantMethod {
		w.Header().Set("Allow", wantMethod)
		g.reject(w, r, start, name, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		g.reject(w, r, start, name, http.StatusBadRequest, "query parameters are not allowed on this route")
		return
	}
	if ce := r.Header.Get("Content-Encoding"); ce != "" && !strings.EqualFold(ce, "identity") {
		g.reject(w, r, start, name, http.StatusBadRequest, "encoded request bodies are not allowed on this route")
		return
	}
	if merr := readIntegrationBody(w, r, rest); merr != nil {
		g.reject(w, r, start, name, merr.status, "aitown credential gateway: "+merr.msg)
		return
	}
	var st *IntegrationStatus
	detail := "integration status not configured"
	if app := route.Migration.app; app == nil {
		st = notConfiguredStatus(time.Now())
	} else {
		select {
		case g.sem <- struct{}{}:
			defer func() { <-g.sem }()
		default:
			g.reject(w, r, start, name, http.StatusServiceUnavailable, "too many concurrent requests")
			return
		}
		var cached bool
		var fetchDetail string
		st, cached, fetchDetail = app.integration(r.Context(), rest == RefreshPath)
		detail = "integration " + st.Status + map[bool]string{true: " (cached)", false: " (live)"}[cached]
		if fetchDetail != "" {
			detail += ": " + fetchDetail
		}
	}
	body, err := json.Marshal(st)
	if err != nil {
		g.reject(w, r, start, name, http.StatusInternalServerError, "could not encode the integration status")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(append([]byte(route.redact(string(body))), '\n'))
	g.audit(name, r.Method, rest, http.StatusOK, start, detail)
}

// readIntegrationBody enforces that GET /integration carries no body and POST /refresh carries either nothing or
// a JSON object without fields.
func readIntegrationBody(w http.ResponseWriter, r *http.Request, rest string) *migrationError {
	if rest == IntegrationPath {
		if r.ContentLength > 0 || len(r.TransferEncoding) > 0 {
			return badMigration("request body is not allowed on this route")
		}
		return nil
	}
	if r.ContentLength > integrationMaxBody {
		return &migrationError{status: http.StatusRequestEntityTooLarge, msg: "request body too large"}
	}
	var body bytes.Buffer
	if r.Body != nil {
		if _, err := body.ReadFrom(http.MaxBytesReader(w, r.Body, integrationMaxBody)); err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				return &migrationError{status: http.StatusRequestEntityTooLarge, msg: "request body too large"}
			}
			return badMigration("unreadable request body")
		}
	}
	if len(bytes.TrimSpace(body.Bytes())) == 0 {
		return nil
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		return &migrationError{status: http.StatusUnsupportedMediaType, msg: "Content-Type must be application/json"}
	}
	fields, err := parseTopLevel(body.Bytes())
	if err != nil {
		return badMigration(err.Error())
	}
	if len(fields) != 0 {
		return badMigration("this route takes no request fields")
	}
	return nil
}
