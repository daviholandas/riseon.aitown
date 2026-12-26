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

// releaseHarness wires the three apply handlers to a scripted plan.
type releaseHarness struct {
	*watchHarness
	plan     ApplyPlan // guarded by mu
	planErr  error     // guarded by mu
	applied  []string  // guarded by mu
	approved []string  // guarded by mu
}

var (
	releaseRev = strings.Repeat("a1", 20)
	currentRev = strings.Repeat("b2", 20)
)

func newReleaseHarness(t *testing.T, path string, autoApply bool) *releaseHarness {
	t.Helper()
	h := &releaseHarness{}
	h.watchHarness = newWatchHarness(t, func(c *BotConfig) {
		c.AutoWorkStatePath, c.AutoApply = path, autoApply
		c.Handlers.ApplyPlan = func(context.Context) (ApplyPlan, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.plan, h.planErr
		}
		record := func(list *[]string) func(context.Context, string) (ApplyPlan, error) {
			return func(_ context.Context, short string) (ApplyPlan, error) {
				h.mu.Lock()
				defer h.mu.Unlock()
				*list = append(*list, short)
				return ApplyPlan{Status: "applied", TargetRevision: releaseRev, HealthOK: true}, nil
			}
		}
		c.Handlers.ApplyExec = record(&h.applied)
		c.Handlers.ApplyWithApproval = record(&h.approved)
	})
	return h
}

func (h *releaseHarness) setPlan(status string, mutate func(*ApplyPlan)) {
	p := ApplyPlan{Status: status, CurrentRevision: currentRev, TargetRevision: releaseRev}
	if mutate != nil {
		mutate(&p)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.plan = p
}

// run ticks once, joins any started job and returns what was sent and called.
func (h *releaseHarness) run() (out string, buttons []string, n int, applied, approved string) {
	h.tick()
	h.bot.wg.Wait()
	out, buttons, n = h.drain()
	h.mu.Lock()
	defer h.mu.Unlock()
	return out, buttons, n, strings.Join(h.applied, ","), strings.Join(h.approved, ",")
}

func savedState(t *testing.T, path string) autoWorkState {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("state file mode: %v err=%v", info, err)
	}
	return loadAutoWorkState(path)
}

func TestBotReleaseWatchAutoApply(t *testing.T) {
	short := shortSHA(releaseRev)
	path := filepath.Join(t.TempDir(), "autowork.json")
	first := newReleaseHarness(t, path, true)
	first.setPlan("planned", nil)
	if _, _, _, applied, approved := first.run(); applied != short || approved != "" {
		t.Fatalf("applied=%q approved=%q", applied, approved)
	}
	if st := savedState(t, path); st.HandledReleaseRev != releaseRev || st.AutoApply != nil || st.Enabled != nil {
		t.Fatalf("saved state: %+v", st)
	}
	if _, _, n, applied, _ := first.run(); n != 0 || applied != short {
		t.Fatalf("repeat tick: n=%d applied=%q", n, applied)
	}

	second := newReleaseHarness(t, path, true)
	second.setPlan("planned", nil)
	if out, _, n, applied, _ := second.run(); n != 0 || applied != "" {
		t.Fatalf("restart re-applied: n=%d applied=%q %s", n, applied, out)
	}
}

func TestBotReleaseWatchAutoApplyOffAlerts(t *testing.T) {
	short := shortSHA(releaseRev)
	for _, tc := range []struct {
		name, button string
		tierD        bool
	}{
		{"tiers 0ABC", "hk:act:apply:" + short, false},
		{"tier D", "hk:act:apply-d:" + short, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReleaseHarness(t, "", false)
			h.setPlan("planned", func(p *ApplyPlan) { p.RequiresOperatorApproval = tc.tierD })
			out, buttons, n, applied, approved := h.run()
			if n != 1 || applied != "" || approved != "" || !strings.Contains(out, short) {
				t.Fatalf("n=%d applied=%q approved=%q %s", n, applied, approved, out)
			}
			want := tc.button + " hk:v:apply:plan hk:act:autoapply:on"
			if got := strings.Join(buttons, " "); got != want {
				t.Fatalf("buttons %q, want %q", got, want)
			}
			if _, _, n, _, _ := h.run(); n != 0 {
				t.Fatalf("alerted twice: n=%d", n)
			}
		})
	}
}

