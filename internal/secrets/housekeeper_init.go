package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/daviholandas/riseon.aitown/internal/housekeeperprotect"
	"gopkg.in/yaml.v3"
)

// Guided, idempotent setup of the Factory Housekeeper secrets (ADR-0013). RunHousekeeperInit generates the three
// machine tokens, verifies the dedicated Telegram bot and discovers the operator, verifies the forge credentials
// against GitHub, collects the dedicated MiniMax and Z.ai keys and the model chain, writes the five hub-housekeeper-* profiles and the Housekeeper keys
// of hub-core, and reports what only the operator can still do. It never prints a secret, never puts one in an
// error and never writes plaintext to disk: every profile is encrypted from memory by SOPS.

const (
	defaultTelegramAPI = "https://api.telegram.org"
	defaultGitHubAPI   = "https://api.github.com"

	// DefaultHousekeeperDiscoverTimeout bounds the wait for the operator's first message to the bot.
	DefaultHousekeeperDiscoverTimeout = 90 * time.Second

	housekeeperComposeProfile = "housekeeper"
	housekeeperDigestKey      = "AITOWN_HOUSEKEEPER_DIGEST"
	housekeeperHubDigestKey   = "AITOWN_HOUSEKEEPER_HUB_DIGEST"
	maxAPIResponseBytes       = 1 << 20
)

var housekeeperModelRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}/[A-Za-z0-9][A-Za-z0-9._:/-]{0,100}$`)

// HousekeeperInitOptions drives RunHousekeeperInit. Secret fields are values already collected by the caller from a
// stdin flag or an existing environment variable; whatever is empty is reused from the encrypted profiles or
// prompted on a TTY.
type HousekeeperInitOptions struct {
	Repo         string
	AgeRecipient string // needed only when a profile has to be created
	Rotate       bool   // regenerate agent, poller and writer tokens and rewrite every dependent profile

	// Replace* force a fresh prompt for a value that an existing profile already holds.
	ReplaceTelegram       bool
	ReplaceForgeToken     bool
	ReplaceForgeReadToken bool
	ReplaceMinimaxKey     bool
	ReplaceZaiKey         bool

	TelegramBotToken string
	TelegramAPIBase  string
	OperatorChatID   string
	OperatorUserID   string
	DiscoverTimeout  time.Duration

	ForgeRepo      string // <owner>/<repo>; defaults to the GitHub `origin` remote of Repo
	ForgeToken     string
	ForgeReadToken string
	SkipReadToken  bool
	GitHubAPIBase  string

	// MinimaxKey and ZaiKey are the dedicated provider keys; each may stay empty when the operator has one provider
	// only, but the model chain then fails validation because a fallback needs the other provider's key.
	MinimaxKey string
	ZaiKey     string
	// Model and FallbackModel are <provider>/<model> selectors on minimax-code and zai, on different providers.
	// Empty values keep what hub-core holds, or default to DefaultHousekeeperModel / DefaultHousekeeperFallbackModel.
	Model         string
	FallbackModel string

	DigestsRunID string

	HTTPClient *http.Client
	Prompt     PromptIO
	RunSops    CommandRunner
	RunDigests CommandRunner
	RunGit     CommandRunner
	// RunOmp runs `omp models <provider> --json` for the best-effort catalog check; nil skips the check.
	RunOmp CommandRunner
}

// HousekeeperInitReport never carries a secret, token digest or identifier of the operator.
type HousekeeperInitReport struct {
	Status                string            `json:"status"`   // ready | pending-images
	Tokens                map[string]string `json:"tokens"`   // agent|poller|writer -> created | reused | rotated
	Profiles              map[string]string `json:"profiles"` // created | updated | unchanged
	HubCore               string            `json:"hub_core"` // updated | unchanged
	TelegramBot           string            `json:"telegram_bot"`
	OperatorDiscovered    bool              `json:"operator_discovered"`
	ForgeRepo             string            `json:"forge_repo"`
	ForgeReadToken        string            `json:"forge_read_token"` // configured | skipped
	Model                 string            `json:"model"`
	FallbackModel         string            `json:"fallback_model"`
	HousekeeperImages     string            `json:"housekeeper_images"` // published | pending
	ComposeProfileEnabled bool              `json:"compose_profile_enabled"`
	ManualRemainder       []string          `json:"manual_remainder"`
	Warnings              []string          `json:"warnings"`
}

// SpendLimitReminder is the one manual step no tool can verify; it is reported once per provider key.
func SpendLimitReminder(providerLabel string) string {
	return "Set a hard spend limit on the dedicated Housekeeper " + providerLabel + " key at the provider (it cannot be verified from here)."
}

type hkInit struct {
	opts     HousekeeperInitOptions
	rep      HousekeeperInitReport
	tg, gh   string
	hc       *http.Client
	profiles map[string]Profile
	existing map[string]map[string]string // validated plaintext of the housekeeper profiles that already exist
	dataKeys map[string][]string          // legacy base64 `data` keys of an existing encrypted profile
	hermesGW map[string]string            // hub-credential-gateway plaintext, nil when absent
	core     map[string]string
	coreProf Profile
	coreData []string
}

// RunHousekeeperInit performs the guided setup. It is safe to rerun: existing tokens and credentials are reused
// unless Rotate or a Replace option says otherwise, and a profile whose content did not change is not rewritten.
func RunHousekeeperInit(ctx context.Context, opts HousekeeperInitOptions) (HousekeeperInitReport, error) {
	r := &hkInit{
		opts: opts,
		rep: HousekeeperInitReport{
			Tokens: map[string]string{}, Profiles: map[string]string{},
			ManualRemainder: []string{}, Warnings: []string{},
		},
		profiles: map[string]Profile{}, existing: map[string]map[string]string{}, dataKeys: map[string][]string{},
	}
	if err := r.run(ctx); err != nil {
		return r.rep, err
	}
	return r.rep, nil
}

func (r *hkInit) say(format string, args ...any) {
	if r.opts.Prompt != nil {
		r.opts.Prompt.Printf(format, args...)
	}
}

func (r *hkInit) canPrompt() bool { return r.opts.Prompt != nil && r.opts.Prompt.IsTTY() }

func (r *hkInit) warn(msg string) {
	r.rep.Warnings = append(r.rep.Warnings, msg)
	r.say("Warning: %s\n", msg)
}

func (r *hkInit) run(ctx context.Context) error {
	o := &r.opts
	var err error
	if r.tg, err = checkAPIBase(o.TelegramAPIBase, defaultTelegramAPI, "Telegram API base"); err != nil {
		return err
	}
	if r.gh, err = checkAPIBase(o.GitHubAPIBase, defaultGitHubAPI, "GitHub API base"); err != nil {
		return err
	}
	r.hc = noRedirectClient(o.HTTPClient)
	if o.DiscoverTimeout <= 0 {
		o.DiscoverTimeout = DefaultHousekeeperDiscoverTimeout
	}
	if err := r.load(ctx); err != nil {
		return err
	}

	tokens, err := r.machineTokens()
	if err != nil {
		return err
	}
	botToken, chatID, userIDs, apiUserIDs, err := r.telegram(ctx)
	if err != nil {
		return err
	}
	repo, err := r.forgeRepo(ctx)
	if err != nil {
		return err
	}
	pushToken, readToken, err := r.forge(ctx, repo)
	if err != nil {
		return err
	}
	providerKeys, err := r.providerKeys()
	if err != nil {
		return err
	}
	model, fallback, err := r.models(ctx, providerKeys)
	if err != nil {
		return err
	}
	for _, p := range housekeeperProviders {
		if _, ok := providerKeys[p.keyName]; ok {
			reminder := SpendLimitReminder(p.label)
			r.say("Reminder: %s\n", reminder)
			r.rep.ManualRemainder = append(r.rep.ManualRemainder, reminder)
		}
	}

	desired := map[string]map[string]string{
		HousekeeperGatewayProfile: providerKeys,
		HousekeeperAgentProfile:   {"HOUSEKEEPER_AGENT_TOKEN": tokens["agent"], "HOUSEKEEPER_FORGE_TOKEN": pushToken},
		HousekeeperPollerProfile: {
			"TELEGRAM_BOT_TOKEN": botToken, "TELEGRAM_OPERATOR_CHAT_ID": chatID,
			"TELEGRAM_OPERATOR_USER_IDS": userIDs, "HOUSEKEEPER_POLLER_TOKEN": tokens["poller"],
		},
		HousekeeperWriterProfile: {"HOUSEKEEPER_WRITER_TOKEN": tokens["writer"]},
	}
	api := map[string]string{}
	for k, v := range r.existing[HousekeeperAPIProfile] { // keep the operator's optional caps
		api[k] = v
	}
	delete(api, "HOUSEKEEPER_FORGE_REPO")
	delete(api, "HOUSEKEEPER_FORGE_READ_TOKEN")
	api["HOUSEKEEPER_AGENT_TOKEN_SHA256"] = HousekeeperTokenDigest(tokens["agent"])
	api["HOUSEKEEPER_POLLER_TOKEN_SHA256"] = HousekeeperTokenDigest(tokens["poller"])
	api["HOUSEKEEPER_WRITER_TOKEN_SHA256"] = HousekeeperTokenDigest(tokens["writer"])
	api["HOUSEKEEPER_OPERATOR_USER_IDS"] = apiUserIDs
	if readToken != "" {
		api["HOUSEKEEPER_FORGE_REPO"], api["HOUSEKEEPER_FORGE_READ_TOKEN"] = repo, readToken
		r.rep.ForgeReadToken = "configured"
	} else {
		r.rep.ForgeReadToken = "skipped"
		r.warn("no read-only forge token: closures that depend on a merged pull request cannot be verified and are handed off to the operator")
	}
	desired[HousekeeperAPIProfile] = api

	// Validate the whole set exactly as import-file and apply will, before anything is written.
	checked := map[string]map[string]string{}
	for name, vals := range desired {
		v, err := ValidateHousekeeperProfile(name, string(housekeeperManifest(name, vals)))
		if err != nil {
			return err
		}
		checked[name] = v
	}
	if r.hermesGW != nil {
		checked[CredentialGatewayProfile] = r.hermesGW
	}
	if err := checkHousekeeperConsistency(checked); err != nil {
		return err
	}

	core, err := r.hubCoreKeys(ctx, model, fallback, repo)
	if err != nil {
		return err
	}

	// Write order: leaf profiles first, the API (digests) last, hub-core at the very end. Every rerun recomputes the
	// digests from the tokens the leaf profiles hold, so an interrupted run converges on the next one.
	for _, name := range []string{HousekeeperGatewayProfile, HousekeeperAgentProfile, HousekeeperPollerProfile, HousekeeperWriterProfile, HousekeeperAPIProfile} {
		if err := r.writeProfile(ctx, name, desired[name]); err != nil {
			return err
		}
	}
	if reflect.DeepEqual(core, r.core) {
		r.rep.HubCore = "unchanged"
	} else {
		if err := updateEncryptedStringData(ctx, o.RunSops, r.coreProf.FilePath, core, r.coreData...); err != nil {
			return err
		}
		r.rep.HubCore = "updated"
	}
	// Prove the on-disk result is what apply will accept.
	if _, err := decryptHousekeeperProfiles(ctx, o.RunSops, "hub", o.Repo); err != nil {
		return fmt.Errorf("the written Housekeeper profiles do not validate together: %w", err)
	}
	r.rep.ForgeRepo, r.rep.Model, r.rep.FallbackModel = repo, model, fallback
	if r.rep.Status == "" {
		r.rep.Status = "ready"
	}
	return nil
}

// load reads hub-core, the credential gateway (for the bot comparison) and every existing housekeeper profile.
func (r *hkInit) load(ctx context.Context) error {
	o := &r.opts
	var err error
	if r.coreProf, err = FindProfile(o.Repo, "hub-core"); err != nil {
		return err
	}
	text, err := decryptExisting(ctx, o.RunSops, r.coreProf, "run `aitown configure secrets init` first")
	if err != nil {
		return err
	}
	if r.core, err = hubEnvMap(text); err != nil || r.core == nil {
		return errors.New("hub-core is not a Secret manifest with stringData")
	}
	r.coreData = encryptedDataKeys(r.coreProf.FilePath)

	if gw, err := FindProfile(o.Repo, CredentialGatewayProfile); err == nil {
		if text, err := decryptExisting(ctx, o.RunSops, gw, ""); err == nil {
			if r.hermesGW, err = hubEnvMap(text); err != nil {
				return fmt.Errorf("%s: %w", CredentialGatewayProfile, err)
			}
		} else if !errors.Is(err, errProfileMissing) {
			return err
		}
	}

	missing := false
	for _, listed := range housekeeperCatalog(o.Repo) {
		prof, _ := FindProfile(o.Repo, listed.Name)
		r.profiles[prof.Name] = prof
		text, err := decryptExisting(ctx, o.RunSops, prof, "")
		if errors.Is(err, errProfileMissing) {
			missing = true
			continue
		}
		if err != nil {
			return err
		}
		vals, err := ValidateHousekeeperProfile(prof.Name, text)
		if err != nil {
			return fmt.Errorf("existing profile is invalid (repair or delete %s, then rerun): %w", prof.FilePath, err)
		}
		r.existing[prof.Name] = vals
		r.dataKeys[prof.Name] = encryptedDataKeys(prof.FilePath)
	}
	if missing && !strings.HasPrefix(strings.TrimSpace(o.AgeRecipient), "age1") {
		return errors.New("an age public recipient is required to create the missing profiles (pass --age or set SOPS_AGE_RECIPIENTS)")
	}
	return nil
}

var errProfileMissing = errors.New("profile missing")

func decryptExisting(ctx context.Context, run CommandRunner, prof Profile, hint string) (string, error) {
	if _, err := os.Stat(prof.FilePath); err != nil {
		if hint != "" {
			return "", fmt.Errorf("profile %s is missing: %s", prof.Name, hint)
		}
		return "", errProfileMissing
	}
	text, err := Decrypt(ctx, run, prof.FilePath)
	if err != nil {
		return "", fmt.Errorf("cannot decrypt %s", prof.Name)
	}
	return text, nil
}

func (r *hkInit) machineTokens() (map[string]string, error) {
	roles := []struct{ role, profile, key string }{
		{"agent", HousekeeperAgentProfile, "HOUSEKEEPER_AGENT_TOKEN"},
		{"poller", HousekeeperPollerProfile, "HOUSEKEEPER_POLLER_TOKEN"},
		{"writer", HousekeeperWriterProfile, "HOUSEKEEPER_WRITER_TOKEN"},
	}
	out := map[string]string{}
	for _, x := range roles {
		if tok := r.existing[x.profile][x.key]; tok != "" && !r.opts.Rotate {
			out[x.role], r.rep.Tokens[x.role] = tok, "reused"
			continue
		}
		tok, err := randomSecretHex(32)
		if err != nil {
			return nil, err
		}
		out[x.role] = tok
		r.rep.Tokens[x.role] = "created"
		if r.opts.Rotate && r.existing[x.profile][x.key] != "" {
			r.rep.Tokens[x.role] = "rotated"
		}
	}
	if out["agent"] == out["poller"] || out["agent"] == out["writer"] || out["poller"] == out["writer"] {
		return nil, errors.New("the three machine tokens must differ; rerun with --rotate")
	}
	return out, nil
}

// ---- Telegram ---------------------------------------------------------------------------------------------------

// telegram verifies the bot and returns the poller's chat id and operator ids and the API's operator ids.
func (r *hkInit) telegram(ctx context.Context) (token, chatID, pollerUsers, apiUsers string, err error) {
	o := &r.opts
	poller := r.existing[HousekeeperPollerProfile]
	token = strings.TrimSpace(o.TelegramBotToken)
	if token == "" && poller != nil && !o.ReplaceTelegram {
		token = poller["TELEGRAM_BOT_TOKEN"]
	}
	if token == "" {
		if !r.canPrompt() {
			return "", "", "", "", errors.New("the AITown Housekeeper bot token is required: run on a terminal, or pass --telegram-bot-token-stdin or --telegram-bot-token-env")
		}
		r.say("\n==> Telegram bot (manual: BotFather has no API)\n" +
			"  1. In Telegram open @BotFather and send /newbot.\n" +
			"  2. Name it \"AITown Housekeeper\" and pick any free username.\n" +
			"  3. Paste the token BotFather returns below. Use a dedicated bot: never the Hermes or Alertmanager bot.\n")
		if token, err = o.Prompt.ReadSecret("AITown Housekeeper bot token"); err != nil {
			return "", "", "", "", err
		}
		token = strings.TrimSpace(token)
	}
	if !telegramBot.MatchString(token) {
		return "", "", "", "", errors.New("the Telegram value is not a Bot API token (<id>:<secret>) from BotFather")
	}
	if gw := r.hermesGW["TELEGRAM_BOT_TOKEN"]; gw != "" && gw == token {
		return "", "", "", "", fmt.Errorf("this is the Hermes bot token held in %s: create a separate AITown Housekeeper bot in BotFather", CredentialGatewayProfile)
	}
	tg := &telegramAPI{base: r.tg, token: token, hc: r.hc}
	username, err := tg.getMe(ctx)
	if err != nil {
		return "", "", "", "", err
	}
	r.rep.TelegramBot = username
	r.say("Telegram bot verified: @%s\n", username)

	chat, user := strings.TrimSpace(o.OperatorChatID), strings.TrimSpace(o.OperatorUserID)
	switch {
	case chat != "" || user != "":
		if chat, user, err = normalizeOperator(chat, user); err != nil {
			return "", "", "", "", err
		}
		r.confirmOperator(ctx, tg, chat, username)
		return token, chat, user, user, nil
	case poller != nil && poller["TELEGRAM_BOT_TOKEN"] == token:
		api := r.existing[HousekeeperAPIProfile]["HOUSEKEEPER_OPERATOR_USER_IDS"]
		if api == "" {
			api = poller["TELEGRAM_OPERATOR_USER_IDS"]
		}
		return token, poller["TELEGRAM_OPERATOR_CHAT_ID"], poller["TELEGRAM_OPERATOR_USER_IDS"], api, nil
	}
	if !r.canPrompt() {
		return "", "", "", "", errors.New("the operator is unknown: run on a terminal to message the bot, or pass --operator-user-id (and --operator-chat-id)")
	}
	var hook struct {
		URL                string `json:"url"`
		PendingUpdateCount int    `json:"pending_update_count"`
	}
	if err := tg.call(ctx, "getWebhookInfo", nil, &hook); err == nil && hook.URL != "" {
		return "", "", "", "", fmt.Errorf("this bot has a webhook set, so Telegram will not deliver updates to getUpdates: remove it (deleteWebhook) or use a fresh bot from BotFather")
	}
	r.say("\nSend any message to @%s (https://t.me/%s) from your own Telegram account now, in a private chat, not a group (waiting up to %s)...\n", username, username, o.DiscoverTimeout.Round(time.Second))
	id, err := tg.discoverOperator(ctx, o.DiscoverTimeout, func(id int64, name string) (bool, error) {
		r.say("Received a private message from Telegram user id %d (first name %q).\n", id, name)
		ans, err := o.Prompt.ReadLine("Authorize this account as the Housekeeper operator? Type yes to confirm", "no")
		if err != nil {
			return false, err
		}
		return strings.EqualFold(strings.TrimSpace(ans), "yes") || strings.EqualFold(strings.TrimSpace(ans), "y"), nil
	})
	if err != nil {
		return "", "", "", "", err
	}
	r.rep.OperatorDiscovered = true
	s := strconv.FormatInt(id, 10)
	r.confirmOperator(ctx, tg, s, username)
	return token, s, s, s, nil
}

// confirmOperator sends one fixed message to the operator chat. It proves the bot can write there (a user must have
// started the bot first) and tells the operator that setup, not the running Housekeeper, sent it. A failure only
// warns: setup does not depend on it, and the bot cannot answer commands until the Hub profile is deployed.
func (r *hkInit) confirmOperator(ctx context.Context, tg *telegramAPI, chat, username string) {
	text := "AITown Housekeeper setup: this chat is now the operator. The bot answers commands only after the Hub " +
		"profile is deployed."
	if err := tg.call(ctx, "sendMessage", url.Values{"chat_id": {chat}, "text": {text}}, nil); err != nil {
		r.say("Warning: the bot could not message chat %s (%v). Open @%s in Telegram and press Start, then rerun.\n", chat, err, username)
		return
	}
	r.say("Confirmation message sent to the operator chat.\n")
}

// normalizeOperator completes the pair: a private chat id equals the user id, so either one implies the other.
func normalizeOperator(chat, user string) (string, string, error) {
	if user == "" {
		if !userIDRE.MatchString(chat) {
			return "", "", errors.New("a group chat id cannot identify the operator: pass --operator-user-id as well")
		}
		user = chat
	}
	if chat == "" {
		chat = user
	}
	if !chatIDRE.MatchString(chat) {
		return "", "", errors.New("the operator chat id must be numeric")
	}
	if err := checkUserIDs("operator user id", user); err != nil || strings.Contains(user, ",") {
		return "", "", errors.New("the operator user id must be one numeric Telegram user id")
	}
	return chat, user, nil
}

type telegramAPI struct {
	base, token string
	hc          *http.Client
}

type tgUpdate struct {
	UpdateID int64 `json:"update_id"`
	Message  *struct {
		Chat struct {
			ID   int64  `json:"id"`
			Type string `json:"type"`
		} `json:"chat"`
		From *struct {
			ID        int64  `json:"id"`
			IsBot     bool   `json:"is_bot"`
			FirstName string `json:"first_name"`
		} `json:"from"`
	} `json:"message"`
}

func (t *telegramAPI) call(ctx context.Context, method string, params url.Values, out any) error {
	u := t.base + "/bot" + t.token + "/" + method
	if len(params) > 0 {
		u += "?" + params.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return fmt.Errorf("telegram %s: invalid request", method)
	}
	body, status, err := doBounded(t.hc, req)
	if err != nil {
		return fmt.Errorf("telegram %s: %w", method, scrub(err, t.token))
	}
	var env struct {
		OK          bool            `json:"ok"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
	}
	if json.Unmarshal(body, &env) != nil {
		return fmt.Errorf("telegram %s: unexpected response (HTTP %d)", method, status)
	}
	if !env.OK {
		return fmt.Errorf("telegram %s refused (HTTP %d): %s", method, status, strings.ReplaceAll(env.Description, t.token, "***"))
	}
	if out == nil {
		return nil
	}
	if json.Unmarshal(env.Result, out) != nil {
		return fmt.Errorf("telegram %s: unexpected result", method)
	}
	return nil
}

