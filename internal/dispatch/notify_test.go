package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
	"github.com/daviholandas/riseon.aitown/internal/tgview"
)

type sentNote struct {
	Text   string      `json:"text"`
	Silent bool        `json:"silent"`
	Rich   string      `json:"rich"`
	Rows   tgview.Rows `json:"rows"`
	Auth   string      `json:"-"`
}

// buttonURL is the address of the button with that label, or "".
func buttonURL(m queuedMessage, label string) string {
	for _, row := range m.Rows {
		for _, b := range row {
			if b.Label == label {
				return b.URL
			}
		}
	}
	return ""
}

func newNotifyFixture(t *testing.T, handler func(sentNote) (int, string)) (*fixture, *[]sentNote, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var notes []sentNote
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var n sentNote
		_ = json.Unmarshal(raw, &n)
		n.Auth = r.Header.Get("Authorization")
		mu.Lock()
		notes = append(notes, n)
		mu.Unlock()
		status, body := http.StatusOK, `{"ok":true}`
		if handler != nil {
			status, body = handler(n)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)

	f := newFixture(t)
	f.s.cfg.NotifyURL = srv.URL + "/notify/send"
	f.s.cfg.NotifyKey = "test-notify-caller-key-1234567890"
	f.s.notifyState = "on"
	f.s.notifyReason = ""
	f.s.view.Notifications = f.s.notifyStatusLocked()
	return f, &notes, &mu
}

func drainedQueue(s *Service) []queuedMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.data.Notify == nil {
		return nil
	}
	out := make([]queuedMessage, len(s.state.data.Notify.Queue))
	copy(out, s.state.data.Notify.Queue)
	return out
}

func TestNotifyBlockedEngineerDetailsAreEscapedAndConcise(t *testing.T) {
	f, _, _ := newNotifyFixture(t, nil)
	ready(f, "bug", testOwner)
	f.worker.hold = true
	f.until(t, func() bool { return len(f.worker.req) == 1 })
	clearQueue(f.s)
	id := f.worker.req[0].ID
	out := f.worker.results[id]
	out.State = "succeeded"
	longReason := "1. Ask <owner> @name " + strings.Repeat("detalhe ", 120)
	out.Summary = fmt.Sprintf(`{"role":"engineer","summary":"Waiting","tests_run":[{"command":"test","passed":true,"details":"ok"}],"risks":["CI pending"],"blocked":true,"blocked_reason":%q}`, longReason[:480])
	f.worker.results[id] = out
	f.until(t, f.blocked)
	tick(f, 1)
	q := drainedQueue(f.s)
	var text string
	for _, n := range q {
		if strings.Contains(n.Text, "Ask") {
			text = n.Text
		}
	}
	for _, want := range []string{"Ask &lt;owner&gt;", "@\u200bname", "Abra o painel"} {
		if !strings.Contains(text, want) {
			t.Fatalf("notification missing %q: %q", want, text)
		}
	}
	for _, forbid := range []string{"CI pending", "Teste:", "Risco:"} {
		if strings.Contains(text, forbid) {
			t.Fatalf("notification must omit %q: %q", forbid, text)
		}
	}
	longRun := &board.Run{BlockedReason: strings.Repeat("a", 800), Risks: []string{"risk"}, TestsRun: []board.RunTest{{Command: "cmd", Passed: true}}}
	msg := notifyBlockedData(longRun)
	if len([]rune(msg)) > 620 || strings.Contains(msg, "risk") || strings.Contains(msg, "cmd") {
		t.Fatalf("notifyBlockedData not trimmed or included extras (len=%d): %q", len([]rune(msg)), msg)
	}
}

func TestCleanOwnerTextRedactsTokenSplitByTerminalControl(t *testing.T) {
	token := "gh" + "p_" + strings.Repeat("A", 30)
	obfuscated := token[:10] + "\x1b[31m" + token[10:]
	if got := cleanOwnerText(obfuscated, 500); got != "[REDACTED]" {
		t.Fatalf("token was not redacted: %q", got)
	}
}

func clearQueue(s *Service) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.data.Notify != nil {
		s.state.data.Notify.Queue = nil
	}
}

func baselineRepo(s *Service, repo string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ns := s.ensureNotifyStateLocked()
	ns.BaselineRepos[repo] = true
}

func TestNotifyBaselineAndRepeatedTicks(t *testing.T) {
	f, _, _ := newNotifyFixture(t, nil)
	// First tick baselines existing items and sends nothing.
	tick(f, 1)
	if q := drainedQueue(f.s); len(q) != 0 {
		t.Fatalf("first tick queued %d messages: %+v", len(q), q)
	}
	// Repeated polls send nothing.
	tick(f, 2)
	if q := drainedQueue(f.s); len(q) != 0 {
		t.Fatalf("repeated ticks queued %d messages: %+v", len(q), q)
	}
}

func TestNotifyNewlyConnectedProjectBaselinesWithoutSpam(t *testing.T) {
	f, _, _ := newNotifyFixture(t, nil)
	tick(f, 1)
	// Pretend a second project was just added (not in BaselineRepos yet).
	second := "octo-org/second"
	f.s.mu.Lock()
	f.s.cfg.Projects = append(f.s.cfg.Projects, Project{Repo: second})
	f.s.projects[second] = Project{Repo: second}
	f.s.mu.Unlock()

	existing := board.Item{Repo: second, Number: 7, Title: "Old item", Stage: "pull-request", PR: &board.PR{Number: 9, URL: "https://github.com/octo-org/second/pull/9"}}
	f.s.mu.Lock()
	f.s.observeNotificationsLocked([]board.Item{existing}, nil, nil, nil)
	f.s.mu.Unlock()
	if q := drainedQueue(f.s); len(q) != 0 {
		t.Fatalf("new project baseline queued %d messages: %+v", len(q), q)
	}
	// Subsequent transition on the newly connected project DOES notify.
	moved := existing
	moved.Stage = "done"
	f.s.mu.Lock()
	f.s.observeNotificationsLocked([]board.Item{moved}, nil, nil, nil)
	f.s.mu.Unlock()
	q := drainedQueue(f.s)
	if len(q) != 1 || q[0].Kind != "done" || q[0].Silent {
		t.Fatalf("expected one audible done message, got %+v", q)
	}
}

