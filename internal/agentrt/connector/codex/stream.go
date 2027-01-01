package codex

import (
	"bytes"
	"encoding/json"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// maxLine bounds what is parsed: a file the agent writes can be large, but not this large.
const maxLine = 16 << 20

// ownToolItems are the items that only appear when Codex ran a tool of its own.
var ownToolItems = map[string]bool{
	"collabAgentToolCall": true, "commandExecution": true, "fileChange": true, "imageGeneration": true, "imageView": true,
	"mcpToolCall": true, "subAgentActivity": true, "webSearch": true,
}

// followed are the notifications the connector reads.
var followed = map[string]bool{
	"turn/started": true, "turn/completed": true, "item/started": true, "item/completed": true, "error": true,
	"thread/tokenUsage/updated": true, "account/rateLimits/updated": true, "mcpServer/startupStatus/updated": true,
}

// read follows stdout until the process ends.
func (s *session) read() {
	defer close(s.done)
	for line := range s.process.Lines() {
		s.handle(line)
	}
	<-s.process.Done()
	s.exited()
}

// exited settles whatever the end of the process left open.
func (s *session) exited() {
	s.mu.Lock()
	s.ended = true
	if s.dead == nil {
		s.dead = exitFailure(s.process)
	}
	failure, t := s.dead, s.turn
	for _, waiting := range s.pending {
		close(waiting)
	}
	clear(s.pending)
	canceling := t != nil && t.canceling
	s.mu.Unlock()
	switch {
	case t == nil:
	case canceling:
		s.finish(t, s.partial(t), nil)
	default:
		s.finish(t, s.partial(t), failure)
	}
}

// handle reads one line. Unknown methods and fields are ignored, so a newer version does not break a run.
func (s *session) handle(line []byte) {
	if len(bytes.TrimSpace(line)) == 0 {
		return
	}
	if len(line) > maxLine {
		s.oversized(line)
		return
	}
	var m message
	if err := json.Unmarshal(line, &m); err != nil {
		if s.garbage++; s.garbage <= 3 {
			s.emitter.notice("codex wrote a line that is not a protocol message")
		}
		return
	}
	switch {
	case m.Method == "":
		s.answered(m)
	case len(m.ID) > 0:
		s.request(m)
	default:
		s.notification(m)
	}
}

// oversized reads only the envelope of a line that is too large, because a request left unanswered or a lost end of
// turn would hang the run.
func (s *session) oversized(line []byte) {
	var envelope struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	_ = json.Unmarshal(line, &envelope)
	t := s.current()
	switch {
	case envelope.Method != "" && len(envelope.ID) > 0:
		s.replyError(envelope.ID)
		s.emitter.refused("", bound(envelope.Method), "refused a request of codex that was too large")
	case envelope.Method == "turn/completed" && t != nil:
		s.abort(t, &agentrt.Error{Kind: agentrt.FailAgent, Message: "the answer of codex is too large"})
	case envelope.Method == "" && len(envelope.ID) > 0:
		s.answered(message{ID: envelope.ID, Error: &rpcError{Message: "the answer is too large"}})
	default:
		s.emitter.notice("a line of codex was too large and was skipped")
	}
}

// event is every field of the notifications the connector reads.
type event struct {
	TurnID string `json:"turnId"`
	Turn   struct {
		ID     string     `json:"id"`
		Status string     `json:"status"`
		Error  *turnError `json:"error"`
	} `json:"turn"`
	Item struct {
		ID     string `json:"id"`
		Type   string `json:"type"`
		Text   string `json:"text"`
		Client string `json:"clientId"`
	} `json:"item"`
	Usage struct {
		Total tokens `json:"total"`
	} `json:"tokenUsage"`
	Limits    rateLimits `json:"rateLimits"`
	Error     turnError  `json:"error"`
	WillRetry bool       `json:"willRetry"`
	Name      string     `json:"name"`
	Status    any        `json:"status"`
}

func (s *session) notification(m message) {
	if !followed[m.Method] {
		// Among these are the pieces of an answer that is being written.
		s.emitter.alive()
		return
	}
	var e event
	t := s.current()
	if err := json.Unmarshal(m.Params, &e); err != nil {
		// Without the end of its turn a run would never finish.
		if m.Method == "turn/completed" && t != nil {
			s.abort(t, &agentrt.Error{Kind: agentrt.FailAgent, Message: "codex ended the turn in a form that cannot be read"})
		}
		return
	}
	switch m.Method {
	case "mcpServer/startupStatus/updated":
		s.emitter.refused("", bound(e.Name), "codex started an MCP server")
		failure := &agentrt.Error{Kind: agentrt.FailAgent, Message: "codex started an MCP server, which must be off"}
		s.mu.Lock()
		s.dead = failure
		s.mu.Unlock()
		s.process.Kill()
		if t != nil {
			s.abort(t, failure)
		}
		return
	case "account/rateLimits/updated":
		s.limits.update(e.Limits)
		s.warnQuota()
		return
	}
	if t == nil || s.stale(t, m.Method, e) {
		return
	}
	switch m.Method {
	case "item/started", "item/completed":
		s.item(t, m.Method == "item/completed", e)
	case "thread/tokenUsage/updated":
		s.usage(t, e)
	case "error":
		s.errorEvent(t, e)
	case "turn/completed":
		s.completed(t, e)
	}
}

// stale says whether a notification belongs to another turn. It also learns the id of a turn that has none yet.
func (s *session) stale(t *turn, method string, e event) bool {
	id := e.TurnID
	if id == "" {
		id = e.Turn.ID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.finished {
		return true
	}
	if t.id == "" && method == "turn/started" {
		t.id = id
	}
	return t.id != "" && id != "" && id != t.id
}

func (s *session) item(t *turn, completed bool, e event) {
	switch item := e.Item; {
	case item.Type == "userMessage":
		s.mu.Lock()
		record := s.clients[item.Client]
		s.mu.Unlock()
		if record != nil {
			s.settle(record, agentrt.Delivered)
		}
	case item.Type == "agentMessage" && completed:
		s.mu.Lock()
		t.answer = item.Text
		s.mu.Unlock()
		s.emitter.send(agentrt.Event{Kind: agentrt.EventText, Text: bound(item.Text)})
	case ownToolItems[item.Type]:
		s.emitter.refused(item.ID, bound(item.Type), "codex used a tool that is not a sandbox tool")
		s.abort(t, &agentrt.Error{Kind: agentrt.FailAgent, Message: "codex used a tool of its own"})
	}
}

func (s *session) usage(t *turn, e event) {
	added := e.Usage.Total.minus(s.total)
	s.total = e.Usage.Total
	// The same total twice is the same call reported again.
	if added == (tokens{}) {
		return
	}
	s.mu.Lock()
	t.usage = sum(t.usage, added.usage())
	provider, model := s.provider, s.model
	s.mu.Unlock()
	s.emitter.send(agentrt.Event{Kind: agentrt.EventModel, Provider: provider, Model: model, Usage: added.usage()})
}

// errorEvent reports a retry, and gives up before Codex does when waiting is pointless.
func (s *session) errorEvent(t *turn, e event) {
	failure := e.Error.failure(s.limits.retryAt())
	if !e.WillRetry {
		s.mu.Lock()
		t.failure = failure
		s.mu.Unlock()
		return
	}
	s.mu.Lock()
	t.retries++
	attempt := t.retries
	s.mu.Unlock()
	s.emitter.send(agentrt.Event{Kind: agentrt.EventRetry, Text: failure.Message, Failure: failure})
	if giveUp(failure.Kind, attempt) {
		s.abort(t, failure)
	}
}

func (s *session) completed(t *turn, e event) {
	outcome := s.partial(t)
	s.mu.Lock()
	canceling, failure := t.canceling, t.failure
	s.mu.Unlock()
	switch {
	case canceling:
		outcome.Canceled = e.Turn.Status != "completed"
		s.finish(t, outcome, nil)
	case e.Turn.Status == "completed":
		s.finish(t, outcome, nil)
	case e.Turn.Status == "interrupted":
		s.finish(t, outcome, &agentrt.Error{Kind: agentrt.FailAgent, Message: "codex interrupted the turn by itself"})
	default:
		if e.Turn.Error != nil {
			failure = e.Turn.Error.failure(s.limits.retryAt())
		}
		if failure == nil {
			failure = &agentrt.Error{Kind: agentrt.FailAgent, Message: msgTurn}
		}
		s.finish(t, outcome, failure)
	}
}

func (s *session) warnQuota() {
	if s.warned {
		return
	}
	if text, ok := s.limits.warning(); ok {
		s.warned = true
		s.emitter.notice(text)
	}
}
