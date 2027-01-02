package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

// Delivery of the messages that go to a running agent (POST and GET /runs/{id}/messages of
// docs/v2/agent-runtime.md). Nothing here holds s.mu during a request. A message stays "sent" in the state file
// until the runtime answers, so a restart continues it, and the runtime takes each id once.

const messageCallTimeout = 10 * time.Second

// errMessageRefused: the run does not take this message. It waits for the next run.
var errMessageRefused = errors.New("agent runtime refused the message")

func (r runner) messageCall(ctx context.Context, method, runID string, body []byte, want int, out any) error {
	ctx, cancel := context.WithTimeout(ctx, messageCallTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://runner/runs/"+runID+"/messages", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		return errors.New("agent runtime unavailable")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case want:
	case http.StatusBadRequest, http.StatusNotFound, http.StatusConflict, http.StatusTooManyRequests:
		return errMessageRefused
	default:
		return errors.New("agent runtime unavailable")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCLIBody+1))
	if err != nil || len(data) > maxCLIBody || json.Unmarshal(data, out) != nil {
		return errors.New("invalid agent runtime messages")
	}
	return nil
}

type runtimeMessage struct {
	ID    string `json:"id"`
	State string `json:"state"`
}

func (r runner) runMessages(ctx context.Context, runID string) (map[string]string, error) {
	var out struct {
		Messages []runtimeMessage `json:"messages"`
	}
	if err := r.messageCall(ctx, http.MethodGet, runID, nil, http.StatusOK, &out); err != nil {
		return nil, err
	}
	states := map[string]string{}
	for _, m := range out.Messages {
		states[m.ID] = m.State
	}
	return states, nil
}

func (r runner) sendRunMessage(ctx context.Context, runID string, m board.Message) (string, error) {
	body, err := json.Marshal(map[string]string{"id": m.ID, "from": m.From, "text": m.Text})
	if err != nil {
		return "", err
	}
	var out runtimeMessage
	err = r.messageCall(ctx, http.MethodPost, runID, body, http.StatusAccepted, &out)
	return out.State, err
}

type messageBatch struct {
	key, runID string
	live       bool
	list       []board.Message
}

// pendingBatches groups by run the messages that are on their way, and settles what no run will ever take. It also
// lists the runs a pause is stopping.
func (s *Service) pendingBatches() (out []messageBatch, pausing []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, r := range s.state.data.Items {
		runs := map[string]*execution{}
		for _, unit := range r.units() {
			if x := unit.Active; x != nil {
				runs[x.ID] = x
				if x.Stopped && x.Pause != "" {
					pausing = append(pausing, x.ID)
				}
			}
		}
		ended, changed := r.PullMerged || r.Closed != nil, false
		for i := range r.Messages {
			if m := &r.Messages[i]; waitingMessage(*m) && (ended || (m.State == board.MessageNextRun && r.partGone(m.To))) {
				m.State, changed = board.MessageNotDelivered, true
			}
		}
		if changed {
			if ended && r.returnKind() != returnKindOwner {
				r.Return, r.ReturnIntent = "", nil
			}
			if s.save() != nil {
				return nil, nil
			}
			s.showMessagesLocked(k, r)
		}
		for _, m := range r.Messages {
			if m.State != board.MessageSent {
				continue
			}
			x := runs[m.RunID]
			running := x != nil && !x.Stopped
			// The runtime does not know the run yet.
			if running && (x.Phase == "prepare" || x.Phase == "submit") {
				continue
			}
			n := slices.IndexFunc(out, func(b messageBatch) bool { return b.key == k && b.runID == m.RunID })
			if n < 0 {
				out = append(out, messageBatch{key: k, runID: m.RunID, live: running && x.Phase == "running"})
				n = len(out) - 1
			}
			out[n].list = append(out[n].list, m)
		}
	}
	return out, pausing
}

// partGone reports a target that is a part which takes no more runs, or that left with its plan.
func (r *record) partGone(to string) bool {
	if to == toEngineer || to == toLead {
		return false
	}
	p := r.part(to)
	return p == nil || p.finished()
}

// tickMessages sends what waits for a running agent and reads what happened to it: one request for each run, and
// one for each new message. A run that ended is asked once, before the next one can start.
func (s *Service) tickMessages(ctx context.Context) {
	if !s.agentMode() {
		return
	}
	batches, pausing := s.pendingBatches()
	// Stopping Hermes can take long: ask here, so that the step that ends the run does not wait under s.mu.
	for _, runID := range pausing {
		if err := s.requestRunnerStop(ctx, runID); err != nil {
			slog.Warn("dispatcher could not stop a paused run", "run_id", runID, "error", err)
		}
	}
	for _, b := range batches {
		states, err := s.agentRuntime.runMessages(ctx, b.runID)
		if err != nil && b.live {
			if !errors.Is(err, errMessageRefused) {
				slog.Warn("dispatcher could not read the messages of a run", "run_id", b.runID, "error", err)
				continue
			}
		}
		result := map[string]string{}
		for _, m := range b.list {
			state, found := states[m.ID]
			if !found && b.live {
				state, err = s.agentRuntime.sendRunMessage(ctx, b.runID, m)
				if err != nil && !errors.Is(err, errMessageRefused) {
					slog.Warn("dispatcher could not send a message", "run_id", b.runID, "message_id", m.ID, "error", err)
					continue
				}
			}
			switch {
			case state == board.MessageDelivered:
				result[m.ID] = board.MessageDelivered
			case state == board.MessageSent && b.live:
				// Not read yet.
			default:
				result[m.ID] = board.MessageNextRun
			}
		}
		s.settleBatch(b, result)
	}
}

func (s *Service) settleBatch(b messageBatch, result map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.state.data.Items[b.key]
	if r == nil {
		return
	}
	changed := false
	for i := range r.Messages {
		m := &r.Messages[i]
		state, ok := result[m.ID]
		// The run may have ended meanwhile and settled it already.
		if !ok || m.State != board.MessageSent || m.RunID != b.runID {
			continue
		}
		m.State, changed = state, true
		if state == board.MessageNextRun {
			m.RunID = ""
		}
	}
	if changed && s.save() == nil {
		s.showMessagesLocked(b.key, r)
	}
}
