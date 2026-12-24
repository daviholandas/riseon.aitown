package housekeeper

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/readiness"
)

func TestParseBotCommand(t *testing.T) {
	cases := []struct {
		in   string
		cmd  string
		args string
		ok   bool
	}{
		{"/status", "status", "", true},
		{"/defects@MyBot all", "defects", "all", true},
		{"/WORK t_1", "work", "t_1", true},
		{"  /help   ", "help", "", true},
		{"plain text", "", "", false},
		{"/", "", "", false},
		{"/bad-cmd", "", "", false},
	}
	for _, tc := range cases {
		cmd, args, ok := ParseBotCommand(tc.in)
		if cmd != tc.cmd || args != tc.args || ok != tc.ok {
			t.Errorf("ParseBotCommand(%q) = (%q,%q,%t), want (%q,%q,%t)", tc.in, cmd, args, ok, tc.cmd, tc.args, tc.ok)
		}
	}
}

func TestParseWorkArgs(t *testing.T) {
	if r, err := ParseWorkArgs(""); err != nil || r != (WorkRequest{}) {
		t.Fatalf("empty: %+v err=%v", r, err)
	}
	if r, err := ParseWorkArgs("t_2a5edaea"); err != nil || r.DefectID != "t_2a5edaea" || r.Problem != "" {
		t.Fatalf("id: %+v err=%v", r, err)
	}
	if r, err := ParseWorkArgs("t_2a5edaea --model zai/glm-5.4"); err != nil || r.DefectID != "t_2a5edaea" || r.Model != "zai/glm-5.4" {
		t.Fatalf("id+model: %+v err=%v", r, err)
	}
	if r, err := ParseWorkArgs("t_2a5edaea --auto"); err != nil || r.DefectID != "t_2a5edaea" {
		t.Fatalf("id+auto: %+v err=%v", r, err)
	}
	if r, err := ParseWorkArgs("--problem container hermes parou --model openai/gpt-5"); err != nil || r.Problem != "container hermes parou" || r.Model != "openai/gpt-5" {
		t.Fatalf("problem+model: %+v err=%v", r, err)
	}
	if r, err := ParseWorkArgs(`--problem="caddy caiu"`); err != nil || r.Problem != "caddy caiu" {
		t.Fatalf("quoted problem=: %+v err=%v", r, err)
	}
	if r, err := ParseWorkArgs("hermes parou agora"); err != nil || r.Problem != "hermes parou agora" || r.DefectID != "" {
		t.Fatalf("free-text: %+v err=%v", r, err)
	}
	for _, bad := range []string{
		"t_1 --problem conflitante",
		"--badflag x",
		"--model",
		"--model \"has space\"",
		"--problem",
		`"unclosed quote`,
	} {
		if _, err := ParseWorkArgs(bad); err == nil {
			t.Errorf("expected ParseWorkArgs(%q) to fail", bad)
		}
	}
}

func TestParseNotifyArgs(t *testing.T) {
	m1, err := ParseNotifyArgs("pr Fix caddy | Testes OK | https://github.com/org/repo/pull/7")
	if err != nil || m1.Event != EventPR || m1.Title != "Fix caddy" || m1.Body != "Testes OK" || m1.PRURL != "https://github.com/org/repo/pull/7" {
		t.Fatalf("pipe notify: %+v err=%v", m1, err)
	}
	m2, err := ParseNotifyArgs(`--event problem --title "Hub down" --body "caddy"`)
	if err != nil || m2.Event != EventProblem || m2.Title != "Hub down" || m2.Body != "caddy" {
		t.Fatalf("flag notify: %+v err=%v", m2, err)
	}
	for _, bad := range []string{
		"",
		"bogus Title",
		"problem",
		"pr Title | Body | ftp://bad.example/pr",
		"pr Title | Body | https://user:pass@example.com/pr",
		"problem Title | Body | extra | too-many",
		"--event problem --unknown x",
	} {
		if _, err := ParseNotifyArgs(bad); err == nil {
			t.Errorf("expected ParseNotifyArgs(%q) to fail", bad)
		}
	}
}

