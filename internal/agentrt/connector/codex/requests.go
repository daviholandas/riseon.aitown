package codex

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

const (
	refusal  = "refused by the factory"
	notATool = "Refused: this is not a sandbox tool of this run."
	noAnswer = "The factory cannot answer questions during a run. Decide with what you have and continue."
)

// request answers a request of Codex. Every one gets an answer: silence would hang the turn.
func (s *session) request(m message) {
	switch m.Method {
	case "item/tool/call":
		s.toolCall(m)
		return
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		s.reply(m.ID, map[string]any{"decision": "decline"})
	case "applyPatchApproval", "execCommandApproval":
		s.reply(m.ID, map[string]any{"decision": map[string]any{"denied": map[string]any{"rejection": refusal}}})
	case "item/permissions/requestApproval":
		s.reply(m.ID, map[string]any{"permissions": map[string]any{}, "scope": "turn"})
	case "mcpServer/elicitation/request":
		s.reply(m.ID, map[string]any{"action": "decline"})
	case "item/tool/requestUserInput":
		s.reply(m.ID, refuseQuestions(m.Params))
	default:
		s.replyError(m.ID)
	}
	s.emitter.refused("", bound(m.Method), "refused a request of codex")
}

// refuseQuestions answers every question of message_user with the same refusal.
func refuseQuestions(params json.RawMessage) map[string]any {
	var asked struct {
		Questions []struct {
			ID string `json:"id"`
		} `json:"questions"`
	}
	_ = json.Unmarshal(params, &asked)
	answers := map[string]any{}
	for _, question := range asked.Questions {
		answers[question.ID] = map[string]any{"answers": []string{noAnswer}}
	}
	return map[string]any{"answers": answers}
}

func toolAnswer(text string, success bool) map[string]any {
	return map[string]any{"contentItems": []map[string]any{{"type": "inputText", "text": text}}, "success": success}
}

// toolCall runs a sandbox tool apart from the read loop, so a message or an interrupt is handled while it runs.
func (s *session) toolCall(m message) {
	var call struct {
		Tool      string          `json:"tool"`
		Namespace string          `json:"namespace"`
		Arguments json.RawMessage `json:"arguments"`
	}
	err := json.Unmarshal(m.Params, &call)
	// The check and the count of running calls are one step, so a turn never ends with a call it does not wait for.
	s.mu.Lock()
	t := s.turn
	if err != nil || call.Namespace != "" || !s.toolNames[call.Tool] || t == nil || t.finished || t.canceling {
		s.mu.Unlock()
		s.reply(m.ID, toolAnswer(notATool, false))
		s.emitter.refused("", bound(call.Tool), "codex asked for a tool that is not available")
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.sequence++
	// The id of Codex comes from the model, which may repeat it.
	id := fmt.Sprintf("codex-%d", s.sequence)
	t.calls[id] = cancel
	t.running.Add(1)
	s.mu.Unlock()
	s.emitter.send(agentrt.Event{Kind: agentrt.EventToolCall, CallID: id, Tool: call.Tool, Input: bound(string(call.Arguments))})

	go func() {
		defer t.running.Done()
		defer cancel()
		result := s.tools.Call(ctx, id, call.Tool, call.Arguments)
		s.emitter.send(agentrt.Event{Kind: agentrt.EventToolResult, CallID: id, Output: bound(result.Text), IsError: result.IsError})
		s.mu.Lock()
		delete(t.calls, id)
		finished := t.finished
		s.mu.Unlock()
		if !finished {
			s.reply(m.ID, toolAnswer(result.Text, !result.IsError))
		}
	}()
}
