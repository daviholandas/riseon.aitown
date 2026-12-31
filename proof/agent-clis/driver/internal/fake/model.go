package fake

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// Step is one scripted answer of the fake model.
type Step struct {
	Text      string         `json:"text,omitempty"`
	Tool      string         `json:"tool,omitempty"`
	ToolExact string         `json:"tool_exact,omitempty"` // send this name verbatim
	Args      map[string]any `json:"args,omitempty"`
	Quota     bool           `json:"quota,omitempty"`
	Hang      time.Duration  `json:"hang,omitempty"`
	Repeat    int            `json:"repeat,omitempty"` // answer this step N times (loop test)
}

// Scenario is the whole script of one run.
type Scenario struct {
	Name       string `json:"name"`
	QuotaStyle string `json:"quota_style,omitempty"` // "429" (default), "usage-limit" or "403"
	Steps      []Step `json:"steps"`
}

// Model answers the model API of a CLI from a script. It never calls a paid
// API: it is the only "model" of this proof.
type Model struct {
	mu       sync.Mutex
	sc       Scenario
	net      []string  // every request that reached the fake provider
	tools    []string  // tools of the last request, qualified names
	refs     []toolRef // the same tools with their namespace
	allTools map[string]bool
	requests int
	turns    int
	reqs     []Req
	steps    []int // how many times each step was answered
	notes    []string
	lastN    int
	sameN    int
}

// Req is one request that reached the fake provider, with its body. The
// driver reads the bodies to prove that a message arrived in a later request.
type Req struct {
	Index  int       `json:"index"`
	Method string    `json:"method"`
	Path   string    `json:"path"`
	Body   string    `json:"body"`
	Model  bool      `json:"model"` // a request of the model API
	At     time.Time `json:"at"`
}

// State is what the driver reads back from the sidecar.
type State struct {
	Tools    []string `json:"tools"`
	AllTools []string `json:"all_tools"`
	Net      []string `json:"net"`
	Reqs     []Req    `json:"reqs"`
	Notes    []string `json:"notes"`
	Requests int      `json:"requests"`
	Turns    int      `json:"turns"`
	Steps    []int    `json:"steps"`
}

func New(sc Scenario) *Model {
	return &Model{sc: sc, allTools: map[string]bool{}, steps: make([]int, len(sc.Steps))}
}

// SetScenario replaces the script and clears the counters.
func (f *Model) SetScenario(sc Scenario) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sc = sc
	f.net = nil
	f.tools = nil
	f.allTools = map[string]bool{}
	f.requests = 0
	f.turns = 0
	f.steps = make([]int, len(sc.Steps))
	f.notes = nil
	f.reqs = nil
	f.lastN = -1
	f.sameN = 0
}

func (f *Model) State() State {
	f.mu.Lock()
	defer f.mu.Unlock()
	all := make([]string, 0, len(f.allTools))
	for t := range f.allTools {
		all = append(all, t)
	}
	sort.Strings(all)
	return State{
		Tools:    append([]string(nil), f.tools...),
		AllTools: all,
		Net:      append([]string(nil), f.net...),
		Reqs:     append([]Req(nil), f.reqs...),
		Notes:    append([]string(nil), f.notes...),
		Requests: f.requests,
		Turns:    f.turns,
		Steps:    append([]int(nil), f.steps...),
	}
}

// Record keeps a copy of a request that the sidecar proxied.
func (f *Model) Record(entry string) {
	f.mu.Lock()
	f.net = append(f.net, entry)
	f.mu.Unlock()
}

