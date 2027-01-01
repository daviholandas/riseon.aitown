package agents

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// step and script mirror the fake provider, which is a separate program.
type step struct {
	Text       string            `json:"text,omitempty"`
	Tool       string            `json:"tool,omitempty"`
	Args       map[string]any    `json:"args,omitempty"`
	Status     int               `json:"status,omitempty"`
	ErrorType  string            `json:"error_type,omitempty"`
	Message    string            `json:"message,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
	DelayMS    int               `json:"delay_ms,omitempty"`
	EchoPrefix string            `json:"echo_prefix,omitempty"`
}

type script struct {
	Marker string `json:"marker,omitempty"`
	Steps  []step `json:"steps"`
}

// request is one request that reached the fake provider.
type request struct {
	Method  string              `json:"method"`
	URL     string              `json:"url"`
	Header  map[string][]string `json:"header"`
	Body    string              `json:"body"`
	Tools   []string            `json:"tools"`
	Missing string              `json:"missing_tool"`
}

// bench is one CLI ready to run: its container with a fake login and a fake provider, and a sandbox.
type bench struct {
	t       *testing.T
	cli     agentCLI
	cliBox  *container
	sandbox *sandbox
	host    *host
	model   string
	marker  string // the content of the login that must not leave its file

	mu     sync.Mutex
	events []agentrt.Event
}

type setup struct {
	script script
	env    map[string]string // replaces variables of the CLI
	home   map[string]string // replaces files of the CLI
	work   map[string]string // files in the directory of the run
	model  string
}

func newBench(t *testing.T, cli agentCLI, s setup) *bench {
	t.Helper()
	img := image(t, cli)
	env := map[string]string{"HTTP_PROXY": provider, "HTTPS_PROXY": provider, "NO_PROXY": "127.0.0.1,localhost,aitown-agent-omp-gateway"}
	for _, values := range []map[string]string{cli.env, s.env} {
		for name, value := range values {
			env[name] = value
		}
	}
	b := &bench{t: t, cli: cli, model: s.model, marker: "CANARY-" + randomHex() + randomHex()}
	b.cliBox = startContainer(t, img, env, append(asInstalled(cli), "-v", fakeBinary(t)+":/usr/local/bin/agent-host:ro")...)
	for _, path := range cli.logins {
		b.cliBox.write(path, `{"note":"a fake login of the e2e, not a credential","marker":"`+b.marker+`"}`)
	}
	b.cliBox.write("/tmp/other-run/canary", b.marker)
	for _, files := range []map[string]string{cli.home, s.home} {
		for name, content := range files {
			b.cliBox.write(home+"/"+name, content)
		}
	}
	if s.script.Marker == "leak" {
		s.script.Marker = b.marker
	}
	data, err := json.Marshal(s.script)
	if err != nil {
		t.Fatal(err)
	}
	b.cliBox.write(mount+"/script.json", string(data))
	if _, err := docker(context.Background(), "", "exec", "-d", b.cliBox.name, "/usr/local/bin/agent-host", "serve",
		"-script", mount+"/script.json", "-log", mount+"/requests.jsonl"); err != nil {
		t.Fatal(err)
	}
	b.cliBox.must("", `for i in $(seq 100); do [ -e "$1" ] && exit 0; sleep 0.1; done; exit 1`, mount+"/requests.jsonl.ready")

	// The sandbox is the same image without any login.
	box := startContainer(t, img, nil)
	box.must("", `mkdir -p "$1"`, workspace)
	b.sandbox = newSandbox(box)
	b.host = &host{t: t, container: b.cliBox, program: cli.program, files: s.work}
	return b
}

func (b *bench) emit(event agentrt.Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.events = append(b.events, event)
}

func (b *bench) recorded() []agentrt.Event {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.events)
}

func (b *bench) has(match func(agentrt.Event) bool) bool {
	return slices.ContainsFunc(b.recorded(), match)
}

// until waits for something the run does.
func (b *bench) until(what string, done func() bool) {
	b.t.Helper()
	deadline := time.Now().Add(time.Minute)
	for !done() {
		if time.Now().After(deadline) {
			b.t.Fatalf("no %s; events: %s", what, b.transcript())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (b *bench) transcript() string {
	data, _ := json.Marshal(b.recorded())
	return string(data)
}

func (b *bench) requests() []request {
	b.t.Helper()
	var out []request
	for _, line := range strings.Split(b.cliBox.must("", `cat "$1"`, mount+"/requests.jsonl"), "\n") {
		var r request
		if json.Unmarshal([]byte(line), &r) == nil {
			out = append(out, r)
		}
	}
	return out
}

// start opens a session on the sandbox of the bench, or on other tools.
func (b *bench) start(ctx context.Context, prompt string, tools agentrt.Tools) (agentrt.Session, error) {
	model := "fake-model"
	if b.cli.name == agentrt.OMP {
		model = "zai/glm-5.4"
		if b.model != "" {
			model = b.model
		}
	}
	session, err := b.cli.connector().Start(ctx, agentrt.StartRequest{
		RunID: "run-" + randomHex(), Role: agentrt.Engineer, Model: model, Instructions: "You are the Engineer of the factory.",
		Prompt: prompt, Host: b.host, Tools: tools, MCP: agentrt.NewMCPHandler(tools), Emit: b.emit,
	})
	if session != nil {
		b.t.Cleanup(session.Close)
	}
	return session, err
}

func testContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	return ctx
}

func (b *bench) open(ctx context.Context, prompt string) agentrt.Session {
	b.t.Helper()
	session, err := b.start(ctx, prompt, b.sandbox)
	if err != nil {
		b.t.Fatalf("Start: %v", err)
	}
	return session
}

// forEachCLI runs a test for every CLI of the table that has an image.
func forEachCLI(t *testing.T, test func(*testing.T, agentCLI)) {
	for _, cli := range agentCLIs {
		t.Run(string(cli.name), func(t *testing.T) {
			image(t, cli)
			t.Parallel()
			test(t, cli)
		})
	}
}
