package dispatch

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
	"github.com/daviholandas/riseon.aitown/internal/store"
)

const (
	coordinatorActionsPerDay  = 200
	coordinatorCreatedPerDay  = 20
	coordinatorRefusalsPerDay = 20 // recorded in the history of one item
	coordinatorResultsKept    = 7 * 24 * time.Hour
)

var coordinatorID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
var coordinatorHexSecret = regexp.MustCompile(`\b[a-f0-9]{64}\b`)

type coordinatorState struct {
	Day              string
	Actions, Created int
	Results          map[string]coordinatorResult // by the hash of the request id
}

// coordinatorResult is the answer a request got, kept so the same id is applied once.
type coordinatorResult struct {
	At time.Time
	coordinatorReply
}
type coordinatorReply struct {
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
	Repo   string `json:"repo,omitempty"`
	Number int    `json:"number,omitempty"`
}
type coordinatorRequest struct {
	ID        string           `json:"id"`
	Action    string           `json:"action"`
	Repo      string           `json:"repo,omitempty"`
	Number    int              `json:"number,omitempty"`
	Title     string           `json:"title,omitempty"`
	Body      string           `json:"body,omitempty"`
	Type      string           `json:"type,omitempty"`
	Priority  string           `json:"priority,omitempty"`
	Sensitive bool             `json:"sensitive,omitempty"`
	Part      string           `json:"part,omitempty"`
	Text      string           `json:"text,omitempty"`
	Agent     *board.Agent     `json:"agent,omitempty"`
	Parts     []board.PartSpec `json:"parts,omitempty"`
}
type coordinatorAPI struct {
	service *Service
	key     [32]byte
	busy    chan struct{}
	window  time.Time
	count   int
	apply   func(context.Context, card, *record, string, string, string, []board.LeadAction) ([]board.LeadAction, error)
}

// CoordinatorHandler is served only on its dedicated Unix socket.
func (s *Service) CoordinatorHandler(secret string) (http.Handler, error) {
	if !telegramKeyPattern.MatchString(secret) {
		return nil, fmt.Errorf("coordinator requires a 32-byte hex key")
	}
	return &coordinatorAPI{service: s, key: sha256.Sum256([]byte("Bearer " + secret)), busy: make(chan struct{}, 1), apply: s.applyLeadActions}, nil
}

func (a *coordinatorAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	p := r.URL.EscapedPath()
	isItem := strings.HasPrefix(p, "/v1/items/")
	if r.URL.RawQuery != "" || r.URL.ForceQuery || !((r.Method == "GET" && (p == "/v1/board" || p == "/v1/capacity" || isItem)) || (r.Method == "POST" && p == "/v1/actions")) {
		w.WriteHeader(404)
		return
	}
	h := sha256.Sum256([]byte(r.Header.Get("Authorization")))
	if len(r.Header.Values("Authorization")) != 1 || subtle.ConstantTimeCompare(h[:], a.key[:]) != 1 {
		w.WriteHeader(403)
		return
	}
	select {
	case a.busy <- struct{}{}:
		defer func() { <-a.busy }()
	default:
		w.WriteHeader(429)
		return
	}
	now := utcNow()
	if now.Sub(a.window) >= time.Minute {
		a.window = now
		a.count = 0
	}
	a.count++
	if a.count > 30 {
		w.WriteHeader(429)
		return
	}
	switch {
	case p == "/v1/board":
		a.board(w)
	case p == "/v1/capacity":
		a.capacity(w, r)
	case isItem:
		a.item(w, r)
	default:
		kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || kind != "application/json" || r.Header.Get("Content-Encoding") != "" {
			w.WriteHeader(415)
			return
		}
		var req coordinatorRequest
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
		d.DisallowUnknownFields()
		if d.Decode(&req) != nil || d.Decode(new(any)) != io.EOF || !coordinatorID.MatchString(req.ID) {
			w.WriteHeader(400)
			return
		}
		reply(w, 200, a.action(withOrigin(r.Context(), actorLead, sourceTelegram), req, now))
	}
}

type coordinatorBoardItem struct {
	Number  int    `json:"number"`
	Project string `json:"project"`
	Title   string `json:"title"`
	Stage   string `json:"stage"`
	State   string `json:"state"`
	Problem string `json:"problem,omitempty"`
}

