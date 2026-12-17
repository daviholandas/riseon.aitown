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

// Migration turns a route into a fixed, single-purpose private-repository import endpoint for Forgejo's
// `POST /api/v1/repos/migrate`. The caller (a factory agent) only names an allowlisted GitHub repository; the
// gateway holds the read-only GitHub token and the Forgejo importer token, validates every field, pins the
// destination organization, and injects the source credentials into the Forgejo request body. Neither token ever
// reaches the caller (ADR-0010).
//
// A route with a Migration block is constrained at load time and the constraints cannot be loosened by other
// settings: inject must be `token`, only POST on exactly MigrationPath, no provenance, direct_oauth,
// query_params, hosts or ca_env, an upstream without a path, and none of its environment variables may be
// referenced by another route.
type Migration struct {
	// GitHubTokenEnv names the variable holding the read-only GitHub token used as the clone password.
	GitHubTokenEnv string `yaml:"github_token_env"`
	// RepositoriesEnv names the variable holding the exact `owner/repo` allowlist (comma, space or newline
	// separated; no wildcards).
	RepositoriesEnv string `yaml:"repositories_env"`
	// OrganizationEnv names the variable holding the one Forgejo organization imports are created in.
	OrganizationEnv string `yaml:"organization_env"`

	sourceToken string
	org         string
	repos       map[string]bool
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
	if allowGitSuffix {
		repo = strings.TrimSuffix(repo, ".git")
	}
	if repo == "" || repo == "." || repo == ".." || strings.HasSuffix(repo, ".git") {
		return "", "", false
	}
	return owner, repo, true
}

