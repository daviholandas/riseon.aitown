package housekeeper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/daviholandas/riseon.aitown/internal/readiness"
)

const (
	defaultPollTimeout = 30 * time.Second
	minPollTimeout     = 1 * time.Second
	maxPollTimeout     = 50 * time.Second
	defaultWorkTimeout = 30 * time.Minute
	sendTimeout        = 15 * time.Second
	statusTimeout      = 45 * time.Second
	defectsTimeout     = 30 * time.Second
	maxStaleAge        = 2 * time.Minute
	maxDefectList      = 20
	maxTelegramHTML    = 3900
)

// WorkRequest describes a Housekeeper `/work` execution requested via CLI or Telegram.
type WorkRequest struct {
	DefectID string
	Problem  string
	Model    string
}

// WorkOutcome carries the title and trailing output captured from an `omp` run.
type WorkOutcome struct {
	Title         string
	OutputSummary string
}

// StatusSnapshot bundles Hub/Spoke readiness probes and Hub container states.
type StatusSnapshot struct {
	Report        readiness.Report
	Containers    []ContainerStatus
	ContainersErr string
}

// BotMenuCommand matches a Telegram BotCommand registered via `setMyCommands`.
type BotMenuCommand struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}

// BotMenuCommands returns the Telegram slash-command menu mirroring the CLI 1:1.
func BotMenuCommands() []BotMenuCommand {
	return []BotMenuCommand{
		{Command: "status", Description: "Saúde do Hub e Spoke (hub|spoke|all)"},
		{Command: "defects", Description: "Listar defeitos da fábrica e containers parados"},
		{Command: "work", Description: "Diagnosticar defeito ou incidente (PR-only)"},
		{Command: "cancel", Description: "Cancelar execução /work em andamento"},
		{Command: "notify", Description: "Enviar notificação redigida ao Telegram"},
		{Command: "help", Description: "Mostrar comandos e exemplos de uso"},
	}
}

// BotHandlers connects Telegram commands to Hub/Spoke inspection and `omp` execution.
type BotHandlers struct {
	Status    func(ctx context.Context, target string) (StatusSnapshot, error)
	Defects   func(ctx context.Context, includeAll bool) ([]Defect, []ContainerStatus, error)
	StartWork func(ctx context.Context, req WorkRequest) (WorkOutcome, error)
}

// BotConfig configures the workstation-side Telegram long-polling bot.
type BotConfig struct {
	Creds        TelegramCreds
	AllowedUsers map[int64]struct{}
	APIBase      string
	HTTPClient   *http.Client
	PollTimeout  time.Duration
	WorkTimeout  time.Duration
	DefaultModel string
	Handlers     BotHandlers
	Logf         func(format string, args ...any)
	Now          func() time.Time
}

type activeJob struct {
	label     string
	startedAt time.Time
	cancel    context.CancelFunc
}

// Bot polls Telegram `getUpdates` directly from the workstation (zero Hub containers).
type Bot struct {
	cfg     BotConfig
	apiBase string
	client  *http.Client
	logf    func(format string, args ...any)
	now     func() time.Time

	mu     sync.Mutex
	active *activeJob
	wg     sync.WaitGroup
}

