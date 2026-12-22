package secrets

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

	"gopkg.in/yaml.v3"
)

type forgeBotSpec struct {
	Username string
	Email    string
	TokenKey string
	Profile  string
	Scopes   []string
}

var forgeBotSpecs = []forgeBotSpec{
	{
		Username: "lead-bot",
		Email:    "lead-bot@bots.internal",
		TokenKey: "AITOWN_FORGEJO_LEAD_TOKEN",
		Profile:  "hub-hermes-env",
		Scopes:   []string{"read:repository", "read:issue", "write:issue", "read:user", "read:organization"},
	},
	{
		Username: "engineer-bot",
		Email:    "engineer-bot@bots.internal",
		TokenKey: "AITOWN_FORGEJO_ENGINEER_TOKEN",
		Profile:  "hub-hermes-env",
		Scopes:   []string{"read:repository", "write:repository", "write:issue", "read:user", "read:organization"},
	},
	{
		Username: "reviewer-bot",
		Email:    "reviewer-bot@bots.internal",
		TokenKey: "AITOWN_FORGEJO_REVIEWER_TOKEN",
		Profile:  "hub-hermes-env",
		Scopes:   []string{"read:repository", "write:issue", "read:user", "read:organization"},
	},
	{
		Username: "renovate-bot",
		Email:    "renovate-bot@bots.internal",
		TokenKey: "RENOVATE_TOKEN",
		Profile:  "spoke-renovate",
		Scopes:   []string{"read:user", "read:organization", "read:repository", "write:repository", "write:issue"},
	},
}

// BootstrapForgejoOptions configures automated provisioning of Forgejo bot identities, OAuth credentials,
// and wave-2 SOPS+age secret profiles.
type BootstrapForgejoOptions struct {
	Repo                string
	AgeRecipient        string
	ForgeURL            string
	WoodpeckerURL       string
	RenovateGitHubToken string
	WaitTimeout         time.Duration
	PollInterval        time.Duration
	HTTPClient          *http.Client
	RunSops             CommandRunner
	Prompt              PromptIO
}

// BootstrapForgejoReport records provisioned non-secret entities without returning tokens or passwords.
type BootstrapForgejoReport struct {
	Status             string   `json:"status"`
	CreatedProfiles    []string `json:"created_profiles,omitempty"`
	BotsProvisioned    []string `json:"bots_provisioned,omitempty"`
	OAuthConfigured    bool     `json:"oauth_configured,omitempty"`
	ImportOrganization string   `json:"import_organization,omitempty"`
	DryRunCount        int      `json:"dry_run_count,omitempty"`
}

func validForgeAPIBaseURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
	if err != nil || u.Hostname() == "" || u.User != nil {
		return "", errors.New("invalid Forgejo URL")
	}
	if u.Scheme == "https" {
		return u.String(), nil
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme == "http" && (host == "127.0.0.1" || host == "localhost" || host == "::1") {
		return u.String(), nil
	}
	return "", errors.New("Forgejo API URL must use https:// (http:// allowed on loopback tunnel only)")
}

func waitForForgejoReady(ctx context.Context, client *http.Client, baseURL, user, pass string, timeout, interval time.Duration) error {
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	if interval <= 0 {
		interval = 5 * time.Second
	}
	deadline := time.Now().Add(timeout)
	versionURL := baseURL + "/api/v1/version"
	var lastStatus int
	var lastErr error
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, versionURL, nil)
		if err != nil {
			return err
		}
		if user != "" || pass != "" {
			req.SetBasicAuth(user, pass)
		}
		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			lastStatus = resp.StatusCode
			lastErr = nil
		} else {
			lastStatus = 0
			lastErr = err
		}
		if time.Now().After(deadline) {
			if lastStatus > 0 {
				return fmt.Errorf("Forgejo API did not become ready within %s (last HTTP status %d)", timeout, lastStatus)
			}
			if lastErr != nil {
				return fmt.Errorf("Forgejo API did not become ready within %s (%v)", timeout, lastErr)
			}
			return fmt.Errorf("Forgejo API did not become ready within %s", timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

func forgeDoJSON(ctx context.Context, client *http.Client, method, endpoint, user, pass string, reqBody, respOut any) (int, error) {
	var bodyReader io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return 0, err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
	if err != nil {
		return 0, err
	}
	if user != "" || pass != "" {
		req.SetBasicAuth(user, pass)
	}
	req.Header.Set("Accept", "application/json")
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, err
	}
	if respOut != nil && len(bytes.TrimSpace(raw)) > 0 && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if err := json.Unmarshal(raw, respOut); err != nil {
			return resp.StatusCode, fmt.Errorf("decode Forgejo response from %s: %w", method, err)
		}
	}
	return resp.StatusCode, nil
}