func TestNotifyBaselineUnreadablePriorRecordAndAlreadyStaged(t *testing.T) {
	t.Run("unreadable issue at baseline is silent on first sight while new issue notifies", func(t *testing.T) {
		f, _, _ := newNotifyFixture(t, nil)
		unreadable := map[string]bool{key(testRepo, 55): true}
		f.s.mu.Lock()
		f.s.observeNotificationsLocked(nil, nil, unreadable, nil)
		// First sight of #55 (was unreadable during baseline): must be silent.
		oldItem := board.Item{Repo: testRepo, Number: 55, Title: "Old unreadable", Stage: "pull-request", PR: &board.PR{Number: 55, URL: "https://github.com/octo-org/example/pull/55"}}
		f.s.observeNotificationsLocked([]board.Item{oldItem}, nil, nil, nil)
		f.s.mu.Unlock()
		if q := drainedQueue(f.s); len(q) != 0 {
			t.Fatalf("expected no alert on first sight of baseline-unreadable issue, got %+v", q)
		}

		// A genuinely new issue entering pull-request still notifies.
		newItem := board.Item{Repo: testRepo, Number: 56, Title: "Brand new", Stage: "pull-request", PR: &board.PR{Number: 56, URL: "https://github.com/octo-org/example/pull/56"}}
		f.s.mu.Lock()
		f.s.observeNotificationsLocked([]board.Item{newItem}, nil, nil, nil)
		f.s.mu.Unlock()
		if q := drainedQueue(f.s); len(q) != 1 || q[0].Kind != "needs_owner" {
			t.Fatalf("expected alert for genuinely new issue, got %+v", q)
		}
	})

	t.Run("first sight of item with prior dispatcher record is silent", func(t *testing.T) {
		f, _, _ := newNotifyFixture(t, nil)
		baselineRepo(f.s, testRepo)
		item := board.Item{Repo: testRepo, Number: 60, Title: "Existing tracked", Stage: "pull-request", PR: &board.PR{Number: 60, URL: "https://github.com/octo-org/example/pull/60"}}
		f.s.mu.Lock()
		f.s.observeNotificationsLocked([]board.Item{item}, nil, nil, map[string]bool{key(testRepo, 60): true})
		f.s.mu.Unlock()
		if q := drainedQueue(f.s); len(q) != 0 {
			t.Fatalf("expected silent first sight for item with prior record, got %+v", q)
		}
	})

	t.Run("already staged item before baseline does not send PR merged when PullMerged is recorded later", func(t *testing.T) {
		f, _, _ := newNotifyFixture(t, nil)
		staged := board.Item{Repo: testRepo, Number: 61, Title: "Already staged", Stage: "staging", PR: &board.PR{Number: 61, URL: "https://github.com/octo-org/example/pull/61"}}
		f.s.mu.Lock()
		// Baseline records it in staging with PullMerged still false.
		f.s.observeNotificationsLocked([]board.Item{staged}, map[string]bool{key(testRepo, 61): false}, nil, nil)
		// Next tick records PullMerged = true while still in staging.
		f.s.observeNotificationsLocked([]board.Item{staged}, map[string]bool{key(testRepo, 61): true}, nil, nil)
		f.s.mu.Unlock()
		if q := drainedQueue(f.s); len(q) != 0 {
			t.Fatalf("expected no PR merged alert for already-staged item, got %+v", q)
		}
	})
}

