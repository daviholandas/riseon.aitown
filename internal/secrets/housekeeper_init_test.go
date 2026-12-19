package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	hkiBotToken   = "4242:AAH-hk_bot_secret"
	hkiHermesBot  = "777:hermes-bot-secret"
	hkiPushToken  = "github_pat_push_secret_aaaa"
	hkiReadToken  = "github_pat_read_secret_bbbb"
	hkiMinimaxKey = "fixture-minimax-credential"
	hkiZaiKey     = "fixture-zai-credential"
	hkiModel      = DefaultHousekeeperModel
	hkiFallback   = DefaultHousekeeperFallbackModel
	hkiRepo       = "acme/factory"
	hkiHousekeepD = "sha256:" + "6666666666666666666666666666666666666666666666666666666666666666"
	hkiHubD       = "sha256:" + "7777777777777777777777777777777777777777777777777777777777777777"
)

type hkiPrompt struct {
	tty     bool
	lines   []string
	secrets []string
	out     strings.Builder
}

func (p *hkiPrompt) IsTTY() bool { return p.tty }
func (p *hkiPrompt) Printf(f string, a ...any) {
	fmt.Fprintf(&p.out, f, a...)
}
func (p *hkiPrompt) ReadLine(_, def string) (string, error) {
	if len(p.lines) == 0 {
		return def, nil
	}
	v := p.lines[0]
	p.lines = p.lines[1:]
	if v == "" {
		return def, nil
	}
	return v, nil
}
func (p *hkiPrompt) ReadSecret(string) (string, error) {
	if len(p.secrets) == 0 {
		return "", errors.New("unexpected secret prompt")
	}
	v := p.secrets[0]
	p.secrets = p.secrets[1:]
	return v, nil
}

// hkiServer fakes the Telegram Bot API and the GitHub repository endpoint.
type hkiServer struct {
	*httptest.Server
	mu         sync.Mutex
	updates    []map[string]any
	ackOffsets []int64
	sent       []string // chat_id of every sendMessage
	perms      map[string]map[string]bool // forge token -> permissions (the ACCOUNT role, as GitHub reports it)
	adminAPI   map[string]bool            // forge token -> can read /hooks and branch protection (holds Administration)
	refStatus  map[string]int             // forge token -> POST /git/refs answer override (default: 422 with push role, else 403)
	probes     []string                   // "METHOD path" of every capability probe
	botToken   string
}