func (t *telegramAPI) getMe(ctx context.Context) (string, error) {
	var me struct {
		IsBot    bool   `json:"is_bot"`
		Username string `json:"username"`
	}
	if err := t.call(ctx, "getMe", nil, &me); err != nil {
		return "", fmt.Errorf("the bot token was not accepted by Telegram: %w", err)
	}
	if !me.IsBot || me.Username == "" {
		return "", errors.New("the token does not belong to a Telegram bot")
	}
	return me.Username, nil
}

// discoverOperator long-polls getUpdates until confirm accepts the sender of a private message. Group chats,
// bots, channel posts and edits are ignored, and every update it looks at is acknowledged so it is not redelivered.
func (t *telegramAPI) discoverOperator(ctx context.Context, timeout time.Duration, confirm func(id int64, firstName string) (bool, error)) (int64, error) {
	dctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	deadline, _ := dctx.Deadline()
	var offset int64
	ignored := map[string]int{}
	for {
		wait := int(time.Until(deadline).Seconds()) + 1
		if wait > 25 {
			wait = 25
		}
		params := url.Values{"timeout": {strconv.Itoa(wait)}, "allowed_updates": {`["message"]`}}
		if offset > 0 {
			params.Set("offset", strconv.FormatInt(offset, 10))
		}
		started := time.Now()
		var updates []tgUpdate
		if err := t.call(dctx, "getUpdates", params, &updates); err != nil {
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			if dctx.Err() != nil {
				return 0, fmt.Errorf("no usable message reached the bot within %s (%s): send it a private message and rerun, or pass --operator-user-id", timeout.Round(time.Second), summarizeIgnored(ignored))
			}
			if strings.Contains(err.Error(), "HTTP 409") {
				return 0, fmt.Errorf("%w (another process is reading this bot's updates or a webhook is set: stop whatever else uses this token, or use a fresh bot)", err)
			}
			return 0, err
		}
		for _, u := range updates {
			if u.UpdateID >= offset {
				offset = u.UpdateID + 1
			}
			m := u.Message
			switch {
			case m == nil || m.From == nil:
				ignored["update without a sender"]++
				continue
			case m.From.IsBot:
				ignored["message from a bot"]++
				continue
			case m.Chat.Type != "private":
				ignored["message in a "+m.Chat.Type+" chat"]++
				continue
			case m.From.ID <= 0 || m.From.ID != m.Chat.ID:
				ignored["message with an unexpected sender"]++
				continue
			}
			ok, err := confirm(m.From.ID, sanitizeName(m.From.FirstName))
			if err != nil {
				return 0, err
			}
			if !ok {
				continue
			}
			ack := url.Values{"offset": {strconv.FormatInt(offset, 10)}, "timeout": {"0"}, "limit": {"1"}}
			if err := t.call(ctx, "getUpdates", ack, nil); err != nil {
				return 0, fmt.Errorf("could not acknowledge the Telegram update: %w", err)
			}
			return m.From.ID, nil
		}
		if len(updates) == 0 && time.Since(started) < 200*time.Millisecond {
			select { // guard against a server that answers an empty long-poll immediately
			case <-dctx.Done():
			case <-time.After(200 * time.Millisecond):
			}
		}
	}
}

