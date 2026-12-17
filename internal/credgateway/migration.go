package credgateway

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// MigrationPath is the only Forgejo endpoint a migration route serves.
const MigrationPath = "/api/v1/repos/migrate"

// migrationMaxBody bounds the JSON a caller may send to a migration route.
const migrationMaxBody = 16 << 10

// migrationMaxRepos bounds the allowlist so a typo cannot turn it into a bulk grant.
const migrationMaxRepos = 256

const migrationSourceUsername = "x-access-token"

// MigrationSourceAuthCode is the `code` of the 502 JSON body returned when the gateway could not obtain the
// GitHub App installation token (so Forgejo was never contacted).
const MigrationSourceAuthCode = "source_auth"

// Migration turns a route into a fixed, single-purpose private-repository import endpoint for Forgejo's
// `POST /api/v1/repos/migrate`. The caller (a factory agent) only names an allowlisted GitHub repository; the
// gateway holds the GitHub App private key and the Forgejo importer token, validates every field, pins the
// destination organization, mints a GitHub App installation token scoped to exactly the requested repository with
// contents:read, and injects it as the clone password into the Forgejo request body. The key, the JWT and the
// installation token never reach the caller (ADR-0010), and there is no personal-access-token alternative.
//
// A route with a Migration block is constrained at load time and the constraints cannot be loosened by other
// settings: inject must be `token`, only POST on exactly MigrationPath, no provenance, direct_oauth,
// query_params, hosts or ca_env, an upstream without a path, and none of its environment variables may be
// referenced by another route.
type Migration struct {
	// GitHubApp names the variables of the GitHub App whose installation tokens authorise the clones.
	GitHubApp GitHubApp `yaml:"github_app"`
	// RepositoriesEnv names the variable holding the exact `owner/repo` allowlist (comma, space or newline
	// separated; no wildcards).
	RepositoriesEnv string `yaml:"repositories_env"`
	// OrganizationEnv names the variable holding the one Forgejo organization imports are created in.
	OrganizationEnv string `yaml:"organization_env"`

	app    *githubApp
	org    string
	repos  map[string]bool // lower-case owner/repo, mandatory deny list already applied
	denied int             // allowlist entries dropped by the mandatory infrastructure deny list
}

