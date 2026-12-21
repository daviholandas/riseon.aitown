package housekeeper

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/daviholandas/riseon.aitown/internal/secrets"
)

const (
	// DefaultTelegramAPIBase is the Telegram Bot API base URL.
	DefaultTelegramAPIBase = "https://api.telegram.org"
	// EnvTelegramBotToken optionally overrides the alerting bot token from spoke-alertmanager.sops.yaml.
	EnvTelegramBotToken = "AITOWN_HOUSEKEEPER_TELEGRAM_BOT_TOKEN"
	// EnvTelegramChatID optionally overrides the alerting chat id from spoke-alertmanager.sops.yaml.
	EnvTelegramChatID = "AITOWN_HOUSEKEEPER_TELEGRAM_CHAT_ID"
	// EnvTelegramAllowedUsers optionally sets comma-separated positive Telegram user IDs authorized to control `housekeeper bot`.
	EnvTelegramAllowedUsers = "AITOWN_HOUSEKEEPER_TELEGRAM_ALLOWED_USERS"
	// BotSecretRelPath is the legacy optional workstation-only SOPS profile for the Housekeeper bot.
	BotSecretRelPath = "secrets/housekeeper-bot.sops.yaml"
	// HubSecretRelPath is the canonical Hub-hosted Housekeeper SOPS profile streamed to /opt/aitown/hub/housekeeper/.env.
	HubSecretRelPath = "secrets/hub-housekeeper.sops.yaml"
	// HubCredentialFileName is the systemd LoadCredential file name exposed under $CREDENTIALS_DIRECTORY.
	HubCredentialFileName = "housekeeper.env"
)

// HubRuntimeConfig carries the Hub-hosted Housekeeper settings loaded from systemd credentials
// or decrypted from secrets/hub-housekeeper.sops.yaml strictly in memory.
type HubRuntimeConfig struct {
	Creds          TelegramCreds
	RepoURL        string
	GHToken        string
	GitAuthorName  string
	GitAuthorEmail string
}

// String never reveals credentials or tokens.
func (HubRuntimeConfig) String() string { return "HubRuntimeConfig{redacted}" }

// EventType identifies the lifecycle notification sent to Telegram.
type EventType string

const (
	EventStart    EventType = "start"
	EventProblem  EventType = "problem"
	EventSolution EventType = "solution"
	EventPR       EventType = "pr"
)

// ParseEvent validates a notification event string.
func ParseEvent(raw string) (EventType, error) {
	switch ev := EventType(strings.ToLower(strings.TrimSpace(raw))); ev {
	case EventStart, EventProblem, EventSolution, EventPR:
		return ev, nil
	default:
		return "", fmt.Errorf("invalid event %q (allowed: start, problem, solution, pr)", raw)
	}
}

// TelegramCreds holds Telegram Bot credentials strictly in memory.
type TelegramCreds struct {
	BotToken        string
	ChatID          string
	AllowedUsersRaw string
	Source          string // "env" | "housekeeper-bot" | "spoke-alertmanager"
}

// String never reveals credentials.
func (TelegramCreds) String() string { return "TelegramCreds{redacted}" }

// NotifyMessage describes one operator notification.
type NotifyMessage struct {
	Event EventType `json:"event"`
	Title string    `json:"title"`
	Body  string    `json:"body,omitempty"`
	PRURL string    `json:"pr_url,omitempty"`
}

