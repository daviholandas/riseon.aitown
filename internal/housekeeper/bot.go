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
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/daviholandas/riseon.aitown/internal/readiness"
)

const (
	defaultPollTimeout  = 30 * time.Second
	minPollTimeout      = 1 * time.Second
	maxPollTimeout      = 50 * time.Second
	defaultWorkTimeout  = 30 * time.Minute
	defaultApplyTimeout = 5 * time.Minute
	// applyApprovalTimeout covers the 2 minute human window plus a Tier D rollout.
	applyApprovalTimeout = 30 * time.Minute
	sendTimeout          = 15 * time.Second
	statusTimeout        = 45 * time.Second
	defectsTimeout       = 30 * time.Second
	releasePlanTimeout   = 30 * time.Second
	maxReleaseFiles      = 10
	maxStaleAge          = 2 * time.Minute
	maxDefectList        = 20
	maxDefectButtons     = 5
	maxTelegramHTML      = 3900
	maxPersistedDefects  = 200
)

// oneShotContainers are compose init jobs whose successful exit is their normal state.
var oneShotContainers = map[string]bool{
	"aitown-hermes-bootstrap":        true,
	"aitown-sandbox-toolchains-init": true,
}

var prURLInTextRE = regexp.MustCompile(`https?://[^\s<>"')]+/(?:pull|pulls)/\d+`)

// WorkRequest describes a Housekeeper `/work` execution requested via CLI or Telegram.
type WorkRequest struct {
	DefectID  string
	Problem   string
	Model     string
	OMPConfig string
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
		{Command: "start", Description: "Abrir painel interativo do Housekeeper"},
		{Command: "status", Description: "Saúde do Hub e Spoke (hub|spoke|all)"},
		{Command: "defects", Description: "Listar defeitos da fábrica e containers parados"},
		{Command: "work", Description: "Diagnosticar defeito ou incidente (PR-only)"},
		{Command: "apply", Description: "Aplicar mudanças mergeadas de origin/main no Hub/Factory"},
		{Command: "cancel", Description: "Cancelar execução /work em andamento"},
		{Command: "autowork", Description: "Auto-correção PR-only de defeitos (on|off|status)"},
		{Command: "autoapply", Description: "Aplicar releases mergeadas sozinho (on|off|status)"},
		{Command: "notify", Description: "Enviar notificação redigida ao Telegram"},
		{Command: "help", Description: "Mostrar comandos e exemplos de uso"},
	}
}

// BotHandlers connects Telegram commands to Hub/Spoke inspection and `omp` execution.
type BotHandlers struct {
	Status    func(ctx context.Context, target string) (StatusSnapshot, error)
	Defects   func(ctx context.Context, includeAll bool) ([]Defect, []ContainerStatus, error)
	StartWork func(ctx context.Context, req WorkRequest) (WorkOutcome, error)
	ApplyPlan func(ctx context.Context) (ApplyPlan, error)
	// ApplyExec receives the short SHA the operator confirmed ("" for /apply --yes).
	ApplyExec func(ctx context.Context, expectedShort string) (ApplyPlan, error)
	// ApplyWithApproval has root ask for the operator's tap (approver bot) and apply the confirmed commit.
	ApplyWithApproval func(ctx context.Context, expectedShort string) (ApplyPlan, error)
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
	// WatchInterval polls for new defects and stopped containers; 0 disables the watcher.
	WatchInterval time.Duration
	// AutoWork is the initial /autowork state when AutoWorkStatePath holds no readable state.
	AutoWork bool
	// AutoApply is the initial /autoapply state when AutoWorkStatePath holds no saved toggle.
	AutoApply bool
	// AutoWorkStatePath optionally persists the /autowork and /autoapply toggles as JSON (0600).
	AutoWorkStatePath string
}

type autoWorkState struct {
	Enabled           *bool    `json:"enabled"`
	AutoApply         *bool    `json:"auto_apply,omitempty"`
	SeenDefects       []string `json:"seen_defects,omitempty"`
	HandledReleaseRev string   `json:"handled_release_rev,omitempty"`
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

	mu             sync.Mutex
	active         *activeJob
	autoWork       bool // guarded by mu
	autoWorkSaved  bool // guarded by mu; the toggle came from the operator, not the flag/env default
	autoApply      bool // guarded by mu
	autoApplySaved bool // guarded by mu; same meaning as autoWorkSaved
	wg             sync.WaitGroup

	persistMu sync.Mutex // serializes writes to AutoWorkStatePath

	watchMu     sync.Mutex
	seenDefects map[string]bool // guarded by watchMu
	seenStopped map[string]bool // guarded by watchMu
	// handledReleaseRev is the origin/main commit already applied, prompted or alerted; guarded by watchMu.
	handledReleaseRev string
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
	saved := loadAutoWorkState(cfg.AutoWorkStatePath)
	autoWork := cfg.AutoWork
	if saved.Enabled != nil {
		autoWork = *saved.Enabled
	}
	autoApply := cfg.AutoApply
	if saved.AutoApply != nil {
		autoApply = *saved.AutoApply
	}
	handledRev := strings.TrimSpace(saved.HandledReleaseRev)
	if !applyRevRE.MatchString(handledRev) {
		handledRev = ""
	}
	return &Bot{
		cfg:               cfg,
		apiBase:           base,
		client:            client,
		logf:              logf,
		now:               now,
		autoWork:          autoWork,
		autoWorkSaved:     saved.Enabled != nil,
		autoApply:         autoApply,
		autoApplySaved:    saved.AutoApply != nil,
		seenDefects:       seenDefectSet(saved.SeenDefects),
		seenStopped:       map[string]bool{},
		handledReleaseRev: handledRev,
	}, nil
}

type tgUpdate struct {
	UpdateID      int64            `json:"update_id"`
	Message       *tgMessage       `json:"message"`
	CallbackQuery *tgCallbackQuery `json:"callback_query"`
}

type tgCallbackQuery struct {
	ID      string     `json:"id"`
	From    *tgUser    `json:"from"`
	Message *tgMessage `json:"message"`
	Data    string     `json:"data"`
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

	if b.cfg.WatchInterval > 0 {
		b.wg.Add(1)
		go func() {
			defer b.wg.Done()
			b.watchDefectsLoop(ctx)
		}()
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
			if u.CallbackQuery != nil {
				if !b.isAuthorizedCallback(u.CallbackQuery) {
					continue
				}
				b.handleCallback(ctx, u.CallbackQuery)
				continue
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

// loadAutoWorkState returns the persisted state; a missing or unreadable file yields the zero state.
func loadAutoWorkState(path string) autoWorkState {
	var st autoWorkState
	if path == "" {
		return st
	}
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &st) != nil {
		return autoWorkState{}
	}
	return st
}

// seenDefectSet keeps the valid IDs of a persisted list, deduplicated and capped.
func seenDefectSet(ids []string) map[string]bool {
	seen := map[string]bool{}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if len(seen) < maxPersistedDefects && ValidateDefectID(id) == nil {
			seen[id] = true
		}
	}
	return seen
}

func (b *Bot) isAutoWorkEnabled() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.autoWork
}

// setAutoWork changes the toggle in memory first, so it takes effect even if persisting fails.
func (b *Bot) setAutoWork(enabled bool) error {
	b.mu.Lock()
	b.autoWork, b.autoWorkSaved = enabled, true
	b.mu.Unlock()
	return b.persistState()
}

func (b *Bot) isAutoApplyEnabled() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.autoApply
}

func (b *Bot) setAutoApply(enabled bool) error {
	b.mu.Lock()
	b.autoApply, b.autoApplySaved = enabled, true
	b.mu.Unlock()
	return b.persistState()
}

func (b *Bot) getHandledReleaseRev() string {
	b.watchMu.Lock()
	defer b.watchMu.Unlock()
	return b.handledReleaseRev
}

