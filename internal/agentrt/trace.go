package agentrt

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"time"
	"unicode/utf8"
)

type traceStep struct {
	Seq          int    `json:"seq"`
	At           string `json:"at"`
	Kind         string `json:"kind"`
	Status       string `json:"status"`
	Title        string `json:"title"`
	Provider     string `json:"provider,omitempty"`
	Model        string `json:"model,omitempty"`
	Tool         string `json:"tool,omitempty"`
	Command      string `json:"command,omitempty"`
	Output       string `json:"output,omitempty"`
	InputTokens  *int64 `json:"input_tokens,omitempty"`
	OutputTokens *int64 `json:"output_tokens,omitempty"`
	Truncated    bool   `json:"truncated,omitempty"`
}
type tracePayload struct {
	Live        bool        `json:"live"`
	Available   bool        `json:"available"`
	Truncated   bool        `json:"truncated"`
	Steps       []traceStep `json:"steps"`
	Diagnostics string      `json:"diagnostics"`
}

func cleanField(s string, max int) (string, bool) {
	s = redactTraceSecrets(s)
	if len(s) <= max {
		return s, false
	}
	marker := "\n[... truncated ...]\n"
	n := (max - len(marker)) / 2
	head := s[:n]
	for !utf8.ValidString(head) {
		head = head[:len(head)-1]
	}
	tail := s[len(s)-n:]
	for !utf8.ValidString(tail) {
		tail = tail[1:]
	}
	return head + marker + tail, true
}
func (r *Runtime) addTrace(a *activeRun, e Event) {
	at := e.At
	if at.IsZero() {
		at = time.Now().UTC()
	}
	s := traceStep{At: at.UTC().Format(time.RFC3339Nano), Status: "ok", Provider: e.Provider, Model: e.Model, Tool: e.Tool}
	switch e.Kind {
	case EventModel:
		s.Kind = "model"
		s.Title = "Chamada ao modelo"
		s.InputTokens = &e.Usage.Input
		s.OutputTokens = &e.Usage.Output
	case EventText:
		s.Kind = "message"
		s.Title = "Mensagem do agente"
		s.Output = e.Text
	case EventToolCall:
		s.Kind = "tool"
		s.Title = "Ferramenta: " + e.Tool
		s.Status = "running"
		s.Command = e.Input
	case EventToolResult:
		s.Kind = "tool"
		s.Title = "Resultado da ferramenta"
		s.Output = e.Output
		if e.IsError {
			s.Status = "failed"
		}
	case EventRetry, EventRefused:
		s.Kind = "error"
		s.Title = "Falha do agente"
		s.Status = "failed"
		s.Output = e.Text
	default:
		s.Kind = "message"
		s.Title = "Aviso"
		s.Output = e.Text
	}
	s.Title, _ = cleanField(s.Title, 200)
	s.Provider, _ = cleanField(s.Provider, 200)
	s.Model, _ = cleanField(s.Model, 200)
	s.Tool, _ = cleanField(s.Tool, 200)
	var x, y bool
	s.Command, x = cleanField(s.Command, 8<<10)
	s.Output, y = cleanField(s.Output, 16<<10)
	s.Truncated = x || y
	a.trace.Steps = append(a.trace.Steps, s)
	if len(a.trace.Steps) > 500 {
		a.trace.Steps = append(a.trace.Steps[:100], a.trace.Steps[len(a.trace.Steps)-400:]...)
		a.trace.Truncated = true
	}
	for i := range a.trace.Steps {
		a.trace.Steps[i].Seq = i + 1
	}
}
func (r *Runtime) saveTrace(id string, t tracePayload) error {
	data, err := json.Marshal(t)
	if err != nil {
		return err
	}
	for len(data) > 2<<20 && len(t.Steps) > 2 {
		i := len(t.Steps) / 2
		t.Steps = append(t.Steps[:i], t.Steps[i+1:]...)
		t.Truncated = true
		for j := range t.Steps {
			t.Steps[j].Seq = j + 1
		}
		data, err = json.Marshal(t)
		if err != nil {
			return err
		}
	}
	if len(data) > 2<<20 {
		return errors.New("trace too large")
	}
	if err = writeAtomic(r.store.dir, filepath.Join(r.store.dir, id+".trace.json"), data); err != nil {
		return err
	}
	r.pruneTraces()
	return nil
}
func (r *Runtime) pruneTraces() {
	entries, err := os.ReadDir(r.store.dir)
	if err != nil {
		return
	}
	type item struct {
		path string
		size int64
		at   time.Time
	}
	var files []item
	var total int64
	for _, e := range entries {
		n := e.Name()
		if len(n) != 37 || n[26:] != ".trace.json" || !runIDPattern.MatchString(n[:26]) {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		files = append(files, item{filepath.Join(r.store.dir, n), info.Size(), info.ModTime()})
		total += info.Size()
	}
	sort.Slice(files, func(i, j int) bool { return files[i].at.Before(files[j].at) })
	for _, f := range files {
		if time.Since(f.at) > 30*24*time.Hour || total > 200<<20 {
			if os.Remove(f.path) == nil {
				total -= f.size
			}
		}
	}
}
func (r *Runtime) getTrace(w http.ResponseWriter, id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, err := r.store.load(id); err != nil {
		problem(w, 404, "run not found")
		return
	}
	if a := r.active[id]; a != nil {
		reply(w, 200, a.trace)
		return
	}
	b, err := os.ReadFile(filepath.Join(r.store.dir, id+".trace.json"))
	if err != nil || len(b) > 2<<20 {
		reply(w, 200, tracePayload{Steps: []traceStep{}})
		return
	}
	var t tracePayload
	if json.Unmarshal(b, &t) != nil {
		problem(w, 503, "trace unavailable")
		return
	}
	reply(w, 200, t)
}
