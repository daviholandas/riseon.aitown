package housekeeper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/daviholandas/riseon.aitown/internal/secrets"
)

// DefaultOMPConfigRelPath is the versioned omp overlay reusing global workstation provider logins.
const DefaultOMPConfigRelPath = "factory/config/housekeeper-omp.yaml"

var botTokenFormatRE = regexp.MustCompile(`^\d{6,}:[A-Za-z0-9_-]{20,}$`)

// ValidateBotTokenFormat verifies that token matches Telegram's `<digits>:<secret>` shape
// and is not a template placeholder.
func ValidateBotTokenFormat(token string) error {
	tok := strings.TrimSpace(token)
	if tok == "" {
		return errors.New("bot token cannot be empty")
	}
	if strings.ContainsAny(tok, " \t\r\n\x00") || strings.Contains(tok, "replace-") {
		return errors.New("bot token contains whitespace or placeholder text")
	}
	if !botTokenFormatRE.MatchString(tok) {
		return errors.New("bot token must match <digits>:<secret> format from @BotFather")
	}
	return nil
}

// BotIdentity describes the validated Telegram bot returned by `getMe`.
type BotIdentity struct {
	ID        int64  `json:"id"`
	Username  string `json:"username"`
	FirstName string `json:"first_name"`
}

// DiscoveredChat carries the chat and operator user discovered from a live Telegram message.
type DiscoveredChat struct {
	ChatID   int64
	ChatType string // "private" | "group"
	UserID   int64
	Username string
}