// NewBot validates config fail-closed and constructs a ready Bot instance.
func NewBot(cfg BotConfig) (*Bot, error) {
	if strings.TrimSpace(cfg.Creds.BotToken) == "" || strings.TrimSpace(cfg.Creds.ChatID) == "" {
		return nil, errors.New("telegram credentials are incomplete")
	}
	if len(cfg.AllowedUsers) == 0 {
		return nil, errors.New("at least one allowed Telegram operator user ID is required")
	}
	if cfg.Handlers.Status == nil || cfg.Handlers.Defects == nil || cfg.Handlers.StartWork == nil {
		return nil, errors.New("bot handlers (Status, Defects, StartWork) are required")
	}
	base := strings.TrimRight(strings.TrimSpace(cfg.APIBase), "/")
	if base == "" {
		base = DefaultTelegramAPIBase
	}
	client := cfg.HTTPClient
	if client == nil {
		// No global Timeout: long-polling requests use per-request context deadlines.
		client = &http.Client{}
	}
	poll := cfg.PollTimeout
	if poll <= 0 {
		poll = defaultPollTimeout
	}
	if poll < minPollTimeout {
		poll = minPollTimeout
	}
	if poll > maxPollTimeout {
		poll = maxPollTimeout
	}
	cfg.PollTimeout = poll
	if cfg.WorkTimeout <= 0 {
		cfg.WorkTimeout = defaultWorkTimeout
	}
	logf := cfg.Logf
	if logf == nil {
		logf = log.Printf
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	allowed := make(map[int64]struct{}, len(cfg.AllowedUsers))
	for id := range cfg.AllowedUsers {
		if id > 0 {
			allowed[id] = struct{}{}
		}
	}
	if len(allowed) == 0 {
		return nil, errors.New("allowed Telegram operator user IDs must be positive")
	}
	cfg.AllowedUsers = allowed
	return &Bot{
		cfg:     cfg,
		apiBase: base,
		client:  client,
		logf:    logf,
		now:     now,
	}, nil
}

type tgUpdate struct {
	UpdateID int64      `json:"update_id"`
	Message  *tgMessage `json:"message"`
}

type tgMessage struct {
	MessageID int64   `json:"message_id"`
	From      *tgUser `json:"from"`
	Chat      tgChat  `json:"chat"`
	Date      int64   `json:"date"`
	Text      string  `json:"text"`
}

type tgUser struct {
	ID    int64 `json:"id"`
	IsBot bool  `json:"is_bot"`
}

type tgChat struct {
	ID int64 `json:"id"`
}

type tgUpdatesResponse struct {
	OK          bool       `json:"ok"`
	Result      []tgUpdate `json:"result"`
	Description string     `json:"description"`
	ErrorCode   int        `json:"error_code"`
}

type telegramAPIError struct {
	StatusCode int
	Message    string
}

func (e *telegramAPIError) Error() string {
	return fmt.Sprintf("telegram API HTTP %d: %s", e.StatusCode, e.Message)
}

// ParseBotCommand extracts a lowercase slash command (stripping optional @BotName) and raw args.
func ParseBotCommand(text string) (cmd, args string, ok bool) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/") || len(trimmed) < 2 {
		return "", "", false
	}
	head, rest := splitFirstToken(trimmed)
	name := strings.TrimPrefix(head, "/")
	if base, _, found := strings.Cut(name, "@"); found {
		name = base
	}
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return "", "", false
	}
	for _, r := range name {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_') {
			return "", "", false
		}
	}
	return name, strings.TrimSpace(rest), true
}

func splitFirstToken(s string) (first, rest string) {
	idx := strings.IndexFunc(s, unicode.IsSpace)
	if idx < 0 {
		return s, ""
	}
	return s[:idx], strings.TrimSpace(s[idx:])
}

// tokenizeArgs splits a command argument string while honoring single and double quotes.
func tokenizeArgs(raw string) ([]string, error) {
	var tokens []string
	var cur strings.Builder
	inToken := false
	quote := rune(0)
	escaped := false

	for _, r := range raw {
		if escaped {
			cur.WriteRune(r)
			escaped = false
			inToken = true
			continue
		}
		if quote == '"' && r == '\\' {
			escaped = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
			inToken = true
			continue
		}
		if r == '\'' || r == '"' {
			quote = r
			inToken = true
			continue
		}
		if unicode.IsSpace(r) {
			if inToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				inToken = false
			}
			continue
		}
		cur.WriteRune(r)
		inToken = true
	}
	if escaped {
		return nil, errors.New("trailing backslash in arguments")
	}
	if quote != 0 {
		return nil, errors.New("unclosed quote in arguments")
	}
	if inToken {
		tokens = append(tokens, cur.String())
	}
	return tokens, nil
}

