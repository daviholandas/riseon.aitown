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
	"strings"
	"sync"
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
)

// mandatoryDenyRepos are infrastructure and governance repositories that never receive an installation token,
// whatever the allowlist, the installation or the caller say (lower-case repository names, any owner). It mirrors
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
// installation tokens used to clone private repositories. There is no personal-access-token alternative.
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

// githubApp mints, verifies and caches installation tokens. It is safe for concurrent use.
type githubApp struct {
	appID          string
	installationID string
	key            *rsa.PrivateKey
	allowed        map[string]bool // lower-case owner/repo the app may ever mint for (deny list already applied)
	static         []string        // key material forms scrubbed from every error and log line

	now     func() time.Time
	apiBase string
	client  *http.Client // attached by New (SSRF-checked dialer); nil until then

	mu      sync.Mutex
	entries map[string]*tokenEntry
}

type tokenEntry struct {
	mu         sync.Mutex // held while minting, so concurrent requests for one repository share one mint
	token      string
	expires    time.Time
	retryAfter time.Time
	lastErr    error
}

// newGitHubApp validates the three App values. Errors never contain the values.
func newGitHubApp(appID, installationID, keyB64 string, allowed map[string]bool) (*githubApp, error) {
	if !githubIDRE.MatchString(appID) {
		return nil, errors.New("app id must be a positive number")
	}
	if !githubIDRE.MatchString(installationID) {
		return nil, errors.New("installation id must be a positive number")
	}
	key, pemText, err := parseAppPrivateKey(keyB64)
	if err != nil {
		return nil, err
	}
	a := &githubApp{
		appID: appID, installationID: installationID, key: key,
		allowed: map[string]bool{}, now: time.Now, apiBase: GitHubAPIBase, entries: map[string]*tokenEntry{},
	}
	for k := range allowed {
		a.allowed[k] = true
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

// token returns an installation token scoped to exactly owner/repo with contents:read, minting or refreshing it
// when the cached one expires within githubRefreshMargin. minted reports whether GitHub was called.
func (a *githubApp) token(ctx context.Context, owner, repo string) (tok string, minted bool, err error) {
	if isDeniedRepo(repo) {
		return "", false, errors.New("repository is on the mandatory infrastructure denylist")
	}
	key := strings.ToLower(owner + "/" + repo)
	if !a.allowed[key] {
		return "", false, errors.New("repository is not in the import allowlist")
	}
	a.mu.Lock()
	e := a.entries[key]
	if e == nil {
		e = &tokenEntry{}
		a.entries[key] = e
	}
	a.mu.Unlock()

	e.mu.Lock()
	defer e.mu.Unlock()
	if a.now().Before(e.retryAfter) {
		return "", false, e.lastErr
	}
	if e.token != "" && e.expires.Sub(a.now()) > githubRefreshMargin {
		return e.token, false, nil
	}
	e.token, e.expires = "", time.Time{}
	tok, expires, err := a.mint(ctx, owner, repo)
	if err != nil {
		e.lastErr, e.retryAfter = err, a.now().Add(githubFailureBackoff)
		return "", true, err
	}
	e.lastErr, e.retryAfter = nil, time.Time{}
	e.token, e.expires = tok, expires
	return tok, true, nil
}

// installationTokenResponse is the part of `POST /app/installations/{id}/access_tokens` the gateway relies on.
type installationTokenResponse struct {
	Token        string            `json:"token"`
	ExpiresAt    string            `json:"expires_at"`
	Permissions  map[string]string `json:"permissions"`
	Selection    string            `json:"repository_selection"`
	Repositories []struct {
		Name     string `json:"name"`
		FullName string `json:"full_name"`
	} `json:"repositories"`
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

// verifyInstallationToken checks a minted token against what was asked for: exactly one repository (the requested
// one), contents:read as the only meaningful permission, and a plausible expiry. It never trusts the request.
func verifyInstallationToken(resp *installationTokenResponse, owner, repo string, now time.Time) (time.Time, error) {
	if !validTokenValue(resp.Token) {
		return time.Time{}, errors.New("GitHub returned a missing or malformed token")
	}
	if resp.Selection != "selected" {
		return time.Time{}, errors.New("GitHub returned a token that is not limited to selected repositories")
	}
	if len(resp.Repositories) != 1 ||
		!strings.EqualFold(resp.Repositories[0].FullName, owner+"/"+repo) || !strings.EqualFold(resp.Repositories[0].Name, repo) {
		return time.Time{}, errors.New("GitHub returned a token whose repository access differs from the request")
	}
	if resp.Permissions["contents"] != "read" {
		return time.Time{}, errors.New("GitHub returned a token without contents:read")
	}
	for name, level := range resp.Permissions {
		if level != "read" || (name != "contents" && name != "metadata") {
			return time.Time{}, errors.New("GitHub returned a token with permissions beyond contents:read")
		}
	}
	expires, err := time.Parse(time.RFC3339, resp.ExpiresAt)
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

func describeGitHubStatus(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "GitHub rejected the App JWT (check the app id and private key)"
	case http.StatusForbidden:
		return "GitHub refused the request (App suspended, or rate limited)"
	case http.StatusNotFound:
		return "GitHub installation not found (check the installation id)"
	case http.StatusUnprocessableEntity:
		return "GitHub refused the scope (repository not accessible to the installation, or contents:read not granted)"
	}
	return fmt.Sprintf("GitHub returned HTTP %d", status)
}

func (a *githubApp) mint(ctx context.Context, owner, repo string) (string, time.Time, error) {
	if a.client == nil {
		return "", time.Time{}, errors.New("GitHub App client is not initialised")
	}
	ctx, cancel := context.WithTimeout(ctx, githubRequestTimeout)
	defer cancel()
	jwt, err := a.signJWT(a.now())
	if err != nil {
		return "", time.Time{}, err
	}
	body, err := json.Marshal(struct {
		Repositories []string          `json:"repositories"`
		Permissions  map[string]string `json:"permissions"`
	}{[]string{repo}, map[string]string{"contents": "read"}})
	if err != nil {
		return "", time.Time{}, errors.New("could not encode the token request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.apiBase+"/app/installations/"+a.installationID+"/access_tokens", bytes.NewReader(body))
	if err != nil {
		return "", time.Time{}, errors.New("could not build the token request")
	}
	a.setHeaders(req, jwt)
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		return "", time.Time{}, errors.New("GitHub token request failed: " + a.scrub(err.Error(), jwt))
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, githubMaxResponse+1))
	if err != nil || len(raw) > githubMaxResponse {
		return "", time.Time{}, errors.New("GitHub token response is unreadable or too large")
	}
	if resp.StatusCode != http.StatusCreated {
		// The body is deliberately dropped: GitHub error text may echo request details.
		return "", time.Time{}, errors.New(describeGitHubStatus(resp.StatusCode))
	}
	var out installationTokenResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", time.Time{}, errors.New("GitHub token response is not valid JSON")
	}
	expires, err := verifyInstallationToken(&out, owner, repo, a.now())
	if err != nil {
		a.revoke(ctx, out.Token) // never leave a token we refuse to use alive
		return "", time.Time{}, errors.New(a.scrub(err.Error(), jwt, out.Token))
	}
	return out.Token, expires, nil
}

func (a *githubApp) setHeaders(req *http.Request, bearer string) {
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", githubAPIVersion)
	req.Header.Set("User-Agent", "aitown-credential-gateway")
}

// revoke best-effort invalidates a token the gateway refuses to use (`DELETE /installation/token`).
func (a *githubApp) revoke(ctx context.Context, token string) {
	if token == "" || !validTokenValue(token) {
		return
	}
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