var (
	reAgeKey      = regexp.MustCompile(`AGE-SECRET-KEY-[0-9A-Z]+`)
	rePEMBlock    = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]+-----.*?-----END [A-Z0-9 ]+-----`)
	reTokenPrefix = regexp.MustCompile(`\b(?:ghp|ghs|gho|ghu|ghr)_[A-Za-z0-9_]{16,}\b|\bgithub_pat_[A-Za-z0-9_]{20,}\b|\bsk-[A-Za-z0-9_-]{16,}\b`)
	reBearer      = regexp.MustCompile(`(?i)\b(Bearer)\s+[A-Za-z0-9._~+/=-]{12,}`)
	reTelegramTok = regexp.MustCompile(`\b\d{6,}:[A-Za-z0-9_-]{20,}\b`)
)

// Redact strips known secret/token patterns before text leaves the workstation.
func Redact(text string) string {
	out := rePEMBlock.ReplaceAllString(text, "[REDACTED_PEM]")
	out = reAgeKey.ReplaceAllString(out, "[REDACTED_AGE_KEY]")
	out = reTelegramTok.ReplaceAllString(out, "[REDACTED_TELEGRAM_TOKEN]")
	out = reTokenPrefix.ReplaceAllString(out, "[REDACTED_TOKEN]")
	out = reBearer.ReplaceAllString(out, "$1 [REDACTED]")
	return out
}

// ParseDotenv parses a KEY=VALUE env file (matching secrets.formatDotenvValue) without shell evaluation.
func ParseDotenv(raw string) map[string]string {
	out := make(map[string]string)
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		k, v, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		if key == "" {
			continue
		}
		val := strings.TrimSpace(v)
		if len(val) >= 2 && val[0] == '\'' && val[len(val)-1] == '\'' {
			val = val[1 : len(val)-1]
		} else if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
			inner := val[1 : len(val)-1]
			var b strings.Builder
			for i := 0; i < len(inner); i++ {
				if inner[i] == '\\' && i+1 < len(inner) {
					i++
				}
				b.WriteByte(inner[i])
			}
			val = b.String()
		}
		out[key] = val
	}
	return out
}

// LoadHubCredentialFile parses the systemd LoadCredential env file (housekeeper.env) fail-closed.
func LoadHubCredentialFile(path string) (HubRuntimeConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return HubRuntimeConfig{}, fmt.Errorf("read hub credential file: %w", err)
	}
	fields := ParseDotenv(string(raw))
	tok := strings.TrimSpace(fields["TELEGRAM_BOT_TOKEN"])
	if err := ValidateBotTokenFormat(tok); err != nil {
		return HubRuntimeConfig{}, fmt.Errorf("housekeeper.env TELEGRAM_BOT_TOKEN invalid: %w", err)
	}
	chatRaw := strings.TrimSpace(fields["TELEGRAM_CHAT_ID"])
	chatID, err := strconv.ParseInt(chatRaw, 10, 64)
	if err != nil || chatID == 0 {
		return HubRuntimeConfig{}, errors.New("housekeeper.env TELEGRAM_CHAT_ID must be a non-zero integer")
	}
	return HubRuntimeConfig{
		Creds: TelegramCreds{
			BotToken:        tok,
			ChatID:          strconv.FormatInt(chatID, 10),
			AllowedUsersRaw: strings.TrimSpace(fields["TELEGRAM_ALLOWED_USERS"]),
			Source:          "hub-credential",
		},
		RepoURL:        strings.TrimSpace(fields["HOUSEKEEPER_REPO_URL"]),
		GHToken:        strings.TrimSpace(fields["HOUSEKEEPER_GH_TOKEN"]),
		GitAuthorName:  strings.TrimSpace(fields["HOUSEKEEPER_GIT_AUTHOR_NAME"]),
		GitAuthorEmail: strings.TrimSpace(fields["HOUSEKEEPER_GIT_AUTHOR_EMAIL"]),
	}, nil
}

// ResolveTelegramCreds checks systemd $CREDENTIALS_DIRECTORY/housekeeper.env first, then env overrides,
// then secrets/hub-housekeeper.sops.yaml, then legacy secrets/housekeeper-bot.sops.yaml (all fail-closed
// if present and invalid), and finally falls back to secrets/spoke-alertmanager.sops.yaml.
func ResolveTelegramCreds(ctx context.Context, repoDir string, run secrets.CommandRunner, getenv func(string) string) (TelegramCreds, error) {
	if getenv == nil {
		return TelegramCreds{}, errors.New("getenv cannot be nil")
	}
	if credDir := strings.TrimSpace(getenv("CREDENTIALS_DIRECTORY")); credDir != "" {
		credPath := filepath.Join(credDir, HubCredentialFileName)
		if _, err := os.Stat(credPath); err == nil {
			cfg, lerr := LoadHubCredentialFile(credPath)
			if lerr != nil {
				return TelegramCreds{}, lerr
			}
			return cfg.Creds, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return TelegramCreds{}, fmt.Errorf("stat hub credential file: %w", err)
		}
	}

	envTok := strings.TrimSpace(getenv(EnvTelegramBotToken))
	envChat := strings.TrimSpace(getenv(EnvTelegramChatID))
	if envTok != "" && envChat != "" {
		return TelegramCreds{BotToken: envTok, ChatID: envChat, Source: "env"}, nil
	}
	if envTok != "" || envChat != "" {
		return TelegramCreds{}, fmt.Errorf("set both %s and %s or neither", EnvTelegramBotToken, EnvTelegramChatID)
	}

	hubPath := filepath.Join(repoDir, HubSecretRelPath)
	if _, err := os.Stat(hubPath); err == nil {
		plain, derr := secrets.Decrypt(ctx, run, hubPath)
		if derr != nil {
			return TelegramCreds{}, fmt.Errorf("decrypt hub-housekeeper: %w", derr)
		}
		return ExtractHubHousekeeperTelegram(plain)
	} else if !errors.Is(err, os.ErrNotExist) {
		return TelegramCreds{}, fmt.Errorf("stat hub-housekeeper: %w", err)
	}

	botPath := filepath.Join(repoDir, BotSecretRelPath)
	if _, err := os.Stat(botPath); err == nil {
		plain, derr := secrets.Decrypt(ctx, run, botPath)
		if derr != nil {
			return TelegramCreds{}, fmt.Errorf("decrypt housekeeper-bot: %w", derr)
		}
		return ExtractHousekeeperBotTelegram(plain)
	} else if !errors.Is(err, os.ErrNotExist) {
		return TelegramCreds{}, fmt.Errorf("stat housekeeper-bot: %w", err)
	}

	sopsPath := filepath.Join(repoDir, "secrets", "spoke-alertmanager.sops.yaml")
	plain, err := secrets.Decrypt(ctx, run, sopsPath)
	if err != nil {
		return TelegramCreds{}, fmt.Errorf("decrypt spoke-alertmanager (or run `aitown housekeeper setup --apply`, or set %s/%s): %w", EnvTelegramBotToken, EnvTelegramChatID, err)
	}
	return ExtractAlertmanagerTelegram(plain)
}

// ExtractHubHousekeeperTelegram reads Telegram credentials from a decrypted hub-housekeeper Secret manifest.
func ExtractHubHousekeeperTelegram(plaintext string) (TelegramCreds, error) {
	creds, err := extractBotTelegramWithSource(plaintext, "hub-housekeeper")
	return creds, err
}

// ExtractHousekeeperBotTelegram reads TELEGRAM_BOT_TOKEN, TELEGRAM_CHAT_ID, and optional
// TELEGRAM_ALLOWED_USERS from a decrypted legacy housekeeper-bot Secret manifest.
func ExtractHousekeeperBotTelegram(plaintext string) (TelegramCreds, error) {
	return extractBotTelegramWithSource(plaintext, "housekeeper-bot")
}

func extractBotTelegramWithSource(plaintext, source string) (TelegramCreds, error) {
	data, err := extractSecretFields(plaintext)
	if err != nil {
		return TelegramCreds{}, fmt.Errorf("parse %s secret: %w", source, err)
	}
	tok := strings.TrimSpace(data["TELEGRAM_BOT_TOKEN"])
	if err := ValidateBotTokenFormat(tok); err != nil {
		return TelegramCreds{}, fmt.Errorf("%s TELEGRAM_BOT_TOKEN invalid: %w", source, err)
	}
	chatRaw := strings.TrimSpace(data["TELEGRAM_CHAT_ID"])
	chatID, err := strconv.ParseInt(chatRaw, 10, 64)
	if err != nil || chatID == 0 {
		return TelegramCreds{}, fmt.Errorf("%s TELEGRAM_CHAT_ID must be a non-zero integer", source)
	}
	return TelegramCreds{
		BotToken:        tok,
		ChatID:          strconv.FormatInt(chatID, 10),
		AllowedUsersRaw: strings.TrimSpace(data["TELEGRAM_ALLOWED_USERS"]),
		Source:          source,
	}, nil
}

func extractSecretFields(plaintext string) (map[string]string, error) {
	var secret struct {
		Data       map[string]string `yaml:"data"`
		StringData map[string]string `yaml:"stringData"`
	}
	if err := yaml.Unmarshal([]byte(plaintext), &secret); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(secret.Data)+len(secret.StringData))
	for k, v := range secret.Data {
		decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(v))
		if err != nil {
			return nil, fmt.Errorf("decode data[%s]: %w", k, err)
		}
		out[k] = string(decoded)
	}
	for k, v := range secret.StringData {
		out[k] = v
	}
	return out, nil
}

// ExtractAlertmanagerTelegram reads telegram_configs[0].{bot_token,chat_id} from a decrypted Alertmanager Secret manifest.
func ExtractAlertmanagerTelegram(plaintext string) (TelegramCreds, error) {
	var secret struct {
		Data       map[string]string `yaml:"data"`
		StringData map[string]string `yaml:"stringData"`
	}
	if err := yaml.Unmarshal([]byte(plaintext), &secret); err != nil {
		return TelegramCreds{}, fmt.Errorf("parse spoke-alertmanager secret: %w", err)
	}
	rawAM := secret.StringData["alertmanager.yaml"]
	if strings.TrimSpace(rawAM) == "" {
		if encoded := strings.TrimSpace(secret.Data["alertmanager.yaml"]); encoded != "" {
			decoded, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				return TelegramCreds{}, fmt.Errorf("decode spoke-alertmanager data[alertmanager.yaml]: %w", err)
			}
			rawAM = string(decoded)
		}
	}
	if strings.TrimSpace(rawAM) == "" {
		return TelegramCreds{}, errors.New("spoke-alertmanager missing alertmanager.yaml key")
	}
	var doc struct {
		Receivers []struct {
			TelegramConfigs []struct {
				BotToken string `yaml:"bot_token"`
				ChatID   any    `yaml:"chat_id"`
			} `yaml:"telegram_configs"`
		} `yaml:"receivers"`
	}
	if err := yaml.Unmarshal([]byte(rawAM), &doc); err != nil {
		return TelegramCreds{}, fmt.Errorf("parse alertmanager.yaml: %w", err)
	}
	for _, r := range doc.Receivers {
		for _, tc := range r.TelegramConfigs {
			tok := strings.TrimSpace(tc.BotToken)
			chat := formatChatID(tc.ChatID)
			if tok == "" || chat == "" {
				continue
			}
			if strings.Contains(tok, "replace-") {
				return TelegramCreds{}, errors.New("spoke-alertmanager contains placeholder Telegram bot token")
			}
			return TelegramCreds{BotToken: tok, ChatID: chat, Source: "spoke-alertmanager"}, nil
		}
	}
	return TelegramCreds{}, errors.New("no telegram_configs entry with bot_token and chat_id found in spoke-alertmanager")
}

func formatChatID(v any) string {
	switch c := v.(type) {
	case int:
		return strconv.Itoa(c)
	case int64:
		return strconv.FormatInt(c, 10)
	case uint64:
		return strconv.FormatUint(c, 10)
	case float64:
		return strconv.FormatInt(int64(c), 10)
	case string:
		return strings.TrimSpace(c)
	default:
		return ""
	}
}

func validPRURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		return false
	}
	return true
}

// InlineButton represents one Telegram inline keyboard button (callback or URL).
type InlineButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data,omitempty"`
	URL          string `json:"url,omitempty"`
}