func summarizeIgnored(ignored map[string]int) string {
	if len(ignored) == 0 {
		return "Telegram delivered no updates at all: check that you wrote to this exact bot, and that nothing else is reading its updates"
	}
	var parts []string
	for reason, n := range ignored {
		parts = append(parts, fmt.Sprintf("%d %s ignored", n, reason))
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}

func sanitizeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) || !unicode.IsPrint(r) {
			continue
		}
		b.WriteRune(r)
		if b.Len() >= 64 {
			break
		}
	}
	return b.String()
}

// ---- GitHub forge credentials -----------------------------------------------------------------------------------

type repoAccess struct {
	Admin, Maintain, Push bool
	DefaultBranch         string
}

func (r *hkInit) forgeRepo(ctx context.Context) (string, error) {
	o := &r.opts
	repo := strings.TrimSpace(o.ForgeRepo)
	if repo == "" {
		detected, err := DetectGitHubRepo(ctx, o.RunGit, o.Repo)
		switch {
		case err == nil:
			repo = detected
		case r.core["HOUSEKEEPER_FORGE_REPO"] != "":
			repo = r.core["HOUSEKEEPER_FORGE_REPO"]
		default:
			return "", err
		}
	}
	if !forgeRepoRE.MatchString(repo) {
		return "", errors.New("the factory repository must be <owner>/<repo>")
	}
	return repo, nil
}