func TestNotifyAllEventKinds(t *testing.T) {
	t.Run("plain move is silent", func(t *testing.T) {
		f, _, _ := newNotifyFixture(t, nil)
		baselineRepo(f.s, testRepo)
		base := board.Item{Repo: testRepo, Number: 12, Title: "Add login", Stage: "backlog"}
		f.s.mu.Lock()
		f.s.observeNotificationsLocked([]board.Item{base}, nil, nil, nil)
		moved := base
		moved.Stage = "refining"
		f.s.observeNotificationsLocked([]board.Item{moved}, nil, nil, nil)
		f.s.mu.Unlock()

		q := drainedQueue(f.s)
		if len(q) != 1 || !q[0].Silent || q[0].Kind != "moved" {
			t.Fatalf("expected 1 silent moved message, got %+v", q)
		}
		if !strings.Contains(q[0].Text, "Backlog → Refinamento") {
			t.Fatalf("unexpected text: %s", q[0].Text)
		}
	})

	t.Run("needs owner spec ready overrides move", func(t *testing.T) {
		f, _, _ := newNotifyFixture(t, nil)
		baselineRepo(f.s, testRepo)
		base := board.Item{Repo: testRepo, Number: 12, Title: "Feature X", Stage: "backlog"}
		f.s.mu.Lock()
		f.s.observeNotificationsLocked([]board.Item{base}, nil, nil, nil)
		next := base
		next.Stage = "refining"
		next.OwnerAction = ptr("approve_spec")
		f.s.observeNotificationsLocked([]board.Item{next}, nil, nil, nil)
		f.s.mu.Unlock()

		q := drainedQueue(f.s)
		if len(q) != 1 || q[0].Silent || q[0].Kind != "needs_owner" {
			t.Fatalf("expected 1 audible needs_owner message, got %+v", q)
		}
		if !strings.Contains(q[0].Text, "📝 Especificação pronta para aprovar") || !strings.Contains(q[0].Text, "Refinamento") {
			t.Fatalf("unexpected text: %s", q[0].Text)
		}
	})

	t.Run("blocked approve_spec uses failure reason and next step", func(t *testing.T) {
		f, _, _ := newNotifyFixture(t, nil)
		baselineRepo(f.s, testRepo)
		base := board.Item{Repo: testRepo, Number: 12, Title: "Feature X", Stage: "in-progress"}
		f.s.mu.Lock()
		f.s.observeNotificationsLocked([]board.Item{base}, nil, nil, nil)
		blocked := base
		blocked.Blocked = true
		blocked.Sensitive = true
		blocked.BlockedReason = ptr(reasonSensitive)
		blocked.OwnerAction = ptr("approve_spec")
		f.s.observeNotificationsLocked([]board.Item{blocked}, nil, nil, nil)
		f.s.mu.Unlock()

		q := drainedQueue(f.s)
		if len(q) != 1 || q[0].Silent || q[0].Kind != "needs_owner" {
			t.Fatalf("expected 1 needs_owner message, got %+v", q)
		}
		if !strings.Contains(q[0].Text, "caminhos sensíveis") || strings.Contains(q[0].Text, "Especificação pronta para aprovar") {
			t.Fatalf("expected sensitive failure reason in blocked approve_spec alert, got %s", q[0].Text)
		}
	})

	t.Run("pr waiting for merge", func(t *testing.T) {
		f, _, _ := newNotifyFixture(t, nil)
		baselineRepo(f.s, testRepo)
		base := board.Item{Repo: testRepo, Number: 12, Title: "Feature X", Stage: "review", PR: &board.PR{Number: 42, URL: "https://github.com/octo-org/example/pull/42"}}
		f.s.mu.Lock()
		f.s.observeNotificationsLocked([]board.Item{base}, nil, nil, nil)
		next := base
		next.Stage = "pull-request"
		f.s.observeNotificationsLocked([]board.Item{next}, nil, nil, nil)
		f.s.mu.Unlock()

		q := drainedQueue(f.s)
		if len(q) != 1 || q[0].Silent || q[0].Kind != "needs_owner" {
			t.Fatalf("expected 1 needs_owner merge message, got %+v", q)
		}
		if !strings.Contains(q[0].Text, "PR #42 pronto para o seu merge") || buttonURL(q[0], "Abrir PR #42") != "https://github.com/octo-org/example/pull/42" {
			t.Fatalf("unexpected text: %s", q[0].Text)
		}
	})

	t.Run("accept history and approve production", func(t *testing.T) {
		f, _, _ := newNotifyFixture(t, nil)
		baselineRepo(f.s, testRepo)
		base := board.Item{Repo: testRepo, Number: 12, Title: "Feature X", Stage: "staging"}
		f.s.mu.Lock()
		f.s.observeNotificationsLocked([]board.Item{base}, nil, nil, nil)
		hist := base
		hist.OwnerAction = ptr("accept_history")
		f.s.observeNotificationsLocked([]board.Item{hist}, nil, nil, nil)
		prod := base
		prod.OwnerAction = ptr("approve_production")
		prod.ProductionPRURL = ptr("https://github.com/octo-org/deploy/pull/5")
		f.s.observeNotificationsLocked([]board.Item{prod}, nil, nil, nil)
		f.s.mu.Unlock()

		q := drainedQueue(f.s)
		if len(q) != 2 || q[0].Kind != "needs_owner" || q[1].Kind != "needs_owner" {
			t.Fatalf("expected 2 needs_owner messages, got %+v", q)
		}
		if !strings.Contains(q[0].Text, "Aceitar histórico") || buttonURL(q[1], "Abrir PR de produção") != "https://github.com/octo-org/deploy/pull/5" {
			t.Fatalf("unexpected texts: %+v", q)
		}
	})

	t.Run("merged with and without deploy configured", func(t *testing.T) {
		f, _, _ := newNotifyFixture(t, nil)
		baselineRepo(f.s, testRepo)
		base := board.Item{Repo: testRepo, Number: 12, Title: "Feature X", Stage: "pull-request", PR: &board.PR{Number: 15, URL: "https://github.com/octo-org/example/pull/15"}}
		f.s.mu.Lock()
		f.s.observeNotificationsLocked([]board.Item{base}, map[string]bool{key(testRepo, 12): false}, nil, nil)
		f.s.mu.Unlock()
		clearQueue(f.s)
		f.s.mu.Lock()
		merged := base
		merged.Stage = "staging"
		p := f.s.projects[testRepo]
		p.DeployActor = ""
		f.s.projects[testRepo] = p
		f.s.observeNotificationsLocked([]board.Item{merged}, map[string]bool{key(testRepo, 12): true}, nil, nil)
		f.s.mu.Unlock()

		q := drainedQueue(f.s)
		if len(q) != 1 || q[0].Kind != "done" || q[0].Silent {
			t.Fatalf("expected 1 done message, got %+v", q)
		}
		if !strings.Contains(q[0].Text, "não tem homologação configurada") || strings.Contains(q[0].Text, "publicado em homologação") {
			t.Fatalf("unexpected merged text: %s", q[0].Text)
		}

		// With deploy configured, do not say unconfigured and do not claim published.
		f.s.mu.Lock()
		p.DeployActor = "deployer[bot]"
		f.s.projects[testRepo] = p
		item2 := board.Item{Repo: testRepo, Number: 13, Title: "Feature Y", Stage: "pull-request", PR: &board.PR{Number: 16, URL: "https://github.com/octo-org/example/pull/16"}}
		f.s.observeNotificationsLocked([]board.Item{item2}, map[string]bool{key(testRepo, 13): false}, nil, nil)
		f.s.mu.Unlock()
		clearQueue(f.s)
		f.s.mu.Lock()
		item2.Stage = "staging"
		f.s.observeNotificationsLocked([]board.Item{item2}, map[string]bool{key(testRepo, 13): true}, nil, nil)
		f.s.mu.Unlock()

		q = drainedQueue(f.s)
		if len(q) != 1 || strings.Contains(q[0].Text, "não tem homologação configurada") || strings.Contains(q[0].Text, "publicado em homologação") {
			t.Fatalf("unexpected merged text with deploy actor: %+v", q)
		}
	})

	t.Run("card done", func(t *testing.T) {
		f, _, _ := newNotifyFixture(t, nil)
		baselineRepo(f.s, testRepo)
		base := board.Item{Repo: testRepo, Number: 12, Title: "Feature X", Stage: "staging"}
		f.s.mu.Lock()
		f.s.observeNotificationsLocked([]board.Item{base}, map[string]bool{key(testRepo, 12): true}, nil, nil)
		f.s.mu.Unlock()
		clearQueue(f.s)
		f.s.mu.Lock()
		doneItem := base
		doneItem.Stage = "done"
		f.s.observeNotificationsLocked([]board.Item{doneItem}, map[string]bool{key(testRepo, 12): true}, nil, nil)
		f.s.mu.Unlock()

		q := drainedQueue(f.s)
		if len(q) != 1 || q[0].Kind != "done" || q[0].Silent || !strings.Contains(q[0].Text, "Concluído") {
			t.Fatalf("expected 1 audible done message, got %+v", q)
		}
	})

	t.Run("blocked card uses fixed wording never raw error", func(t *testing.T) {
		f, _, _ := newNotifyFixture(t, nil)
		baselineRepo(f.s, testRepo)
		base := board.Item{Repo: testRepo, Number: 12, Title: "Feature X", Stage: "in-progress"}
		f.s.mu.Lock()
		f.s.observeNotificationsLocked([]board.Item{base}, nil, nil, nil)
		blocked := base
		blocked.Blocked = true
		blocked.BlockedReason = ptr("secret-token=abcd1234 raw stack trace")
		f.s.observeNotificationsLocked([]board.Item{blocked}, nil, nil, nil)
		f.s.mu.Unlock()

		q := drainedQueue(f.s)
		if len(q) != 1 || q[0].Kind != "problem" || q[0].Silent {
			t.Fatalf("expected 1 problem message, got %+v", q)
		}
		if strings.Contains(q[0].Text, "secret-token") || strings.Contains(q[0].Text, "raw stack trace") {
			t.Fatalf("raw error leaked: %s", q[0].Text)
		}
	})

	t.Run("run failed suppressed for format correction and historical runs", func(t *testing.T) {
		f, _, _ := newNotifyFixture(t, nil)
		baselineRepo(f.s, testRepo)
		k := key(testRepo, 12)
		base := board.Item{Repo: testRepo, Number: 12, Title: "Feature X", Stage: "in-progress"}
		f.s.mu.Lock()
		f.s.observeNotificationsLocked([]board.Item{base}, nil, nil, nil)
		// Auto-correction scheduled: no problem alert.
		r := f.s.record(testRepo, 12)
		r.FormatCorrection = &formatCorrection{Role: "engineer"}
		corr := base
		corr.Run = &board.Run{ID: "run1", Role: "engineer", State: "failed", FailureKind: "invalid_output"}
		f.s.observeNotificationsLocked([]board.Item{corr}, nil, nil, nil)
		// Clear correction and advance to staging (historical failed run): no problem alert.
		r.FormatCorrection = nil
		hist := base
		hist.Stage = "staging"
		hist.Run = &board.Run{ID: "run2", Role: "reviewer", State: "failed", FailureKind: "unavailable"}
		f.s.observeNotificationsLocked([]board.Item{hist}, nil, nil, nil)
		f.s.mu.Unlock()

		// Only the silent move to staging should have been queued (not a problem!).
		q := drainedQueue(f.s)
		for _, m := range q {
			if m.Kind == "problem" {
				t.Fatalf("unexpected problem notification for %s: %+v", k, q)
			}
		}

		// Real non-corrected failure DOES notify as problem.
		f.s.mu.Lock()
		real := base
		real.Run = &board.Run{ID: "run3", Role: "engineer", State: "failed", FailureKind: "unavailable", Provider: "minimax"}
		f.s.observeNotificationsLocked([]board.Item{real}, nil, nil, nil)
		f.s.mu.Unlock()
		q = drainedQueue(f.s)
		if q[len(q)-1].Kind != "problem" || q[len(q)-1].Silent {
			t.Fatalf("expected problem for real failure, got %+v", q)
		}
	})

	t.Run("normal review correction round is silent move", func(t *testing.T) {
		f, _, _ := newNotifyFixture(t, nil)
		baselineRepo(f.s, testRepo)
		base := board.Item{Repo: testRepo, Number: 12, Title: "Feature X", Stage: "review"}
		f.s.mu.Lock()
		f.s.observeNotificationsLocked([]board.Item{base}, nil, nil, nil)
		back := base
		back.Stage = "in-progress"
		f.s.observeNotificationsLocked([]board.Item{back}, nil, nil, nil)
		f.s.mu.Unlock()

		q := drainedQueue(f.s)
		if len(q) != 1 || q[0].Kind != "moved" || !q[0].Silent {
			t.Fatalf("expected silent move for review round, got %+v", q)
		}
	})
}