func (b *Bot) setHandledReleaseRev(rev string) {
	b.watchMu.Lock()
	defer b.watchMu.Unlock()
	b.handledReleaseRev = rev
}

// persistState atomically writes the toggles, the seen defect IDs and the handled release. persistMu serializes writers;
// mu and watchMu are only taken one at a time to snapshot.
func (b *Bot) persistState() error {
	b.persistMu.Lock()
	defer b.persistMu.Unlock()
	path := b.cfg.AutoWorkStatePath
	if path == "" {
		return nil
	}

	var st autoWorkState
	b.mu.Lock()
	// A toggle is saved only once the operator sets it, so the flag/env default keeps applying until then.
	if enabled := b.autoWork; b.autoWorkSaved {
		st.Enabled = &enabled
	}
	if apply := b.autoApply; b.autoApplySaved {
		st.AutoApply = &apply
	}
	b.mu.Unlock()
	b.watchMu.Lock()
	st.SeenDefects = slices.Sorted(maps.Keys(b.seenDefects))
	st.HandledReleaseRev = b.handledReleaseRev
	b.watchMu.Unlock()
	st.SeenDefects = st.SeenDefects[:min(len(st.SeenDefects), maxPersistedDefects)]

	raw, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("encode auto-work state: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".autowork-*.json")
	if err != nil {
		return fmt.Errorf("create auto-work state: %w", err)
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	err = errors.Join(tmp.Chmod(0o600), writeAll(tmp, raw), tmp.Sync(), tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("write auto-work state: %w", err)
	}
	return nil
}

func writeAll(w io.Writer, p []byte) error {
	_, err := w.Write(p)
	return err
}

func (b *Bot) hasActiveJob() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.active != nil
}

func autoWorkToggleButton(enabled bool) InlineButton {
	if enabled {
		return InlineButton{Text: "🛑 Desligar Auto-work", CallbackData: "hk:act:autowork:off"}
	}
	return InlineButton{Text: "🤖 Ligar Auto-work", CallbackData: "hk:act:autowork:on"}
}

func autoWorkLabel(enabled bool) string {
	if enabled {
		return "ON"
	}
	return "OFF"
}

func (b *Bot) handleAutoWork(botCtx context.Context, rawArgs string, editMsgID int64) {
	var persistErr error
	switch strings.ToLower(strings.TrimSpace(rawArgs)) {
	case "", "status":
	case "on":
		persistErr = b.setAutoWork(true)
	case "off":
		persistErr = b.setAutoWork(false)
	default:
		b.replyBestEffortKB(botCtx, "Uso: <code>/autowork [on|off|status]</code>", navRowKB())
		return
	}
	enabled := b.isAutoWorkEnabled()
	lines := []string{
		"🤖 <b>Housekeeper · Auto-work: " + autoWorkLabel(enabled) + "</b>",
		tgSeparator,
		"",
		"• Somente PR em <code>housekeeper/*</code>; nunca aprova nem faz merge",
		"• Pula defeitos <code>owner=operator</code> ou <code>needs_credential</code>, e cards sem responsável/categoria",
		"• No máximo 1 job por vez; defeitos vistos com job ativo não entram em fila",
	}
	if b.cfg.WatchInterval > 0 {
		lines = append(lines, "", fmt.Sprintf("Vigia de defeitos: a cada <code>%s</code>.", b.cfg.WatchInterval))
	} else {
		lines = append(lines, "", "⚠️ Vigia de defeitos desligado neste processo: nada será iniciado automaticamente.")
	}
	if persistErr != nil {
		b.logf("housekeeper bot: failed to persist auto-work state: %s", Redact(persistErr.Error()))
		lines = append(lines, "", "⚠️ Não foi possível salvar o estado; ele vale só até o bot reiniciar.")
	}
	kb := InlineKeyboard{
		{autoWorkToggleButton(enabled)},
		{
			{Text: "📋 Defeitos", CallbackData: "hk:v:defects:open"},
			{Text: "⬅️ Painel", CallbackData: "hk:v:home"},
		},
	}
	b.editOrReply(botCtx, editMsgID, strings.Join(lines, "\n"), kb)
}

func autoApplyToggleButton(enabled bool) InlineButton {
	if enabled {
		return InlineButton{Text: "🛑 Desligar Auto-apply", CallbackData: "hk:act:autoapply:off"}
	}
	return InlineButton{Text: "🚀 Ligar Auto-apply", CallbackData: "hk:act:autoapply:on"}
}

func (b *Bot) handleAutoApply(botCtx context.Context, rawArgs string, editMsgID int64) {
	var persistErr error
	switch strings.ToLower(strings.TrimSpace(rawArgs)) {
	case "", "status":
	case "on":
		persistErr = b.setAutoApply(true)
	case "off":
		persistErr = b.setAutoApply(false)
	default:
		b.replyBestEffortKB(botCtx, "Uso: <code>/autoapply [on|off|status]</code>", navRowKB())
		return
	}
	enabled := b.isAutoApplyEnabled()
	lines := []string{
		"🚀 <b>Housekeeper · Auto-apply: " + autoWorkLabel(enabled) + "</b>",
		tgSeparator,
		"",
		"• Ligado: releases das Faixas 0/A/B/C em <code>origin/main</code> são aplicadas sozinhas",
		"• Faixa D: o pedido de 1 toque vai sozinho ao <b>bot aprovador</b>",
		"• Faixa E nunca é aplicada: só pela workstation",
		"• Desligado: apenas avisa, com botões; cada commit é tratado uma única vez",
	}
	if b.cfg.WatchInterval > 0 {
		lines = append(lines, "", fmt.Sprintf("Vigia de releases: a cada <code>%s</code>.", b.cfg.WatchInterval))
	} else {
		lines = append(lines, "", "⚠️ Vigia desligado neste processo: nada será aplicado automaticamente.")
	}
	if persistErr != nil {
		b.logf("housekeeper bot: failed to persist auto-apply state: %s", Redact(persistErr.Error()))
		lines = append(lines, "", "⚠️ Não foi possível salvar o estado; ele vale só até o bot reiniciar.")
	}
	kb := InlineKeyboard{
		{autoApplyToggleButton(enabled)},
		{
			{Text: "📋 Ver plano", CallbackData: "hk:v:apply:plan"},
			{Text: "⬅️ Painel", CallbackData: "hk:v:home"},
		},
	}
	b.editOrReply(botCtx, editMsgID, strings.Join(lines, "\n"), kb)
}

func (b *Bot) homeView() (string, InlineKeyboard) {
	label, elapsed := b.activeSummary()
	body, kb := formatHomeView(label, elapsed)
	return body + "\n\n<i>Auto-work: " + autoWorkLabel(b.isAutoWorkEnabled()) + " (<code>/autowork</code>) · " +
		"Auto-apply: " + autoWorkLabel(b.isAutoApplyEnabled()) + " (<code>/autoapply</code>)</i>", kb
}

func (b *Bot) watchDefectsLoop(ctx context.Context) {
	ticker := time.NewTicker(b.cfg.WatchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			b.pollDefectsOnce(ctx)
		}
	}
}

// defectCardMeta reads the `Responsável:` and `Categoria:` header lines written by the factory plugin.
// Only the header is read, so the free-text evidence sections cannot supply either value.
func defectCardMeta(body string) (owner, category string) {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "## ") {
			break
		}
		key, val, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		switch key {
		case "Responsável":
			if owner == "" {
				owner = strings.ToLower(strings.TrimSpace(val))
			}
		case "Categoria":
			if category == "" {
				category = strings.ToLower(strings.TrimSpace(val))
			}
		}
	}
	return owner, category
}

// autoWorkEligible fails closed: a card without a known owner and category is never auto-started.
func autoWorkEligible(id, owner, category string) bool {
	return owner != "" && category != "" &&
		owner != "operator" && category != "needs_credential" &&
		ValidateDefectID(id) == nil
}