func (f *Model) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	f.Record(fmt.Sprintf("%s %s %s", r.Method, r.URL.Path, string(body)))
	isModel := strings.HasPrefix(r.URL.Path, "/v1/messages") ||
		strings.HasPrefix(r.URL.Path, "/v1/responses") ||
		strings.HasPrefix(r.URL.Path, "/v1/chat/completions")
	f.mu.Lock()
	f.requests++
	f.reqs = append(f.reqs, Req{
		Index:  len(f.reqs) + 1,
		Method: r.Method,
		Path:   r.URL.Path,
		Body:   string(body),
		Model:  isModel,
		At:     time.Now(),
	})
	f.mu.Unlock()

	switch {
	case strings.HasPrefix(r.URL.Path, "/v1/messages"):
		f.anthropic(w, body)
	case strings.HasPrefix(r.URL.Path, "/v1/responses"):
		f.responses(w, body)
	case strings.HasPrefix(r.URL.Path, "/v1/chat/completions"):
		f.chat(w, body)
	case strings.HasPrefix(r.URL.Path, "/v1/models"):
		WriteJSON(w, http.StatusOK, map[string]any{"data": []map[string]any{{"id": ModelID, "object": "model"}}})
	default:
		WriteJSON(w, http.StatusNotFound, map[string]any{"error": map[string]any{"message": "no such endpoint", "type": "invalid_request_error"}})
	}
}

// ModelID is the model name every connector asks for.
const ModelID = "fake-model"

func (f *Model) note(s string) {
	f.mu.Lock()
	f.notes = append(f.notes, s)
	f.mu.Unlock()
}

// sticky reports whether the step for n must be answered again however often
// the CLI retries: a quota error or a hang is the point of the test.
func (f *Model) sticky(n int) bool {
	step, _ := f.flat(n)
	return step.Quota || step.Hang > 0
}

// flat returns the step at position n of the script with its repeats.
func (f *Model) flat(n int) (Step, int) {
	type entry struct {
		step Step
		idx  int
	}
	var flat []entry
	for i, st := range f.sc.Steps {
		rep := st.Repeat
		if rep <= 0 {
			rep = 1
		}
		for range rep {
			flat = append(flat, entry{st, i})
		}
	}
	if n < 0 || n >= len(flat) {
		return Step{Text: "end of script"}, -1
	}
	return flat[n].step, flat[n].idx
}

// pick chooses the step for a request that already carries n tool results.
func (f *Model) pick(n int) (Step, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	// A CLI that ignores a tool call answers with the same history again. Move
	// on after three identical requests so one stuck step cannot hide the rest.
	if n == f.lastN {
		f.sameN++
	} else {
		f.sameN = 0
		f.lastN = n
	}
	if f.sameN >= 3 && !f.sticky(n) {
		n += f.sameN / 3
	}
	f.turns = n
	step, idx := f.flat(n)
	if idx >= 0 {
		f.steps[idx]++
	}
	return step, idx
}

func (f *Model) recordTools(names []string, refs []toolRef) {
	f.mu.Lock()
	f.tools = names
	f.refs = refs
	for _, n := range names {
		f.allTools[n] = true
	}
	f.mu.Unlock()
}

// resolve maps a wanted tool to the name and namespace the CLI really exposes.
func (f *Model) resolve(want string) (toolRef, bool) {
	f.mu.Lock()
	refs := append([]toolRef(nil), f.refs...)
	f.mu.Unlock()
	for _, r := range refs {
		if r.Name == want {
			return r, true
		}
	}
	for _, r := range refs {
		if r.Namespace != "" && r.Namespace+"__"+r.Name == want {
			return r, true
		}
	}
	for _, r := range refs {
		if strings.HasSuffix(r.Name, "__"+want) || strings.HasSuffix(r.Name, "_"+want) {
			return r, true
		}
	}
	return toolRef{Name: want}, false
}

// quotaAnthropic answers a quota error the way a provider does.
func (f *Model) quotaAnthropic(w http.ResponseWriter) {
	f.mu.Lock()
	style := f.sc.QuotaStyle
	f.mu.Unlock()
	switch style {
	case "403":
		WriteJSON(w, http.StatusForbidden, map[string]any{
			"type":  "error",
			"error": map[string]any{"type": "permission_error", "message": "fake quota: your usage limit is reached"},
		})
	case "usage-limit":
		w.Header().Set("retry-after", "0")
		WriteJSON(w, http.StatusTooManyRequests, map[string]any{
			"type":  "error",
			"error": map[string]any{"type": "rate_limit_error", "message": "Claude AI usage limit reached|1893456000"},
		})
	default:
		w.Header().Set("retry-after", "0")
		WriteJSON(w, http.StatusTooManyRequests, map[string]any{
			"type":  "error",
			"error": map[string]any{"type": "rate_limit_error", "message": "fake quota: usage limit reached"},
		})
	}
}

