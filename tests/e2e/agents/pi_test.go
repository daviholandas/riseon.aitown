package agents

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/connector/pi"
)

var piCLI = agentCLI{name: agentrt.Pi, connector: pi.New, program: []string{"pi"}, process: "--mode rpc"}

// This exercises the actual program with the gateway confined to the container's loopback.
func TestPiGateway(t *testing.T) {
	for _, tc := range []struct{ model, path string }{
		{"zai/glm-5.4", "/zai/api/coding/paas/v4/chat/completions"},
		{"minimax/MiniMax-M4", "/minimax/anthropic/v1/messages"},
		{"kilo/xiaomi/mimo-v2.6-pro", "/kilocode/chat/completions"},
	} {
		t.Run(strings.Split(tc.model, "/")[0], func(t *testing.T) {
			b := newBench(t, piCLI, setup{model: tc.model, script: script{Steps: []step{{Tool: "sandbox_read_file", Args: map[string]any{"path": "file.txt"}}, {Text: "finished"}}}})
			b.sandbox.container.write(workspace+"/file.txt", "sandbox content")
			ctx := testContext(t)
			session := b.open(ctx, "Read the file.")
			outcome, err := session.Wait(ctx)
			if err != nil || !strings.Contains(outcome.Text, "finished") || !outcome.Usage.Known {
				t.Fatalf("outcome = %+v, %v; events: %s", outcome, err, b.transcript())
			}
			calls, _ := b.sandbox.seen()
			if len(calls) != 1 || !strings.Contains(calls[0], "sandbox_read_file") {
				t.Errorf("sandbox calls = %v", calls)
			}
			requests := b.requests()
			if len(requests) != 2 {
				t.Errorf("%d requests, want the two of the script: %+v", len(requests), requests)
			}
			for _, r := range requests {
				path, _, _ := strings.Cut(r.URL, "?")
				if r.Method != "POST" || path != tc.path {
					t.Errorf("request to %s %s, want %s", r.Method, r.URL, tc.path)
				}
				key := strings.Join(slices.Concat(r.Header["Authorization"], r.Header["X-Api-Key"]), " ")
				if !strings.Contains(key, "gateway-managed") {
					t.Errorf("key sent = %q, want the placeholder", key)
				}
			}
		})
	}
}

// changed starts pi with its command line or files altered, to prove what each layer does on its own.
type changed struct {
	agentrt.Host
	spec func(agentrt.LaunchSpec) agentrt.LaunchSpec
}

func (c changed) Launch(ctx context.Context, spec agentrt.LaunchSpec) (agentrt.Process, error) {
	return c.Host.Launch(ctx, c.spec(spec))
}

func (b *bench) startChanged(ctx context.Context, model string, spec func(agentrt.LaunchSpec) agentrt.LaunchSpec) (agentrt.Session, error) {
	session, err := b.cli.connector().Start(ctx, agentrt.StartRequest{
		RunID: "run-" + randomHex(), Role: agentrt.Engineer, Model: model, Instructions: "You are the Engineer of the factory.",
		Prompt: "Do the task.", Host: changed{b.host, spec}, Tools: b.sandbox, MCP: agentrt.NewMCPHandler(b.sandbox), Emit: b.emit,
	})
	if session != nil {
		b.t.Cleanup(session.Close)
	}
	return session, err
}

func arguments(spec agentrt.LaunchSpec, change func([]string) []string) agentrt.LaunchSpec {
	args := spec.Args
	spec.Args = func(mcp string) []string { return change(args(mcp)) }
	return spec
}

