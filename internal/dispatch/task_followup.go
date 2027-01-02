package dispatch

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/board"
	"github.com/daviholandas/riseon.aitown/internal/store"
)

type followUpRequest struct {
	Title     string `json:"title"`
	Body      string `json:"body"`
	Type      string `json:"type"`
	Priority  string `json:"priority"`
	Sensitive bool   `json:"sensitive"`
}

func appendRelated(list []board.RelatedTask, rel board.RelatedTask) []board.RelatedTask {
	if slices.ContainsFunc(list, func(existing board.RelatedTask) bool {
		return existing.Repo == rel.Repo && existing.Number == rel.Number
	}) {
		return list
	}
	return append(list, rel)
}

func (s *Service) followUpItem(w http.ResponseWriter, r *http.Request) {
	var req followUpRequest
	if !readJSON(w, r, &req) {
		return
	}
	repo, n, ok := s.reference(w, r)
	if !ok {
		return
	}
	ctx := withOrigin(r.Context(), actorOwner, sourceDashboard)
	originKey := key(repo, n)
	s.mu.Lock()
	if s.fatal != nil {
		s.mu.Unlock()
		fail(w, http.StatusServiceUnavailable, "Despachante indisponível.")
		return
	}
	if rec := s.state.data.Items[originKey]; rec != nil && (rec.Archived != nil || rec.Deleting != nil) {
		s.mu.Unlock()
		fail(w, http.StatusConflict, "Esta task não aceita acompanhamento agora.")
		return
	}
	originCard, err := s.readCard(ctx, repo, n)
	if err != nil {
		s.mu.Unlock()
		if err == statusError(http.StatusNotFound) {
			fail(w, http.StatusNotFound, "Issue não encontrada.")
		} else {
			fail(w, http.StatusBadGateway, "Não foi possível ler a issue no GitHub.")
		}
		return
	}
	originRec := s.state.data.Items[originKey]
	if !isCompletedTask(originCard, originRec) {
		item, _ := s.entry(originCard)
		s.mu.Unlock()
		reply(w, http.StatusConflict, map[string]any{"error": "Só é possível criar um acompanhamento a partir de uma task em Concluído.", "item": item})
		return
	}
	originURL := "https://github.com/" + repo + issuePath(n)
	originTitle := originCard.issue.Title
	s.mu.Unlock()

	linkLine := fmt.Sprintf("Continuação de #%d (%s)", n, originURL)
	body := linkLine
	if strings.TrimSpace(req.Body) != "" {
		body = linkLine + "\n\n" + req.Body
	}
	created, cerr := s.createItem(ctx, createItemRequest{
		Repo:      repo,
		Title:     req.Title,
		Body:      body,
		Type:      req.Type,
		Priority:  req.Priority,
		Sensitive: req.Sensitive,
	})
	if cerr != nil {
		fail(w, cerr.status, cerr.message)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fatal != nil {
		fail(w, http.StatusServiceUnavailable, "Despachante indisponível.")
		return
	}
	originRec = s.record(repo, n)
	newKey := key(created.Repo, created.Number)
	newRec := s.record(created.Repo, created.Number)
	originRec.Related = appendRelated(originRec.Related, board.RelatedTask{
		Repo: created.Repo, Number: created.Number, Title: created.Title, URL: created.URL, Relation: "follow_up",
	})
	newRec.Related = appendRelated(newRec.Related, board.RelatedTask{
		Repo: repo, Number: n, Title: originTitle, URL: originURL, Relation: "origin",
	})
	detail, _ := json.Marshal(map[string]any{
		"repo":   created.Repo,
		"number": created.Number,
		"title":  created.Title,
		"url":    created.URL,
	})
	s.tellLocked(ctx, store.Event{
		Task:   originKey,
		Kind:   "follow_up_created",
		From:   originCard.item.Stage,
		Detail: detail,
	})
	if s.save() != nil {
		fail(w, http.StatusServiceUnavailable, "Não foi possível salvar o vínculo do acompanhamento.")
		return
	}
	s.bumpItemEpochLocked(originKey)
	s.bumpItemEpochLocked(newKey)
	s.refreshItem(ctx, repo, n, originCard)
	s.viewMu.Lock()
	if d, ok := s.details[newKey]; ok {
		d.Related = slices.Clone(newRec.Related)
		s.details[newKey] = d
		s.signalView()
	}
	s.viewMu.Unlock()
	reply(w, http.StatusCreated, created)
}
