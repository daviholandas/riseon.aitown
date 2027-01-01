package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

type responsesTool struct {
	Type  string          `json:"type"`
	Name  string          `json:"name"`
	Tools []responsesTool `json:"tools"`
}

type responsesRequest struct {
	Model string            `json:"model"`
	Tools []responsesTool   `json:"tools"`
	Input []json.RawMessage `json:"input"`
}

// toolNames lists every tool of the request, including the ones nested in a namespace and the ones the provider would
// run itself, which have a type and no name.
func toolNames(tools []responsesTool, prefix string) []string {
	var out []string
	for _, tool := range tools {
		name := tool.Name
		if name == "" {
			name = tool.Type
		}
		if tool.Type == "namespace" {
			out = append(out, toolNames(tool.Tools, prefix+name+"__")...)
			continue
		}
		out = append(out, prefix+name)
	}
	return out
}

func (r responsesRequest) lastResult() string {
	for i := len(r.Input) - 1; i >= 0; i-- {
		var item struct {
			Type   string          `json:"type"`
			Output json.RawMessage `json:"output"`
		}
		if json.Unmarshal(r.Input[i], &item) == nil && item.Type == "function_call_output" {
			return string(item.Output)
		}
	}
	return ""
}

// responses answers the Responses API, which Codex uses.
func (m *model) responses(w http.ResponseWriter, r *http.Request, request Request) {
	var body responsesRequest
	if err := json.Unmarshal([]byte(request.Body), &body); err != nil {
		m.record(request)
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]any{"type": "invalid_request_error", "message": "bad request"}})
		return
	}
	request.Tools = toolNames(body.Tools, "")
	step, call, tool := m.prepare(&request, body.lastResult())
	delay(r, step)
	if step.Status != 0 {
		fail(w, step)
		return
	}
	var items []map[string]any
	if step.Text != "" {
		items = append(items, map[string]any{
			"id": fmt.Sprintf("msg_%d", call), "type": "message", "role": "assistant", "status": "completed",
			"content": []map[string]any{{"type": "output_text", "text": step.Text, "annotations": []any{}}},
		})
	}
	if tool != "" {
		args := step.Args
		if args == nil {
			args = map[string]any{}
		}
		raw, _ := json.Marshal(args)
		item := map[string]any{
			"id": fmt.Sprintf("fc_%d", call), "type": "function_call", "call_id": fmt.Sprintf("call_%d", call),
			"name": tool, "arguments": string(raw), "status": "completed",
		}
		// A tool inside a namespace is called by its two names.
		if namespace, name, ok := strings.Cut(tool, "__"); ok && slices.Contains(request.Tools, tool) {
			item["namespace"], item["name"] = namespace, name
		}
		items = append(items, item)
	}
	response := map[string]any{
		"id": fmt.Sprintf("resp_%d", call), "object": "response", "status": "in_progress", "model": body.Model, "output": []any{},
	}
	send := events(w, step.Headers)
	send("response.created", map[string]any{"response": response})
	for i, item := range items {
		send("response.output_item.added", map[string]any{"output_index": i, "item": item})
		send("response.output_item.done", map[string]any{"output_index": i, "item": item})
	}
	response["status"], response["output"] = "completed", items
	response["usage"] = map[string]any{
		"input_tokens": 115, "input_tokens_details": map[string]any{"cached_tokens": 100},
		"output_tokens": 10, "output_tokens_details": map[string]any{"reasoning_tokens": 0},
		"total_tokens": 125,
	}
	send("response.completed", map[string]any{"response": response})
}