func TestNotifyLoginExpiredOncePerProviderUntilRecovery(t *testing.T) {
	f, _, _ := newNotifyFixture(t, nil)
	baselineRepo(f.s, testRepo)
	c := card{repo: testRepo, issue: issue{Number: 12, Title: "Task"}, item: board.Item{Stage: "in-progress"}}

	f.s.mu.Lock()
	r := f.s.record(testRepo, 12)
	run1 := &board.Run{ID: "run-login-1", Role: "engineer", State: "failed", Provider: "openai-codex", FailureKind: "login"}
	q1 := f.s.recordLoginExpiredLocked(c, r, run1, "login", true)
	// Same provider again before recovery: suppressed.
	run2 := &board.Run{ID: "run-login-2", Role: "engineer", State: "failed", Provider: "openai-codex", FailureKind: "login"}
	q2 := f.s.recordLoginExpiredLocked(c, r, run2, "login", true)
	// Different provider: alerts once.
	run3 := &board.Run{ID: "run-login-3", Role: "engineer", State: "failed", Provider: "minimax", FailureKind: "login"}
	q3 := f.s.recordLoginExpiredLocked(c, r, run3, "login", true)
	// Codex recovers.
	f.s.recordProviderRecoveredLocked("openai-codex")
	run4 := &board.Run{ID: "run-login-4", Role: "engineer", State: "failed", Provider: "openai-codex", FailureKind: "login"}
	q4 := f.s.recordLoginExpiredLocked(c, r, run4, "login", true)
	f.s.mu.Unlock()

	if !q1 || q2 || !q3 || !q4 {
		t.Fatalf("login alert flags = %v %v %v %v, want true false true true", q1, q2, q3, q4)
	}
	if q := drainedQueue(f.s); len(q) != 3 || q[0].Kind != "needs_owner" {
		t.Fatalf("unexpected queue: %+v", q)
	}
}

