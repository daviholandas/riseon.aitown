package credgateway

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// GitHubAPIBase is the only GitHub API origin the gateway talks to. It is a constant, never configuration or
// caller input, so the App key and the installation tokens can only ever be sent to api.github.com.
const GitHubAPIBase = "https://api.github.com"

const (
	githubAPIVersion     = "2022-11-28"
	githubMaxResponse    = 1 << 20
	githubRequestTimeout = 20 * time.Second
	// githubRefreshMargin is how long a cached token must still be valid to be handed to Forgejo: the clone it
	// authorises runs after the token is injected, so a token about to expire is replaced first.
	githubRefreshMargin    = 30 * time.Minute
	githubMinTokenLifetime = 10 * time.Minute
	githubFailureBackoff   = 30 * time.Second
	// githubMaxLifetime rejects a token whose expiry is implausibly far away (GitHub issues one-hour tokens).
	githubMaxLifetime = 2 * time.Hour
	githubJWTBackdate = time.Minute
	githubJWTLifetime = 9 * time.Minute
	githubMinKeyBits  = 2048
	githubMaxKeyBits  = 16384
	// githubMaxTokenLen bounds an installation token. Stateless ghs_<app id>_<JWT> tokens are variable length and
	// well above the old 40-character PAT shape, so the limit is a generous sanity bound, not a format.
	githubMaxTokenLen = 16 << 10
	// githubMaxPEMBytes bounds the decoded PEM private key.
	githubMaxPEMBytes = 64 << 10
	// githubRevokeTimeout bounds the best-effort revocation of a token, which must not depend on the (possibly
	// already cancelled) request that needed it.
	githubRevokeTimeout = 5 * time.Second
)

// mandatoryDenyRepos are infrastructure and governance repositories that never receive an installation token,
// whatever the installation, the catalog or the caller say (lower-case repository names, any owner). It mirrors
// the deny list of the toolbox GitHub App refresh helper so the two token sources stay aligned.
var mandatoryDenyRepos = map[string]bool{
	"riseon.aitown":                   true,
	"riseon.aitownvps":                true,
	"riseon.governance-hermes-plugin": true,
}

// isDeniedRepo reports whether a repository name is on the mandatory infrastructure deny list (case-insensitive).
func isDeniedRepo(repo string) bool {
	return mandatoryDenyRepos[strings.ToLower(strings.TrimSpace(repo))]
}

var (
	githubIDRE = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)
)

// GitHubApp names the environment variables of the GitHub App that mints the repository-scoped, read-only
// installation tokens used to clone private repositories. There is no personal-access-token alternative, and the
// set of importable repositories is the live repository membership of the installation (never configuration).
type GitHubApp struct {
	// AppIDEnv names the variable holding the numeric GitHub App id (the JWT `iss`).
	AppIDEnv string `yaml:"app_id_env"`
	// InstallationIDEnv names the variable holding the numeric installation id.
	InstallationIDEnv string `yaml:"installation_id_env"`
	// PrivateKeyEnv names the variable holding the App private key PEM, base64-encoded so it fits a dotenv line.
	PrivateKeyEnv string `yaml:"private_key_env"`
}

func (a GitHubApp) envNames() []string {
	return []string{a.AppIDEnv, a.InstallationIDEnv, a.PrivateKeyEnv}
}

// githubApp authorises imports against the live installation, mints, verifies and caches installation tokens and
// serves the integration status/catalog. It is safe for concurrent use.
type githubApp struct {
	appID             string
	installationID    string
	appIDNum          int64
	installationIDNum int64
	key               *rsa.PrivateKey
	static            []string // key material forms scrubbed from every error and log line

	now     func() time.Time
	apiBase string
	client  *http.Client // attached by New (SSRF-checked dialer); nil until then

	mu           sync.Mutex
	slots        map[string]*tokenSlot // lower-case owner/repo -> contents:read token, only for authorised repositories
	backoffUntil time.Time
	backoffErr   error

	fetchMu sync.Mutex // serialises integration fetches
	snapMu  sync.Mutex // guards the cached integration snapshot
	snap    *IntegrationStatus
	snapAt  time.Time
	snapGen uint64 // bumped when authorization is removed so an in-flight fetch cannot store a stale snapshot
}

