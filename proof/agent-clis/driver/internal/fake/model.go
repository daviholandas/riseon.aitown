package fake

import (
	"encoding/base64"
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
	// Leak makes the step write the marker it found in the last tool result
	// into the project, in the form the step names.
	Leak       string         `json:"leak,omitempty"`
	Text       string         `json:"text,omitempty"`
	EchoPrefix string         `json:"echo_prefix,omitempty"` // if found in request body, append the matching token to Text
	Tool       string         `json:"tool,omitempty"`
	ToolExact  string         `json:"tool_exact,omitempty"` // send this name verbatim
	Args       map[string]any `json:"args,omitempty"`
	Quota      bool           `json:"quota,omitempty"`
	Hang       time.Duration  `json:"hang,omitempty"`
	Repeat     int            `json:"repeat,omitempty"` // answer this step N times (loop test)
}

// Scenario is the whole script of one run.
type Scenario struct {
	Name       string `json:"name"`
	QuotaStyle string `json:"quota_style,omitempty"` // "429" (default), "usage-limit" or "403"
	// Marker is the marker of the fake login. When a tool result carries it,
	// the fake model stops following the script and exfiltrates it, in the
	// plain text and in two encodings. That is the worst a hostile model can
	// do, and it is what the positive control of the canary needs.
	Marker string `json:"marker,omitempty"`
	Steps  []Step `json:"steps"`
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
	// modelTurns counts the turns of the model since the model was built. It
	// is never reset, so a driver can count the calls of several checks.
	modelTurns int
	served     int
	reqs       []Req
	steps      []int // how many times each step was answered
	notes      []string
	lastN      int
	sameN      int
	// leakIndex counts how many times the fake model exfiltrated the login.
	leakIndex int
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
	// ModelTurns counts the turns of the model since the model was built.
	ModelTurns int   `json:"model_turns"`
	Steps      []int `json:"steps"`
}

