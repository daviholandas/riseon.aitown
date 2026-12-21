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
)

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
	BotToken string
	ChatID   string
	Source   string // "env" | "spoke-alertmanager"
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

// ResolveTelegramCreds checks env overrides first, then reuses the existing alerting bot/chat
// in secrets/spoke-alertmanager.sops.yaml (zero extra SOPS profiles required).
func ResolveTelegramCreds(ctx context.Context, repoDir string, run secrets.CommandRunner, getenv func(string) string) (TelegramCreds, error) {
	if getenv == nil {
		return TelegramCreds{}, errors.New("getenv cannot be nil")
	}
	envTok := strings.TrimSpace(getenv(EnvTelegramBotToken))
	envChat := strings.TrimSpace(getenv(EnvTelegramChatID))
	if envTok != "" && envChat != "" {
		return TelegramCreds{BotToken: envTok, ChatID: envChat, Source: "env"}, nil
	}
	if envTok != "" || envChat != "" {
		return TelegramCreds{}, fmt.Errorf("set both %s and %s or neither", EnvTelegramBotToken, EnvTelegramChatID)
	}

	sopsPath := filepath.Join(repoDir, "secrets", "spoke-alertmanager.sops.yaml")
	plain, err := secrets.Decrypt(ctx, run, sopsPath)
	if err != nil {
		return TelegramCreds{}, fmt.Errorf("decrypt spoke-alertmanager (or set %s/%s): %w", EnvTelegramBotToken, EnvTelegramChatID, err)
	}
	return ExtractAlertmanagerTelegram(plain)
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

// FormatTelegramHTML builds a redacted, HTML-escaped Telegram message.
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
// When EnvTelegramAllowedUsers is set, every entry must be a positive integer.
// Otherwise, a positive private DM chat_id authorizes that single operator; negative
// group/channel chat_ids fail closed until EnvTelegramAllowedUsers is explicitly set.
func ResolveAllowedUsers(creds TelegramCreds, getenv func(string) string) (map[int64]struct{}, error) {
	chatID, err := strconv.ParseInt(strings.TrimSpace(creds.ChatID), 10, 64)
	if err != nil || chatID == 0 {
		return nil, errors.New("telegram chat_id must be a non-zero integer")
	}
	if getenv != nil {
		if raw := strings.TrimSpace(getenv(EnvTelegramAllowedUsers)); raw != "" {
			allowed := make(map[int64]struct{})
			for _, part := range strings.Split(raw, ",") {
				item := strings.TrimSpace(part)
				if item == "" {
					continue
				}
				id, perr := strconv.ParseInt(item, 10, 64)
				if perr != nil || id <= 0 {
					return nil, fmt.Errorf("%s must contain only comma-separated positive Telegram user IDs", EnvTelegramAllowedUsers)
				}
				allowed[id] = struct{}{}
			}
			if len(allowed) == 0 {
				return nil, fmt.Errorf("%s must contain at least one positive Telegram user ID", EnvTelegramAllowedUsers)
			}
			return allowed, nil
		}
	}
	if chatID > 0 {
		return map[int64]struct{}{chatID: {}}, nil
	}
	return nil, fmt.Errorf("chat_id is a group/channel; set %s to comma-separated positive Telegram user IDs", EnvTelegramAllowedUsers)
}

// SendTelegramHTML delivers an already-formatted HTML message to Telegram without leaking the bot token in errors.
func SendTelegramHTML(ctx context.Context, client *http.Client, baseURL string, creds TelegramCreds, htmlText string) error {
	if strings.TrimSpace(creds.BotToken) == "" || strings.TrimSpace(creds.ChatID) == "" {
		return errors.New("telegram credentials are incomplete")
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = DefaultTelegramAPIBase
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	payload := map[string]any{
		"chat_id":                  creds.ChatID,
		"text":                     htmlText,
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode telegram payload: %w", err)
	}
	endpoint := base + "/bot" + creds.BotToken + "/sendMessage"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return errors.New("failed to build telegram request")
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("telegram send failed: %s", strings.ReplaceAll(err.Error(), creds.BotToken, "[REDACTED]"))
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("telegram returned HTTP %d: %s", resp.StatusCode, strings.ReplaceAll(strings.TrimSpace(string(respBody)), creds.BotToken, "[REDACTED]"))
	}
	return nil
}

// SendTelegram delivers a formatted notification to Telegram without leaking the bot token in errors.
func SendTelegram(ctx context.Context, client *http.Client, baseURL string, creds TelegramCreds, msg NotifyMessage) error {
	return SendTelegramHTML(ctx, client, baseURL, creds, FormatTelegramHTML(msg))
}