func (a *coordinatorAPI) board(w http.ResponseWriter) {
	s := a.service
	projects := s.projectSnapshot()
	allowed := map[string]bool{}
	for _, p := range projects {
		allowed[strings.ToLower(p.Repo)] = true
	}
	s.viewMu.RLock()
	defer s.viewMu.RUnlock()
	items := make([]coordinatorBoardItem, 0, len(s.view.Items))
	for _, i := range s.view.Items {
		if i.Removed || !allowed[strings.ToLower(i.Repo)] {
			continue
		}
		state := ""
		if i.WorkStatus != nil {
			state = i.WorkStatus.State
		}
		problem := ""
		if i.Problem != nil {
			problem = sanitizeTraceText(i.Problem.Reason, 1000)
		}
		items = append(items, coordinatorBoardItem{i.Number, i.Repo, sanitizeTraceText(i.Title, 1024), i.Stage, state, problem})
	}
	reply(w, 200, coordinatorRedact(map[string]any{"items": items}))
}
func (a *coordinatorAPI) capacity(w http.ResponseWriter, req *http.Request) {
	s := a.service
	ctx, cancel := context.WithTimeout(req.Context(), 2*time.Second)
	defer cancel()
	_, runnerErr := s.runner.call(ctx, http.MethodGet, "", nil)
	hermesReady := runnerErr == nil || errors.Is(runnerErr, errRunnerMissing)
	s.mu.Lock()
	defer s.mu.Unlock()
	type capacity struct {
		CLI   string `json:"cli"`
		Ready bool   `json:"ready"`
		Why   string `json:"why,omitempty"`
		Runs  int    `json:"runs"`
	}
	out := make([]capacity, 0, len(runtimeCLIs)+1)
	for _, cli := range runtimeCLIs {
		c, _ := s.cliState.status(cli)
		why := s.notEligible(cli)
		runs := 0
		if why == "" {
			runs = max(0, c.MaxRuns-c.Running)
		}
		out = append(out, capacity{cli, why == "", why, runs})
	}
	busy := s.hermesBusyLocked()
	why := ""
	if !hermesReady {
		why = "runner indisponível"
	} else if busy {
		why = "execução em andamento"
	}
	runs := 0
	if hermesReady && !busy {
		runs = 1
	}
	out = append(out, capacity{cliHermes, hermesReady, why, runs})
	reply(w, 200, coordinatorRedact(map[string]any{"clis": out}))
}

func (a *coordinatorAPI) item(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.EscapedPath(), "/v1/items/"), "/")
	if len(parts) != 3 {
		w.WriteHeader(404)
		return
	}
	repo := strings.ToLower(parts[0] + "/" + parts[1])
	n, err := strconv.Atoi(parts[2])
	s := a.service
	if err != nil || n < 1 || !validRepo(repo) || !s.hasProject(repo) {
		w.WriteHeader(404)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fatal != nil {
		w.WriteHeader(503)
		return
	}
	c, err := s.readCard(r.Context(), repo, n)
	if err != nil {
		w.WriteHeader(404)
		return
	}
	rec := s.record(repo, n)
	_, d := s.entry(c)
	// The coordinator sees issue text and recorded problems, never traces or run logs.
	problems := []board.RunProblem{}
	for _, run := range d.Runs {
		for _, p := range run.Problems {
			problems = append(problems, board.RunProblem{Field: sanitizeTraceText(p.Field, 200), Problem: sanitizeTraceText(p.Problem, 1000)})
		}
	}
	if len(problems) > 20 {
		problems = problems[len(problems)-20:]
	}
	item := d.Item
	item.Run = nil
	item.Title = sanitizeTraceText(item.Title, 1024)
	if item.Problem != nil {
		copyProblem := *item.Problem
		copyProblem.Reason = sanitizeTraceText(copyProblem.Reason, 1000)
		item.Problem = &copyProblem
	}
	result := map[string]any{"item": item, "body": sanitizeTraceText(d.Body, 48<<10), "plan": d.Plan, "messages": rec.Messages, "problems": problems}
	reply(w, 200, coordinatorRedact(result))
}

func coordinatorRedact(v any) any {
	// Round-trip through JSON to redact every string in nested plan and message data.
	raw, _ := json.Marshal(v)
	var data any
	_ = json.Unmarshal(raw, &data)
	var clean func(any) any
	clean = func(v any) any {
		switch x := v.(type) {
		case string:
			return coordinatorHexSecret.ReplaceAllString(redactTraceSecrets(x), "[REDACTED]")
		case []any:
			for i := range x {
				x[i] = clean(x[i])
			}
		case map[string]any:
			for k, v := range x {
				x[k] = clean(v)
			}
		}
		return v
	}
	return clean(data)
}

func coordinatorEvent(r *record, now time.Time, kind, text string, refusal bool) {
	if refusal {
		kind = "refused"
	}
	text = coordinatorHexSecret.ReplaceAllString(text, "[REDACTED]")
	r.CoordinatorEvents = append(r.CoordinatorEvents, board.Event{At: now, Kind: "coordinator_" + kind, Text: sanitizeTraceText(text, 4000)})
	if len(r.CoordinatorEvents) > 200 {
		r.CoordinatorEvents = slices.Clone(r.CoordinatorEvents[len(r.CoordinatorEvents)-200:])
	}
}