// secretEnvNames lists the environment variables of a route (credential first).
func (r *Route) secretEnvNames() []string {
	names := []string{r.CredentialEnv}
	if m := r.Migration; m != nil {
		names = append(names, m.GitHubTokenEnv, m.RepositoriesEnv, m.OrganizationEnv)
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
		"github_token_env": m.GitHubTokenEnv, "repositories_env": m.RepositoriesEnv, "organization_env": m.OrganizationEnv,
	} {
		if !envNameRE.MatchString(name) {
			return fmt.Errorf("route %q: migration.%s %q is not a valid env name", r.Name, field, name)
		}
	}
	names := map[string]bool{r.CredentialEnv: true}
	for _, n := range []string{m.GitHubTokenEnv, m.RepositoriesEnv, m.OrganizationEnv} {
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
// four variables unset leaves the route disabled (503); anything in between is a configuration error.
func (r *Route) resolveMigrationEnv(getenv func(string) string, credential string) (configured bool, err error) {
	m := r.Migration
	token := strings.TrimSpace(getenv(m.GitHubTokenEnv))
	reposRaw := strings.TrimSpace(getenv(m.RepositoriesEnv))
	org := strings.TrimSpace(getenv(m.OrganizationEnv))
	values := []struct{ env, val string }{
		{r.CredentialEnv, credential}, {m.GitHubTokenEnv, token}, {m.RepositoriesEnv, reposRaw}, {m.OrganizationEnv, org},
	}
	var missing []string
	for _, v := range values {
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
	if strings.ContainsAny(token, " \t\r\n\x00") || strings.ContainsAny(token, "\x7f") {
		return false, fmt.Errorf("route %q: %s must not contain whitespace or control characters", r.Name, m.GitHubTokenEnv)
	}
	if len(token) < MinSecretLength {
		return false, fmt.Errorf("route %q: %s is shorter than %d characters", r.Name, m.GitHubTokenEnv, MinSecretLength)
	}
	if token == credential {
		return false, fmt.Errorf("route %q: %s and %s must be different credentials", r.Name, m.GitHubTokenEnv, r.CredentialEnv)
	}
	if !migrationOrgRE.MatchString(org) {
		return false, fmt.Errorf("route %q: %s must be a single Forgejo organization name", r.Name, m.OrganizationEnv)
	}
	repos := map[string]bool{}
	for _, entry := range strings.FieldsFunc(reposRaw, func(c rune) bool { return c == ',' || c == ' ' || c == '\t' || c == '\n' || c == '\r' }) {
		owner, repo, ok := splitMigrationRepo(migrationSlugRE, entry, false)
		if !ok {
			return false, fmt.Errorf("route %q: %s entry %d is not an exact owner/repo name", r.Name, m.RepositoriesEnv, len(repos)+1)
		}
		repos[strings.ToLower(owner+"/"+repo)] = true
		if len(repos) > migrationMaxRepos {
			return false, fmt.Errorf("route %q: %s lists more than %d repositories", r.Name, m.RepositoriesEnv, migrationMaxRepos)
		}
	}
	if len(repos) == 0 {
		return false, fmt.Errorf("route %q: %s lists no repository", r.Name, m.RepositoriesEnv)
	}
	m.sourceToken, m.org, m.repos = token, org, repos
	return true, nil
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

// buildUpstreamBody validates the caller's JSON and returns the Forgejo request carrying the injected source
// credentials, plus an audit note (owner/repo only). Error messages never echo caller-supplied values.
func (m *Migration) buildUpstreamBody(body []byte) ([]byte, string, *migrationError) {
	fields, err := parseTopLevel(body)
	if err != nil {
		return nil, "", badMigration(err.Error())
	}
	for name := range fields {
		switch name {
		case "clone_addr", "repo_name", "repo_owner", "private", "mirror", "service":
		case "auth_username", "auth_password", "auth_token":
			return nil, "", deniedMigration("caller-supplied source credentials are not allowed; the gateway injects them")
		default:
			return nil, "", badMigration("unsupported field in migration request (allowed: clone_addr, repo_name, repo_owner, private, mirror, service)")
		}
	}
	rawClone, ok := fields["clone_addr"]
	if !ok {
		return nil, "", badMigration("clone_addr is required")
	}
	clone, ok := rawString(rawClone)
	if !ok {
		return nil, "", badMigration("clone_addr must be a string")
	}
	owner, repo, ok := splitMigrationRepo(migrationCloneRE, clone, true)
	if !ok {
		return nil, "", badMigration("clone_addr must be https://github.com/<owner>/<repo>[.git] without port, query, fragment or credentials")
	}
	slug := owner + "/" + repo
	if !m.repos[strings.ToLower(slug)] {
		return nil, "", deniedMigration("repository " + slug + " is not in the import allowlist")
	}
	rawName, ok := fields["repo_name"]
	if !ok {
		return nil, "", badMigration("repo_name is required")
	}
	if name, ok := rawString(rawName); !ok || name != repo {
		return nil, "", badMigration("repo_name must equal the source repository name " + repo)
	}
	if raw, present := fields["repo_owner"]; present {
		if s, ok := rawString(raw); !ok || s != m.org {
			return nil, "", deniedMigration("repo_owner must be the configured import organization " + m.org)
		}
	}
	if raw, present := fields["private"]; present {
		if b, ok := rawBool(raw); !ok || !b {
			return nil, "", deniedMigration("private must be true")
		}
	}
	if raw, present := fields["mirror"]; present {
		if b, ok := rawBool(raw); !ok || b {
			return nil, "", deniedMigration("mirror must be false")
		}
	}
	if raw, present := fields["service"]; present {
		if s, ok := rawString(raw); !ok || s != "git" {
			return nil, "", deniedMigration(`service must be "git"`)
		}
	}
	out, err := json.Marshal(migrationRequest{
		CloneAddr:    "https://github.com/" + slug + ".git",
		AuthUsername: migrationSourceUsername,
		AuthPassword: m.sourceToken,
		RepoOwner:    m.org,
		RepoName:     repo,
		Service:      "git",
		Mirror:       false,
		Private:      true,
	})
	if err != nil {
		return nil, "", badMigration("could not encode the migration request")
	}
	return out, "migrate " + slug + " to " + m.org, nil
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
	upstream, note, merr := rr.route.Migration.buildUpstreamBody(body)
	if merr != nil {
		g.reject(w, r, start, name, merr.status, "aitown credential gateway: "+merr.msg)
		return false
	}
	rr.note = note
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
