package secrets

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

const (
	importOrg      = "riseon"
	importBot      = "factory-import-bot"
	importBotEmail = "factory-import-bot@bots.internal"
	importOrgKey   = "AITOWN_FORGEJO_IMPORT_ORG"
	importTokenKey = "AITOWN_FORGEJO_IMPORT_TOKEN"
)

func forgejoImportKey(profile, key string) bool {
	return profile == "hub-hermes-env" && (key == importOrgKey || key == importTokenKey)
}

type importTeam struct {
	ID         int64    `json:"id,omitempty"`
	Name       string   `json:"name"`
	Permission string   `json:"permission"`
	AllRepos   bool     `json:"includes_all_repositories"`
	CanCreate  bool     `json:"can_create_org_repo"`
	Units      []string `json:"units"`
}

// importTokenStale reports whether a stored importer token can no longer serve the gateway's import endpoints.
// Besides the repository write scope of the migration endpoint, the snapshot import resolves its own login for the
// Git push (`GET /api/v1/user`, `read:user`) and creates the destination repository in the import organization
// (`POST /api/v1/orgs/{org}/repos`, `write:organization`). The POST probes send an incomplete body: Forgejo checks
// the token scopes first and then rejects the request, so nothing is ever created. A 401/403 means the token is
// revoked or lacks a scope; any other unexpected status is an error instead of a silent pass.
func importTokenStale(ctx context.Context, client *http.Client, baseURL, token string) (bool, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return true, nil
	}
	for _, probe := range []struct {
		method, path string
		accepted     []int
	}{
		{http.MethodPost, "/api/v1/repos/migrate", []int{http.StatusBadRequest, http.StatusUnprocessableEntity}},
		{http.MethodGet, "/api/v1/user", []int{http.StatusOK}},
		{http.MethodPost, "/api/v1/orgs/" + importOrg + "/repos", []int{http.StatusBadRequest, http.StatusUnprocessableEntity}},
	} {
		var body io.Reader
		if probe.method == http.MethodPost {
			body = strings.NewReader("{}")
		}
		req, err := http.NewRequestWithContext(ctx, probe.method, baseURL+probe.path, body)
		if err != nil {
			return false, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "token "+token)
		resp, err := client.Do(req)
		if err != nil {
			return false, fmt.Errorf("verify Forgejo import token: %w", err)
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		switch {
		case slices.Contains(probe.accepted, resp.StatusCode):
		case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
			// A restored profile can carry a revoked or under-scoped token.
			return true, nil
		default:
			return false, fmt.Errorf("verify Forgejo import token: HTTP %d", resp.StatusCode)
		}
	}
	return false, nil
}