// InlineKeyboard is a rows-of-buttons markup attached to Telegram messages.
type InlineKeyboard [][]InlineButton

const tgSeparator = "━━━━━━━━━━━━━━━━━━━━━━"

// FormatTelegramHTML builds a redacted, HTML-escaped Telegram card matching the Factory bot template.
func FormatTelegramHTML(msg NotifyMessage) string {
	var header string
	switch msg.Event {
	case EventStart:
		header = "🔧 <b>Housekeeper iniciado</b>"
	case EventProblem:
		header = "⚠️ <b>Housekeeper — Problema</b>"
	case EventSolution:
		header = "✅ <b>Housekeeper — Solução</b>"
	case EventPR:
		header = "🔀 <b>Housekeeper — PR aberto</b>"
	default:
		header = "ℹ️ <b>Housekeeper</b>"
	}

	var b strings.Builder
	b.WriteString(header)
	if title := strings.TrimSpace(Redact(msg.Title)); title != "" {
		b.WriteString(" · ")
		b.WriteString(html.EscapeString(clip(title, 180)))
	}
	b.WriteByte('\n')
	b.WriteString(tgSeparator)
	if body := strings.TrimSpace(Redact(msg.Body)); body != "" {
		b.WriteString("\n\n")
		b.WriteString(html.EscapeString(clip(body, 2800)))
	}
	if pr := strings.TrimSpace(msg.PRURL); pr != "" && validPRURL(pr) {
		b.WriteString("\n\n🔗 <a href=\"")
		b.WriteString(html.EscapeString(pr))
		b.WriteString("\">Abrir Pull Request</a>\n<i>O Housekeeper não aprova nem faz merge; aguardando sua revisão.</i>")
	}
	return b.String()
}

