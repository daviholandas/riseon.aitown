package dispatch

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
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

var repoPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,38}/[a-z0-9_.-]{1,100}$`)
var shaPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
var branchPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_./-]{0,199}$`)

func validRepo(repo string) bool {
	if !repoPattern.MatchString(repo) {
		return false
	}
	_, name, _ := strings.Cut(repo, "/")
	return name != "." && name != ".." && !strings.HasSuffix(name, ".git")
}

type GitHub struct {
	base                string
	gitBase             string
	client              *http.Client
	appID, installation string
	key                 *rsa.PrivateKey
	testToken           string
	mu                  sync.Mutex
	tokens              map[string]installationToken
	installTokens       map[string]installationToken
	repoInstallations   map[string]string
}

type installationToken struct {
	Value   string    `json:"token"`
	Expires time.Time `json:"expires_at"`
}

func NewGitHub(appID, installation string, keyPEM []byte) (*GitHub, error) {
	for _, id := range []string{appID, installation} {
		if n, err := strconv.ParseUint(id, 10, 64); err != nil || n == 0 {
			return nil, errors.New("invalid GitHub App or installation ID")
		}
	}
	block, rest := pem.Decode(keyPEM)
	if block == nil || len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("invalid GitHub App PEM")
	}
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		parsed, parseErr := x509.ParsePKCS8PrivateKey(block.Bytes)
		if parseErr != nil {
			return nil, errors.New("invalid GitHub App key")
		}
		key, _ = parsed.(*rsa.PrivateKey)
	}
	if key == nil || key.N.BitLen() < 2048 {
		return nil, errors.New("invalid GitHub App RSA key")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyFromEnvironment
	return &GitHub{base: "https://api.github.com", gitBase: "https://github.com", appID: appID, installation: installation, key: key,
		client: &http.Client{Timeout: 30 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		tokens: map[string]installationToken{}}, nil
}

func (g *GitHub) token(ctx context.Context, repo string) (string, error) {
	return g.scopedToken(ctx, repo, false)
}

// Actions logs need a separately scoped token: installations without Actions
// permission must still be able to use the normal dispatcher token.
func (g *GitHub) scopedToken(ctx context.Context, repo string, actions bool) (string, error) {
	if !validRepo(repo) {
		return "", errors.New("invalid repository")
	}
	if g.testToken != "" {
		return g.testToken, nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	cacheKey := repo
	if actions {
		cacheKey += "#actions"
	}
	if token := g.tokens[cacheKey]; now.Add(5 * time.Minute).Before(token.Expires) {
		return token.Value, nil
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, err := json.Marshal(map[string]any{"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(8 * time.Minute).Unix(), "iss": g.appID})
	if err != nil {
		return "", err
	}
	unsigned := header + "." + base64.RawURLEncoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(unsigned))
	signature, err := rsa.SignPKCS1v15(rand.Reader, g.key, crypto.SHA256, digest[:])
	if err != nil {
		return "", errors.New("could not sign GitHub App JWT")
	}
	var token installationToken
	_, name, _ := strings.Cut(repo, "/")
	permissions := map[string]string{"contents": "write", "issues": "write", "pull_requests": "write", "checks": "read", "deployments": "read"}
	if actions {
		permissions["actions"] = "read"
	}
	instID := g.installation
	if override := g.repoInstallations[repo]; override != "" {
		instID = override
	}
	err = g.request(ctx, "POST", "/app/installations/"+instID+"/access_tokens", unsigned+"."+base64.RawURLEncoding.EncodeToString(signature),
		map[string]any{"repositories": []string{name}, "permissions": permissions}, &token)
	if err != nil {
		return "", err
	}
	if token.Value == "" || strings.ContainsAny(token.Value, "\r\n") || !token.Expires.After(now.Add(5*time.Minute)) || token.Expires.After(now.Add(70*time.Minute)) {
		return "", errors.New("invalid GitHub installation token")
	}
	g.tokens[cacheKey] = token
	return token.Value, nil
}

type statusError int

func (e statusError) Error() string { return fmt.Sprintf("GitHub HTTP %d", int(e)) }

func (g *GitHub) request(ctx context.Context, method, endpoint, token string, body, out any) error {
	_, err := g.requestHeader(ctx, method, endpoint, token, body, out)
	return err
}

func (g *GitHub) requestHeader(ctx context.Context, method, endpoint, token string, body, out any) (http.Header, error) {
	var payload io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		payload = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, g.base+endpoint, payload)
	if err != nil {
		return nil, errors.New("invalid GitHub request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return nil, errors.New("GitHub request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.Header, statusError(resp.StatusCode)
	}
	if out == nil {
		return resp.Header, nil
	}
	const max = 16 << 20
	b, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil || len(b) > max || json.Unmarshal(b, out) != nil {
		return nil, errors.New("invalid GitHub response")
	}
	return resp.Header, nil
}

func (g *GitHub) call(ctx context.Context, repo, method, suffix string, body, out any) error {
	_, err := g.callHeader(ctx, repo, method, "/repos/"+repo+suffix, body, out)
	return err
}

func (g *GitHub) callHeader(ctx context.Context, repo, method, endpoint string, body, out any) (http.Header, error) {
	token, err := g.token(ctx, repo)
	if err != nil {
		return nil, err
	}
	header, err := g.requestHeader(ctx, method, endpoint, token, body, out)
	if err == statusError(401) {
		g.mu.Lock()
		delete(g.tokens, repo)
		g.mu.Unlock()
	}
	return header, err
}

var nextLink = regexp.MustCompile(`<([^>]+)>\s*;\s*rel="next"`)

// nextPage returns the endpoint of the next page from the API's own Link
// header. GitHub may use /repositories/{id} in place of /repos/{owner}/{repo}.
// The repository-scoped installation credential stays on the API origin.
func (g *GitHub) nextPage(link, endpoint string) (string, error) {
	match := nextLink.FindStringSubmatch(link)
	if match == nil {
		return "", nil
	}
	base, err := url.Parse(g.base + endpoint)
	if err != nil {
		return "", errors.New("invalid GitHub pagination endpoint")
	}
	target, err := base.Parse(match[1])
	if err != nil || target.Scheme != base.Scheme || !strings.EqualFold(target.Host, base.Host) || target.User != nil {
		return "", errors.New("GitHub pagination link outside the API")
	}
	return target.RequestURI(), nil
}

// pages follows the API's own pagination: a Link header with rel="next" on the
// API host. A short page without a next link ends the list.
func pages[T any](ctx context.Context, g *GitHub, repo, suffix string) ([]T, error) {
	return pagesUpTo[T](ctx, g, repo, suffix, 100)
}

func pagesUpTo[T any](ctx context.Context, g *GitHub, repo, suffix string, limit int) ([]T, error) {
	result := []T{}
	sep := "?"
	if strings.Contains(suffix, "?") {
		sep = "&"
	}
	endpoint := "/repos/" + repo + suffix + sep + "per_page=100"
	visited := map[string]bool{}
	for page := 1; ; page++ {
		if visited[endpoint] || page > limit {
			return nil, errors.New("GitHub pagination did not finish")
		}
		visited[endpoint] = true
		var batch []T
		header, err := g.callHeader(ctx, repo, "GET", endpoint, nil, &batch)
		if err != nil {
			return nil, err
		}
		result = append(result, batch...)
		next, err := g.nextPage(strings.Join(header.Values("Link"), ","), endpoint)
		if err != nil {
			return nil, err
		}
		if next == "" {
			return result, nil
		}
		endpoint = next
	}
}

type identity struct {
	Login string `json:"login"`
}

// gqlActor is a GraphQL actor. GitHub names a Bot by its slug there, without the
// "[bot]" suffix the REST API appends, so the type is what identifies it.
type gqlActor struct {
	Type  string `json:"__typename"`
	Login string `json:"login"`
}
type label struct {
	Name string `json:"name"`
}
type issue struct {
	Number      int       `json:"number"`
	Title       string    `json:"title"`
	Body        string    `json:"body"`
	State       string    `json:"state"`
	StateReason string    `json:"state_reason,omitempty"`
	NodeID      string    `json:"node_id"`
	User        identity  `json:"user"`
	Labels      []label   `json:"labels"`
	PullRequest *struct{} `json:"pull_request"`
	Created     time.Time `json:"created_at"`
	Updated     time.Time `json:"updated_at"`
}

type timelineEntry struct {
	ID     int64     `json:"id"`
	Event  string    `json:"event"`
	Actor  *identity `json:"actor"`
	Label  label     `json:"label"`
	Rename struct {
		To string `json:"to"`
	} `json:"rename"`
	Created time.Time `json:"created_at"`
}

type pull struct {
	Number   int        `json:"number"`
	NodeID   string     `json:"node_id"`
	Draft    bool       `json:"draft"`
	State    string     `json:"state"`
	MergedAt *time.Time `json:"merged_at"`
	Created  time.Time  `json:"created_at"`
	MergeSHA string     `json:"merge_commit_sha"`
	User     identity   `json:"user"`
	Head     pullRef    `json:"head"`
	Base     pullRef    `json:"base"`
}
type pullRef struct {
	Ref  string `json:"ref"`
	SHA  string `json:"sha"`
	Repo *struct {
		Name string `json:"full_name"`
	} `json:"repo"`
}

func (p pullRef) matches(repo, ref string) bool {
	return p.Repo != nil && strings.EqualFold(p.Repo.Name, repo) && p.Ref == ref
}
func issuePath(n int) string { return "/issues/" + strconv.Itoa(n) }
func pullPath(n int) string  { return "/pulls/" + strconv.Itoa(n) }
func (g *GitHub) issue(ctx context.Context, repo string, n int) (issue, error) {
	var i issue
	err := g.call(ctx, repo, "GET", issuePath(n), nil, &i)
	return i, err
}
func (g *GitHub) timeline(ctx context.Context, repo string, n int) ([]timelineEntry, error) {
	return pages[timelineEntry](ctx, g, repo, issuePath(n)+"/timeline")
}

const maxBodyEditPages = 10

func (g *GitHub) bodyEdit(ctx context.Context, repo string, i issue, trusted func(gqlActor) bool) (*time.Time, error) {
	token, err := g.token(ctx, repo)
	if err != nil {
		return nil, err
	}
	var edited *time.Time
	cursor := ""
	seen := 0
	for page := 1; page <= maxBodyEditPages; page++ {
		var document struct {
			Data struct {
				Node *struct {
					Title   string     `json:"title"`
					Body    string     `json:"body"`
					Editor  *gqlActor  `json:"editor"`
					Edited  *time.Time `json:"lastEditedAt"`
					History *struct {
						Count    int `json:"totalCount"`
						PageInfo struct {
							HasNextPage bool   `json:"hasNextPage"`
							EndCursor   string `json:"endCursor"`
						} `json:"pageInfo"`
						Nodes []struct {
							Editor  *gqlActor  `json:"editor"`
							Deleted *time.Time `json:"deletedAt"`
						} `json:"nodes"`
					} `json:"userContentEdits"`
				} `json:"node"`
			} `json:"data"`
			Errors []json.RawMessage `json:"errors"`
		}
		vars := map[string]any{"id": i.NodeID}
		if cursor != "" {
			vars["after"] = cursor
		}
		err = g.request(ctx, "POST", "/graphql", token, map[string]any{
			"query": `query($id: ID!, $after: String) { node(id: $id) { ... on Issue {
				title body editor { __typename login } lastEditedAt
				userContentEdits(first: 100, after: $after) {
					totalCount
					pageInfo { hasNextPage endCursor }
					nodes { editor { __typename login } deletedAt }
				}
			} } }`,
			"variables": vars,
		}, &document)
		if err != nil {
			return nil, err
		}
		node := document.Data.Node
		if len(document.Errors) > 0 || node == nil || node.Title != i.Title || node.Body != i.Body {
			return nil, errors.New("issue changed while reading contents")
		}
		if node.Edited == nil {
			return nil, nil
		}
		edited = node.Edited
		if node.Editor == nil || !trusted(*node.Editor) || node.History == nil || node.History.Count == 0 {
			return nil, errUntrusted
		}
		for _, edit := range node.History.Nodes {
			if edit.Editor == nil || !trusted(*edit.Editor) || edit.Deleted != nil {
				return nil, errUntrusted
			}
		}
		seen += len(node.History.Nodes)
		if !node.History.PageInfo.HasNextPage {
			if seen != node.History.Count {
				return nil, errUntrusted
			}
			return edited, nil
		}
		if page == maxBodyEditPages {
			return nil, errTooManyEdits
		}
		if node.History.PageInfo.EndCursor == "" {
			return nil, errUntrusted
		}
		cursor = node.History.PageInfo.EndCursor
	}
	return nil, errTooManyEdits
}

func (g *GitHub) defaultBranch(ctx context.Context, repo string) (string, error) {
	var metadata struct {
		Default string `json:"default_branch"`
	}
	if err := g.call(ctx, repo, "GET", "", nil, &metadata); err != nil {
		return "", err
	}
	if !branchPattern.MatchString(metadata.Default) || strings.HasPrefix(metadata.Default, "factory/") {
		return "", errors.New("invalid default branch")
	}
	return metadata.Default, nil
}

func (g *GitHub) findPull(ctx context.Context, repo, branch, base, app string) (*pull, error) {
	return g.findPullSkipping(ctx, repo, branch, base, app, nil)
}

// findPullSkipping ignores previously merged pull requests recorded in earlier rounds of the task.
// Every pull request matching the branch still has to satisfy base, bot author and SHA checks.
func (g *GitHub) findPullSkipping(ctx context.Context, repo, branch, base, app string, skipMerged []int) (*pull, error) {
	owner, _, _ := strings.Cut(repo, "/")
	pulls, err := pages[pull](ctx, g, repo, "/pulls?state=all&head="+url.QueryEscape(owner+":"+branch))
	if err != nil {
		return nil, err
	}
	var found *pull
	for _, p := range pulls {
		if !p.Head.matches(repo, branch) {
			continue
		}
		if !p.Base.matches(repo, base) || !strings.EqualFold(p.User.Login, app) || p.Number <= 0 || !shaPattern.MatchString(p.Head.SHA) {
			return nil, errUnsafePull
		}
		if slices.Contains(skipMerged, p.Number) {
			if p.State != "closed" {
				return nil, errUnsafePull
			}
			if p.MergedAt == nil {
				var current pull
				if err := g.call(ctx, repo, "GET", pullPath(p.Number), nil, &current); err != nil {
					return nil, err
				}
				if current.Number != p.Number || !current.Head.matches(repo, branch) || !current.Base.matches(repo, base) ||
					!strings.EqualFold(current.User.Login, app) || !shaPattern.MatchString(current.Head.SHA) || current.MergedAt == nil {
					return nil, errUnsafePull
				}
			}
			continue
		}
		if found != nil {
			return nil, errUnsafePull
		}
		found = &p
	}
	if found != nil && found.State == "closed" {
		var current pull
		if err := g.call(ctx, repo, "GET", pullPath(found.Number), nil, &current); err != nil {
			return nil, err
		}
		if current.Number != found.Number || !current.Head.matches(repo, branch) || !current.Base.matches(repo, base) ||
			!strings.EqualFold(current.User.Login, app) || !shaPattern.MatchString(current.Head.SHA) {
			return nil, errUnsafePull
		}
		found = &current
	}
	return found, nil
}

var errUnsafePull = errors.New("unexpected pull request")
var errDraftUnsupported = errors.New("draft pull requests are not supported")

func isDraftUnsupportedMessage(msg string) bool {
	lower := strings.ToLower(msg)
	if !strings.Contains(lower, "draft") {
		return false
	}
	for _, phrase := range []string{
		"not supported",
		"does not support",
		"not available",
		"unavailable",
		"not allowed",
		"current plan",
		"paid plan",
	} {
		if strings.Contains(lower, phrase) {
			return true
		}
	}
	return false
}

func isDraftUnsupported(body []byte) bool {
	var payload struct {
		Message string `json:"message"`
		Errors  []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return false
	}
	if len(payload.Errors) > 0 {
		for _, e := range payload.Errors {
			if !isDraftUnsupportedMessage(e.Message) {
				return false
			}
		}
		return true
	}
	return isDraftUnsupportedMessage(payload.Message)
}

func (g *GitHub) createPull(ctx context.Context, repo, title, head, base, body string, draft bool) error {
	token, err := g.token(ctx, repo)
	if err != nil {
		return err
	}
	b, err := json.Marshal(map[string]any{
		"title": title,
		"head":  head,
		"base":  base,
		"body":  body,
		"draft": draft,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", g.base+"/repos/"+repo+"/pulls", bytes.NewReader(b))
	if err != nil {
		return errors.New("invalid GitHub request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Content-Type", "application/json")
	resp, err := g.client.Do(req)
	if err != nil {
		return errors.New("GitHub request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		g.mu.Lock()
		delete(g.tokens, repo)
		g.mu.Unlock()
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	if draft && resp.StatusCode == http.StatusUnprocessableEntity {
		const maxErr = 64 << 10
		errBody, readErr := io.ReadAll(io.LimitReader(resp.Body, maxErr))
		if readErr == nil && isDraftUnsupported(errBody) {
			return errDraftUnsupported
		}
	}
	return statusError(resp.StatusCode)
}

// setPullDraft transitions an open pull request between draft and ready for
// review via GraphQL. It is idempotent: a PR already in the requested state
// succeeds without a mutation, and a mutation error is re-checked against REST.
func (g *GitHub) setPullDraft(ctx context.Context, repo string, p *pull, draft bool) error {
	if p == nil {
		return errors.New("missing pull request")
	}
	if p.Draft == draft {
		return nil
	}
	if p.NodeID == "" {
		return errors.New("pull request is missing node_id")
	}
	token, err := g.token(ctx, repo)
	if err != nil {
		return err
	}
	query := `mutation($id: ID!) { markPullRequestReadyForReview(input: { pullRequestId: $id }) { pullRequest { id isDraft } } }`
	if draft {
		query = `mutation($id: ID!) { convertPullRequestToDraft(input: { pullRequestId: $id }) { pullRequest { id isDraft } } }`
	}
	var document struct {
		Data struct {
			Ready *struct {
				PullRequest *struct {
					ID      string `json:"id"`
					IsDraft bool   `json:"isDraft"`
				} `json:"pullRequest"`
			} `json:"markPullRequestReadyForReview"`
			Draft *struct {
				PullRequest *struct {
					ID      string `json:"id"`
					IsDraft bool   `json:"isDraft"`
				} `json:"pullRequest"`
			} `json:"convertPullRequestToDraft"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	err = g.request(ctx, "POST", "/graphql", token, map[string]any{
		"query":     query,
		"variables": map[string]any{"id": p.NodeID},
	}, &document)
	if err == statusError(http.StatusUnauthorized) {
		g.mu.Lock()
		delete(g.tokens, repo)
		g.mu.Unlock()
	}
	if err != nil {
		return err
	}
	if len(document.Errors) > 0 {
		var current pull
		if getErr := g.call(ctx, repo, "GET", pullPath(p.Number), nil, &current); getErr == nil && current.Number == p.Number && current.Draft == draft {
			p.Draft = draft
			return nil
		}
		if draft {
			allUnsupported := true
			for _, e := range document.Errors {
				if !isDraftUnsupportedMessage(e.Message) {
					allUnsupported = false
					break
				}
			}
			if allUnsupported {
				return errDraftUnsupported
			}
		}
		return errors.New("GitHub GraphQL pull request mutation failed")
	}
	if draft && document.Data.Draft != nil && document.Data.Draft.PullRequest != nil {
		p.Draft = document.Data.Draft.PullRequest.IsDraft
	} else if !draft && document.Data.Ready != nil && document.Data.Ready.PullRequest != nil {
		p.Draft = document.Data.Ready.PullRequest.IsDraft
	} else {
		p.Draft = draft
	}
	return nil
}
