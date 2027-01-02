package dispatch

import (
	"context"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/daviholandas/riseon.aitown/internal/board"
	"github.com/daviholandas/riseon.aitown/internal/store"
)

const editReplanNote = "The owner edited this task while it was ready. Write a revised specification that reflects the updated issue text, or ask in readiness.questions what you cannot decide."

type editItemRequest struct {
	ContentVersion string  `json:"content_version"`
	Title          *string `json:"title,omitempty"`
	Description    *string `json:"description,omitempty"`
	Specification  *string `json:"specification,omitempty"`
}

func validateEditText(text string, maxLen int, allowEmpty bool) *itemActionError {
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return &itemActionError{http.StatusBadRequest, "Texto inválido."}
	}
	if !allowEmpty && strings.TrimSpace(text) == "" {
		return &itemActionError{http.StatusBadRequest, "O título não pode ficar vazio."}
	}
	if len(text) > maxLen {
		return &itemActionError{http.StatusBadRequest, "O texto ultrapassa o limite permitido."}
	}
	if strings.Contains(text, strings.TrimSpace(specMarker)) || hasSpecBlockMarker(text) {
		return &itemActionError{http.StatusBadRequest, "O texto não pode conter marcadores reservados do plano ou da especificação."}
	}
	return nil
}

// splitTaskBody splits an issue body into editable description, editable specification,
// and trailing generated blocks (division and plan) that cannot be edited by hand.
func splitTaskBody(body string) (description, spec, tail string, hasSpec bool) {
	before, after, ok := strings.Cut(body, specMarker)
	if !ok {
		norm := strings.ReplaceAll(body, "\r\n", "\n")
		before, after, ok = strings.Cut(norm, specMarker)
		if !ok {
			return body, "", "", false
		}
	}
	cut := len(after)
	for _, marker := range []string{divisionOpen + "\n", planOpen + "\n"} {
		if idx := strings.Index(after, marker); idx >= 0 && idx < cut {
			cut = idx
		}
	}
	return before, after[:cut], after[cut:], true
}

func buildEditedBody(oldBody string, description, specification *string) (string, *itemActionError) {
	oldDesc, oldSpec, tail, hasMarker := splitTaskBody(oldBody)
	if specification != nil && !hasMarker {
		return "", &itemActionError{http.StatusConflict, "Esta task ainda não tem especificação."}
	}
	newDesc := oldDesc
	if description != nil {
		if err := validateEditText(*description, 48000, true); err != nil {
			return "", err
		}
		newDesc = *description
	}
	if !hasMarker {
		return newDesc, nil
	}
	newSpec := oldSpec
	if specification != nil {
		if err := validateEditText(*specification, 48000, true); err != nil {
			return "", err
		}
		newSpec = *specification
		if tail != "" && newSpec != "" && !strings.HasSuffix(newSpec, "\n") {
			newSpec += "\n"
		}
	}
	newBody := newDesc + specMarker + newSpec + tail
	if len(newBody) > 48000 {
		return "", &itemActionError{http.StatusBadRequest, "O texto ultrapassa o limite permitido."}
	}
	if planBlockDigest(newBody) != planBlockDigest(oldBody) {
		return "", &itemActionError{http.StatusConflict, "O bloco do plano não pode ser editado manualmente."}
	}
	return newBody, nil
}