func TestNotifyFallbackLoginExpiredFromTrace(t *testing.T) {
	f, _, _ := newNotifyFixture(t, nil)
	baselineRepo(f.s, testRepo)
	c := card{repo: testRepo, issue: issue{Number: 12, Title: "Task"}, item: board.Item{Stage: "in-progress"}}
	x := &execution{
		ID:     "run-fb-1",
		Role:   "engineer",
		Models: []ModelEntry{{Provider: "openai-codex", Model: "gpt-6.2-sol"}, {Provider: "minimax", Model: "MiniMax-M4"}},
	}
	succeeded := board.Run{ID: "run-fb-1", Role: "engineer", State: "succeeded", Provider: "minimax"}

	// Quota and unavailable switches send nothing; unknown/unconfigured provider sends nothing;
	// login switch for configured provider sends one needs_owner message with no trace text.
	steps := []TraceStep{
		{Kind: "provider_switch", FromProvider: "openai-codex", ReasonClass: "quota", Output: "SECRET_TRACE_QUOTA"},
		{Kind: "provider_switch", FromProvider: "openai-codex", ReasonClass: "unavailable", Output: "SECRET_TRACE_UNAVAIL"},
		{Kind: "provider_switch", FromProvider: "rogue-provider", ReasonClass: "login", Output: "SECRET_ROGUE"},
		{Kind: "provider_switch", FromProvider: "openai-codex", ReasonClass: "login", Output: "SECRET_TRACE_LOGIN_TEXT"},
	}

	f.s.mu.Lock()
	f.s.recordFallbackLoginExpiredLocked(c, x, succeeded, steps)
	// Same provider again before recovery: suppressed.
	f.s.recordFallbackLoginExpiredLocked(c, x, board.Run{ID: "run-fb-2", Role: "engineer", State: "succeeded", Provider: "minimax"}, steps)
	// Completing with the provider clears its expiry so a later login failure alerts again.
	f.s.recordProviderRecoveredLocked("openai-codex")
	f.s.recordFallbackLoginExpiredLocked(c, x, board.Run{ID: "run-fb-3", Role: "engineer", State: "succeeded", Provider: "minimax"}, steps)
	f.s.mu.Unlock()

	q := drainedQueue(f.s)
	if len(q) != 2 {
		t.Fatalf("expected 2 fallback login alerts (once before and once after recovery), got %+v", q)
	}
	msg := q[0].Text
	if q[0].Kind != "needs_owner" || q[0].Silent {
		t.Fatalf("expected audible needs_owner, got %+v", q[0])
	}
	if !strings.Contains(msg, "Codex") || !strings.Contains(msg, "continuou com outro provedor") || !strings.Contains(msg, "Não é necessário tentar novamente") {
		t.Fatalf("unexpected message text: %s", msg)
	}
	for _, forbidden := range []string{"SECRET_TRACE_LOGIN_TEXT", "SECRET_TRACE_QUOTA", "SECRET_TRACE_UNAVAIL", "SECRET_ROGUE", "rogue-provider"} {
		if strings.Contains(msg, forbidden) {
			t.Fatalf("trace text or unknown provider %q leaked into %q", forbidden, msg)
		}
	}
}