func readForgejoAdminCreds(ctx context.Context, run CommandRunner, repo string) (string, string, error) {
	prof, err := FindProfile(repo, "spoke-forgejo")
	if err != nil {
		return "", "", err
	}
	plain, err := Decrypt(ctx, run, prof.FilePath)
	if err != nil {
		return "", "", err
	}
	var doc struct {
		StringData map[string]string `yaml:"stringData"`
	}
	if err := yaml.Unmarshal([]byte(plain), &doc); err != nil {
		return "", "", errors.New("parse decrypted spoke-forgejo profile")
	}
	user := strings.TrimSpace(doc.StringData["username"])
	pass := doc.StringData["password"]
	if user == "" || pass == "" {
		return "", "", errors.New("spoke-forgejo profile missing username or password")
	}
	return user, pass, nil
}

func readProfileStringData(ctx context.Context, run CommandRunner, repo, name string) (map[string]string, error) {
	prof, err := FindProfile(repo, name)
	if err != nil {
		return nil, err
	}
	plain, err := Decrypt(ctx, run, prof.FilePath)
	if err != nil {
		return nil, err
	}
	var doc struct {
		StringData map[string]string `yaml:"stringData"`
	}
	if yaml.Unmarshal([]byte(plain), &doc) != nil {
		return nil, fmt.Errorf("parse decrypted %s profile", name)
	}
	if doc.StringData == nil {
		doc.StringData = map[string]string{}
	}
	return doc.StringData, nil
}

// forgeTokenStale reports whether an existing bot token is empty, revoked (401) or missing
// required scopes (403). A 404 on the organization probe only means the organization has not
// been reconciled yet; any other unexpected status is an error rather than a silent pass.
func forgeTokenStale(ctx context.Context, client *http.Client, baseURL, token string) (bool, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return true, nil
	}
	orgRepos := "/api/v1/orgs/" + importOrg + "/repos?limit=1"
	for _, path := range []string{"/api/v1/user", orgRepos} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+path, nil)
		if err != nil {
			return false, err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Authorization", "token "+token)
		resp, err := client.Do(req)
		if err != nil {
			return false, err
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusOK:
		case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
			return true, nil
		case resp.StatusCode == http.StatusNotFound && path == orgRepos:
		default:
			return false, fmt.Errorf("GET %s returned HTTP %d", path, resp.StatusCode)
		}
	}
	return false, nil
}

// provisionForgeBot creates the bot (or rotates the password of an existing one) and mints a scoped token.
func provisionForgeBot(ctx context.Context, client *http.Client, baseURL, adminUser, adminPass, tokenLabel string, bot forgeBotSpec) (string, error) {
	botPass, err := randomSecretHex(24)
	if err != nil {
		return "", err
	}
	status, err := forgeDoJSON(ctx, client, http.MethodPost, baseURL+"/api/v1/admin/users", adminUser, adminPass, map[string]any{
		"username":             bot.Username,
		"email":                bot.Email,
		"password":             botPass,
		"must_change_password": false,
		"visibility":           "private",
	}, nil)
	if err != nil {
		return "", fmt.Errorf("create Forgejo bot %s: %w", bot.Username, err)
	}
	if status == http.StatusUnprocessableEntity {
		// User already exists; rotate its password in memory to mint a fresh scoped token idempotently.
		pStatus, pErr := forgeDoJSON(ctx, client, http.MethodPatch, baseURL+"/api/v1/admin/users/"+url.PathEscape(bot.Username), adminUser, adminPass, map[string]any{
			"password":             botPass,
			"must_change_password": false,
		}, nil)
		if pErr != nil || pStatus < 200 || pStatus >= 300 {
			return "", fmt.Errorf("update existing Forgejo bot %s (status=%d)", bot.Username, pStatus)
		}
	} else if status < 200 || status >= 300 {
		return "", fmt.Errorf("create Forgejo bot %s failed (status=%d)", bot.Username, status)
	}

	var tokResp struct {
		SHA1 string `json:"sha1"`
	}
	tStatus, err := forgeDoJSON(ctx, client, http.MethodPost, baseURL+"/api/v1/users/"+url.PathEscape(bot.Username)+"/tokens", bot.Username, botPass, map[string]any{
		"name":   tokenLabel,
		"scopes": bot.Scopes,
	}, &tokResp)
	if err != nil || tStatus < 200 || tStatus >= 300 || strings.TrimSpace(tokResp.SHA1) == "" {
		return "", fmt.Errorf("mint Forgejo token for %s failed (status=%d)", bot.Username, tStatus)
	}
	return tokResp.SHA1, nil
}

