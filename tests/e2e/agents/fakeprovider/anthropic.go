package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

type messagesRequest struct {
	Model  string `json:"model"`
	Stream bool   `json:"stream"`
	Tools  []struct {
		Name string `json:"name"`
	} `json:"tools"`
	Messages []struct {
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
}

// lastResult is the text of the newest tool result of the request.
func (r messagesRequest) lastResult() string {
	for i := len(r.Messages) - 1; i >= 0; i-- {
		var blocks []struct {
			Type    string          `json:"type"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(r.Messages[i].Content, &blocks) != nil {
			continue
		}
		var out strings.Builder
		for _, block := range blocks {
			if block.Type == "tool_result" {
				out.Write(block.Content)
			}
		}
		if out.Len() > 0 {
			return out.String()
		}
	}
	return ""
}

// anthropic answers the Messages API, which Claude Code and omp use.
func (m *model) anthropic(w http.ResponseWriter, r *http.Request, request Request) {
	var body messagesRequest
	if err := json.Unmarshal([]byte(request.Body), &body); err != nil {
		m.record(request)
		writeJSON(w, http.StatusBadRequest, map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error"}})
		return
	}
	for _, tool := range body.Tools {
		request.Tools = append(request.Tools, tool.Name)
	}
	step, call, tool := m.prepare(&request, body.lastResult())
	delay(r, step)
	if step.Status != 0 {
		fail(w, step)
		return
	}
	content := []map[string]any{}
	if step.Text != "" {
		content = append(content, map[string]any{"type": "text", "text": step.Text})
	}
	stop := "end_turn"
	if tool != "" {
		args := step.Args
		if args == nil {
			args = map[string]any{}
		}
		content = append(content, map[string]any{"type": "tool_use", "id": fmt.Sprintf("toolu_%d", call), "name": tool, "input": args})
		stop = "tool_use"
	}
	id := fmt.Sprintf("msg_%d", call)
	usage := map[string]any{"input_tokens": 10, "cache_read_input_tokens": 100, "cache_creation_input_tokens": 5, "output_tokens": 10}
	if step.side {
		usage = map[string]any{"input_tokens": 0, "cache_read_input_tokens": 0, "cache_creation_input_tokens": 0, "output_tokens": 0}
	}
	message := map[string]any{
		"id": id, "type": "message", "role": "assistant", "model": body.Model,
		"content": content, "stop_reason": stop, "stop_sequence": nil, "usage": usage,
	}
	if !body.Stream {
		writeJSON(w, http.StatusOK, message)
		return
	}
	send := events(w, step.Headers)
	// As the real provider does, the first event does not know how long the answer is.
	message["content"], message["stop_reason"], message["usage"] = []any{}, nil, map[string]any{
		"input_tokens": 10, "cache_read_input_tokens": 100, "cache_creation_input_tokens": 5, "output_tokens": 1,
	}
	if step.side {
		message["usage"] = usage
	}
	send("message_start", map[string]any{"message": message})
	for i, block := range content {
		start, delta := map[string]any{"type": "text", "text": ""}, map[string]any{"type": "text_delta", "text": block["text"]}
		if block["type"] == "tool_use" {
			input, _ := json.Marshal(block["input"])
			start = map[string]any{"type": "tool_use", "id": block["id"], "name": block["name"], "input": map[string]any{}}
			delta = map[string]any{"type": "input_json_delta", "partial_json": string(input)}
		}
		send("content_block_start", map[string]any{"index": i, "content_block": start})
		send("content_block_delta", map[string]any{"index": i, "delta": delta})
		send("content_block_stop", map[string]any{"index": i})
	}
	send("message_delta", map[string]any{"delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": usage})
	send("message_stop", map[string]any{})
}