func TestBotReleaseWatchTierDWaitsForCI(t *testing.T) {
	short := shortSHA(releaseRev)
	path := filepath.Join(t.TempDir(), "autowork.json")
	first := newReleaseHarness(t, path, true)
	first.setPlan("waiting_ci", func(p *ApplyPlan) { p.RequiresOperatorApproval = true })
	if out, _, n, applied, approved := first.run(); n != 0 || applied+approved != "" {
		t.Fatalf("waiting_ci must be silent: n=%d %s", n, out)
	}
	if rev := first.bot.getHandledReleaseRev(); rev != "" {
		t.Fatalf("waiting_ci marked %q handled", rev)
	}
	first.setPlan("planned", func(p *ApplyPlan) { p.RequiresOperatorApproval = true })
	if out, _, _, applied, approved := first.run(); approved != short || applied != "" || !strings.Contains(out, "bot aprovador") {
		t.Fatalf("applied=%q approved=%q %s", applied, approved, out)
	}
	if st := savedState(t, path); st.HandledReleaseRev != releaseRev {
		t.Fatalf("saved state: %+v", st)
	}

	second := newReleaseHarness(t, path, true)
	second.setPlan("planned", func(p *ApplyPlan) { p.RequiresOperatorApproval = true })
	if out, _, n, _, approved := second.run(); n != 0 || approved != "" {
		t.Fatalf("restart re-prompted: n=%d approved=%q %s", n, approved, out)
	}
}

func TestBotReleaseWatchBlockedAlertsOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "autowork.json")
	h := newReleaseHarness(t, path, true)
	h.setPlan("blocked", func(p *ApplyPlan) {
		p.BlockedFiles = []string{"terraform/main.tf"}
		for i := range 11 {
			p.BlockedFiles = append(p.BlockedFiles, fmt.Sprintf("bootstrap/f%02d", i))
		}
	})
	out, buttons, n, applied, approved := h.run()
	if n != 1 || applied+approved != "" || !strings.Contains(out, "terraform/main.tf") ||
		!strings.Contains(out, "bootstrap/f08") || strings.Contains(out, "bootstrap/f09") || !strings.Contains(out, "e mais 2") {
		t.Fatalf("n=%d %s", n, out)
	}
	if strings.Join(buttons, " ") != "hk:v:apply:plan" {
		t.Fatalf("buttons: %v", buttons)
	}
	if st := savedState(t, path); st.HandledReleaseRev != releaseRev {
		t.Fatalf("saved state: %+v", st)
	}
	if _, _, n, _, _ := h.run(); n != 0 {
		t.Fatalf("alerted twice: n=%d", n)
	}
}

