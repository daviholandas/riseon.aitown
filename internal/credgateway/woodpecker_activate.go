package credgateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// WoodpeckerActivatePath is the only path of a woodpecker_activate route.
const WoodpeckerActivatePath = "/activate"

const (
	activateMaxBody      = 4096
	activateMaxRepo      = 1 << 20  // one repository object
	activateMaxRepoList  = 16 << 20 // every repository visible to the admin user
	woodpeckerAPITimeout = 30 * time.Second
)

// forgeRemoteIDRE bounds the only upstream string the gateway copies into its answers and into the activation URL.
var forgeRemoteIDRE = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

// WoodpeckerActivate turns a route into the fixed "activate one repository of the configured organization" endpoint.
// The gateway holds the Woodpecker admin token and makes every upstream call itself: nothing the caller sends is
// proxied and no upstream body is passed back (ADR-0010).
type WoodpeckerActivate struct {
	// OrganizationEnv names the variable holding the only forge organization whose repositories may be activated.
	OrganizationEnv string `yaml:"organization_env"`

	org      string
	client   *http.Client
	upstream *url.URL
	token    string
}

// validateWoodpeckerActivateStatic enforces the constraints that never depend on the environment.
func (r *Route) validateWoodpeckerActivateStatic() error {
	wa := r.WoodpeckerActivate
	switch {
	case !envNameRE.MatchString(wa.OrganizationEnv):
		return fmt.Errorf("route %q: woodpecker_activate.organization_env %q is not a valid env name", r.Name, wa.OrganizationEnv)
	case wa.OrganizationEnv == r.CredentialEnv:
		return fmt.Errorf("route %q: woodpecker_activate env %s is used twice", r.Name, wa.OrganizationEnv)
	case r.Inject != InjectBearer:
		return fmt.Errorf("route %q: a woodpecker_activate route requires inject: %s", r.Name, InjectBearer)
	case !r.Tailnet:
		return fmt.Errorf("route %q: a woodpecker_activate route requires tailnet: true", r.Name)
	case r.Provenance != nil:
		return fmt.Errorf("route %q: woodpecker_activate cannot be combined with provenance", r.Name)
	case r.Migration != nil:
		return fmt.Errorf("route %q: woodpecker_activate cannot be combined with migration", r.Name)
	case r.DirectOAuth:
		return fmt.Errorf("route %q: woodpecker_activate cannot be combined with direct_oauth", r.Name)
	case len(r.QueryParams) > 0:
		return fmt.Errorf("route %q: woodpecker_activate cannot forward query parameters", r.Name)
	case len(r.Hosts) > 0:
		return fmt.Errorf("route %q: woodpecker_activate cannot be served on host aliases", r.Name)
	case r.CAEnv != "":
		return fmt.Errorf("route %q: woodpecker_activate cannot use a custom ca_env", r.Name)
	case len(r.Methods) > 0 && !sameSet(r.Methods, []string{http.MethodPost}):
		return fmt.Errorf("route %q: a woodpecker_activate route only allows methods: [POST]", r.Name)
	case len(r.Paths) > 0 && !sameSet(r.Paths, []string{WoodpeckerActivatePath}):
		return fmt.Errorf("route %q: a woodpecker_activate route only serves paths: [%s]", r.Name, WoodpeckerActivatePath)
	}
	// Normalised so that even a table that omits them cannot widen the route.
	r.Methods = []string{http.MethodPost}
	r.Paths = []string{WoodpeckerActivatePath}
	return nil
}

// resolveWoodpeckerActivateEnv reads the activation environment. Both variables unset leaves the route disabled
// (503); only one set, or an invalid organization, is a startup error. Errors never contain values.
func (r *Route) resolveWoodpeckerActivateEnv(getenv func(string) string, credential string) (configured bool, err error) {
	wa := r.WoodpeckerActivate
	org := strings.TrimSpace(getenv(wa.OrganizationEnv))
	if credential == "" && org == "" {
		return false, nil
	}
	if credential == "" || org == "" {
		missing := r.CredentialEnv
		if org == "" {
			missing = wa.OrganizationEnv
		}
		return false, fmt.Errorf("route %q: woodpecker_activate is partially configured, set %s (or unset both variables to disable the route)",
			r.Name, missing)
	}
	if !migrationOrgRE.MatchString(org) {
		return false, fmt.Errorf("route %q: %s must be a single forge organization name", r.Name, wa.OrganizationEnv)
	}
	wa.org, wa.token = org, credential
	return true, nil
}