func TestBotAuthAndCommands(t *testing.T) {
	const (
		tok        = "111222333:secretBotTokenForTests"
		operatorID = int64(424242)
		chatID     = int64(424242)
	)
	now := time.Unix(1766000000, 0)

	type tgCall struct {
		path    string
		payload map[string]any
	}
	var (
		mu             sync.Mutex
		calls          []tgCall
		sentMessages   []string
		queuedBatches  [][]tgUpdate
		offsetsSeen    []int64
		statusCalls    int
		defectsCalls   []bool
		workCalls      []WorkRequest
		workStarted    = make(chan WorkRequest, 4)
		releaseWork    = make(chan struct{})
		blockFirstWork = true
		gotSetCommands bool
		logged         []string
	)
	enqueue := func(updates ...tgUpdate) {
		mu.Lock()
		queuedBatches = append(queuedBatches, updates)
		mu.Unlock()
	}

	var botCancel context.CancelFunc
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		calls = append(calls, tgCall{path: r.URL.Path, payload: body})
		mu.Unlock()

		switch {
		case strings.HasSuffix(r.URL.Path, "/setMyCommands"):
			mu.Lock()
			gotSetCommands = true
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true,"result":true}`))

		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			var off int64
			if v, ok := body["offset"].(float64); ok {
				off = int64(v)
			}
			mu.Lock()
			offsetsSeen = append(offsetsSeen, off)
			var batch []tgUpdate
			if len(queuedBatches) > 0 {
				batch = queuedBatches[0]
				queuedBatches = queuedBatches[1:]
			}
			mu.Unlock()
			if batch == nil {
				time.Sleep(15 * time.Millisecond)
				batch = []tgUpdate{}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": batch})

		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			text, _ := body["text"].(string)
			mu.Lock()
			sentMessages = append(sentMessages, text)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Seed unauthorized, wrong-chat, bot-authored, and stale messages first.
	// None may trigger replies or handlers, yet offsets must advance past all of them.
	enqueue(
		tgUpdate{UpdateID: 1, Message: &tgMessage{From: &tgUser{ID: 999999}, Chat: tgChat{ID: chatID}, Date: now.Unix(), Text: "/status"}},
		tgUpdate{UpdateID: 2, Message: &tgMessage{From: &tgUser{ID: operatorID}, Chat: tgChat{ID: -100999}, Date: now.Unix(), Text: "/defects"}},
		tgUpdate{UpdateID: 3, Message: &tgMessage{From: &tgUser{ID: operatorID, IsBot: true}, Chat: tgChat{ID: chatID}, Date: now.Unix(), Text: "/work"}},
		tgUpdate{UpdateID: 4, Message: &tgMessage{From: &tgUser{ID: operatorID}, Chat: tgChat{ID: chatID}, Date: now.Add(-10 * time.Minute).Unix(), Text: "/help"}},
	)
	enqueue(
		tgUpdate{UpdateID: 5, Message: &tgMessage{From: &tgUser{ID: operatorID}, Chat: tgChat{ID: chatID}, Date: now.Unix(), Text: "/help"}},
		tgUpdate{UpdateID: 6, Message: &tgMessage{From: &tgUser{ID: operatorID}, Chat: tgChat{ID: chatID}, Date: now.Unix(), Text: "/status hub"}},
		tgUpdate{UpdateID: 7, Message: &tgMessage{From: &tgUser{ID: operatorID}, Chat: tgChat{ID: chatID}, Date: now.Unix(), Text: "/defects"}},
		tgUpdate{UpdateID: 8, Message: &tgMessage{From: &tgUser{ID: operatorID}, Chat: tgChat{ID: chatID}, Date: now.Unix(), Text: "/defects all"}},
		tgUpdate{UpdateID: 9, Message: &tgMessage{From: &tgUser{ID: operatorID}, Chat: tgChat{ID: chatID}, Date: now.Unix(), Text: "/notify pr Fix caddy | Bearer supersecretvalue123 | https://github.com/org/repo/pull/5"}},
	)

	bot, err := NewBot(BotConfig{
		Creds:        TelegramCreds{BotToken: tok, ChatID: strconv.FormatInt(chatID, 10), Source: "env"},
		AllowedUsers: map[int64]struct{}{operatorID: {}},
		APIBase:      srv.URL,
		HTTPClient:   srv.Client(),
		PollTimeout:  time.Second,
		WorkTimeout:  10 * time.Second,
		Now:          func() time.Time { return now },
		Logf: func(format string, args ...any) {
			mu.Lock()
			logged = append(logged, fmt.Sprintf(format, args...))
			mu.Unlock()
		},
		Handlers: BotHandlers{
			Status: func(_ context.Context, target string) (StatusSnapshot, error) {
				mu.Lock()
				statusCalls++
				mu.Unlock()
				return StatusSnapshot{
					Report: readiness.Report{
						Healthy: false,
						Probes: []readiness.Probe{
							{Target: "hub", Name: "hub-compose", Critical: true, OK: false, Detail: "caddy exited"},
							{Target: target, Name: "tailscale", Critical: true, OK: true, Detail: "Verified"},
						},
					},
					Containers: []ContainerStatus{
						{Name: "aitown-caddy", State: "exited", Status: "Exited (255)"},
					},
				}, nil
			},
			Defects: func(_ context.Context, includeAll bool) ([]Defect, []ContainerStatus, error) {
				mu.Lock()
				defectsCalls = append(defectsCalls, includeAll)
				mu.Unlock()
				return []Defect{{ID: "t_1", Status: "triage", Priority: 1, Title: "DF — x"}}, nil, nil
			},
			StartWork: func(ctx context.Context, req WorkRequest) (WorkOutcome, error) {
				mu.Lock()
				workCalls = append(workCalls, req)
				shouldBlock := blockFirstWork
				blockFirstWork = false
				mu.Unlock()
				workStarted <- req
				if shouldBlock {
					select {
					case <-ctx.Done():
						return WorkOutcome{Title: req.DefectID}, ctx.Err()
					case <-releaseWork:
					}
				}
				return WorkOutcome{Title: req.DefectID, OutputSummary: "PR aberto com sucesso"}, nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewBot: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	botCancel = cancel
	defer botCancel()

	done := make(chan error, 1)
	go func() { done <- bot.Run(ctx) }()

	waitFor := func(cond func() bool, desc string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			ok := cond()
			mu.Unlock()
			if ok {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", desc)
	}

	waitFor(func() bool { return len(sentMessages) >= 5 }, "initial 5 command replies")

	// Start blocking /work (emits Iniciando card), send concurrent /work (expect busy rejection), then /cancel it.
	enqueue(tgUpdate{UpdateID: 10, Message: &tgMessage{From: &tgUser{ID: operatorID}, Chat: tgChat{ID: chatID}, Date: now.Unix(), Text: "/work t_1"}})
	select {
	case req := <-workStarted:
		if req.DefectID != "t_1" {
			t.Fatalf("unexpected work req: %+v", req)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for /work start")
	}

	enqueue(tgUpdate{UpdateID: 11, Message: &tgMessage{From: &tgUser{ID: operatorID}, Chat: tgChat{ID: chatID}, Date: now.Unix(), Text: "/work t_2"}})
	waitFor(func() bool { return len(sentMessages) >= 7 }, "start card and busy rejection reply")

	enqueue(tgUpdate{UpdateID: 12, Message: &tgMessage{From: &tgUser{ID: operatorID}, Chat: tgChat{ID: chatID}, Date: now.Unix(), Text: "/cancel"}})
	waitFor(func() bool { return len(sentMessages) >= 9 }, "cancel ack and cancelled outcome")

	// Now start a second /work and let it finish cleanly.
	enqueue(tgUpdate{UpdateID: 13, Message: &tgMessage{From: &tgUser{ID: operatorID}, Chat: tgChat{ID: chatID}, Date: now.Unix(), Text: "/work t_3"}})
	select {
	case req := <-workStarted:
		if req.DefectID != "t_3" {
			t.Fatalf("unexpected second work req: %+v", req)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for second /work")
	}
	waitFor(func() bool { return len(sentMessages) >= 11 }, "second /work start card and completion")

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("bot.Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("bot.Run did not shut down cleanly")
	}
	close(releaseWork)

	mu.Lock()
	defer mu.Unlock()
	if !gotSetCommands {
		t.Fatal("expected setMyCommands called")
	}
	if statusCalls != 1 {
		t.Fatalf("expected exactly 1 authorized status call, got %d", statusCalls)
	}
	if len(defectsCalls) != 2 || defectsCalls[0] || !defectsCalls[1] {
		t.Fatalf("unexpected defectsCalls: %+v", defectsCalls)
	}
	if len(workCalls) != 2 {
		t.Fatalf("expected 2 work calls (busy rejected middle one), got %+v", workCalls)
	}
	joined := strings.Join(sentMessages, "\n---\n")
	for _, want := range []string{
		"Housekeeper Bot (Orca + omp)",
		"Degradado",
		"aitown-caddy",
		"Defeitos da fábrica (abertos): 1",
		"Defeitos da fábrica (todos): 1",
		"https://github.com/org/repo/pull/5",
		"Já existe uma execução em andamento",
		"Cancelando execução",
		"Cancelado",
		"Execução concluída",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("replies missing %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "supersecretvalue123") || strings.Contains(joined, tok) {
		t.Fatalf("replies leaked secret:\n%s", joined)
	}
	maxOff := int64(0)
	for _, off := range offsetsSeen {
		if off > maxOff {
			maxOff = off
		}
	}
	if maxOff < 14 {
		t.Fatalf("expected offset advanced to >= 14, saw %v", offsetsSeen)
	}
	if len(logged) > 0 {
		for _, line := range logged {
			if strings.Contains(line, tok) {
				t.Fatalf("log leaked bot token: %s", line)
			}
		}
	}
}

func TestBotShutdownCancelsActiveWork(t *testing.T) {
	const (
		tok        = "555666777:anotherSecretToken"
		operatorID = int64(77)
	)
	now := time.Unix(1766000100, 0)
	started := make(chan struct{})
	cancelled := make(chan struct{})
	var delivered bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/setMyCommands"):
			_, _ = w.Write([]byte(`{"ok":true}`))
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			if !delivered {
				delivered = true
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok": true,
					"result": []tgUpdate{{
						UpdateID: 1,
						Message:  &tgMessage{From: &tgUser{ID: operatorID}, Chat: tgChat{ID: operatorID}, Date: now.Unix(), Text: "/work t_hang"},
					}},
				})
				return
			}
			time.Sleep(15 * time.Millisecond)
			_, _ = w.Write([]byte(`{"ok":true,"result":[]}`))
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("error " + tok))
		}
	}))
	defer srv.Close()

	var logLines []string
	var logMu sync.Mutex
	bot, err := NewBot(BotConfig{
		Creds:        TelegramCreds{BotToken: tok, ChatID: "77"},
		AllowedUsers: map[int64]struct{}{operatorID: {}},
		APIBase:      srv.URL,
		HTTPClient:   srv.Client(),
		PollTimeout:  time.Second,
		Now:          func() time.Time { return now },
		Logf: func(format string, args ...any) {
			logMu.Lock()
			logLines = append(logLines, fmt.Sprintf(format, args...))
			logMu.Unlock()
		},
		Handlers: BotHandlers{
			Status:  func(context.Context, string) (StatusSnapshot, error) { return StatusSnapshot{}, nil },
			Defects: func(context.Context, bool) ([]Defect, []ContainerStatus, error) { return nil, nil, nil },
			StartWork: func(ctx context.Context, _ WorkRequest) (WorkOutcome, error) {
				close(started)
				<-ctx.Done()
				close(cancelled)
				return WorkOutcome{}, ctx.Err()
			},
		},
	})
	if err != nil {
		t.Fatalf("NewBot: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- bot.Run(ctx) }()

	<-started
	cancel()
	select {
	case <-cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("active /work was not cancelled on shutdown")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not exit after cancelling active /work")
	}
	logMu.Lock()
	defer logMu.Unlock()
	for _, l := range logLines {
		if strings.Contains(l, tok) {
			t.Fatalf("bot log leaked token: %s", l)
		}
	}
}

func TestBotCallbacksAndInlineKeyboards(t *testing.T) {
	const (
		tok        = "777888999:callbackSecretTokenValue"
		operatorID = int64(515151)
		chatID     = int64(515151)
	)
	now := time.Unix(1766000200, 0)

	var (
		mu            sync.Mutex
		answered      []string
		edited        []map[string]any
		sent          []map[string]any
		queuedBatches [][]tgUpdate
		statusTargets []string
		defectsCalls  int
		workStarted   = make(chan WorkRequest, 2)
	)
	enqueue := func(ups ...tgUpdate) {
		mu.Lock()
		queuedBatches = append(queuedBatches, ups)
		mu.Unlock()
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch {
		case strings.HasSuffix(r.URL.Path, "/setMyCommands"):
			_, _ = w.Write([]byte(`{"ok":true}`))
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			mu.Lock()
			var batch []tgUpdate
			if len(queuedBatches) > 0 {
				batch = queuedBatches[0]
				queuedBatches = queuedBatches[1:]
			}
			mu.Unlock()
			if batch == nil {
				time.Sleep(15 * time.Millisecond)
				batch = []tgUpdate{}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": batch})
		case strings.HasSuffix(r.URL.Path, "/answerCallbackQuery"):
			id, _ := body["callback_query_id"].(string)
			mu.Lock()
			answered = append(answered, id)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true}`))
		case strings.HasSuffix(r.URL.Path, "/editMessageText"):
			mu.Lock()
			edited = append(edited, body)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true}`))
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			mu.Lock()
			sent = append(sent, body)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Unauthorized callbacks must never be answered or executed.
	enqueue(
		tgUpdate{UpdateID: 1, CallbackQuery: &tgCallbackQuery{ID: "bad1", From: &tgUser{ID: 999}, Message: &tgMessage{MessageID: 10, Chat: tgChat{ID: chatID}}, Data: "hk:v:status:hub"}},
		tgUpdate{UpdateID: 2, CallbackQuery: &tgCallbackQuery{ID: "bad2", From: &tgUser{ID: operatorID}, Message: &tgMessage{MessageID: 10, Chat: tgChat{ID: -100}}, Data: "hk:v:defects:open"}},
		tgUpdate{UpdateID: 3, CallbackQuery: &tgCallbackQuery{ID: "bad3", From: &tgUser{ID: operatorID, IsBot: true}, Message: &tgMessage{MessageID: 10, Chat: tgChat{ID: chatID}}, Data: "hk:w:top"}},
	)
	enqueue(
		tgUpdate{UpdateID: 4, CallbackQuery: &tgCallbackQuery{ID: "ok-home", From: &tgUser{ID: operatorID}, Message: &tgMessage{MessageID: 10, Chat: tgChat{ID: chatID}}, Data: "hk:v:home"}},
		tgUpdate{UpdateID: 5, CallbackQuery: &tgCallbackQuery{ID: "ok-status", From: &tgUser{ID: operatorID}, Message: &tgMessage{MessageID: 10, Chat: tgChat{ID: chatID}}, Data: "hk:v:status:hub"}},
		tgUpdate{UpdateID: 6, CallbackQuery: &tgCallbackQuery{ID: "ok-defects", From: &tgUser{ID: operatorID}, Message: &tgMessage{MessageID: 10, Chat: tgChat{ID: chatID}}, Data: "hk:v:defects:open"}},
		tgUpdate{UpdateID: 7, CallbackQuery: &tgCallbackQuery{ID: "ok-invalid", From: &tgUser{ID: operatorID}, Message: &tgMessage{MessageID: 10, Chat: tgChat{ID: chatID}}, Data: "hk:unknown"}},
		tgUpdate{UpdateID: 8, CallbackQuery: &tgCallbackQuery{ID: "ok-work", From: &tgUser{ID: operatorID}, Message: &tgMessage{MessageID: 10, Chat: tgChat{ID: chatID}}, Data: "hk:w:id:t_42"}},
	)

	bot, err := NewBot(BotConfig{
		Creds:        TelegramCreds{BotToken: tok, ChatID: strconv.FormatInt(chatID, 10)},
		AllowedUsers: map[int64]struct{}{operatorID: {}},
		APIBase:      srv.URL,
		HTTPClient:   srv.Client(),
		PollTimeout:  time.Second,
		Now:          func() time.Time { return now },
		Handlers: BotHandlers{
			Status: func(_ context.Context, target string) (StatusSnapshot, error) {
				mu.Lock()
				statusTargets = append(statusTargets, target)
				mu.Unlock()
				return StatusSnapshot{Report: readiness.Report{Healthy: true}}, nil
			},
			Defects: func(context.Context, bool) ([]Defect, []ContainerStatus, error) {
				mu.Lock()
				defectsCalls++
				mu.Unlock()
				return []Defect{{ID: "t_42", Status: "triage", Priority: 1, Title: "DF — test"}}, nil, nil
			},
			StartWork: func(_ context.Context, req WorkRequest) (WorkOutcome, error) {
				workStarted <- req
				return WorkOutcome{Title: req.DefectID, OutputSummary: "PR aberto em https://github.com/org/repo/pull/99"}, nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewBot: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- bot.Run(ctx) }()

	select {
	case req := <-workStarted:
		if req.DefectID != "t_42" {
			t.Fatalf("unexpected callback work req: %+v", req)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for callback /work")
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		nSent := len(sent)
		mu.Unlock()
		if nSent >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run error: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, id := range answered {
		if strings.HasPrefix(id, "bad") {
			t.Fatalf("unauthorized callback was answered: %v", answered)
		}
	}
	if len(answered) != 5 {
		t.Fatalf("expected 5 authorized callback answers, got %v", answered)
	}
	if len(edited) != 3 {
		t.Fatalf("expected 3 edited messages (home, status, defects), got %d", len(edited))
	}
	for _, e := range edited {
		if _, ok := e["reply_markup"]; !ok {
			t.Fatalf("edited message missing reply_markup: %+v", e)
		}
	}
	if len(statusTargets) != 1 || statusTargets[0] != "hub" || defectsCalls != 1 {
		t.Fatalf("unexpected handler counts: status=%v defects=%d", statusTargets, defectsCalls)
	}
	if len(sent) < 2 {
		t.Fatalf("expected start and completion sendMessage calls, got %d", len(sent))
	}
	completionRaw, _ := json.Marshal(sent[len(sent)-1])
	if !strings.Contains(string(completionRaw), "https://github.com/org/repo/pull/99") || !strings.Contains(string(completionRaw), "Abrir Pull Request") || !strings.Contains(string(completionRaw), "hk:v:apply:plan") {
		t.Fatalf("completion message missing PR URL or apply button: %s", string(completionRaw))
	}
}

func TestBotApplyFlow(t *testing.T) {
	const (
		tok        = "888999000:applySecretTokenValue"
		operatorID = int64(616161)
		chatID     = int64(616161)
	)
	now := time.Unix(1766000300, 0)

	var (
		mu            sync.Mutex
		sent          []map[string]any
		edited        []map[string]any
		queuedBatches [][]tgUpdate
		planResp      ApplyPlan
		execCalls     int
		planCalls     int
	)
	enqueue := func(ups ...tgUpdate) {
		mu.Lock()
		queuedBatches = append(queuedBatches, ups)
		mu.Unlock()
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch {
		case strings.HasSuffix(r.URL.Path, "/setMyCommands"):
			_, _ = w.Write([]byte(`{"ok":true}`))
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			mu.Lock()
			var batch []tgUpdate
			if len(queuedBatches) > 0 {
				batch = queuedBatches[0]
				queuedBatches = queuedBatches[1:]
			}
			mu.Unlock()
			if batch == nil {
				time.Sleep(15 * time.Millisecond)
				batch = []tgUpdate{}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": batch})
		case strings.HasSuffix(r.URL.Path, "/answerCallbackQuery"):
			_, _ = w.Write([]byte(`{"ok":true}`))
		case strings.HasSuffix(r.URL.Path, "/editMessageText"):
			mu.Lock()
			edited = append(edited, body)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true}`))
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			mu.Lock()
			sent = append(sent, body)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	planResp = ApplyPlan{
		Status:          "planned",
		CurrentRevision: "479f285983cc56ebbf6e0658f7703e3afe04951d",
		TargetRevision:  "32559fce4227c4f78f3c79ad98c6ee625bb3c8b6",
		ChangedFiles:    []string{"factory/sandbox/__init__.py"},
		FactoryChanged:  true,
		ActionsPlanned:  []string{"recreate hermes-bootstrap and hermes"},
	}

	bot, err := NewBot(BotConfig{
		Creds:        TelegramCreds{BotToken: tok, ChatID: strconv.FormatInt(chatID, 10)},
		AllowedUsers: map[int64]struct{}{operatorID: {}},
		APIBase:      srv.URL,
		HTTPClient:   srv.Client(),
		PollTimeout:  time.Second,
		Now:          func() time.Time { return now },
		Handlers: BotHandlers{
			Status:    func(context.Context, string) (StatusSnapshot, error) { return StatusSnapshot{}, nil },
			Defects:   func(context.Context, bool) ([]Defect, []ContainerStatus, error) { return nil, nil, nil },
			StartWork: func(context.Context, WorkRequest) (WorkOutcome, error) { return WorkOutcome{}, nil },
			ApplyPlan: func(context.Context) (ApplyPlan, error) {
				mu.Lock()
				planCalls++
				resp := planResp
				mu.Unlock()
				return resp, nil
			},
			ApplyExec: func(context.Context, string) (ApplyPlan, error) {
				mu.Lock()
				execCalls++
				mu.Unlock()
				return ApplyPlan{
					Status:              "applied",
					CurrentRevision:     "479f285983cc56ebbf6e0658f7703e3afe04951d",
					TargetRevision:      "32559fce4227c4f78f3c79ad98c6ee625bb3c8b6",
					HealthOK:            true,
					ActionsExecuted:     []string{"recreated hermes"},
					BotRestartScheduled: true,
				}, nil
			},
		},
	})
	if err != nil {
		t.Fatalf("NewBot: %v", err)
	}

	enqueue(
		// Unauthorized /apply ignored.
		tgUpdate{UpdateID: 1, Message: &tgMessage{From: &tgUser{ID: 999}, Chat: tgChat{ID: chatID}, Date: now.Unix(), Text: "/apply --yes"}},
		// Authorized /apply plan returns confirmation button.
		tgUpdate{UpdateID: 2, Message: &tgMessage{From: &tgUser{ID: operatorID}, Chat: tgChat{ID: chatID}, Date: now.Unix(), Text: "/apply"}},
	)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- bot.Run(ctx) }()

	waitFor := func(cond func() bool, desc string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			ok := cond()
			mu.Unlock()
			if ok {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", desc)
	}

	waitFor(func() bool { return len(sent) >= 1 }, "apply plan reply")
	planJSON, _ := json.Marshal(sent[0])
	if !strings.Contains(string(planJSON), "hk:act:apply:32559fc") || !strings.Contains(string(planJSON), "Confirmar Apply") {
		t.Fatalf("missing confirm apply button: %s", string(planJSON))
	}

	// Blocked plan omits confirm button.
	mu.Lock()
	planResp = ApplyPlan{
		Status:          "blocked",
		CurrentRevision: "479f285983cc56ebbf6e0658f7703e3afe04951d",
		TargetRevision:  "aaaaaaa000000000000000000000000000000000",
		ChangedFiles:    []string{"hub/compose.yaml"},
		BlockedFiles:    []string{"hub/compose.yaml"},
		BlockedReasons:  []string{"Compose topology requires workstation."},
	}
	mu.Unlock()
	enqueue(tgUpdate{UpdateID: 3, CallbackQuery: &tgCallbackQuery{ID: "cb-plan", From: &tgUser{ID: operatorID}, Message: &tgMessage{MessageID: 1, Chat: tgChat{ID: chatID}}, Data: "hk:v:apply:plan"}})
	waitFor(func() bool { return len(edited) >= 1 }, "blocked plan edit")
	blockedJSON, _ := json.Marshal(edited[0])
	if strings.Contains(string(blockedJSON), "hk:act:apply:") || !strings.Contains(string(blockedJSON), "bloqueado") {
		t.Fatalf("blocked plan should omit confirm button: %s", string(blockedJSON))
	}

	// Confirm callback triggers ApplyExec and reports restart notice.
	enqueue(tgUpdate{UpdateID: 4, CallbackQuery: &tgCallbackQuery{ID: "cb-exec", From: &tgUser{ID: operatorID}, Message: &tgMessage{MessageID: 1, Chat: tgChat{ID: chatID}}, Data: "hk:act:apply:32559fc"}})
	waitFor(func() bool { return len(sent) >= 3 }, "apply start + completion messages")
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run error: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if planCalls != 2 || execCalls != 1 {
		t.Fatalf("unexpected calls: plan=%d exec=%d", planCalls, execCalls)
	}
	execJSON, _ := json.Marshal(sent[len(sent)-1])
	if !strings.Contains(string(execJSON), "Apply concluído") || !strings.Contains(string(execJSON), "reiniciará") {
		t.Fatalf("unexpected apply result message: %s", string(execJSON))
	}
}