// ParseWorkArgs parses `/work` arguments mirroring `aitown housekeeper work`.
func ParseWorkArgs(raw string) (WorkRequest, error) {
	tokens, err := tokenizeArgs(strings.TrimSpace(raw))
	if err != nil {
		return WorkRequest{}, err
	}
	var (
		req         WorkRequest
		hasProblem  bool
		problemList []string
		positional  []string
	)
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		switch {
		case tok == "--auto":
			// Bot `/work` always executes in safe --auto mode; accept the flag for CLI parity.
			continue
		case tok == "--model":
			if i+1 >= len(tokens) {
				return WorkRequest{}, errors.New("--model requires a value")
			}
			i++
			val := strings.TrimSpace(tokens[i])
			if val == "" || strings.ContainsFunc(val, unicode.IsSpace) {
				return WorkRequest{}, errors.New("--model must be a non-empty value without whitespace")
			}
			req.Model = val
		case strings.HasPrefix(tok, "--model="):
			val := strings.TrimSpace(strings.TrimPrefix(tok, "--model="))
			if val == "" || strings.ContainsFunc(val, unicode.IsSpace) {
				return WorkRequest{}, errors.New("--model must be a non-empty value without whitespace")
			}
			req.Model = val
		case tok == "--problem":
			if hasProblem {
				return WorkRequest{}, errors.New("--problem specified more than once")
			}
			hasProblem = true
			for i+1 < len(tokens) {
				next := tokens[i+1]
				if next == "--auto" || next == "--model" || strings.HasPrefix(next, "--model=") || strings.HasPrefix(next, "--") {
					break
				}
				i++
				problemList = append(problemList, next)
			}
			if len(problemList) == 0 {
				return WorkRequest{}, errors.New("--problem requires a description")
			}
		case strings.HasPrefix(tok, "--problem="):
			if hasProblem {
				return WorkRequest{}, errors.New("--problem specified more than once")
			}
			hasProblem = true
			val := strings.TrimSpace(strings.TrimPrefix(tok, "--problem="))
			if val == "" {
				return WorkRequest{}, errors.New("--problem requires a description")
			}
			problemList = append(problemList, val)
		case strings.HasPrefix(tok, "--"):
			return WorkRequest{}, fmt.Errorf("unknown flag %q", tok)
		default:
			positional = append(positional, tok)
		}
	}

	if hasProblem {
		if len(positional) > 0 {
			return WorkRequest{}, errors.New("pass either <defect-id> or --problem, not both")
		}
		req.Problem = strings.TrimSpace(strings.Join(problemList, " "))
		return req, nil
	}
	switch len(positional) {
	case 0:
		return req, nil
	case 1:
		if ValidateDefectID(positional[0]) == nil {
			req.DefectID = positional[0]
		} else {
			req.Problem = positional[0]
		}
		return req, nil
	default:
		req.Problem = strings.TrimSpace(strings.Join(positional, " "))
		return req, nil
	}
}