// checkWoodpeckerActivateIsolation rejects a second activation route and any route reusing its credential or
// organization variables (which would proxy the admin token to a caller-chosen API).
func checkWoodpeckerActivateIsolation(routes []Route) error {
	var activate *Route
	for i := range routes {
		if routes[i].WoodpeckerActivate != nil {
			if activate != nil {
				return fmt.Errorf("route %q: only one woodpecker_activate route is allowed (already defined by %q)", routes[i].Name, activate.Name)
			}
			activate = &routes[i]
		}
	}
	if activate == nil {
		return nil
	}
	owned := map[string]bool{activate.CredentialEnv: true, activate.WoodpeckerActivate.OrganizationEnv: true}
	for i := range routes {
		o := &routes[i]
		if o == activate {
			continue
		}
		for _, n := range append(o.secretEnvNames(), o.UpstreamEnv, o.CAEnv) {
			if n != "" && owned[n] {
				return fmt.Errorf("route %q: %s belongs to woodpecker_activate route %q and cannot be reused", o.Name, n, activate.Name)
			}
		}
	}
	return nil
}

type woodpeckerRepo struct {
	ID       int64           `json:"id"`
	RemoteID json.RawMessage `json:"forge_remote_id"`
	FullName string          `json:"full_name"`
	Active   bool            `json:"active"`
}

// remoteID returns forge_remote_id (a JSON string or number) as a string; absent or null is "". A value outside
// forgeRemoteIDRE, or one that echoes the token, is an error.
func (r *Route) remoteID(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	s, ok := rawString(raw)
	if !ok {
		n, err := strconv.ParseInt(string(raw), 10, 64)
		if err != nil {
			return "", errors.New("invalid forge_remote_id")
		}
		s = strconv.FormatInt(n, 10)
	}
	if s != "" && (!forgeRemoteIDRE.MatchString(s) || r.redact(s) != s) {
		return "", errors.New("invalid forge_remote_id")
	}
	return s, nil
}

type activateResult struct {
	Repo          string `json:"repo"`
	ID            int64  `json:"id"`
	ForgeRemoteID string `json:"forge_remote_id"`
	Active        bool   `json:"active"`
	AlreadyActive bool   `json:"already_active"`
}

// activateError is a refusal with a fixed public message; detail goes to the audit log only.
type activateError struct {
	status    int
	code, msg string
	detail    string
}

func activationFailed(msg, detail string) *activateError {
	return &activateError{status: http.StatusBadGateway, code: "woodpecker_error", msg: msg, detail: detail}
}

