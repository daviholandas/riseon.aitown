package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

// step is what one run does: write files, then end with a receipt. The zero step of a CLI succeeds.
type step struct {
	files   map[string]string
	failure string // failure_kind
	stop    string // stop_reason
	retryAt int64
	running bool
	summary string
}

type seenRun struct {
	cli, model, role, prompt, id string
	tokenLimit                   int64
	hermes                       bool
	memoryMB                     int
}

// fakeAgents serves the API of docs/v2/agent-runtime.md and, for the Hermes choices, the old runner.
type fakeAgents struct {
	t          *testing.T
	workspaces string

	mu      sync.Mutex
	clis    map[string]*cliStatus
	plan    map[string][]step
	runs    []seenRun
	results map[string]result
	full    bool
	checks  []string
	// answer may give the step of a run from what it was asked.
	answer func(seenRun) *step
}

func newFakeAgents(t *testing.T, workspaces string) *fakeAgents {
	f := &fakeAgents{t: t, workspaces: workspaces, clis: map[string]*cliStatus{}, plan: map[string][]step{}, results: map[string]result{}}
	for _, cli := range runtimeCLIs {
		f.clis[cli] = &cliStatus{CLI: cli, Version: "1.0.0", Available: true, SignedIn: true, CheckOK: true, MaxRuns: 2,
			CheckedAt: utcNow().Add(-time.Hour)}
	}
	return f
}

// script adds the steps of the next runs of a CLI ("hermes" for the old runner).
func (f *fakeAgents) script(cli string, steps ...step) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.plan[cli] = append(f.plan[cli], steps...)
}

// end makes a run that was held succeed.
func (f *fakeAgents) end(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.results[id]
	out.State = "succeeded"
	f.results[id] = out
}

func (f *fakeAgents) seen() []seenRun {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.runs)
}

func (f *fakeAgents) set(cli string, change func(*cliStatus)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f.clis[cli])
}

func (f *fakeAgents) setFull(full bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.full = full
}

var fakeVendor = map[string]string{cliClaude: "anthropic", cliCodex: "openai", cliPi: "zai", cliAGY: "google"}