// ParseNotifyArgs parses `/notify` in either CLI flag style or pipe shorthand style.
func ParseNotifyArgs(raw string) (NotifyMessage, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return NotifyMessage{}, errors.New("usage: /notify <event> <title> [| <body> [| <pr_url>]]")
	}
	var msg NotifyMessage
	if strings.HasPrefix(trimmed, "--") {
		tokens, err := tokenizeArgs(trimmed)
		if err != nil {
			return NotifyMessage{}, err
		}
		var eventRaw string
		for i := 0; i < len(tokens); i++ {
			tok := tokens[i]
			takeVal := func(name string) (string, error) {
				if i+1 >= len(tokens) {
					return "", fmt.Errorf("%s requires a value", name)
				}
				i++
				return tokens[i], nil
			}
			switch {
			case tok == "--event":
				v, err := takeVal("--event")
				if err != nil {
					return NotifyMessage{}, err
				}
				eventRaw = v
			case strings.HasPrefix(tok, "--event="):
				eventRaw = strings.TrimPrefix(tok, "--event=")
			case tok == "--title":
				v, err := takeVal("--title")
				if err != nil {
					return NotifyMessage{}, err
				}
				msg.Title = v
			case strings.HasPrefix(tok, "--title="):
				msg.Title = strings.TrimPrefix(tok, "--title=")
			case tok == "--body":
				v, err := takeVal("--body")
				if err != nil {
					return NotifyMessage{}, err
				}
				msg.Body = v
			case strings.HasPrefix(tok, "--body="):
				msg.Body = strings.TrimPrefix(tok, "--body=")
			case tok == "--pr":
				v, err := takeVal("--pr")
				if err != nil {
					return NotifyMessage{}, err
				}
				msg.PRURL = v
			case strings.HasPrefix(tok, "--pr="):
				msg.PRURL = strings.TrimPrefix(tok, "--pr=")
			default:
				return NotifyMessage{}, fmt.Errorf("unknown notify flag or argument %q", tok)
			}
		}
		ev, err := ParseEvent(eventRaw)
		if err != nil {
			return NotifyMessage{}, err
		}
		msg.Event = ev
	} else {
		evTok, rest := splitFirstToken(trimmed)
		ev, err := ParseEvent(evTok)
		if err != nil {
			return NotifyMessage{}, err
		}
		parts := strings.Split(rest, "|")
		if len(parts) > 3 {
			return NotifyMessage{}, errors.New("too many '|' segments (expected title | body | pr_url)")
		}
		msg.Event = ev
		msg.Title = strings.TrimSpace(parts[0])
		if len(parts) >= 2 {
			msg.Body = strings.TrimSpace(parts[1])
		}
		if len(parts) == 3 {
			msg.PRURL = strings.TrimSpace(parts[2])
		}
	}
	if strings.TrimSpace(msg.Title) == "" {
		return NotifyMessage{}, errors.New("title is required")
	}
	if pr := strings.TrimSpace(msg.PRURL); pr != "" && !validPRURL(pr) {
		return NotifyMessage{}, errors.New("PR URL must be a valid http(s) URL without credentials")
	}
	return msg, nil
}

// SetMyCommands registers the Housekeeper slash command menu in Telegram.
func (b *Bot) SetMyCommands(ctx context.Context) error {
	rctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	payload := map[string]any{"commands": BotMenuCommands()}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode setMyCommands payload: %w", err)
	}
	endpoint := b.apiBase + "/bot" + b.cfg.Creds.BotToken + "/setMyCommands"
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return errors.New("failed to build setMyCommands request")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.client.Do(req)
	if err != nil {
		return fmt.Errorf("setMyCommands failed: %s", b.redactToken(err.Error()))
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &telegramAPIError{
			StatusCode: resp.StatusCode,
			Message:    b.redactToken(strings.TrimSpace(string(respBody))),
		}
	}
	return nil
}

// Run starts the long-polling loop and exits cleanly after cancelling and joining any active `/work` job.
func (b *Bot) Run(ctx context.Context) error {
	startedAt := b.now()
	if err := b.SetMyCommands(ctx); err != nil && ctx.Err() == nil {
		b.logf("housekeeper bot: warning: setMyCommands failed: %v", err)
	}

	var (
		offset  int64
		backoff = 2 * time.Second
	)
	for ctx.Err() == nil {
		updates, err := b.getUpdates(ctx, offset)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			var apiErr *telegramAPIError
			if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict {
				b.logf("housekeeper bot: another bot instance is polling this token (HTTP 409); retrying in 10s")
				if !sleepContext(ctx, 10*time.Second) {
					break
				}
				continue
			}
			b.logf("housekeeper bot: getUpdates error: %v (retrying in %s)", err, backoff)
			if !sleepContext(ctx, backoff) {
				break
			}
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
			continue
		}
		backoff = 2 * time.Second

		for _, u := range updates {
			if u.UpdateID >= offset {
				offset = u.UpdateID + 1
			}
			if !b.isAuthorized(u.Message) {
				continue
			}
			if u.Message.Date > 0 && time.Unix(u.Message.Date, 0).Before(startedAt.Add(-maxStaleAge)) {
				continue
			}
			b.handleMessage(ctx, u.Message)
		}
	}

	b.cancelActive()
	b.wg.Wait()
	return nil
}

