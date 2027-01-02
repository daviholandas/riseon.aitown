package dispatch

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/daviholandas/riseon.aitown/internal/board"
	"github.com/daviholandas/riseon.aitown/internal/store"
)

const sessionCookie = "factory_session"
const sessionTTL = 8 * time.Hour

type attempts struct {
	count int
	until time.Time
}
type auth struct {
	origin, host string
	hash         []byte
	mu           sync.Mutex
	sessions     map[string]time.Time
	limits       map[string]attempts
	global       attempts
}

func newAuth(origin, hash string) (*auth, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Path != "" || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery {
		return nil, fmt.Errorf("dashboard origin must be an HTTPS origin")
	}
	cost, err := bcrypt.Cost([]byte(hash))
	if err != nil || cost < 10 || cost > 14 {
		return nil, fmt.Errorf("dashboard bcrypt cost must be 10 to 14")
	}
	return &auth{origin: origin, host: u.Host, hash: []byte(hash), sessions: map[string]time.Time{}, limits: map[string]attempts{}}, nil
}

func (a *auth) session(r *http.Request) (string, time.Time) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || len(c.Value) > 128 {
		return "", time.Time{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	exp := a.sessions[c.Value]
	if !exp.After(utcNow()) {
		delete(a.sessions, c.Value)
		return "", time.Time{}
	}
	return c.Value, exp
}

func (a *auth) login(w http.ResponseWriter, r *http.Request) {
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		ip = r.RemoteAddr
	}
	var req struct {
		Password string `json:"password"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	now := utcNow()
	a.mu.Lock()
	for address, v := range a.limits {
		if !v.until.After(now) {
			delete(a.limits, address)
		}
	}
	for token, until := range a.sessions {
		if !until.After(now) {
			delete(a.sessions, token)
		}
	}
	if !a.global.until.After(now) {
		a.global = attempts{until: now.Add(time.Minute)}
	}
	limit := a.limits[ip]
	if limit.until.IsZero() {
		limit.until = now.Add(time.Minute)
	}
	if limit.count >= 8 || a.global.count >= 24 || len(a.sessions) >= 256 {
		a.mu.Unlock()
		fail(w, 429, "Muitas tentativas. Aguarde um minuto.")
		return
	}
	limit.count++
	a.limits[ip] = limit
	a.global.count++
	a.mu.Unlock()
	if bcrypt.CompareHashAndPassword(a.hash, []byte(req.Password)) != nil {
		fail(w, 401, "Senha incorreta.")
		return
	}
	token := rand.Text()
	cookie, err := r.Cookie(sessionCookie)
	a.mu.Lock()
	if err == nil {
		delete(a.sessions, cookie.Value)
	}
	a.sessions[token] = now.Add(sessionTTL)
	delete(a.limits, ip)
	a.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: token, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: int(sessionTTL.Seconds()), Expires: now.Add(sessionTTL)})
	w.WriteHeader(204)
}

func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		// The polling loop may be waiting on an upstream. Health reflects the HTTP process.
		reply(w, 200, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /api/v1/login", s.auth.login)
	mux.HandleFunc("POST /api/v1/logout", func(w http.ResponseWriter, r *http.Request) {
		token, _ := s.auth.session(r)
		s.auth.mu.Lock()
		delete(s.auth.sessions, token)
		s.auth.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
		w.WriteHeader(204)
	})
	mux.HandleFunc("GET /api/v1/board", func(w http.ResponseWriter, _ *http.Request) {
		s.viewMu.RLock()
		defer s.viewMu.RUnlock()
		reply(w, 200, s.view)
	})
	mux.HandleFunc("GET /api/v1/history", s.settingsHistory)
	mux.HandleFunc("GET /api/v1/items/{owner}/{repo}/{number}", s.detail)
	mux.HandleFunc("GET /api/v1/items/{owner}/{repo}/{number}/history", s.itemHistory)
	mux.HandleFunc("GET /api/v1/items/{owner}/{repo}/{number}/versions", s.itemVersions)
	mux.HandleFunc("GET /api/v1/items/{owner}/{repo}/{number}/runs/{run_id}", s.runTrace)
	mux.HandleFunc("GET /api/v1/items/{owner}/{repo}/{number}/messages", s.getMessages)
	mux.HandleFunc("POST /api/v1/items/{owner}/{repo}/{number}/messages", s.postMessage)
	mux.HandleFunc("PUT /api/v1/items/{owner}/{repo}/{number}/division", s.putDivision)
	mux.HandleFunc("PUT /api/v1/items/{owner}/{repo}/{number}/parts/{id}/agent", s.putPartAgent)
	mux.HandleFunc("POST /api/v1/items", s.create)
	mux.HandleFunc("PATCH /api/v1/items/{owner}/{repo}/{number}", s.editItem)
	mux.HandleFunc("DELETE /api/v1/items/{owner}/{repo}/{number}", s.deleteItem)
	mux.HandleFunc("POST /api/v1/items/{owner}/{repo}/{number}/move", s.move)
	mux.HandleFunc("POST /api/v1/items/{owner}/{repo}/{number}/retry", s.retry)
	mux.HandleFunc("POST /api/v1/items/{owner}/{repo}/{number}/answer", s.answer)
	mux.HandleFunc("POST /api/v1/items/{owner}/{repo}/{number}/readiness/answers", s.postReadinessAnswers)
	mux.HandleFunc("POST /api/v1/items/{owner}/{repo}/{number}/stop", s.stop)
	mux.HandleFunc("POST /api/v1/items/{owner}/{repo}/{number}/return", s.returnItemHTTP)
	mux.HandleFunc("POST /api/v1/items/{owner}/{repo}/{number}/refine", s.refineItemHTTP)
	mux.HandleFunc("POST /api/v1/items/{owner}/{repo}/{number}/close", s.closeItem)
	mux.HandleFunc("POST /api/v1/items/{owner}/{repo}/{number}/archive", s.archiveItem)
	mux.HandleFunc("POST /api/v1/items/{owner}/{repo}/{number}/unarchive", s.unarchiveItem)
	mux.HandleFunc("POST /api/v1/items/{owner}/{repo}/{number}/follow-up", s.followUpItem)
	mux.HandleFunc("GET /api/v1/archive", s.listArchive)
	mux.HandleFunc("GET /api/v1/agents", s.agents)
	mux.HandleFunc("GET /api/v1/models", s.getModels)
	mux.HandleFunc("POST /api/v1/models/refresh", s.refreshModelsCatalog)
	mux.HandleFunc("POST /api/v1/models/{role}/test", s.testRoleModels)
	mux.HandleFunc("PUT /api/v1/models/{role}", s.putRoleModels)
	mux.HandleFunc("DELETE /api/v1/models/{role}", s.deleteRoleModels)
	mux.HandleFunc("GET /api/v1/clis", s.getCLIs)
	mux.HandleFunc("PUT /api/v1/clis/roles/{role}", s.putRoleAgents)
	mux.HandleFunc("DELETE /api/v1/clis/roles/{role}", s.deleteRoleAgents)
	mux.HandleFunc("POST /api/v1/clis/roles/{role}/test", s.testRoleAgent)
	mux.HandleFunc("GET /api/v1/projects", s.projectList)
	mux.HandleFunc("GET /api/v1/projects/available", s.listAvailableProjects)
	mux.HandleFunc("POST /api/v1/projects/available/refresh", s.refreshAvailableProjects)
	mux.HandleFunc("POST /api/v1/projects/check", s.checkProject)
	mux.HandleFunc("POST /api/v1/projects", s.connectProject)
	mux.HandleFunc("POST /api/v1/projects/{owner}/{repo}/labels", s.createProjectLabels)
	mux.HandleFunc("POST /api/v1/projects/{owner}/{repo}/pause", s.pauseProject)
	mux.HandleFunc("POST /api/v1/projects/{owner}/{repo}/resume", s.resumeProject)
	mux.HandleFunc("POST /api/v1/projects/{owner}/{repo}/disconnect", s.disconnectProject)
	mux.HandleFunc("GET /api/v1/preparations", s.listPreparations)
	mux.HandleFunc("POST /api/v1/preparations", s.startPreparation)
	mux.HandleFunc("GET /api/v1/preparations/{owner}/{repo}", s.getPreparation)
	mux.HandleFunc("POST /api/v1/preparations/{owner}/{repo}/retry", s.retryPreparation)
	mux.HandleFunc("POST /api/v1/preparations/{owner}/{repo}/preview", s.previewPreparation)
	mux.HandleFunc("POST /api/v1/preparations/{owner}/{repo}/pr", s.openPreparationPR)
	mux.HandleFunc("POST /api/v1/preparations/{owner}/{repo}/refresh", s.refreshPreparation)
	mux.HandleFunc("POST /api/v1/preparations/{owner}/{repo}/connect", s.connectPreparedProject)
	mux.HandleFunc("POST /api/v1/preparations/{owner}/{repo}/cancel", s.cancelPreparation)
	mux.HandleFunc("GET /api/v1/stream", s.stream)
	mux.HandleFunc("GET /api/v1/metrics", s.metrics)
	mux.HandleFunc("GET /api/v1/health/factory", s.getFactoryHealth)
	mux.HandleFunc("POST /api/v1/health/factory/investigate", s.postInvestigate)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) { fail(w, 404, "Rota não encontrada.") })
	mux.Handle("/", newStaticHandler(os.DirFS(s.cfg.StaticDir)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; frame-ancestors 'none'; form-action 'self'; base-uri 'none'")
		if r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
			if r.Method != "GET" && r.Method != "HEAD" {
				media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
				if media != "application/json" || r.Header.Get("Origin") != s.auth.origin || !strings.EqualFold(r.Host, s.auth.host) {
					fail(w, 403, "Origem ou tipo de conteúdo inválido.")
					return
				}
			}
			if r.Method != "POST" || r.URL.Path != "/api/v1/login" {
				if token, _ := s.auth.session(r); token == "" {
					fail(w, 401, "Faça login para continuar.")
					return
				}
				r = r.WithContext(withOrigin(r.Context(), actorOwner, sourceDashboard))
			}
		}
		mux.ServeHTTP(w, r)
	})
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
func fail(w http.ResponseWriter, status int, message string) {
	reply(w, status, map[string]string{"error": message})
}
func readJSON(w http.ResponseWriter, r *http.Request, out any) bool {
	body := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	body.DisallowUnknownFields()
	if body.Decode(out) != nil || body.Decode(new(any)) != io.EOF {
		fail(w, 400, "JSON inválido.")
		return false
	}
	return true
}

func readOptionalJSON(w http.ResponseWriter, r *http.Request, out any) bool {
	if r.Body == nil || r.ContentLength == 0 {
		return true
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		fail(w, 400, "JSON inválido.")
		return false
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return true
	}
	body := json.NewDecoder(bytes.NewReader(raw))
	body.DisallowUnknownFields()
	if body.Decode(out) != nil || body.Decode(new(any)) != io.EOF {
		fail(w, 400, "JSON inválido.")
		return false
	}
	return true
}

func (s *Service) reference(w http.ResponseWriter, r *http.Request) (string, int, bool) {
	repo := strings.ToLower(r.PathValue("owner") + "/" + r.PathValue("repo"))
	n, err := strconv.Atoi(r.PathValue("number"))
	if err != nil || n < 1 || !s.hasProject(repo) {
		fail(w, 404, "Issue não encontrada.")
		return "", 0, false
	}
	return repo, n, true
}

func (s *Service) detail(w http.ResponseWriter, r *http.Request) {
	repo, n, ok := s.reference(w, r)
	if !ok {
		return
	}
	s.viewMu.RLock()
	d, ok := s.details[key(repo, n)]
	s.viewMu.RUnlock()
	if !ok {
		fail(w, 404, "Issue não encontrada.")
		return
	}
	if d.Facts != nil {
		d.Metrics = ptr(taskMetrics(*d.Facts, utcNow()))
	}
	reply(w, 200, d)
}

type createItemRequest struct {
	Repo, Title, Body, Type, Priority string
	Sensitive                         bool
	Division                          *board.DivisionChoice `json:"division,omitempty"`
}

type itemActionError struct {
	status  int
	message string
}

func (s *Service) validateCreateItem(req createItemRequest) *itemActionError {
	if !s.hasProject(req.Repo) {
		return &itemActionError{403, "Repositório fora da lista permitida."}
	}
	if strings.TrimSpace(req.Title) == "" || len(req.Title) > 256 || len(req.Body) > 48000 || strings.Contains(req.Body, specMarker) ||
		!slices.Contains(types, req.Type) || !slices.Contains(priorities, req.Priority) {
		return &itemActionError{400, "Preencha título, tipo e prioridade válidos."}
	}
	return nil
}

func (s *Service) create(w http.ResponseWriter, r *http.Request) {
	var req createItemRequest
	if !readJSON(w, r, &req) {
		return
	}
	item, err := s.createItem(r.Context(), req)
	if err != nil {
		fail(w, err.status, err.message)
		return
	}
	reply(w, 201, item)
}

func (s *Service) createItem(ctx context.Context, req createItemRequest) (board.Item, *itemActionError) {
	req.Repo = strings.ToLower(req.Repo)
	if err := s.validateCreateItem(req); err != nil {
		return board.Item{}, err
	}
	repo := req.Repo
	s.mu.Lock()
	if s.fatal != nil {
		s.mu.Unlock()
		return board.Item{}, &itemActionError{503, "Despachante indisponível."}
	}
	var division *board.DivisionChoice
	if req.Division != nil {
		if !s.agentMode() {
			s.mu.Unlock()
			return board.Item{}, &itemActionError{409, "A escolha de divisão precisa do runtime de agentes."}
		}
		choice, status, msg := s.validateDivisionLocked(nil, *req.Division, req.Sensitive)
		if status != 0 {
			s.mu.Unlock()
			return board.Item{}, &itemActionError{status, msg}
		}
		division = &choice
	}
	s.mu.Unlock()
	var i issue
	labels := []string{"stage:backlog", "type:" + req.Type, "priority:" + req.Priority}
	if req.Sensitive {
		labels = append(labels, "sensitive")
	}
	err := s.g.call(ctx, repo, "POST", "/issues", map[string]any{"title": req.Title, "body": req.Body, "labels": labels}, &i)
	if err != nil || i.Number < 1 || !s.app(i.User.Login) {
		return board.Item{}, &itemActionError{502, "O GitHub não confirmou a criação da issue."}
	}
	c := card{repo: repo, issue: i, valid: true, item: board.Item{Repo: repo, Number: i.Number, Title: i.Title,
		URL: "https://github.com/" + repo + issuePath(i.Number), Type: &req.Type, Priority: &req.Priority, Stage: "backlog",
		CreatedAt: i.Created.UTC(), UpdatedAt: i.Updated.UTC(), StageSince: i.Created.UTC(), Author: i.User.Login}}
	s.mu.Lock()
	if s.fatal != nil {
		s.mu.Unlock()
		return board.Item{}, &itemActionError{503, "Despachante indisponível."}
	}
	k := key(repo, i.Number)
	var existed bool
	var rec *record
	var prevDivision *board.DivisionChoice
	var prevEvents []board.Event
	s.tellLocked(ctx, store.Event{Task: k, Kind: "created", To: "backlog"})
	if division != nil {
		_, existed = s.state.data.Items[k]
		rec = s.record(repo, i.Number)
		prevDivision, prevEvents = rec.Division, rec.DivisionEvents
		rec.Division = division
		recordDivisionEvent(rec, divisionEventText(*division))
		s.tellLocked(ctx, store.Event{Task: k, Kind: "division_chosen", Detail: eventDetail(map[string]any{"mode": division.Mode, "agents": division.Agents})})
	}
	if s.save() != nil {
		if division != nil {
			if !existed {
				delete(s.state.data.Items, k)
			} else {
				rec.Division, rec.DivisionEvents = prevDivision, prevEvents
			}
		}
		s.mu.Unlock()
		return board.Item{}, &itemActionError{503, "Despachante indisponível."}
	}
	c.item.AllowedMoves = moves(c, nil)
	s.bumpItemEpochLocked(key(repo, i.Number))
	item := s.refreshItem(ctx, repo, i.Number, c)
	s.mu.Unlock()
	s.signalWake()
	return item, nil
}

func (s *Service) edit(w http.ResponseWriter, r *http.Request, work func(card, *record)) {
	repo, n, ok := s.reference(w, r)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fatal != nil {
		fail(w, 503, "Despachante indisponível.")
		return
	}
	c, err := s.readCard(r.Context(), repo, n)
	if err != nil {
		if err == statusError(404) {
			fail(w, 404, "Issue não encontrada.")
		} else {
			fail(w, 502, "Não foi possível ler a issue no GitHub.")
		}
		return
	}
	rec := s.record(repo, n)
	if err := s.syncGitHubStagesLocked(c, rec); err != nil {
		fail(w, 503, "Despachante indisponível.")
		return
	}
	c.item.AllowedMoves = moves(c, rec)
	work(c, rec)
}

func (s *Service) move(w http.ResponseWriter, r *http.Request) {
	var req struct {
		To, From       string
		ContentVersion string `json:"content_version"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	s.edit(w, r, func(c card, rec *record) {
		ctx := r.Context()
		approving := req.To == "ready" && recordsApproval(c, rec)
		if approving && req.ContentVersion != contentVersion(c.issue) {
			s.bumpItemEpochLocked(key(c.repo, c.issue.Number))
			item := s.publishItem(c)
			reply(w, 409, map[string]any{"error": "O texto do item mudou ou ainda precisa ser lido. Leia a versão atual antes de aprovar.", "item": item})
			return
		}
		if c.item.Stage != req.From || !slices.Contains(c.item.AllowedMoves, req.To) {
			item, _ := s.entry(c)
			reply(w, 409, map[string]any{"error": "A etapa mudou ou o movimento não é permitido.", "item": item})
			return
		}
		if approving {
			// Clear any previous Telegram approval digest when the owner approves from the dashboard.
			rec.TelegramReady = ""
		}
		item, err := s.moveItemLocked(ctx, c, rec, req.To, approving)
		if err != nil {
			fail(w, err.status, err.message)
			return
		}
		reply(w, 200, item)
	})
}

func (s *Service) moveItemLocked(ctx context.Context, c card, rec *record, to string, approving bool) (board.Item, *itemActionError) {
	if to == "ready" {
		if !readinessPassed(c, rec) {
			return board.Item{}, &itemActionError{409, reasonReadinessRequired}
		}
		digest, _, err := s.instructions(ctx, c)
		if err != nil {
			return board.Item{}, &itemActionError{409, "A autoria das instruções precisa ser confirmada."}
		}
		// The approval is tied to the content and to the sensitive control,
		// not to a comparison of clocks.
		if approving {
			prevDigest, prevAt := rec.ReadyDigest, rec.ReadyAt
			rec.ReadyDigest, rec.ReadyAt = approvalDigest(digest, c), utcNow()
			s.tellLocked(ctx, store.Event{
				Task:   key(c.repo, c.issue.Number),
				Kind:   "approved",
				Detail: eventDetail(map[string]string{"content_version": digest}),
			})
			s.keepVersionLocked(ctx, c.repo, c.issue, digest)
			if s.save() != nil {
				rec.ReadyDigest, rec.ReadyAt = prevDigest, prevAt
				return board.Item{}, &itemActionError{503, "A aprovação não foi registrada."}
			}
		}
	}
	var remove []string
	if c.item.Blocked && (to == "ready" || to == "refining") {
		remove = []string{"blocked"}
	}
	if err := s.labels(ctx, c, to, nil, remove); err != nil {
		return board.Item{}, &itemActionError{502, "O GitHub não confirmou o movimento."}
	}
	if to == "backlog" || to == "refining" {
		// An approval only covers what the owner saw in Pronto.
		rec.ReadyDigest, rec.ReadyAt, rec.TelegramReady = "", time.Time{}, ""
	}
	if to == "refining" {
		// Back in Refinamento the three revision rounds start over.
		rec.Revision, rec.RevisionHead, rec.Feedback, rec.OwnerReview = 0, "", "", 0
		rec.RevisionRefunded, rec.ReplanNote = false, ""
		if rec.BlockedReason == reasonPlanInvalid {
			rec.ReplanNote = planInvalidNote
		} else if rec.ReturnSummary != "" {
			rec.ReplanNote = returnReplanNote
		}
		if !isLegacyExempt(rec) {
			ensureReadiness(rec).AutoReady = true
		}
	}
	if s.agentMode() {
		rec.restartAgents(s.cfg.RunTokenReserve)
	}
	if len(remove) > 0 {
		rec.BlockPending, rec.BlockedReason = false, ""
	}
	if s.save() != nil {
		return board.Item{}, &itemActionError{503, "Despachante indisponível."}
	}
	c.item.Stage = to
	c.item.StageSince = utcNow()
	c.item.Blocked = false
	c.item.AllowedMoves = moves(c, rec)
	s.bumpItemEpochLocked(key(c.repo, c.issue.Number))
	item := s.refreshItem(ctx, c.repo, c.issue.Number, c)
	s.signalWake()
	return item, nil
}

func (s *Service) retry(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AcceptHistory bool `json:"accept_history"`
	}
	if !readOptionalJSON(w, r, &req) {
		return
	}
	s.retryItem(w, r, req.AcceptHistory, "", "")
}

