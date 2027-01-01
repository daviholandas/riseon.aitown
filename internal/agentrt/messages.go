package agentrt

import (
	"net/http"
	"regexp"
	"strings"
	"time"
)

var messageIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func (r *Runtime) getMessages(w http.ResponseWriter, id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, err := r.store.load(id)
	if err != nil {
		problem(w, 404, "run not found")
		return
	}
	messages := make([]storedMessage, len(rec.Messages))
	copy(messages, rec.Messages)
	for i := range messages {
		messages[i].Text = ""
	}
	reply(w, 200, map[string]any{"messages": messages})
}
func (r *Runtime) postMessage(w http.ResponseWriter, req *http.Request, id string) {
	var msg Message
	if decodeBody(w, req, 32<<10, &msg) != nil || !messageIDPattern.MatchString(msg.ID) || (msg.From != AuthorOwner && msg.From != AuthorLead) || strings.TrimSpace(msg.Text) == "" || len(msg.Text) > 16<<10 || strings.ContainsRune(msg.Text, 0) {
		problem(w, 400, "invalid message")
		return
	}
	r.mu.Lock()
	rec, err := r.store.load(id)
	if err != nil {
		r.mu.Unlock()
		problem(w, 404, "run not found")
		return
	}
	for _, old := range rec.Messages {
		if old.ID == msg.ID {
			if old.Text != msg.Text || old.From != msg.From {
				r.mu.Unlock()
				problem(w, 409, "message id already used")
				return
			}
			old.Text = ""
			r.mu.Unlock()
			reply(w, 202, old)
			return
		}
	}
	if len(rec.Messages) >= 512 {
		r.mu.Unlock()
		problem(w, 429, "message limit reached")
		return
	}
	a := r.active[id]
	state := NotDelivered
	if a != nil && a.session != nil {
		state = Sent
	}
	m := storedMessage{ID: msg.ID, From: msg.From, Text: msg.Text, State: state, At: time.Now().UTC()}
	rec.Messages = append(rec.Messages, m)
	if err = r.store.save(id, rec); err != nil {
		r.mu.Unlock()
		problem(w, 503, "message could not be saved")
		return
	}
	if a != nil {
		a.record = rec
	}
	var session Session
	if a != nil {
		session = a.session
	}
	r.mu.Unlock()
	if state == Sent {
		delivery, err := session.Send(req.Context(), msg)
		if err != nil || (delivery != Sent && delivery != Delivered) {
			delivery = NotDelivered
		}
		r.mu.Lock()
		current, e := r.store.load(id)
		if e == nil {
			for i := range current.Messages {
				if current.Messages[i].ID == msg.ID {
					if current.Messages[i].State == Sent {
						current.Messages[i].State = delivery
					}
					m = current.Messages[i]
					break
				}
			}
			if e = r.store.save(id, current); e == nil && r.active[id] != nil {
				r.active[id].record = current
			}
		}
		r.mu.Unlock()
		if e != nil {
			problem(w, 503, "message state could not be saved")
			return
		}
	}
	m.Text = ""
	reply(w, 202, m)
}
