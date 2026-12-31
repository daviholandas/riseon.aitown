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
	"strconv"
	"strings"
	"time"
)

const (
	maxInstallPages    = 10
	maxInstalls        = 16
	maxRepoListPages   = 20
	maxReposPerInstall = 2000
	maxBranchRulePages = 10
)

var (
	errNotRegularFile = errors.New("repository path is not a regular file")
	errFileTooLarge   = errors.New("repository file exceeds maximum allowed size")
	errFileEncoding   = errors.New("repository file encoding is unsupported")
	errTooManyRepos   = errors.New("installation repository list exceeded bound")
)

type repoRenamedError struct {
	From string
	To   string
}

func (e repoRenamedError) Error() string {
	if e.To != "" {
		return "repository renamed from " + e.From + " to " + e.To
	}
	return "repository was renamed or moved: " + e.From
}

type ghInstallation struct {
	ID      int64 `json:"id"`
	Account struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"account"`
	HTMLURL             string            `json:"html_url"`
	AppSlug             string            `json:"app_slug"`
	RepositorySelection string            `json:"repository_selection"`
	Permissions         map[string]string `json:"permissions"`
}

type ghRepo struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	FullName string `json:"full_name"`
	Owner    struct {
		Login string `json:"login"`
	} `json:"owner"`
	Private       bool       `json:"private"`
	Archived      bool       `json:"archived"`
	Disabled      bool       `json:"disabled"`
	DefaultBranch string     `json:"default_branch"`
	HTMLURL       string     `json:"html_url"`
	Description   string     `json:"description"`
	PushedAt      *time.Time `json:"pushed_at"`
}

type ghLabel struct {
	Name        string `json:"name"`
	Color       string `json:"color"`
	Description string `json:"description"`
}

type ghBranchRule struct {
	Type       string          `json:"type"`
	Parameters json.RawMessage `json:"parameters"`
}

func safeGitHubSettingsURL(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "github.com") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	if !strings.HasPrefix(u.Path, "/settings/installations/") && !strings.HasPrefix(u.Path, "/organizations/") && !strings.HasPrefix(u.Path, "/apps/") {
		return ""
	}
	return u.String()
}

func safeGitHubRepoURL(raw, repo string) string {
	if raw != "" {
		u, err := url.Parse(raw)
		if err == nil && u.Scheme == "https" && strings.EqualFold(u.Host, "github.com") && u.User == nil && u.RawQuery == "" && u.Fragment == "" &&
			strings.EqualFold(strings.TrimPrefix(u.Path, "/"), repo) {
			return u.String()
		}
	}
	if validRepo(repo) {
		return "https://github.com/" + repo
	}
	return ""
}

func (g *GitHub) appJWT() (string, error) {
	if g.testToken != "" {
		return g.testToken, nil
	}
	if g.key == nil || g.appID == "" {
		return "", errors.New("GitHub App credentials unavailable")
	}
	now := time.Now()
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
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

func (g *GitHub) installToken(ctx context.Context, installationID string) (string, error) {
	if n, err := strconv.ParseUint(installationID, 10, 64); err != nil || n == 0 {
		return "", errors.New("invalid GitHub installation ID")
	}
	if g.testToken != "" {
		return g.testToken, nil
	}
	g.mu.Lock()
	now := time.Now()
	if tok := g.installTokens[installationID]; now.Add(5 * time.Minute).Before(tok.Expires) {
		g.mu.Unlock()
		return tok.Value, nil
	}
	g.mu.Unlock()

	jwt, err := g.appJWT()
	if err != nil {
		return "", err
	}
	var token installationToken
	err = g.request(ctx, "POST", "/app/installations/"+installationID+"/access_tokens", jwt,
		map[string]any{}, &token)
	if err != nil {
		return "", err
	}
	if token.Value == "" || strings.ContainsAny(token.Value, "\r\n") || !token.Expires.After(now.Add(5*time.Minute)) || token.Expires.After(now.Add(70*time.Minute)) {
		return "", errors.New("invalid GitHub installation token")
	}
	g.mu.Lock()
	if g.installTokens == nil {
		g.installTokens = map[string]installationToken{}
	}
	if len(g.installTokens) >= maxInstalls {
		clear(g.installTokens)
	}
	g.installTokens[installationID] = token
	g.mu.Unlock()
	return token.Value, nil
}

func (g *GitHub) setRepoInstallation(repo, installationID string) {
	if !validRepo(repo) {
		return
	}
	if installationID == "" || installationID == g.installation {
		return
	}
	if n, err := strconv.ParseUint(installationID, 10, 64); err != nil || n == 0 {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.repoInstallations == nil {
		g.repoInstallations = map[string]string{}
	}
	if len(g.repoInstallations) >= maxReposPerInstall && g.repoInstallations[repo] == "" {
		return
	}
	if g.repoInstallations[repo] != installationID {
		g.repoInstallations[repo] = installationID
		delete(g.tokens, repo)
	}
}

func (g *GitHub) clearRepoInstallationToken(installationID string) {
	g.mu.Lock()
	delete(g.installTokens, installationID)
	g.mu.Unlock()
}

func (g *GitHub) listAppInstallations(ctx context.Context, owner string) ([]ghInstallation, error) {
	jwt, err := g.appJWT()
	if err != nil {
		return nil, err
	}
	var all []ghInstallation
	endpoint := "/app/installations?per_page=100"
	visited := map[string]bool{}
	for page := 1; page <= maxInstallPages; page++ {
		if visited[endpoint] {
			return nil, errors.New("GitHub pagination did not finish")
		}
		visited[endpoint] = true
		var batch []ghInstallation
		header, err := g.requestHeader(ctx, "GET", endpoint, jwt, nil, &batch)
		if err != nil {
			// Fallback to the single configured installation if /app/installations is unavailable.
			if page == 1 && g.installation != "" && (err == statusError(http.StatusForbidden) || err == statusError(http.StatusNotFound)) {
				var single ghInstallation
				if singleErr := g.request(ctx, "GET", "/app/installations/"+g.installation, jwt, nil, &single); singleErr == nil {
					if owner == "" || strings.EqualFold(single.Account.Login, owner) {
						return []ghInstallation{single}, nil
					}
					return []ghInstallation{}, nil
				}
			}
			return nil, err
		}
		for _, inst := range batch {
			if owner == "" || strings.EqualFold(inst.Account.Login, owner) {
				all = append(all, inst)
				if len(all) >= maxInstalls {
					return all, nil
				}
			}
		}
		next, err := g.nextPage(strings.Join(header.Values("Link"), ","), endpoint)
		if err != nil {
			return nil, err
		}
		if next == "" {
			return all, nil
		}
		endpoint = next
	}
	return all, nil
}

func (g *GitHub) listInstallationRepos(ctx context.Context, installationID, owner string) ([]ghRepo, error) {
	token, err := g.installToken(ctx, installationID)
	if err != nil {
		return nil, err
	}
	result := []ghRepo{}
	endpoint := "/installation/repositories?per_page=100"
	visited := map[string]bool{}
	for page := 1; ; page++ {
		if visited[endpoint] || page > maxRepoListPages {
			return nil, errTooManyRepos
		}
		visited[endpoint] = true
		var out struct {
			TotalCount   int      `json:"total_count"`
			Repositories []ghRepo `json:"repositories"`
		}
		header, err := g.requestHeader(ctx, "GET", endpoint, token, nil, &out)
		if err == statusError(http.StatusUnauthorized) {
			g.clearRepoInstallationToken(installationID)
		}
		if err != nil {
			return nil, err
		}
		for _, r := range out.Repositories {
			if owner != "" && !strings.EqualFold(r.Owner.Login, owner) {
				continue
			}
			r.FullName = strings.ToLower(r.FullName)
			if !validRepo(r.FullName) {
				continue
			}
			result = append(result, r)
			if len(result) > maxReposPerInstall {
				return nil, errTooManyRepos
			}
		}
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

func (g *GitHub) getRepoMetadata(ctx context.Context, repo string) (ghRepo, error) {
	var meta ghRepo
	header, err := g.callHeader(ctx, repo, "GET", "/repos/"+repo, nil, &meta)
	if err != nil {
		if err == statusError(http.StatusMovedPermanently) {
			newName := ""
			if header != nil {
				loc := header.Get("Location")
				if strings.Contains(loc, "/repos/") {
					if u, parseErr := url.Parse(loc); parseErr == nil {
						newName = strings.ToLower(strings.TrimPrefix(u.Path, "/repos/"))
					}
				}
			}
			return ghRepo{}, repoRenamedError{From: repo, To: newName}
		}
		return ghRepo{}, err
	}
	canonical := strings.ToLower(meta.FullName)
	if canonical != "" && canonical != strings.ToLower(repo) {
		return meta, repoRenamedError{From: repo, To: canonical}
	}
	meta.FullName = canonical
	return meta, nil
}

func encodeContentsPath(p string) string {
	parts := strings.Split(p, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

func (g *GitHub) getRepoFile(ctx context.Context, repo, branch, filePath string, maxBytes int64) ([]byte, int64, error) {
	endpoint := "/repos/" + repo + "/contents/" + encodeContentsPath(filePath)
	if branch != "" {
		endpoint += "?ref=" + url.QueryEscape(branch)
	}
	var raw json.RawMessage
	if _, err := g.callHeader(ctx, repo, "GET", endpoint, nil, &raw); err != nil {
		return nil, 0, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		// Directories return a JSON array.
		return nil, 0, errNotRegularFile
	}
	var entry struct {
		Type     string `json:"type"`
		Size     int64  `json:"size"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
	}
	if err := json.Unmarshal(trimmed, &entry); err != nil {
		return nil, 0, errors.New("invalid GitHub contents response")
	}
	if entry.Type != "file" {
		return nil, entry.Size, errNotRegularFile
	}
	if entry.Size > maxBytes {
		return nil, entry.Size, errFileTooLarge
	}
	if entry.Size == 0 && strings.TrimSpace(entry.Content) == "" {
		return []byte{}, 0, nil
	}
	if entry.Encoding != "base64" {
		return nil, entry.Size, errFileEncoding
	}
	cleaned := strings.NewReplacer("\n", "", "\r", "").Replace(entry.Content)
	// Bound encoded size before allocating decoded buffer.
	maxEncoded := int((maxBytes*4)/3) + 16
	if len(cleaned) > maxEncoded {
		return nil, entry.Size, errFileTooLarge
	}
	decoded, err := base64.StdEncoding.DecodeString(cleaned)
	if err != nil {
		return nil, entry.Size, errFileEncoding
	}
	if int64(len(decoded)) > maxBytes {
		return nil, int64(len(decoded)), errFileTooLarge
	}
	return decoded, int64(len(decoded)), nil
}