// VerifyBotToken validates a BotFather token live against Telegram `getMe`.
func VerifyBotToken(ctx context.Context, client *http.Client, apiBase, token string) (BotIdentity, error) {
	tok := strings.TrimSpace(token)
	if err := ValidateBotTokenFormat(tok); err != nil {
		return BotIdentity{}, err
	}
	base := strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if base == "" {
		base = DefaultTelegramAPIBase
	}
	if client == nil {
		client = &http.Client{}
	}
	rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	endpoint := base + "/bot" + tok + "/getMe"
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return BotIdentity{}, errors.New("failed to build getMe request")
	}
	resp, err := client.Do(req)
	if err != nil {
		return BotIdentity{}, fmt.Errorf("telegram getMe failed: %s", strings.ReplaceAll(err.Error(), tok, "[REDACTED]"))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return BotIdentity{}, fmt.Errorf("telegram getMe returned HTTP %d: %s", resp.StatusCode, strings.ReplaceAll(strings.TrimSpace(string(body)), tok, "[REDACTED]"))
	}
	var parsed struct {
		OK     bool `json:"ok"`
		Result struct {
			ID        int64  `json:"id"`
			IsBot     bool   `json:"is_bot"`
			Username  string `json:"username"`
			FirstName string `json:"first_name"`
		} `json:"result"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return BotIdentity{}, fmt.Errorf("parse telegram getMe JSON: %w", err)
	}
	if !parsed.OK || !parsed.Result.IsBot {
		return BotIdentity{}, fmt.Errorf("telegram getMe did not confirm a valid bot: %s", strings.ReplaceAll(parsed.Description, tok, "[REDACTED]"))
	}
	return BotIdentity{
		ID:        parsed.Result.ID,
		Username:  parsed.Result.Username,
		FirstName: parsed.Result.FirstName,
	}, nil
}

// DiscoverOperatorChat polls `getUpdates` until a human sends a message to the bot or waitTimeout expires.
func DiscoverOperatorChat(ctx context.Context, client *http.Client, apiBase, token string, waitTimeout time.Duration) (DiscoveredChat, error) {
	tok := strings.TrimSpace(token)
	if err := ValidateBotTokenFormat(tok); err != nil {
		return DiscoveredChat{}, err
	}
	if waitTimeout <= 0 {
		waitTimeout = 60 * time.Second
	}
	base := strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if base == "" {
		base = DefaultTelegramAPIBase
	}
	if client == nil {
		client = &http.Client{}
	}
	deadline := time.Now().Add(waitTimeout)
	var offset int64

	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return DiscoveredChat{}, fmt.Errorf("no Telegram message received within %s (send /start to your bot and retry, or pass --chat-id)", waitTimeout.Round(time.Second))
		}
		pollSecs := int(remaining.Seconds())
		if pollSecs > 10 {
			pollSecs = 10
		}
		if pollSecs < 1 {
			pollSecs = 1
		}
		rctx, cancel := context.WithTimeout(ctx, time.Duration(pollSecs+10)*time.Second)
		payload := map[string]any{
			"offset":          offset,
			"timeout":         pollSecs,
			"allowed_updates": []string{"message"},
		}
		reqBody, _ := json.Marshal(payload)
		endpoint := base + "/bot" + tok + "/getUpdates"
		req, err := http.NewRequestWithContext(rctx, http.MethodPost, endpoint, bytes.NewReader(reqBody))
		if err != nil {
			cancel()
			return DiscoveredChat{}, errors.New("failed to build getUpdates request")
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			if ctx.Err() != nil {
				return DiscoveredChat{}, ctx.Err()
			}
			return DiscoveredChat{}, fmt.Errorf("telegram getUpdates failed: %s", strings.ReplaceAll(err.Error(), tok, "[REDACTED]"))
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		cancel()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return DiscoveredChat{}, fmt.Errorf("telegram getUpdates returned HTTP %d: %s", resp.StatusCode, strings.ReplaceAll(strings.TrimSpace(string(raw)), tok, "[REDACTED]"))
		}
		var parsed struct {
			OK     bool `json:"ok"`
			Result []struct {
				UpdateID int64 `json:"update_id"`
				Message  *struct {
					From *struct {
						ID       int64  `json:"id"`
						IsBot    bool   `json:"is_bot"`
						Username string `json:"username"`
					} `json:"from"`
					Chat struct {
						ID   int64  `json:"id"`
						Type string `json:"type"`
					} `json:"chat"`
				} `json:"message"`
			} `json:"result"`
			Description string `json:"description"`
		}
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return DiscoveredChat{}, fmt.Errorf("parse telegram getUpdates JSON: %w", err)
		}
		if !parsed.OK {
			return DiscoveredChat{}, fmt.Errorf("telegram getUpdates failed: %s", strings.ReplaceAll(parsed.Description, tok, "[REDACTED]"))
		}

		var found *DiscoveredChat
		for _, u := range parsed.Result {
			if u.UpdateID >= offset {
				offset = u.UpdateID + 1
			}
			m := u.Message
			if m == nil || m.From == nil || m.From.IsBot || m.Chat.ID == 0 || m.From.ID <= 0 {
				continue
			}
			ct := "private"
			if m.Chat.ID < 0 {
				ct = "group"
			}
			found = &DiscoveredChat{
				ChatID:   m.Chat.ID,
				ChatType: ct,
				UserID:   m.From.ID,
				Username: m.From.Username,
			}
		}
		if found != nil {
			return *found, nil
		}
	}
}

// CheckNotHermesBotToken refuses reusing the Hermes Factory bot token from
// secrets/hub-credential-gateway.sops.yaml (which would cause Telegram HTTP 409 conflicts).
func CheckNotHermesBotToken(ctx context.Context, repoDir string, run secrets.CommandRunner, token string) error {
	gwPath := filepath.Join(repoDir, "secrets", "hub-credential-gateway.sops.yaml")
	if _, err := os.Stat(gwPath); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("stat hub-credential-gateway: %w", err)
	}
	plain, err := secrets.Decrypt(ctx, run, gwPath)
	if err != nil {
		return fmt.Errorf("decrypt hub-credential-gateway to check bot token uniqueness: %w", err)
	}
	fields, err := extractSecretFields(plain)
	if err != nil {
		return fmt.Errorf("parse hub-credential-gateway: %w", err)
	}
	if hermesTok := strings.TrimSpace(fields["TELEGRAM_BOT_TOKEN"]); hermesTok != "" && hermesTok == strings.TrimSpace(token) {
		return errors.New("token matches the Hermes Factory bot (hub-credential-gateway); use a dedicated BotFather bot for Housekeeper to avoid Telegram 409 conflicts")
	}
	return nil
}

// HubSecretInput collects the validated fields encrypted into secrets/hub-housekeeper.sops.yaml.
type HubSecretInput struct {
	BotToken       string
	ChatID         string
	AllowedUsers   string
	RepoURL        string
	GHToken        string
	GitAuthorName  string
	GitAuthorEmail string
}

// ValidateRepoURL verifies that raw is a credential-free HTTPS Git repository URL.
func ValidateRepoURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return errors.New("repository URL cannot be empty")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || strings.ContainsAny(trimmed, " \t\r\n\x00") {
		return errors.New("repository URL must be a credential-free https:// URL")
	}
	return nil
}

// DefaultGitHubAPIBase is the GitHub REST API base URL used for PAT least-privilege checks.
const DefaultGitHubAPIBase = "https://api.github.com"

// ValidateHousekeeperGHToken checks format and, for GitHub HTTPS repos, queries GitHub to reject
// over-privileged PATs with repository admin permissions (fail-closed).
func ValidateHousekeeperGHToken(ctx context.Context, client *http.Client, apiBase, repoURL, token string) error {
	tok := strings.TrimSpace(token)
	if tok == "" {
		return nil
	}
	if strings.ContainsAny(tok, " \t\r\n\x00") || strings.Contains(tok, "replace-") {
		return errors.New("GitHub token contains whitespace or placeholder text")
	}
	u, err := url.Parse(strings.TrimSpace(repoURL))
	if err != nil || !strings.EqualFold(u.Host, "github.com") {
		return nil
	}
	trimmedPath := strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
	owner, repo, ok := strings.Cut(trimmedPath, "/")
	if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
		return fmt.Errorf("cannot parse GitHub owner/repo from %q", repoURL)
	}

	base := strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if base == "" {
		base = DefaultGitHubAPIBase
	}
	if client == nil {
		client = &http.Client{}
	}
	rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	endpoint := fmt.Sprintf("%s/repos/%s/%s", base, url.PathEscape(owner), url.PathEscape(repo))
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return errors.New("failed to build GitHub token verification request")
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("GitHub token check failed: %s", strings.ReplaceAll(err.Error(), tok, "[REDACTED]"))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 128*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("GitHub token verification returned HTTP %d: %s", resp.StatusCode, strings.ReplaceAll(strings.TrimSpace(string(body)), tok, "[REDACTED]"))
	}
	var parsed struct {
		Permissions struct {
			Admin bool `json:"admin"`
			Push  bool `json:"push"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return fmt.Errorf("parse GitHub repo permissions JSON: %w", err)
	}
	if parsed.Permissions.Admin {
		return errors.New("GitHub token has repository admin permission; use a fine-grained PAT with Contents + Pull requests read/write only (no Administration)")
	}
	return nil
}