func affectedCardCount(body string) int {
	_, section, found := strings.Cut(body, "## Cartões afetados\n")
	if !found {
		return 0
	}
	n := 0
	for _, line := range strings.Split(section, "\n") {
		if strings.HasPrefix(line, "## ") {
			break
		}
		if strings.HasPrefix(line, "- `") {
			n++
		}
	}
	return n
}

// pollDefectsOnce is one watcher tick: defects and containers first, then the post-merge release check,
// which runs even when the defect read failed. An active job defers the release to a later tick.
func (b *Bot) pollDefectsOnce(ctx context.Context) {
	b.watchDefects(ctx)
	if b.cfg.Handlers.ApplyPlan != nil && !b.hasActiveJob() && ctx.Err() == nil {
		b.pollReleaseOnce(ctx)
	}
}

// pollReleaseOnce acts at most once per origin/main commit: auto-apply, approval prompt or alert.
func (b *Bot) pollReleaseOnce(ctx context.Context) {
	tickCtx, cancel := context.WithTimeout(ctx, releasePlanTimeout)
	plan, err := b.cfg.Handlers.ApplyPlan(tickCtx)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			b.logf("housekeeper bot: release watch failed: %s", Redact(b.redactToken(err.Error())))
		}
		return
	}
	rev := plan.TargetRevision
	if plan.Status == "up-to-date" || rev == "" || rev == plan.CurrentRevision {
		if b.getHandledReleaseRev() != "" {
			b.markReleaseHandled("")
		}
		return
	}
	// Only actionable plans consume the commit: waiting_ci and transient statuses are retried later.
	if plan.Status != "planned" && plan.Status != "blocked" {
		return
	}
	// A job started while planning would make the apply bounce, so leave the commit for a later tick.
	if rev == b.getHandledReleaseRev() || b.hasActiveJob() || ctx.Err() != nil {
		return
	}
	// Persist before acting, so a restart, denial or expiry never repeats the same commit.
	b.markReleaseHandled(rev)

	short := shortSHA(rev)
	enabled := b.isAutoApplyEnabled()
	planBtn := InlineButton{Text: "📋 Ver plano", CallbackData: "hk:v:apply:plan"}
	switch {
	case plan.Status == "blocked":
		var msg strings.Builder
		fmt.Fprintf(&msg, "🛑 <b>Nova release bloqueada (Faixa E) em origin/main (<code>%s</code>)</b>\n%s", safeHTML(short, 40), tgSeparator)
		msg.WriteString("\n\n<b>Arquivos bloqueados:</b>")
		for _, f := range plan.BlockedFiles[:min(len(plan.BlockedFiles), maxReleaseFiles)] {
			fmt.Fprintf(&msg, "\n- <code>%s</code>", safeHTML(f, 120))
		}
		if extra := len(plan.BlockedFiles) - maxReleaseFiles; extra > 0 {
			fmt.Fprintf(&msg, "\n- <i>…e mais %d</i>", extra)
		}
		msg.WriteString("\n\nA Faixa E só é aplicada na workstation: <code>aitown provision sync --target hub</code> / <code>aitown configure secrets apply --target hub</code>.")
		b.replyBestEffortKB(ctx, msg.String(), InlineKeyboard{{planBtn}})
	case !plan.RequiresOperatorApproval:
		if enabled && b.cfg.Handlers.ApplyExec != nil {
			b.startApplyExec(ctx, short)
			return
		}
		b.replyBestEffortKB(ctx, fmt.Sprintf(
			"📦 <b>Nova release em origin/main (<code>%s</code>)</b>\n%s\n\n%d arquivo(s) mergeado(s), Faixas 0/A/B/C.",
			safeHTML(short, 40), tgSeparator, len(plan.ChangedFiles),
		), InlineKeyboard{
			{{Text: "🚀 Aplicar agora", CallbackData: "hk:act:apply:" + short}},
			{planBtn},
			{autoApplyToggleButton(false)},
		})
	default:
		if enabled && b.cfg.Handlers.ApplyWithApproval != nil {
			b.startApplyJob(ctx, "apply Faixa D ("+short+")",
				"🔐 <b>Nova release Faixa D em origin/main (<code>"+safeHTML(short, 40)+"</code>)</b>\n"+tgSeparator+
					"\n\nEnviando botão de 1 toque ao <b>bot aprovador</b> (2 min para autorizar Hub + Spoke).",
				short, applyApprovalTimeout, b.cfg.Handlers.ApplyWithApproval)
			return
		}
		b.replyBestEffortKB(ctx, fmt.Sprintf(
			"🔐 <b>Nova release Faixa D em origin/main (<code>%s</code>)</b>\n%s\n\nRequer aprovação do operador.",
			safeHTML(short, 40), tgSeparator,
		), InlineKeyboard{
			{{Text: "🔐 Aprovar Faixa D", CallbackData: "hk:act:apply-d:" + short}},
			{planBtn},
			{autoApplyToggleButton(false)},
		})
	}
}

func (b *Bot) markReleaseHandled(rev string) {
	b.setHandledReleaseRev(rev)
	if err := b.persistState(); err != nil {
		b.logf("housekeeper bot: failed to persist handled release: %s", Redact(err.Error()))
	}
}

// watchDefects alerts once per newly seen defect or stopped container and, with auto-work on, starts at
// most one PR-only /work job.
func (b *Bot) watchDefects(ctx context.Context) {
	tickCtx, cancel := context.WithTimeout(ctx, defectsTimeout)
	defs, containers, err := b.cfg.Handlers.Defects(tickCtx, false)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			b.logf("housekeeper bot: defect watch failed: %s", Redact(b.redactToken(err.Error())))
		}
		return
	}
	newDefects, newStopped, defectsChanged := b.recordSeen(defs, containers)
	// Persist before alerting or starting /work, so a restart does not launch the same defect again.
	if defectsChanged {
		if err := b.persistState(); err != nil {
			b.logf("housekeeper bot: failed to persist seen defects: %s", Redact(err.Error()))
		}
	}
	for _, d := range newDefects {
		if ctx.Err() != nil {
			return
		}
		b.alertNewDefect(ctx, d)
	}
	for _, ct := range newStopped {
		if ctx.Err() != nil {
			return
		}
		b.replyBestEffortKB(ctx, fmt.Sprintf("⚠️ <b>Container parado:</b> <code>%s</code> (%s)",
			safeHTML(ct.Name, 80), safeHTML(ct.State, 30),
		), InlineKeyboard{{{Text: "🩺 Ver status", CallbackData: "hk:v:status:hub"}}})
	}
}

// recordSeen forgets resolved entries (so a recurrence alerts again) and returns what is new.
func (b *Bot) recordSeen(defs []Defect, containers []ContainerStatus) (newDefects []Defect, newStopped []ContainerStatus, defectsChanged bool) {
	b.watchMu.Lock()
	defer b.watchMu.Unlock()

	curDefects := make(map[string]bool, len(defs))
	for _, d := range defs {
		curDefects[d.ID] = true
		if !b.seenDefects[d.ID] {
			b.seenDefects[d.ID] = true
			newDefects = append(newDefects, d)
			defectsChanged = true
		}
	}
	for id := range b.seenDefects {
		if !curDefects[id] {
			delete(b.seenDefects, id)
			defectsChanged = true
		}
	}

	// The Hub always has containers: an empty list means the listing failed, not that all recovered.
	if len(containers) == 0 {
		return newDefects, nil, defectsChanged
	}
	curStopped := map[string]bool{}
	for _, ct := range containers {
		if ct.State == "running" || (oneShotContainers[ct.Name] && strings.HasPrefix(ct.Status, "Exited (0)")) {
			continue
		}
		curStopped[ct.Name] = true
		if !b.seenStopped[ct.Name] {
			b.seenStopped[ct.Name] = true
			newStopped = append(newStopped, ct)
		}
	}
	for name := range b.seenStopped {
		if !curStopped[name] {
			delete(b.seenStopped, name)
		}
	}
	return newDefects, newStopped, defectsChanged
}

