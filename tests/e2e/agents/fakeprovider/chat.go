package main

import (
	"encoding/json"
	"fmt"
	"net/http"
)

// chat answers the OpenAI chat completions API used by Z.AI and Kilo.
func (m *model) chat(w http.ResponseWriter, r *http.Request, request Request) {
	var body struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
		Tools  []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal([]byte(request.Body), &body) != nil {
		m.record(request)
		writeJSON(w, 400, map[string]any{"error": "bad request"})
		return
	}
	for _, tool := range body.Tools {
		request.Tools = append(request.Tools, tool.Function.Name)
	}
	var result string
	for i := len(body.Messages) - 1; i >= 0; i-- {
		if body.Messages[i].Role == "tool" {
			result = string(body.Messages[i].Content)
			break
		}
	}
	step, call, tool := m.prepare(&request, result)
	delay(r, step)
	if step.Status != 0 {
		fail(w, step)
		return
	}
	msg := map[string]any{"role": "assistant", "content": step.Text}
	finish := "stop"
	if tool != "" {
		args, _ := json.Marshal(step.Args)
		msg["tool_calls"] = []any{map[string]any{"id": fmt.Sprintf("call_%d", call), "type": "function", "function": map[string]any{"name": tool, "arguments": string(args)}}}
		finish = "tool_calls"
	}
	usage := map[string]any{"prompt_tokens": 115, "completion_tokens": 10, "total_tokens": 125, "prompt_tokens_details": map[string]any{"cached_tokens": 100}}
	if step.side {
		usage = map[string]any{"prompt_tokens": 0, "completion_tokens": 0, "total_tokens": 0}
	}
	if !body.Stream {
		writeJSON(w, 200, map[string]any{"id": "chatcmpl_fake", "object": "chat.completion", "model": body.Model, "choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": finish}}, "usage": usage})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	write := func(v any) { data, _ := json.Marshal(v); fmt.Fprintf(w, "data: %s\n\n", data) }
	delta := map[string]any{"role": "assistant", "content": step.Text}
	if tool != "" {
		calls := msg["tool_calls"].([]any)
		calls[0].(map[string]any)["index"] = 0
		delta["tool_calls"] = calls
	}
	write(map[string]any{"id": "chatcmpl_fake", "object": "chat.completion.chunk", "model": body.Model, "choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": nil}}})
	write(map[string]any{"id": "chatcmpl_fake", "object": "chat.completion.chunk", "model": body.Model, "choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}}, "usage": usage})
	fmt.Fprint(w, "data: [DONE]\n\n")
}
