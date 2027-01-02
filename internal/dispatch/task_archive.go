package dispatch

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
	"github.com/daviholandas/riseon.aitown/internal/store"
)

const archivePageSize = 50

type archiveRequest struct {
	Reason string `json:"reason"`
}

type archivedItemView struct {
	Repo           string     `json:"repo"`
	Number         int        `json:"number"`
	Title          string     `json:"title"`
	URL            string     `json:"url"`
	Type           *string    `json:"type"`
	Stage          string     `json:"stage"`
	Priority       *string    `json:"priority"`
	Sensitive      bool       `json:"sensitive"`
	Outcome        string     `json:"outcome"`
	ArchivedAt     time.Time  `json:"archived_at"`
	ArchivedReason string     `json:"archived_reason,omitempty"`
	ArchivedBy     string     `json:"archived_by,omitempty"`
	Item           board.Item `json:"item"`
}

func toArchivedView(a *itemArchive) archivedItemView {
	return archivedItemView{
		Repo:           a.Item.Repo,
		Number:         a.Item.Number,
		Title:          a.Item.Title,
		URL:            a.Item.URL,
		Type:           a.Item.Type,
		Stage:          a.Item.Stage,
		Priority:       a.Item.Priority,
		Sensitive:      a.Item.Sensitive,
		Outcome:        a.Outcome,
		ArchivedAt:     a.At,
		ArchivedReason: a.Reason,
		ArchivedBy:     a.Actor,
		Item:           a.Item,
	}
}

func (s *Service) archiveItem(w http.ResponseWriter, r *http.Request) {
	var req archiveRequest
	if !readOptionalJSON(w, r, &req) {
		return
	}
	repo, n, ok := s.reference(w, r)
	if !ok {
		return
	}
	ctx := withOrigin(r.Context(), actorOwner, sourceDashboard)
	body, status, errMsg := s.archiveTask(ctx, repo, n, cleanOwnerText(req.Reason, 1000))
	if errMsg != "" {
		if body != nil {
			reply(w, status, body)
		} else {
			fail(w, status, errMsg)
		}
		return
	}
	reply(w, status, body)
}