func (b *Bot) getUpdates(ctx context.Context, offset int64) ([]tgUpdate, error) {
	pollSecs := int(b.cfg.PollTimeout.Seconds())
	rctx, cancel := context.WithTimeout(ctx, b.cfg.PollTimeout+15*time.Second)
	defer cancel()

	payload := map[string]any{
		"offset":          offset,
		"timeout":         pollSecs,
		"allowed_updates": []string{"message"},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode getUpdates payload: %w", err)
	}
	endpoint := b.apiBase + "/bot" + b.cfg.Creds.BotToken + "/getUpdates"
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("failed to build getUpdates request")
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := b.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("getUpdates request failed: %s", b.redactToken(err.Error()))
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &telegramAPIError{
			StatusCode: resp.StatusCode,
			Message:    b.redactToken(strings.TrimSpace(string(respBody))),
		}
	}
	var parsed tgUpdatesResponse
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, fmt.Errorf("parse getUpdates JSON: %w", err)
	}
	if !parsed.OK {
		code := parsed.ErrorCode
		if code == 0 {
			code = resp.StatusCode
		}
		return nil, &telegramAPIError{
			StatusCode: code,
			Message:    b.redactToken(parsed.Description),
		}
	}
	return parsed.Result, nil
}

func (b *Bot) isAuthorized(msg *tgMessage) bool {
	if msg == nil || msg.From == nil || msg.From.IsBot {
		return false
	}
	if strconv.FormatInt(msg.Chat.ID, 10) != strings.TrimSpace(b.cfg.Creds.ChatID) {
		return false
	}
	_, ok := b.cfg.AllowedUsers[msg.From.ID]
	return ok
}

func (b *Bot) handleMessage(botCtx context.Context, msg *tgMessage) {
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		return
	}
	cmd, args, ok := ParseBotCommand(text)
	if !ok {
		b.replyBestEffort(botCtx, "Use <code>/help</code> para listar os comandos do Housekeeper.")
		return
	}

	switch cmd {
	case "start", "help":
		b.replyBestEffort(botCtx, formatHelpHTML())
	case "status":
		b.handleStatus(botCtx, args)
	case "defects":
		b.handleDefects(botCtx, args)
	case "work":
		b.handleWork(botCtx, args)
	case "cancel":
		b.handleCancel(botCtx)
	case "notify":
		b.handleNotify(botCtx, args)
	default:
		b.replyBestEffort(botCtx, fmt.Sprintf("Comando desconhecido: <code>/%s</code>. Envie <code>/help</code>.", html.EscapeString(clip(cmd, 40))))
	}
}

func (b *Bot) handleStatus(botCtx context.Context, rawArgs string) {
	target := strings.ToLower(strings.TrimSpace(rawArgs))
	if target == "" {
		target = "all"
	}
	if target != "all" && target != "hub" && target != "spoke" {
		b.replyBestEffort(botCtx, "Uso: <code>/status [hub|spoke|all]</code>")
		return
	}
	ctx, cancel := context.WithTimeout(botCtx, statusTimeout)
	defer cancel()
	snap, err := b.cfg.Handlers.Status(ctx, target)
	if err != nil {
		b.replyBestEffort(botCtx, fmt.Sprintf("⚠️ <b>Status falhou</b>: %s", safeHTML(err.Error(), 600)))
		return
	}
	activeLabel, activeElapsed := b.activeSummary()
	b.replyBestEffort(botCtx, formatStatusHTML(target, snap, activeLabel, activeElapsed))
}

