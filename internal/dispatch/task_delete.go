package dispatch

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/daviholandas/riseon.aitown/internal/store"
)

type deleteItemRequest struct {
	ContentVersion string `json:"content_version"`
	Confirm        string `json:"confirm"`
}

func (s *Service) deleteItem(w http.ResponseWriter, r *http.Request) {
	var req deleteItemRequest
	if !readJSON(w, r, &req) {
		return
	}
	repo, n, ok := s.reference(w, r)
	if !ok {
		return
	}
	if req.Confirm != strconv.Itoa(n) {
		fail(w, http.StatusBadRequest, "Digite o número da task para confirmar a exclusão.")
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
	if _, deleted := s.state.data.Deleted[k]; deleted && s.state.data.Items[k] == nil {
		reply(w, http.StatusOK, map[string]any{"deleted": true, "repo": repo, "number": n})
		return
	}
	rec := s.state.data.Items[k]
	if rec != nil && rec.Archived != nil {
		fail(w, http.StatusConflict, "Restaure a task antes de excluí-la.")
		return
	}
	if rec != nil && rec.Closing != nil {
		fail(w, http.StatusConflict, "Esta task está sendo encerrada.")
		return
	}
	if rec.busy() || rec.hasEverExecuted() {
		var item any
		s.viewMu.RLock()
		if d, ok := s.details[k]; ok {
			item = d.Item
		}
		s.viewMu.RUnlock()
		if item != nil {
			reply(w, http.StatusConflict, map[string]any{"error": msgDeleteRan, "item": item})
		} else {
			fail(w, http.StatusConflict, msgDeleteRan)
		}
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
	rec = s.record(repo, n)
	if rec.Deleting == nil && (req.ContentVersion == "" || req.ContentVersion != contentVersion(c.issue)) {
		s.bumpItemEpochLocked(k)
		item := s.publishItem(c)
		reply(w, http.StatusConflict, map[string]any{"error": "O texto da task mudou no GitHub. Leia a versão atual antes de excluir.", "item": item})
		return
	}
	if rec.Deleting == nil {
		o := originOf(ctx)
		now := utcNow()
		digest := contentVersion(c.issue)
		rec.Deleting = &pendingDelete{
			At:     now,
			Title:  c.issue.Title,
			Body:   c.issue.Body,
			Digest: digest,
			Stage:  c.item.Stage,
			Actor:  o.actor,
			Source: o.source,
		}
		s.state.versions = append(s.state.versions, store.Version{
			Task: k, At: now, Actor: o.actor, Source: o.source,
			Digest: digest, Title: c.issue.Title, Body: c.issue.Body,
		})
		if s.save() != nil {
			rec.Deleting = nil
			s.state.versions = nil
			fail(w, http.StatusServiceUnavailable, "Despachante indisponível.")
			return
		}
	}
	if err := s.finishDeleteLocked(ctx, c, rec); err != nil {
		fail(w, http.StatusBadGateway, "Não foi possível excluir a task no GitHub. A tentativa continuará automaticamente.")
		return
	}
	reply(w, http.StatusOK, map[string]any{"deleted": true, "repo": repo, "number": n})
}

func (s *Service) processDeletingLocked(ctx context.Context, c *card, r *record) error {
	if r == nil || r.Deleting == nil {
		return nil
	}
	return s.finishDeleteLocked(ctx, *c, r)
}

func (s *Service) finishDeleteLocked(ctx context.Context, c card, r *record) error {
	del := r.Deleting
	if del == nil {
		return nil
	}
	if c.issue.State != "closed" || c.issue.StateReason != "not_planned" {
		if err := s.g.call(ctx, c.repo, "PATCH", issuePath(c.issue.Number), map[string]string{
			"state":        "closed",
			"state_reason": "not_planned",
		}, nil); err != nil {
			return err
		}
	}
	crashPoint("delete-closed")
	k := key(c.repo, c.issue.Number)
	if s.state.data.Deleted == nil {
		s.state.data.Deleted = map[string]deletedTask{}
	}
	s.state.data.Deleted[k] = deletedTask{At: utcNow(), Version: del.Digest}
	s.state.versions = append(s.state.versions, store.Version{
		Task: k, At: utcNow(), Actor: del.Actor, Source: del.Source,
		Digest: del.Digest, Title: del.Title, Body: del.Body,
	})
	detail, _ := json.Marshal(map[string]any{"version": del.Digest, "title": del.Title})
	s.tellLocked(withOrigin(ctx, del.Actor, del.Source), store.Event{
		Task: k, Kind: "deleted", From: del.Stage, Detail: detail,
	})
	delete(s.state.data.Items, k)
	if err := s.save(); err != nil {
		return err
	}
	s.bumpItemEpochLocked(k)
	s.removeFromBoardLocked(k)
	s.phaseWake = true
	return nil
}

// reopenDeletedLocked treats a reopened deleted issue as a brand-new task in Backlog and records it in history.
func (s *Service) reopenDeletedLocked(ctx context.Context, c *card) error {
	k := key(c.repo, c.issue.Number)
	if _, ok := s.state.data.Deleted[k]; !ok {
		return nil
	}
	if c.item.Stage != "backlog" {
		if err := s.labels(ctx, *c, "backlog", nil, nil); err != nil {
			return err
		}
		c.item.Stage = "backlog"
		c.item.StageSince = utcNow()
	}
	delete(s.state.data.Deleted, k)
	s.tellLocked(withOrigin(ctx, actorFactory, sourceGitHub), store.Event{
		Task:   k,
		Kind:   "reopened_after_delete",
		To:     "backlog",
		Reason: "Issue reaberta no GitHub após exclusão; entrou como nova task no Backlog.",
	})
	if err := s.save(); err != nil {
		return err
	}
	s.phaseWake = true
	return nil
}