func (b *Bot) alertNewDefect(ctx context.Context, d Defect) {
	owner, category := defectCardMeta(d.Body)
	enabled := b.isAutoWorkEnabled()
	viewBtn := InlineButton{Text: "📋 Ver defeitos", CallbackData: "hk:v:defects:open"}

	if enabled && autoWorkEligible(d.ID, owner, category) && !b.hasActiveJob() {
		b.replyBestEffortKB(ctx, fmt.Sprintf("🤖 <b>Auto-work iniciado (PR-only)</b> para defeito <code>%s</code> — %s",
			safeHTML(d.ID, 64), safeHTML(d.Title, 180),
		), InlineKeyboard{{viewBtn, autoWorkToggleButton(true)}})
		// The toggle may have been switched off while the alert was in flight.
		if b.isAutoWorkEnabled() {
			b.startWork(ctx, WorkRequest{DefectID: d.ID})
		}
		return
	}

	if owner == "" {
		owner = "desconhecido"
	}
	if category == "" {
		category = "desconhecida"
	}
	var kb InlineKeyboard
	if ValidateDefectID(d.ID) == nil && len("hk:w:id:"+d.ID) <= 64 {
		kb = append(kb, []InlineButton{{Text: "🔧 Corrigir agora", CallbackData: "hk:w:id:" + d.ID}})
	}
	kb = append(kb, []InlineButton{viewBtn}, []InlineButton{autoWorkToggleButton(enabled)})
	b.replyBestEffortKB(ctx, fmt.Sprintf(
		"🚨 <b>Novo defeito da factory:</b> <code>%s</code> — %s\nResponsável: <code>%s</code> · Categoria: <code>%s</code> · Cartões afetados: <code>%d</code>",
		safeHTML(d.ID, 64), safeHTML(d.Title, 180), safeHTML(owner, 40), safeHTML(category, 40), affectedCardCount(d.Body),
	), kb)
}