// forge validates the push and the optional read-only token against the repository and returns them.
func (r *hkInit) forge(ctx context.Context, repo string) (push, read string, err error) {
	o := &r.opts
	agent := r.existing[HousekeeperAgentProfile]
	push = strings.TrimSpace(o.ForgeToken)
	if push == "" && agent != nil && !o.ReplaceForgeToken {
		push = agent["HOUSEKEEPER_FORGE_TOKEN"]
	}
	if push == "" {
		if !r.canPrompt() {
			return "", "", errors.New("the forge token is required: run on a terminal, or pass --forge-token-stdin or --forge-token-env")
		}
		r.say("\n==> Forge token for the runner (manual: GitHub has no API for fine-grained tokens)\n"+
			"  1. Open https://github.com/settings/personal-access-tokens/new\n"+
			"  2. Resource owner: the owner of %[1]s. Repository access: Only select repositories -> %[1]s.\n"+
			"  3. Repository permissions: Contents = Read and write, Pull requests = Read and write (Metadata = Read is automatic).\n"+
			"     Administration must be No access (also Workflows and every other permission). If this is your own repository the\n"+
			"     token reads as owner (single-owner mode): it is accepted only because probes prove it cannot reach administration.\n"+
			"  4. Choose an expiration you will renew, generate, and paste the token below.\n", repo)
		if push, err = o.Prompt.ReadSecret("Fine-grained GitHub token (push + pull requests)"); err != nil {
			return "", "", err
		}
		push = strings.TrimSpace(push)
	}
	if err := checkForgeTokenShape(push); err != nil {
		return "", "", err
	}
	gh := &githubAPI{base: r.gh, hc: r.hc}
	acc, err := gh.repoAccess(ctx, repo, push)
	if err != nil {
		return "", "", fmt.Errorf("the forge token was not accepted for %s: %w", repo, err)
	}
	fine := housekeeperprotect.FineGrained(push)
	switch {
	case acc.Admin || acc.Maintain:
		role := "admin"
		if !acc.Admin {
			role = "maintain"
		}
		// The role is the ACCOUNT's: a repository owner's own fine-grained token reads as admin whatever it was granted.
		// A fine-grained token is accepted when capability probes prove it cannot reach administration; a classic token
		// cannot be limited at all.
		if !fine {
			return "", "", fmt.Errorf("refusing the forge token: its account has %s access to %s and a classic token cannot be limited; create a fine-grained token limited to Contents and Pull requests (read and write) without Administration", role, repo)
		}
		if acc.DefaultBranch == "" {
			return "", "", fmt.Errorf("the forge token was not accepted for %s: GitHub did not report the default branch", repo)
		}
		if err := housekeeperprotect.ProbeAdminDenied(ctx, r.gh, repo, acc.DefaultBranch, push); err != nil {
			return "", "", fmt.Errorf("refusing the forge token: its account has %s access to %s and the token can reach administration endpoints (%v); the runner token must be limited to Contents and Pull requests (read and write) without Administration", role, repo, err)
		}
		if !acc.Push {
			return "", "", fmt.Errorf("the forge token cannot push to %s; grant Contents: Read and write and Pull requests: Read and write on that repository", repo)
		}
		r.say("Forge token accepted for %s: account role is %s (single-owner mode); token scope proven limited by capability probes (administration endpoints refused).\n", repo, role)
	case !acc.Push:
		return "", "", fmt.Errorf("the forge token cannot push to %s; grant Contents: Read and write and Pull requests: Read and write on that repository", repo)
	default:
		r.say("Forge token verified: push access to %s without admin or maintain rights.\n", repo)
	}

	read = strings.TrimSpace(o.ForgeReadToken)
	existing := r.existing[HousekeeperAPIProfile]["HOUSEKEEPER_FORGE_READ_TOKEN"]
	switch {
	case read != "":
	case existing != "" && !o.ReplaceForgeReadToken:
		read = existing
	case o.SkipReadToken:
		return push, "", nil
	case r.canPrompt():
		r.say("\n==> Optional read-only token (merge verification by the API)\n" +
			"  Same page as above, but Contents = Read-only and Pull requests = Read-only. Press Enter to skip.\n")
		if read, err = o.Prompt.ReadSecret("Read-only GitHub token (Enter to skip)"); err != nil {
			return "", "", err
		}
		if read = strings.TrimSpace(read); read == "" {
			return push, "", nil
		}
	default:
		return "", "", errors.New("no read-only forge token: pass --forge-read-token-stdin, --forge-read-token-env or --skip-read-token")
	}
	if read == push {
		return "", "", errors.New("the read-only forge token must be a different credential from the push token")
	}
	if err := checkForgeTokenShape(read); err != nil {
		return "", "", err
	}
	ra, err := gh.repoAccess(ctx, repo, read)
	if err != nil {
		return "", "", fmt.Errorf("the read-only forge token was not accepted for %s: %w", repo, err)
	}
	if ra.Admin || ra.Maintain || ra.Push {
		// Same account-role caveat as the push token: only a fine-grained token can be proven read-only by capability.
		if !housekeeperprotect.FineGrained(read) {
			return "", "", fmt.Errorf("refusing the read-only forge token: it can write to %s; limit it to Contents and Pull requests read-only", repo)
		}
		if err := housekeeperprotect.ProbeWriteDenied(ctx, r.gh, repo, read); err != nil {
			return "", "", fmt.Errorf("refusing the read-only forge token: it can write to %s (%v); limit it to Contents and Pull requests read-only", repo, err)
		}
		if ra.Admin || ra.Maintain {
			if ra.DefaultBranch == "" {
				return "", "", fmt.Errorf("the read-only forge token was not accepted for %s: GitHub did not report the default branch", repo)
			}
			if err := housekeeperprotect.ProbeAdminDenied(ctx, r.gh, repo, ra.DefaultBranch, read); err != nil {
				return "", "", fmt.Errorf("refusing the read-only forge token: its account has admin or maintain access to %s and the token can reach administration endpoints (%v); limit it to Contents and Pull requests read-only", repo, err)
			}
		}
		r.say("Read-only forge token verified for %s: account role is owner; token scope proven read-only by capability probes.\n", repo)
		return push, read, nil
	}
	r.say("Read-only forge token verified for %s.\n", repo)
	return push, read, nil
}

