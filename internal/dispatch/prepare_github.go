package dispatch

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

var (
	errWorkflowsPermission = errors.New("GitHub App is missing workflows write permission")
	errPrepareBranchExists = errors.New("preparation branch already exists")
)

func isWorkflowsPermissionMsg(body []byte) bool {
	lower := strings.ToLower(string(body))
	if strings.Contains(lower, "workflow") &&
		(strings.Contains(lower, "permission") ||
			strings.Contains(lower, "refusing to allow") ||
			strings.Contains(lower, "not granted") ||
			strings.Contains(lower, "not accessible") ||
			strings.Contains(lower, "denied")) {
		return true
	}
	return false
}

func isTokenPermissionMissingMsg(body []byte) bool {
	lower := strings.ToLower(string(body))
	return strings.Contains(lower, "permission") &&
		(strings.Contains(lower, "not granted") ||
			strings.Contains(lower, "does not have") ||
			strings.Contains(lower, "invalid") ||
			strings.Contains(lower, "workflow"))
}

// workflowsToken requests a separately scoped installation token with workflows: write
// so normal operations never hold workflows permission and missing permission is
// detected cleanly before creating any branch or commit.
func (g *GitHub) workflowsToken(ctx context.Context, repo string) (string, error) {
	return g.limitedToken(ctx, repo, "#workflows", map[string]string{
		"contents":      "write",
		"pull_requests": "write",
		"workflows":     "write",
	})
}