// tokenSlot caches the contents:read token of one repository. The slot lock is held while minting, so concurrent
// requests for one repository share one mint.
type tokenSlot struct {
	mu      sync.Mutex
	repoID  int64
	token   string
	expires time.Time
	dead    atomic.Bool // authorization was removed: nothing minted into this slot may be used
}

// authzError reports that GitHub no longer authorises the import (repository removed from the installation, owner
// mismatch, installation suspended, ...). It is a denial, not an outage: callers get a 403 and cached tokens go.
type authzError struct {
	reason string
	global bool // the whole installation is unusable, not only the requested repository
}

func (e *authzError) Error() string { return e.reason }

// githubTransportError is a failure to talk to GitHub at all (dial refused by the SSRF check, timeout, TLS, an
// unreadable or oversized response): an outage as far as the integration status is concerned.
type githubTransportError struct{ msg string }

func (e *githubTransportError) Error() string { return e.msg }

// githubHTTPError is an unexpected HTTP status from the GitHub API (the body is deliberately dropped).
type githubHTTPError struct{ status int }

func (e *githubHTTPError) Error() string { return describeGitHubStatus(e.status) }

// newGitHubApp validates the three App values. Errors never contain the values.
func newGitHubApp(appID, installationID, keyB64 string) (*githubApp, error) {
	if !githubIDRE.MatchString(appID) {
		return nil, errors.New("app id must be a positive number")
	}
	if !githubIDRE.MatchString(installationID) {
		return nil, errors.New("installation id must be a positive number")
	}
	appNum, err := strconv.ParseInt(appID, 10, 64)
	if err != nil {
		return nil, errors.New("app id must be a positive number")
	}
	instNum, err := strconv.ParseInt(installationID, 10, 64)
	if err != nil {
		return nil, errors.New("installation id must be a positive number")
	}
	key, pemText, err := parseAppPrivateKey(keyB64)
	if err != nil {
		return nil, err
	}
	a := &githubApp{
		appID: appID, installationID: installationID, appIDNum: appNum, installationIDNum: instNum, key: key,
		now: time.Now, apiBase: GitHubAPIBase, slots: map[string]*tokenSlot{},
	}
	a.static = []string{strings.Join(strings.Fields(keyB64), ""), pemText}
	if blk, _ := pem.Decode([]byte(pemText)); blk != nil {
		a.static = append(a.static, base64.StdEncoding.EncodeToString(blk.Bytes))
	}
	return a, nil
}

// parseAppPrivateKey decodes the base64 PEM and parses an unencrypted RSA key (PKCS#1 or PKCS#8) of at least
// 2048 bits. The value is base64 so a multi-line PEM survives dotenv files; whitespace inside it is ignored.
func parseAppPrivateKey(raw string) (*rsa.PrivateKey, string, error) {
	compact := strings.Join(strings.Fields(raw), "")
	if compact == "" {
		return nil, "", errors.New("private key is empty")
	}
	if len(compact) > base64.StdEncoding.EncodedLen(githubMaxPEMBytes) {
		return nil, "", fmt.Errorf("private key PEM is larger than %d bytes", githubMaxPEMBytes)
	}
	der, err := base64.StdEncoding.DecodeString(compact)
	if err != nil {
		der, err = base64.RawStdEncoding.DecodeString(compact)
	}
	if err != nil {
		return nil, "", errors.New("private key must be a base64-encoded PEM")
	}
	if len(der) > githubMaxPEMBytes {
		return nil, "", fmt.Errorf("private key PEM is larger than %d bytes", githubMaxPEMBytes)
	}
	block, rest := pem.Decode(der)
	if block == nil || len(bytes.TrimSpace(rest)) != 0 {
		return nil, "", errors.New("private key must hold exactly one PEM block")
	}
	if len(block.Headers) != 0 {
		return nil, "", errors.New("encrypted private keys are not supported")
	}
	var key *rsa.PrivateKey
	switch block.Type {
	case "RSA PRIVATE KEY":
		key, err = x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return nil, "", errors.New("private key is not a valid PKCS#1 RSA key")
		}
	case "PRIVATE KEY":
		parsed, perr := x509.ParsePKCS8PrivateKey(block.Bytes)
		if perr != nil {
			return nil, "", errors.New("private key is not a valid PKCS#8 key")
		}
		var ok bool
		if key, ok = parsed.(*rsa.PrivateKey); !ok {
			return nil, "", errors.New("private key must be an RSA key")
		}
	default:
		return nil, "", errors.New("private key must be an unencrypted RSA PEM (RSA PRIVATE KEY or PRIVATE KEY)")
	}
	if key.Validate() != nil {
		return nil, "", errors.New("private key is inconsistent")
	}
	if bits := key.N.BitLen(); bits < githubMinKeyBits || bits > githubMaxKeyBits {
		return nil, "", fmt.Errorf("private key must be between %d and %d bits", githubMinKeyBits, githubMaxKeyBits)
	}
	return key, string(der), nil
}