func reconcileForgejoImport(ctx context.Context, client *http.Client, baseURL, adminUser, adminPass, currentToken string) (string, error) {
	call := func(method, path string, payload, output any, accepted ...int) (int, error) {
		status, err := forgeDoJSON(ctx, client, method, baseURL+"/api/v1"+path, adminUser, adminPass, payload, output)
		if err != nil {
			return status, fmt.Errorf("Forgejo import setup %s %s: %w", method, path, err)
		}
		if !slices.Contains(accepted, status) {
			return status, fmt.Errorf("Forgejo import setup %s %s: HTTP %d", method, path, status)
		}
		return status, nil
	}
	var bot struct {
		Email string `json:"email"`
		Admin bool   `json:"is_admin"`
	}
	status, err := call(http.MethodGet, "/users/"+importBot, nil, &bot, http.StatusOK, http.StatusNotFound)
	if err != nil {
		return "", err
	}
	var org struct {
		Visibility string `json:"visibility"`
	}
	orgPath := "/orgs/" + importOrg
	orgStatus, err := call(http.MethodGet, orgPath, nil, &org, http.StatusOK, http.StatusNotFound)
	if err != nil {
		return "", err
	}
	var password string
	if status == http.StatusNotFound {
		if orgStatus == http.StatusOK {
			return "", fmt.Errorf("Forgejo organization %s already exists without the dedicated import bot", importOrg)
		}
		password, err = randomSecretHex(24)
		if err != nil {
			return "", err
		}
		_, err = call(http.MethodPost, "/admin/users", map[string]any{
			"username": importBot, "email": importBotEmail, "password": password, "must_change_password": false,
			"visibility": "private",
		}, nil, http.StatusCreated)
		if err != nil {
			return "", err
		}
	} else if bot.Admin || bot.Email != importBotEmail {
		return "", fmt.Errorf("existing Forgejo account %s does not match the dedicated non-admin importer", importBot)
	}
	if orgStatus == http.StatusNotFound {
		_, err = call(http.MethodPost, "/admin/users/"+importBot+"/orgs", map[string]string{
			"username": importOrg, "visibility": "private", "description": "Private repository imports for the AI Town Factory.",
		}, &org, http.StatusCreated)
		if err != nil {
			return "", err
		}
	}
	if org.Visibility != "private" {
		return "", fmt.Errorf("Forgejo organization %s must be private", importOrg)
	}
	var memberships []struct{ Username string }
	if _, err := call(http.MethodGet, "/users/"+importBot+"/orgs?limit=50", nil, &memberships, http.StatusOK); err != nil {
		return "", err
	}
	if len(memberships) != 1 || !strings.EqualFold(memberships[0].Username, importOrg) {
		return "", fmt.Errorf("Forgejo import bot must belong only to %s", importOrg)
	}
	var teams []importTeam
	if _, err := call(http.MethodGet, orgPath+"/teams?limit=50", nil, &teams, http.StatusOK); err != nil {
		return "", err
	}
	if len(teams) >= 50 {
		return "", fmt.Errorf("too many teams to reconcile the dedicated %s import organization", importOrg)
	}
	byName := make(map[string]importTeam, len(teams))
	members := func(team importTeam) ([]string, error) {
		var users []struct{ Login string }
		_, err := call(http.MethodGet, fmt.Sprintf("/teams/%d/members?limit=50", team.ID), nil, &users, http.StatusOK)
		logins := make([]string, 0, len(users))
		for _, user := range users {
			logins = append(logins, user.Login)
		}
		return logins, err
	}
	for _, team := range teams {
		byName[team.Name] = team
		if team.Permission == "admin" || team.Permission == "owner" || team.Name == "Owners" {
			logins, err := members(team)
			if err != nil {
				return "", err
			}
			if team.Name == "Owners" && !slices.Contains(logins, importBot) {
				return "", fmt.Errorf("the dedicated import bot must be an owner of %s", importOrg)
			}
			for _, user := range logins {
				if user == "lead-bot" || user == "reviewer-bot" || user == "engineer-bot" || user == "renovate-bot" {
					return "", fmt.Errorf("Forgejo worker identity %s has administrative access to %s", user, importOrg)
				}
			}
		}
	}
	if byName["Owners"].ID == 0 {
		return "", fmt.Errorf("Forgejo organization %s has no Owners team", importOrg)
	}
	units := []string{"repo.code", "repo.issues", "repo.pulls"}
	for _, want := range []struct {
		name, permission string
		users            []string
	}{
		{"factory-readers", "read", []string{"lead-bot", "reviewer-bot"}},
		{"factory-engineers", "write", []string{"engineer-bot"}},
		{"factory-renovate", "write", []string{"renovate-bot"}},
	} {
		team, exists := byName[want.name]
		if !exists {
			payload := importTeam{Name: want.name, Permission: want.permission, AllRepos: true, Units: units}
			if _, err := call(http.MethodPost, orgPath+"/teams", payload, &team, http.StatusCreated); err != nil {
				return "", err
			}
		}
		slices.Sort(team.Units)
		if team.ID == 0 || team.Permission != want.permission || !team.AllRepos || team.CanCreate || !slices.Equal(team.Units, units) {
			return "", fmt.Errorf("Forgejo team %s has unexpected permissions", want.name)
		}
		have, err := members(team)
		if err != nil {
			return "", err
		}
		for _, user := range have {
			if !slices.Contains(want.users, user) {
				return "", fmt.Errorf("Forgejo team %s has unexpected members", want.name)
			}
		}
		for _, user := range want.users {
			if !slices.Contains(have, user) {
				path := fmt.Sprintf("/teams/%d/members/%s", team.ID, user)
				if _, err := call(http.MethodPut, path, nil, nil, http.StatusNoContent); err != nil {
					return "", err
				}
			}
		}
	}

	if stale, err := importTokenStale(ctx, client, baseURL, currentToken); err != nil {
		return "", err
	} else if !stale {
		return currentToken, nil
	}
	if password == "" {
		password, err = randomSecretHex(24)
		if err != nil {
			return "", err
		}
		if _, err := call(http.MethodPatch, "/admin/users/"+importBot, map[string]any{
			"password": password, "must_change_password": false,
		}, nil, http.StatusOK); err != nil {
			return "", err
		}
	}
	var token struct{ SHA1 string }
	// The snapshot import needs every scope the gateway exercises on this route: repository write (destination
	// inspection, Git push and read-back), read:user (its own login for Git HTTP basic auth) and
	// write:organization (creating the destination repository inside the private import organization).
	status, err = forgeDoJSON(ctx, client, http.MethodPost, baseURL+"/api/v1/users/"+importBot+"/tokens",
		importBot, password, map[string]any{
			"name":   fmt.Sprintf("aitown-factory-import-%d", time.Now().UnixNano()),
			"scopes": []string{"write:repository", "read:user", "write:organization"},
		}, &token)
	if err != nil || status != http.StatusCreated || token.SHA1 == "" {
		return "", fmt.Errorf("mint Forgejo import token: HTTP %d", status)
	}
	return token.SHA1, nil
}