func TestNotifyDailyLimitOncePerDay(t *testing.T) {
	f, _, _ := newNotifyFixture(t, nil)
	day := utcNow().Format(time.DateOnly)

	f.s.mu.Lock()
	// Concurrency-only wait must NOT trigger daily limit.
	f.s.cfg.DailyRuns = 10
	f.s.cfg.DailyTokens = 1000000
	f.s.cfg.RunTokenReserve = 1000
	f.s.state.data.Days[day] = budget{Runs: 1, Tokens: 1000}
	if f.s.recordDailyLimitLocked() {
		t.Fatal("daily limit alerted when budget still available")
	}
	// Hit daily runs limit -> alerts once.
	f.s.state.data.Days[day] = budget{Runs: 10, Tokens: 1000}
	if !f.s.recordDailyLimitLocked() {
		t.Fatal("expected daily limit alert")
	}
	if f.s.recordDailyLimitLocked() {
		t.Fatal("daily limit alerted twice in same day")
	}
	f.s.mu.Unlock()

	q := drainedQueue(f.s)
	if len(q) != 1 || q[0].Kind != "problem" || q[0].Silent {
		t.Fatalf("unexpected queue: %+v", q)
	}
}

func TestNotifyStalledRunOncePerRun(t *testing.T) {
	f, _, _ := newNotifyFixture(t, nil)
	baselineRepo(f.s, testRepo)
	runID := "01234567890123456789012345"
	old := utcNow().Add(-25 * time.Minute)
	stale := old.Format(time.RFC3339Nano)
	traceSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/runs/"+runID+"/trace" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"live":true,"available":true,"steps":[{"seq":1,"at":"` + stale + `","kind":"tool","status":"running","title":"Waiting"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(traceSrv.Close)
	f.s.runner = runner{client: &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			req2 := req.Clone(req.Context())
			req2.URL.Scheme = "http"
			req2.URL.Host = strings.TrimPrefix(traceSrv.URL, "http://")
			return http.DefaultTransport.RoundTrip(req2)
		}),
	}}

	f.s.mu.Lock()
	r := f.s.record(testRepo, 12)
	r.Active = &execution{ID: runID, Role: "engineer", Phase: "running"}
	r.LastItem = &board.Item{Repo: testRepo, Number: 12, Title: "Slow job", Stage: "in-progress"}
	r.Runs = []board.Run{{ID: runID, Role: "engineer", State: "running", StartedAt: old}}
	f.s.mu.Unlock()

	f.s.checkStalledRuns(context.Background())
	f.s.checkStalledRuns(context.Background())
	q := drainedQueue(f.s)
	if len(q) != 1 || q[0].Kind != "problem" || !strings.Contains(q[0].Text, "20 minutos") {
		t.Fatalf("expected 1 stalled notification, got %+v", q)
	}
}

func TestNotifyStalledSkipsWhenRunnerTraceUnavailable(t *testing.T) {
	f, _, _ := newNotifyFixture(t, nil)
	baselineRepo(f.s, testRepo)
	runID := "01234567890123456789012347"
	old := utcNow().Add(-25 * time.Minute)
	f.s.mu.Lock()
	r := f.s.record(testRepo, 12)
	r.Active = &execution{ID: runID, Role: "engineer", Phase: "running"}
	r.LastItem = &board.Item{Repo: testRepo, Number: 12, Title: "Slow job", Stage: "in-progress"}
	r.Runs = []board.Run{{ID: runID, Role: "engineer", State: "running", StartedAt: old}}
	f.s.mu.Unlock()

	// Runner socket is unavailable (Hermes down/restarting): progress is unknown, do not send stalled.
	f.s.checkStalledRuns(context.Background())
	if q := drainedQueue(f.s); len(q) != 0 {
		t.Fatalf("expected no stalled alert when runner trace is unreadable, got %+v", q)
	}
}

func TestNotifyHostileTitleEscapedSanitizedAndShortened(t *testing.T) {
	hostile := "\x1b[31m<script>alert(1)</script>\n\r\t@owner @everyone\u202e " + strings.Repeat("á", 150) + " a@example.com"
	f, _, _ := newNotifyFixture(t, nil)
	f.s.mu.Lock()
	n := f.s.itemNotice(testRepo, 12, hostile, "refining")
	n.icon, n.headline, n.action = "📝", "Especificação pronta para aprovar", "Aprove."
	f.s.enqueueNoticeLocked("needs_owner", n, false, utcNow())
	f.s.mu.Unlock()
	queued := drainedQueue(f.s)[0]
	for _, msg := range []string{queued.Text, queued.Rich} {
		if strings.Contains(msg, "<script>") || strings.Contains(msg, "\x1b") || strings.Contains(msg, "\u202e") || strings.Contains(msg, "\r") {
			t.Fatalf("unsanitized content in message: %q", msg)
		}
		if !strings.Contains(msg, "&lt;script&gt;") {
			t.Fatalf("HTML not escaped: %q", msg)
		}
		if strings.Contains(msg, "@owner") {
			t.Fatalf("mention not broken: %q", msg)
		}
	}
	clean := sanitizeNotifyTitle(hostile)
	if len([]rune(clean)) > notifyTitleMaxRunes || !strings.HasSuffix(clean, "…") {
		t.Fatalf("title not bounded to %d runes: %d %q", notifyTitleMaxRunes, len([]rune(clean)), clean)
	}
}

func TestNotifyQueueBoundedDropsSilentFirstAndExpiresOld(t *testing.T) {
	f, _, _ := newNotifyFixture(t, nil)
	now := utcNow()
	f.s.mu.Lock()
	for i := range notifyMaxQueue {
		silent := i == 3
		f.s.enqueueNotificationLocked("problem", fmt.Sprintf("msg-%d", i), silent, now)
	}
	f.s.enqueueNotificationLocked("needs_owner", "important", false, now)
	q := f.s.state.data.Notify.Queue
	if len(q) != notifyMaxQueue {
		t.Fatalf("queue len = %d, want %d", len(q), notifyMaxQueue)
	}
	for _, m := range q {
		if m.Silent {
			t.Fatalf("silent message was not evicted first: %+v", m)
		}
	}
	f.s.mu.Unlock()
}