// call performs one Woodpecker API request with the admin token. On a status listed in ok, the bounded body is
// decoded into out. A rejected token is always reported as woodpecker_auth; other statuses are returned as is.
func (r *Route) call(ctx context.Context, method, target string, limit int64, out any, ok ...int) (int, *activateError) {
	wa := r.WoodpeckerActivate
	req, err := http.NewRequestWithContext(ctx, method, wa.upstream.String()+target, nil)
	if err != nil {
		return 0, activationFailed("Woodpecker request failed", err.Error())
	}
	req.Header.Set("Authorization", "Bearer "+wa.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", "aitown-credential-gateway")
	resp, err := wa.client.Do(req)
	if err != nil {
		return 0, activationFailed("Woodpecker is unavailable", err.Error())
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return resp.StatusCode, &activateError{status: http.StatusBadGateway, code: "woodpecker_auth",
			msg: "Woodpecker rejected the activation credential", detail: fmt.Sprintf("%s answered %d", method, resp.StatusCode)}
	}
	for _, status := range ok {
		if resp.StatusCode != status {
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		if err != nil || int64(len(body)) > limit || json.NewDecoder(bytes.NewReader(body)).Decode(out) != nil {
			return resp.StatusCode, activationFailed("Woodpecker returned an unreadable response", method+" response rejected")
		}
		break
	}
	return resp.StatusCode, nil
}

// activate looks the repository up, and activates it only when Woodpecker does not already report it active.
func (r *Route) activate(ctx context.Context, owner, name string) (int, *activateResult, *activateError) {
	repo := owner + "/" + name
	already := func(found woodpeckerRepo) (int, *activateResult, *activateError) {
		rid, err := r.remoteID(found.RemoteID)
		if err != nil || found.ID <= 0 {
			return 0, nil, activationFailed("Woodpecker returned an unreadable response", "invalid repository object")
		}
		return http.StatusOK, &activateResult{Repo: repo, ID: found.ID, ForgeRemoteID: rid, Active: true, AlreadyActive: true}, nil
	}

	var found woodpeckerRepo
	status, aerr := r.call(ctx, http.MethodGet, "/api/repos/lookup/"+url.PathEscape(owner)+"/"+url.PathEscape(name),
		activateMaxRepo, &found, http.StatusOK)
	switch {
	case aerr != nil:
		return 0, nil, aerr
	case status == http.StatusOK && found.Active:
		return already(found)
	case status != http.StatusOK && status != http.StatusNotFound:
		return 0, nil, activationFailed("Woodpecker lookup failed", fmt.Sprintf("lookup answered %d", status))
	}

	var list []woodpeckerRepo
	status, aerr = r.call(ctx, http.MethodGet, "/api/user/repos?all=true", activateMaxRepoList, &list, http.StatusOK)
	switch {
	case aerr != nil:
		return 0, nil, aerr
	case status != http.StatusOK:
		return 0, nil, activationFailed("Woodpecker repository listing failed", fmt.Sprintf("listing answered %d", status))
	}
	var item *woodpeckerRepo
	for i := range list {
		if strings.EqualFold(list[i].FullName, repo) {
			item = &list[i]
			break
		}
	}
	if item == nil {
		return 0, nil, &activateError{status: http.StatusNotFound, code: "repo_not_found",
			msg: "repository not visible to Woodpecker admin user", detail: "not listed"}
	}
	if item.Active {
		return already(*item)
	}
	rid, err := r.remoteID(item.RemoteID)
	if err != nil || rid == "" {
		return 0, nil, activationFailed("Woodpecker returned no usable forge_remote_id", "invalid forge_remote_id")
	}

	var activated woodpeckerRepo
	status, aerr = r.call(ctx, http.MethodPost, "/api/repos?forge_remote_id="+url.QueryEscape(rid),
		activateMaxRepo, &activated, http.StatusOK, http.StatusCreated)
	switch {
	case aerr != nil:
		return 0, nil, aerr
	case status != http.StatusOK && status != http.StatusCreated:
		return 0, nil, activationFailed("Woodpecker activation failed", fmt.Sprintf("activation answered %d", status))
	case activated.ID <= 0 || !activated.Active:
		return 0, nil, activationFailed("Woodpecker did not report the repository as active", "invalid repository object")
	}
	return http.StatusCreated, &activateResult{Repo: repo, ID: activated.ID, ForgeRemoteID: rid, Active: true}, nil
}

// serveWoodpeckerActivate answers `POST /<route>/activate` with body {"repo":"owner/name"}.
func (g *Gateway) serveWoodpeckerActivate(w http.ResponseWriter, r *http.Request, start time.Time, route *Route) {
	name := route.Name
	select {
	case g.sem <- struct{}{}:
		defer func() { <-g.sem }()
	default:
		g.reject(w, r, start, name, http.StatusServiceUnavailable, "too many concurrent requests")
		return
	}
	logPath := route.logPath(WoodpeckerActivatePath)
	refuse := func(e *activateError) {
		writeJSON(w, e.status, map[string]string{"code": e.code, "error": e.msg})
		g.audit(name, r.Method, logPath, e.status, start, route.redact(e.code+": "+e.detail))
	}
	invalid := func(status int, msg string) {
		refuse(&activateError{status: status, code: "invalid_request", msg: msg, detail: msg})
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, activateMaxBody+1))
	switch {
	case err != nil:
		invalid(http.StatusBadRequest, "unreadable request body")
		return
	case len(body) > activateMaxBody:
		invalid(http.StatusRequestEntityTooLarge, "request body too large")
		return
	}
	fields, err := parseTopLevel(body)
	if err != nil {
		invalid(http.StatusBadRequest, err.Error())
		return
	}
	raw, ok := rawString(fields["repo"])
	if !ok || len(fields) != 1 {
		invalid(http.StatusBadRequest, `request body must hold exactly the string field "repo"`)
		return
	}
	owner, repoName, ok := splitMigrationRepo(migrationSlugRE, raw, false)
	if !ok {
		invalid(http.StatusBadRequest, "repo must be owner/name")
		return
	}
	if !strings.EqualFold(owner, route.WoodpeckerActivate.org) {
		refuse(&activateError{status: http.StatusForbidden, code: "org_not_allowed",
			msg: "repository owner is outside the configured activation organization", detail: "owner refused"})
		return
	}

	status, result, aerr := route.activate(r.Context(), owner, repoName)
	if aerr != nil {
		aerr.detail = owner + "/" + repoName + ": " + aerr.detail
		refuse(aerr)
		return
	}
	writeJSON(w, status, result)
	detail := "activated " + result.Repo
	if result.AlreadyActive {
		detail = "already active " + result.Repo
	}
	g.audit(name, r.Method, logPath, status, start, detail)
}