func checkForgeTokenShape(tok string) error {
	switch {
	case tok == "" || strings.ContainsAny(tok, " \t\r\n"):
		return errors.New("the forge token is empty or contains whitespace")
	case strings.HasPrefix(tok, "ghp_"):
		return errors.New("a classic personal access token cannot be limited to one repository: create a fine-grained token")
	}
	return nil
}

type githubAPI struct {
	base string
	hc   *http.Client
}

func (g *githubAPI) repoAccess(ctx context.Context, repo, token string) (repoAccess, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.base+"/repos/"+repo, nil)
	if err != nil {
		return repoAccess{}, errors.New("invalid request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "aitown-housekeeper-init")
	body, status, err := doBounded(g.hc, req)
	if err != nil {
		return repoAccess{}, fmt.Errorf("GitHub request failed: %w", scrub(err, token))
	}
	switch {
	case status == http.StatusUnauthorized:
		return repoAccess{}, errors.New("GitHub rejected the token (expired or revoked)")
	case status == http.StatusForbidden || status == http.StatusNotFound:
		return repoAccess{}, errors.New("GitHub reports no access: the token must be a fine-grained token with this repository selected")
	case status != http.StatusOK:
		return repoAccess{}, fmt.Errorf("GitHub answered HTTP %d", status)
	}
	var doc struct {
		DefaultBranch string `json:"default_branch"`
		Permissions   *struct {
			Admin    bool `json:"admin"`
			Maintain bool `json:"maintain"`
			Push     bool `json:"push"`
		} `json:"permissions"`
	}
	if json.Unmarshal(body, &doc) != nil || doc.Permissions == nil {
		return repoAccess{}, errors.New("GitHub did not report the token's permissions")
	}
	return repoAccess{Admin: doc.Permissions.Admin, Maintain: doc.Permissions.Maintain, Push: doc.Permissions.Push, DefaultBranch: doc.DefaultBranch}, nil
}

// DetectGitHubRepo returns owner/repo of the `origin` remote of repoDir when it points at github.com. The remote URL
// can embed credentials, so it is never echoed.
func DetectGitHubRepo(ctx context.Context, run CommandRunner, repoDir string) (string, error) {
	if run == nil {
		run = defaultRunner
	}
	out, _, err := run(ctx, "git", []string{"-C", repoDir, "remote", "get-url", "origin"}, nil)
	if err != nil {
		return "", errors.New("cannot read the git `origin` remote; pass --forge-repo <owner>/<repo>")
	}
	repo, ok := ParseGitHubRemote(strings.TrimSpace(out))
	if !ok {
		return "", errors.New("the git `origin` remote is not a GitHub repository; pass --forge-repo <owner>/<repo>")
	}
	return repo, nil
}

var scpRemoteRE = regexp.MustCompile(`^(?:[^@/\s]+@)?github\.com:([^/\s]+)/([^/\s]+?)(?:\.git)?/?$`)

// ParseGitHubRemote extracts owner/repo from an https, ssh:// or scp-style GitHub remote URL.
func ParseGitHubRemote(remote string) (string, bool) {
	var owner, name string
	if m := scpRemoteRE.FindStringSubmatch(remote); m != nil {
		owner, name = m[1], m[2]
	} else if u, err := url.Parse(remote); err == nil && (u.Scheme == "https" || u.Scheme == "ssh" || u.Scheme == "git") && strings.EqualFold(u.Hostname(), "github.com") {
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) != 2 {
			return "", false
		}
		owner, name = parts[0], strings.TrimSuffix(parts[1], ".git")
	}
	repo := owner + "/" + name
	if owner == "" || name == "" || !forgeRepoRE.MatchString(repo) {
		return "", false
	}
	return repo, true
}

