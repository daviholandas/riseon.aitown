package dispatch

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

const coordinatorRefusalsPerDay = 20

var coordinatorID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
var coordinatorHexSecret = regexp.MustCompile(`\b[a-f0-9]{64}\b`)

type coordinatorState struct {
	Day              string
	Actions, Created int
	Results          map[string]coordinatorReply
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
		a.item(w, r, now)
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
		reply(w, 200, a.action(r.Context(), req, now))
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
	busy := false
	for _, r := range s.state.data.Items {
		if r.Active != nil && (r.Active.Work == nil || (r.Active.Work.Agent != nil && r.Active.Work.Agent.CLI == cliHermes)) {
			busy = true
			break
		}
	}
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

func (a *coordinatorAPI) item(w http.ResponseWriter, r *http.Request, now time.Time) {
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
	coordinatorEvent(rec, now, "request", "Hermes: leitura do item.", false)
	coordinatorEvent(rec, now, "answer", "Hermes: item enviado.", false)
	if s.save() != nil {
		w.WriteHeader(503)
		return
	}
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
	s.bumpItemEpochLocked(key(repo, n))
	s.publishItem(c)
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
		day := now.UTC().Format(time.DateOnly)
		if r.CoordinatorRefusalDay != day {
			r.CoordinatorRefusalDay, r.CoordinatorRefusals = day, 0
		}
		if r.CoordinatorRefusals >= coordinatorRefusalsPerDay {
			return
		}
		r.CoordinatorRefusals++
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

func (a *coordinatorAPI) action(ctx context.Context, req coordinatorRequest, now time.Time) coordinatorReply {
	s := a.service
	req.Repo = strings.ToLower(req.Repo)
	idHash := fmt.Sprintf("%x", sha256.Sum256([]byte(req.ID)))
	var createFailure *itemActionError
	if req.Action == "create_item" {
		createFailure = s.validateCreateItem(createItemRequest{Repo: req.Repo, Title: req.Title, Body: req.Body, Type: req.Type, Priority: req.Priority, Sensitive: req.Sensitive})
	}
	refused := func(reason string) coordinatorReply { return coordinatorReply{Status: "refused", Reason: reason} }
	s.mu.Lock()
	if s.fatal != nil {
		s.mu.Unlock()
		return refused("Despachante indisponível.")
	}
	st := s.state.data.Coordinator
	if st == nil {
		st = &coordinatorState{Results: map[string]coordinatorReply{}}
		s.state.data.Coordinator = st
	}
	if st.Results == nil {
		st.Results = map[string]coordinatorReply{}
	}
	if old, ok := st.Results[idHash]; ok {
		s.mu.Unlock()
		return old
	}
	if st.Day != now.UTC().Format(time.DateOnly) {
		st.Day = now.UTC().Format(time.DateOnly)
		st.Actions = 0
		st.Created = 0
	}
	out := refused("A solicitação não foi concluída. Confira o quadro antes de tentar novamente.")
	st.Results[idHash] = out
	if st.Actions >= 200 {
		out = refused("Limite diário de ações atingido.")
		st.Results[idHash] = out
		if validRepo(req.Repo) && req.Number > 0 && s.projects[req.Repo].Repo != "" {
			if c, err := s.readCard(ctx, req.Repo, req.Number); err == nil {
				rec := s.record(req.Repo, req.Number)
				if rec.CoordinatorRefusalDay != now.UTC().Format(time.DateOnly) || rec.CoordinatorRefusals < coordinatorRefusalsPerDay {
					coordinatorEvent(rec, now, "request", coordinatorRequestEvent(req), false)
					coordinatorEvent(rec, now, "answer", "Hermes: recusado. "+out.Reason, true)
				}
				s.bumpItemEpochLocked(key(req.Repo, req.Number))
				s.publishItem(c)
			}
		}
		_ = s.save()
		s.mu.Unlock()
		return out
	}
	st.Actions++
	if s.save() != nil {
		s.mu.Unlock()
		return refused("Não foi possível registrar a solicitação.")
	}
	if req.Action == "create_item" {
		if createFailure != nil {
			out = refused(createFailure.message)
			st.Results[idHash] = out
			_ = s.save()
			s.mu.Unlock()
			return out
		}
		if st.Created >= 20 {
			out = refused("Limite diário de criações atingido.")
			st.Results[idHash] = out
			_ = s.save()
			s.mu.Unlock()
			return out
		}
		st.Created++
		// Reserve before the external request, including an uncertain GitHub response.
		if s.save() != nil {
			s.mu.Unlock()
			return refused("Não foi possível registrar a solicitação.")
		}
		s.mu.Unlock()
		item, err := s.createItem(ctx, createItemRequest{Repo: req.Repo, Title: req.Title, Body: req.Body, Type: req.Type, Priority: req.Priority, Sensitive: req.Sensitive})
		s.mu.Lock()
		defer s.mu.Unlock()
		if err != nil {
			out = refused(err.message)
		} else {
			out = coordinatorReply{Status: "applied", Repo: item.Repo, Number: item.Number}
			rec := s.record(item.Repo, item.Number)
			coordinatorEvent(rec, now, "request", coordinatorRequestEvent(req), false)
			coordinatorEvent(rec, now, "answer", "Hermes: item criado em Backlog.", false)
		}
		st.Results[idHash] = out
		if s.save() != nil {
			return refused("Não foi possível registrar o resultado.")
		}
		if out.Status == "applied" {
			if c, err := s.readCard(ctx, item.Repo, item.Number); err == nil {
				s.bumpItemEpochLocked(key(item.Repo, item.Number))
				s.publishItem(c)
			}
		}
		return out
	}
	if !validRepo(req.Repo) || req.Number < 1 || s.projects[req.Repo].Repo == "" {
		out = refused("Item indisponível.")
		st.Results[idHash] = out
		_ = s.save()
		s.mu.Unlock()
		return out
	}
	c, err := s.readCard(ctx, req.Repo, req.Number)
	if err != nil {
		out = refused("Item indisponível.")
		st.Results[idHash] = out
		_ = s.save()
		s.mu.Unlock()
		return out
	}
	rec := s.record(req.Repo, req.Number)
	item, _ := s.entry(c)
	restricted := item.Sensitive || item.Blocked || item.Closed != nil || item.Closing != nil || rec.BlockPending || item.NeedsOwner ||
		(item.WorkStatus != nil && item.WorkStatus.WaitKind == "owner") || (item.Problem != nil && item.Problem.Type == ProblemDecision) ||
		(item.Type != nil && *item.Type == "security")
	permitted := slices.Contains([]string{"message", "stop", "ask_owner"}, req.Action)
	if restricted && !permitted {
		out = refused("Este item precisa da decisão do dono.")
	} else {
		switch req.Action {
		case "refine":
			if c.item.Stage != "backlog" || !c.accepted || !slices.Contains(moves(c, rec), "refining") {
				out = refused("O item não pode ir para Refinamento.")
			} else if err := s.labels(ctx, c, "refining", nil, nil); err != nil {
				out = refused("O GitHub não confirmou o movimento.")
			} else {
				// An approval no longer applies, but only the owner can reset task budgets or counters.
				rec.ReadyDigest, rec.ReadyAt, rec.TelegramReady = "", time.Time{}, ""
				out = coordinatorReply{Status: "applied", Repo: req.Repo, Number: req.Number}
				c.item.Stage = "refining"
				c.item.StageSince = now
				c.item.AllowedMoves = moves(c, rec)
				s.signalWake()
			}
		case "retry":
			failed := len(rec.Runs) > 0 && rec.Runs[len(rec.Runs)-1].State == "failed"
			if !failed || rec.Active != nil || !c.valid || !c.accepted || c.issue.State != "open" || len(c.undetermined) > 0 || len(unackedTampers(c.tampers, rec.TamperAcks)) > 0 || (item.Problem != nil && item.Problem.Type == ProblemDecision) || rec.Runs[len(rec.Runs)-1].BlockedReason != "" {
				out = refused("Este item não pode ser retomado sem o dono.")
			} else {
				out = coordinatorReply{Status: "applied", Repo: req.Repo, Number: req.Number}
				s.signalWake()
			}
		case "accept", "return", "split", "add", "assign", "message", "stop", "cancel", "ask_owner", "replan":
			action := board.LeadAction{Action: req.Action, Part: req.Part, Text: req.Text, Agent: req.Agent, Parts: req.Parts}
			applied, applyErr := a.apply(ctx, c, rec, "coordinator", idHash, "", []board.LeadAction{action})
			if applyErr != nil || len(applied) != 1 {
				out = refused("Não foi possível aplicar a ação.")
			} else if applied[0].Refused != "" {
				out = refused(coordinatorHexSecret.ReplaceAllString(sanitizeTraceText(applied[0].Refused, 1000), "[REDACTED]"))
			} else {
				out = coordinatorReply{Status: "applied", Repo: req.Repo, Number: req.Number}
			}
		default:
			out = refused("Ação não permitida.")
		}
	}
	// A refusal loop gets a bounded number of paired events per item and day.
	recordRequest := true
	if out.Status == "refused" {
		recordRequest = rec.CoordinatorRefusalDay != now.UTC().Format(time.DateOnly) || rec.CoordinatorRefusals < coordinatorRefusalsPerDay
	}
	if recordRequest {
		coordinatorEvent(rec, now, "request", coordinatorRequestEvent(req), false)
		if out.Status == "refused" {
			coordinatorEvent(rec, now, "answer", "Hermes: ação recusada. "+out.Reason, true)
		} else {
			coordinatorEvent(rec, now, "answer", "Hermes: ação aplicada.", false)
		}
	}
	st.Results[idHash] = out
	if s.save() != nil {
		s.mu.Unlock()
		return refused("Não foi possível registrar o resultado.")
	}
	s.bumpItemEpochLocked(key(req.Repo, req.Number))
	s.publishItem(c)
	s.mu.Unlock()
	return out
}
