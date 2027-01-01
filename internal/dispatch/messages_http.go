package dispatch

import (
	"errors"
	"net/http"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

// GET and POST /api/v1/items/{owner}/{repo}/{number}/messages. Session, origin and content type are checked for
// every route in Handler.

func (s *Service) getMessages(w http.ResponseWriter, r *http.Request) {
	repo, n, ok := s.reference(w, r)
	if !ok {
		return
	}
	s.viewMu.RLock()
	d, ok := s.details[key(repo, n)]
	s.viewMu.RUnlock()
	if !ok {
		fail(w, http.StatusNotFound, "Issue não encontrada.")
		return
	}
	reply(w, http.StatusOK, map[string]any{"messages": append([]board.Message{}, d.Messages...)})
}

// postMessage writes a message of the owner. Who wrote it comes from the session, never from the request.
func (s *Service) postMessage(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID           string `json:"id"`
		To           string `json:"to"`
		Mode         string `json:"mode"`
		Text         string `json:"text"`
		ChangesScope bool   `json:"changes_scope"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	s.edit(w, r, func(c card, rec *record) {
		// A tick that read the item before this request does not act on it.
		s.bumpItemEpochLocked(key(c.repo, c.issue.Number))
		m, err := s.addMessage(r.Context(), c, rec, board.Message{ID: req.ID, From: fromOwner, To: req.To, Mode: req.Mode, Text: req.Text}, req.ChangesScope)
		var refused *messageError
		switch {
		case errors.As(err, &refused):
			fail(w, refused.status, refused.text)
		case err != nil:
			fail(w, http.StatusServiceUnavailable, "A mensagem não foi registrada.")
		default:
			reply(w, http.StatusAccepted, m)
		}
	})
}