func TestApplyViewsForOperatorAndCI(t *testing.T) {
	rev := "32559fce4227c4f78f3c79ad98c6ee625bb3c8b6"
	body, kb := formatApplyPlanView(ApplyPlan{Status: "planned", TargetRevision: rev, TierDFiles: []string{"hub/compose.yaml"}, RequiresOperatorApproval: true})
	raw, _ := json.Marshal(kb)
	if strings.Contains(string(raw), "hk:act:apply:") || !strings.Contains(string(raw), "hk:act:apply-d:") || !strings.Contains(body, "Faixa D") || !strings.Contains(body, "aitown housekeeper apply") {
		t.Fatalf("Tier D plan must show the operator command and no confirm button: %s %s", body, raw)
	}
	for _, view := range []func(ApplyPlan) (string, InlineKeyboard){formatApplyPlanView, formatApplyResultView} {
		body, kb = view(ApplyPlan{Status: "waiting_ci", TargetRevision: rev, MissingImages: []string{"hermes"}})
		raw, _ = json.Marshal(kb)
		if !strings.Contains(body, "Aguardando CI") || !strings.Contains(body, "hermes") || !strings.Contains(string(raw), "Verificar CI") {
			t.Fatalf("unexpected waiting_ci view: %s %s", body, raw)
		}
		body, _ = view(ApplyPlan{Status: "approval_required", TargetRevision: rev})
		if !strings.Contains(body, "Operador necessário") {
			t.Fatalf("unexpected approval_required view: %s", body)
		}
	}
}