// attach installs the HTTP client (SSRF-checked dialer) the App uses to reach api.github.com.
func (a *githubApp) attach(c *http.Client) { a.client = c }

func b64url(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// signJWT builds the short-lived RS256 App JWT (iat backdated one minute for clock skew, expires in nine).
func (a *githubApp) signJWT(now time.Time) (string, error) {
	claims, err := json.Marshal(struct {
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
		Iss string `json:"iss"`
	}{now.Add(-githubJWTBackdate).Unix(), now.Add(githubJWTLifetime).Unix(), a.appID})
	if err != nil {
		return "", errors.New("could not encode the App JWT claims")
	}
	signing := b64url([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + b64url(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, a.key, crypto.SHA256, sum[:])
	if err != nil {
		return "", errors.New("could not sign the App JWT")
	}
	return signing + "." + b64url(sig), nil
}

// scrub removes the key material, and any dynamic secrets (JWT, tokens) given, from text bound for a caller or a log.
func (a *githubApp) scrub(s string, dynamic ...string) string {
	secrets := append([]string{}, a.static...)
	for _, d := range dynamic {
		secrets = append(secrets, d)
		secrets = append(secrets, strings.Split(d, ".")...) // JWT segments echoed on their own
	}
	for _, n := range redactionNeedles(secrets...) {
		s = strings.ReplaceAll(s, string(n), Redacted)
	}
	return s
}

func describeGitHubStatus(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "GitHub rejected the App JWT (check the app id and private key)"
	case http.StatusForbidden:
		return "GitHub refused the request (App suspended, or rate limited)"
	case http.StatusNotFound:
		return "GitHub installation not found (check the installation id)"
	case http.StatusUnprocessableEntity:
		return "GitHub refused the scope (repository not accessible to the installation, or permission not granted)"
	}
	return fmt.Sprintf("GitHub returned HTTP %d", status)
}

// call performs one GitHub API request and returns the body of a response with the wanted status. A different
// status yields a *githubHTTPError (the GitHub error text is dropped: it may echo request details). bearer is the
// App JWT or an installation token and never appears in an error.
func (a *githubApp) call(ctx context.Context, method, path, bearer string, body any, wantStatus int, maxResp int64) ([]byte, error) {
	if a.client == nil {
		return nil, errors.New("GitHub App client is not initialised")
	}
	ctx, cancel := context.WithTimeout(ctx, githubRequestTimeout)
	defer cancel()
	var rdr io.Reader
	if body != nil {
		enc, err := json.Marshal(body)
		if err != nil {
			return nil, errors.New("could not encode the GitHub request")
		}
		rdr = bytes.NewReader(enc)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.apiBase+path, rdr)
	if err != nil {
		return nil, errors.New("could not build the GitHub request")
	}
	a.setHeaders(req, bearer)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, &githubTransportError{"GitHub request failed: " + a.scrub(err.Error(), bearer)}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResp+1))
	if err != nil || int64(len(raw)) > maxResp {
		return nil, &githubTransportError{"GitHub response is unreadable or too large"}
	}
	if resp.StatusCode != wantStatus {
		return nil, &githubHTTPError{status: resp.StatusCode}
	}
	return raw, nil
}