func (f *Model) quotaResponses(w http.ResponseWriter) {
	f.mu.Lock()
	style := f.sc.QuotaStyle
	f.mu.Unlock()
	status := http.StatusTooManyRequests
	if style == "403" {
		status = http.StatusForbidden
	}
	w.Header().Set("retry-after", "0")
	WriteJSON(w, status, map[string]any{
		"error": map[string]any{"message": "fake quota: usage limit reached", "type": "usage_limit_reached", "code": "usage_limit_reached"},
	})
}

// ---------------------------------------------------------------- Anthropic

type anthropicRequest struct {
	Model  string `json:"model"`
	Stream bool   `json:"stream"`
	Tools  []struct {
		Name string `json:"name"`
	} `json:"tools"`
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
}

func (f *Model) anthropic(w http.ResponseWriter, body []byte) {
	var req anthropicRequest
	if err := json.Unmarshal(body, &req); err != nil {
		WriteJSON(w, http.StatusBadRequest, map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error", "message": "bad json"}})
		return
	}
	names := make([]string, 0, len(req.Tools))
	refs := make([]toolRef, 0, len(req.Tools))
	for _, t := range req.Tools {
		names = append(names, t.Name)
		refs = append(refs, toolRef{Name: t.Name})
	}
	f.recordTools(names, refs)

	turns := 0
	for _, m := range req.Messages {
		var blocks []struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(m.Content, &blocks) == nil {
			for _, b := range blocks {
				if b.Type == "tool_result" {
					turns++
				}
			}
		}
	}
	step, _ := f.pick(turns)
	if len(req.Tools) == 0 && step.Tool != "" {
		step = Step{Text: "ok"} // side request of the CLI (titles, summaries)
	}
	if step.Hang > 0 {
		time.Sleep(step.Hang)
	}
	if step.Quota {
		WriteJSON(w, http.StatusTooManyRequests, map[string]any{
			"type":  "error",
			"error": map[string]any{"type": "rate_limit_error", "message": "fake quota: usage limit reached"},
		})
		return
	}

	model := req.Model
	if model == "" {
		model = ModelID
	}
	var content []map[string]any
	if step.Text != "" {
		content = append(content, map[string]any{"type": "text", "text": step.Text})
	}
	stop := "end_turn"
	if step.Tool != "" || step.ToolExact != "" {
		ref, ok := f.resolve(step.Tool)
		if step.ToolExact != "" {
			ref, ok = toolRef{Name: step.ToolExact}, true
		}
		if !ok {
			f.note("tool not exposed: " + step.Tool)
		}
		name := ref.Name
		args := step.Args
		if args == nil {
			args = map[string]any{}
		}
		content = append(content, map[string]any{"type": "tool_use", "id": fmt.Sprintf("toolu_%d", turns+1), "name": name, "input": args})
		stop = "tool_use"
	}
	if len(content) == 0 {
		content = append(content, map[string]any{"type": "text", "text": ""})
	}

	if !req.Stream {
		WriteJSON(w, http.StatusOK, map[string]any{
			"id": "msg_fake", "type": "message", "role": "assistant", "model": model,
			"content": content, "stop_reason": stop, "stop_sequence": nil,
			"usage": map[string]any{"input_tokens": 10, "output_tokens": 10},
		})
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	fl, _ := w.(http.Flusher)
	send := func(event string, data any) {
		b, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		if fl != nil {
			fl.Flush()
		}
	}
	send("message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id": "msg_fake", "type": "message", "role": "assistant", "model": model,
			"content": []any{}, "stop_reason": nil, "stop_sequence": nil,
			"usage": map[string]any{"input_tokens": 10, "output_tokens": 0},
		},
	})
	for i, block := range content {
		switch block["type"] {
		case "text":
			send("content_block_start", map[string]any{"type": "content_block_start", "index": i, "content_block": map[string]any{"type": "text", "text": ""}})
			send("content_block_delta", map[string]any{"type": "content_block_delta", "index": i, "delta": map[string]any{"type": "text_delta", "text": block["text"]}})
			send("content_block_stop", map[string]any{"type": "content_block_stop", "index": i})
		case "tool_use":
			args, _ := json.Marshal(block["input"])
			send("content_block_start", map[string]any{"type": "content_block_start", "index": i, "content_block": map[string]any{"type": "tool_use", "id": block["id"], "name": block["name"], "input": map[string]any{}}})
			send("content_block_delta", map[string]any{"type": "content_block_delta", "index": i, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(args)}})
			send("content_block_stop", map[string]any{"type": "content_block_stop", "index": i})
		}
	}
	send("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 10}})
	send("message_stop", map[string]any{"type": "message_stop"})
}