func clip(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

// ResolveAllowedUsers determines the fail-closed set of positive Telegram user IDs
// permitted to send commands to `aitown housekeeper bot`.
// Priority: EnvTelegramAllowedUsers > creds.AllowedUsersRaw (from secrets/housekeeper-bot.sops.yaml)
// > positive private DM chat_id. Negative group/channel chat_ids fail closed without an explicit list.
func ResolveAllowedUsers(creds TelegramCreds, getenv func(string) string) (map[int64]struct{}, error) {
	chatID, err := strconv.ParseInt(strings.TrimSpace(creds.ChatID), 10, 64)
	if err != nil || chatID == 0 {
		return nil, errors.New("telegram chat_id must be a non-zero integer")
	}
	parseList := func(raw, source string) (map[int64]struct{}, error) {
		allowed := make(map[int64]struct{})
		for _, part := range strings.Split(raw, ",") {
			item := strings.TrimSpace(part)
			if item == "" {
				continue
			}
			id, perr := strconv.ParseInt(item, 10, 64)
			if perr != nil || id <= 0 {
				return nil, fmt.Errorf("%s must contain only comma-separated positive Telegram user IDs", source)
			}
			allowed[id] = struct{}{}
		}
		if len(allowed) == 0 {
			return nil, fmt.Errorf("%s must contain at least one positive Telegram user ID", source)
		}
		return allowed, nil
	}
	if getenv != nil {
		if raw := strings.TrimSpace(getenv(EnvTelegramAllowedUsers)); raw != "" {
			return parseList(raw, EnvTelegramAllowedUsers)
		}
	}
	if raw := strings.TrimSpace(creds.AllowedUsersRaw); raw != "" {
		return parseList(raw, "TELEGRAM_ALLOWED_USERS")
	}
	if chatID > 0 {
		return map[int64]struct{}{chatID: {}}, nil
	}
	return nil, fmt.Errorf("chat_id is a group/channel; set %s to comma-separated positive Telegram user IDs", EnvTelegramAllowedUsers)
}

func telegramPost(ctx context.Context, client *http.Client, baseURL string, creds TelegramCreds, method string, payload map[string]any) ([]byte, int, error) {
	if strings.TrimSpace(creds.BotToken) == "" || strings.TrimSpace(creds.ChatID) == "" {
		return nil, 0, errors.New("telegram credentials are incomplete")
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = DefaultTelegramAPIBase
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, 0, fmt.Errorf("encode telegram payload: %w", err)
	}
	endpoint := base + "/bot" + creds.BotToken + "/" + method
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, 0, errors.New("failed to build telegram request")
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("telegram %s failed: %s", method, strings.ReplaceAll(err.Error(), creds.BotToken, "[REDACTED]"))
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return respBody, resp.StatusCode, nil
}

// SendTelegramHTMLWithKeyboard delivers an HTML message with optional inline keyboard buttons.
func SendTelegramHTMLWithKeyboard(ctx context.Context, client *http.Client, baseURL string, creds TelegramCreds, htmlText string, keyboard InlineKeyboard) error {
	payload := map[string]any{
		"chat_id":                  creds.ChatID,
		"text":                     htmlText,
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
	}
	if len(keyboard) > 0 {
		payload["reply_markup"] = map[string]any{"inline_keyboard": keyboard}
	}
	respBody, status, err := telegramPost(ctx, client, baseURL, creds, "sendMessage", payload)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("telegram returned HTTP %d: %s", status, strings.ReplaceAll(strings.TrimSpace(string(respBody)), creds.BotToken, "[REDACTED]"))
	}
	return nil
}