func newHKIServer(t *testing.T) *hkiServer {
	t.Helper()
	s := &hkiServer{botToken: hkiBotToken, adminAPI: map[string]bool{}, refStatus: map[string]int{}, perms: map[string]map[string]bool{
		hkiPushToken: {"admin": false, "maintain": false, "push": true, "pull": true},
		hkiReadToken: {"admin": false, "maintain": false, "push": false, "pull": true},
	}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		switch {
		case strings.HasPrefix(r.URL.Path, "/bot"):
			parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/bot"), "/", 2)
			if parts[0] != s.botToken {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"ok":false,"error_code":401,"description":"Unauthorized"}`)
				return
			}
			switch parts[1] {
			case "getMe":
				_, _ = io.WriteString(w, `{"ok":true,"result":{"id":4242,"is_bot":true,"username":"aitown_housekeeper_bot"}}`)
			case "getUpdates":
				if off, _ := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64); off > 0 {
					s.ackOffsets = append(s.ackOffsets, off)
					kept := s.updates[:0]
					for _, u := range s.updates {
						if int64(u["update_id"].(int)) >= off {
							kept = append(kept, u)
						}
					}
					s.updates = kept
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": append([]map[string]any{}, s.updates...)})
			case "sendMessage":
				s.sent = append(s.sent, r.URL.Query().Get("chat_id"))
				_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":1}}`)
			default:
				http.NotFound(w, r)
			}
		case r.URL.Path == "/repos/"+hkiRepo:
			tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			p, ok := s.perms[tok]
			if !ok {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"full_name": hkiRepo, "default_branch": "main", "permissions": p})
		case r.URL.Path == "/repos/"+hkiRepo+"/hooks" || r.URL.Path == "/repos/"+hkiRepo+"/branches/main/protection":
			tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			s.probes = append(s.probes, r.Method+" "+r.URL.Path)
			if s.adminAPI[tok] {
				_, _ = io.WriteString(w, `[]`)
				return
			}
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"Resource not accessible by personal access token"}`)
		case r.URL.Path == "/repos/"+hkiRepo+"/git/refs" && r.Method == http.MethodPost:
			tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			s.probes = append(s.probes, r.Method+" "+r.URL.Path)
			status, ok := s.refStatus[tok]
			if !ok {
				status = http.StatusForbidden
				if s.perms[tok]["push"] {
					status = http.StatusUnprocessableEntity
				}
			}
			var body struct{ Ref, SHA string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Ref != "refs/heads/aitown-probe-nowrite" || body.SHA != strings.Repeat("0", 40) {
				status = http.StatusBadRequest // anything but the exact bogus probe must never be sent
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"message":"probe"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func hkiMessage(updateID int, chatType string, chatID, fromID int, bot bool, name string) map[string]any {
	return map[string]any{"update_id": updateID, "message": map[string]any{
		"chat": map[string]any{"id": chatID, "type": chatType},
		"from": map[string]any{"id": fromID, "is_bot": bot, "first_name": name},
		"text": "hi",
	}}
}

type hkiEnv struct {
	t         *testing.T
	repo      string
	recipient string
	srv       *hkiServer
	published bool
	digestRun int
}

func newHKIEnv(t *testing.T) *hkiEnv {
	t.Helper()
	for _, bin := range []string{"sops", "age-keygen"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s unavailable", bin)
		}
	}
	keyFile := filepath.Join(t.TempDir(), "keys.txt")
	if out, err := exec.Command("age-keygen", "-o", keyFile).CombinedOutput(); err != nil {
		t.Fatalf("age-keygen: %v (%s)", err, out)
	}
	t.Setenv("SOPS_AGE_KEY_FILE", keyFile)
	raw, _ := os.ReadFile(keyFile)
	env := &hkiEnv{t: t, repo: t.TempDir(), srv: newHKIServer(t), published: true}
	for _, line := range strings.Split(string(raw), "\n") {
		if v, ok := strings.CutPrefix(line, "# public key: "); ok {
			env.recipient = strings.TrimSpace(v)
		}
	}
	if err := os.MkdirAll(filepath.Join(env.repo, "secrets"), 0o750); err != nil {
		t.Fatal(err)
	}
	env.encrypt("hub-core", map[string]string{
		"DOMAIN": "acme.test", "AITOWN_REPOSITORY": hkiRepo, "COMPOSE_PROFILES": "monitoring",
		"AITOWN_HERMES_DIGEST": "sha256:" + strings.Repeat("1", 64),
	})
	env.encrypt(CredentialGatewayProfile, map[string]string{"TELEGRAM_BOT_TOKEN": hkiHermesBot, "OPENAI_API_KEY": "sk-hermes-own-key"})
	return env
}

func (e *hkiEnv) encrypt(name string, vals map[string]string) {
	e.t.Helper()
	prof, err := FindProfile(e.repo, name)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := EncryptYAMLProfile(context.Background(), nil, prof, e.recipient, housekeeperManifest(name, vals)); err != nil {
		e.t.Fatal(err)
	}
}

func (e *hkiEnv) plain(name string) map[string]string {
	e.t.Helper()
	prof, _ := FindProfile(e.repo, name)
	text, err := Decrypt(context.Background(), nil, prof.FilePath)
	if err != nil {
		e.t.Fatal(err)
	}
	vals, err := hubEnvMap(text)
	if err != nil || vals == nil {
		e.t.Fatalf("%s: %v", name, err)
	}
	return vals
}

func (e *hkiEnv) bytes(name string) string {
	prof, _ := FindProfile(e.repo, name)
	raw, err := os.ReadFile(prof.FilePath)
	if err != nil {
		return ""
	}
	return string(raw)
}

// digestRunner answers the `gh` calls FetchHubImageDigests makes.
func (e *hkiEnv) digestRunner() CommandRunner {
	return func(_ context.Context, name string, args []string, _ io.Reader) (string, string, error) {
		if name != "gh" {
			return "", "", fmt.Errorf("unexpected command %s", name)
		}
		switch {
		case args[0] == "run" && args[1] == "list":
			return fmt.Sprintf(`[{"databaseId":42,"url":"https://github.com/%s/actions/runs/42"}]`, hkiRepo), "", nil
		case args[0] == "run" && args[1] == "view" && len(args) > 3 && args[3] == "--json":
			return fmt.Sprintf(`{"url":"https://github.com/%s/actions/runs/%s","jobs":[{"databaseId":7,"name":"publish + sign (x)","conclusion":"success"}]}`, hkiRepo, args[2]), "", nil
		case args[0] == "run" && args[1] == "view":
			log := ""
			for i, key := range []string{"HERMES", "SANDBOX_BROKER", "SANDBOX_EGRESS_PROXY", "SANDBOX_BASE", "CREDENTIAL_GATEWAY"} {
				log += fmt.Sprintf("AITOWN_%s_DIGEST=sha256:%s\n", key, strings.Repeat(strconv.Itoa(i+1), 64))
			}
			if e.published {
				log += "AITOWN_HOUSEKEEPER_DIGEST=" + hkiHousekeepD + "\nAITOWN_HOUSEKEEPER_HUB_DIGEST=" + hkiHubD + "\n"
			}
			return log, "", nil
		}
		return "", "", fmt.Errorf("unexpected gh %v", args)
	}
}

// ompRunner answers `omp models <provider> --json` with a small fixed catalog.
func ompRunner(_ context.Context, name string, args []string, _ io.Reader) (string, string, error) {
	if name != "omp" || len(args) != 3 || args[0] != "models" || args[2] != "--json" {
		return "", "", fmt.Errorf("unexpected command %s %v", name, args)
	}
	switch args[1] {
	case "minimax-code":
		return `{"models":[{"selector":"minimax-code/MiniMax-M4"},{"selector":"minimax-code/MiniMax-M3"}]}`, "", nil
	case "zai":
		return `{"models":[{"selector":"zai/glm-5.4"},{"selector":"zai/glm-5.3"}]}`, "", nil
	}
	return "", "", fmt.Errorf("unknown provider %s", args[1])
}

func (e *hkiEnv) opts() HousekeeperInitOptions {
	return HousekeeperInitOptions{
		Repo: e.repo, AgeRecipient: e.recipient, TelegramAPIBase: e.srv.URL, GitHubAPIBase: e.srv.URL,
		HTTPClient: e.srv.Client(), RunDigests: e.digestRunner(), RunOmp: ompRunner,
		RunGit: func(context.Context, string, []string, io.Reader) (string, string, error) {
			return "git@github.com:" + hkiRepo + ".git\n", "", nil
		},
		DiscoverTimeout: 2 * time.Second,
	}
}

// flags returns the non-interactive input: every secret supplied, operator known.
func (e *hkiEnv) flags() HousekeeperInitOptions {
	o := e.opts()
	o.TelegramBotToken, o.ForgeToken, o.ForgeReadToken, o.MinimaxKey, o.ZaiKey = hkiBotToken, hkiPushToken, hkiReadToken, hkiMinimaxKey, hkiZaiKey
	o.OperatorUserID = "1001"
	return o
}

var hkiAllSecrets = []string{hkiBotToken, hkiPushToken, hkiReadToken, hkiMinimaxKey, hkiZaiKey}

func assertNoSecrets(t *testing.T, where string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		for _, s := range hkiAllSecrets {
			if strings.Contains(text, s) {
				t.Fatalf("%s leaks a credential: %q", where, s)
			}
		}
	}
}

func (e *hkiEnv) tokens() map[string]string {
	return map[string]string{
		"agent":  e.plain(HousekeeperAgentProfile)["HOUSEKEEPER_AGENT_TOKEN"],
		"poller": e.plain(HousekeeperPollerProfile)["HOUSEKEEPER_POLLER_TOKEN"],
		"writer": e.plain(HousekeeperWriterProfile)["HOUSEKEEPER_WRITER_TOKEN"],
	}
}

func (e *hkiEnv) assertConsistent(t *testing.T) map[string]string {
	t.Helper()
	tok := e.tokens()
	api := e.plain(HousekeeperAPIProfile)
	for role, key := range map[string]string{"agent": "HOUSEKEEPER_AGENT_TOKEN_SHA256", "poller": "HOUSEKEEPER_POLLER_TOKEN_SHA256", "writer": "HOUSEKEEPER_WRITER_TOKEN_SHA256"} {
		if len(tok[role]) != 64 || api[key] != HousekeeperTokenDigest(tok[role]) {
			t.Fatalf("%s digest in the API profile does not match the %s token profile", role, role)
		}
	}
	if _, err := decryptHousekeeperProfiles(context.Background(), nil, "hub", e.repo); err != nil {
		t.Fatalf("apply would refuse the written profiles: %v", err)
	}
	return tok
}

func TestHousekeeperInitFirstRunPromptedThenIdempotentReuse(t *testing.T) {
	e := newHKIEnv(t)
	e.srv.updates = []map[string]any{hkiMessage(10, "private", 1001, 1001, false, "Ada")}
	prompt := &hkiPrompt{tty: true, lines: []string{"yes"}, secrets: hkiAllSecrets}
	opts := e.opts()
	opts.Prompt = prompt
	rep, err := RunHousekeeperInit(context.Background(), opts)
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	if rep.Status != "ready" || rep.TelegramBot != "aitown_housekeeper_bot" || !rep.OperatorDiscovered || !rep.ComposeProfileEnabled || rep.ForgeRepo != hkiRepo || rep.ForgeReadToken != "configured" {
		t.Fatalf("unexpected report: %+v", rep)
	}
	for _, role := range []string{"agent", "poller", "writer"} {
		if rep.Tokens[role] != "created" {
			t.Fatalf("token %s: %q", role, rep.Tokens[role])
		}
	}
	for name, st := range rep.Profiles {
		if st != "created" {
			t.Fatalf("profile %s: %s", name, st)
		}
	}
	if len(rep.Profiles) != 5 || rep.HubCore != "updated" {
		t.Fatalf("profiles=%v hub-core=%s", rep.Profiles, rep.HubCore)
	}
	if rep.Model != hkiModel || rep.FallbackModel != hkiFallback {
		t.Fatalf("model chain: %s -> %s", rep.Model, rep.FallbackModel)
	}
	if gw := e.plain(HousekeeperGatewayProfile); len(gw) != 2 || gw[HousekeeperMinimaxKey] != hkiMinimaxKey || gw[HousekeeperZaiKey] != hkiZaiKey {
		t.Fatalf("gateway profile keys: %d", len(gw))
	}
	if len(rep.ManualRemainder) != 2 || !strings.Contains(rep.ManualRemainder[0], "MiniMax") || !strings.Contains(rep.ManualRemainder[1], "Z.ai") {
		t.Fatalf("one spend-limit reminder per provider expected: %v", rep.ManualRemainder)
	}
	tok := e.assertConsistent(t)
	if tok["agent"] == tok["poller"] || tok["poller"] == tok["writer"] || tok["agent"] == tok["writer"] {
		t.Fatal("tokens must differ")
	}
	poller, api := e.plain(HousekeeperPollerProfile), e.plain(HousekeeperAPIProfile)
	if poller["TELEGRAM_OPERATOR_CHAT_ID"] != "1001" || poller["TELEGRAM_OPERATOR_USER_IDS"] != "1001" || api["HOUSEKEEPER_OPERATOR_USER_IDS"] != "1001" {
		t.Fatalf("operator ids not propagated: %v %v", poller, api)
	}
	if api["HOUSEKEEPER_FORGE_REPO"] != hkiRepo || api["HOUSEKEEPER_FORGE_READ_TOKEN"] != hkiReadToken {
		t.Fatalf("read token not stored: %v", api)
	}
	core := e.plain("hub-core")
	if core["COMPOSE_PROFILES"] != "monitoring,housekeeper" || core["HOUSEKEEPER_MODEL"] != hkiModel || core["HOUSEKEEPER_FALLBACK_MODEL"] != hkiFallback || core["HOUSEKEEPER_FORGE_REPO"] != hkiRepo ||
		core[housekeeperDigestKey] != hkiHousekeepD || core[housekeeperHubDigestKey] != hkiHubD || core["DOMAIN"] != "acme.test" {
		t.Fatalf("hub-core: %v", core)
	}
	if len(e.srv.updates) != 0 || len(e.srv.ackOffsets) == 0 || e.srv.ackOffsets[len(e.srv.ackOffsets)-1] != 11 {
		t.Fatalf("the observed update was not acknowledged: %v", e.srv.ackOffsets)
	}
	if len(e.srv.sent) != 1 || e.srv.sent[0] != "1001" {
		t.Fatalf("the operator chat did not get the confirmation message: %v", e.srv.sent)
	}
	js, _ := json.Marshal(rep)
	assertNoSecrets(t, "report", string(js), prompt.out.String())
	for _, digest := range []string{api["HOUSEKEEPER_AGENT_TOKEN_SHA256"], tok["agent"], tok["poller"], tok["writer"]} {
		if strings.Contains(string(js), digest) || strings.Contains(prompt.out.String(), digest) {
			t.Fatal("token material printed")
		}
	}
	if !strings.Contains(prompt.out.String(), `user id 1001 (first name "Ada")`) {
		t.Fatalf("the operator was not shown for confirmation: %s", prompt.out.String())
	}

	// Rerun with no secrets and no terminal: everything is reused and no file is rewritten.
	before := map[string]string{}
	for _, n := range append([]string{"hub-core"}, housekeeperNames()...) {
		before[n] = e.bytes(n)
	}
	rep, err = RunHousekeeperInit(context.Background(), e.opts())
	if err != nil {
		t.Fatalf("rerun: %v", err)
	}
	for role, st := range rep.Tokens {
		if st != "reused" {
			t.Fatalf("token %s: %s", role, st)
		}
	}
	for name, st := range rep.Profiles {
		if st != "unchanged" {
			t.Fatalf("profile %s: %s", name, st)
		}
	}
	if rep.HubCore != "unchanged" || rep.OperatorDiscovered {
		t.Fatalf("rerun report: %+v", rep)
	}
	for n, b := range before {
		if e.bytes(n) != b {
			t.Fatalf("%s was rewritten by an idempotent rerun", n)
		}
	}
	if got := e.tokens(); got["agent"] != tok["agent"] || got["poller"] != tok["poller"] || got["writer"] != tok["writer"] {
		t.Fatal("tokens changed on rerun")
	}
}

func housekeeperNames() []string {
	return []string{HousekeeperAPIProfile, HousekeeperWriterProfile, HousekeeperPollerProfile, HousekeeperAgentProfile, HousekeeperGatewayProfile}
}

func TestHousekeeperInitResumesOnlyMissingProfiles(t *testing.T) {
	e := newHKIEnv(t)
	if _, err := RunHousekeeperInit(context.Background(), e.flags()); err != nil {
		t.Fatal(err)
	}
	tok := e.tokens()
	gwBefore := e.bytes(HousekeeperGatewayProfile)
	for _, name := range []string{HousekeeperWriterProfile, HousekeeperAPIProfile} {
		prof, _ := FindProfile(e.repo, name)
		if err := os.Remove(prof.FilePath); err != nil {
			t.Fatal(err)
		}
	}
	opts := e.opts() // bot, push token and key come from the profiles that survived; the read token lived in the removed API profile
	opts.ForgeReadToken = hkiReadToken
	rep, err := RunHousekeeperInit(context.Background(), opts)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if rep.Tokens["agent"] != "reused" || rep.Tokens["poller"] != "reused" || rep.Tokens["writer"] != "created" {
		t.Fatalf("tokens: %v", rep.Tokens)
	}
	if rep.Profiles[HousekeeperWriterProfile] != "created" || rep.Profiles[HousekeeperAPIProfile] != "created" || rep.Profiles[HousekeeperAgentProfile] != "unchanged" {
		t.Fatalf("profiles: %v", rep.Profiles)
	}
	got := e.assertConsistent(t)
	if got["agent"] != tok["agent"] || got["poller"] != tok["poller"] || got["writer"] == tok["writer"] {
		t.Fatal("only the missing writer token may be new")
	}
	if e.bytes(HousekeeperGatewayProfile) != gwBefore {
		t.Fatal("an untouched profile was rewritten")
	}
}

func TestHousekeeperInitRotateRegeneratesAllTokensConsistently(t *testing.T) {
	e := newHKIEnv(t)
	if _, err := RunHousekeeperInit(context.Background(), e.flags()); err != nil {
		t.Fatal(err)
	}
	old := e.tokens()
	oldAPI := e.plain(HousekeeperAPIProfile)
	gwBefore := e.bytes(HousekeeperGatewayProfile)
	o := e.opts()
	o.Rotate = true
	rep, err := RunHousekeeperInit(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	for role, st := range rep.Tokens {
		if st != "rotated" {
			t.Fatalf("token %s: %s", role, st)
		}
	}
	now := e.assertConsistent(t)
	for role := range old {
		if now[role] == old[role] {
			t.Fatalf("%s token was not rotated", role)
		}
	}
	api := e.plain(HousekeeperAPIProfile)
	for _, k := range []string{"HOUSEKEEPER_AGENT_TOKEN_SHA256", "HOUSEKEEPER_POLLER_TOKEN_SHA256", "HOUSEKEEPER_WRITER_TOKEN_SHA256"} {
		if api[k] == oldAPI[k] {
			t.Fatalf("%s kept the old digest", k)
		}
	}
	for _, name := range []string{HousekeeperAPIProfile, HousekeeperAgentProfile, HousekeeperPollerProfile, HousekeeperWriterProfile} {
		if rep.Profiles[name] != "updated" {
			t.Fatalf("%s: %s", name, rep.Profiles[name])
		}
	}
	if e.bytes(HousekeeperGatewayProfile) != gwBefore || rep.Profiles[HousekeeperGatewayProfile] != "unchanged" {
		t.Fatal("the LLM profile has nothing to rotate")
	}
	if api["HOUSEKEEPER_OPERATOR_USER_IDS"] != "1001" || e.plain(HousekeeperAgentProfile)["HOUSEKEEPER_FORGE_TOKEN"] != hkiPushToken {
		t.Fatal("rotation must keep the operator and the forge credential")
	}
}

func TestHousekeeperInitRefusesForgeTokensWithTooMuchPower(t *testing.T) {
	cases := map[string]map[string]bool{
		"admin":    {"admin": true, "maintain": true, "push": true},
		"maintain": {"maintain": true, "push": true},
	}
	for name, perm := range cases {
		// An owner's fine-grained token that can still read the admin-only endpoints holds Administration.
		t.Run(name, func(t *testing.T) {
			e := newHKIEnv(t)
			e.srv.perms[hkiPushToken] = perm
			e.srv.adminAPI[hkiPushToken] = true
			_, err := RunHousekeeperInit(context.Background(), e.flags())
			if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "refusing") {
				t.Fatalf("a %s-capable token must be refused with the reason: %v", name, err)
			}
			assertNoSecrets(t, "error", err.Error())
			for _, n := range housekeeperNames() {
				if e.bytes(n) != "" {
					t.Fatalf("%s was written despite the refusal", n)
				}
			}
			if core := e.plain("hub-core"); core["HOUSEKEEPER_MODEL"] != "" {
				t.Fatal("hub-core was changed despite the refusal")
			}
		})
	}

	t.Run("no push", func(t *testing.T) {
		e := newHKIEnv(t)
		e.srv.perms[hkiPushToken] = map[string]bool{"pull": true}
		if _, err := RunHousekeeperInit(context.Background(), e.flags()); err == nil || !strings.Contains(err.Error(), "cannot push") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("classic token of an admin account", func(t *testing.T) {
		e := newHKIEnv(t)
		o := e.flags()
		o.ForgeToken = "gho_classic_admin_secret"
		e.srv.perms[o.ForgeToken] = map[string]bool{"admin": true, "maintain": true, "push": true}
		_, err := RunHousekeeperInit(context.Background(), o)
		if err == nil || !strings.Contains(err.Error(), "refusing") || !strings.Contains(err.Error(), "classic") || strings.Contains(err.Error(), "gho_classic") {
			t.Fatalf("a classic admin token cannot be limited and must be refused: %v", err)
		}
		if len(e.srv.probes) != 0 {
			t.Fatalf("a classic token is refused by role without probing: %v", e.srv.probes)
		}
	})
	t.Run("read token that can write is refused when the bogus ref reaches validation", func(t *testing.T) {
		e := newHKIEnv(t)
		e.srv.perms[hkiReadToken] = map[string]bool{"push": true, "pull": true}
		_, err := RunHousekeeperInit(context.Background(), e.flags())
		if err == nil || !strings.Contains(err.Error(), "read-only") || !strings.Contains(err.Error(), "422") {
			t.Fatalf("got %v", err)
		}
		assertNoSecrets(t, "error", err.Error())
	})
	t.Run("classic read token that can push", func(t *testing.T) {
		e := newHKIEnv(t)
		o := e.flags()
		o.ForgeReadToken = "gho_classic_read_secret"
		e.srv.perms[o.ForgeReadToken] = map[string]bool{"push": true, "pull": true}
		_, err := RunHousekeeperInit(context.Background(), o)
		if err == nil || !strings.Contains(err.Error(), "read-only") || strings.Contains(err.Error(), "gho_classic") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("same token for read and push", func(t *testing.T) {
		e := newHKIEnv(t)
		o := e.flags()
		o.ForgeReadToken = hkiPushToken
		if _, err := RunHousekeeperInit(context.Background(), o); err == nil || !strings.Contains(err.Error(), "different credential") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("classic token", func(t *testing.T) {
		e := newHKIEnv(t)
		o := e.flags()
		o.ForgeToken = "ghp_classic_secret_token"
		_, err := RunHousekeeperInit(context.Background(), o)
		if err == nil || !strings.Contains(err.Error(), "fine-grained") || strings.Contains(err.Error(), "ghp_classic") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("unknown token", func(t *testing.T) {
		e := newHKIEnv(t)
		o := e.flags()
		o.ForgeToken = "github_pat_not_known_value"
		_, err := RunHousekeeperInit(context.Background(), o)
		if err == nil || strings.Contains(err.Error(), "not_known_value") {
			t.Fatalf("got %v", err)
		}
	})
}

func TestHousekeeperInitAcceptsOwnerFineGrainedTokensProvenLimitedByProbes(t *testing.T) {
	e := newHKIEnv(t)
	// The owner's account is admin for every token it issues; the fake denies Administration and Contents write for
	// the read-only token because those scopes were not granted.
	e.srv.perms[hkiPushToken] = map[string]bool{"admin": true, "maintain": true, "push": true, "pull": true}
	e.srv.perms[hkiReadToken] = map[string]bool{"admin": true, "maintain": true, "push": true, "pull": true}
	e.srv.refStatus[hkiReadToken] = http.StatusForbidden
	o := e.flags()
	prompt := &hkiPrompt{}
	o.Prompt = prompt
	_, err := RunHousekeeperInit(context.Background(), o)
	if err != nil {
		t.Fatalf("an owner's fine-grained tokens proven limited by probes must be accepted: %v", err)
	}
	if e.plain(HousekeeperAgentProfile)["HOUSEKEEPER_FORGE_TOKEN"] != hkiPushToken {
		t.Fatal("the accepted push token must be stored")
	}
	if e.plain(HousekeeperAPIProfile)["HOUSEKEEPER_FORGE_READ_TOKEN"] != hkiReadToken {
		t.Fatal("the accepted read-only token must be stored")
	}
	if out := prompt.out.String(); !strings.Contains(out, "single-owner") || !strings.Contains(out, "capability probes") {
		t.Fatalf("the operator must be told why an owner role was accepted: %q", out)
	}
	wantProbes := map[string]bool{
		"GET /repos/acme/factory/hooks": true, "GET /repos/acme/factory/branches/main/protection": true, "POST /repos/acme/factory/git/refs": true,
	}
	for _, p := range e.srv.probes {
		if !wantProbes[p] {
			t.Fatalf("unexpected probe %q", p)
		}
	}
}

func TestHousekeeperInitOwnerReadTokenThatCanWriteIsRefusedOn422AcceptedOn403(t *testing.T) {
	owner := map[string]bool{"admin": true, "maintain": true, "push": true, "pull": true}
	for status, wantRefused := range map[int]bool{http.StatusUnprocessableEntity: true, http.StatusCreated: true, http.StatusForbidden: false, http.StatusNotFound: false} {
		e := newHKIEnv(t)
		e.srv.perms[hkiPushToken] = owner
		e.srv.perms[hkiReadToken] = owner
		e.srv.refStatus[hkiReadToken] = status
		// Probes only ever address the read token's bogus ref; the push token is never write-probed.
		_, err := RunHousekeeperInit(context.Background(), e.flags())
		if refused := err != nil; refused != wantRefused {
			t.Fatalf("bogus-ref status %d: refused=%t, want %t (%v)", status, refused, wantRefused, err)
		}
		if err != nil && !strings.Contains(err.Error(), "read-only") {
			t.Fatalf("status %d: %v", status, err)
		}
	}
}

func TestHousekeeperInitSkippedReadTokenOmitsRepoAndWarns(t *testing.T) {
	e := newHKIEnv(t)
	o := e.flags()
	o.ForgeReadToken, o.SkipReadToken = "", true
	rep, err := RunHousekeeperInit(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	api := e.plain(HousekeeperAPIProfile)
	if _, ok := api["HOUSEKEEPER_FORGE_READ_TOKEN"]; ok || api["HOUSEKEEPER_FORGE_REPO"] != "" || rep.ForgeReadToken != "skipped" {
		t.Fatalf("api=%v rep=%+v", api, rep)
	}
	if len(rep.Warnings) != 1 || !strings.Contains(rep.Warnings[0], "handed off") {
		t.Fatalf("warnings: %v", rep.Warnings)
	}
	// Non-interactive without any read-token decision is an error, never a silent skip.
	e2 := newHKIEnv(t)
	o = e2.flags()
	o.ForgeReadToken = ""
	if _, err := RunHousekeeperInit(context.Background(), o); err == nil || !strings.Contains(err.Error(), "--skip-read-token") {
		t.Fatalf("got %v", err)
	}
}

func TestHousekeeperInitTelegramDiscoveryIgnoresGroupsBotsAndDeclinedUsers(t *testing.T) {
	e := newHKIEnv(t)
	e.srv.updates = []map[string]any{
		hkiMessage(20, "group", -100123, 5005, false, "Mallory"),
		hkiMessage(21, "private", 6006, 6006, true, "Robot"),
		hkiMessage(22, "private", 7007, 8008, false, "Forwarder"), // chat and sender differ
		hkiMessage(23, "private", 3003, 3003, false, "Stranger"),
		hkiMessage(24, "private", 2002, 2002, false, "Grace"),
		hkiMessage(25, "private", 9009, 9009, false, "Later"),
	}
	prompt := &hkiPrompt{tty: true, lines: []string{"no", "yes"}}
	o := e.flags()
	o.OperatorUserID = ""
	o.Prompt = prompt
	rep, err := RunHousekeeperInit(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OperatorDiscovered {
		t.Fatal("operator not discovered")
	}
	poller, api := e.plain(HousekeeperPollerProfile), e.plain(HousekeeperAPIProfile)
	if poller["TELEGRAM_OPERATOR_USER_IDS"] != "2002" || poller["TELEGRAM_OPERATOR_CHAT_ID"] != "2002" || api["HOUSEKEEPER_OPERATOR_USER_IDS"] != "2002" {
		t.Fatalf("the wrong operator was captured: %v %v", poller, api)
	}
	out := prompt.out.String()
	for _, shown := range []string{"3003", "Stranger", "2002", "Grace"} {
		if !strings.Contains(out, shown) {
			t.Fatalf("%q not shown for confirmation", shown)
		}
	}
	for _, hidden := range []string{"5005", "Mallory", "6006", "8008", "Forwarder", "9009"} {
		if strings.Contains(out, hidden) {
			t.Fatalf("%q must never be offered as operator", hidden)
		}
	}
	if got := e.srv.ackOffsets[len(e.srv.ackOffsets)-1]; got != 25 {
		t.Fatalf("the accepted update must be acknowledged (offset 25), got %d", got)
	}
}

func TestHousekeeperInitTelegramDiscoveryBoundedAndNeedsTerminal(t *testing.T) {
	e := newHKIEnv(t)
	o := e.flags()
	o.OperatorUserID = ""
	o.DiscoverTimeout = 400 * time.Millisecond
	o.Prompt = &hkiPrompt{tty: true}
	started := time.Now()
	_, err := RunHousekeeperInit(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), "no usable message reached the bot") || !strings.Contains(err.Error(), "delivered no updates at all") || time.Since(started) > 5*time.Second {
		t.Fatalf("got %v after %s", err, time.Since(started))
	}
	o.Prompt = nil
	if _, err := RunHousekeeperInit(context.Background(), o); err == nil || !strings.Contains(err.Error(), "--operator-user-id") {
		t.Fatalf("got %v", err)
	}
	if e.bytes(HousekeeperPollerProfile) != "" {
		t.Fatal("nothing may be written before the operator is known")
	}
}

func TestHousekeeperInitOperatorFlags(t *testing.T) {
	e := newHKIEnv(t)
	o := e.flags()
	o.OperatorUserID, o.OperatorChatID = "1001", "1001"
	if _, err := RunHousekeeperInit(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if got := e.plain(HousekeeperPollerProfile); got["TELEGRAM_OPERATOR_CHAT_ID"] != "1001" {
		t.Fatalf("%v", got)
	}
	for _, bad := range [][2]string{{"-100200", ""}, {"", "abc"}, {"x", "1001"}} {
		o := e.flags()
		o.OperatorChatID, o.OperatorUserID = bad[0], bad[1]
		if _, err := RunHousekeeperInit(context.Background(), o); err == nil {
			t.Fatalf("operator ids %v must be refused", bad)
		}
	}
}

func TestHousekeeperInitRefusesTheHermesBotEarly(t *testing.T) {
	e := newHKIEnv(t)
	e.srv.botToken = hkiHermesBot
	o := e.flags()
	o.TelegramBotToken = hkiHermesBot
	_, err := RunHousekeeperInit(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), "Hermes bot") || strings.Contains(err.Error(), hkiHermesBot) {
		t.Fatalf("got %v", err)
	}
	if e.bytes(HousekeeperPollerProfile) != "" {
		t.Fatal("nothing may be written")
	}
}

func TestHousekeeperInitRejectsBadTelegramAndSharedProviderKey(t *testing.T) {
	e := newHKIEnv(t)
	o := e.flags()
	o.TelegramBotToken = "4242:wrong-secret"
	_, err := RunHousekeeperInit(context.Background(), o)
	if err == nil || strings.Contains(err.Error(), "wrong-secret") || !strings.Contains(err.Error(), "not accepted") {
		t.Fatalf("got %v", err)
	}
	o = e.flags()
	o.TelegramBotToken = "not-a-token"
	if _, err := RunHousekeeperInit(context.Background(), o); err == nil || strings.Contains(err.Error(), "not-a-token") {
		t.Fatalf("got %v", err)
	}
	for name, set := range map[string]func(*HousekeeperInitOptions){
		"minimax": func(o *HousekeeperInitOptions) { o.MinimaxKey = "sk-hermes-own-key" },
		"zai":     func(o *HousekeeperInitOptions) { o.ZaiKey = "sk-hermes-own-key" },
	} {
		o = e.flags()
		set(&o)
		if _, err := RunHousekeeperInit(context.Background(), o); err == nil || !strings.Contains(err.Error(), "dedicated") || strings.Contains(err.Error(), "sk-hermes-own-key") {
			t.Fatalf("%s: got %v", name, err)
		}
	}
	o = e.flags()
	o.ZaiKey = hkiMinimaxKey
	if _, err := RunHousekeeperInit(context.Background(), o); err == nil || !strings.Contains(err.Error(), "different keys") || strings.Contains(err.Error(), hkiMinimaxKey) {
		t.Fatalf("the two provider keys must differ: %v", err)
	}
	o = e.flags()
	o.Model = "claude"
	if _, err := RunHousekeeperInit(context.Background(), o); err == nil || !strings.Contains(err.Error(), "<provider>/<model>") {
		t.Fatalf("got %v", err)
	}
}

func TestHousekeeperInitWithholdsComposeProfileUntilBothDigestsExist(t *testing.T) {
	e := newHKIEnv(t)
	e.published = false
	rep, err := RunHousekeeperInit(context.Background(), e.flags())
	if err != nil {
		t.Fatalf("unpublished images must not fail init: %v", err)
	}
	if rep.Status != "pending-images" || rep.HousekeeperImages != "pending" || rep.ComposeProfileEnabled {
		t.Fatalf("report: %+v", rep)
	}
	core := e.plain("hub-core")
	if core["COMPOSE_PROFILES"] != "monitoring" || core[housekeeperDigestKey] != "" || core[housekeeperHubDigestKey] != "" {
		t.Fatalf("the profile must stay disabled without digests: %v", core)
	}
	if core["HOUSEKEEPER_MODEL"] != hkiModel || core["HOUSEKEEPER_FALLBACK_MODEL"] != hkiFallback || core["HOUSEKEEPER_FORGE_REPO"] != hkiRepo {
		t.Fatalf("the other keys must still be written: %v", core)
	}
	e.assertConsistent(t)
	joined := strings.Join(rep.ManualRemainder, "\n")
	if !strings.Contains(joined, "Hub Images") || !strings.Contains(joined, "rerun") {
		t.Fatalf("remainder: %v", rep.ManualRemainder)
	}

	// An explicit run id that does not publish them is an error, not a silent skip.
	o := e.opts()
	o.DigestsRunID = "42"
	if _, err := RunHousekeeperInit(context.Background(), o); err == nil || !strings.Contains(err.Error(), "--digests-run 42") {
		t.Fatalf("got %v", err)
	}

	// Once published, the same command enables the profile and leaves the profiles untouched.
	e.published = true
	rep, err = RunHousekeeperInit(context.Background(), e.opts())
	if err != nil {
		t.Fatal(err)
	}
	core = e.plain("hub-core")
	if rep.Status != "ready" || rep.HubCore != "updated" || core["COMPOSE_PROFILES"] != "monitoring,housekeeper" ||
		core[housekeeperDigestKey] != hkiHousekeepD || core[housekeeperHubDigestKey] != hkiHubD {
		t.Fatalf("rep=%+v core=%v", rep, core)
	}
	for name, st := range rep.Profiles {
		if st != "unchanged" {
			t.Fatalf("%s: %s", name, st)
		}
	}
	// Existing digests are kept (no silent bump) and COMPOSE_PROFILES is never duplicated.
	e.published = false
	rep, err = RunHousekeeperInit(context.Background(), e.opts())
	if err != nil || rep.HubCore != "unchanged" || e.plain("hub-core")["COMPOSE_PROFILES"] != "monitoring,housekeeper" {
		t.Fatalf("rep=%+v err=%v", rep, err)
	}
}

func TestHousekeeperInitFailsClosedWithoutHubCore(t *testing.T) {
	e := newHKIEnv(t)
	prof, _ := FindProfile(e.repo, "hub-core")
	if err := os.Remove(prof.FilePath); err != nil {
		t.Fatal(err)
	}
	if _, err := RunHousekeeperInit(context.Background(), e.flags()); err == nil || !strings.Contains(err.Error(), "hub-core") {
		t.Fatalf("got %v", err)
	}
}

func TestHousekeeperInitRequiresInputWithoutTerminal(t *testing.T) {
	e := newHKIEnv(t)
	cases := map[string]func(o *HousekeeperInitOptions){
		"bot":     func(o *HousekeeperInitOptions) { o.TelegramBotToken = "" },
		"forge":   func(o *HousekeeperInitOptions) { o.ForgeToken = "" },
		"minimax": func(o *HousekeeperInitOptions) { o.MinimaxKey = "" },
		"zai":     func(o *HousekeeperInitOptions) { o.ZaiKey = "" },
		"both":    func(o *HousekeeperInitOptions) { o.MinimaxKey, o.ZaiKey = "", "" },
	}
	for name, mutate := range cases {
		o := e.flags()
		mutate(&o)
		o.Prompt = &hkiPrompt{tty: false}
		if _, err := RunHousekeeperInit(context.Background(), o); err == nil {
			t.Fatalf("%s: a missing value without a terminal must fail", name)
		}
	}
}

func TestHousekeeperInitModelChainRules(t *testing.T) {
	e := newHKIEnv(t)
	bad := []struct {
		name, model, fallback, want string
	}{
		{"same provider", "minimax-code/MiniMax-M3", "minimax-code/MiniMax-M4", "other provider"},
		{"unsupported provider", "anthropic/claude-sonnet-4-5", "", "minimax-code or zai"},
		{"unsupported fallback", "", "openai/gpt-5", "minimax-code or zai"},
		{"not a selector", "claude", "", "<provider>/<model>"},
		{"unknown to omp", "minimax-code/MiniMax-M99", "", "not in the omp catalog"},
		{"unknown fallback to omp", "", "zai/glm-99", "not in the omp catalog"},
	}
	for _, c := range bad {
		o := e.flags()
		o.Model, o.FallbackModel = c.model, c.fallback
		if _, err := RunHousekeeperInit(context.Background(), o); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: got %v, want %q", c.name, err, c.want)
		}
	}
	for _, n := range housekeeperNames() {
		if e.bytes(n) != "" {
			t.Fatalf("%s was written despite a rejected chain", n)
		}
	}

	// Only the primary given on the other provider: the fallback is derived from the first provider.
	o := e.flags()
	o.Model = "zai/glm-5.3"
	rep, err := RunHousekeeperInit(context.Background(), o)
	if err != nil {
		t.Fatalf("zai primary: %v", err)
	}
	if rep.Model != "zai/glm-5.3" || rep.FallbackModel != DefaultHousekeeperModel {
		t.Fatalf("chain: %s -> %s", rep.Model, rep.FallbackModel)
	}
	if core := e.plain("hub-core"); core["HOUSEKEEPER_MODEL"] != "zai/glm-5.3" || core["HOUSEKEEPER_FALLBACK_MODEL"] != DefaultHousekeeperModel {
		t.Fatalf("hub-core chain: %v", core)
	}
	// A rerun without model flags keeps the stored chain.
	rep, err = RunHousekeeperInit(context.Background(), e.opts())
	if err != nil || rep.Model != "zai/glm-5.3" || rep.FallbackModel != DefaultHousekeeperModel || rep.HubCore != "unchanged" {
		t.Fatalf("rerun: %+v %v", rep, err)
	}
	// A failing or absent omp never blocks init: the check is best effort.
	o = e.flags()
	o.Model, o.FallbackModel = "minimax-code/MiniMax-M99", ""
	o.RunOmp = func(context.Context, string, []string, io.Reader) (string, string, error) {
		return "", "", errors.New("omp: command not found")
	}
	if _, err := RunHousekeeperInit(context.Background(), o); err != nil {
		t.Fatalf("an unavailable omp must not block init: %v", err)
	}
	o.RunOmp, o.Model = nil, "minimax-code/MiniMax-M98"
	if _, err := RunHousekeeperInit(context.Background(), o); err != nil {
		t.Fatalf("a missing omp must not block init: %v", err)
	}
}

func TestHousekeeperInitChainNeedsBothProviderKeys(t *testing.T) {
	e := newHKIEnv(t)
	for name, c := range map[string]struct {
		set  func(*HousekeeperInitOptions)
		want string
	}{
		"zai key missing":     {func(o *HousekeeperInitOptions) { o.ZaiKey = "" }, HousekeeperZaiKey},
		"minimax key missing": {func(o *HousekeeperInitOptions) { o.MinimaxKey = "" }, HousekeeperMinimaxKey},
	} {
		o := e.flags()
		c.set(&o)
		_, err := RunHousekeeperInit(context.Background(), o)
		if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "other provider") {
			t.Fatalf("%s: got %v", name, err)
		}
		assertNoSecrets(t, name, err.Error())
	}
	// A provider the operator skipped at the prompt is refused the same way.
	o := e.opts()
	o.TelegramBotToken, o.ForgeToken, o.ForgeReadToken, o.OperatorUserID = hkiBotToken, hkiPushToken, hkiReadToken, "1001"
	p := &hkiPrompt{tty: true, secrets: []string{"", hkiZaiKey}}
	o.Prompt = p
	if _, err := RunHousekeeperInit(context.Background(), o); err == nil || !strings.Contains(err.Error(), HousekeeperMinimaxKey) {
		t.Fatalf("skipped key: got %v", err)
	}
	if !strings.Contains(p.out.String(), "MiniMax and Z.ai") {
		t.Fatalf("the prompt must explain that both keys are needed: %s", p.out.String())
	}
	for _, n := range housekeeperNames() {
		if e.bytes(n) != "" {
			t.Fatalf("%s was written despite the missing key", n)
		}
	}
}

func TestHousekeeperInitReplacesOneProviderKeyOnly(t *testing.T) {
	e := newHKIEnv(t)
	if _, err := RunHousekeeperInit(context.Background(), e.flags()); err != nil {
		t.Fatal(err)
	}
	// Keys come from the existing profile, so a rerun with no secrets leaves it untouched.
	rep, err := RunHousekeeperInit(context.Background(), e.opts())
	if err != nil || rep.Profiles[HousekeeperGatewayProfile] != "unchanged" {
		t.Fatalf("rerun: %+v %v", rep, err)
	}
	const rotated = "fixture-minimax-credential-rotated"
	o := e.opts()
	o.MinimaxKey, o.ReplaceMinimaxKey = rotated, true
	rep, err = RunHousekeeperInit(context.Background(), o)
	if err != nil || rep.Profiles[HousekeeperGatewayProfile] != "updated" {
		t.Fatalf("replace: %+v %v", rep, err)
	}
	if gw := e.plain(HousekeeperGatewayProfile); gw[HousekeeperMinimaxKey] != rotated || gw[HousekeeperZaiKey] != hkiZaiKey {
		t.Fatal("only the MiniMax key may change")
	}
	// --reconfigure without a new value and without a terminal cannot silently keep the old key.
	o = e.opts()
	o.ReplaceZaiKey = true
	if _, err := RunHousekeeperInit(context.Background(), o); err == nil || !strings.Contains(err.Error(), HousekeeperZaiKey) {
		t.Fatalf("replace without a value: %v", err)
	}
}

func TestParseGitHubRemote(t *testing.T) {
	good := map[string]string{
		"https://github.com/acme/factory.git":      "acme/factory",
		"https://github.com/acme/factory":          "acme/factory",
		"https://user:tok@github.com/acme/f.x.git": "acme/f.x",
		"git@github.com:acme/factory.git":          "acme/factory",
		"ssh://git@github.com/acme/factory.git":    "acme/factory",
	}
	for in, want := range good {
		if got, ok := ParseGitHubRemote(in); !ok || got != want {
			t.Errorf("%q -> %q %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "https://gitlab.com/acme/factory.git", "https://github.com/acme", "https://github.com/a/b/c", "/local/path", "https://evilgithub.com/a/b"} {
		if got, ok := ParseGitHubRemote(in); ok {
			t.Errorf("%q must be rejected, got %q", in, got)
		}
	}
	_, err := DetectGitHubRepo(context.Background(), func(context.Context, string, []string, io.Reader) (string, string, error) {
		return "https://user:topsecret@gitlab.example/acme/factory.git\n", "", nil
	}, ".")
	if err == nil || strings.Contains(err.Error(), "topsecret") {
		t.Fatalf("got %v", err)
	}
}

func TestHousekeeperAPIBaseMustBeHTTPSOrLoopback(t *testing.T) {
	for _, bad := range []string{"http://api.telegram.org", "ftp://x", "https://user:pw@x.test", "https://x.test?q=1"} {
		if _, err := checkAPIBase(bad, defaultTelegramAPI, "base"); err == nil {
			t.Errorf("%q must be rejected", bad)
		}
	}
	for _, good := range []string{"", "https://api.telegram.org/", "http://127.0.0.1:8080", "http://localhost:9"} {
		if _, err := checkAPIBase(good, defaultTelegramAPI, "base"); err != nil {
			t.Errorf("%q: %v", good, err)
		}
	}
}