func (b *Bot) getUpdates(ctx context.Context, offset int64) ([]tgUpdate, error) {
	pollSecs := int(b.cfg.PollTimeout.Seconds())
	rctx, cancel := context.WithTimeout(ctx, b.cfg.PollTimeout+15*time.Second)
	defer cancel()

	payload := map[string]any{
		"offset":          offset,
		"timeout":         pollSecs,
		"allowed_updates": []string{"message", "callback_query"},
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

func (b *Bot) isAuthorizedCallback(cb *tgCallbackQuery) bool {
	if cb == nil || cb.From == nil || cb.From.IsBot || cb.Message == nil {
		return false
	}
	if strconv.FormatInt(cb.Message.Chat.ID, 10) != strings.TrimSpace(b.cfg.Creds.ChatID) {
		return false
	}
	_, ok := b.cfg.AllowedUsers[cb.From.ID]
	return ok
}

func (b *Bot) handleMessage(botCtx context.Context, msg *tgMessage) {
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		return
	}
	cmd, args, ok := ParseBotCommand(text)
	if !ok {
		body, kb := b.homeView()
		b.replyBestEffortKB(botCtx, body, kb)
		return
	}

	switch cmd {
	case "start":
		body, kb := b.homeView()
		b.replyBestEffortKB(botCtx, body, kb)
	case "help":
		body, kb := formatHelpView()
		b.replyBestEffortKB(botCtx, body, kb)
	case "status":
		b.handleStatus(botCtx, args, 0)
	case "defects":
		b.handleDefects(botCtx, args, 0)
	case "work":
		req, err := ParseWorkArgs(args)
		if err != nil {
			b.replyBestEffortKB(botCtx, fmt.Sprintf("⚠️ %s\n\nUso: <code>/work [defect-id] [--problem \"...\"] [--model m]</code>", safeHTML(err.Error(), 400)), navRowKB())
			return
		}
		b.startWork(botCtx, req)
	case "apply":
		trimmed := strings.ToLower(strings.TrimSpace(args))
		switch trimmed {
		case "", "plan", "--dry-run", "--plan":
			b.handleApplyPlan(botCtx, 0)
		case "--yes", "confirm":
			b.startApplyExec(botCtx, "")
		default:
			b.replyBestEffortKB(botCtx, "Uso: <code>/apply [plan|--yes]</code>", navRowKB())
		}
	case "cancel":
		b.handleCancel(botCtx)
	case "autowork":
		b.handleAutoWork(botCtx, args, 0)
	case "autoapply":
		b.handleAutoApply(botCtx, args, 0)
	case "notify":
		b.handleNotify(botCtx, args)
	default:
		b.replyBestEffortKB(botCtx, fmt.Sprintf("Comando desconhecido: <code>/%s</code>. Envie <code>/help</code>.", html.EscapeString(clip(cmd, 40))), navRowKB())
	}
}

func (b *Bot) handleCallback(botCtx context.Context, cb *tgCallbackQuery) {
	data := strings.TrimSpace(cb.Data)
	msgID := cb.Message.MessageID

	switch {
	case data == "hk:v:home":
		b.answerBestEffort(botCtx, cb.ID, "")
		body, kb := b.homeView()
		b.editOrReply(botCtx, msgID, body, kb)
	case data == "hk:v:help":
		b.answerBestEffort(botCtx, cb.ID, "")
		body, kb := formatHelpView()
		b.editOrReply(botCtx, msgID, body, kb)
	case data == "hk:v:status:all", data == "hk:v:status:hub", data == "hk:v:status:spoke":
		target := strings.TrimPrefix(data, "hk:v:status:")
		b.answerBestEffort(botCtx, cb.ID, "Consultando "+target+"…")
		b.handleStatus(botCtx, target, msgID)
	case data == "hk:v:defects:open":
		b.answerBestEffort(botCtx, cb.ID, "Atualizando defeitos…")
		b.handleDefects(botCtx, "", msgID)
	case data == "hk:v:defects:all":
		b.answerBestEffort(botCtx, cb.ID, "Carregando todos…")
		b.handleDefects(botCtx, "all", msgID)
	case data == "hk:v:apply:plan":
		b.answerBestEffort(botCtx, cb.ID, "Calculando plano…")
		b.handleApplyPlan(botCtx, msgID)
	case strings.HasPrefix(data, "hk:act:apply-d:"):
		sha := strings.TrimPrefix(data, "hk:act:apply-d:")
		b.answerBestEffort(botCtx, cb.ID, "Pedindo aprovação…")
		b.startApplyJob(botCtx, "apply Faixa D ("+sha+")",
			"🔐 <b>Aprovação Faixa D</b>\n"+tgSeparator+"\n\nEnviando o botão de confirmação ao chat do <b>bot aprovador</b>. Você tem 2 minutos para autorizar ou recusar lá.",
			sha, applyApprovalTimeout, b.cfg.Handlers.ApplyWithApproval)
	case strings.HasPrefix(data, "hk:act:apply:"):
		sha := strings.TrimPrefix(data, "hk:act:apply:")
		b.answerBestEffort(botCtx, cb.ID, "Aplicando origin/main…")
		b.startApplyExec(botCtx, sha)
	case data == "hk:w:top":
		b.answerBestEffort(botCtx, cb.ID, "Iniciando /work…")
		b.startWork(botCtx, WorkRequest{})
	case strings.HasPrefix(data, "hk:w:id:"):
		id := strings.TrimPrefix(data, "hk:w:id:")
		if ValidateDefectID(id) != nil {
			b.answerBestEffort(botCtx, cb.ID, "ID de defeito inválido.")
			return
		}
		b.answerBestEffort(botCtx, cb.ID, "Iniciando "+id+"…")
		b.startWork(botCtx, WorkRequest{DefectID: id})
	case data == "hk:act:autowork:on", data == "hk:act:autowork:off":
		mode := strings.TrimPrefix(data, "hk:act:autowork:")
		b.answerBestEffort(botCtx, cb.ID, "Auto-work: "+strings.ToUpper(mode))
		b.handleAutoWork(botCtx, mode, msgID)
	case data == "hk:act:autoapply:on", data == "hk:act:autoapply:off":
		mode := strings.TrimPrefix(data, "hk:act:autoapply:")
		b.answerBestEffort(botCtx, cb.ID, "Auto-apply: "+strings.ToUpper(mode))
		b.handleAutoApply(botCtx, mode, msgID)
	case data == "hk:act:cancel":
		b.answerBestEffort(botCtx, cb.ID, "Cancelando…")
		b.handleCancel(botCtx)
	default:
		b.answerBestEffort(botCtx, cb.ID, "Ação inválida.")
	}
}

func (b *Bot) handleStatus(botCtx context.Context, rawArgs string, editMsgID int64) {
	target := strings.ToLower(strings.TrimSpace(rawArgs))
	if target == "" {
		target = "all"
	}
	if target != "all" && target != "hub" && target != "spoke" {
		b.replyBestEffortKB(botCtx, "Uso: <code>/status [hub|spoke|all]</code>", navRowKB())
		return
	}
	ctx, cancel := context.WithTimeout(botCtx, statusTimeout)
	defer cancel()
	snap, err := b.cfg.Handlers.Status(ctx, target)
	if err != nil {
		b.editOrReply(botCtx, editMsgID, fmt.Sprintf("⚠️ <b>Status falhou</b>\n%s\n\n%s", tgSeparator, safeHTML(err.Error(), 600)), navRowKB())
		return
	}
	activeLabel, activeElapsed := b.activeSummary()
	body, kb := formatStatusView(target, snap, activeLabel, activeElapsed)
	b.editOrReply(botCtx, editMsgID, body, kb)
}

func (b *Bot) handleDefects(botCtx context.Context, rawArgs string, editMsgID int64) {
	trimmed := strings.ToLower(strings.TrimSpace(rawArgs))
	includeAll := false
	switch trimmed {
	case "":
	case "all", "--all":
		includeAll = true
	default:
		b.replyBestEffortKB(botCtx, "Uso: <code>/defects [all]</code>", navRowKB())
		return
	}
	ctx, cancel := context.WithTimeout(botCtx, defectsTimeout)
	defer cancel()
	defs, containers, err := b.cfg.Handlers.Defects(ctx, includeAll)
	if err != nil {
		b.editOrReply(botCtx, editMsgID, fmt.Sprintf("⚠️ <b>Falha ao ler defeitos</b>\n%s\n\n%s", tgSeparator, safeHTML(err.Error(), 600)), navRowKB())
		return
	}
	body, kb := formatDefectsView(defs, containers, includeAll)
	b.editOrReply(botCtx, editMsgID, body, kb)
}

func (b *Bot) startWork(botCtx context.Context, req WorkRequest) {
	if req.Model == "" && strings.TrimSpace(b.cfg.DefaultModel) != "" {
		req.Model = strings.TrimSpace(b.cfg.DefaultModel)
	}
	label := describeWorkRequest(req)

	b.mu.Lock()
	if b.active != nil {
		cur := b.active.label
		elapsed := b.now().Sub(b.active.startedAt).Round(time.Second)
		b.mu.Unlock()
		kb := InlineKeyboard{
			{
				{Text: "🛑 Cancelar /work", CallbackData: "hk:act:cancel"},
				{Text: "🩺 Status", CallbackData: "hk:v:status:all"},
			},
			{{Text: "⬅️ Painel", CallbackData: "hk:v:home"}},
		}
		b.replyBestEffortKB(botCtx, fmt.Sprintf(
			"⏳ Já existe uma execução em andamento (%s, %s).\nUse <code>/cancel</code> para interromper.",
			safeHTML(cur, 140), elapsed,
		), kb)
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

	startKB := InlineKeyboard{
		{
			{Text: "🛑 Cancelar", CallbackData: "hk:act:cancel"},
			{Text: "🩺 Status", CallbackData: "hk:v:status:all"},
		},
	}
	b.replyBestEffortKB(botCtx, fmt.Sprintf(
		"🚀 <b>Housekeeper · Iniciando</b>\n%s\n\n<b>Alvo:</b> %s\n<b>Modo:</b> PR-only (<code>--auto</code>, sem mutação ao vivo)",
		tgSeparator, safeHTML(label, 160),
	), startKB)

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
		prURL := extractFirstPRURL(outcome.OutputSummary)

		sendCtx, sendCancel := context.WithTimeout(context.Background(), sendTimeout)
		defer sendCancel()

		var kb InlineKeyboard
		if prURL != "" {
			kb = append(kb, []InlineButton{{Text: "🔀 Abrir Pull Request", URL: prURL}})
			kb = append(kb, []InlineButton{{Text: "🚀 Aplicar após merge", CallbackData: "hk:v:apply:plan"}})
		}
		kb = append(kb, []InlineButton{
			{Text: "🩺 Status", CallbackData: "hk:v:status:all"},
			{Text: "📋 Defeitos", CallbackData: "hk:v:defects:open"},
			{Text: "⬅️ Painel", CallbackData: "hk:v:home"},
		})

		var htmlMsg string
		switch {
		case runErr == nil:
			var sb strings.Builder
			fmt.Fprintf(&sb, "✅ <b>Housekeeper — Execução concluída</b> · %s\n%s", safeHTML(title, 180), tgSeparator)
			if summary != "" {
				sb.WriteString("\n\n")
				sb.WriteString(safeHTML(tailRunes(summary, 1500), 1500))
			}
			if prURL != "" {
				fmt.Fprintf(&sb, "\n\n🔗 <a href=\"%s\">Abrir Pull Request</a>", html.EscapeString(prURL))
			}
			sb.WriteString("\n\n<i>O Housekeeper não aprova nem faz merge de PRs; revise antes de aprovar.</i>")
			htmlMsg = sb.String()
		case errors.Is(runErr, context.Canceled) && botCtx.Err() == nil:
			htmlMsg = fmt.Sprintf("🛑 <b>Housekeeper — Cancelado</b> · %s\n%s", safeHTML(title, 180), tgSeparator)
		case errors.Is(runErr, context.DeadlineExceeded):
			var sb strings.Builder
			fmt.Fprintf(&sb, "⚠️ <b>Housekeeper — Timeout</b> · %s\n%s", safeHTML(title, 180), tgSeparator)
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
		if err := SendTelegramHTMLWithKeyboard(sendCtx, b.client, b.apiBase, b.cfg.Creds, clip(htmlMsg, maxTelegramHTML), kb); err != nil {
			b.logf("housekeeper bot: failed to send /work result: %v", err)
		}
	}()
}

func (b *Bot) handleApplyPlan(botCtx context.Context, editMsgID int64) {
	if b.cfg.Handlers.ApplyPlan == nil {
		b.editOrReply(botCtx, editMsgID, "ℹ️ Recurso <code>/apply</code> não configurado neste processo.", navRowKB())
		return
	}
	ctx, cancel := context.WithTimeout(botCtx, defaultApplyTimeout)
	defer cancel()
	plan, err := b.cfg.Handlers.ApplyPlan(ctx)
	if err != nil {
		b.editOrReply(botCtx, editMsgID, fmt.Sprintf("⚠️ <b>Falha ao calcular plano /apply</b>\n%s\n\n%s", tgSeparator, safeHTML(err.Error(), 600)), navRowKB())
		return
	}
	body, kb := formatApplyPlanView(plan)
	b.editOrReply(botCtx, editMsgID, body, kb)
}

func (b *Bot) startApplyExec(botCtx context.Context, expectedShort string) {
	label := "apply origin/main"
	if expectedShort != "" {
		label = "apply origin/main (" + expectedShort + ")"
	}
	b.startApplyJob(botCtx, label, fmt.Sprintf(
		"🚀 <b>Housekeeper · Aplicando origin/main</b>\n%s\n\nVerificando e aplicando mudanças mergeadas no Hub (Faixas 0/A/B/C)...",
		tgSeparator,
	), expectedShort, defaultApplyTimeout, b.cfg.Handlers.ApplyExec)
}

// startApplyJob runs one apply-related handler under the single active-job lock.
func (b *Bot) startApplyJob(botCtx context.Context, label, intro, expectedShort string,
	timeout time.Duration, run func(context.Context, string) (ApplyPlan, error),
) {
	if run == nil {
		b.replyBestEffortKB(botCtx, "ℹ️ Recurso <code>/apply</code> não configurado neste processo.", navRowKB())
		return
	}
	b.mu.Lock()
	if b.active != nil {
		cur := b.active.label
		elapsed := b.now().Sub(b.active.startedAt).Round(time.Second)
		b.mu.Unlock()
		b.replyBestEffortKB(botCtx, fmt.Sprintf(
			"⏳ Já existe uma execução em andamento (%s, %s).\nAguarde finalizar ou use <code>/cancel</code>.",
			safeHTML(cur, 140), elapsed,
		), navRowKB())
		return
	}
	runCtx, cancel := context.WithTimeout(botCtx, timeout)
	job := &activeJob{label: label, startedAt: b.now(), cancel: cancel}
	b.active = job
	b.wg.Add(1)
	b.mu.Unlock()

	b.replyBestEffortKB(botCtx, intro, navRowKB())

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
		res, runErr := run(runCtx, expectedShort)
		sendCtx, sendCancel := context.WithTimeout(context.Background(), sendTimeout)
		defer sendCancel()
		var msg string
		var kb InlineKeyboard
		if runErr != nil {
			msg = fmt.Sprintf("⚠️ <b>Housekeeper /apply falhou</b>\n%s\n\n%s", tgSeparator, safeHTML(runErr.Error(), 900))
			kb = navRowKB()
		} else {
			msg, kb = formatApplyResultView(res)
		}
		if err := SendTelegramHTMLWithKeyboard(sendCtx, b.client, b.apiBase, b.cfg.Creds, clip(msg, maxTelegramHTML), kb); err != nil {
			b.logf("housekeeper bot: failed to send /apply result: %v", err)
		}
	}()
}

func formatApplyPlanView(p ApplyPlan) (string, InlineKeyboard) {
	var b strings.Builder
	short := shortSHA(p.TargetRevision)
	switch p.Status {
	case "up-to-date":
		fmt.Fprintf(&b, "✅ <b>Hub atualizado</b>\n%s\n\nO Hub já está em <code>origin/main</code> (<code>%s</code>).", tgSeparator, html.EscapeString(short))
	case "waiting_ci":
		appendWaitingCIHTML(&b, p)
	case "approval_required":
		appendApprovalRequiredHTML(&b, p)
	case "blocked":
		fmt.Fprintf(&b, "🛑 <b>Apply bloqueado (Faixa E · Secrets/Auth/Workstation)</b>\n%s\n\n<code>%s</code> → <code>%s</code> (%d arquivo(s))", tgSeparator, html.EscapeString(shortSHA(p.CurrentRevision)), html.EscapeString(short), len(p.ChangedFiles))
		appendApplyTiersHTML(&b, p)
		b.WriteString("\n\n<i>Execute na workstation conforme os motivos acima (SOPS/secrets/setup).</i>")
	default:
		fmt.Fprintf(&b, "🚀 <b>Plano de Apply</b>\n%s\n\n<code>%s</code> → <code>%s</code> (%d arquivo(s))", tgSeparator, html.EscapeString(shortSHA(p.CurrentRevision)), html.EscapeString(short), len(p.ChangedFiles))
		appendApplyTiersHTML(&b, p)
		if len(p.ActionsPlanned) > 0 {
			b.WriteString("\n\n<b>Ações planejadas:</b>")
			for _, a := range p.ActionsPlanned {
				fmt.Fprintf(&b, "\n• %s", safeHTML(a, 160))
			}
		}
	}
	var kb InlineKeyboard
	if p.Status == "planned" && p.RequiresOperatorApproval {
		b.WriteString("\n\n" + operatorCommandHTML)
	}
	if p.Status == "planned" && !p.RequiresOperatorApproval && short != "" && len("hk:act:apply:"+short) <= 64 {
		kb = append(kb, []InlineButton{{Text: "✅ Confirmar Apply (" + short + ")", CallbackData: "hk:act:apply:" + short}})
	}
	if p.Status == "planned" && len(p.TierDFiles) > 0 && short != "" {
		kb = append(kb, requestApprovalRow(short))
	}
	if p.Status == "waiting_ci" {
		kb = append(kb, waitingCIRow)
	}
	kb = append(kb, []InlineButton{
		{Text: "🔄 Recalcular", CallbackData: "hk:v:apply:plan"},
		{Text: "🩺 Status", CallbackData: "hk:v:status:all"},
		{Text: "⬅️ Painel", CallbackData: "hk:v:home"},
	})
	return clip(b.String(), maxTelegramHTML), kb
}

func formatApplyResultView(p ApplyPlan) (string, InlineKeyboard) {
	var b strings.Builder
	switch p.Status {
	case "applied":
		icon := "✅"
		if !p.HealthOK {
			icon = "⚠️"
		}
		fmt.Fprintf(&b, "%s <b>Apply concluído</b>\n%s\n\n<code>%s</code> → <code>%s</code> · Saúde Hub: <code>%t</code>", icon, tgSeparator, html.EscapeString(shortSHA(p.CurrentRevision)), html.EscapeString(shortSHA(p.TargetRevision)), p.HealthOK)
		if len(p.ActionsExecuted) > 0 {
			b.WriteString("\n\n<b>Executado:</b>")
			for _, a := range p.ActionsExecuted {
				fmt.Fprintf(&b, "\n• %s", safeHTML(a, 160))
			}
		}
		if p.BotRestartScheduled {
			b.WriteString("\n\n🔄 Bot reiniciará em ~3s com a nova versão.")
		}
	case "up-to-date":
		fmt.Fprintf(&b, "✅ <b>Hub já atualizado</b>\n%s\n\n<code>%s</code>", tgSeparator, html.EscapeString(shortSHA(p.TargetRevision)))
	case "cooldown":
		fmt.Fprintf(&b, "⏳ <b>Cooldown ativo</b>\n%s\n\n%s", tgSeparator, safeHTML(p.Detail, 300))
	case "blocked":
		fmt.Fprintf(&b, "🛑 <b>Apply bloqueado (Faixa E · Secrets/Auth/Workstation)</b>\n%s\n\n%s", tgSeparator, safeHTML(p.Detail, 300))
		appendApplyTiersHTML(&b, p)
	case "waiting_ci":
		appendWaitingCIHTML(&b, p)
	case "approval_required":
		appendApprovalRequiredHTML(&b, p)
	case "denied":
		fmt.Fprintf(&b, "❌ <b>Faixa D recusada</b>\n%s\n\nNada foi modificado.", tgSeparator)
	case "approval_expired":
		fmt.Fprintf(&b, "⌛ <b>Aprovação expirada</b>\n%s\n\nNinguém respondeu no bot aprovador em 2 minutos. Nada foi modificado.", tgSeparator)
	default:
		fmt.Fprintf(&b, "ℹ️ <b>Apply: %s</b>\n%s\n\n%s", safeHTML(p.Status, 40), tgSeparator, safeHTML(p.Detail, 400))
	}
	kb := InlineKeyboard{
		{
			{Text: "🩺 Status", CallbackData: "hk:v:status:all"},
			{Text: "📋 Defeitos", CallbackData: "hk:v:defects:open"},
			{Text: "⬅️ Painel", CallbackData: "hk:v:home"},
		},
	}
	if slices.Contains([]string{"approval_required", "approval_expired", "denied"}, p.Status) && len(p.TierDFiles) > 0 {
		kb = append(InlineKeyboard{requestApprovalRow(shortSHA(p.TargetRevision))}, kb...)
	}
	if p.Status == "waiting_ci" {
		kb = append(InlineKeyboard{waitingCIRow}, kb...)
	}
	return clip(b.String(), maxTelegramHTML), kb
}

const operatorCommandHTML = "🔐 A Faixa D exige o operador: peça aprovação pelo telefone ou rode <code>aitown housekeeper apply</code> na workstation."

func requestApprovalRow(short string) []InlineButton {
	return []InlineButton{{Text: "🔐 Aprovar Faixa D (" + short + ")", CallbackData: "hk:act:apply-d:" + short}}
}

var waitingCIRow = []InlineButton{{Text: "🔄 Verificar CI", CallbackData: "hk:v:apply:plan"}}

func appendWaitingCIHTML(b *strings.Builder, p ApplyPlan) {
	fmt.Fprintf(b, "⏳ <b>Aguardando CI (hub-images.yml)</b>\n%s\n\n<code>%s</code> · imagens ainda não publicadas:", tgSeparator, html.EscapeString(shortSHA(p.TargetRevision)))
	for _, m := range p.MissingImages {
		fmt.Fprintf(b, "\n• <code>%s</code>", safeHTML(m, 80))
	}
}

func appendApprovalRequiredHTML(b *strings.Builder, p ApplyPlan) {
	fmt.Fprintf(b, "🔐 <b>Operador necessário</b>\n%s\n\nNada foi modificado em <code>%s</code>.", tgSeparator, html.EscapeString(shortSHA(p.TargetRevision)))
	appendApplyTiersHTML(b, p)
	b.WriteString("\n\n" + operatorCommandHTML)
}

func appendApplyTiersHTML(b *strings.Builder, p ApplyPlan) {
	if p.FactoryChanged {
		b.WriteString("\n• <b>Faixa A:</b> Factory runtime (<code>hermes-bootstrap</code> + <code>hermes</code>)")
	}
	if len(p.HubConfigServices) > 0 {
		fmt.Fprintf(b, "\n• <b>Faixa B:</b> %s", safeHTML(strings.Join(p.HubConfigServices, ", "), 160))
	}
	if p.HubOpsChanged {
		b.WriteString("\n• <b>Faixa C:</b> Hub ops / CLI / Housekeeper (<code>ansible hub_ops</code> + restart do bot)")
	}
	if len(p.SyncOnlyFiles) > 0 {
		fmt.Fprintf(b, "\n• <b>Faixa 0:</b> %d arquivo(s) sync-only", len(p.SyncOnlyFiles))
	}
	appendFileListHTML(b, "Faixa D (Infra / Supply-chain · requer operador)", p.TierDFiles)
	appendFileListHTML(b, "Faixa E (Bloqueado · Secrets/Auth/Workstation)", p.BlockedFiles)
	for _, r := range p.BlockedReasons {
		fmt.Fprintf(b, "\n\n⚠️ %s", safeHTML(r, 240))
	}
}

func appendFileListHTML(b *strings.Builder, title string, files []string) {
	if len(files) == 0 {
		return
	}
	const limit = 8
	fmt.Fprintf(b, "\n\n<b>%s:</b>", title)
	for _, f := range files[:min(len(files), limit)] {
		fmt.Fprintf(b, "\n- <code>%s</code>", safeHTML(f, 120))
	}
	if len(files) > limit {
		fmt.Fprintf(b, "\n- <i>…e mais %d</i>", len(files)-limit)
	}
}

func (b *Bot) handleCancel(botCtx context.Context) {
	b.mu.Lock()
	job := b.active
	b.mu.Unlock()
	if job == nil {
		b.replyBestEffortKB(botCtx, "ℹ️ Nenhuma execução <code>/work</code> em andamento.", navRowKB())
		return
	}
	job.cancel()
	b.replyBestEffortKB(botCtx, fmt.Sprintf("🛑 Cancelando execução: %s", safeHTML(job.label, 160)), navRowKB())
}

func (b *Bot) handleNotify(botCtx context.Context, rawArgs string) {
	msg, err := ParseNotifyArgs(rawArgs)
	if err != nil {
		b.replyBestEffortKB(botCtx, fmt.Sprintf(
			"⚠️ %s\n\nExemplos:\n<code>/notify problem Hub caiu | aitown-caddy parado</code>\n<code>/notify --event pr --title \"Fix\" --body \"OK\" --pr \"https://...\"</code>",
			safeHTML(err.Error(), 300),
		), navRowKB())
		return
	}
	var kb InlineKeyboard
	if pr := strings.TrimSpace(msg.PRURL); pr != "" && validPRURL(pr) {
		kb = InlineKeyboard{{{Text: "🔀 Abrir Pull Request", URL: pr}}}
	}
	b.replyBestEffortKB(botCtx, FormatTelegramHTML(msg), kb)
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

func (b *Bot) replyBestEffortKB(ctx context.Context, htmlText string, kb InlineKeyboard) {
	rctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	if err := SendTelegramHTMLWithKeyboard(rctx, b.client, b.apiBase, b.cfg.Creds, clip(htmlText, maxTelegramHTML), kb); err != nil && ctx.Err() == nil {
		b.logf("housekeeper bot: sendMessage failed: %v", err)
	}
}

func (b *Bot) editOrReply(ctx context.Context, editMsgID int64, htmlText string, kb InlineKeyboard) {
	if editMsgID > 0 {
		rctx, cancel := context.WithTimeout(ctx, sendTimeout)
		err := EditTelegramHTMLWithKeyboard(rctx, b.client, b.apiBase, b.cfg.Creds, editMsgID, clip(htmlText, maxTelegramHTML), kb)
		cancel()
		if err == nil {
			return
		}
		if ctx.Err() != nil {
			return
		}
		b.logf("housekeeper bot: editMessageText fallback to sendMessage: %v", err)
	}
	b.replyBestEffortKB(ctx, htmlText, kb)
}

func (b *Bot) answerBestEffort(ctx context.Context, callbackID, toast string) {
	rctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	if err := AnswerCallbackQuery(rctx, b.client, b.apiBase, b.cfg.Creds, callbackID, toast); err != nil && ctx.Err() == nil {
		b.logf("housekeeper bot: answerCallbackQuery failed: %v", err)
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

func extractFirstPRURL(text string) string {
	cand := strings.TrimRight(prURLInTextRE.FindString(text), ".,;:`)]")
	if cand != "" && validPRURL(cand) {
		return cand
	}
	return ""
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

func navRowKB() InlineKeyboard {
	return InlineKeyboard{{{Text: "⬅️ Painel", CallbackData: "hk:v:home"}}}
}

func statusBadge(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "triage":
		return "🟡 TRIAGE"
	case "todo":
		return "🔵 TODO"
	case "ready":
		return "🟣 READY"
	case "running":
		return "⚙️ RUNNING"
	case "review":
		return "🔎 REVIEW"
	case "blocked":
		return "🔒 BLOCKED"
	case "done":
		return "✅ DONE"
	case "archived":
		return "📦 ARCHIVED"
	default:
		return safeHTML(strings.ToUpper(status), 24)
	}
}

func formatHomeView(activeLabel string, activeElapsed time.Duration) (string, InlineKeyboard) {
	lines := []string{
		"🛠️ <b>AI Town Housekeeper</b>",
		tgSeparator,
	}
	var kb InlineKeyboard
	if activeLabel != "" {
		lines = append(lines,
			fmt.Sprintf("⚡ <b>Worker:</b> ⚙️ Ativo — %s (<code>%s</code>)", safeHTML(activeLabel, 120), activeElapsed),
			"",
			"Use os botões abaixo para acompanhar ou interromper a execução atual.",
		)
		kb = InlineKeyboard{
			{
				{Text: "🩺 Status", CallbackData: "hk:v:status:all"},
				{Text: "📋 Defeitos", CallbackData: "hk:v:defects:open"},
			},
			{
				{Text: "🛑 Cancelar /work", CallbackData: "hk:act:cancel"},
				{Text: "🔄 Atualizar", CallbackData: "hk:v:home"},
			},
		}
	} else {
		lines = append(lines,
			"⚡ <b>Worker:</b> 💤 Ocioso · <b>Modo:</b> PR-only (<code>--auto</code>)",
			"",
			"Escolha uma ação abaixo ou envie um comando (<code>/status</code>, <code>/defects</code>, <code>/work</code>, <code>/help</code>).",
		)
		kb = InlineKeyboard{
			{
				{Text: "🩺 Status", CallbackData: "hk:v:status:all"},
				{Text: "📋 Defeitos", CallbackData: "hk:v:defects:open"},
			},
			{
				{Text: "🔧 Trabalhar Top Defeito", CallbackData: "hk:w:top"},
				{Text: "🚀 Aplicar main", CallbackData: "hk:v:apply:plan"},
			},
			{
				{Text: "❓ Ajuda", CallbackData: "hk:v:help"},
			},
		}
	}
	return strings.Join(lines, "\n"), kb
}

func formatHelpView() (string, InlineKeyboard) {
	text := strings.Join([]string{
		"🔧 <b>Housekeeper Bot (Orca + omp)</b>",
		tgSeparator,
		"",
		"<code>/start</code> — abrir painel interativo com botões",
		"<code>/status [hub|spoke|all]</code> — saúde do Hub/Spoke e containers",
		"<code>/defects [all]</code> — defeitos do Kanban da fábrica no Hub",
		"<code>/work [id | problema] [--model m]</code> — diagnóstico/fix em modo <code>--auto</code> (somente PR)",
		"<code>/apply [plan|--yes]</code> — aplicar mudanças mergeadas de <code>origin/main</code> no Hub (Faixas 0/A/B/C; D pelo operador)",
		"<code>/cancel</code> — cancelar execução <code>/work</code> em andamento",
		"<code>/autowork [on|off|status]</code> — iniciar <code>/work</code> (PR-only) sozinho para novos defeitos",
		"<code>/autoapply [on|off|status]</code> — aplicar releases mergeadas sozinho (Faixa D pede 1 toque no aprovador)",
		"<code>/notify &lt;event&gt; &lt;título&gt; [| corpo [| pr_url]]</code> — enviar notificação redigida",
		"<code>/help</code> — mostrar esta ajuda",
		"",
		"<i>Nota: /work nunca muta VPS ao vivo e nunca aprova ou faz merge de PRs.</i>",
	}, "\n")
	kb := InlineKeyboard{
		{
			{Text: "🩺 Status", CallbackData: "hk:v:status:all"},
			{Text: "📋 Defeitos", CallbackData: "hk:v:defects:open"},
			{Text: "⬅️ Painel", CallbackData: "hk:v:home"},
		},
	}
	return text, kb
}

func formatStatusView(target string, snap StatusSnapshot, activeLabel string, activeElapsed time.Duration) (string, InlineKeyboard) {
	var b strings.Builder
	if snap.Report.Healthy {
		fmt.Fprintf(&b, "🟢 <b>Housekeeper Status (%s): Saudável</b>", html.EscapeString(target))
	} else {
		fmt.Fprintf(&b, "🔴 <b>Housekeeper Status (%s): Degradado</b>", html.EscapeString(target))
	}
	b.WriteByte('\n')
	b.WriteString(tgSeparator)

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
	b.WriteByte('\n')
	for _, t := range order {
		if c, ok := byTarget[t]; ok {
			fmt.Fprintf(&b, "\n• <b>%s</b>: <code>%d/%d</code> probes OK", t, c.ok, c.total)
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
		fmt.Fprintf(&b, "\n• Containers do Hub: <code>%d/%d</code> running", len(snap.Containers), len(snap.Containers))
	}

	if activeLabel != "" {
		fmt.Fprintf(&b, "\n\n⏳ <b>/work ativo:</b> %s (<code>%s</code>)", safeHTML(activeLabel, 120), activeElapsed)
	}

	kb := InlineKeyboard{
		{
			{Text: "🖥️ Hub", CallbackData: "hk:v:status:hub"},
			{Text: "☸️ Spoke", CallbackData: "hk:v:status:spoke"},
			{Text: "🌐 Tudo", CallbackData: "hk:v:status:all"},
		},
		{
			{Text: "📋 Defeitos", CallbackData: "hk:v:defects:open"},
			{Text: "🔄 Atualizar", CallbackData: "hk:v:status:" + target},
			{Text: "⬅️ Painel", CallbackData: "hk:v:home"},
		},
	}
	if activeLabel != "" {
		kb = append(kb, []InlineButton{{Text: "🛑 Cancelar /work", CallbackData: "hk:act:cancel"}})
	}
	return clip(b.String(), maxTelegramHTML), kb
}

func formatDefectsView(defs []Defect, containers []ContainerStatus, includeAll bool) (string, InlineKeyboard) {
	var b strings.Builder
	scope := "abertos"
	if includeAll {
		scope = "todos"
	}
	fmt.Fprintf(&b, "📋 <b>Defeitos da fábrica (%s): %d</b>\n%s", scope, len(defs), tgSeparator)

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

	var kb InlineKeyboard
	if len(defs) == 0 {
		b.WriteString("\n\n✅ Nenhum card de defeito encontrado.")
	} else {
		limit := len(defs)
		if limit > maxDefectList {
			limit = maxDefectList
		}
		b.WriteByte('\n')
		for _, d := range defs[:limit] {
			fmt.Fprintf(&b, "\n• <b>P%d</b> %s <code>%s</code>\n  %s",
				d.Priority,
				statusBadge(d.Status),
				html.EscapeString(d.ID),
				safeHTML(d.Title, 140),
			)
		}
		if len(defs) > limit {
			fmt.Fprintf(&b, "\n\n<i>…e mais %d card(s).</i>", len(defs)-limit)
		}
		b.WriteString("\n\nToque em um botão abaixo ou envie <code>/work &lt;id&gt;</code>.")

		// Attach quick-work buttons for up to 5 open defect cards.
		added := 0
		for _, d := range defs {
			if added >= maxDefectButtons {
				break
			}
			st := strings.ToLower(strings.TrimSpace(d.Status))
			if st == "done" || st == "archived" {
				continue
			}
			if ValidateDefectID(d.ID) != nil || len("hk:w:id:"+d.ID) > 64 {
				continue
			}
			kb = append(kb, []InlineButton{{Text: "🔧 Trabalhar " + d.ID, CallbackData: "hk:w:id:" + d.ID}})
			added++
		}
	}

	toggleBtn := InlineButton{Text: "📚 Ver Todos", CallbackData: "hk:v:defects:all"}
	refreshCB := "hk:v:defects:open"
	if includeAll {
		toggleBtn = InlineButton{Text: "📌 Só Abertos", CallbackData: "hk:v:defects:open"}
		refreshCB = "hk:v:defects:all"
	}
	kb = append(kb, []InlineButton{
		toggleBtn,
		{Text: "🔄 Atualizar", CallbackData: refreshCB},
		{Text: "⬅️ Painel", CallbackData: "hk:v:home"},
	})
	return clip(b.String(), maxTelegramHTML), kb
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
