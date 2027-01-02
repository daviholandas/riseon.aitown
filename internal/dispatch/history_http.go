package dispatch

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
	"github.com/daviholandas/riseon.aitown/internal/store"
)

const (
	actorLead = "lead"

	historyPageSize  = 50
	versionsPageSize = 20
)

type stageMove struct {
	key   string
	actor string
	at    time.Time
	from  string
	to    string
}

func eventFromContext(ctx context.Context, e store.Event) store.Event {
	o := originOf(ctx)
	if e.Actor == "" {
		e.Actor = o.actor
	}
	if e.Source == "" {
		e.Source = o.source
	}
	if e.At.IsZero() {
		e.At = utcNow()
	}
	e.Reason = sanitizeTraceText(e.Reason, 4000)
	return e
}

func eventDetail(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return raw
}

func runEventDetail(run board.Run) json.RawMessage {
	return eventDetail(struct {
		RunID string `json:"run_id"`
		Role  string `json:"role"`
		CLI   string `json:"cli,omitempty"`
		Model string `json:"model,omitempty"`
		State string `json:"state"`
	}{
		RunID: run.ID,
		Role:  run.Role,
		CLI:   run.CLI,
		Model: run.Model,
		State: run.State,
	})
}

func (s *Service) keepVersionLocked(ctx context.Context, repo string, i issue, digest string) {
	o := originOf(ctx)
	if digest == "" {
		digest = contentVersion(i)
	}
	s.state.versions = append(s.state.versions, store.Version{
		Task:   key(repo, i.Number),
		At:     utcNow(),
		Actor:  o.actor,
		Source: o.source,
		Digest: digest,
		Title:  i.Title,
		Body:   i.Body,
	})
}

// syncGitHubStagesLocked records trusted stage moves from GitHub that the factory did not make itself, once per
// timeline event key across restarts. Callers hold s.mu.
func (s *Service) syncGitHubStagesLocked(c card, r *record) error {
	if r == nil || len(c.stageMoves) == 0 {
		return nil
	}
	k := key(c.repo, c.issue.Number)
	prevSeen := r.SeenStageEvents
	added := false
	for _, m := range c.stageMoves {
		if slices.Contains(r.SeenStageEvents, m.key) {
			continue
		}
		if !added {
			prevSeen = slices.Clone(r.SeenStageEvents)
			added = true
		}
		r.SeenStageEvents = append(r.SeenStageEvents, m.key)
		s.tellLocked(context.Background(), store.Event{
			At:     m.at,
			Task:   k,
			Actor:  "github:" + m.actor,
			Source: sourceGitHub,
			Kind:   "moved",
			From:   m.from,
			To:     m.to,
		})
	}
	if !added {
		return nil
	}
	if err := s.save(); err != nil {
		r.SeenStageEvents = prevSeen
		return err
	}
	return nil
}

func (s *Service) settingsHistory(w http.ResponseWriter, r *http.Request) {
	s.serveHistory(w, r, "")
}

func (s *Service) itemHistory(w http.ResponseWriter, r *http.Request) {
	repo, n, ok := s.reference(w, r)
	if !ok {
		return
	}
	s.serveHistory(w, r, key(repo, n))
}

func (s *Service) serveHistory(w http.ResponseWriter, r *http.Request, task string) {
	var before int64
	if raw := r.URL.Query().Get("before"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			fail(w, http.StatusBadRequest, "Parâmetro before inválido.")
			return
		}
		before = v
	}
	events, err := s.state.db.History(r.Context(), task, before, historyPageSize+1)
	if err != nil {
		fail(w, http.StatusInternalServerError, "Não foi possível ler o histórico.")
		return
	}
	var next int64
	if len(events) > historyPageSize {
		events = events[:historyPageSize]
		next = events[len(events)-1].ID
	}
	reply(w, http.StatusOK, map[string]any{"events": events, "next": next})
}

func (s *Service) itemVersions(w http.ResponseWriter, r *http.Request) {
	repo, n, ok := s.reference(w, r)
	if !ok {
		return
	}
	versions, err := s.state.db.Versions(r.Context(), key(repo, n), versionsPageSize)
	if err != nil {
		fail(w, http.StatusInternalServerError, "Não foi possível ler as versões.")
		return
	}
	reply(w, http.StatusOK, map[string]any{"versions": versions})
}