func TestPhoneApprovalButtonAndCallback(t *testing.T) {
	rev := "32559fce4227c4f78f3c79ad98c6ee625bb3c8b6"
	_, kb := formatApplyPlanView(ApplyPlan{Status: "planned", TargetRevision: rev, TierDFiles: []string{"hub/compose.yaml"}, RequiresOperatorApproval: true})
	if raw, _ := json.Marshal(kb); !strings.Contains(string(raw), "hk:act:apply-d:32559fc") {
		t.Fatalf("Tier D plan must offer the approval request: %s", raw)
	}
	got := make(chan string, 1)
	bot, err := NewBot(BotConfig{
		Creds:        TelegramCreds{BotToken: "111222:fakeTokenValueABCDEFGH", ChatID: "1"},
		AllowedUsers: map[int64]struct{}{1: {}},
		APIBase:      "http://127.0.0.1:0",
		Handlers: BotHandlers{
			Status:    func(context.Context, string) (StatusSnapshot, error) { return StatusSnapshot{}, nil },
			Defects:   func(context.Context, bool) ([]Defect, []ContainerStatus, error) { return nil, nil, nil },
			StartWork: func(context.Context, WorkRequest) (WorkOutcome, error) { return WorkOutcome{}, nil },
			ApplyWithApproval: func(_ context.Context, short string) (ApplyPlan, error) {
				got <- short
				return ApplyPlan{Status: "denied", TargetRevision: rev}, nil
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	bot.handleCallback(context.Background(), &tgCallbackQuery{ID: "c", Message: &tgMessage{MessageID: 1}, Data: "hk:act:apply-d:32559fc"})
	bot.wg.Wait()
	select {
	case short := <-got:
		if short != "32559fc" {
			t.Fatalf("unexpected short SHA %q", short)
		}
	default:
		t.Fatal("ApplyWithApproval not called")
	}
	for status, want := range map[string]string{"denied": "recusada", "approval_expired": "expirada"} {
		if body, _ := formatApplyResultView(ApplyPlan{Status: status, TargetRevision: rev}); !strings.Contains(body, want) {
			t.Fatalf("unexpected %s view: %s", status, body)
		}
	}
}