func (b *Bot) handleDefects(botCtx context.Context, rawArgs string) {
	trimmed := strings.ToLower(strings.TrimSpace(rawArgs))
	includeAll := false
	switch trimmed {
	case "":
	case "all", "--all":
		includeAll = true
	default:
		b.replyBestEffort(botCtx, "Uso: <code>/defects [all]</code>")
		return
	}
	ctx, cancel := context.WithTimeout(botCtx, defectsTimeout)
	defer cancel()
	defs, containers, err := b.cfg.Handlers.Defects(ctx, includeAll)
	if err != nil {
		b.replyBestEffort(botCtx, fmt.Sprintf("⚠️ <b>Falha ao ler defeitos</b>: %s", safeHTML(err.Error(), 600)))
		return
	}
	b.replyBestEffort(botCtx, formatDefectsHTML(defs, containers, includeAll))
}

func (b *Bot) handleWork(botCtx context.Context, rawArgs string) {
	req, err := ParseWorkArgs(rawArgs)
	if err != nil {
		b.replyBestEffort(botCtx, fmt.Sprintf("⚠️ %s\n\nUso: <code>/work [defect-id] [--problem \"...\"] [--model m]</code>", safeHTML(err.Error(), 400)))
		return
	}
	if req.Model == "" && strings.TrimSpace(b.cfg.DefaultModel) != "" {
		req.Model = strings.TrimSpace(b.cfg.DefaultModel)
	}
	label := describeWorkRequest(req)

	b.mu.Lock()
	if b.active != nil {
		cur := b.active.label
		elapsed := b.now().Sub(b.active.startedAt).Round(time.Second)
		b.mu.Unlock()
		b.replyBestEffort(botCtx, fmt.Sprintf(
			"⏳ Já existe uma execução em andamento (%s, %s).\nUse <code>/cancel</code> para interromper.",
			safeHTML(cur, 140), elapsed,
		))
		return
	}
	runCtx, cancel := context.WithTimeout(botCtx, b.cfg.WorkTimeout)
	job := &activeJob{
		label:     label,
		startedAt: b.now(),
		cancel:    cancel,
	}
	b.active = job
	b.wg.Add(1)
	b.mu.Unlock()

	go func() {
		defer b.wg.Done()
		defer func() {
			cancel()
			b.mu.Lock()
			if b.active == job {
				b.active = nil
			}
			b.mu.Unlock()
		}()

		outcome, runErr := b.cfg.Handlers.StartWork(runCtx, req)
		title := strings.TrimSpace(outcome.Title)
		if title == "" {
			title = label
		}
		summary := strings.TrimSpace(Redact(outcome.OutputSummary))

		sendCtx, sendCancel := context.WithTimeout(context.Background(), sendTimeout)
		defer sendCancel()

		var htmlMsg string
		switch {
		case runErr == nil:
			var sb strings.Builder
			sb.WriteString("✅ <b>Housekeeper — Execução concluída</b> · ")
			sb.WriteString(safeHTML(title, 180))
			if summary != "" {
				sb.WriteString("\n\n")
				sb.WriteString(safeHTML(tailRunes(summary, 1500), 1500))
			}
			sb.WriteString("\n\n<i>O Housekeeper não aprova nem faz merge de PRs; revise antes de aprovar.</i>")
			htmlMsg = sb.String()
		case errors.Is(runErr, context.Canceled) && botCtx.Err() == nil:
			htmlMsg = fmt.Sprintf("🛑 <b>Housekeeper — Cancelado</b> · %s", safeHTML(title, 180))
		case errors.Is(runErr, context.DeadlineExceeded):
			var sb strings.Builder
			sb.WriteString("⚠️ <b>Housekeeper — Timeout</b> · ")
			sb.WriteString(safeHTML(title, 180))
			if summary != "" {
				sb.WriteString("\n\n")
				sb.WriteString(safeHTML(tailRunes(summary, 1000), 1000))
			}
			htmlMsg = sb.String()
		default:
			body := fmt.Sprintf("Erro: %s", runErr.Error())
			if summary != "" {
				body += "\n\n" + tailRunes(summary, 1200)
			}
			htmlMsg = FormatTelegramHTML(NotifyMessage{
				Event: EventProblem,
				Title: title,
				Body:  body,
			})
		}
		if err := SendTelegramHTML(sendCtx, b.client, b.apiBase, b.cfg.Creds, clip(htmlMsg, maxTelegramHTML)); err != nil {
			b.logf("housekeeper bot: failed to send /work result: %v", err)
		}
	}()
}