// EditTelegramHTMLWithKeyboard updates an existing Telegram message in place (treating "message is not modified" as success).
func EditTelegramHTMLWithKeyboard(ctx context.Context, client *http.Client, baseURL string, creds TelegramCreds, messageID int64, htmlText string, keyboard InlineKeyboard) error {
	payload := map[string]any{
		"chat_id":                  creds.ChatID,
		"message_id":               messageID,
		"text":                     htmlText,
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
	}
	if len(keyboard) > 0 {
		payload["reply_markup"] = map[string]any{"inline_keyboard": keyboard}
	}
	respBody, status, err := telegramPost(ctx, client, baseURL, creds, "editMessageText", payload)
	if err != nil {
		return err
	}
	if status >= 200 && status < 300 {
		return nil
	}
	if status == http.StatusBadRequest && strings.Contains(strings.ToLower(string(respBody)), "message is not modified") {
		return nil
	}
	return fmt.Errorf("telegram editMessageText returned HTTP %d: %s", status, strings.ReplaceAll(strings.TrimSpace(string(respBody)), creds.BotToken, "[REDACTED]"))
}

// AnswerCallbackQuery clears Telegram's loading spinner for an inline keyboard button tap.
func AnswerCallbackQuery(ctx context.Context, client *http.Client, baseURL string, creds TelegramCreds, callbackID, toast string) error {
	payload := map[string]any{
		"callback_query_id": callbackID,
	}
	if t := strings.TrimSpace(Redact(toast)); t != "" {
		payload["text"] = clip(t, 180)
	}
	respBody, status, err := telegramPost(ctx, client, baseURL, creds, "answerCallbackQuery", payload)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("telegram answerCallbackQuery returned HTTP %d: %s", status, strings.ReplaceAll(strings.TrimSpace(string(respBody)), creds.BotToken, "[REDACTED]"))
	}
	return nil
}

// SendTelegramHTML delivers an already-formatted HTML message to Telegram without leaking the bot token in errors.
func SendTelegramHTML(ctx context.Context, client *http.Client, baseURL string, creds TelegramCreds, htmlText string) error {
	return SendTelegramHTMLWithKeyboard(ctx, client, baseURL, creds, htmlText, nil)
}

// SendTelegram delivers a formatted notification to Telegram (attaching a PR button when PRURL is valid).
func SendTelegram(ctx context.Context, client *http.Client, baseURL string, creds TelegramCreds, msg NotifyMessage) error {
	var kb InlineKeyboard
	if pr := strings.TrimSpace(msg.PRURL); pr != "" && validPRURL(pr) {
		kb = InlineKeyboard{{{Text: "🔀 Abrir Pull Request", URL: pr}}}
	}
	return SendTelegramHTMLWithKeyboard(ctx, client, baseURL, creds, FormatTelegramHTML(msg), kb)
}