func (a *githubApp) setHeaders(req *http.Request, bearer string) {
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", githubAPIVersion)
	req.Header.Set("User-Agent", "aitown-credential-gateway")
}

// callJWT is call authenticated as the App (a fresh JWT per request). A GitHub status error keeps its
// *githubHTTPError type so the caller can classify it; any other error is scrubbed of the JWT and the key.
func (a *githubApp) callJWT(ctx context.Context, method, path string, body any, wantStatus int, maxResp int64) ([]byte, error) {
	jwt, err := a.signJWT(a.now())
	if err != nil {
		return nil, err
	}
	raw, err := a.call(ctx, method, path, jwt, body, wantStatus, maxResp)
	if err != nil {
		var he *githubHTTPError
		if errors.As(err, &he) {
			return nil, he
		}
		return nil, a.scrubbed(err, jwt)
	}
	return raw, nil
}

// scrubbed returns err with the given secrets removed from its text, keeping its type for classification.
func (a *githubApp) scrubbed(err error, dynamic ...string) error {
	var te *githubTransportError
	if errors.As(err, &te) {
		return &githubTransportError{a.scrub(te.msg, dynamic...)}
	}
	return errors.New(a.scrub(err.Error(), dynamic...))
}

// installationResponse is the part of `GET /app/installations/{id}` the gateway relies on.
type installationResponse struct {
	ID      int64 `json:"id"`
	AppID   int64 `json:"app_id"`
	Account struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"account"`
	RepositorySelection string            `json:"repository_selection"`
	Permissions         map[string]string `json:"permissions"`
	SuspendedAt         *string           `json:"suspended_at"`
}

// installation reads the live installation (App JWT). A missing installation (uninstalled App) is a denial.
func (a *githubApp) installation(ctx context.Context) (*installationResponse, error) {
	raw, err := a.callJWT(ctx, http.MethodGet, "/app/installations/"+a.installationID, nil, http.StatusOK, githubMaxResponse)
	if err != nil {
		var he *githubHTTPError
		if errors.As(err, &he) && he.status == http.StatusNotFound {
			return nil, &authzError{reason: "GitHub App installation was not found (the App was uninstalled or the installation id is wrong)", global: true}
		}
		return nil, err
	}
	var inst installationResponse
	if err := json.Unmarshal(raw, &inst); err != nil {
		return nil, errors.New("GitHub installation response is not valid JSON")
	}
	if inst.ID != a.installationIDNum || inst.AppID != a.appIDNum || !githubOwnerRE.MatchString(inst.Account.Login) {
		return nil, errors.New("GitHub installation response does not match the configured App installation")
	}
	return &inst, nil
}

var githubOwnerRE = regexp.MustCompile(`^` + migrationOwnerRE + `$`)

// problem reports what makes the installation unusable for imports: "suspended" or "permissions_missing"
// (including the unsupported all-repositories selection), with a fixed reason; empty when it is usable.
func (i *installationResponse) problem() (status, reason string) {
	switch {
	case i.SuspendedAt != nil && strings.TrimSpace(*i.SuspendedAt) != "":
		return statusSuspended, "GitHub App installation is suspended"
	case i.RepositorySelection != "selected":
		return statusPermissionsMissing, "GitHub App installation must be limited to selected repositories (all repositories is not allowed)"
	case i.Permissions["contents"] != "read" && i.Permissions["contents"] != "write":
		return statusPermissionsMissing, "GitHub App installation lacks the contents:read permission"
	}
	return "", ""
}

// installationTokenResponse is the part of `POST /app/installations/{id}/access_tokens` the gateway relies on.
type installationTokenResponse struct {
	Token        string            `json:"token"`
	ExpiresAt    string            `json:"expires_at"`
	Permissions  map[string]string `json:"permissions"`
	Selection    string            `json:"repository_selection"`
	Repositories []struct {
		ID       int64  `json:"id"`
		Name     string `json:"name"`
		FullName string `json:"full_name"`
	} `json:"repositories"`
}

// tokenRequest is the body of the token request. Exactly one of Repositories / RepositoryIDs scopes it to one
// repository (IDs when the repository was already resolved, so a rename or re-creation cannot move the scope);
// neither means every repository the installation selected (catalog discovery, metadata only).
type tokenRequest struct {
	Repositories  []string          `json:"repositories,omitempty"`
	RepositoryIDs []int64           `json:"repository_ids,omitempty"`
	Permissions   map[string]string `json:"permissions"`
}

func validTokenValue(s string) bool {
	if len(s) < MinSecretLength || len(s) > githubMaxTokenLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x21 || c > 0x7e || c == '"' || c == '\'' || c == '\\' {
			return false
		}
	}
	return true
}

// verifyTokenPermissions checks the permissions GitHub granted: the wanted one exactly, and nothing beyond it
// (metadata:read is implicit on every installation token and always allowed).
func verifyTokenPermissions(got map[string]string, want string) error {
	if got[want] != "read" {
		return fmt.Errorf("GitHub returned a token without %s:read", want)
	}
	for name, level := range got {
		if level != "read" || (name != want && name != "metadata") {
			return fmt.Errorf("GitHub returned a token with permissions beyond %s:read", want)
		}
	}
	return nil
}

// verifyScopedToken checks a minted token against what was asked for: exactly one repository (the requested one,
// bound by id when it is known), only the wanted read permission, and a plausible expiry. It never trusts the
// request. It returns the id of the repository the token is scoped to.
func verifyScopedToken(resp *installationTokenResponse, owner, repo string, wantID int64, permission string, now time.Time) (int64, time.Time, error) {
	if !validTokenValue(resp.Token) {
		return 0, time.Time{}, errors.New("GitHub returned a missing or malformed token")
	}
	if resp.Selection != "selected" {
		return 0, time.Time{}, errors.New("GitHub returned a token that is not limited to selected repositories")
	}
	if len(resp.Repositories) != 1 {
		return 0, time.Time{}, errors.New("GitHub returned a token whose repository access differs from the request")
	}
	got := resp.Repositories[0]
	if got.ID <= 0 || (wantID != 0 && got.ID != wantID) ||
		!strings.EqualFold(got.FullName, owner+"/"+repo) || !strings.EqualFold(got.Name, repo) {
		return 0, time.Time{}, errors.New("GitHub returned a token whose repository access differs from the request")
	}
	if isDeniedRepo(got.Name) {
		return 0, time.Time{}, errors.New("GitHub returned a token for a repository on the mandatory infrastructure denylist")
	}
	if err := verifyTokenPermissions(resp.Permissions, permission); err != nil {
		return 0, time.Time{}, err
	}
	expires, err := verifyExpiry(resp.ExpiresAt, now)
	return got.ID, expires, err
}

func verifyExpiry(raw string, now time.Time) (time.Time, error) {
	expires, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, errors.New("GitHub returned an unreadable token expiry")
	}
	switch life := expires.Sub(now); {
	case life <= githubMinTokenLifetime:
		return time.Time{}, errors.New("GitHub returned a token that is expired or about to expire")
	case life > githubMaxLifetime:
		return time.Time{}, errors.New("GitHub returned a token with an implausibly distant expiry")
	}
	return expires, nil
}

// mintToken requests an installation token. The response is parsed but not verified: the caller verifies it and,
// when it refuses the token, revokes it.
func (a *githubApp) mintToken(ctx context.Context, req tokenRequest, maxResp int64) (*installationTokenResponse, error) {
	raw, err := a.callJWT(ctx, http.MethodPost, "/app/installations/"+a.installationID+"/access_tokens", req, http.StatusCreated, maxResp)
	if err != nil {
		return nil, err
	}
	var out installationTokenResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, errors.New("GitHub token response is not valid JSON")
	}
	return &out, nil
}

// authorize is the live authorization of one import: the installation is read now, and a repository-scoped,
// metadata-only token is minted now (then revoked) so GitHub itself answers whether the repository is currently
// part of the installation. It returns the repository id. A cached token never substitutes for this check.
func (a *githubApp) authorize(ctx context.Context, owner, repo string) (int64, error) {
	inst, err := a.installation(ctx)
	if err != nil {
		return 0, err
	}
	if _, reason := inst.problem(); reason != "" {
		return 0, &authzError{reason: reason, global: true}
	}
	if !strings.EqualFold(inst.Account.Login, owner) {
		return 0, &authzError{reason: "repository owner does not match the GitHub App installation account"}
	}
	resp, err := a.mintToken(ctx, tokenRequest{Repositories: []string{repo}, Permissions: map[string]string{"metadata": "read"}}, githubMaxResponse)
	if err != nil {
		var he *githubHTTPError
		if errors.As(err, &he) && he.status == http.StatusUnprocessableEntity {
			return 0, &authzError{reason: "repository is not accessible to the GitHub App installation"}
		}
		return 0, err
	}
	defer a.revoke(ctx, resp.Token) // the discovery token is single use
	id, _, verr := verifyScopedToken(resp, owner, repo, 0, "metadata", a.now())
	if verr != nil {
		return 0, errors.New(a.scrub(verr.Error(), resp.Token))
	}
	return id, nil
}

// token returns an installation token scoped to exactly owner/repo (by repository id) with contents:read. The
// import is authorised live first, on every call: a repository removed from the installation, an owner mismatch,
// a suspended installation or an all-repositories installation fails closed here, before any token is handed out,
// and the cached token of a repository whose authorization is gone is revoked and dropped. minted reports whether
// the contents token was minted by this call.
func (a *githubApp) token(ctx context.Context, owner, repo string) (tok string, minted bool, err error) {
	if isDeniedRepo(repo) {
		return "", false, &authzError{reason: "repository is on the mandatory infrastructure denylist"}
	}
	if err := a.backoffError(); err != nil {
		return "", false, err
	}
	slug := strings.ToLower(owner + "/" + repo)
	id, err := a.authorize(ctx, owner, repo)
	if err != nil {
		a.recordFailure(ctx, slug, err)
		return "", false, err
	}

	a.mu.Lock()
	slot := a.slots[slug]
	if slot == nil {
		slot = &tokenSlot{}
		a.slots[slug] = slot
	}
	a.mu.Unlock()

	slot.mu.Lock()
	defer func() {
		if a.finishTokenSlot(ctx, slot) && err == nil {
			tok, err = "", &authzError{reason: "repository authorization was removed"}
		}
	}()
	if slot.dead.Load() {
		return "", false, &authzError{reason: "repository authorization was removed"}
	}
	if slot.repoID != id { // repository deleted and re-created, or transferred: the old token never carries over
		a.revoke(ctx, slot.token)
		slot.token, slot.expires, slot.repoID = "", time.Time{}, id
	}
	if slot.token != "" && slot.expires.Sub(a.now()) > githubRefreshMargin {
		return slot.token, false, nil
	}
	slot.token, slot.expires = "", time.Time{} // an expiring token is replaced, not revoked: a clone may still use it
	resp, err := a.mintToken(ctx, tokenRequest{RepositoryIDs: []int64{id}, Permissions: map[string]string{"contents": "read"}}, githubMaxResponse)
	if err != nil {
		var he *githubHTTPError
		if errors.As(err, &he) && he.status == http.StatusUnprocessableEntity {
			err = &authzError{reason: "repository is not accessible to the GitHub App installation"}
		}
		a.recordFailure(ctx, slug, err)
		return "", true, err
	}
	_, expires, verr := verifyScopedToken(resp, owner, repo, id, "contents", a.now())
	if verr != nil {
		a.revoke(ctx, resp.Token) // never leave a token we refuse to use alive
		verr = errors.New(a.scrub(verr.Error(), resp.Token))
		a.recordFailure(ctx, slug, verr)
		return "", true, verr
	}
	if slot.dead.Load() { // authorization was removed while minting
		a.revoke(ctx, resp.Token)
		return "", true, &authzError{reason: "repository authorization was removed"}
	}
	slot.token, slot.expires = resp.Token, expires
	return resp.Token, true, nil
}

func (a *githubApp) backoffError() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.backoffErr != nil && a.now().Before(a.backoffUntil) {
		return a.backoffErr
	}
	a.backoffErr, a.backoffUntil = nil, time.Time{}
	return nil
}

// recordFailure reacts to a failed authorization or mint: a denial invalidates the cached token (and the cached
// status) so nothing stale keeps allowing the import; an outage backs every request off for a moment so a looping
// caller cannot hammer GitHub.
func (a *githubApp) recordFailure(ctx context.Context, slug string, err error) {
	var az *authzError
	if errors.As(err, &az) {
		if az.global {
			a.dropAllTokens(ctx)
		} else {
			a.dropToken(ctx, slug)
		}
		a.dropSnapshot()
		return
	}
	if ctx.Err() != nil {
		return // a disconnected caller is not a GitHub outage for other callers
	}
	a.mu.Lock()
	a.backoffErr, a.backoffUntil = err, a.now().Add(githubFailureBackoff)
	a.mu.Unlock()
}

// finishTokenSlot closes the TryLock race in retire: either retirement obtains the unlocked slot itself, or
// the last lock holder observes the dead flag here and completes revocation before returning its result.
func (a *githubApp) finishTokenSlot(ctx context.Context, slot *tokenSlot) bool {
	slot.mu.Unlock()
	if slot.dead.Load() {
		a.retire(ctx, slot)
		return true
	}
	return false
}

// dropToken removes the cached token of one repository and revokes it.
func (a *githubApp) dropToken(ctx context.Context, slug string) {
	a.mu.Lock()
	slot := a.slots[slug]
	delete(a.slots, slug)
	a.mu.Unlock()
	a.retire(ctx, slot)
}

// dropAllTokens removes and revokes every cached token.
func (a *githubApp) dropAllTokens(ctx context.Context) {
	a.mu.Lock()
	slots := a.slots
	a.slots = map[string]*tokenSlot{}
	a.mu.Unlock()
	for _, s := range slots {
		a.retire(ctx, s)
	}
}

// retire marks a slot dead so an in-flight mint discards its result, and revokes the token it still holds.
func (a *githubApp) retire(ctx context.Context, slot *tokenSlot) {
	if slot == nil {
		return
	}
	slot.dead.Store(true)
	if slot.mu.TryLock() {
		tok := slot.token
		slot.token, slot.expires = "", time.Time{}
		slot.mu.Unlock()
		a.revoke(ctx, tok)
	}
}

// cachedTokens reports how many repository tokens are cached (tests and diagnostics; never the tokens).
func (a *githubApp) cachedTokens() int {
	a.mu.Lock()
	slots := make([]*tokenSlot, 0, len(a.slots))
	for _, s := range a.slots {
		slots = append(slots, s)
	}
	a.mu.Unlock()
	n := 0
	for _, s := range slots {
		s.mu.Lock()
		if s.token != "" {
			n++
		}
		s.mu.Unlock()
	}
	return n
}

// revoke best-effort invalidates a token the gateway refuses to use or no longer needs (`DELETE /installation/token`).
func (a *githubApp) revoke(ctx context.Context, token string) {
	if token == "" || !validTokenValue(token) || a.client == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), githubRevokeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, a.apiBase+"/installation/token", nil)
	if err != nil {
		return
	}
	a.setHeaders(req, token)
	if resp, err := a.client.Do(req); err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, githubMaxResponse))
		_ = resp.Body.Close()
	}
}