func (s *Service) answer(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Answer string `json:"answer"`
		RunID  string `json:"run_id"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Answer) == "" || len(req.Answer) > 4000 || req.RunID == "" {
		fail(w, 400, "Escreva uma resposta curta.")
		return
	}
	answer := cleanOwnerText(req.Answer, 4000)
	if answer == "" {
		fail(w, 400, "Escreva uma resposta.")
		return
	}
	s.retryItem(w, r, false, answer, req.RunID)
}

func (s *Service) retryItem(w http.ResponseWriter, r *http.Request, acceptHistory bool, answer, runID string) {
	s.edit(w, r, func(c card, rec *record) {
		if len(c.undetermined) > 0 {
			// The label history cannot be attributed. The owner vouches for it
			// explicitly; nothing else is decided on it.
			if !acceptHistory || rec.Active != nil || c.issue.State != "open" {
				item, _ := s.entry(c)
				reply(w, 409, map[string]any{"error": "O histórico de labels desta issue não pôde ser determinado. Confirme com accept_history.", "item": item})
				return
			}
			rec.HistoryAck = append(rec.HistoryAck, c.undetermined...)
			s.tellLocked(r.Context(), store.Event{
				Task:   key(c.repo, c.issue.Number),
				Kind:   "retried",
				Detail: eventDetail(map[string]bool{"accept_history": true}),
			})
			if s.save() != nil {
				fail(w, 503, "Despachante indisponível.")
				return
			}
			c.undetermined = nil
			s.bumpItemEpochLocked(key(c.repo, c.issue.Number))
			item := s.refreshItem(r.Context(), c.repo, c.issue.Number, c)
			s.signalWake()
			reply(w, 202, item)
			return
		}
		if rec.Pull != 0 || rec.Head != "" || c.item.Stage == "staging" || c.item.Stage == "done" {
			base, err := s.g.defaultBranch(r.Context(), c.repo)
			if err != nil {
				if c.item.Stage == "staging" || c.item.Stage == "done" {
					fail(w, 502, "Não foi possível verificar o PR no GitHub.")
					return
				}
			} else if p, err := s.findPull(r.Context(), c.repo, branch(c.issue.Number), base, rec); err != nil {
				if c.item.Stage == "staging" || c.item.Stage == "done" {
					fail(w, 502, "Não foi possível verificar o PR no GitHub.")
					return
				}
			} else if p != nil && p.MergedAt != nil && rec.Head == p.Head.SHA && (rec.Pull == 0 || rec.Pull == p.Number) {
				if !(c.item.Blocked || rec.BlockPending) || s.isMergeClearableBlock(c, rec) {
					item, _ := s.entry(c)
					reply(w, 409, map[string]any{"error": "O PR deste item já foi mesclado; não há execução para retomar.", "item": item})
					return
				}
			}
		}
		failed := len(rec.Runs) > 0 && slices.Contains([]string{"failed", "stopped"}, rec.Runs[len(rec.Runs)-1].State)
		if rec.Active != nil || !c.valid || c.issue.State != "open" || (!c.item.Blocked && !failed) {
			item, _ := s.entry(c)
			reply(w, 409, map[string]any{"error": "Esta issue não pode ser retomada.", "item": item})
			return
		}
		if len(unackedTampers(c.tampers, rec.TamperAcks)) > 0 && len(rec.TamperReported) == 0 {
			item, _ := s.entry(c)
			reply(w, 409, map[string]any{"error": "O controle desta issue mudou. Atualize o quadro antes de tentar novamente.", "item": item})
			return
		}
		if c.item.Blocked && rec.BlockedReason == reasonRevisions {
			item, _ := s.entry(c)
			reply(w, 409, map[string]any{"error": "As três voltas de CI ou revisão já foram usadas. Mova a issue para Refinamento para começar de novo.", "item": item})
			return
		}
		if needsApproval(c) && (rec.BlockedReason == reasonSensitive || rec.BlockedReason == reasonApproval) {
			if _, err := s.authorizedReady(r.Context(), c, rec); err != nil {
				item, _ := s.entry(c)
				reply(w, 409, map[string]any{"error": "Mova a issue para Pronto e confirme a aprovação.", "item": item})
				return
			}
		}
		if answer != "" {
			if len(rec.Runs) == 0 {
				item, _ := s.entry(c)
				reply(w, 409, map[string]any{"error": "Esta resposta não corresponde ao impedimento atual.", "item": item})
				return
			}
			last := rec.Runs[len(rec.Runs)-1]
			blockedByLastRun := last.Error != nil && *last.Error != "" && rec.BlockedReason == *last.Error
			if !c.item.Blocked || last.ID != runID || last.BlockedReason == "" || !blockedByLastRun {
				item, _ := s.entry(c)
				reply(w, 409, map[string]any{"error": "Esta resposta não corresponde ao impedimento atual.", "item": item})
				return
			}
			// An answer resumes only the existing scope; it never records approval.
			if _, err := s.authorizedReady(r.Context(), c, rec); err != nil {
				item, _ := s.entry(c)
				reply(w, 409, map[string]any{"error": "Mova a issue para Pronto e confirme a aprovação.", "item": item})
				return
			}
			rec.OwnerAnswer, rec.OwnerAnswerRun, rec.OwnerAnswerVersion = answer, runID, contentVersion(c.issue)
			s.tellLocked(r.Context(), store.Event{
				Task:   key(c.repo, c.issue.Number),
				Kind:   "answered",
				Detail: eventDetail(map[string]string{"run_id": runID}),
			})
			if s.save() != nil {
				fail(w, 503, "A resposta não foi registrada.")
				return
			}
		}
		if c.item.Blocked {
			if err := s.labels(r.Context(), c, "", nil, []string{"blocked"}); err != nil {
				fail(w, 502, "O GitHub não confirmou o desbloqueio.")
				return
			}
		}
		rec.BlockedReason = ""
		rec.BlockPending = false
		if s.agentMode() {
			rec.restartAgents(s.cfg.RunTokenReserve)
		}
		rec.acknowledge(rec.TamperReported)
		rec.TamperReported = nil
		c.item.Blocked = false
		s.tellLocked(r.Context(), store.Event{
			Task: key(c.repo, c.issue.Number),
			Kind: "retried",
		})
		if s.save() != nil {
			fail(w, 503, "Despachante indisponível.")
			return
		}
		s.bumpItemEpochLocked(key(c.repo, c.issue.Number))
		item := s.refreshItem(r.Context(), c.repo, c.issue.Number, c)
		s.signalWake()
		reply(w, 202, item)
	})
}

func (s *Service) stop(w http.ResponseWriter, r *http.Request) {
	repo, n, ok := s.reference(w, r)
	if !ok {
		return
	}
	s.mu.Lock()
	if s.fatal != nil {
		s.mu.Unlock()
		fail(w, 503, "Despachante indisponível.")
		return
	}
	c, err := s.readCard(r.Context(), repo, n)
	if err != nil {
		s.mu.Unlock()
		if err == statusError(404) {
			fail(w, 404, "Issue não encontrada.")
		} else {
			fail(w, 502, "Não foi possível ler a issue no GitHub.")
		}
		return
	}
	rec := s.record(repo, n)
	c.item.AllowedMoves = moves(c, rec)
	// A task in parts is stopped as a whole, also while every part waits.
	parts := rec.planning() && !rec.Plan.Stopped
	if !parts && (rec.Active == nil || rec.Active.Phase == "publish" || rec.Active.Phase == "returned" || rec.Active.Phase == "salvage") {
		item, _ := s.entry(c)
		s.mu.Unlock()
		reply(w, 409, map[string]any{"error": "Não há execução em curso para parar.", "item": item})
		return
	}
	if !parts && rec.Active.Stopped && rec.Active.Pause == "" {
		item, _ := s.entry(c)
		s.mu.Unlock()
		reply(w, 409, map[string]any{"error": "A parada desta execução já foi solicitada.", "item": item})
		return
	}
	runIDs := s.stopTaskLocked(rec)
	if s.fatal != nil || (len(runIDs) == 0 && !parts) {
		s.mu.Unlock()
		fail(w, 503, "Não foi possível registrar a parada.")
		return
	}
	s.bumpItemEpochLocked(key(repo, n))
	item := s.publishItem(c)
	s.mu.Unlock()

	// Call the runner outside s.mu: stopping Hermes can wait up to 150 seconds.
	for _, runID := range runIDs {
		if err := s.requestRunnerStop(r.Context(), runID); err != nil {
			s.mu.Lock()
			fatal := s.fatal
			s.mu.Unlock()
			if fatal != nil {
				fail(w, 503, "Não foi possível registrar a parada.")
				return
			}
		}
	}
	s.signalWake()
	reply(w, 202, item)
}

func (s *Service) agents(w http.ResponseWriter, _ *http.Request) {
	s.viewMu.RLock()
	defer s.viewMu.RUnlock()
	type agent struct {
		Role     string    `json:"role"`
		State    string    `json:"state"`
		Item     any       `json:"item"`
		Provider string    `json:"provider"`
		Model    string    `json:"model"`
		Since    time.Time `json:"since"`
		CLI      string    `json:"cli,omitempty"`
	}
	out := []agent{}
	for _, role := range roles {
		seen := false
		for _, i := range s.view.Items {
			if run := i.Run; run != nil && run.Role == role && slices.Contains([]string{"running", "queued"}, run.State) {
				out = append(out, agent{role, "running", map[string]any{"repo": i.Repo, "number": i.Number}, run.Provider, run.Model, run.StartedAt, run.CLI})
				seen = true
			}
		}
		if !seen {
			state := "idle"
			if s.view.Stale {
				state = "unavailable"
			}
			out = append(out, agent{Role: role, State: state, Since: s.view.GeneratedAt})
		}
	}
	reply(w, 200, map[string]any{"agents": out})
}

func (s *Service) stream(w http.ResponseWriter, r *http.Request) {
	token, exp := s.auth.session(r)
	expiry := time.NewTimer(time.Until(exp))
	defer expiry.Stop()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	keepalive := time.NewTicker(25 * time.Second)
	defer keepalive.Stop()
	send := true
	for {
		if current, _ := s.auth.session(r); current != token {
			return
		}
		s.viewMu.RLock()
		changed, at := s.changed, s.view.GeneratedAt
		s.viewMu.RUnlock()
		_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if send {
			b, _ := json.Marshal(map[string]time.Time{"generated_at": at})
			if _, err := fmt.Fprintf(w, "event: board\ndata: %s\n\n", b); err != nil {
				return
			}
			if controller.Flush() != nil {
				return
			}
			send = false
		}
		select {
		case <-r.Context().Done():
			return
		case <-expiry.C:
			return
		case <-changed:
			send = true
		case <-keepalive.C:
			_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if _, err := io.WriteString(w, ": keepalive\n\n"); err != nil || controller.Flush() != nil {
				return
			}
		}
	}
}