// ---- LLM key, model, hub-core -------------------------------------------------------------------------------------

// providerKeys returns the gateway profile's key set: a key given by flag, else the one the existing profile holds
// (unless its Replace option forces a new one), else a hidden prompt that the operator may leave empty. A provider
// without a key is simply absent; models() then refuses a chain that needs it.
func (r *hkInit) providerKeys() (map[string]string, error) {
	o := &r.opts
	given := map[string]struct {
		value   string
		replace bool
	}{
		HousekeeperMinimaxKey: {o.MinimaxKey, o.ReplaceMinimaxKey},
		HousekeeperZaiKey:     {o.ZaiKey, o.ReplaceZaiKey},
	}
	keys := map[string]string{}
	announced := false
	for _, p := range housekeeperProviders {
		in := given[p.keyName]
		key := strings.TrimSpace(in.value)
		if key == "" && !in.replace {
			key = r.existing[HousekeeperGatewayProfile][p.keyName]
		}
		if key == "" && r.canPrompt() {
			if !announced {
				r.say("\n==> Dedicated provider keys (MiniMax and Z.ai)\n" +
					"  Create a NEW API key per provider used only by the Housekeeper, and set a hard monthly spend limit on it there.\n" +
					"  The primary model and its fallback are on different providers, so both keys are needed; leave one empty only to skip it.\n")
				announced = true
			}
			var err error
			if key, err = o.Prompt.ReadSecret("Dedicated Housekeeper " + p.label + " API key (empty to skip)"); err != nil {
				return nil, err
			}
			key = strings.TrimSpace(key)
		}
		if key != "" {
			keys[p.keyName] = key
		}
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("at least one provider key is required: run on a terminal, or pass --minimax-key-stdin|--minimax-key-env and --zai-key-stdin|--zai-key-env")
	}
	return keys, nil
}

// models resolves and validates the model chain against the available provider keys and, when omp is available, its
// catalog. An unset side keeps the value hub-core already holds when that is still valid, and otherwise defaults to
// the default model of the provider the other side does not use.
func (r *hkInit) models(ctx context.Context, keys map[string]string) (primary, fallback string, err error) {
	o := &r.opts
	primary, fallback = strings.TrimSpace(o.Model), strings.TrimSpace(o.FallbackModel)
	corePrimary, coreFallback := strings.TrimSpace(r.core["HOUSEKEEPER_MODEL"]), strings.TrimSpace(r.core["HOUSEKEEPER_FALLBACK_MODEL"])
	usable := func(m, other string) bool {
		p, ok := housekeeperProviderOf(m)
		if !ok || !housekeeperModelRE.MatchString(m) {
			return false
		}
		q, known := housekeeperProviderOf(other)
		return !known || p.id != q.id
	}
	otherDefault := func(m string) string {
		p, ok := housekeeperProviderOf(m)
		if !ok {
			return ""
		}
		for _, q := range housekeeperProviders {
			if q.id != p.id {
				return q.defaultModel
			}
		}
		return ""
	}
	if primary == "" {
		switch {
		case fallback == "" && usable(corePrimary, ""):
			primary = corePrimary
		case fallback != "" && usable(corePrimary, fallback):
			primary = corePrimary
		case otherDefault(fallback) != "":
			primary = otherDefault(fallback)
		default:
			primary = DefaultHousekeeperModel
		}
	}
	if fallback == "" {
		switch {
		case usable(coreFallback, primary):
			fallback = coreFallback
		case otherDefault(primary) != "":
			fallback = otherDefault(primary)
		default:
			fallback = DefaultHousekeeperFallbackModel
		}
	}
	if err := ValidateHousekeeperModels(primary, fallback); err != nil {
		return "", "", err
	}
	for _, m := range []string{primary, fallback} {
		p, _ := housekeeperProviderOf(m)
		if _, ok := keys[p.keyName]; !ok {
			return "", "", fmt.Errorf("the model chain %s -> %s needs %s for %s: a fallback must be on the other provider, so both providers' keys are required "+
				"(pass --%s-key-stdin|--%s-key-env or answer the prompt)", primary, fallback, p.keyName, m, p.flag, p.flag)
		}
	}
	if err := r.checkOmpCatalog(ctx, primary, fallback); err != nil {
		return "", "", err
	}
	return primary, fallback, nil
}