func (f *fakeAgents) serve(hermes bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.URL.Path == "/healthz" && !hermes:
			w.WriteHeader(200)
		case r.URL.Path == "/clis" && !hermes:
			list := []cliStatus{}
			for _, cli := range runtimeCLIs {
				list = append(list, *f.clis[cli])
			}
			reply(w, 200, map[string]any{"clis": list})
		case strings.HasSuffix(r.URL.Path, "/check") && !hermes:
			cli := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/clis/"), "/check")
			var req struct{ Model string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			f.checks = append(f.checks, cli+" "+req.Model)
			status := f.clis[cli]
			passed := req.Model != "broken-model"
			status.Models = append(status.Models, cliModelCheck{Model: req.Model, OK: passed, CheckedAt: utcNow(), Error: map[bool]string{false: "model refused"}[passed]})
			reply(w, 200, status)
		case r.URL.Path == "/models/test" && hermes:
			var req struct {
				Role   string       `json:"role"`
				Models []ModelEntry `json:"models"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			f.checks = append(f.checks, "hermes "+req.Role+" "+req.Models[0].Model)
			reply(w, 200, map[string]any{"results": []map[string]any{{"provider": req.Models[0].Provider, "model": req.Models[0].Model, "status": "ok"}}})
		case r.Method == "POST" && r.URL.Path == "/runs":
			f.start(w, r, hermes)
		case strings.HasSuffix(r.URL.Path, "/trace"):
			w.WriteHeader(404)
		default:
			id := strings.TrimPrefix(r.URL.Path, "/runs/")
			out, ok := f.results[id]
			if !ok {
				w.WriteHeader(404)
				return
			}
			if r.Method == "DELETE" {
				out.State = "stopped"
				f.results[id] = out
			}
			reply(w, 200, out)
		}
	}
}

const agentSpecOutput = `{"role":"architect-lead","summary":"Spec ready","spec_path":"specs/spec.md","spec_markdown":"Plan the change","acceptance_criteria":["Exercise the behavior"],"owner_questions":[],"readiness":{"goal":"ok","criteria":"ok","verification":"ok","access_and_data":"ok","dependencies":"ok","risks":"ok","size":"ok","checked":["AGENTS.md"],"questions":[]},"sensitive":false,"sensitive_reasons":[],"division_reason":"A tarefa é pequena e sequencial, então um agente resolve tudo."}`

func (f *fakeAgents) start(w http.ResponseWriter, r *http.Request, hermes bool) {
	var seen seenRun
	var out result
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if hermes {
		var req runRequest
		if err := decoder.Decode(&req); err != nil || len(req.Models) != 1 {
			f.t.Errorf("hermes run request: %v %+v", err, req.Models)
			w.WriteHeader(400)
			return
		}
		seen = seenRun{cli: cliHermes, model: req.Models[0].Model, role: req.Role, prompt: req.Prompt, id: req.ID, tokenLimit: req.TokenLimit, hermes: true}
		out.Provider = req.Models[0].Provider
	} else {
		var req agentRunRequest
		if err := decoder.Decode(&req); err != nil || req.TimeoutSeconds <= 0 || req.TokenLimit <= 0 {
			f.t.Errorf("agent run request: %v %+v", err, req)
			w.WriteHeader(400)
			return
		}
		seen = seenRun{cli: req.CLI, model: req.Model, role: req.Role, prompt: req.Prompt, id: req.ID, tokenLimit: req.TokenLimit, memoryMB: req.MemoryMB}
		out.Provider, out.CLI = fakeVendor[req.CLI], req.CLI
	}
	if _, started := f.results[seen.id]; started {
		f.t.Error("duplicate run")
		w.WriteHeader(409)
		return
	}
	if f.full && !hermes {
		w.WriteHeader(429)
		return
	}
	f.runs = append(f.runs, seen)
	var next step
	if queue := f.plan[seen.cli]; len(queue) > 0 {
		next, f.plan[seen.cli] = queue[0], queue[1:]
	} else if f.answer != nil {
		if s := f.answer(seen); s != nil {
			next = *s
		}
	}
	out.State, out.Model, out.UsageKnown, out.Input, out.Output = "succeeded", seen.model, true, 300, 50
	if out.Model == "" {
		out.Model = "default-model"
	}
	switch seen.role {
	case "lead":
		out.Summary = agentSpecOutput
	case "engineer":
		out.Summary = engineerOutput
		if next.files == nil && next.failure == "" && next.stop == "" && next.summary == "" {
			next.files = map[string]string{fmt.Sprintf("done-%s-%d.txt", seen.cli, len(f.runs)): "work\n"}
		}
	case "reviewer":
		out.Summary = `{"role":"reviewer","summary":"Reviewed the exact head","approved":true,"findings":[]}`
	}
	dir := filepath.Join(f.workspaces, seen.id, "repo")
	for name, body := range next.files {
		writeTest(f.t, dir, name, body)
	}
	if next.summary != "" {
		out.Summary = next.summary
	}
	if next.failure != "" || next.stop != "" {
		out.State, out.Summary = "failed", ""
		out.FailureKind, out.StopReason, out.RetryAt = next.failure, next.stop, next.retryAt
		if hermes && next.failure != "" {
			out.Exit = 2
		}
	}
	answer := out
	if next.running {
		out.State = "running"
		answer = out
	}
	f.results[seen.id] = out
	reply(w, 202, answer)
}

// agentFixture is a fixture with the agent runtime configured.
type agentFixture struct {
	*fixture
	agents        *fakeAgents
	hermesServer  *httptest.Server
	runtimeServer *httptest.Server
	cookie        *http.Cookie
}

func newAgentFixture(t *testing.T) *agentFixture {
	t.Helper()
	return withAgents(t, newFixture(t))
}

// withAgents configures the agent runtime on a fixture.
func withAgents(t *testing.T, base *fixture) *agentFixture {
	t.Helper()
	f := &agentFixture{fixture: base}
	f.agents = newFakeAgents(t, f.cfg.Workspaces)
	f.connectServers(t)
	previousWait := noRoomWait
	noRoomWait = 0
	t.Cleanup(func() { noRoomWait = previousWait })
	return f
}

func (f *agentFixture) connect() {
	client := func(server *httptest.Server) runner {
		return runner{&http.Client{Transport: rewriteHost{server.Client().Transport, server.URL}}}
	}
	f.s.runner, f.s.agentRuntime = client(f.hermesServer), client(f.runtimeServer)
}

// restart opens the saved state again, as after a crash or an update.
func (f *agentFixture) restart(t *testing.T) {
	t.Helper()
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	// The runtime is configured before New reads the state.
	f.start(t)
	f.connect()
	f.s.refreshCLIs(context.Background())
	f.cookie = loginFixture(t, f.fixture)
}

func (f *agentFixture) api(t *testing.T, method, path, body string, out any) int {
	t.Helper()
	w := httpFixture(f.fixture, method, path, body, f.cookie, true)
	if out != nil && w.Code < 300 {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatalf("%s %s: %v: %s", method, path, err, w.Body)
		}
	}
	return w.Code
}

func (f *agentFixture) detail(t *testing.T) board.Detail {
	t.Helper()
	var d board.Detail
	if code := f.api(t, "GET", "/api/v1/items/"+testRepo+"/12", "", &d); code != 200 {
		t.Fatalf("detail: %d", code)
	}
	return d
}

type payload struct {
	Enabled bool             `json:"enabled"`
	Warning string           `json:"warning"`
	CLIs    []cliView        `json:"clis"`
	Roles   []roleAgentsView `json:"roles"`
}

func (p payload) role(name string) roleAgentsView {
	for _, r := range p.Roles {
		if r.Role == name {
			return r
		}
	}
	return roleAgentsView{}
}

func (f *agentFixture) payload(t *testing.T) payload {
	t.Helper()
	var p payload
	if code := f.api(t, "GET", "/api/v1/clis", "", &p); code != 200 {
		t.Fatalf("clis: %d", code)
	}
	return p
}

func (f *agentFixture) choose(t *testing.T, role string, entries ...AgentEntry) {
	t.Helper()
	version := f.payload(t).role(role).Version
	body, _ := json.Marshal(map[string]any{"entries": entries, "version": version})
	if code := f.api(t, "PUT", "/api/v1/clis/roles/"+role, string(body), nil); code != 200 {
		t.Fatalf("choose %s: %d", role, code)
	}
}

// ticks runs the dispatcher a fixed number of times.
func (f *agentFixture) ticks(n int) {
	for range n {
		f.s.Tick(context.Background())
	}
}

func (f *agentFixture) ran(role string) []string {
	out := []string{}
	for _, run := range f.agents.seen() {
		if run.role == role {
			out = append(out, run.cli)
		}
	}
	return out
}

func (f *agentFixture) lastPrompt(role string) string {
	prompt := ""
	for _, run := range f.agents.seen() {
		if run.role == role {
			prompt = run.prompt
		}
	}
	return prompt
}

// branchFiles lists what the factory branch holds on the server.
func (f *agentFixture) branchFiles(t *testing.T) []string {
	t.Helper()
	cmd := exec.Command("git", "ls-tree", "-r", "--name-only", "refs/heads/factory/12")
	cmd.Dir = f.f.dir
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	return strings.Fields(string(out))
}

func (f *agentFixture) delivered() bool { return f.current("review") || f.current("pull-request") }

// connectServers starts the two fake servers of a fixture that was built without them.
func (f *agentFixture) connectServers(t *testing.T) {
	t.Helper()
	f.hermesServer = httptest.NewServer(f.agents.serve(true))
	f.runtimeServer = httptest.NewServer(f.agents.serve(false))
	t.Cleanup(f.hermesServer.Close)
	t.Cleanup(f.runtimeServer.Close)
	f.connect()
	f.s.refreshCLIs(context.Background())
	f.cookie = loginFixture(t, f.fixture)
}