func coordinatorRequestEvent(req coordinatorRequest) string {
	req.ID = ""
	raw, _ := json.Marshal(req)
	return "Hermes: pediu " + string(raw)
}

func coordinatorRefused(reason string) coordinatorReply {
	return coordinatorReply{Status: "refused", Reason: reason}
}

func (a *coordinatorAPI) action(ctx context.Context, req coordinatorRequest, now time.Time) coordinatorReply {
	s := a.service
	req.Repo = strings.ToLower(req.Repo)
	idHash := fmt.Sprintf("%x", sha256.Sum256([]byte(req.ID)))
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fatal != nil {
		return coordinatorRefused("Despachante indisponível.")
	}
	st := s.state.data.Coordinator
	if st == nil {
		st = &coordinatorState{}
		s.state.data.Coordinator = st
	}
	if st.Results == nil {
		st.Results = map[string]coordinatorResult{}
	}
	if old, ok := st.Results[idHash]; ok {
		return old.coordinatorReply
	}
	if day := now.Format(time.DateOnly); st.Day != day {
		st.Day, st.Actions, st.Created = day, 0, 0
		maps.DeleteFunc(st.Results, func(_ string, r coordinatorResult) bool { return now.Sub(r.At) > coordinatorResultsKept })
	}
	// Nothing is stored above the limit, so a loop costs nothing.
	if st.Actions >= coordinatorActionsPerDay {
		return coordinatorRefused("Limite diário de ações atingido.")
	}
	st.Actions++
	// Recorded before the work: after a crash in the middle, the same id is not applied again.
	st.Results[idHash] = coordinatorResult{now, coordinatorRefused("A solicitação não foi concluída. Confira o quadro antes de tentar novamente.")}
	if s.save() != nil {
		return coordinatorRefused("Não foi possível registrar a solicitação.")
	}
	var out coordinatorReply
	var c *card
	if req.Action == "create_item" {
		out, c = a.create(ctx, st, req, now)
	} else {
		out, c = a.change(ctx, req, idHash, now)
	}
	st.Results[idHash] = coordinatorResult{now, out}
	if s.save() != nil {
		return coordinatorRefused("Não foi possível registrar o resultado.")
	}
	if c != nil {
		s.bumpItemEpochLocked(key(c.repo, c.issue.Number))
		s.publishItem(*c)
	}
	return out
}

// create is called with the lock held and frees it for the requests to GitHub.
func (a *coordinatorAPI) create(ctx context.Context, st *coordinatorState, req coordinatorRequest, now time.Time) (coordinatorReply, *card) {
	s := a.service
	item := createItemRequest{Repo: req.Repo, Title: req.Title, Body: req.Body, Type: req.Type, Priority: req.Priority, Sensitive: req.Sensitive}
	s.mu.Unlock()
	failure := s.validateCreateItem(item)
	s.mu.Lock()
	if failure != nil {
		return coordinatorRefused(failure.message), nil
	}
	if st.Created >= coordinatorCreatedPerDay {
		return coordinatorRefused("Limite diário de criações atingido."), nil
	}
	// Counted before the request, because GitHub may create the item and not answer.
	st.Created++
	if s.save() != nil {
		return coordinatorRefused("Não foi possível registrar a solicitação."), nil
	}
	s.mu.Unlock()
	created, failure := s.createItem(ctx, item)
	s.mu.Lock()
	if failure != nil {
		return coordinatorRefused(failure.message), nil
	}
	rec := s.record(created.Repo, created.Number)
	coordinatorEvent(rec, now, "request", coordinatorRequestEvent(req), false)
	coordinatorEvent(rec, now, "answer", "Hermes: item criado em Backlog.", false)
	out := coordinatorReply{Status: "applied", Repo: created.Repo, Number: created.Number}
	c, err := s.readCard(ctx, created.Repo, created.Number)
	if err != nil {
		return out, nil
	}
	return out, &c
}