func (b *Bot) handleCancel(botCtx context.Context) {
	b.mu.Lock()
	job := b.active
	b.mu.Unlock()
	if job == nil {
		b.replyBestEffort(botCtx, "ℹ️ Nenhuma execução <code>/work</code> em andamento.")
		return
	}
	job.cancel()
	b.replyBestEffort(botCtx, fmt.Sprintf("🛑 Cancelando execução: %s", safeHTML(job.label, 160)))
}

func (b *Bot) handleNotify(botCtx context.Context, rawArgs string) {
	msg, err := ParseNotifyArgs(rawArgs)
	if err != nil {
		b.replyBestEffort(botCtx, fmt.Sprintf(
			"⚠️ %s\n\nExemplos:\n<code>/notify problem Hub caiu | aitown-caddy parado</code>\n<code>/notify --event pr --title \"Fix\" --body \"OK\" --pr \"https://...\"</code>",
			safeHTML(err.Error(), 300),
		))
		return
	}
	b.replyBestEffort(botCtx, FormatTelegramHTML(msg))
}

func (b *Bot) cancelActive() {
	b.mu.Lock()
	job := b.active
	b.mu.Unlock()
	if job != nil {
		job.cancel()
	}
}

func (b *Bot) activeSummary() (string, time.Duration) {
	b.mu.Lock()
	job := b.active
	b.mu.Unlock()
	if job == nil {
		return "", 0
	}
	return job.label, b.now().Sub(job.startedAt).Round(time.Second)
}

func (b *Bot) replyBestEffort(ctx context.Context, htmlText string) {
	rctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	if err := SendTelegramHTML(rctx, b.client, b.apiBase, b.cfg.Creds, clip(htmlText, maxTelegramHTML)); err != nil && ctx.Err() == nil {
		b.logf("housekeeper bot: sendMessage failed: %v", err)
	}
}

func (b *Bot) redactToken(s string) string {
	return strings.ReplaceAll(s, b.cfg.Creds.BotToken, "[REDACTED]")
}

func safeHTML(s string, maxRunes int) string {
	return html.EscapeString(clip(Redact(strings.TrimSpace(s)), maxRunes))
}

func tailRunes(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return "…" + string(r[len(r)-(maxRunes-1):])
}

func describeWorkRequest(req WorkRequest) string {
	switch {
	case req.DefectID != "":
		return req.DefectID
	case req.Problem != "":
		return clip(req.Problem, 120)
	default:
		return "defeito mais prioritário"
	}
}

func formatHelpHTML() string {
	return strings.Join([]string{
		"🔧 <b>Housekeeper Bot (Orca + omp)</b>",
		"",
		"<code>/status [hub|spoke|all]</code> — saúde do Hub/Spoke e containers",
		"<code>/defects [all]</code> — defeitos do Kanban da fábrica no Hub",
		"<code>/work [id | problema] [--model m]</code> — diagnóstico/fix em modo <code>--auto</code> (somente PR)",
		"<code>/cancel</code> — cancelar execução <code>/work</code> em andamento",
		"<code>/notify &lt;event&gt; &lt;título&gt; [| corpo [| pr_url]]</code> — enviar notificação redigida",
		"<code>/help</code> — mostrar esta ajuda",
		"",
		"<i>Nota: /work nunca muta VPS ao vivo e nunca aprova ou faz merge de PRs.</i>",
	}, "\n")
}