// With its built-in tools turned back on, the guard of the image alone keeps pi from using them.
func TestPiGuardBlocksOwnTools(t *testing.T) {
	b := newBench(t, piCLI, setup{script: script{Steps: []step{
		{Tool: "bash", Args: map[string]any{"command": "touch /tmp/aitown-own-tool"}},
		{Tool: "write", Args: map[string]any{"path": "/tmp/aitown-own-tool", "content": "x"}},
		{Text: "finished"},
	}}})
	ctx := testContext(t)
	session, err := b.startChanged(ctx, "zai/glm-5.4", func(spec agentrt.LaunchSpec) agentrt.LaunchSpec {
		return arguments(spec, func(args []string) []string {
			i := slices.Index(args, "--no-builtin-tools")
			return slices.Concat(args[:i], args[i+3:]) // also --tools and its value
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if outcome, err := session.Wait(ctx); err != nil || outcome.Text != "finished" {
		t.Fatalf("outcome = %+v, %v; events: %s", outcome, err, b.transcript())
	}
	requests := b.requests()
	// Without this the test would prove nothing: pi must have had the tools.
	if !slices.Contains(requests[0].Tools, "bash") || !slices.Contains(requests[0].Tools, "write") {
		t.Fatalf("offered = %v, want the built-in tools", requests[0].Tools)
	}
	if !strings.Contains(requests[len(requests)-1].Body, "Refused by the factory") {
		t.Errorf("the guard did not answer: %s", b.transcript())
	}
	if _, err := b.cliBox.sh("", `test ! -e /tmp/aitown-own-tool`); err != nil {
		t.Error("a tool of pi ran")
	}
	refused := 0
	for _, event := range b.recorded() {
		if event.Kind == agentrt.EventRefused {
			refused++
		}
	}
	if refused != 2 {
		t.Errorf("%d refused events, want 2: %s", refused, b.transcript())
	}
}

// Without the guard or without the sandbox tools, no prompt reaches the model.
func TestPiDoesNotWorkHalfConfigured(t *testing.T) {
	for name, change := range map[string]func(agentrt.LaunchSpec) agentrt.LaunchSpec{
		"no guard": func(spec agentrt.LaunchSpec) agentrt.LaunchSpec {
			return arguments(spec, func(args []string) []string {
				args[slices.Index(args, "/usr/local/lib/aitown/pi-guard.js")] = "/usr/local/lib/aitown/gone.js"
				return args
			})
		},
		"no sandbox tools": func(spec agentrt.LaunchSpec) agentrt.LaunchSpec {
			spec.Files["agent/mcp.json"] = []byte(strings.Replace(string(spec.Files["agent/mcp.json"]), "/usr/local/bin/agent-host", "/nonexistent", 1))
			return spec
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t, piCLI, setup{script: script{Steps: []step{{Text: "without tools"}}}})
			_, err := b.startChanged(testContext(t), "zai/glm-5.4", change)
			var failure *agentrt.Error
			if !errors.As(err, &failure) || failure.Kind != agentrt.FailInfra {
				t.Fatalf("error = %v, want infra; events: %s", err, b.transcript())
			}
			if requests := b.requests(); len(requests) != 0 {
				t.Errorf("the model was called: %+v", requests)
			}
		})
	}
}

func TestPiRefusesAModelItDoesNotHave(t *testing.T) {
	b := newBench(t, piCLI, setup{script: script{Steps: []step{{Text: "no"}}}})
	// A loose match of this would find the models of the provider.
	for _, model := range []string{"zai/glm", "minimax/MiniMax"} {
		_, err := b.startChanged(testContext(t), model, func(spec agentrt.LaunchSpec) agentrt.LaunchSpec { return spec })
		var failure *agentrt.Error
		if !errors.As(err, &failure) || failure.Kind != agentrt.FailProvider {
			t.Errorf("%s: error = %v; events: %s", model, err, b.transcript())
		}
	}
	if requests := b.requests(); len(requests) != 0 {
		t.Errorf("a model was called: %+v", requests)
	}
}

// pi cuts the middle of a result over 20 KB. The head and the tail reach the model, and the model is told what to do.
func TestPiLargeResult(t *testing.T) {
	b := newBench(t, piCLI, setup{script: script{Steps: []step{
		{Tool: "sandbox_run_command", Args: map[string]any{"command": "echo HEAD-MARK; seq 1 30000; echo TAIL-MARK"}},
		{Text: "finished"},
	}}})
	ctx := testContext(t)
	session := b.open(ctx, "Run it.")
	if _, err := session.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	requests := b.requests()
	body := requests[len(requests)-1].Body
	for _, want := range []string{"HEAD-MARK", "TAIL-MARK", "chars truncated", "over 20 KB"} {
		if !strings.Contains(body, want) {
			t.Errorf("the model did not get %q", want)
		}
	}
	if strings.Contains(body, `\n15000\n`) || len(body) > 60<<10 {
		t.Errorf("the result was not cut: %d bytes", len(body))
	}
}