var (
	migrationOwnerRE = `[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})`
	migrationRepoRE  = `[A-Za-z0-9._-]{1,100}`
	migrationSlugRE  = regexp.MustCompile(`^(` + migrationOwnerRE + `)/(` + migrationRepoRE + `)$`)
	migrationCloneRE = regexp.MustCompile(`^https://github\.com/(` + migrationOwnerRE + `)/(` + migrationRepoRE + `)$`)
	migrationOrgRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,39}$`)
)

// splitMigrationRepo validates owner/repo and returns the parts (".git" stripped once, never left on the name).
func splitMigrationRepo(re *regexp.Regexp, raw string, allowGitSuffix bool) (owner, repo string, ok bool) {
	m := re.FindStringSubmatch(raw)
	if m == nil {
		return "", "", false
	}
	owner, repo = m[1], m[2]
	if allowGitSuffix && strings.HasSuffix(strings.ToLower(repo), ".git") {
		repo = repo[:len(repo)-4]
	}
	if repo == "" || repo == "." || repo == ".." || strings.HasSuffix(strings.ToLower(repo), ".git") {
		return "", "", false
	}
	return owner, repo, true
}

// secretEnvNames lists the environment variables of a route (credential first).
func (r *Route) secretEnvNames() []string {
	names := []string{r.CredentialEnv}
	if m := r.Migration; m != nil {
		names = append(names, m.GitHubApp.envNames()...)
		names = append(names, m.RepositoriesEnv, m.OrganizationEnv)
	}
	return names
}

// SecretEnvNames lists every environment variable holding route secrets or secret-adjacent policy, so the
// process can unset them once the route table is resolved.
func (r *Route) SecretEnvNames() []string { return r.secretEnvNames() }

// validateMigrationStatic enforces the constraints that never depend on the environment.
func (r *Route) validateMigrationStatic() error {
	m := r.Migration
	for field, name := range map[string]string{
		"github_app.app_id_env": m.GitHubApp.AppIDEnv, "github_app.installation_id_env": m.GitHubApp.InstallationIDEnv,
		"github_app.private_key_env": m.GitHubApp.PrivateKeyEnv, "repositories_env": m.RepositoriesEnv, "organization_env": m.OrganizationEnv,
	} {
		if !envNameRE.MatchString(name) {
			return fmt.Errorf("route %q: migration.%s %q is not a valid env name", r.Name, field, name)
		}
	}
	names := map[string]bool{r.CredentialEnv: true}
	for _, n := range r.secretEnvNames()[1:] {
		if names[n] {
			return fmt.Errorf("route %q: migration env %s is used twice", r.Name, n)
		}
		names[n] = true
	}
	switch {
	case r.Inject != InjectToken:
		return fmt.Errorf("route %q: a migration route requires inject: %s", r.Name, InjectToken)
	case r.Provenance != nil:
		return fmt.Errorf("route %q: migration cannot be combined with provenance", r.Name)
	case r.DirectOAuth:
		return fmt.Errorf("route %q: migration cannot be combined with direct_oauth", r.Name)
	case len(r.QueryParams) > 0:
		return fmt.Errorf("route %q: migration cannot forward query parameters", r.Name)
	case len(r.Hosts) > 0:
		return fmt.Errorf("route %q: migration cannot be served on host aliases", r.Name)
	case r.CAEnv != "":
		return fmt.Errorf("route %q: migration cannot use a custom ca_env", r.Name)
	case r.Upstream != "" && r.UpstreamEnv != "":
		return nil // reported by the generic upstream check
	}
	if len(r.Methods) > 0 && (len(r.Methods) != 1 || r.Methods[0] != http.MethodPost) {
		return fmt.Errorf("route %q: a migration route only allows methods: [POST]", r.Name)
	}
	if len(r.Paths) > 0 && (len(r.Paths) != 1 || r.Paths[0] != MigrationPath) {
		return fmt.Errorf("route %q: a migration route only serves paths: [%s]", r.Name, MigrationPath)
	}
	// Normalised so that even a table that omits them cannot widen the route.
	r.Methods = []string{http.MethodPost}
	r.Paths = []string{MigrationPath}
	return nil
}

// resolveMigrationEnv reads the migration environment. It reports whether the route is configured at all: all
// variables unset leaves the route disabled (503); anything in between, or anything invalid, is a configuration
// error and the gateway refuses to start (fail closed). Errors never contain values.
func (r *Route) resolveMigrationEnv(getenv func(string) string, credential string) (configured bool, err error) {
	m := r.Migration
	values := []struct{ env, val string }{{r.CredentialEnv, credential}}
	for _, name := range r.secretEnvNames()[1:] {
		values = append(values, struct{ env, val string }{name, strings.TrimSpace(getenv(name))})
	}
	val := map[string]string{}
	var missing []string
	for _, v := range values {
		val[v.env] = v.val
		if v.val == "" {
			missing = append(missing, v.env)
		}
	}
	if len(missing) == len(values) {
		return false, nil
	}
	if len(missing) > 0 {
		return false, fmt.Errorf("route %q: migration is partially configured, set %s (or unset every migration variable to disable the route)",
			r.Name, strings.Join(missing, ", "))
	}
	reposRaw, org, keyRaw := val[m.RepositoriesEnv], val[m.OrganizationEnv], val[m.GitHubApp.PrivateKeyEnv]
	if keyRaw == credential {
		return false, fmt.Errorf("route %q: %s and %s must be different credentials", r.Name, m.GitHubApp.PrivateKeyEnv, r.CredentialEnv)
	}
	if !migrationOrgRE.MatchString(org) {
		return false, fmt.Errorf("route %q: %s must be a single Forgejo organization name", r.Name, m.OrganizationEnv)
	}
	repos := map[string]bool{}
	entries, denied := 0, 0
	for _, entry := range strings.FieldsFunc(reposRaw, func(c rune) bool { return c == ',' || c == ' ' || c == '\t' || c == '\n' || c == '\r' }) {
		owner, repo, ok := splitMigrationRepo(migrationSlugRE, entry, false)
		if !ok {
			return false, fmt.Errorf("route %q: %s entry %d is not an exact owner/repo name", r.Name, m.RepositoriesEnv, entries+1)
		}
		entries++
		if entries > migrationMaxRepos {
			return false, fmt.Errorf("route %q: %s lists more than %d repositories", r.Name, m.RepositoriesEnv, migrationMaxRepos)
		}
		if isDeniedRepo(repo) {
			denied++ // mandatory infrastructure deny list: filtered, never importable and never given a token
			continue
		}
		repos[strings.ToLower(owner+"/"+repo)] = true
	}
	switch {
	case entries == 0:
		return false, fmt.Errorf("route %q: %s lists no repository", r.Name, m.RepositoriesEnv)
	case len(repos) == 0:
		return false, fmt.Errorf("route %q: %s lists only repositories on the mandatory infrastructure deny list", r.Name, m.RepositoriesEnv)
	}
	app, err := newGitHubApp(val[m.GitHubApp.AppIDEnv], val[m.GitHubApp.InstallationIDEnv], keyRaw, repos)
	if err != nil {
		return false, fmt.Errorf("route %q: %s/%s/%s: %w", r.Name, m.GitHubApp.AppIDEnv, m.GitHubApp.InstallationIDEnv, m.GitHubApp.PrivateKeyEnv, err)
	}
	m.app, m.org, m.repos, m.denied = app, org, repos, denied
	return true, nil
}

// MigrationNotice describes configuration the gateway adjusted on load (empty when none); it never holds secrets.
func (r *Route) MigrationNotice() string {
	if r.Migration == nil || r.Migration.denied == 0 {
		return ""
	}
	return fmt.Sprintf("route %s: %d import allowlist entr%s dropped by the mandatory infrastructure deny list",
		r.Name, r.Migration.denied, map[bool]string{true: "y", false: "ies"}[r.Migration.denied == 1])
}

// checkMigrationIsolation rejects a table where another route could reuse the migration route's variables.
func checkMigrationIsolation(routes []Route) error {
	var migration *Route
	for i := range routes {
		if routes[i].Migration != nil {
			if migration != nil {
				return fmt.Errorf("route %q: only one migration route is allowed (already defined by %q)", routes[i].Name, migration.Name)
			}
			migration = &routes[i]
		}
	}
	if migration == nil {
		return nil
	}
	owned := map[string]bool{}
	for _, n := range migration.secretEnvNames() {
		owned[n] = true
	}
	for i := range routes {
		o := &routes[i]
		if o == migration {
			continue
		}
		for _, n := range []string{o.CredentialEnv, o.UpstreamEnv, o.CAEnv} {
			if n != "" && owned[n] {
				return fmt.Errorf("route %q: %s belongs to migration route %q and cannot be reused", o.Name, n, migration.Name)
			}
		}
	}
	return nil
}

// migrationRequest is the Forgejo `POST /api/v1/repos/migrate` body the gateway sends upstream.
type migrationRequest struct {
	CloneAddr    string `json:"clone_addr"`
	AuthUsername string `json:"auth_username"`
	AuthPassword string `json:"auth_password"`
	RepoOwner    string `json:"repo_owner"`
	RepoName     string `json:"repo_name"`
	Service      string `json:"service"`
	Mirror       bool   `json:"mirror"`
	Private      bool   `json:"private"`
}

type migrationError struct {
	status int
	msg    string
}

func (e *migrationError) Error() string { return e.msg }

func badMigration(msg string) *migrationError {
	return &migrationError{status: http.StatusBadRequest, msg: msg}
}
func deniedMigration(msg string) *migrationError {
	return &migrationError{status: http.StatusForbidden, msg: msg}
}

// parseTopLevel reads a single JSON object into raw members, rejecting duplicates and trailing data.
func parseTopLevel(body []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, errors.New("request body must be a JSON object")
	}
	out := map[string]json.RawMessage{}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, errors.New("request body is not valid JSON")
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, errors.New("request body is not valid JSON")
		}
		if _, dup := out[key]; dup {
			return nil, errors.New("duplicate field in request body")
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, errors.New("request body is not valid JSON")
		}
		out[key] = raw
	}
	if _, err := dec.Token(); err != nil { // closing brace
		return nil, errors.New("request body is not valid JSON")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("unexpected data after the JSON object")
	}
	return out, nil
}

func rawString(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 || raw[0] != '"' {
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}

func rawBool(raw json.RawMessage) (bool, bool) {
	switch string(raw) {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}

// parseRequest validates the caller's JSON and returns the allowlisted source repository. Error messages never
// echo caller-supplied values.
func (m *Migration) parseRequest(body []byte) (owner, repo string, merr *migrationError) {
	fields, err := parseTopLevel(body)
	if err != nil {
		return "", "", badMigration(err.Error())
	}
	for name := range fields {
		switch name {
		case "clone_addr", "repo_name", "repo_owner", "private", "mirror", "service":
		case "auth_username", "auth_password", "auth_token":
			return "", "", deniedMigration("caller-supplied source credentials are not allowed; the gateway injects them")
		default:
			return "", "", badMigration("unsupported field in migration request (allowed: clone_addr, repo_name, repo_owner, private, mirror, service)")
		}
	}
	rawClone, ok := fields["clone_addr"]
	if !ok {
		return "", "", badMigration("clone_addr is required")
	}
	clone, ok := rawString(rawClone)
	if !ok {
		return "", "", badMigration("clone_addr must be a string")
	}
	owner, repo, ok = splitMigrationRepo(migrationCloneRE, clone, true)
	if !ok {
		return "", "", badMigration("clone_addr must be https://github.com/<owner>/<repo>[.git] without port, query, fragment or credentials")
	}
	slug := owner + "/" + repo
	if isDeniedRepo(repo) {
		return "", "", deniedMigration("repository " + slug + " is on the mandatory infrastructure deny list and can never be imported")
	}
	if !m.repos[strings.ToLower(slug)] {
		return "", "", deniedMigration("repository " + slug + " is not in the import allowlist")
	}
	rawName, ok := fields["repo_name"]
	if !ok {
		return "", "", badMigration("repo_name is required")
	}
	if name, ok := rawString(rawName); !ok || name != repo {
		return "", "", badMigration("repo_name must equal the source repository name " + repo)
	}
	if raw, present := fields["repo_owner"]; present {
		if s, ok := rawString(raw); !ok || s != m.org {
			return "", "", deniedMigration("repo_owner must be the configured import organization " + m.org)
		}
	}
	if raw, present := fields["private"]; present {
		if b, ok := rawBool(raw); !ok || !b {
			return "", "", deniedMigration("private must be true")
		}
	}
	if raw, present := fields["mirror"]; present {
		if b, ok := rawBool(raw); !ok || b {
			return "", "", deniedMigration("mirror must be false")
		}
	}
	if raw, present := fields["service"]; present {
		if s, ok := rawString(raw); !ok || s != "git" {
			return "", "", deniedMigration(`service must be "git"`)
		}
	}
	return owner, repo, nil
}

// encodeUpstream builds the Forgejo request carrying the injected source credentials.
func (m *Migration) encodeUpstream(owner, repo, token string) ([]byte, *migrationError) {
	out, err := json.Marshal(migrationRequest{
		CloneAddr:    "https://github.com/" + owner + "/" + repo + ".git",
		AuthUsername: migrationSourceUsername,
		AuthPassword: token,
		RepoOwner:    m.org,
		RepoName:     repo,
		Service:      "git",
		Mirror:       false,
		Private:      true,
	})
	if err != nil {
		return nil, badMigration("could not encode the migration request")
	}
	return out, nil
}

// checkMigrationRequest buffers, validates and rewrites the body of a request on a migration route. It writes
// the rejection itself.
func (g *Gateway) checkMigrationRequest(w http.ResponseWriter, r *http.Request, start time.Time, rr *routedRequest) bool {
	name := rr.route.Name
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		g.reject(w, r, start, name, http.StatusBadRequest, "query parameters are not allowed on this route")
		return false
	}
	if ce := r.Header.Get("Content-Encoding"); ce != "" && !strings.EqualFold(ce, "identity") {
		g.reject(w, r, start, name, http.StatusBadRequest, "encoded request bodies are not allowed on this route")
		return false
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		g.reject(w, r, start, name, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		return false
	}
	if r.ContentLength > migrationMaxBody {
		g.reject(w, r, start, name, http.StatusRequestEntityTooLarge, "request body too large")
		return false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, migrationMaxBody))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			g.reject(w, r, start, name, http.StatusRequestEntityTooLarge, "request body too large")
		} else {
			g.reject(w, r, start, name, http.StatusBadRequest, "unreadable request body")
		}
		return false
	}
	m := rr.route.Migration
	owner, repo, merr := m.parseRequest(body)
	if merr != nil {
		g.reject(w, r, start, name, merr.status, "aitown credential gateway: "+merr.msg)
		return false
	}
	slug := owner + "/" + repo
	// Only a fully validated, allowlisted request reaches GitHub: the token is scoped to exactly this repository.
	token, minted, err := m.app.token(r.Context(), owner, repo)
	if err != nil {
		// code is a fixed machine-readable marker: this failure happened before Forgejo was contacted, so a caller
		// must not mistake it for a Forgejo server error. The detailed, sanitised reason stays in the audit log.
		writeJSON(w, http.StatusBadGateway, map[string]string{
			"code":  MigrationSourceAuthCode,
			"error": "aitown credential gateway: could not obtain a repository-scoped GitHub installation token for " + slug,
		})
		g.audit(name, r.Method, rr.route.logPath(rr.rest), http.StatusBadGateway, start, "github app token for "+slug+": "+m.app.scrub(err.Error()))
		return false
	}
	rr.dynamic = redactionNeedles(token)
	upstream, merr := m.encodeUpstream(owner, repo, token)
	if merr != nil {
		g.reject(w, r, start, name, merr.status, "aitown credential gateway: "+merr.msg)
		return false
	}
	rr.note = "migrate " + slug + " to " + m.org + "; github app token " + map[bool]string{true: "minted", false: "cached"}[minted]
	r.Body = io.NopCloser(bytes.NewReader(upstream))
	r.ContentLength = int64(len(upstream))
	r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(upstream)), nil }
	return true
}

// redactionNeedles returns every form in which a secret may be echoed back: raw, JSON-escaped (with and
// without HTML escaping), URL query/path-escaped and, for a clone credential, base64 of the Basic pair.
func redactionNeedles(secrets ...string) [][]byte {
	seen := map[string]bool{}
	var out [][]byte
	add := func(s string) {
		if len(s) >= MinSecretLength && !seen[s] {
			seen[s] = true
			out = append(out, []byte(s))
		}
	}
	for _, s := range secrets {
		if s == "" {
			continue
		}
		add(s)
		if b, err := json.Marshal(s); err == nil && len(b) > 2 {
			add(string(b[1 : len(b)-1]))
			add(strings.ReplaceAll(string(b[1:len(b)-1]), "/", `\/`)) // PHP-style escaped slashes
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if enc.Encode(s) == nil {
			if b := bytes.TrimSpace(buf.Bytes()); len(b) > 2 {
				add(string(b[1 : len(b)-1]))
			}
		}
		add(url.QueryEscape(s))
		add(url.PathEscape(s))
		add(base64.StdEncoding.EncodeToString([]byte(s)))
		add(base64.StdEncoding.EncodeToString([]byte(migrationSourceUsername + ":" + s)))
	}
	// Longest first so a variant that contains a shorter one is replaced whole.
	sort.SliceStable(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

// redact replaces every echo of the route's secrets in s.
func (r *Route) redact(s string) string {
	for _, n := range r.needles {
		s = strings.ReplaceAll(s, string(n), Redacted)
	}
	return s
}

// redactBody wraps a response body so no secret echo reaches the caller.
func (r *Route) redactBody(body io.ReadCloser) io.ReadCloser {
	for _, n := range r.needles {
		body = newRedactingBody(body, n, []byte(Redacted))
	}
	return body
}