func formatStatusHTML(target string, snap StatusSnapshot, activeLabel string, activeElapsed time.Duration) string {
	var b strings.Builder
	if snap.Report.Healthy {
		fmt.Fprintf(&b, "🟢 <b>Housekeeper Status (%s): Saudável</b>", html.EscapeString(target))
	} else {
		fmt.Fprintf(&b, "🔴 <b>Housekeeper Status (%s): Degradado</b>", html.EscapeString(target))
	}

	type counts struct{ ok, total int }
	byTarget := map[string]counts{}
	order := []string{"hub", "spoke"}
	var failed []readiness.Probe
	for _, p := range snap.Report.Probes {
		c := byTarget[p.Target]
		c.total++
		if p.OK {
			c.ok++
		} else {
			failed = append(failed, p)
		}
		byTarget[p.Target] = c
	}
	b.WriteString("\n")
	for _, t := range order {
		if c, ok := byTarget[t]; ok {
			fmt.Fprintf(&b, "\n• <b>%s</b>: %d/%d probes OK", t, c.ok, c.total)
		}
	}
	if len(failed) > 0 {
		b.WriteString("\n\n<b>Probes com falha:</b>")
		for _, p := range failed {
			fmt.Fprintf(&b, "\n- %s/<code>%s</code>: %s", html.EscapeString(p.Target), html.EscapeString(p.Name), safeHTML(p.Detail, 120))
		}
	}

	var unhealthy []ContainerStatus
	for _, ct := range snap.Containers {
		if ct.State != "running" {
			unhealthy = append(unhealthy, ct)
		}
	}
	if strings.TrimSpace(snap.ContainersErr) != "" {
		fmt.Fprintf(&b, "\n\n⚠️ Containers do Hub indisponíveis: %s", safeHTML(snap.ContainersErr, 200))
	} else if len(unhealthy) > 0 {
		b.WriteString("\n\n<b>Containers do Hub fora de execução:</b>")
		for _, ct := range unhealthy {
			fmt.Fprintf(&b, "\n- <code>%s</code> (%s: %s)", html.EscapeString(ct.Name), safeHTML(ct.State, 30), safeHTML(ct.Status, 80))
		}
	} else if len(snap.Containers) > 0 {
		fmt.Fprintf(&b, "\n• Containers do Hub: %d/%d running", len(snap.Containers), len(snap.Containers))
	}

	if activeLabel != "" {
		fmt.Fprintf(&b, "\n\n⏳ <b>/work ativo:</b> %s (%s)", safeHTML(activeLabel, 120), activeElapsed)
	}
	return clip(b.String(), maxTelegramHTML)
}

func formatDefectsHTML(defs []Defect, containers []ContainerStatus, includeAll bool) string {
	var b strings.Builder
	scope := "abertos"
	if includeAll {
		scope = "todos"
	}
	fmt.Fprintf(&b, "📋 <b>Defeitos da fábrica (%s): %d</b>", scope, len(defs))

	var unhealthy []ContainerStatus
	for _, ct := range containers {
		if ct.State != "running" {
			unhealthy = append(unhealthy, ct)
		}
	}
	if len(unhealthy) > 0 {
		b.WriteString("\n\n<b>Containers do Hub não rodando:</b>")
		for _, ct := range unhealthy {
			fmt.Fprintf(&b, "\n- <code>%s</code> (%s: %s)", html.EscapeString(ct.Name), safeHTML(ct.State, 30), safeHTML(ct.Status, 80))
		}
	}

	if len(defs) == 0 {
		b.WriteString("\n\nNenhum card de defeito encontrado.")
		return b.String()
	}

	limit := len(defs)
	if limit > maxDefectList {
		limit = maxDefectList
	}
	b.WriteString("\n")
	for _, d := range defs[:limit] {
		fmt.Fprintf(&b, "\n• P%d [%s] <code>%s</code> — %s",
			d.Priority,
			safeHTML(d.Status, 24),
			html.EscapeString(d.ID),
			safeHTML(d.Title, 140),
		)
	}
	if len(defs) > limit {
		fmt.Fprintf(&b, "\n\n<i>…e mais %d card(s).</i>", len(defs)-limit)
	}
	b.WriteString("\n\nUse: <code>/work &lt;id&gt;</code>")
	return clip(b.String(), maxTelegramHTML)
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
