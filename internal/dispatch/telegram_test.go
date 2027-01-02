package dispatch

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
	"github.com/daviholandas/riseon.aitown/internal/tgview"
)

const (
	testTelegramKey   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testTelegramOwner = int64(424242)
)

type factoryYAMLToggle struct {
	base    http.RoundTripper
	raw     string
	missing bool
}

func (rt *factoryYAMLToggle) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/repos/"+testRepo+"/contents/factory.yaml") {
		w := httptest.NewRecorder()
		if rt.missing {
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"message":"not found"}`))
		} else {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(200)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type":     "file",
				"encoding": "base64",
				"size":     len(rt.raw),
				"content":  base64.StdEncoding.EncodeToString([]byte(rt.raw)),
			})
		}
		return w.Result(), nil
	}
	return rt.base.RoundTrip(r)
}

func newTelegramTestService(t *testing.T, extraProjects ...Project) (*Service, *fakeGitHub, http.Handler, *telegramAPI, *factoryYAMLToggle) {
	t.Helper()
	fx := newFixture(t)
	service, fake := fx.s, fx.f
	yamlRT := &factoryYAMLToggle{
		base: service.g.client.Transport,
		raw:  "kind: cli\ndelivery: none\nsensitive_paths: [auth]\n",
	}
	if yamlRT.base == nil {
		yamlRT.base = http.DefaultTransport
	}
	clientCopy := *service.g.client
	clientCopy.Transport = yamlRT
	service.g.client = &clientCopy
	service.cfg.NotifyURL = "http://notify-gateway.test/notify/send"
	service.cfg.NotifyKey = strings.Repeat("n", 32)
	if len(extraProjects) > 0 {
		for _, p := range extraProjects {
			p.Repo = strings.ToLower(p.Repo)
			if len(p.Checks) == 0 {
				p.Checks = []string{"verify / verify", "security / security"}
			}
			if p.CheckApp == "" {
				p.CheckApp = "github-actions"
			}
			sp := StoredProject{
				Repo:          p.Repo,
				Checks:        p.Checks,
				CheckApp:      p.CheckApp,
				ConnectedAt:   utcNow(),
				UpdatedAt:     utcNow(),
				Source:        "yaml",
				DefaultBranch: "main",
			}
			if err := service.projectStore.add(sp); err != nil {
				t.Fatalf("add extra project %s: %v", p.Repo, err)
			}
		}
		service.mu.Lock()
		service.syncProjectsFromStoreLocked()
		service.mu.Unlock()
	}
	h, err := service.TelegramHandler(testTelegramOwner, testTelegramKey)
	if err != nil {
		t.Fatalf("TelegramHandler: %v", err)
	}
	return service, fake, h, h.(*telegramAPI), yamlRT
}

func callTelegramRaw(h http.Handler, method, path, contentType, auth string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func callTelegram(t *testing.T, h http.Handler, owner, update int64, command, args string) (int, telegramReply) {
	t.Helper()
	b, err := json.Marshal(telegramRequest{Owner: owner, Update: update, Command: command, Args: args})
	if err != nil {
		t.Fatal(err)
	}
	w := callTelegramRaw(h, "POST", "/v1/command", "application/json", "Bearer "+testTelegramKey, b)
	var out telegramReply
	if w.Code == 200 {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode reply: %v (%s)", err, w.Body.String())
		}
	}
	return w.Code, out
}

// tokens are the buttons of a reply that change something.
func tokens(r telegramReply) []tgview.Button {
	var out []tgview.Button
	for _, row := range r.Rows {
		for _, b := range row {
			if b.Token != "" {
				out = append(out, b)
			}
		}
	}
	return out
}

// confirmation is the token of the Confirmar button, or "".
func confirmation(r telegramReply) string {
	for _, b := range tokens(r) {
		if b.Label == "Confirmar" && b.Style == tgview.Success {
			return b.Token
		}
	}
	return ""
}

func TestTelegramHandlerConfigValidation(t *testing.T) {
	s := newFixture(t).s
	if _, err := s.TelegramHandler(0, testTelegramKey); err == nil {
		t.Fatal("expected error for zero owner")
	}
	if _, err := s.TelegramHandler(testTelegramOwner, "short"); err == nil {
		t.Fatal("expected error for invalid key")
	}
	if _, err := s.TelegramHandler(testTelegramOwner, testTelegramKey); err == nil {
		t.Fatal("expected error when notifications are disabled")
	}
	s.cfg.NotifyURL = "http://notify-gateway.test/notify/send"
	s.cfg.NotifyKey = strings.Repeat("n", 32)
	if _, err := s.TelegramHandler(testTelegramOwner, testTelegramKey); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestTelegramHandlerAuthAndHardening(t *testing.T) {
	s, _, h, _, _ := newTelegramTestService(t)
	validBody, _ := json.Marshal(telegramRequest{Owner: testTelegramOwner, Update: 1, Command: "ajuda"})

	// Dashboard routes are unreachable on the command socket.
	for _, p := range []string{"/api/v1/board", "/api/v1/login", "/healthz", "/v1/command?x=1", "/v1/other"} {
		w := callTelegramRaw(h, "POST", p, "application/json", "Bearer "+testTelegramKey, validBody)
		if w.Code != 404 {
			t.Fatalf("path %s: expected 404, got %d", p, w.Code)
		}
	}
	// Only POST is accepted.
	if w := callTelegramRaw(h, "GET", "/v1/command", "application/json", "Bearer "+testTelegramKey, nil); w.Code != 404 {
		t.Fatalf("GET: expected 404, got %d", w.Code)
	}
	// Missing/wrong key returns 403.
	if w := callTelegramRaw(h, "POST", "/v1/command", "application/json", "", validBody); w.Code != 403 {
		t.Fatalf("missing auth: expected 403, got %d", w.Code)
	}
	if w := callTelegramRaw(h, "POST", "/v1/command", "application/json", "Bearer "+strings.Repeat("f", 64), validBody); w.Code != 403 {
		t.Fatalf("wrong auth: expected 403, got %d", w.Code)
	}
	// Duplicate Authorization header rejected.
	req := httptest.NewRequest("POST", "/v1/command", bytes.NewReader(validBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Add("Authorization", "Bearer "+testTelegramKey)
	req.Header.Add("Authorization", "Bearer "+testTelegramKey)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatalf("duplicate auth header: expected 403, got %d", w.Code)
	}
	// Dashboard session cookie does not work on the command socket.
	req = httptest.NewRequest("POST", "/v1/command", bytes.NewReader(validBody))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: "valid-looking-token"})
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatalf("cookie only: expected 403, got %d", w.Code)
	}
	// Command key does not work on the dashboard.
	dashReq := httptest.NewRequest("GET", "/api/v1/board", nil)
	dashReq.Header.Set("Authorization", "Bearer "+testTelegramKey)
	dw := httptest.NewRecorder()
	s.Handler().ServeHTTP(dw, dashReq)
	if dw.Code != 401 {
		t.Fatalf("command key on dashboard: expected 401, got %d", dw.Code)
	}
	// Wrong content-type and content-encoding return 415.
	if w := callTelegramRaw(h, "POST", "/v1/command", "text/plain", "Bearer "+testTelegramKey, validBody); w.Code != 415 {
		t.Fatalf("text/plain: expected 415, got %d", w.Code)
	}
	req = httptest.NewRequest("POST", "/v1/command", bytes.NewReader(validBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("Authorization", "Bearer "+testTelegramKey)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 415 {
		t.Fatalf("gzip: expected 415, got %d", w.Code)
	}
	// Unknown field, trailing JSON, bad update ID, oversize body return 400.
	for name, body := range map[string]string{
		"unknown":  `{"owner":424242,"update":1,"command":"ajuda","extra":true}`,
		"trailing": `{"owner":424242,"update":1,"command":"ajuda"}{}`,
		"zero_upd": `{"owner":424242,"update":0,"command":"ajuda"}`,
		"oversize": `{"owner":424242,"update":1,"command":"ajuda","args":"` + strings.Repeat("a", 33<<10) + `"}`,
	} {
		if w := callTelegramRaw(h, "POST", "/v1/command", "application/json", "Bearer "+testTelegramKey, []byte(body)); w.Code != 400 {
			t.Fatalf("%s: expected 400, got %d", name, w.Code)
		}
	}
	// Wrong owner returns 403.
	if code, _ := callTelegram(t, h, 999999, 2, "ajuda", ""); code != 403 {
		t.Fatalf("wrong owner: expected 403, got %d", code)
	}
	// Valid request succeeds and returns Cache-Control: no-store.
	w = callTelegramRaw(h, "POST", "/v1/command", "application/json", "Bearer "+testTelegramKey, validBody)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("valid request: code=%d cache=%q", w.Code, w.Header().Get("Cache-Control"))
	}
	// Rate limit kicks in after 30 requests in a minute.
	for i := 0; i < 30; i++ {
		w = callTelegramRaw(h, "POST", "/v1/command", "application/json", "Bearer "+testTelegramKey, validBody)
	}
	if w.Code != 429 {
		t.Fatalf("expected 429 after rate limit, got %d", w.Code)
	}
}

func TestTelegramNovaTemplatesDedupAndDailyCap(t *testing.T) {
	s, fake, h, _, _ := newTelegramTestService(t)

	// Missing args lists options.
	code, rep := callTelegram(t, h, testTelegramOwner, 10, "nova", "")
	if code != 200 || !strings.Contains(rep.Text, "funcionalidade") || !strings.Contains(rep.Text, "seguranca") {
		t.Fatalf("unexpected /nova reply: %d %q", code, rep.Text)
	}
	// Accented aliases return copyable template without confirmation token.
	for _, key := range []string{"débito", "segurança", "erro", "melhoria", "funcionalidade"} {
		_, rep = callTelegram(t, h, testTelegramOwner, 11, "nova", key)
		if !strings.Contains(rep.Text, "<pre>/nova ") || confirmation(rep) != "" {
			t.Fatalf("template %s unexpected reply: %+v", key, rep)
		}
	}
	// Incomplete template refused.
	_, rep = callTelegram(t, h, testTelegramOwner, 12, "nova", "erro "+testRepo+"\nTítulo: Bug\nPassos para reproduzir: x\nO que aconteceu:\nO que deveria acontecer: y")
	if confirmation(rep) != "" {
		t.Fatalf("expected incomplete template to be refused, got %+v", rep)
	}
	if !strings.Contains(rep.Text, "reproduzir: x") || !strings.Contains(rep.Text, "Aceite") {
		t.Fatalf("missing fields must retain submitted text: %+v", rep)
	}
	// Valid filled template prepares a confirmation and escapes untrusted HTML.
	body := "erro " + testRepo + "\nTítulo: <script>alert(1)</script>\nDescrição: falhou\nReprodução: abrir\nAceite: funcionar\nLogin (sim/não): sim\nPagamento (sim/não): não\nBanco (sim/não): não\nSegredos (sim/não): não\nPrioridade (alta/média/baixa): alta"
	_, prep := callTelegram(t, h, testTelegramOwner, 100, "nova", body)
	if confirmation(prep) == "" || strings.Contains(prep.Text, "<script>") {
		t.Fatalf("unexpected prepare reply: %+v", prep)
	}
	// Confirm creates the issue once.
	_, conf := callTelegram(t, h, testTelegramOwner, 101, "token", confirmation(prep))
	if !strings.Contains(conf.Text, "criada") || fake.created == nil {
		t.Fatalf("expected issue created: %+v fake.created=%v", conf, fake.created)
	}
	labels := map[string]bool{}
	for _, label := range fake.created.Labels {
		labels[label.Name] = true
	}
	if !labels["sensitive"] || !labels["priority:high"] || !strings.Contains(fake.created.Body, "## Acceptance Criteria") {
		t.Fatalf("created item lost form answers: %+v", fake.created)
	}
	// Reusing the same confirmation token fails.
	_, reuse := callTelegram(t, h, testTelegramOwner, 102, "token", confirmation(prep))
	if !strings.Contains(reuse.Text, "vencida ou já usada") {
		t.Fatalf("expected reused token refused: %+v", reuse)
	}
	// Duplicate Telegram update_id refuses to create a second issue.
	fake.created = nil
	_, dupPrep := callTelegram(t, h, testTelegramOwner, 100, "nova", body)
	_, dupConf := callTelegram(t, h, testTelegramOwner, 103, "token", confirmation(dupPrep))
	if !strings.Contains(dupConf.Text, "já foi processada") || fake.created != nil {
		t.Fatalf("expected duplicate update blocked: %+v created=%v", dupConf, fake.created)
	}
	// Daily creation cap is enforced.
	s.mu.Lock()
	st := s.telegramStateLocked(utcNow())
	st.Create = telegramCreateLimit
	s.mu.Unlock()
	_, capPrep := callTelegram(t, h, testTelegramOwner, 200, "nova", body)
	_, capConf := callTelegram(t, h, testTelegramOwner, 201, "token", confirmation(capPrep))
	if !strings.Contains(capConf.Text, "Limite diário") || fake.created != nil {
		t.Fatalf("expected daily create cap enforced: %+v created=%v", capConf, fake.created)
	}
}

func TestTelegramMoverReadyApprovalAndSensitiveRefusal(t *testing.T) {
	s, fake, h, api, yamlRT := newTelegramTestService(t)

	// Seed a refined feature (LeadDone + spec).
	fake.i.Body = "Issue body\n\n" + specMarker + "## Specification\nAdd greeting.\n\n## Acceptance criteria\n- Prints hi\n"
	fake.i.Labels = []label{{Name: "stage:refining"}, {Name: "type:feature"}, {Name: "priority:medium"}}
	fake.timeline = append(fake.timeline,
		timelineEntry{ID: 100, Event: "labeled", Label: label{Name: "type:feature"}, Actor: &identity{testOwner}, Created: utcNow().Add(-10 * time.Minute)},
		timelineEntry{ID: 101, Event: "labeled", Label: label{Name: "stage:refining"}, Actor: &identity{testOwner}, Created: utcNow().Add(-9 * time.Minute)},
	)
	s.mu.Lock()
	rec := s.record(testRepo, 12)
	rec.LeadDone = true
	rec.Readiness = &readinessState{
		State: board.ReadinessReady, Digest: contentVersion(fake.i), CheckedTitle: fake.i.Title, CheckedBody: fake.i.Body, UpdatedAt: utcNow(),
	}
	s.mu.Unlock()

	// 1. Unrefined feature is refused with dashboard link.
	s.mu.Lock()
	rec.LeadDone = false
	s.mu.Unlock()
	_, rep := callTelegram(t, h, testTelegramOwner, 1, "mover", testRepo+" #12 pronto")
	if confirmation(rep) != "" || !strings.Contains(rep.Text, "https://factory.example.com/#item/") {
		t.Fatalf("unrefined feature should be refused with dashboard link: %+v", rep)
	}
	s.mu.Lock()
	rec.LeadDone = true
	s.mu.Unlock()

	// 2. Sensitive label is refused with dashboard link.
	fake.addLabel(12, "sensitive", testOwner)
	_, rep = callTelegram(t, h, testTelegramOwner, 2, "mover", testRepo+" 12 pronto")
	if confirmation(rep) != "" || !strings.Contains(rep.Text, "Esse movimento precisa ser feito no painel.") {
		t.Fatalf("sensitive item should be refused: %+v", rep)
	}
	fake.removeLabel(12, "sensitive", testOwner)

	// 3. Mentioning a sensitive path (including ../ traversal) is refused.
	origBody := fake.i.Body
	fake.i.Body = origBody + "\nAdjust src/../auth/main.txt\n"
	s.mu.Lock()
	rec.Readiness.Digest = contentVersion(fake.i)
	s.mu.Unlock()
	_, rep = callTelegram(t, h, testTelegramOwner, 3, "mover", testRepo+" 12 pronto")
	if confirmation(rep) != "" || !strings.Contains(rep.Text, "painel") {
		t.Fatalf("sensitive path traversal should be refused: %+v", rep)
	}

	// 4. "## Sensitive paths and risks" section is refused.
	fake.i.Body = origBody + "\n## Sensitive paths and risks\n- touches tokens\n"
	s.mu.Lock()
	rec.Readiness.Digest = contentVersion(fake.i)
	s.mu.Unlock()
	_, rep = callTelegram(t, h, testTelegramOwner, 4, "mover", testRepo+" 12 pronto")
	if confirmation(rep) != "" || !strings.Contains(rep.Text, "painel") {
		t.Fatalf("sensitive section should be refused: %+v", rep)
	}
	fake.i.Body = origBody
	s.mu.Lock()
	rec.Readiness.Digest = contentVersion(fake.i)
	s.mu.Unlock()

	// 5. type:security is refused.
	fake.labels([]string{"stage:refining", "type:security", "priority:medium"}, testOwner)
	_, rep = callTelegram(t, h, testTelegramOwner, 5, "mover", testRepo+" 12 pronto")
	if confirmation(rep) != "" || !strings.Contains(rep.Text, "Esse movimento precisa ser feito no painel.") {
		t.Fatalf("security item should be refused: %+v", rep)
	}
	fake.labels([]string{"stage:refining", "type:feature", "priority:medium"}, testOwner)

	// 6. Production/staging/done moves are refused with dashboard link.
	for _, stage := range []string{"producao", "homologacao", "concluido", "revisao"} {
		_, rep = callTelegram(t, h, testTelegramOwner, 6, "mover", testRepo+" 12 "+stage)
		if confirmation(rep) != "" || !strings.Contains(rep.Text, "painel") {
			t.Fatalf("stage %s should be refused: %+v", stage, rep)
		}
	}

	// 7. Missing/invalid factory.yaml fails closed.
	yamlRT.missing = true
	_, rep = callTelegram(t, h, testTelegramOwner, 7, "mover", testRepo+" 12 pronto")
	if confirmation(rep) != "" || !strings.Contains(rep.Text, "painel") {
		t.Fatalf("missing factory.yaml should fail closed: %+v", rep)
	}
	yamlRT.missing = false

	// 8. Content change between prepare and confirm is refused.
	_, prep := callTelegram(t, h, testTelegramOwner, 8, "mover", testRepo+" 12 Pronto")
	if confirmation(prep) == "" || len(prep.Digest) != 64 {
		t.Fatalf("expected valid prepare reply: %+v", prep)
	}
	fake.i.Body += "\nSneaky edit\n"
	_, stale := callTelegram(t, h, testTelegramOwner, 9, "token", confirmation(prep))
	if !strings.Contains(stale.Text, "mudou") && !strings.Contains(stale.Text, "prontidão") {
		t.Fatalf("expected stale content refused: %+v", stale)
	}

	// 9. Expired confirmation is refused.
	s.mu.Lock()
	rec.Readiness.Digest = contentVersion(fake.i)
	s.mu.Unlock()
	_, expPrep := callTelegram(t, h, testTelegramOwner, 10, "mover", testRepo+" 12 pronto")
	if confirmation(expPrep) == "" {
		t.Fatalf("expected valid prepare: %+v", expPrep)
	}
	p := api.pending[confirmation(expPrep)]
	p.expires = utcNow().Add(-time.Second)
	api.pending[confirmation(expPrep)] = p
	_, exp := callTelegram(t, h, testTelegramOwner, 11, "token", confirmation(expPrep))
	if !strings.Contains(exp.Text, "vencida") {
		t.Fatalf("expected expired confirmation refused: %+v", exp)
	}

	// 10. Happy path: approves common refined feature, records ReadyDigest/TelegramReady, enqueues approval notification.
	_, okPrep := callTelegram(t, h, testTelegramOwner, 12, "mover", testRepo+" 12 pronto")
	if confirmation(okPrep) == "" {
		t.Fatalf("expected valid prepare: %+v", okPrep)
	}
	_, okConf := callTelegram(t, h, testTelegramOwner, 13, "token", confirmation(okPrep))
	if !strings.Contains(okConf.Text, "Pronto") {
		t.Fatalf("expected move confirmed: %+v", okConf)
	}
	s.mu.Lock()
	if rec.ReadyDigest == "" || rec.TelegramReady != okPrep.Digest {
		s.mu.Unlock()
		t.Fatalf("approval digest not persisted: ready=%q telegram=%q want=%q", rec.ReadyDigest, rec.TelegramReady, okPrep.Digest)
	}
	if s.state.data.Notify == nil || len(s.state.data.Notify.Queue) == 0 {
		s.mu.Unlock()
		t.Fatal("expected dispatcher notification enqueued for Telegram approval")
	}
	queued := s.state.data.Notify.Queue[len(s.state.data.Notify.Queue)-1]
	if queued.Kind != "telegram_approval" || !strings.Contains(queued.Text, "Aprovação pelo Telegram") || !strings.Contains(queued.Text, okPrep.Digest[:12]) {
		s.mu.Unlock()
		t.Fatalf("unexpected approval notification: %+v", queued)
	}
	s.mu.Unlock()
	// Confirm cannot be replayed.
	_, replay := callTelegram(t, h, testTelegramOwner, 14, "token", confirmation(okPrep))
	if !strings.Contains(replay.Text, "vencida ou já usada") {
		t.Fatalf("expected replay refused: %+v", replay)
	}
}

func TestTelegramMoverReadyRollbackAndDailyCap(t *testing.T) {
	s, fake, h, _, _ := newTelegramTestService(t)

	// Non-feature bug refused before readiness check, allowed once readiness passed.
	fake.i.Labels = []label{{Name: "stage:backlog"}, {Name: "type:bug"}, {Name: "priority:medium"}}
	fake.timeline = append(fake.timeline,
		timelineEntry{ID: 100, Event: "labeled", Label: label{Name: "type:bug"}, Actor: &identity{testOwner}, Created: utcNow().Add(-10 * time.Minute)},
		timelineEntry{ID: 101, Event: "labeled", Label: label{Name: "stage:backlog"}, Actor: &identity{testOwner}, Created: utcNow().Add(-9 * time.Minute)},
	)
	_, refusedPrep := callTelegram(t, h, testTelegramOwner, 1, "mover", testRepo+" 12 pronto")
	if confirmation(refusedPrep) != "" || !strings.Contains(refusedPrep.Text, "prontidão") {
		t.Fatalf("expected bug move before readiness to be refused: %+v", refusedPrep)
	}
	s.mu.Lock()
	s.record(testRepo, 12).Readiness = &readinessState{
		State: board.ReadinessReady, Digest: contentVersion(fake.i), CheckedTitle: fake.i.Title, CheckedBody: fake.i.Body, UpdatedAt: utcNow(),
	}
	_ = s.save()
	s.mu.Unlock()
	_, prep := callTelegram(t, h, testTelegramOwner, 1, "mover", testRepo+" 12 pronto")
	if confirmation(prep) == "" {
		t.Fatalf("expected valid bug prepare: %+v", prep)
	}
	_, conf := callTelegram(t, h, testTelegramOwner, 2, "token", confirmation(prep))
	if !strings.Contains(conf.Text, "Pronto") {
		t.Fatalf("expected bug moved to pronto: %+v", conf)
	}
	s.mu.Lock()
	rec := s.record(testRepo, 12)
	if rec.TelegramReady != prep.Digest {
		s.mu.Unlock()
		t.Fatalf("expected TelegramReady set, got %q", rec.TelegramReady)
	}
	// Moving back to backlog clears TelegramReady.
	c := card{repo: testRepo, issue: fake.i, valid: true, item: board.Item{Repo: testRepo, Number: 12, Stage: "ready"}}
	s.mu.Unlock()
	fake.i.Labels = []label{{Name: "stage:ready"}, {Name: "type:bug"}, {Name: "priority:medium"}}
	s.mu.Lock()
	if _, err := s.moveItemLocked(context.Background(), c, rec, "backlog", false); err != nil {
		s.mu.Unlock()
		t.Fatalf("move back to backlog: %v", err)
	}
	if rec.TelegramReady != "" {
		s.mu.Unlock()
		t.Fatalf("expected TelegramReady cleared, got %q", rec.TelegramReady)
	}
	// Verify daily cap refuses further Telegram approvals.
	st := s.telegramStateLocked(utcNow())
	st.Ready = telegramReadyLimit
	s.mu.Unlock()
	fake.i.Labels = []label{{Name: "stage:backlog"}, {Name: "type:bug"}, {Name: "priority:medium"}}
	_, capPrep := callTelegram(t, h, testTelegramOwner, 3, "mover", testRepo+" 12 pronto")
	_, capConf := callTelegram(t, h, testTelegramOwner, 4, "token", confirmation(capPrep))
	if !strings.Contains(capConf.Text, "Limite diário") {
		t.Fatalf("expected daily ready cap enforced: %+v", capConf)
	}
}

func TestTelegramQuadroStatusMetricasAndProjeto(t *testing.T) {
	s, _, h, _, _ := newTelegramTestService(t)
	s.viewMu.Lock()
	s.view.GitHubOK = true
	s.view.Stale = false
	s.view.Items = []board.Item{
		{Repo: testRepo, Number: 1, Title: "<b>One</b>", Stage: "backlog", URL: "https://github.com/" + testRepo + "/issues/1"},
		{Repo: testRepo, Number: 2, Title: "Two", Stage: "backlog", URL: "https://github.com/" + testRepo + "/issues/2"},
		{Repo: testRepo, Number: 3, Title: "Three", Stage: "backlog", URL: "https://github.com/" + testRepo + "/issues/3", NeedsOwner: true, Closed: &board.ItemClosure{}},
		{Repo: testRepo, Number: 4, Title: "Four", Stage: "backlog", URL: "https://github.com/" + testRepo + "/issues/4", Blocked: true, NeedsOwner: true},
	}
	s.viewMu.Unlock()

	// Single project: no repo name prefix, HTML escaped, cut at 3 per stage with count.
	_, brd := callTelegram(t, h, testTelegramOwner, 1, "quadro", "")
	if strings.Contains(brd.Text, "<b>One</b>") || !strings.Contains(brd.Text, "&lt;b&gt;One&lt;/b&gt;") {
		t.Fatalf("expected title escaped: %q", brd.Text)
	}
	if strings.Contains(brd.Text, "example &lt;b&gt;") {
		t.Fatalf("single project should omit repo name: %q", brd.Text)
	}
	if !strings.Contains(brd.Text, "Mais 1 nesta etapa.") {
		t.Fatalf("expected truncation count: %q", brd.Text)
	}

	// Multiple projects: repo name included.
	s2, _, h2, _, _ := newTelegramTestService(t, Project{Repo: "octo-org/second"})
	s2.viewMu.Lock()
	s2.view.GitHubOK = true
	s2.view.Items = []board.Item{
		{Repo: testRepo, Number: 1, Title: "Alpha", Stage: "backlog", URL: "https://github.com/" + testRepo + "/issues/1"},
		{Repo: "octo-org/second", Number: 2, Title: "Beta", Stage: "backlog", URL: "https://github.com/octo-org/second/issues/2"},
	}
	s2.viewMu.Unlock()
	_, brd2 := callTelegram(t, h2, testTelegramOwner, 2, "quadro", "")
	if !strings.Contains(brd2.Text, "example ") || !strings.Contains(brd2.Text, "second ") {
		t.Fatalf("multiple projects should include repo name: %q", brd2.Text)
	}

	// /status reflects healthy state and running count.
	_, st := callTelegram(t, h, testTelegramOwner, 3, "status", "")
	if !strings.Contains(st.Text, "Fábrica disponível.") || !strings.Contains(st.Text, "Nenhuma execução") || !strings.Contains(st.Text, "Problemas abertos: 1 · Aguardam você: 1") || !strings.Contains(st.Text, "Servidores: sem dados") {
		t.Fatalf("unexpected /status: %q", st.Text)
	}

	// /metricas renders today's counters.
	now := utcNow()
	started, finished := now, now.Add(30*time.Second) // Never yesterday, also right after midnight UTC.
	s.mu.Lock()
	s.state.data.Days[now.Format(time.DateOnly)] = budget{Runs: 2, Tokens: 1234}
	s.record(testRepo, 12).Runs = []board.Run{{ID: "r1", StartedAt: started, FinishedAt: &finished}}
	s.mu.Unlock()
	_, met := callTelegram(t, h, testTelegramOwner, 4, "metricas", "")
	if !strings.Contains(met.Text, "Execuções: 2 de ") || !strings.Contains(met.Text, "Tokens: 1,2 mil\n") ||
		!strings.Contains(met.Text, "menos de 1% de ") || !strings.Contains(met.Text, "30 s") {
		t.Fatalf("unexpected /metricas: %q", met.Text)
	}

	// /projeto without args returns unconnected repos from cache as buttons (max 8), skipping connected/archived/disabled.
	s.projectStore.mu.Lock()
	repos := []availableRepoView{
		{Repo: testRepo, Owner: "octo-org", Name: "example", Connected: true},
		{Repo: "octo-org/archived", Owner: "octo-org", Name: "archived", Archived: true},
		{Repo: "octo-org/disabled", Owner: "octo-org", Name: "disabled", Disabled: true},
	}
	for i := 1; i <= 10; i++ {
		name := "app" + string(rune('a'+i-1))
		repos = append(repos, availableRepoView{Repo: "octo-org/" + name, Owner: "octo-org", Name: name})
	}
	s.projectStore.cache = &cachedAvailableRepos{fetchedAt: utcNow(), repos: repos}
	s.projectStore.mu.Unlock()
	_, proj := callTelegram(t, h, testTelegramOwner, 5, "projeto", "")
	if len(tokens(proj)) != 8 || !strings.Contains(proj.Text, "Mostrando 8 de 10") || !strings.Contains(proj.Text, "/#projects") {
		t.Fatalf("unexpected /projeto buttons: %+v", proj)
	}
	for _, btn := range tokens(proj) {
		if len(btn.Token) != 26 || strings.Contains(btn.Token, "/") {
			t.Fatalf("button token must be opaque: %+v", btn)
		}
	}
	// Picking a button is single-use and runs readiness check.
	_, picked := callTelegram(t, h, testTelegramOwner, 6, "token", tokens(proj)[0].Token)
	if !strings.Contains(picked.Text, "Não foi possível verificar") && !strings.Contains(picked.Text, "ajustes") {
		t.Fatalf("expected readiness check after pick: %+v", picked)
	}
	_, reusePick := callTelegram(t, h, testTelegramOwner, 7, "token", tokens(proj)[0].Token)
	if !strings.Contains(reusePick.Text, "vencida ou já usada") {
		t.Fatalf("expected pick token to be single-use: %+v", reusePick)
	}
}

func TestTelegramPhoneShortcutsButtonsAndPausedReady(t *testing.T) {
	s, fake, h, _, _ := newTelegramTestService(t)
	fake.i.Labels = []label{{Name: "stage:refining"}, {Name: "type:feature"}, {Name: "priority:medium"}}
	fake.i.Body = "Body\n\n" + specMarker + "## Specification\nSpec.\n\n## Acceptance criteria\n- OK\n"
	fake.timeline = append(fake.timeline,
		timelineEntry{ID: 100, Event: "labeled", Label: label{Name: "type:feature"}, Actor: &identity{testOwner}, Created: utcNow().Add(-10 * time.Minute)},
		timelineEntry{ID: 101, Event: "labeled", Label: label{Name: "stage:refining"}, Actor: &identity{testOwner}, Created: utcNow().Add(-9 * time.Minute)},
	)
	s.mu.Lock()
	rec := s.record(testRepo, 12)
	rec.LeadDone = true
	rec.Readiness = &readinessState{
		State: board.ReadinessReady, Digest: contentVersion(fake.i), CheckedTitle: fake.i.Title, CheckedBody: fake.i.Body, UpdatedAt: utcNow(),
	}
	s.mu.Unlock()

	// Single project: /nova erro omits repository line in copyable template.
	_, tmpl := callTelegram(t, h, testTelegramOwner, 1, "nova", "erro")
	if !strings.Contains(tmpl.Text, "<pre>/nova erro\nTítulo:") || strings.Contains(tmpl.Text, "organização/repositório") {
		t.Fatalf("single project /nova template should omit repo: %+v", tmpl)
	}
	// Single project: /nova filled without repository works.
	_, prepNova := callTelegram(t, h, testTelegramOwner, 2, "nova", "erro\nTítulo: Falha\nDescrição: b\nReprodução: a\nAceite: c\nLogin (sim/não): não\nPagamento (sim/não): não\nBanco (sim/não): não\nSegredos (sim/não): não\nPrioridade (alta/média/baixa): média")
	if confirmation(prepNova) == "" {
		t.Fatalf("expected single project /nova prepare to succeed: %+v", prepNova)
	}

	// Single project: /mover 12 without stage returns allowed stage buttons.
	_, mvBtns := callTelegram(t, h, testTelegramOwner, 3, "mover", "12")
	if len(tokens(mvBtns)) != 2 {
		t.Fatalf("expected Backlog and Pronto buttons for refined feature in refining: %+v", mvBtns)
	}

	// Pause project: moving to Pronto explains work starts when resumed (prepare + confirm).
	if _, _, err := s.projectStore.setPaused(testRepo, true); err != nil {
		t.Fatal(err)
	}
	_, pausedPrep := callTelegram(t, h, testTelegramOwner, 4, "mover", "12 pronto")
	if confirmation(pausedPrep) == "" || !strings.Contains(pausedPrep.Text, "pausado") || !strings.Contains(pausedPrep.Text, "retomado") {
		t.Fatalf("expected paused notice on prepare: %+v", pausedPrep)
	}
	_, pausedConf := callTelegram(t, h, testTelegramOwner, 5, "token", confirmation(pausedPrep))
	if !strings.Contains(pausedConf.Text, "Pronto") || !strings.Contains(pausedConf.Text, "pausado") || !strings.Contains(pausedConf.Text, "retomado") {
		t.Fatalf("expected paused notice on confirm: %+v", pausedConf)
	}

	// Multiple projects: unique short name works, ambiguous short name returns buttons.
	_, _, h2, _, _ := newTelegramTestService(t, Project{Repo: "other-org/example"})
	_, amb := callTelegram(t, h2, testTelegramOwner, 10, "mover", "example 12 pronto")
	if len(tokens(amb)) != 2 || confirmation(amb) != "" {
		t.Fatalf("expected 2 disambiguation buttons for ambiguous short name: %+v", amb)
	}
	_, ambNova := callTelegram(t, h2, testTelegramOwner, 11, "nova", "erro example\nTítulo: Falha\nDescrição: b\nReprodução: a\nAceite: c\nLogin (sim/não): não\nPagamento (sim/não): não\nBanco (sim/não): não\nSegredos (sim/não): não\nPrioridade (alta/média/baixa): média")
	if len(tokens(ambNova)) != 2 || confirmation(ambNova) != "" {
		t.Fatalf("expected 2 disambiguation buttons for ambiguous /nova short name: %+v", ambNova)
	}
	_, _, h3, _, _ := newTelegramTestService(t, Project{Repo: "octo-org/second"})
	_, uniq := callTelegram(t, h3, testTelegramOwner, 12, "nova", "erro second\nTítulo: Falha\nDescrição: b\nReprodução: a\nAceite: c\nLogin (sim/não): não\nPagamento (sim/não): não\nBanco (sim/não): não\nSegredos (sim/não): não\nPrioridade (alta/média/baixa): média")
	if confirmation(uniq) == "" || !strings.Contains(uniq.Text, "octo-org/second") {
		t.Fatalf("expected unique short name to resolve: %+v", uniq)
	}
}

func TestTelegramProjectOffersPreparation(t *testing.T) {
	s, fake, _ := newProjectFixture(t, "octo-org", nil)
	repo := fake.makePreparedRepo(101, "octo-org/unready", "kind: cli\ndelivery: none\nsensitive_paths: [auth]\n", "[tools]\n", "* @octo-org/maintainers\n")
	delete(repo.files, "factory.yaml")
	fake.addRepo(4242, repo)
	s.cfg.NotifyURL = "http://notify-gateway.test/notify/send"
	s.cfg.NotifyKey = strings.Repeat("n", 32)
	h, err := s.TelegramHandler(testTelegramOwner, testTelegramKey)
	if err != nil {
		t.Fatal(err)
	}
	_, reply := callTelegram(t, h, testTelegramOwner, 101, "projeto", repo.fullName)
	if len(tokens(reply)) != 1 || tokens(reply)[0].Label != "Preparar projeto" {
		t.Fatalf("expected preparation option for unready project: %+v", reply)
	}
	fake.mu.Lock()
	repo.metaStatus = 500
	fake.mu.Unlock()
	_, failed := callTelegram(t, h, testTelegramOwner, 102, "token", tokens(reply)[0].Token)
	if !strings.Contains(failed.Text, "Não foi possível iniciar") {
		t.Fatalf("failed upstream must not start preparation: %+v", failed)
	}
	_, reused := callTelegram(t, h, testTelegramOwner, 103, "token", tokens(reply)[0].Token)
	if !strings.Contains(reused.Text, "vencida ou já usada") {
		t.Fatalf("preparation choice must be single use: %+v", reused)
	}
}

func TestTelegramMetricsPeriodAndProject(t *testing.T) {
	s, _, h, _, _ := newTelegramTestService(t, Project{Repo: "octo-org/second"})
	now := utcNow()
	finished := now.Add(-time.Hour)
	s.mu.Lock()
	s.record(testRepo, 1).Runs = []board.Run{
		{ID: "recent", StartedAt: finished.Add(-time.Minute), FinishedAt: &finished, InputTokens: 20, OutputTokens: 5},
		{ID: "old", StartedAt: now.AddDate(0, 0, -8), InputTokens: 100},
	}
	s.record("octo-org/second", 1).Runs = []board.Run{{ID: "other", StartedAt: now.Add(-time.Hour), InputTokens: 300}}
	s.mu.Unlock()
	s.viewMu.Lock()
	s.details[key(testRepo, 1)] = board.Detail{Item: board.Item{Repo: testRepo, Stage: "done"}, Facts: &board.TaskFacts{
		History: []board.StageChange{{Stage: "done", At: now.Add(-time.Hour)}},
		Blocks:  []board.TimeSpan{{From: now.Add(-time.Hour), To: now}},
		Runs:    []board.Run{{ID: "recent", StartedAt: finished.Add(-time.Minute), FinishedAt: &finished}},
	}}
	s.viewMu.Unlock()
	_, got := callTelegram(t, h, testTelegramOwner, 201, "metricas", "7d example")
	for _, want := range []string{"Execuções: 1", "Tokens: 25", "1 min", "Concluídos: 1", "Intervenções: 1"} {
		if !strings.Contains(got.Text, want) {
			t.Fatalf("missing %q: %+v", want, got)
		}
	}
	_, bad := callTelegram(t, h, testTelegramOwner, 202, "metricas", "nunca")
	if !strings.Contains(bad.Text, "Use /metricas") {
		t.Fatalf("invalid period accepted: %+v", bad)
	}
	_, missing := callTelegram(t, h, testTelegramOwner, 203, "metricas", "7d missing")
	if !strings.Contains(missing.Text, "Projeto não encontrado") {
		t.Fatalf("invalid project accepted: %+v", missing)
	}
}

type fakeTelegramCLIStatuses []telegramCLIStatus

func (f fakeTelegramCLIStatuses) telegramCLIStates() []telegramCLIStatus { return f }

func TestTelegramAgentStatusOptionalAndEscaped(t *testing.T) {
	if got := telegramAgentLines(struct{}{}); len(got) != 0 {
		t.Fatalf("unexpected unavailable agents: %v", got)
	}
	got := telegramAgentLines(fakeTelegramCLIStatuses{{Name: "<cli>", State: "ready"}})
	if len(got) != 1 || got[0] != "&lt;cli&gt;: ready" {
		t.Fatalf("bad agent state: %v", got)
	}
}

func TestTelegramStatusCountsOwnerMerge(t *testing.T) {
	s, _, h, _, _ := newTelegramTestService(t)
	s.viewMu.Lock()
	s.view.Items = []board.Item{
		{Stage: "pull-request", Title: "Aguardando revisão", PR: &board.PR{Number: 1}},
		{Stage: "pull-request", Title: "Falha", PR: &board.PR{Number: 2}, Blocked: true, Problem: &board.ProblemInfo{Reason: "Erro <teste>"}},
		{NeedsOwner: true, Closed: &board.ItemClosure{}},
	}
	s.viewMu.Unlock()
	_, got := callTelegram(t, h, testTelegramOwner, 301, "status", "")
	if !strings.Contains(got.Text, "Aguardam você: 1") || !strings.Contains(got.Text, "Aguardando revisão") || !strings.Contains(got.Text, "Erro &lt;teste&gt;") {
		t.Fatalf("owner count differs from dashboard: %+v", got)
	}
}

func TestTelegramStatusShowsBothNodes(t *testing.T) {
	s, _, h, _, _ := newTelegramTestService(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Query().Get("query"), "node-exporter") {
			t.Errorf("wrong metric query: %s", r.URL.RawQuery)
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"result":[{"metric":{"node_role":"bright"},"value":[1,"1"]},{"metric":{"node_role":"handover"},"value":[1,"0"]}]}}`))
	}))
	defer server.Close()
	s.cfg.MetricsURL = server.URL
	_, got := callTelegram(t, h, testTelegramOwner, 302, "status", "")
	if !strings.Contains(got.Text, "bright: disponível") || !strings.Contains(got.Text, "handover: indisponível") {
		t.Fatalf("unexpected nodes: %+v", got)
	}
}