func (s *Service) editItem(w http.ResponseWriter, r *http.Request) {
	var req editItemRequest
	if !readJSON(w, r, &req) {
		return
	}
	if req.Title == nil && req.Description == nil && req.Specification == nil {
		fail(w, http.StatusBadRequest, "Informe ao menos um campo para editar.")
		return
	}
	ctx := withOrigin(r.Context(), actorOwner, sourceDashboard)
	repo, n, ok := s.reference(w, r)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fatal != nil {
		fail(w, http.StatusServiceUnavailable, "Despachante indisponível.")
		return
	}
	k := key(repo, n)
	if rec := s.state.data.Items[k]; rec != nil && (rec.Archived != nil || rec.Deleting != nil || rec.Closing != nil || rec.isReturning()) {
		msg := "Esta task não pode ser editada agora."
		if rec.isReturning() {
			msg = msgReturningTask
		}
		fail(w, http.StatusConflict, msg)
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
	rec := s.record(repo, n)
	c.item.AllowedMoves = moves(c, rec)
	if rec.PendingEdit != nil {
		if err := s.reconcilePendingEditLocked(ctx, &c, rec); err != nil {
			fail(w, http.StatusBadGateway, "Não foi possível concluir a edição pendente.")
			return
		}
		c, err = s.readCard(ctx, repo, n)
		if err != nil {
			fail(w, http.StatusBadGateway, "Não foi possível ler a issue no GitHub.")
			return
		}
	}
	if c.issue.State != "open" {
		item, _ := s.entry(c)
		reply(w, http.StatusConflict, map[string]any{"error": msgReturnToEdit, "item": item})
		return
	}
	if rec.busy() {
		item, _ := s.entry(c)
		reply(w, http.StatusConflict, map[string]any{"error": "Há uma execução ativa nesta task. Pare ou aguarde antes de editar.", "item": item})
		return
	}
	moveToRefining := false
	switch c.item.Stage {
	case "backlog", "refining":
	case "ready":
		if rec.workStarted() {
			item, _ := s.entry(c)
			reply(w, http.StatusConflict, map[string]any{"error": msgReturnToEdit, "item": item})
			return
		}
		moveToRefining = true
	default:
		item, _ := s.entry(c)
		reply(w, http.StatusConflict, map[string]any{"error": msgReturnToEdit, "item": item})
		return
	}
	currentVersion := contentVersion(c.issue)
	if req.ContentVersion == "" || req.ContentVersion != currentVersion {
		s.bumpItemEpochLocked(k)
		item := s.publishItem(c)
		reply(w, http.StatusConflict, map[string]any{"error": "O texto da task mudou no GitHub. Leia a versão atual antes de editar.", "item": item})
		return
	}
	newTitle := c.issue.Title
	if req.Title != nil {
		if verr := validateEditText(*req.Title, 256, false); verr != nil {
			fail(w, verr.status, verr.message)
			return
		}
		newTitle = *req.Title
	}
	newBody, verr := buildEditedBody(c.issue.Body, req.Description, req.Specification)
	if verr != nil {
		fail(w, verr.status, verr.message)
		return
	}
	var fields []string
	if req.Title != nil && newTitle != c.issue.Title {
		fields = append(fields, "title")
	}
	if req.Description != nil {
		oldDesc, _, _, _ := splitTaskBody(c.issue.Body)
		newDesc, _, _, _ := splitTaskBody(newBody)
		if newDesc != oldDesc {
			fields = append(fields, "description")
		}
	}
	if req.Specification != nil {
		_, oldSpec, _, _ := splitTaskBody(c.issue.Body)
		_, newSpec, _, _ := splitTaskBody(newBody)
		if newSpec != oldSpec {
			fields = append(fields, "specification")
		}
	}
	if newTitle == c.issue.Title && newBody == c.issue.Body {
		item, _ := s.entry(c)
		reply(w, http.StatusOK, item)
		return
	}
	afterVersion := contentVersion(issue{Title: newTitle, Body: newBody})
	now := utcNow()
	o := originOf(ctx)
	pe := &pendingEdit{
		BeforeVersion:  currentVersion,
		BeforeTitle:    c.issue.Title,
		BeforeBody:     c.issue.Body,
		AfterVersion:   afterVersion,
		AfterTitle:     newTitle,
		AfterBody:      newBody,
		Fields:         fields,
		FromStage:      c.item.Stage,
		MoveToRefining: moveToRefining,
		At:             now,
		Actor:          o.actor,
		Source:         o.source,
	}
	// Persist the before-snapshot and intent before touching GitHub so a restart can finish cleanly.
	s.keepVersionLocked(withOrigin(ctx, actorFactory, sourceGitHub), repo, c.issue, currentVersion)
	rec.PendingEdit = pe
	if s.save() != nil {
		rec.PendingEdit = nil
		s.state.versions = nil
		fail(w, http.StatusServiceUnavailable, "Despachante indisponível.")
		return
	}
	patch := map[string]any{}
	if newTitle != c.issue.Title {
		patch["title"] = newTitle
	}
	if newBody != c.issue.Body {
		patch["body"] = newBody
	}
	var updated issue
	if err := s.g.call(ctx, repo, "PATCH", issuePath(n), patch, &updated); err != nil {
		if status, isStatus := err.(statusError); isStatus && status >= 400 && status < 500 {
			rec.PendingEdit = nil
			_ = s.save()
		}
		fail(w, http.StatusBadGateway, "O GitHub não confirmou a edição da issue.")
		return
	}
	crashPoint("edit-patched")
	c.issue.Title = newTitle
	c.issue.Body = newBody
	if updated.Updated.After(c.issue.Updated) {
		c.issue.Updated = updated.Updated
	}
	if pe.MoveToRefining {
		// Skip the generic moved event: finishEditLocked emits edited with from/to atomically.
		if err := s.applyLabels(ctx, c, "refining", nil, nil, false); err != nil {
			fail(w, http.StatusBadGateway, "A edição foi salva, mas o GitHub não confirmou a volta para Refinamento.")
			return
		}
		c.item.Stage = "refining"
		c.item.StageSince = utcNow()
	}
	crashPoint("edit-moved")
	if err := s.finishEditLocked(ctx, k, rec, pe); err != nil {
		fail(w, http.StatusServiceUnavailable, "Despachante indisponível.")
		return
	}
	c.item.Title = newTitle
	c.item.AllowedMoves = moves(c, rec)
	s.bumpItemEpochLocked(k)
	item := s.refreshItem(ctx, repo, n, c)
	s.signalWake()
	reply(w, http.StatusOK, item)
}

func (s *Service) finishEditLocked(ctx context.Context, k string, r *record, pe *pendingEdit) error {
	toStage := pe.FromStage
	if pe.MoveToRefining {
		r.ReadyDigest, r.ReadyAt, r.TelegramReady = "", time.Time{}, ""
		// The owner just changed the text from Pronto, so the Lead runs on it automatically.
		r.OwnerTurn = false
		r.LeadDone = false
		if hasSpec(card{issue: issue{Body: pe.AfterBody}}) {
			r.ReplanNote = editReplanNote
		}
		toStage = "refining"
	}
	repo, n := splitKey(k)
	editCtx := withOrigin(ctx, pe.Actor, pe.Source)
	if pe.FromStage == "backlog" || pe.FromStage == "refining" || pe.FromStage == "ready" {
		s.invalidateReadinessIfChangedLocked(editCtx, card{
			repo:  repo,
			issue: issue{Number: n, Title: pe.AfterTitle, Body: pe.AfterBody},
			item:  board.Item{Stage: toStage},
		}, r, pe.AfterVersion)
	}
	s.keepVersionLocked(editCtx, repo, issue{Number: n, Title: pe.AfterTitle, Body: pe.AfterBody}, pe.AfterVersion)
	s.tellLocked(editCtx, store.Event{
		Task: k, Kind: "edited", From: pe.FromStage, To: toStage, Detail: eventDetail(map[string]any{
			"fields":         pe.Fields,
			"before_version": pe.BeforeVersion,
			"after_version":  pe.AfterVersion,
		}),
	})
	r.PendingEdit = nil
	s.phaseWake = true
	return s.save()
}

// reconcilePendingEditLocked completes an edit interrupted by a restart without overwriting a newer GitHub change.
func (s *Service) reconcilePendingEditLocked(ctx context.Context, c *card, r *record) error {
	pe := r.PendingEdit
	if pe == nil {
		return nil
	}
	k := key(c.repo, c.issue.Number)
	cur := contentVersion(c.issue)
	switch cur {
	case pe.AfterVersion:
		// GitHub already accepted the edit; finish moving from Pronto and recording history.
	case pe.BeforeVersion:
		patch := map[string]any{}
		if pe.AfterTitle != pe.BeforeTitle {
			patch["title"] = pe.AfterTitle
		}
		if pe.AfterBody != pe.BeforeBody {
			patch["body"] = pe.AfterBody
		}
		if err := s.g.call(ctx, c.repo, "PATCH", issuePath(c.issue.Number), patch, nil); err != nil {
			return err
		}
		c.issue.Title, c.issue.Body = pe.AfterTitle, pe.AfterBody
	default:
		// A concurrent edit happened on GitHub; leave it intact and drop the pending intent.
		r.PendingEdit = nil
		return s.save()
	}
	if pe.MoveToRefining && c.issue.State == "open" && c.item.Stage != "refining" {
		if err := s.applyLabels(ctx, *c, "refining", nil, nil, false); err != nil {
			return err
		}
		c.item.Stage = "refining"
	}
	return s.finishEditLocked(ctx, k, r, pe)
}