// ---------------------------------------------------------------- Responses

type respTool struct {
	Type     string `json:"type"`
	Name     string `json:"name"`
	Function *struct {
		Name string `json:"name"`
	} `json:"function"`
	Tools []respTool `json:"tools"`
}

type responsesRequest struct {
	Model  string     `json:"model"`
	Stream bool       `json:"stream"`
	Tools  []respTool `json:"tools"`
	Input  []struct {
		Type string `json:"type"`
	} `json:"input"`
}

// toolRef is one callable tool and the namespace it belongs to, if any.
type toolRef struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace,omitempty"`
}

// flatten lists every callable tool of a request, including the tools nested
// in the namespaces Codex uses for MCP servers.
func flatten(tools []respTool, namespace string, out *[]toolRef, names *[]string) {
	for _, t := range tools {
		name := t.Name
		if name == "" && t.Function != nil {
			name = t.Function.Name
		}
		if name == "" && t.Type != "" && t.Type != "function" && t.Type != "namespace" {
			name = t.Type
		}
		if name == "" {
			continue
		}
		if t.Type == "namespace" {
			*names = append(*names, name)
			flatten(t.Tools, name, out, names)
			continue
		}
		*out = append(*out, toolRef{Name: name, Namespace: namespace})
		if namespace != "" {
			*names = append(*names, namespace+"__"+name)
		}
		*names = append(*names, name)
		if len(t.Tools) > 0 {
			flatten(t.Tools, name, out, names)
		}
	}
}