// BootstrapForgejo creates the role identities, import organization, and Woodpecker OAuth app
// against the live Forgejo API, then encrypts the wave-2 profiles on the workstation.
func BootstrapForgejo(ctx context.Context, opts BootstrapForgejoOptions) (BootstrapForgejoReport, error) {
	baseURL, err := validForgeAPIBaseURL(opts.ForgeURL)
	if err != nil {
		return BootstrapForgejoReport{}, err
	}
	woodpeckerURL := strings.TrimRight(strings.TrimSpace(opts.WoodpeckerURL), "/")
	if woodpeckerURL == "" {
		return BootstrapForgejoReport{}, errors.New("Woodpecker URL is required")
	}
	if !strings.HasPrefix(opts.AgeRecipient, "age1") {
		return BootstrapForgejoReport{}, errors.New("valid age public recipient is required")
	}

	items, err := MissingProfiles(PrepareOptions{Repo: opts.Repo, Bootstrap: false})
	if err != nil {
		return BootstrapForgejoReport{}, err
	}
	missing := map[string]bool{}
	for _, it := range items {
		if it.Profile == "hub-hermes-env" || it.Profile == "spoke-woodpecker" || it.Profile == "spoke-renovate" {
			missing[it.Profile] = true
		}
	}
	if len(items) > len(missing) {
		return BootstrapForgejoReport{}, errors.New("wave-1 profiles are incomplete; run aitown configure secrets init --bootstrap first")
	}
	if missing["spoke-renovate"] && strings.TrimSpace(opts.RenovateGitHubToken) == "" && (opts.Prompt == nil || !opts.Prompt.IsTTY()) {
		return BootstrapForgejoReport{}, errors.New("configure secrets bootstrap-forgejo requires an interactive TTY to collect RENOVATE_GITHUB_COM_TOKEN")
	}

	adminUser, adminPass, err := readForgejoAdminCreds(ctx, opts.RunSops, opts.Repo)
	if err != nil {
		return BootstrapForgejoReport{}, err
	}
	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 20 * time.Second}
	}
	directClient := *httpClient
	directClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	httpClient = &directClient

	if err := waitForForgejoReady(ctx, httpClient, baseURL, adminUser, adminPass, opts.WaitTimeout, opts.PollInterval); err != nil {
		return BootstrapForgejoReport{}, err
	}

	values := ProfileValues{}
	hubProfile, _ := FindProfile(opts.Repo, "hub-hermes-env")
	// existing holds the decrypted stringData of bot-token profiles already on disk.
	existing := map[string]map[string]string{}
	for _, name := range []string{"hub-hermes-env", "spoke-renovate"} {
		if missing[name] {
			values[name] = map[string]string{}
			continue
		}
		data, err := readProfileStringData(ctx, opts.RunSops, opts.Repo, name)
		if err != nil {
			return BootstrapForgejoReport{}, err
		}
		existing[name] = data
	}
	if !missing["hub-hermes-env"] {
		switch existing["hub-hermes-env"][importOrgKey] {
		case "", importOrg, "factory-imports":
		default:
			return BootstrapForgejoReport{}, fmt.Errorf("hub-hermes-env points to a different import organization; migrate it to %s before rerunning bootstrap-forgejo", importOrg)
		}
	}
	if missing["spoke-woodpecker"] {
		values["spoke-woodpecker"] = map[string]string{}
	}

	var botsDone []string
	rotated := map[string]bool{}
	tokenLabel := fmt.Sprintf("aitown-bootstrap-%d", time.Now().Unix())
	for _, bot := range forgeBotSpecs {
		if !missing[bot.Profile] {
			stale, err := forgeTokenStale(ctx, httpClient, baseURL, existing[bot.Profile][bot.TokenKey])
			if err != nil {
				return BootstrapForgejoReport{}, fmt.Errorf("verify existing Forgejo token for %s: %w", bot.Username, err)
			}
			if !stale {
				continue
			}
		}
		token, err := provisionForgeBot(ctx, httpClient, baseURL, adminUser, adminPass, tokenLabel, bot)
		if err != nil {
			return BootstrapForgejoReport{}, err
		}
		if missing[bot.Profile] {
			values[bot.Profile][bot.TokenKey] = token
		} else {
			existing[bot.Profile][bot.TokenKey] = token
			rotated[bot.Profile] = true
		}
		botsDone = append(botsDone, bot.Username)
	}
	// Persist rotated tokens before any later step can fail.
	profileUpdated := false
	for _, name := range []string{"hub-hermes-env", "spoke-renovate"} {
		if !rotated[name] {
			continue
		}
		prof, err := FindProfile(opts.Repo, name)
		if err != nil {
			return BootstrapForgejoReport{}, err
		}
		if err := updateEncryptedStringData(ctx, opts.RunSops, prof.FilePath, existing[name]); err != nil {
			return BootstrapForgejoReport{}, err
		}
		profileUpdated = true
	}

	importToken, err := reconcileForgejoImport(ctx, httpClient, baseURL, adminUser, adminPass, existing["hub-hermes-env"][importTokenKey])
	if err != nil {
		return BootstrapForgejoReport{}, err
	}
	if missing["hub-hermes-env"] {
		values["hub-hermes-env"][importOrgKey] = importOrg
		values["hub-hermes-env"][importTokenKey] = importToken
		botsDone = append(botsDone, importBot)
	} else if hub := existing["hub-hermes-env"]; hub[importOrgKey] != importOrg || hub[importTokenKey] != importToken {
		hub[importOrgKey] = importOrg
		hub[importTokenKey] = importToken
		if err := updateEncryptedStringData(ctx, opts.RunSops, hubProfile.FilePath, hub); err != nil {
			return BootstrapForgejoReport{}, err
		}
		profileUpdated = true
	}
	if len(missing) == 0 {
		status := "already_configured"
		if profileUpdated {
			status = "encrypted"
		}
		return BootstrapForgejoReport{Status: status, BotsProvisioned: botsDone, ImportOrganization: importOrg}, nil
	}

	oauthDone := false
	if missing["spoke-woodpecker"] {
		var existing []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		}
		lStatus, lErr := forgeDoJSON(ctx, httpClient, http.MethodGet, baseURL+"/api/v1/user/applications/oauth2", adminUser, adminPass, nil, &existing)
		if lErr == nil && lStatus == http.StatusOK {
			for _, app := range existing {
				if app.Name == "woodpecker" && app.ID > 0 {
					_, _ = forgeDoJSON(ctx, httpClient, http.MethodDelete, fmt.Sprintf("%s/api/v1/user/applications/oauth2/%d", baseURL, app.ID), adminUser, adminPass, nil, nil)
				}
			}
		}
		var appResp struct {
			ClientID     string `json:"client_id"`
			ClientSecret string `json:"client_secret"`
		}
		oStatus, err := forgeDoJSON(ctx, httpClient, http.MethodPost, baseURL+"/api/v1/user/applications/oauth2", adminUser, adminPass, map[string]any{
			"name":                "woodpecker",
			"redirect_uris":       []string{woodpeckerURL + "/authorize"},
			"confidential_client": true,
		}, &appResp)
		if err != nil || oStatus < 200 || oStatus >= 300 || appResp.ClientID == "" || appResp.ClientSecret == "" {
			return BootstrapForgejoReport{}, fmt.Errorf("create Forgejo Woodpecker OAuth2 application failed (status=%d)", oStatus)
		}
		values["spoke-woodpecker"]["WOODPECKER_FORGEJO_CLIENT"] = appResp.ClientID
		values["spoke-woodpecker"]["WOODPECKER_FORGEJO_SECRET"] = appResp.ClientSecret
		oauthDone = true
	}

	if missing["spoke-renovate"] {
		ghTok := strings.TrimSpace(opts.RenovateGitHubToken)
		for ghTok == "" {
			v, rErr := opts.Prompt.ReadSecret("GitHub read-only PAT for Renovate release notes (RENOVATE_GITHUB_COM_TOKEN)")
			if rErr != nil {
				return BootstrapForgejoReport{}, rErr
			}
			ghTok = strings.TrimSpace(v)
		}
		values["spoke-renovate"]["RENOVATE_GITHUB_COM_TOKEN"] = ghTok
	}

	created, err := PrepareProfiles(ctx, opts.RunSops, PrepareOptions{
		Repo:        opts.Repo,
		Bootstrap:   false,
		Cloudflared: false,
	}, opts.AgeRecipient, values)
	if err != nil {
		return BootstrapForgejoReport{}, err
	}

	dryRes, err := Apply(ctx, opts.RunSops, nil, "all", opts.Repo, true)
	if err != nil {
		return BootstrapForgejoReport{}, fmt.Errorf("dry-run verification after Forgejo bootstrap failed: %w", err)
	}
	return BootstrapForgejoReport{
		Status:             "encrypted",
		CreatedProfiles:    created,
		BotsProvisioned:    botsDone,
		OAuthConfigured:    oauthDone,
		ImportOrganization: importOrg,
		DryRunCount:        len(dryRes),
	}, nil
}