func TestNotifyOldStateFileAndRestartMidQueue(t *testing.T) {
	dir := t.TempDir()
	// Old state file without Notify or PullMerged fields.
	oldJSON := `{"Items":{"octo-org/example#12":{"Runs":[],"Head":"","Pull":0}},"Days":{}}`
	if err := os.WriteFile(filepath.Join(dir, "dispatcher.json"), []byte(oldJSON), 0600); err != nil {
		t.Fatal(err)
	}
	st, err := openState(dir)
	if err != nil {
		t.Fatalf("openState failed on old state file: %v", err)
	}
	if st.data.Notify != nil {
		t.Fatalf("expected nil Notify for old state file, got %+v", st.data.Notify)
	}
	st.data.Notify = &notifyState{
		BaselineRepos: map[string]bool{testRepo: true},
		Queue: []queuedMessage{
			{ID: "m1", Kind: "moved", Text: "first", Silent: true, CreatedAt: utcNow()},
			{ID: "m2", Kind: "done", Text: "second", Silent: false, CreatedAt: utcNow()},
		},
	}
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	_ = st.lock.Close()

	// Re-open and drain with sender.
	f, notes, mu := newNotifyFixture(t, nil)
	_ = f.s.Close()
	st2, err := openState(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.s.state = st2
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); f.s.runNotifier(ctx) }()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(*notes)
		mu.Unlock()
		if n == 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if len(*notes) != 2 || (*notes)[0].Text != "first" || !(*notes)[0].Silent || (*notes)[1].Text != "second" || (*notes)[1].Silent {
		t.Fatalf("unexpected delivery order: %+v", *notes)
	}
	if len(drainedQueue(f.s)) != 0 {
		t.Fatalf("queue not empty after delivery: %+v", drainedQueue(f.s))
	}
}

func TestNotifyDeliveryErrorsPauseAndRace(t *testing.T) {
	t.Run("429 honors retry_after", func(t *testing.T) {
		f, _, _ := newNotifyFixture(t, func(sentNote) (int, string) {
			return 429, `{"ok":false,"error":"rate_limited","retry_after":45}`
		})
		f.s.mu.Lock()
		f.s.enqueueNotificationLocked("problem", "hi", false, utcNow())
		f.s.mu.Unlock()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); f.s.runNotifier(ctx) }()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if q := drainedQueue(f.s); len(q) == 1 && q[0].Attempts == 1 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
		<-done
		q := drainedQueue(f.s)
		if len(q) != 1 || time.Until(q[0].NextTryAt) < 35*time.Second {
			t.Fatalf("retry_after not honored: %+v", q)
		}
		f.s.viewMu.RLock()
		ns := f.s.view.Notifications
		f.s.viewMu.RUnlock()
		if ns == nil || ns.State != "failing" || ns.Reason != "rate_limited" {
			t.Fatalf("unexpected notification status: %+v", ns)
		}
	})

	t.Run("401 and 403 pause without spinning", func(t *testing.T) {
		for _, code := range []int{401, 403} {
			f, notes, mu := newNotifyFixture(t, func(sentNote) (int, string) {
				return code, `{"ok":false,"error":"refused"}`
			})
			f.s.mu.Lock()
			f.s.enqueueNotificationLocked("problem", "hi", false, utcNow())
			f.s.mu.Unlock()
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { defer close(done); f.s.runNotifier(ctx) }()
			time.Sleep(120 * time.Millisecond)
			cancel()
			<-done
			mu.Lock()
			hits := len(*notes)
			mu.Unlock()
			if hits != 1 {
				t.Fatalf("status %d spun with %d attempts", code, hits)
			}
		}
	})

	t.Run("400 drops offending message after 3 refusals and continues", func(t *testing.T) {
		origDelay := notifyBadRequestDelay
		notifyBadRequestDelay = 5 * time.Millisecond
		t.Cleanup(func() { notifyBadRequestDelay = origDelay })

		f, notes, mu := newNotifyFixture(t, func(n sentNote) (int, string) {
			if n.Text == "bad-message" {
				return 400, `{"ok":false,"error":"bad_request"}`
			}
			return 200, `{"ok":true}`
		})
		f.s.mu.Lock()
		f.s.enqueueNotificationLocked("problem", "bad-message", false, utcNow())
		f.s.enqueueNotificationLocked("done", "good-message", false, utcNow())
		f.s.mu.Unlock()

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); f.s.runNotifier(ctx) }()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if len(drainedQueue(f.s)) == 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
		<-done

		if q := drainedQueue(f.s); len(q) != 0 {
			t.Fatalf("expected queue drained after dropping bad message, got %+v", q)
		}
		mu.Lock()
		defer mu.Unlock()
		badHits, goodHits := 0, 0
		for _, n := range *notes {
			if n.Text == "bad-message" {
				badHits++
			}
			if n.Text == "good-message" {
				goodHits++
			}
		}
		if badHits != 3 || goodHits != 1 {
			t.Fatalf("badHits=%d goodHits=%d, want 3 and 1", badHits, goodHits)
		}
	})

	t.Run("slow gateway does not block ticks or race", func(t *testing.T) {
		release := make(chan struct{})
		f, _, _ := newNotifyFixture(t, func(sentNote) (int, string) {
			<-release
			return 200, `{"ok":true}`
		})
		tick(f, 1)
		f.s.mu.Lock()
		f.s.enqueueNotificationLocked("problem", "slow", false, utcNow())
		f.s.mu.Unlock()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); f.s.runNotifier(ctx) }()
		time.Sleep(30 * time.Millisecond)
		// Tick must complete while HTTP call is blocked in the sender goroutine.
		tick(f, 2)
		close(release)
		time.Sleep(50 * time.Millisecond)
		cancel()
		<-done
	})

	t.Run("expired message dropped", func(t *testing.T) {
		f, notes, mu := newNotifyFixture(t, nil)
		f.s.mu.Lock()
		f.s.enqueueNotificationLocked("problem", "too-old", false, utcNow().Add(-25*time.Hour))
		f.s.mu.Unlock()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); f.s.runNotifier(ctx) }()
		time.Sleep(80 * time.Millisecond)
		cancel()
		<-done
		mu.Lock()
		defer mu.Unlock()
		if len(*notes) != 0 || len(drainedQueue(f.s)) != 0 {
			t.Fatalf("expired message was not dropped: sent=%+v queue=%+v", *notes, drainedQueue(f.s))
		}
	})

	t.Run("transport bypasses ambient proxy", func(t *testing.T) {
		if notifyTransport.Proxy != nil {
			t.Fatal("notifyTransport must have Proxy == nil")
		}
	})
}