// change applies one action to an item that exists. The lock is held.
func (a *coordinatorAPI) change(ctx context.Context, req coordinatorRequest, id string, now time.Time) (coordinatorReply, *card) {
	s := a.service
	if !validRepo(req.Repo) || req.Number < 1 || s.projects[req.Repo].Repo == "" {
		return coordinatorRefused("Item indisponível."), nil
	}
	c, err := s.readCard(ctx, req.Repo, req.Number)
	if err != nil {
		return coordinatorRefused("Item indisponível."), nil
	}
	rec := s.record(req.Repo, req.Number)
	item, _ := s.entry(c)
	refusal := ""
	switch {
	case slices.Contains([]string{"message", "stop", "ask_owner"}, req.Action):
		refusal = a.lead(ctx, c, rec, req, id)
	case item.Sensitive || item.Closed != nil || item.Closing != nil || (item.Type != nil && *item.Type == "security"):
		refusal = "Este item precisa da decisão do dono."
	case req.Action == "retry":
		refusal = a.retry(ctx, &c, rec, item)
	case item.Blocked || rec.BlockPending || item.NeedsOwner || (item.WorkStatus != nil && item.WorkStatus.WaitKind == "owner") ||
		(item.Problem != nil && item.Problem.Type == ProblemDecision):
		refusal = "Este item precisa da decisão do dono."
	case req.Action == "refine":
		refusal = a.refine(ctx, &c, rec, now)
	case slices.Contains([]string{"accept", "return", "split", "add", "assign", "cancel", "replan"}, req.Action):
		refusal = a.lead(ctx, c, rec, req, id)
	default:
		refusal = "Ação não permitida."
	}
	if refusal == "" {
		coordinatorEvent(rec, now, "request", coordinatorRequestEvent(req), false)
		coordinatorEvent(rec, now, "answer", "Hermes: ação aplicada.", false)
		return coordinatorReply{Status: "applied", Repo: req.Repo, Number: req.Number}, &c
	}
	// A loop of refusals gets a limited number of events for each item and day.
	if day := now.Format(time.DateOnly); rec.CoordinatorRefusalDay != day {
		rec.CoordinatorRefusalDay, rec.CoordinatorRefusals = day, 0
	}
	if rec.CoordinatorRefusals < coordinatorRefusalsPerDay {
		rec.CoordinatorRefusals++
		coordinatorEvent(rec, now, "request", coordinatorRequestEvent(req), false)
		coordinatorEvent(rec, now, "answer", "Hermes: ação recusada. "+refusal, true)
	}
	return coordinatorRefused(refusal), &c
}

func (a *coordinatorAPI) refine(ctx context.Context, c *card, rec *record, now time.Time) string {
	if c.item.Stage != "backlog" || !c.accepted || !slices.Contains(moves(*c, rec), "refining") {
		return "O item não pode ir para Refinamento."
	}
	if a.service.labels(ctx, *c, "refining", nil, nil) != nil {
		return "O GitHub não confirmou o movimento."
	}
	// An approval no longer applies, but only the owner can reset budgets and counters.
	rec.ReadyDigest, rec.ReadyAt, rec.TelegramReady = "", time.Time{}, ""
	c.item.Stage, c.item.StageSince = "refining", now
	c.item.AllowedMoves = moves(*c, rec)
	a.service.signalWake()
	return ""
}

// retry releases an item that the factory stopped for a failure of the server or of a provider. It keeps the
// token budget and the counters of the task, which only the owner resets.
func (a *coordinatorAPI) retry(ctx context.Context, c *card, rec *record, item board.Item) string {
	s := a.service
	const refusal = "Este item não pode ser retomado sem o dono."
	failure := item.Problem != nil && (item.Problem.Type == ProblemInfrastructure || item.Problem.Type == ProblemProvider)
	if !failure || !c.item.Blocked || rec.BlockedReason == "" || rec.BlockPending || rec.Active != nil || !c.valid || !c.accepted ||
		c.issue.State != "open" || len(c.undetermined) > 0 || len(unackedTampers(c.tampers, rec.TamperAcks)) > 0 ||
		c.item.Stage == "staging" || c.item.Stage == "done" {
		return refusal
	}
	if s.labels(ctx, *c, "", nil, []string{"blocked"}) != nil {
		return "O GitHub não confirmou o desbloqueio."
	}
	rec.BlockedReason = ""
	c.item.Blocked = false
	s.tellLocked(ctx, store.Event{Task: key(c.repo, c.issue.Number), Kind: "retried"})
	s.signalWake()
	return ""
}

// lead gives an action of a Lead turn to its rules (applyLeadActions).
func (a *coordinatorAPI) lead(ctx context.Context, c card, rec *record, req coordinatorRequest, id string) string {
	action := board.LeadAction{Action: req.Action, Part: req.Part, Text: req.Text, Agent: req.Agent, Parts: req.Parts}
	applied, err := a.apply(ctx, c, rec, "coordinator", id, "", []board.LeadAction{action})
	if err != nil || len(applied) != 1 {
		return "Não foi possível aplicar a ação."
	}
	return coordinatorHexSecret.ReplaceAllString(sanitizeTraceText(applied[0].Refused, 1000), "[REDACTED]")
}