// archiveTask archives a finished/cancelled task immediately, or cancels an open task
// through the close.go flow with Archive=true. Reused by HTTP and Telegram.
func (s *Service) archiveTask(ctx context.Context, repo string, n int, reason string) (any, int, string) {
	k := key(repo, n)
	s.mu.Lock()
	if s.fatal != nil {
		s.mu.Unlock()
		return nil, http.StatusServiceUnavailable, "Despachante indisponível."
	}
	if rec := s.state.data.Items[k]; rec != nil {
		if rec.Archived != nil {
			view := toArchivedView(rec.Archived)
			s.mu.Unlock()
			return view, http.StatusOK, ""
		}
		if rec.Deleting != nil {
			s.mu.Unlock()
			return nil, http.StatusConflict, "Esta task está sendo excluída."
		}
		if rec.isReturning() {
			s.mu.Unlock()
			return nil, http.StatusConflict, msgReturningTask
		}
	}
	c, err := s.readCard(ctx, repo, n)
	if err != nil {
		s.mu.Unlock()
		if err == statusError(http.StatusNotFound) {
			return nil, http.StatusNotFound, "Issue não encontrada."
		}
		return nil, http.StatusBadGateway, "Não foi possível ler a issue no GitHub."
	}
	rec := s.record(repo, n)
	if c.issue.State == "closed" && rec.Closing == nil {
		outcome := closeOutcomeCancelled
		if rec.Closed != nil && rec.Closed.Outcome == closeOutcomeCompleted {
			outcome = closeOutcomeCompleted
		} else if c.item.Stage == "done" {
			outcome = closeOutcomeCompleted
		}
		o := originOf(ctx)
		s.recordArchivedLocked(ctx, c, rec, outcome, reason, o.actor, o.source)
		if s.save() != nil {
			rec.Archived = nil
			s.mu.Unlock()
			return nil, http.StatusServiceUnavailable, "Não foi possível arquivar a task."
		}
		s.bumpItemEpochLocked(k)
		s.removeFromBoardLocked(k)
		view := toArchivedView(rec.Archived)
		s.mu.Unlock()
		return view, http.StatusOK, ""
	}
	s.mu.Unlock()

	o := originOf(ctx)
	status, payload := s.runClose(ctx, repo, n, closeRequest{Outcome: closeOutcomeCancelled}, true, reason, o.actor, o.source)
	if status != http.StatusOK {
		msg, _ := payload["error"].(string)
		if msg == "" {
			msg = "Não foi possível arquivar a task."
		}
		return payload, status, msg
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.state.data.Items[k]; r != nil && r.Archived != nil {
		return toArchivedView(r.Archived), http.StatusOK, ""
	}
	return payload, http.StatusOK, ""
}

func (s *Service) recordArchivedLocked(ctx context.Context, c card, r *record, outcome, reason, actor, source string) {
	if actor == "" {
		actor = actorOwner
	}
	if source == "" {
		source = sourceDashboard
	}
	item, detail := s.entry(c)
	item.AllowedActions = []string{}
	item.AllowedMoves = []string{}
	item.AllowedReturns = nil
	r.Archived = &itemArchive{
		At:      utcNow(),
		Reason:  reason,
		Actor:   actor,
		Source:  source,
		Outcome: outcome,
		Item:    item,
		Facts:   detail.Facts,
	}
	s.tellLocked(withOrigin(ctx, actor, source), store.Event{
		Task:   key(c.repo, c.issue.Number),
		Kind:   "archived",
		From:   c.item.Stage,
		Reason: reason,
	})
}

func (s *Service) unarchiveItem(w http.ResponseWriter, r *http.Request) {
	repo, n, ok := s.reference(w, r)
	if !ok {
		return
	}
	ctx := withOrigin(r.Context(), actorOwner, sourceDashboard)
	k := key(repo, n)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fatal != nil {
		fail(w, http.StatusServiceUnavailable, "Despachante indisponível.")
		return
	}
	rec := s.state.data.Items[k]
	if rec == nil {
		fail(w, http.StatusNotFound, "Task arquivada não encontrada.")
		return
	}
	c, err := s.readCard(ctx, repo, n)
	if err != nil {
		if err == statusError(http.StatusNotFound) {
			fail(w, http.StatusNotFound, "Issue não encontrada.")
		} else {
			fail(w, http.StatusBadGateway, "Não foi possível ler a issue no GitHub.")
		}
		return
	}
	if rec.Archived == nil {
		// Idempotent: already visible on the board.
		item, _ := s.entry(c)
		reply(w, http.StatusOK, item)
		return
	}
	prev := rec.Archived
	rec.Archived = nil
	s.tellLocked(ctx, store.Event{
		Task: k,
		Kind: "unarchived",
		From: c.item.Stage,
		To:   c.item.Stage,
	})
	if s.save() != nil {
		rec.Archived = prev
		fail(w, http.StatusServiceUnavailable, "Não foi possível restaurar a task.")
		return
	}
	s.bumpItemEpochLocked(k)
	item := s.publishItem(c)
	s.signalWake()
	reply(w, http.StatusOK, item)
}

func parseArchiveCursor(raw string) (time.Time, string, bool) {
	if raw == "" {
		return time.Time{}, "", true
	}
	ts, k, ok := strings.Cut(raw, "|")
	if !ok || k == "" {
		return time.Time{}, "", false
	}
	at, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return time.Time{}, "", false
	}
	return at.UTC(), k, true
}

func (s *Service) listArchive(w http.ResponseWriter, r *http.Request) {
	project := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("project")))
	if project != "" && !validRepo(project) {
		fail(w, http.StatusBadRequest, "Projeto inválido.")
		return
	}
	beforeAt, beforeKey, ok := parseArchiveCursor(r.URL.Query().Get("before"))
	if !ok {
		fail(w, http.StatusBadRequest, "Cursor inválido.")
		return
	}
	type entry struct {
		key  string
		view archivedItemView
	}
	s.mu.Lock()
	var entries []entry
	for k, rec := range s.state.data.Items {
		if rec == nil || rec.Archived == nil {
			continue
		}
		repo, _ := splitKey(k)
		if project != "" && !strings.EqualFold(repo, project) {
			continue
		}
		at := rec.Archived.At.UTC()
		if !beforeAt.IsZero() && (at.After(beforeAt) || (at.Equal(beforeAt) && k >= beforeKey)) {
			continue
		}
		entries = append(entries, entry{key: k, view: toArchivedView(rec.Archived)})
	}
	s.mu.Unlock()
	slices.SortFunc(entries, func(a, b entry) int {
		return cmp.Or(b.view.ArchivedAt.Compare(a.view.ArchivedAt), cmp.Compare(b.key, a.key))
	})
	nextBefore := ""
	if len(entries) > archivePageSize {
		entries = entries[:archivePageSize]
		last := entries[len(entries)-1]
		nextBefore = last.view.ArchivedAt.UTC().Format(time.RFC3339Nano) + "|" + last.key
	}
	items := make([]archivedItemView, len(entries))
	for i, e := range entries {
		items[i] = e.view
	}
	resp := map[string]any{"items": items}
	if nextBefore != "" {
		resp["next_before"] = nextBefore
	}
	reply(w, http.StatusOK, resp)
}
