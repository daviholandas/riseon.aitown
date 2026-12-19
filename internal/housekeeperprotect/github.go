package housekeeperprotect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// APIBase is the only host this package talks to. Options.BaseURL may replace it only with a loopback address, which
// exists for the fake GitHub server of the tests; the CLI never exposes it.
const APIBase = "https://api.github.com"

const maxResponseBytes = 4 << 20

// resp is one API answer. Status 0 never occurs: transport failures are returned as errors.
type resp struct {
	Status int
	Body   []byte
}

func (r resp) ok() bool { return r.Status >= 200 && r.Status < 300 }

// message extracts GitHub's `message` field (never a credential: GitHub does not echo tokens) for error text.
func (r resp) message() string {
	var m struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(r.Body, &m) == nil && m.Message != "" {
		return m.Message
	}
	s := strings.TrimSpace(string(r.Body))
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

func (r resp) errorf(what string) error {
	return fmt.Errorf("%s: HTTP %d: %s", what, r.Status, r.message())
}

// client is a minimal GitHub REST client. Tokens are passed per call (the admin, runner and read-only credentials
// all go through the same client) and only ever travel in the Authorization header.
type client struct {
	base string
	host string
	hc   *http.Client
}

func newClient(base string, hc *http.Client) (*client, error) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		base = APIBase
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return nil, errors.New("invalid GitHub API base URL")
	}
	if base != APIBase && !isLoopback(u.Hostname()) {
		return nil, errors.New("GitHub API base URL may only be api.github.com (a loopback address is accepted for tests)")
	}
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	// Never follow a redirect to another host: the Authorization header must not leave the API origin.
	cp := *hc
	cp.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.URL.Host != u.Host {
			return errors.New("refusing a redirect away from the GitHub API host")
		}
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		return nil
	}
	return &client{base: base, host: u.Host, hc: &cp}, nil
}

func isLoopback(h string) bool {
	return h == "127.0.0.1" || h == "localhost" || h == "::1" || h == "[::1]"
}

// do sends one request. accept overrides the Accept header (raw file contents).
func (c *client) do(ctx context.Context, token, method, path string, body any, accept string) (resp, error) {
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return resp{}, err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rdr)
	if err != nil {
		return resp{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if accept == "" {
		accept = "application/vnd.github+json"
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "aitown-housekeeper-protect")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.hc.Do(req)
	if err != nil {
		// The transport error names the URL only; it never contains the Authorization header.
		return resp{}, fmt.Errorf("%s %s: %w", method, redactQuery(path), unwrapURLError(err))
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes))
	if err != nil {
		return resp{}, err
	}
	return resp{Status: res.StatusCode, Body: raw}, nil
}

func unwrapURLError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

func redactQuery(p string) string {
	if i := strings.IndexByte(p, '?'); i >= 0 {
		return p[:i]
	}
	return p
}

// getJSON GETs path and decodes a 2xx answer into out. A non-2xx answer is returned as the resp with a nil error so
// callers can distinguish "absent" (404) from failure.
func (c *client) getJSON(ctx context.Context, token, path string, out any) (resp, error) {
	r, err := c.do(ctx, token, http.MethodGet, path, nil, "")
	if err != nil {
		return r, err
	}
	if r.ok() && out != nil {
		if err := json.Unmarshal(r.Body, out); err != nil {
			return r, fmt.Errorf("GET %s: unexpected response: %w", redactQuery(path), err)
		}
	}
	return r, nil
}

// repoRef addresses one repository.
type repoRef struct{ Owner, Name string }

func (r repoRef) String() string { return r.Owner + "/" + r.Name }

func (r repoRef) path(rest string) string {
	return "/repos/" + url.PathEscape(r.Owner) + "/" + url.PathEscape(r.Name) + rest
}

func branchPath(branch string) string { return url.PathEscape(branch) }

// refPath escapes a branch name for the git refs API, where slashes stay literal.
func refPath(branch string) string {
	parts := strings.Split(branch, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// ParseRepo accepts `owner/repo` and the GitHub remote URL forms (https, ssh, scp-like) and rejects every other host.
// URL credentials are discarded and never echoed.
func ParseRepo(s string) (owner, repo string, err error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", "", errors.New("empty repository")
	}
	var path string
	switch {
	case strings.Contains(s, "://"):
		u, perr := url.Parse(s)
		if perr != nil {
			return "", "", errors.New("unparseable repository URL")
		}
		if !strings.EqualFold(u.Hostname(), "github.com") {
			return "", "", fmt.Errorf("repository host %q is not github.com: housekeeper protect supports GitHub only", u.Hostname())
		}
		path = u.Path
	case strings.Contains(s, "@") && strings.Contains(s, ":"):
		// scp-like: git@github.com:owner/repo.git
		hostPath := s[strings.Index(s, "@")+1:]
		i := strings.Index(hostPath, ":")
		if !strings.EqualFold(hostPath[:i], "github.com") {
			return "", "", fmt.Errorf("repository host %q is not github.com: housekeeper protect supports GitHub only", hostPath[:i])
		}
		path = hostPath[i+1:]
	default:
		path = s
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	parts := strings.Split(path, "/")
	if len(parts) != 2 || !validName(parts[0]) || !validName(parts[1]) {
		return "", "", fmt.Errorf("expected <owner>/<repo>, got %q", redactRepoInput(s))
	}
	return parts[0], parts[1], nil
}

func redactRepoInput(s string) string {
	if i := strings.Index(s, "@"); i >= 0 && !strings.HasPrefix(s, "@") {
		return s[i+1:]
	}
	return s
}

func validName(n string) bool {
	if n == "" || n == "." || n == ".." {
		return false
	}
	for _, r := range n {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
		default:
			return false
		}
	}
	return true
}