// checkOmpCatalog confirms, best effort and offline, that each selector exists in the omp catalog. Anything short
// of a clear answer (omp missing, a failing or empty listing) is not an error: the runner pins the same omp, and the
// catalog is only a typo guard here.
func (r *hkInit) checkOmpCatalog(ctx context.Context, models ...string) error {
	if r.opts.RunOmp == nil {
		return nil
	}
	for _, m := range models {
		p, _ := housekeeperProviderOf(m)
		out, _, err := r.opts.RunOmp(ctx, "omp", []string{"models", p.id, "--json"}, nil)
		if err != nil {
			return nil
		}
		var catalog struct {
			Models []struct {
				Selector string `json:"selector"`
			} `json:"models"`
		}
		if json.Unmarshal([]byte(out), &catalog) != nil || len(catalog.Models) == 0 {
			continue
		}
		found := false
		for _, c := range catalog.Models {
			if c.Selector == m {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("model %s is not in the omp catalog for provider %s (list them with `omp models %s`)", m, p.id, p.id)
		}
	}
	return nil
}

// hubCoreKeys returns the desired plaintext of hub-core. COMPOSE_PROFILES gains `housekeeper` only once both image
// digests are pinned: compose would otherwise fail on a profile without images.
func (r *hkInit) hubCoreKeys(ctx context.Context, model, fallback, repo string) (map[string]string, error) {
	core := map[string]string{}
	for k, v := range r.core {
		core[k] = v
	}
	core["HOUSEKEEPER_MODEL"], core["HOUSEKEEPER_FALLBACK_MODEL"], core["HOUSEKEEPER_FORGE_REPO"] = model, fallback, repo

	have := func() bool {
		return validNonZeroDigest(core[housekeeperDigestKey]) && validNonZeroDigest(core[housekeeperHubDigestKey])
	}
	if r.opts.DigestsRunID != "" || !have() {
		digests, err := FetchHubImageDigests(ctx, r.opts.RunDigests, r.opts.DigestsRunID)
		published := validNonZeroDigest(digests.Housekeeper) && validNonZeroDigest(digests.HousekeeperHub)
		reason := "the latest successful Hub Images run on main does not publish the housekeeper images"
		if err != nil && !published {
			reason = fmt.Sprintf("could not resolve the Hub Images digests (%v)", err)
		}
		if published && core["AITOWN_REPOSITORY"] != "" && digests.Repository != "" && !strings.EqualFold(core["AITOWN_REPOSITORY"], digests.Repository) {
			published = false
			reason = "the Hub Images run belongs to a different repository than AITOWN_REPOSITORY in hub-core"
		}
		switch {
		case published:
			core[housekeeperDigestKey], core[housekeeperHubDigestKey] = digests.Housekeeper, digests.HousekeeperHub
		case r.opts.DigestsRunID != "":
			return nil, fmt.Errorf("--digests-run %s: %s", r.opts.DigestsRunID, reason)
		default:
			r.say("Housekeeper images are not available yet: %s.\n", reason)
		}
	}
	if have() {
		core["COMPOSE_PROFILES"] = mergeComposeProfiles(core["COMPOSE_PROFILES"])
		r.rep.HousekeeperImages, r.rep.ComposeProfileEnabled = "published", true
		return core, nil
	}
	r.rep.HousekeeperImages, r.rep.Status = "pending", "pending-images"
	msg := "The housekeeper profile cannot be enabled until a Hub Images run on main publishes aitown-housekeeper and aitown-housekeeper-hub (merge the feature PR); then rerun `aitown configure housekeeper init`. COMPOSE_PROFILES was left unchanged."
	r.rep.ManualRemainder = append(r.rep.ManualRemainder, msg)
	r.say("%s\n", msg)
	return core, nil
}

func mergeComposeProfiles(current string) string {
	var parts []string
	seen := map[string]bool{}
	for _, p := range strings.Split(current, ",") {
		if p = strings.TrimSpace(p); p != "" && !seen[p] {
			seen[p] = true
			parts = append(parts, p)
		}
	}
	if !seen[housekeeperComposeProfile] {
		parts = append(parts, housekeeperComposeProfile)
	}
	return strings.Join(parts, ",")
}

// ---- writing --------------------------------------------------------------------------------------------------------

func housekeeperManifest(name string, vals map[string]string) []byte {
	out, _ := yaml.Marshal(map[string]any{
		"apiVersion": "v1", "kind": "Secret",
		"metadata":   map[string]string{"name": name},
		"type":       "Opaque",
		"stringData": vals,
	})
	return out
}

func (r *hkInit) writeProfile(ctx context.Context, name string, vals map[string]string) error {
	prof := r.profiles[name]
	old, exists := r.existing[name]
	switch {
	case exists && reflect.DeepEqual(old, vals):
		r.rep.Profiles[name] = "unchanged"
	case exists:
		if err := updateEncryptedStringData(ctx, r.opts.RunSops, prof.FilePath, vals, r.dataKeys[name]...); err != nil {
			return err
		}
		r.rep.Profiles[name] = "updated"
	default:
		if err := EncryptYAMLProfile(ctx, r.opts.RunSops, prof, strings.TrimSpace(r.opts.AgeRecipient), housekeeperManifest(name, vals)); err != nil {
			return err
		}
		r.rep.Profiles[name] = "created"
	}
	return nil
}

// encryptedDataKeys lists the legacy `data` keys of an encrypted profile (key names are plaintext in SOPS files).
func encryptedDataKeys(path string) []string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var doc struct {
		Data map[string]string `yaml:"data"`
	}
	if yaml.Unmarshal(raw, &doc) != nil {
		return nil
	}
	keys := make([]string, 0, len(doc.Data))
	for k := range doc.Data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ---- HTTP helpers ---------------------------------------------------------------------------------------------------

func checkAPIBase(raw, def, label string) (string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" {
		return def, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%s is not a valid URL", label)
	}
	loopback := u.Hostname() == "localhost" || (net.ParseIP(u.Hostname()) != nil && net.ParseIP(u.Hostname()).IsLoopback())
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback) {
		return "", fmt.Errorf("%s must use https (plain http is allowed only for loopback)", label)
	}
	return raw, nil
}

// noRedirectClient never follows redirects: the Telegram token travels in the URL path and must not be replayed.
func noRedirectClient(base *http.Client) *http.Client {
	c := &http.Client{}
	if base != nil {
		copied := *base
		c = &copied
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}

func doBounded(hc *http.Client, req *http.Request) ([]byte, int, error) {
	resp, err := hc.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) { // url.Error embeds the request URL, which can hold a token
			return nil, 0, ue.Err
		}
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	if err != nil {
		return nil, resp.StatusCode, errors.New("response could not be read")
	}
	return body, resp.StatusCode, nil
}

func scrub(err error, secret string) error {
	if secret != "" && strings.Contains(err.Error(), secret) {
		return errors.New("request failed")
	}
	return err
}