func TestBotReleaseWatchUpToDateClearsHandled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "autowork.json")
	if err := os.WriteFile(path, []byte(`{"handled_release_rev":"`+releaseRev+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newReleaseHarness(t, path, true)
	h.setPlan("up-to-date", func(p *ApplyPlan) { p.CurrentRevision = releaseRev })
	if _, _, n, applied, approved := h.run(); n != 0 || applied+approved != "" {
		t.Fatalf("up-to-date acted: n=%d", n)
	}
	if st := savedState(t, path); st.HandledReleaseRev != "" {
		t.Fatalf("not cleared: %+v", st)
	}
}

func TestBotReleaseWatchDeferredAndRetried(t *testing.T) {
	h := newReleaseHarness(t, "", true)
	for _, status := range []string{"cooldown", "approval_required"} {
		h.setPlan(status, nil)
		if _, _, n, applied, _ := h.run(); n != 0 || applied != "" || h.bot.getHandledReleaseRev() != "" {
			t.Fatalf("%s must not consume the commit: n=%d applied=%q", status, n, applied)
		}
	}
	h.setPlan("planned", nil)
	h.mu.Lock()
	h.planErr = errors.New("socket down")
	h.mu.Unlock()
	if _, _, n, applied, _ := h.run(); n != 0 || applied != "" {
		t.Fatalf("plan error: n=%d applied=%q", n, applied)
	}

	// A failed defect read must not block the release check.
	h.mu.Lock()
	h.planErr, h.defectsErr = nil, errors.New("inspector down")
	h.mu.Unlock()

	// An active job defers the release to a later tick.
	h.bot.startWork(context.Background(), WorkRequest{Problem: "busy"})
	h.drain()
	h.tick()
	if rev := h.bot.getHandledReleaseRev(); rev != "" {
		t.Fatalf("busy bot consumed %q", rev)
	}
	h.finishJobs()
	h.drain()
	if _, _, _, applied, _ := h.run(); applied != shortSHA(releaseRev) {
		t.Fatalf("applied=%q", applied)
	}
}

func TestBotAutoApplyCommandAndCallbacks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "autowork.json")
	h := newReleaseHarness(t, path, true)
	ctx := context.Background()
	send := func(text string) string {
		h.bot.handleMessage(ctx, &tgMessage{Text: text})
		out, _, _ := h.drain()
		return out
	}

	if out := send("/autoapply"); !strings.Contains(out, "Auto-apply: ON") {
		t.Fatalf("default status: %s", out)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("status must not write state: %v", err)
	}
	if out := send("/autoapply off"); !strings.Contains(out, "Auto-apply: OFF") || h.bot.isAutoApplyEnabled() {
		t.Fatalf("off: %s", out)
	}
	if st := savedState(t, path); st.AutoApply == nil || *st.AutoApply || st.Enabled != nil {
		t.Fatalf("saved state: %+v", st)
	}
	if newReleaseHarness(t, path, true).bot.isAutoApplyEnabled() {
		t.Fatal("persisted OFF must win over the configured default")
	}
	if out := send("/autoapply maybe"); !strings.Contains(out, "Uso:") || h.bot.isAutoApplyEnabled() {
		t.Fatalf("invalid arg must not change state: %s", out)
	}
	if out := send("/autoapply on"); !strings.Contains(out, "Auto-apply: ON") {
		t.Fatalf("on: %s", out)
	}
	for _, mode := range []string{"off", "on"} {
		h.bot.handleCallback(ctx, &tgCallbackQuery{ID: "c", Data: "hk:act:autoapply:" + mode, Message: &tgMessage{MessageID: 1}})
		restarted := newReleaseHarness(t, path, mode != "on")
		if restarted.bot.isAutoApplyEnabled() != (mode == "on") {
			t.Fatalf("callback %s was not persisted", mode)
		}
	}
	if out := send("/help"); !strings.Contains(out, "/autoapply") {
		t.Fatalf("help: %s", out)
	}
	if out := send("/start"); !strings.Contains(out, "Auto-apply: ON") {
		t.Fatalf("home: %s", out)
	}
}

func TestBotReleaseStateIsBackwardCompatible(t *testing.T) {
	path := filepath.Join(t.TempDir(), "autowork.json")
	for _, content := range []string{
		`{"enabled":true,"seen_defects":["d_1"]}`,
		`{"enabled":true,"seen_defects":["d_1"],"handled_release_rev":"not-a-sha"}`,
		`{"enabled":true,"seen_defects":["d_1"],"handled_release_rev":"` + strings.ToUpper(releaseRev) + `"}`,
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		h := newReleaseHarness(t, path, true)
		if !h.bot.isAutoWorkEnabled() || !h.bot.isAutoApplyEnabled() || h.bot.getHandledReleaseRev() != "" || !h.bot.seenDefects["d_1"] {
			t.Fatalf("%s: autowork=%t autoapply=%t handled=%q", content,
				h.bot.isAutoWorkEnabled(), h.bot.isAutoApplyEnabled(), h.bot.getHandledReleaseRev())
		}
	}
}