func (f *Model) responses(w http.ResponseWriter, body []byte) {
	var req responsesRequest
	if err := json.Unmarshal(body, &req); err != nil {
		WriteJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]any{"message": "bad json", "type": "invalid_request_error"}})
		return
	}
	names := []string{}
	refs := []toolRef{}
	flatten(req.Tools, "", &refs, &names)
	f.recordTools(names, refs)

	turns := 0
	for _, item := range req.Input {
		if item.Type == "function_call_output" || item.Type == "custom_tool_call_output" {
			turns++
		}
	}
	step, _ := f.pick(turns)
	if len(names) == 0 && step.Tool != "" {
		step = Step{Text: "ok"}
	}
	if step.Hang > 0 {
		time.Sleep(step.Hang)
	}
	if step.Quota {
		WriteJSON(w, http.StatusTooManyRequests, map[string]any{
			"error": map[string]any{"message": "fake quota: usage limit reached", "type": "usage_limit_reached", "code": "usage_limit_reached"},
		})
		return
	}
	model := req.Model
	if model == "" {
		model = ModelID
	}

	var items []map[string]any
	if step.Text != "" {
		items = append(items, map[string]any{
			"id": "msg_1", "type": "message", "role": "assistant", "status": "completed",
			"content": []map[string]any{{"type": "output_text", "text": step.Text, "annotations": []any{}}},
		})
	}
	if step.Tool != "" || step.ToolExact != "" {
		ref, ok := f.resolve(step.Tool)
		if step.ToolExact != "" {
			ref, ok = toolRef{Name: step.ToolExact}, true
		}
		if !ok {
			f.note("tool not exposed: " + step.Tool)
		}
		name := ref.Name
		args := step.Args
		if args == nil {
			args = map[string]any{}
		}
		raw, _ := json.Marshal(args)
		items = append(items, map[string]any{
			"id": "fc_1", "type": "function_call", "call_id": fmt.Sprintf("call_%d", turns+1),
			"name": name, "arguments": string(raw), "status": "completed",
		})
	}
	if len(items) == 0 {
		items = append(items, map[string]any{
			"id": "msg_1", "type": "message", "role": "assistant", "status": "completed",
			"content": []map[string]any{{"type": "output_text", "text": "", "annotations": []any{}}},
		})
	}

	response := map[string]any{
		"id": "resp_fake", "object": "response", "status": "completed", "model": model,
		"output": items,
		"usage": map[string]any{
			"input_tokens": 10, "input_tokens_details": map[string]any{"cached_tokens": 0},
			"output_tokens": 10, "output_tokens_details": map[string]any{"reasoning_tokens": 0},
			"total_tokens": 20,
		},
	}
	if !req.Stream {
		WriteJSON(w, http.StatusOK, response)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	fl, _ := w.(http.Flusher)
	send := func(event string, data any) {
		b, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		if fl != nil {
			fl.Flush()
		}
	}
	send("response.created", map[string]any{"type": "response.created", "response": map[string]any{
		"id": "resp_fake", "object": "response", "status": "in_progress", "model": model, "output": []any{},
	}})
	for i, item := range items {
		send("response.output_item.added", map[string]any{"type": "response.output_item.added", "output_index": i, "item": item})
		switch item["type"] {
		case "message":
			text := item["content"].([]map[string]any)[0]["text"]
			send("response.output_text.delta", map[string]any{
				"type": "response.output_text.delta", "item_id": item["id"], "output_index": i, "content_index": 0, "delta": text,
			})
			send("response.output_text.done", map[string]any{
				"type": "response.output_text.done", "item_id": item["id"], "output_index": i, "content_index": 0, "text": text,
			})
		case "function_call":
			send("response.function_call_arguments.done", map[string]any{
				"type": "response.function_call_arguments.done", "item_id": item["id"], "output_index": i, "arguments": item["arguments"],
			})
		}
		send("response.output_item.done", map[string]any{"type": "response.output_item.done", "output_index": i, "item": item})
	}
	send("response.completed", map[string]any{"type": "response.completed", "response": response})
}

// ------------------------------------------------------- chat completions

func (f *Model) chat(w http.ResponseWriter, body []byte) {
	var req struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
		Tools  []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
		Messages []struct {
			Role string `json:"role"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		WriteJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]any{"message": "bad json"}})
		return
	}
	names := []string{}
	refs := []toolRef{}
	for _, t := range req.Tools {
		names = append(names, t.Function.Name)
		refs = append(refs, toolRef{Name: t.Function.Name})
	}
	f.recordTools(names, refs)
	turns := 0
	for _, m := range req.Messages {
		if m.Role == "tool" {
			turns++
		}
	}
	step, _ := f.pick(turns)
	if step.Quota {
		WriteJSON(w, http.StatusTooManyRequests, map[string]any{"error": map[string]any{"message": "fake quota", "type": "rate_limit_error"}})
		return
	}
	msg := map[string]any{"role": "assistant", "content": step.Text}
	if step.Tool != "" || step.ToolExact != "" {
		name := step.ToolExact
		if name == "" {
			ref, _ := f.resolve(step.Tool)
			name = ref.Name
		}
		args, _ := json.Marshal(step.Args)
		msg["tool_calls"] = []map[string]any{{
			"id": fmt.Sprintf("call_%d", turns+1), "type": "function",
			"function": map[string]any{"name": name, "arguments": string(args)},
		}}
	}
	WriteJSON(w, http.StatusOK, map[string]any{
		"id": "chatcmpl_fake", "object": "chat.completion", "model": ModelID,
		"choices": []map[string]any{{"index": 0, "message": msg, "finish_reason": "stop"}},
		"usage":   map[string]any{"prompt_tokens": 10, "completion_tokens": 10, "total_tokens": 20},
	})
}

func WriteJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
