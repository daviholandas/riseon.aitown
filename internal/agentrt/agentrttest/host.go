// Package agentrttest has an in-memory agentrt.Host, so a connector is tested with a scripted CLI and no container.
package agentrttest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// Host runs Script as the CLI program. Script ends when the program would end; its return value is the exit code.
type Host struct {
	Script func(*CLI) int
	State  agentrt.LoginState

	mu       sync.Mutex
	launched []*CLI
}

// CLI is the program side of a scripted process.
type CLI struct {
	Spec agentrt.LaunchSpec
	Args []string
	// Stdin has the lines the connector wrote. It closes when the process is killed.
	Stdin <-chan []byte
	// Killed closes when the connector kills the process.
	Killed <-chan struct{}

	process *process
	ctx     context.Context
}

// Print writes one stdout line.
func (c *CLI) Print(line string) { c.PrintJSON(json.RawMessage(line)) }

// PrintJSON writes v as one stdout line.
func (c *CLI) PrintJSON(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	select {
	case c.process.lines <- data:
	case <-c.Killed:
	}
}

// MCP sends one MCP message to the sandbox tools, as the CLI would.
func (c *CLI) MCP(message string) json.RawMessage {
	return c.Spec.Handler(c.ctx, json.RawMessage(message))
}

// Launched returns the processes started so far.
func (h *Host) Launched() []*CLI {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]*CLI(nil), h.launched...)
}

// Login implements agentrt.Host.
func (h *Host) Login(context.Context) (agentrt.LoginState, error) { return h.State, nil }

// Launch implements agentrt.Host.
func (h *Host) Launch(ctx context.Context, spec agentrt.LaunchSpec) (agentrt.Process, error) {
	endpoint := map[agentrt.MCPTransport]string{
		agentrt.MCPStdio: "/run/agent/mcp/test.sock",
		agentrt.MCPHTTP:  "http://127.0.0.1:4100/mcp/test",
	}[spec.MCP]
	p := &process{
		endpoint: endpoint,
		stdin:    make(chan []byte, 256),
		lines:    make(chan []byte, 256),
		killed:   make(chan struct{}),
		done:     make(chan struct{}),
	}
	files := map[string][]byte{}
	for name, data := range spec.Files {
		files[name] = bytes.ReplaceAll(data, []byte("{{mcp}}"), []byte(endpoint))
	}
	spec.Files = files
	cli := &CLI{Spec: spec, Args: spec.Args(endpoint), Stdin: p.stdin, Killed: p.killed, process: p, ctx: context.WithoutCancel(ctx)}
	h.mu.Lock()
	h.launched = append(h.launched, cli)
	h.mu.Unlock()
	go func() {
		p.code = h.Script(cli)
		close(p.lines)
		close(p.done)
	}()
	return p, nil
}

type process struct {
	endpoint string
	lines    chan []byte
	killed   chan struct{}
	done     chan struct{}
	code     int

	mu    sync.Mutex
	stdin chan []byte
	dead  bool
}

func (p *process) MCPEndpoint() string   { return p.endpoint }
func (p *process) WorkDir() string       { return "/run/agent/work/test" }
func (p *process) Lines() <-chan []byte  { return p.lines }
func (p *process) Stderr() string        { return "" }
func (p *process) Done() <-chan struct{} { return p.done }

func (p *process) ExitCode() int {
	<-p.done
	return p.code
}

func (p *process) WriteLine(line []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.dead {
		return errors.New("process ended")
	}
	select {
	case p.stdin <- append([]byte(nil), line...):
		return nil
	case <-p.done:
		return errors.New("process ended")
	}
}

func (p *process) Kill() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.dead {
		p.dead = true
		close(p.killed)
		close(p.stdin)
	}
}