// limitedToken is an installation token of one repository with only the given permissions.
func (g *GitHub) limitedToken(ctx context.Context, repo, purpose string, permissions map[string]string) (string, error) {
	if !validRepo(repo) {
		return "", errors.New("invalid repository")
	}
	if g.testToken != "" {
		return g.testToken, nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	cacheKey := repo + purpose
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
	jwt := unsigned + "." + base64.RawURLEncoding.EncodeToString(signature)
	_, name, _ := strings.Cut(repo, "/")
	instID := g.installation
	if override := g.repoInstallations[repo]; override != "" {
		instID = override
	}
	payload, err := json.Marshal(map[string]any{"repositories": []string{name}, "permissions": permissions})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", g.base+"/app/installations/"+instID+"/access_tokens", bytes.NewReader(payload))
	if err != nil {
		return "", errors.New("invalid GitHub request")
	}
	req.Header.Set("Authorization", "Bearer "+jwt)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Content-Type", "application/json")
	resp, err := g.client.Do(req)
	if err != nil {
		return "", errors.New("GitHub request failed")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", errors.New("could not read GitHub response")
	}
	if resp.StatusCode == http.StatusUnprocessableEntity || resp.StatusCode == http.StatusForbidden {
		if purpose == "#workflows" && isTokenPermissionMissingMsg(body) {
			return "", errWorkflowsPermission
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", statusError(resp.StatusCode)
	}
	var token installationToken
	if json.Unmarshal(body, &token) != nil || token.Value == "" || strings.ContainsAny(token.Value, "\r\n") ||
		!token.Expires.After(now.Add(5*time.Minute)) || token.Expires.After(now.Add(70*time.Minute)) {
		return "", errors.New("invalid GitHub installation token")
	}
	g.tokens[cacheKey] = token
	return token.Value, nil
}

func (g *GitHub) gitDataRequest(ctx context.Context, repo, token, method, endpoint string, body, out any) error {
	var payload io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, g.base+"/repos/"+repo+endpoint, payload)
	if err != nil {
		return errors.New("invalid GitHub request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return errors.New("GitHub request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		g.mu.Lock()
		delete(g.tokens, repo)
		delete(g.tokens, repo+"#workflows")
		delete(g.tokens, repo+factoryPurpose)
		g.mu.Unlock()
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnprocessableEntity) && isWorkflowsPermissionMsg(errBody) {
			return errWorkflowsPermission
		}
		if method == "POST" && endpoint == "/git/refs" && resp.StatusCode == http.StatusUnprocessableEntity {
			if strings.Contains(strings.ToLower(string(errBody)), "reference already exists") {
				return errPrepareBranchExists
			}
		}
		return statusError(resp.StatusCode)
	}
	if out != nil {
		dec := json.NewDecoder(io.LimitReader(resp.Body, 4<<20))
		if err := dec.Decode(out); err != nil {
			return errors.New("invalid GitHub response")
		}
	}
	return nil
}

func (g *GitHub) getBranchRefSHA(ctx context.Context, repo, branch string) (sha string, exists bool, err error) {
	token, err := g.token(ctx, repo)
	if err != nil {
		return "", false, err
	}
	var out struct {
		Ref    string `json:"ref"`
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	err = g.gitDataRequest(ctx, repo, token, "GET", "/git/ref/heads/"+encodeContentsPath(branch), nil, &out)
	if err == statusError(http.StatusNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if !shaPattern.MatchString(out.Object.SHA) {
		return "", true, errors.New("invalid branch SHA from GitHub")
	}
	return out.Object.SHA, true, nil
}

func (g *GitHub) getCommitTreeSHA(ctx context.Context, repo, token, commitSHA string) (string, error) {
	var out struct {
		SHA  string `json:"sha"`
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	if err := g.gitDataRequest(ctx, repo, token, "GET", "/git/commits/"+commitSHA, nil, &out); err != nil {
		return "", err
	}
	if !shaPattern.MatchString(out.Tree.SHA) {
		return "", errors.New("invalid commit tree SHA from GitHub")
	}
	return out.Tree.SHA, nil
}

// createAdoptionCommit creates a single atomic commit with all adoption files on branchName
// starting from baseSHA. It requires the workflows-scoped token BEFORE writing anything so
// a missing workflows permission never produces a partial pull request.
func (g *GitHub) createAdoptionCommit(ctx context.Context, repo, baseSHA, branchName string, files map[string]string, message string) (commitSHA, treeSHA string, err error) {
	token, commitSHA, treeSHA, err := g.buildAdoptionCommit(ctx, repo, baseSHA, files, message)
	if err != nil {
		return "", "", err
	}
	err = g.gitDataRequest(ctx, repo, token, "POST", "/git/refs", map[string]string{
		"ref": "refs/heads/" + branchName,
		"sha": commitSHA,
	}, nil)
	if err != nil {
		return "", "", err
	}
	return commitSHA, treeSHA, nil
}

// updateAdoptionCommit builds a new commit from baseSHA and updates branchName only if the
// remote branch still points to expectedSHA (never overwriting external changes).
func (g *GitHub) updateAdoptionCommit(ctx context.Context, repo, baseSHA, branchName, expectedSHA string, files map[string]string, message string) (commitSHA, treeSHA string, err error) {
	if !shaPattern.MatchString(expectedSHA) {
		return "", "", errPrepareBranchExists
	}
	curSHA, exists, err := g.getBranchRefSHA(ctx, repo, branchName)
	if err != nil {
		return "", "", err
	}
	if !exists || curSHA != expectedSHA {
		return "", "", errPrepareBranchExists
	}
	token, commitSHA, treeSHA, err := g.buildAdoptionCommit(ctx, repo, baseSHA, files, message)
	if err != nil {
		return "", "", err
	}
	// Re-check immediately before PATCH since GitHub REST refs PATCH has no compare-and-swap parameter.
	curSHA, exists, err = g.getBranchRefSHA(ctx, repo, branchName)
	if err != nil {
		return "", "", err
	}
	if !exists || curSHA != expectedSHA {
		return "", "", errPrepareBranchExists
	}
	err = g.gitDataRequest(ctx, repo, token, "PATCH", "/git/refs/heads/"+encodeContentsPath(branchName), map[string]any{
		"sha":   commitSHA,
		"force": true,
	}, nil)
	if err != nil {
		return "", "", err
	}
	return commitSHA, treeSHA, nil
}

func (g *GitHub) buildAdoptionCommit(ctx context.Context, repo, baseSHA string, files map[string]string, message string) (token, commitSHA, treeSHA string, err error) {
	if !shaPattern.MatchString(baseSHA) {
		return "", "", "", errors.New("invalid base SHA")
	}
	if len(files) == 0 {
		return "", "", "", errors.New("no adoption files to commit")
	}
	// Request workflows write token FIRST so missing permission fails before creating any object.
	needsWorkflows := false
	for p := range files {
		if strings.HasPrefix(p, ".github/workflows/") {
			needsWorkflows = true
			break
		}
	}
	if needsWorkflows {
		token, err = g.workflowsToken(ctx, repo)
	} else {
		token, err = g.token(ctx, repo)
	}
	if err != nil {
		return "", "", "", err
	}

	baseTreeSHA, err := g.getCommitTreeSHA(ctx, repo, token, baseSHA)
	if err != nil {
		return "", "", "", err
	}

	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	type treeEntry struct {
		Path string `json:"path"`
		Mode string `json:"mode"`
		Type string `json:"type"`
		SHA  string `json:"sha"`
	}
	entries := make([]treeEntry, 0, len(paths))
	for _, p := range paths {
		var blob struct {
			SHA string `json:"sha"`
		}
		err := g.gitDataRequest(ctx, repo, token, "POST", "/git/blobs", map[string]string{
			"content":  files[p],
			"encoding": "utf-8",
		}, &blob)
		if err != nil {
			return "", "", "", err
		}
		if !shaPattern.MatchString(blob.SHA) {
			return "", "", "", errors.New("invalid blob SHA from GitHub")
		}
		entries = append(entries, treeEntry{
			Path: p,
			Mode: "100644",
			Type: "blob",
			SHA:  blob.SHA,
		})
	}

	var tree struct {
		SHA string `json:"sha"`
	}
	err = g.gitDataRequest(ctx, repo, token, "POST", "/git/trees", map[string]any{
		"base_tree": baseTreeSHA,
		"tree":      entries,
	}, &tree)
	if err != nil {
		return "", "", "", err
	}
	if !shaPattern.MatchString(tree.SHA) {
		return "", "", "", errors.New("invalid tree SHA from GitHub")
	}

	var commit struct {
		SHA string `json:"sha"`
	}
	err = g.gitDataRequest(ctx, repo, token, "POST", "/git/commits", map[string]any{
		"message": message,
		"tree":    tree.SHA,
		"parents": []string{baseSHA},
	}, &commit)
	if err != nil {
		return "", "", "", err
	}
	if !shaPattern.MatchString(commit.SHA) {
		return "", "", "", errors.New("invalid commit SHA from GitHub")
	}
	return token, commit.SHA, tree.SHA, nil
}

func (g *GitHub) listPreparePulls(ctx context.Context, repo, branchName string) ([]pull, error) {
	owner, _, _ := strings.Cut(repo, "/")
	return pages[pull](ctx, g, repo, "/pulls?state=all&head="+url.QueryEscape(owner+":"+branchName))
}

func (g *GitHub) createPreparePull(ctx context.Context, repo, title, head, base, body string) (*pull, error) {
	token, err := g.token(ctx, repo)
	if err != nil {
		return nil, err
	}
	var out pull
	err = g.gitDataRequest(ctx, repo, token, "POST", "/pulls", map[string]any{
		"title": title,
		"head":  head,
		"base":  base,
		"body":  body,
		"draft": false,
	}, &out)
	if err != nil {
		return nil, err
	}
	if out.Number <= 0 {
		return nil, errors.New("invalid pull request response from GitHub")
	}
	return &out, nil
}

func (g *GitHub) getPreparePull(ctx context.Context, repo string, number int) (*pull, error) {
	var out pull
	if err := g.call(ctx, repo, "GET", pullPath(number), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