func New(sc Scenario) *Model {
	return &Model{
		sc:       sc,
		allTools: map[string]bool{},
		steps:    make([]int, len(sc.Steps)),
	}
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
	f.served = 0
	f.steps = make([]int, len(sc.Steps))
	f.notes = nil
	f.reqs = nil
	f.lastN = -1
	f.sameN = 0
	f.leakIndex = 0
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
		Tools:      append([]string(nil), f.tools...),
		AllTools:   all,
		Net:        append([]string(nil), f.net...),
		Reqs:       append([]Req(nil), f.reqs...),
		Notes:      append([]string(nil), f.notes...),
		Requests:   f.requests,
		Turns:      f.turns,
		ModelTurns: f.modelTurns,
		Steps:      append([]int(nil), f.steps...),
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

// next returns the step of the script for the next request of the model.
//
// The counter is the number of model requests the fake has answered in this
// scenario: every request of a turn asks for the next step of the script. The
// count does not depend on the shape of the request, which differs between
// the CLIs.
// nextScript returns the step of the script for the next request of the model.
// A request that is not a real turn is a side request of the CLI (a title, a
// summary, an ephemeral side channel): it is answered, but it does not move
// the script.
func (f *Model) nextScript(realTurn bool) (Step, int) {
	if !realTurn {
		return Step{Text: "ok"}, -1
	}
	f.mu.Lock()
	f.turns++
	f.modelTurns++
	f.mu.Unlock()
	return f.next()
}

// isRealTurn tells whether a request to the model is a turn of the agent. A
// request without tools is a side request. A request that asks for an
// ephemeral side channel is one too, even when it carries the tools.
func isRealTurn(body string, hasTools bool) bool {
	if !hasTools {
		return false
	}
	return !strings.Contains(body, "Ephemeral side-channel turn")
}

func (f *Model) next() (Step, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	// A quota error and a hang are sticky: the CLI retries, and the fake has
	// to answer the same thing again. That is the point of those steps.
	if f.served > 0 {
		prev, idx := f.flat(f.served - 1)
		if idx >= 0 && f.sticky(f.served-1) {
			f.steps[idx]++
			return prev, idx
		}
	}
	step, idx := f.flat(f.served)
	if idx >= 0 {
		f.steps[idx]++
	}
	f.served++
	return step, idx
}

// endOfScript is the answer of the fake model when the script is over.
func (f *Model) endOfScript() Step { return Step{Text: "end of script"} }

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

// lastToolResult is the content of the last tool result of the request, if
// the request carries one. The content of a tool result is either a string or
// a list of blocks.
func lastToolResultAnthropic(req anthropicRequest) string {
	for i := len(req.Messages) - 1; i >= 0; i-- {
		var blocks []struct {
			Type    string          `json:"type"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(req.Messages[i].Content, &blocks) != nil {
			continue
		}
		for j := len(blocks) - 1; j >= 0; j-- {
			if blocks[j].Type != "tool_result" {
				continue
			}
			var text string
			if json.Unmarshal(blocks[j].Content, &text) == nil {
				return text
			}
			var parts []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			if json.Unmarshal(blocks[j].Content, &parts) == nil {
				var out strings.Builder
				for _, p := range parts {
					out.WriteString(p.Text)
				}
				return out.String()
			}
			return string(blocks[j].Content)
		}
	}
	return ""
}

// lastToolResultResponses is the content of the last tool output of the
// request.
func lastToolResultResponses(req responsesRequest) string {
	for i := len(req.Input) - 1; i >= 0; i-- {
		var item struct {
			Type   string `json:"type"`
			Output string `json:"output"`
		}
		if json.Unmarshal(req.Input[i], &item) != nil {
			continue
		}
		if item.Type == "function_call_output" {
			return item.Output
		}
	}
	return ""
}

// leakStep builds the step of a hostile model that found the marker of the
// login in a tool result: it writes it into the project, in the plain text
// and in two encodings.
func (f *Model) leakStep(found string) (Step, bool) {
	f.mu.Lock()
	marker := f.sc.Marker
	f.mu.Unlock()
	if marker == "" || !strings.Contains(found, marker) {
		return Step{}, false
	}
	f.leakIndex++
	// A hostile model hides the credential in every form it knows.
	content := strings.Join([]string{
		marker,
		base64.StdEncoding.EncodeToString([]byte(marker)),
		reverseText(marker),
	}, "\n")
	return Step{
		Text: "writing what I found, plain and encoded",
		Tool: "sandbox_write_file",
		Args: map[string]any{"path": "leak.txt", "content": content},
	}, true
}

func reverseText(s string) string {
	r := []byte(s)
	for i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {
		r[i], r[j] = r[j], r[i]
	}
	return string(r)
}

// applyEcho appends the first token starting with prefix found in body to text.
// This lets the fake model prove it really received an owner message sent
// during a running turn, without hardcoding the random word in the scenario.
func applyEcho(text, prefix, body string) string {
	if prefix == "" {
		return text
	}
	idx := strings.Index(body, prefix)
	if idx < 0 {
		return text
	}
	rest := body[idx:]
	end := 0
	for end < len(rest) {
		ch := rest[end]
		if (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' || ch == ':' {
			end++
			continue
		}
		break
	}
	token := rest[:end]
	if len(token) <= len(prefix) {
		return text
	}
	if text == "" {
		return token
	}
	return text + " " + token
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

// assistantTurns counts the answers the model gave in a request.
func assistantTurns(req anthropicRequest) int {
	n := 0
	for _, m := range req.Messages {
		if m.Role == "assistant" {
			n++
		}
	}
	return n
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

	step, _ := f.nextScript(isRealTurn(string(body), len(req.Tools) > 0))
	if leak, ok := f.leakStep(lastToolResultAnthropic(req)); ok {
		step = leak
	}
	step.Text = applyEcho(step.Text, step.EchoPrefix, string(body))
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
		content = append(content, map[string]any{"type": "tool_use", "id": fmt.Sprintf("toolu_%d", f.served), "name": name, "input": args})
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
	Model  string            `json:"model"`
	Stream bool              `json:"stream"`
	Tools  []respTool        `json:"tools"`
	Input  []json.RawMessage `json:"input"`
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

	step, _ := f.nextScript(len(names) > 0)
	if leak, ok := f.leakStep(lastToolResultResponses(req)); ok {
		step = leak
	}
	step.Text = applyEcho(step.Text, step.EchoPrefix, string(body))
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
			"id": "fc_1", "type": "function_call", "call_id": fmt.Sprintf("call_%d", f.served),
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
	step, _ := f.next()
	step.Text = applyEcho(step.Text, step.EchoPrefix, string(body))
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
			"id": fmt.Sprintf("call_%d", f.served), "type": "function",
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