func (g *GitHub) repoDirExists(ctx context.Context, repo, branch, dirPath string) (bool, error) {
	endpoint := "/repos/" + repo + "/contents/" + encodeContentsPath(dirPath)
	if branch != "" {
		endpoint += "?ref=" + url.QueryEscape(branch)
	}
	var raw json.RawMessage
	if _, err := g.callHeader(ctx, repo, "GET", endpoint, nil, &raw); err != nil {
		if err == statusError(http.StatusNotFound) {
			return false, nil
		}
		return false, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		return true, nil
	}
	return false, errNotRegularFile
}

func (g *GitHub) listRepoLabels(ctx context.Context, repo string) ([]ghLabel, error) {
	return pagesUpTo[ghLabel](ctx, g, repo, "/labels", 20)
}

func (g *GitHub) createRepoLabel(ctx context.Context, repo string, spec boardLabelSpec) (bool, error) {
	token, err := g.token(ctx, repo)
	if err != nil {
		return false, err
	}
	payload, err := json.Marshal(map[string]string{
		"name":        spec.Name,
		"color":       spec.Color,
		"description": spec.Description,
	})
	if err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", g.base+"/repos/"+repo+"/labels", bytes.NewReader(payload))
	if err != nil {
		return false, errors.New("invalid GitHub request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Content-Type", "application/json")
	resp, err := g.client.Do(req)
	if err != nil {
		return false, errors.New("GitHub request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		g.mu.Lock()
		delete(g.tokens, repo)
		g.mu.Unlock()
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return true, nil
	}
	if resp.StatusCode == http.StatusUnprocessableEntity {
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		if readErr == nil && isLabelAlreadyExists(body) {
			return false, nil
		}
	}
	return false, statusError(resp.StatusCode)
}

func isLabelAlreadyExists(body []byte) bool {
	var payload struct {
		Errors []struct {
			Code  string `json:"code"`
			Field string `json:"field"`
		} `json:"errors"`
	}
	if json.Unmarshal(body, &payload) != nil || len(payload.Errors) == 0 {
		return false
	}
	for _, e := range payload.Errors {
		if e.Code == "already_exists" {
			return true
		}
	}
	return false
}

func (g *GitHub) getBranchRules(ctx context.Context, repo, branch string) ([]ghBranchRule, error) {
	result := []ghBranchRule{}
	endpoint := "/repos/" + repo + "/rules/branches/" + url.PathEscape(branch) + "?per_page=100"
	visited := map[string]bool{}
	for page := 1; page <= maxBranchRulePages; page++ {
		if visited[endpoint] {
			return nil, errors.New("GitHub pagination did not finish")
		}
		visited[endpoint] = true
		var batch []ghBranchRule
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
	return nil, errors.New("GitHub branch rules pagination limit")
}
