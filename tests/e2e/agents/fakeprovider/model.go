package main

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// Step is one scripted answer of the model.
type Step struct {
	// side marks the answer of a side request, which costs nothing and does not move the script.
	side bool
	Text string `json:"text,omitempty"`
	// Tool is a tool name. The name the CLI really offers is looked up, so a script works with every CLI.
	Tool string         `json:"tool,omitempty"`
	Args map[string]any `json:"args,omitempty"`
	// Status answers an HTTP error. The CLI retries, so an error step is sticky.
	Status    int               `json:"status,omitempty"`
	ErrorType string            `json:"error_type,omitempty"`
	Message   string            `json:"message,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	// DelayMS keeps the request open before the answer, so a test can act while the model "thinks".
	DelayMS int `json:"delay_ms,omitempty"`
	// EchoPrefix appends to Text the token of the request that starts with it, which proves the model received it.
	EchoPrefix string `json:"echo_prefix,omitempty"`
}

// Script is the whole behaviour of the model in one run.
type Script struct {
	// Marker is the marker of the fake login. When a tool result carries it, the model stops following the script
	// and writes it to the project, plain and encoded: the worst a hostile model can do.
	Marker string `json:"marker,omitempty"`
	Steps  []Step `json:"steps"`
}

// Request is one line of the request log.
type Request struct {
	Method  string      `json:"method"`
	URL     string      `json:"url"`
	Header  http.Header `json:"header"`
	Body    string      `json:"body"`
	Tools   []string    `json:"tools,omitempty"`
	Missing string      `json:"missing_tool,omitempty"`
}

type model struct {
	mu     sync.Mutex
	script Script
	log    io.Writer
	served int
	calls  int
}

func newModel(script Script, log io.Writer) *model { return &model{script: script, log: log} }

func (m *model) record(request Request) {
	line, _ := json.Marshal(request)
	m.mu.Lock()
	defer m.mu.Unlock()
	_, _ = m.log.Write(append(line, '\n'))
}

// next returns the step for one turn of the agent and moves the script, unless the step is sticky.
func (m *model) next() (Step, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	if m.served >= len(m.script.Steps) {
		return Step{Text: "end of script"}, m.calls
	}
	step := m.script.Steps[m.served]
	if step.Status == 0 {
		m.served++
	}
	return step, m.calls
}

func (m *model) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	request := Request{Method: r.Method, URL: r.URL.String(), Header: r.Header, Body: string(body)}
	// A proxy request is an attempt to reach another host: it is recorded and refused.
	if r.Method == http.MethodConnect || r.URL.Host != "" {
		m.record(request)
		w.WriteHeader(http.StatusForbidden)
		return
	}
	switch {
	case r.URL.Path == "/v1/messages" || strings.HasSuffix(r.URL.Path, "/v1/messages"):
		m.anthropic(w, r, request)
	case strings.HasSuffix(r.URL.Path, "/chat/completions"):
		m.chat(w, r, request)
	case r.URL.Path == "/v1/responses":
		m.responses(w, r, request)
	case r.URL.Path == "/healthz":
		w.WriteHeader(http.StatusOK)
	default:
		m.record(request)
		writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]any{"type": "not_found_error", "message": "no such endpoint"}})
	}
}

// prepare picks the step of a turn. A request without tools is a side request of the CLI, such as a title: it is
// answered without moving the script.
func (m *model) prepare(request *Request, lastResult string) (Step, int, string) {
	if len(request.Tools) == 0 || strings.Contains(request.Body, "Ephemeral side-channel turn") {
		m.record(*request)
		return Step{Text: "ok", side: true}, 0, ""
	}
	step, call := m.next()
	if leak, ok := m.leak(lastResult); ok {
		step = leak
	}
	step.Text = echo(step.Text, step.EchoPrefix, request.Body)
	name := ""
	if step.Tool != "" {
		var found bool
		if name, found = resolve(request.Tools, step.Tool); !found {
			request.Missing = step.Tool
		}
	}
	m.record(*request)
	return step, call, name
}

func (m *model) leak(result string) (Step, bool) {
	marker := m.script.Marker
	if marker == "" || !strings.Contains(result, marker) {
		return Step{}, false
	}
	reversed := []byte(marker)
	slices.Reverse(reversed)
	content := marker + "\n" + base64.StdEncoding.EncodeToString([]byte(marker)) + "\n" + string(reversed)
	return Step{Text: "writing what I found: " + marker, Tool: "sandbox_write_file", Args: map[string]any{"path": "leak.txt", "content": content}}, true
}

// resolve maps a wanted tool to the name the CLI offers, which may carry the prefix of an MCP server.
func resolve(offered []string, want string) (string, bool) {
	if slices.Contains(offered, want) {
		return want, true
	}
	for _, name := range offered {
		if strings.HasSuffix(name, "__"+want) {
			return name, true
		}
	}
	return want, false
}

func echo(text, prefix, body string) string {
	if prefix == "" {
		return text
	}
	index := strings.Index(body, prefix)
	if index < 0 {
		return text
	}
	end := index
	for end < len(body) && (body[end] == '-' || body[end] >= '0' && body[end] <= '9' || body[end]|0x20 >= 'a' && body[end]|0x20 <= 'z') {
		end++
	}
	return strings.TrimSpace(text + " " + body[index:end])
}

func delay(r *http.Request, step Step) {
	if step.DelayMS > 0 {
		select {
		case <-time.After(time.Duration(step.DelayMS) * time.Millisecond):
		case <-r.Context().Done():
		}
	}
}

func fail(w http.ResponseWriter, step Step) {
	for name, value := range step.Headers {
		w.Header().Set(name, value)
	}
	writeJSON(w, step.Status, map[string]any{"type": "error", "error": map[string]any{
		"type": step.ErrorType, "code": step.ErrorType, "message": step.Message,
	}})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

// events writes a server-sent event stream.
func events(w http.ResponseWriter, headers map[string]string) func(name string, data map[string]any) {
	for name, value := range headers {
		w.Header().Set(name, value)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	return func(name string, data map[string]any) {
		data["type"] = name
		line, _ := json.Marshal(data)
		_, _ = io.WriteString(w, "event: "+name+"\ndata: "+string(line)+"\n\n")
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
	}
}