// BuildHubSecretYAML validates credentials fail-closed and produces the plaintext Kubernetes-style
// Secret YAML in memory for encryption into secrets/hub-housekeeper.sops.yaml.
func BuildHubSecretYAML(in HubSecretInput) ([]byte, error) {
	tok := strings.TrimSpace(in.BotToken)
	if err := ValidateBotTokenFormat(tok); err != nil {
		return nil, err
	}
	cidRaw := strings.TrimSpace(in.ChatID)
	cid, err := strconv.ParseInt(cidRaw, 10, 64)
	if err != nil || cid == 0 {
		return nil, errors.New("chat_id must be a non-zero integer")
	}
	cidStr := strconv.FormatInt(cid, 10)
	allowedMap, err := ResolveAllowedUsers(TelegramCreds{
		ChatID:          cidStr,
		AllowedUsersRaw: strings.TrimSpace(in.AllowedUsers),
	}, nil)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(allowedMap))
	for id := range allowedMap {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	idStrs := make([]string, len(ids))
	for i, id := range ids {
		idStrs[i] = strconv.FormatInt(id, 10)
	}

	repoURL := strings.TrimSpace(in.RepoURL)
	if repoURL != "" {
		if err := ValidateRepoURL(repoURL); err != nil {
			return nil, err
		}
	}
	ghTok := strings.TrimSpace(in.GHToken)
	if ghTok != "" && (strings.ContainsAny(ghTok, " \t\r\n\x00") || strings.Contains(ghTok, "replace-")) {
		return nil, errors.New("GitHub token contains whitespace or placeholder text")
	}
	authorName := strings.TrimSpace(in.GitAuthorName)
	if authorName == "" {
		authorName = "AI Town Housekeeper"
	}
	authorEmail := strings.TrimSpace(in.GitAuthorEmail)
	if authorEmail == "" {
		authorEmail = "housekeeper@users.noreply.github.com"
	}

	stringData := map[string]string{
		"TELEGRAM_BOT_TOKEN":           tok,
		"TELEGRAM_CHAT_ID":             cidStr,
		"TELEGRAM_ALLOWED_USERS":       strings.Join(idStrs, ","),
		"HOUSEKEEPER_GIT_AUTHOR_NAME":  authorName,
		"HOUSEKEEPER_GIT_AUTHOR_EMAIL": authorEmail,
	}
	// Omit empty optional keys: sops does not wrap "" in ENC[AES256_GCM,...] and
	// EncryptYAMLProfile fails closed on unencrypted values under stringData.
	if repoURL != "" {
		stringData["HOUSEKEEPER_REPO_URL"] = repoURL
	}
	if ghTok != "" {
		stringData["HOUSEKEEPER_GH_TOKEN"] = ghTok
	}

	doc := map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata": map[string]any{
			"name": "hub-housekeeper",
		},
		"type":       "Opaque",
		"stringData": stringData,
	}
	return yaml.Marshal(doc)
}