func TestNotifyDisabledLeavesFactoryWorking(t *testing.T) {
	f := newFixture(t)
	clearQueue(f.s)
	tick(f, 1)
	if f.s.notifyEnabled() {
		t.Fatal("expected notifications disabled by default")
	}
	f.s.viewMu.RLock()
	ns := f.s.view.Notifications
	f.s.viewMu.RUnlock()
	if ns == nil || ns.State != "off" {
		t.Fatalf("expected status off, got %+v", ns)
	}
	if q := drainedQueue(f.s); len(q) != 0 {
		t.Fatalf("expected empty queue when disabled, got %+v", q)
	}
}

func TestNotifyCrashBetweenTransitionAndSendRecoversOnce(t *testing.T) {
	f, _, _ := newNotifyFixture(t, nil)
	// Simulate durable state from before a crash where the transition happened on GitHub
	// (issue is now in refining) but Notify.Items still holds the old stage (backlog).
	f.s.mu.Lock()
	ns := f.s.ensureNotifyStateLocked()
	ns.BaselineRepos[testRepo] = true
	ns.Items[key(testRepo, 12)] = notifiedItem{Stage: "backlog"}
	if err := f.s.save(); err != nil {
		f.s.mu.Unlock()
		t.Fatal(err)
	}
	f.s.mu.Unlock()

	f.f.labelStage("refining", testOwner)
	tick(f, 1)
	q := drainedQueue(f.s)
	if len(q) != 1 || q[0].Kind != "moved" || !q[0].Silent {
		t.Fatalf("expected 1 recovered move notification, got %+v", q)
	}
	// Polling again sends nothing new.
	tick(f, 2)
	if q2 := drainedQueue(f.s); len(q2) != 1 {
		t.Fatalf("expected no duplicate notification on second tick, got %+v", q2)
	}
}

func TestNotifyStalledRespectsRecentRunnerTrace(t *testing.T) {
	f, _, _ := newNotifyFixture(t, nil)
	baselineRepo(f.s, testRepo)
	runID := "01234567890123456789012346"
	old := utcNow().Add(-25 * time.Minute)
	recent := utcNow().Add(-2 * time.Minute).Format(time.RFC3339Nano)
	traceSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/runs/"+runID+"/trace" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"live":true,"available":true,"steps":[{"seq":1,"at":"` + recent + `","kind":"tool","status":"running","title":"Running tests"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(traceSrv.Close)
	f.s.runner = runner{client: &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			req2 := req.Clone(req.Context())
			req2.URL.Scheme = "http"
			req2.URL.Host = strings.TrimPrefix(traceSrv.URL, "http://")
			return http.DefaultTransport.RoundTrip(req2)
		}),
	}}

	f.s.mu.Lock()
	r := f.s.record(testRepo, 12)
	r.Active = &execution{ID: runID, Role: "engineer", Phase: "running"}
	r.LastItem = &board.Item{Repo: testRepo, Number: 12, Title: "Active job", Stage: "in-progress"}
	r.Runs = []board.Run{{ID: runID, Role: "engineer", State: "running", StartedAt: old}}
	f.s.mu.Unlock()

	f.s.checkStalledRuns(context.Background())
	if q := drainedQueue(f.s); len(q) != 0 {
		t.Fatalf("expected no stalled alert when runner trace is fresh, got %+v", q)
	}
}

func TestNotifyTransientFailureDropsAtMaxAttempts(t *testing.T) {
	f, _, _ := newNotifyFixture(t, func(sentNote) (int, string) {
		return 502, `{"ok":false,"error":"upstream_error"}`
	})
	f.s.mu.Lock()
	f.s.enqueueNotificationLocked("problem", "flaky", false, utcNow())
	f.s.state.data.Notify.Queue[0].Attempts = notifyMaxAttempts - 1
	f.s.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); f.s.runNotifier(ctx) }()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(drainedQueue(f.s)) == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if q := drainedQueue(f.s); len(q) != 0 {
		t.Fatalf("message should have been dropped at max attempts, got %+v", q)
	}
	f.s.viewMu.RLock()
	ns := f.s.view.Notifications
	f.s.viewMu.RUnlock()
	if ns == nil || ns.State != "failing" || ns.Reason != "unavailable" {
		t.Fatalf("expected failing/unavailable status, got %+v", ns)
	}
}
