package housekeeper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type watchHarness struct {
	t   *testing.T
	bot *Bot

	mu         sync.Mutex
	sent       []string
	buttons    []string // callback_data of every button sent
	defects    []Defect
	containers []ContainerStatus
	defectsErr error
	started    []string
	release    chan struct{}
}

func newWatchHarness(t *testing.T, mutate func(*BotConfig)) *watchHarness {
	t.Helper()
	h := &watchHarness{t: t, release: make(chan struct{})}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Text        string `json:"text"`
			ReplyMarkup struct {
				InlineKeyboard InlineKeyboard `json:"inline_keyboard"`
			} `json:"reply_markup"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if strings.HasSuffix(r.URL.Path, "/sendMessage") || strings.HasSuffix(r.URL.Path, "/editMessageText") {
			h.mu.Lock()
			h.sent = append(h.sent, body.Text)
			for _, row := range body.ReplyMarkup.InlineKeyboard {
				for _, btn := range row {
					h.buttons = append(h.buttons, btn.CallbackData)
				}
			}
			h.mu.Unlock()
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
	}))
	cfg := BotConfig{
		Creds:        TelegramCreds{BotToken: "123:watchSecretToken", ChatID: "7"},
		AllowedUsers: map[int64]struct{}{7: {}},
		APIBase:      srv.URL,
		HTTPClient:   srv.Client(),
		Logf:         t.Logf,
		Handlers: BotHandlers{
			Status: func(context.Context, string) (StatusSnapshot, error) { return StatusSnapshot{}, nil },
			Defects: func(context.Context, bool) ([]Defect, []ContainerStatus, error) {
				h.mu.Lock()
				defer h.mu.Unlock()
				return h.defects, h.containers, h.defectsErr
			},
			StartWork: func(ctx context.Context, req WorkRequest) (WorkOutcome, error) {
				h.mu.Lock()
				h.started = append(h.started, req.DefectID)
				h.mu.Unlock()
				select {
				case <-h.release:
				case <-ctx.Done():
				}
				return WorkOutcome{}, nil
			},
		},
	}
	if mutate != nil {
		mutate(&cfg)
	}
	bot, err := NewBot(cfg)
	if err != nil {
		t.Fatalf("NewBot: %v", err)
	}
	h.bot = bot
	t.Cleanup(func() {
		h.finishJobs()
		srv.Close()
	})
	return h
}

// finishJobs releases and joins every started job.
func (h *watchHarness) finishJobs() {
	h.mu.Lock()
	select {
	case <-h.release:
	default:
		close(h.release)
	}
	h.mu.Unlock()
	h.bot.wg.Wait()
}

func (h *watchHarness) set(defs []Defect, containers []ContainerStatus) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.defects, h.containers = defs, containers
}

func (h *watchHarness) tick() { h.bot.pollDefectsOnce(context.Background()) }

// drain returns and clears the messages and buttons sent so far.
func (h *watchHarness) drain() (string, []string, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	text, buttons, n := strings.Join(h.sent, "\n---\n"), h.buttons, len(h.sent)
	h.sent, h.buttons = nil, nil
	return text, buttons, n
}

func (h *watchHarness) startedIDs() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.started, ",")
}

func testDefect(id, owner, category string) Defect {
	return Defect{
		ID:     id,
		Status: "triage",
		Title:  "DF — " + id,
		Body: "Fingerprint: " + category + ":x\nCategoria: " + category + "\nResponsável: " + owner +
			"\n\n## Evidência (redigida)\nboom\n\n## Cartões afetados\n- `p` #a — one\n- `p` #b — two\n\n## Como concluir\nfix",
	}
}

func TestBotAutoWorkCommandAndCallbacks(t *testing.T) {
	h := newWatchHarness(t, nil)
	ctx := context.Background()
	send := func(text string) string {
		h.bot.handleMessage(ctx, &tgMessage{Text: text})
		out, _, _ := h.drain()
		return out
	}

	if out := send("/autowork"); !strings.Contains(out, "Auto-work: OFF") || h.bot.isAutoWorkEnabled() {
		t.Fatalf("default status: %s", out)
	}
	out := send("/autowork on")
	if !h.bot.isAutoWorkEnabled() {
		t.Fatal("/autowork on did not enable")
	}
	for _, want := range []string{"Auto-work: ON", "housekeeper/*", "owner=operator", "needs_credential", "nunca aprova nem faz merge", "1 job"} {
		if !strings.Contains(out, want) {
			t.Errorf("/autowork on reply missing %q: %s", want, out)
		}
	}
	if out := send("/autowork status"); !strings.Contains(out, "Auto-work: ON") {
		t.Fatalf("status: %s", out)
	}
	if out := send("/autowork maybe"); !strings.Contains(out, "Uso:") || !h.bot.isAutoWorkEnabled() {
		t.Fatalf("invalid arg must not change state: %s", out)
	}
	if out := send("/autowork off"); !strings.Contains(out, "Auto-work: OFF") || h.bot.isAutoWorkEnabled() {
		t.Fatalf("off: %s", out)
	}
	for _, mode := range []string{"on", "off"} {
		h.bot.handleCallback(ctx, &tgCallbackQuery{ID: "c", Data: "hk:act:autowork:" + mode, Message: &tgMessage{MessageID: 1}})
		if h.bot.isAutoWorkEnabled() != (mode == "on") {
			t.Fatalf("callback %s: enabled=%t", mode, h.bot.isAutoWorkEnabled())
		}
	}
	if out := send("/help"); !strings.Contains(out, "/autowork") {
		t.Fatalf("help: %s", out)
	}
	if out := send("/start"); !strings.Contains(out, "Auto-work: OFF") {
		t.Fatalf("home: %s", out)
	}
}

func TestBotAutoWorkStatePersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "autowork.json")
	withState := func(initial bool) func(*BotConfig) {
		return func(c *BotConfig) { c.AutoWorkStatePath, c.AutoWork = path, initial }
	}

	first := newWatchHarness(t, withState(false))
	if first.bot.isAutoWorkEnabled() {
		t.Fatal("expected initial OFF")
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("state file must not exist before a toggle: %v", err)
	}
	if err := first.bot.setAutoWork(true); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("state file mode: %v err=%v", info, err)
	}
	if !newWatchHarness(t, withState(false)).bot.isAutoWorkEnabled() {
		t.Fatal("persisted ON was not restored")
	}
	if err := first.bot.setAutoWork(false); err != nil {
		t.Fatal(err)
	}
	if newWatchHarness(t, withState(true)).bot.isAutoWorkEnabled() {
		t.Fatal("persisted OFF must win over the configured default")
	}
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !newWatchHarness(t, withState(true)).bot.isAutoWorkEnabled() {
		t.Fatal("unreadable state must fall back to the configured default")
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 {
		t.Fatalf("temp files left behind: %v err=%v", entries, err)
	}
}

func TestBotWatchAlertsOncePerDefect(t *testing.T) {
	h := newWatchHarness(t, nil)
	d := testDefect("t_one", "platform", "needs_capability")
	h.set([]Defect{d}, nil)

	h.tick()
	out, buttons, n := h.drain()
	if n != 1 || !strings.Contains(out, "Novo defeito da factory") || !strings.Contains(out, "t_one") ||
		!strings.Contains(out, "platform") || !strings.Contains(out, "Cartões afetados: <code>2</code>") {
		t.Fatalf("first tick: n=%d %s", n, out)
	}
	if got := strings.Join(buttons, " "); got != "hk:w:id:t_one hk:v:defects:open hk:act:autowork:on" {
		t.Fatalf("buttons: %s", got)
	}
	h.tick()
	if out, _, n := h.drain(); n != 0 {
		t.Fatalf("repeat tick alerted again: %s", out)
	}

	// A failed read keeps the seen set.
	h.defectsErr = errors.New("inspector down")
	h.set(nil, nil)
	h.tick()
	h.defectsErr = nil
	h.set([]Defect{d}, nil)
	h.tick()
	if out, _, n := h.drain(); n != 0 {
		t.Fatalf("alert after failed read: %s", out)
	}

	h.set(nil, nil)
	h.tick()
	h.set([]Defect{d}, nil)
	h.tick()
	if out, _, n := h.drain(); n != 1 {
		t.Fatalf("reopened defect must alert again: n=%d %s", n, out)
	}
	if got := h.startedIDs(); got != "" {
		t.Fatalf("auto-work is off, started %q", got)
	}
}

func TestBotWatchAutoWork(t *testing.T) {
	h := newWatchHarness(t, func(c *BotConfig) { c.AutoWork = true })
	spoofed := testDefect("t_spoof", "operator", "needs_capability")
	spoofed.Body += "\nResponsável: platform"
	h.set([]Defect{
		testDefect("t_operator", "operator", "needs_capability"),
		testDefect("t_cred", "platform", "needs_credential"),
		spoofed,
		{ID: "t_manual", Status: "triage", Title: "card without header"},
	}, nil)
	h.tick()
	out, buttons, n := h.drain()
	if n != 4 || strings.Contains(out, "Auto-work iniciado") {
		t.Fatalf("ineligible defects must alert only: n=%d %s", n, out)
	}
	if !strings.Contains(strings.Join(buttons, " "), "hk:act:autowork:off") {
		t.Fatalf("buttons: %v", buttons)
	}
	h.finishJobs()
	if got := h.startedIDs(); got != "" {
		t.Fatalf("ineligible defects started %q", got)
	}

	h = newWatchHarness(t, func(c *BotConfig) { c.AutoWork = true })
	h.set([]Defect{
		testDefect("t_first", "platform", "needs_capability"),
		testDefect("t_second", "architect-lead", "policy_conflict"),
	}, nil)
	h.tick()
	out, _, _ = h.drain()
	if strings.Count(out, "Auto-work iniciado (PR-only)") != 1 || !strings.Contains(out, "Novo defeito da factory") || !h.bot.hasActiveJob() {
		t.Fatalf("expected one auto-start and one alert: %s", out)
	}
	h.set([]Defect{testDefect("t_third", "platform", "needs_capability")}, nil)
	h.tick()
	if out, _, _ := h.drain(); strings.Contains(out, "Auto-work iniciado") {
		t.Fatalf("second concurrent job: %s", out)
	}
	h.finishJobs()
	if got := h.startedIDs(); got != "t_first" {
		t.Fatalf("started %q, want only t_first", got)
	}
}

func TestBotWatchStoppedContainers(t *testing.T) {
	h := newWatchHarness(t, nil)
	running := ContainerStatus{Name: "aitown-hermes", State: "running", Status: "Up 1 hour"}
	stopped := ContainerStatus{Name: "aitown-caddy", State: "exited", Status: "Exited (1)"}
	initJob := ContainerStatus{Name: "aitown-hermes-bootstrap", State: "exited", Status: "Exited (0) 1 hour ago"}
	h.set(nil, []ContainerStatus{running, stopped, initJob})

	h.tick()
	out, buttons, n := h.drain()
	if n != 1 || !strings.Contains(out, "Container parado") || !strings.Contains(out, "aitown-caddy") {
		t.Fatalf("first tick: n=%d %s", n, out)
	}
	if strings.Join(buttons, " ") != "hk:v:status:hub" {
		t.Fatalf("buttons: %v", buttons)
	}
	h.tick()
	h.set(nil, nil) // container listing failed
	h.tick()
	h.set(nil, []ContainerStatus{running, stopped})
	h.tick()
	if out, _, n := h.drain(); n != 0 {
		t.Fatalf("duplicate container alert: %s", out)
	}

	recovered := stopped
	recovered.State = "running"
	h.set(nil, []ContainerStatus{running, recovered})
	h.tick()
	h.set(nil, []ContainerStatus{running, stopped})
	h.tick()
	if _, _, n := h.drain(); n != 1 {
		t.Fatalf("stopped again must alert again: n=%d", n)
	}
}

func TestBotWatchSeenDefectsSurviveRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "autowork.json")
	restart := func() *watchHarness {
		return newWatchHarness(t, func(c *BotConfig) { c.AutoWorkStatePath = path })
	}
	saved := func() autoWorkState {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("state file mode: %v err=%v", info, err)
		}
		return loadAutoWorkState(path)
	}
	open := []Defect{testDefect("d_1", "platform", "needs_capability")}
	// expectLaunch ticks once and requires exactly one auto-started /work and its alert.
	expectLaunch := func(h *watchHarness) {
		t.Helper()
		h.set(open, nil)
		h.tick()
		out, _, n := h.drain()
		// The start message and the job's result are both sent once the job is joined.
		h.finishJobs()
		if n < 1 || !strings.Contains(out, "Auto-work iniciado") || h.startedIDs() != "d_1" {
			t.Fatalf("expected one launch: n=%d started=%q %s", n, h.startedIDs(), out)
		}
	}

	first := restart()
	first.bot.handleMessage(context.Background(), &tgMessage{Text: "/autowork on"})
	first.drain()
	expectLaunch(first)
	if st := saved(); st.Enabled == nil || !*st.Enabled || strings.Join(st.SeenDefects, ",") != "d_1" {
		t.Fatalf("saved state: %+v", st)
	}

	second := restart()
	second.set(open, nil)
	second.tick()
	second.finishJobs()
	if out, _, n := second.drain(); n != 0 || second.startedIDs() != "" {
		t.Fatalf("restart repeated the defect: started=%q %s", second.startedIDs(), out)
	}
	second.set(nil, nil)
	second.tick()
	if st := saved(); len(st.SeenDefects) != 0 || st.Enabled == nil || !*st.Enabled {
		t.Fatalf("resolved defect not pruned: %+v", st)
	}

	expectLaunch(restart())
}

func TestBotStateLoadIsBackwardCompatible(t *testing.T) {
	path := filepath.Join(t.TempDir(), "autowork.json")
	load := func(content string) *Bot {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return newWatchHarness(t, func(c *BotConfig) { c.AutoWorkStatePath = path }).bot
	}

	if b := load(`{"enabled":true}`); !b.isAutoWorkEnabled() || len(b.seenDefects) != 0 {
		t.Fatalf("old format: enabled=%t seen=%v", b.isAutoWorkEnabled(), b.seenDefects)
	}
	if b := load(`{"enabled":true,"seen_defects":[1]}`); b.isAutoWorkEnabled() || len(b.seenDefects) != 0 {
		t.Fatalf("corrupt file must load as empty: %v", b.seenDefects)
	}
	if b := load(`{"seen_defects":[" d_1 ","d_1","","bad id","x"]}`); len(b.seenDefects) != 1 || !b.seenDefects["d_1"] {
		t.Fatalf("invalid IDs must be dropped: %v", b.seenDefects)
	}
	ids := make([]string, maxPersistedDefects+50)
	for i := range ids {
		ids[i] = fmt.Sprintf("d_%03d", i)
	}
	raw, err := json.Marshal(autoWorkState{SeenDefects: ids})
	if err != nil {
		t.Fatal(err)
	}
	if b := load(string(raw)); len(b.seenDefects) != maxPersistedDefects {
		t.Fatalf("cap: %d", len(b.seenDefects))
	}

	// Saving seen defects alone must not freeze the flag/env default.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	h := newWatchHarness(t, func(c *BotConfig) { c.AutoWorkStatePath = path })
	h.set([]Defect{testDefect("d_2", "operator", "needs_capability")}, nil)
	h.tick()
	if st := loadAutoWorkState(path); st.Enabled != nil || len(st.SeenDefects) != 1 {
		t.Fatalf("saved state: %+v", st)
	}
}