// SaveHubSecret validates and encrypts secrets/hub-housekeeper.sops.yaml strictly in memory
// using SOPS+age (0600 permissions, never touches disk as plaintext).
func SaveHubSecret(ctx context.Context, repoDir string, run secrets.CommandRunner, ageRecipient string, in HubSecretInput) (string, error) {
	plain, err := BuildHubSecretYAML(in)
	if err != nil {
		return "", err
	}
	targetPath := filepath.Join(repoDir, HubSecretRelPath)
	prof := secrets.Profile{
		Name:     "hub-housekeeper",
		FilePath: targetPath,
	}
	if err := secrets.EncryptYAMLProfile(ctx, run, prof, ageRecipient, plain); err != nil {
		return "", err
	}
	return targetPath, nil
}

// RegisterBotCommands calls Telegram `setMyCommands` to register the Housekeeper slash menu.
func RegisterBotCommands(ctx context.Context, client *http.Client, apiBase, token string) error {
	tok := strings.TrimSpace(token)
	if err := ValidateBotTokenFormat(tok); err != nil {
		return err
	}
	base := strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if base == "" {
		base = DefaultTelegramAPIBase
	}
	if client == nil {
		client = &http.Client{}
	}
	rctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()

	body, err := json.Marshal(map[string]any{"commands": BotMenuCommands()})
	if err != nil {
		return fmt.Errorf("encode setMyCommands payload: %w", err)
	}
	endpoint := base + "/bot" + tok + "/setMyCommands"
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return errors.New("failed to build setMyCommands request")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("setMyCommands failed: %s", strings.ReplaceAll(err.Error(), tok, "[REDACTED]"))
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("telegram setMyCommands returned HTTP %d: %s", resp.StatusCode, strings.ReplaceAll(strings.TrimSpace(string(respBody)), tok, "[REDACTED]"))
	}
	return nil
}
