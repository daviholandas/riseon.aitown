// Package hostclient implements the runtime side of the agent-host protocol.
package hostclient

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

const maxWireLine = 32 << 20

// Client connects to one CLI image's Unix socket.
type Client struct{ Socket string }

// New returns a host connected to socket on demand.
func New(socket string) *Client { return &Client{Socket: socket} }

func infra(message string) error { return &agentrt.Error{Kind: agentrt.FailInfra, Message: message} }

func (c *Client) dial(ctx context.Context) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", c.Socket)
	if err != nil {
		return nil, infra("agent host is unavailable")
	}
	return conn, nil
}

type message struct {
	Type    string            `json:"type"`
	RunID   string            `json:"run_id,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Files   map[string][]byte `json:"files,omitempty"`
	MCP     string            `json:"mcp,omitempty"`
	WorkDir string            `json:"work_dir,omitempty"`
	Conn    string            `json:"conn,omitempty"`
	Data    json.RawMessage   `json:"data,omitempty"`
	Code    int               `json:"code,omitempty"`
	Message string            `json:"message,omitempty"`
}

func scanner(conn net.Conn) *bufio.Scanner {
	s := bufio.NewScanner(conn)
	s.Buffer(make([]byte, 64<<10), maxWireLine)
	return s
}

func (c *Client) Launch(ctx context.Context, spec agentrt.LaunchSpec) (agentrt.Process, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	args := []string(nil)
	if spec.Args != nil {
		args = spec.Args("{{mcp}}")
	}
	req := message{Type: "start", RunID: spec.RunID, Args: args, Env: spec.Env, Files: spec.Files, MCP: string(spec.MCP)}
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		stop()
		conn.Close()
		return nil, infra("cannot start agent host process")
	}
	s := scanner(conn)
	if !s.Scan() {
		stop()
		conn.Close()
		return nil, infra("agent host disconnected before start")
	}
	var reply message
	if json.Unmarshal(s.Bytes(), &reply) != nil || reply.Type != "started" {
		stop()
		conn.Close()
		return nil, infra("agent host refused to start process")
	}
	if !stop() && ctx.Err() != nil {
		conn.Close()
		return nil, infra("agent host start cancelled")
	}
	queue, err := newLineQueue()
	if err != nil {
		conn.Close()
		return nil, infra("cannot buffer agent output")
	}
	pctx, cancel := context.WithCancel(context.Background())
	p := &process{conn: conn, scan: s, queue: queue, done: make(chan struct{}), endpoint: reply.MCP, workDir: reply.WorkDir, code: -1, handler: spec.Handler, ctx: pctx, cancel: cancel}
	go p.read()
	return p, nil
}

func (c *Client) Login(ctx context.Context) (agentrt.LoginState, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return agentrt.LoginState{}, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if json.NewEncoder(conn).Encode(message{Type: "login"}) != nil {
		return agentrt.LoginState{}, infra("agent host login query failed")
	}
	s := scanner(conn)
	if !s.Scan() {
		return agentrt.LoginState{}, infra("agent host login query failed")
	}
	var reply struct {
		Type string `json:"type"`
		agentrt.LoginState
	}
	if json.Unmarshal(s.Bytes(), &reply) != nil || reply.Type != "login" {
		return agentrt.LoginState{}, infra("agent host login query failed")
	}
	return reply.LoginState, nil
}

type process struct {
	conn                      net.Conn
	scan                      *bufio.Scanner
	writeMu                   sync.Mutex
	mu                        sync.Mutex
	queue                     *lineQueue
	done                      chan struct{}
	endpoint, workDir, stderr string
	code                      int
	handler                   agentrt.MCPHandler
	ctx                       context.Context
	cancel                    context.CancelFunc
	killOnce                  sync.Once
}

func (p *process) send(m message) error {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if err := json.NewEncoder(p.conn).Encode(m); err != nil {
		_ = p.conn.Close()
		return infra("agent host connection lost")
	}
	return nil
}
func (p *process) read() {
	defer func() { p.cancel(); _ = p.conn.Close(); p.queue.finish(); close(p.done) }()
	for p.scan.Scan() {
		var m message
		if json.Unmarshal(p.scan.Bytes(), &m) != nil {
			return
		}
		switch m.Type {
		case "stdout":
			var line string
			if json.Unmarshal(m.Data, &line) != nil {
				return
			}
			if p.queue.add([]byte(line)) != nil {
				return
			}
		case "stderr":
			var line string
			if json.Unmarshal(m.Data, &line) != nil {
				return
			}
			p.mu.Lock()
			p.stderr += line + "\n"
			if len(p.stderr) > 64<<10 {
				p.stderr = p.stderr[len(p.stderr)-(64<<10):]
			}
			p.mu.Unlock()
		case "mcp":
			if p.handler != nil {
				data := append(json.RawMessage(nil), m.Data...)
				go func(id string) {
					reply := p.handler(p.ctx, data)
					if reply != nil {
						_ = p.send(message{Type: "mcp", Conn: id, Data: reply})
					}
				}(m.Conn)
			}
		case "exit":
			p.mu.Lock()
			p.code = m.Code
			p.mu.Unlock()
			return
		case "error":
			return
		}
	}
}
func (p *process) MCPEndpoint() string   { return p.endpoint }
func (p *process) WorkDir() string       { return p.workDir }
func (p *process) Lines() <-chan []byte  { return p.queue.lines }
func (p *process) Done() <-chan struct{} { return p.done }
func (p *process) ExitCode() int         { p.mu.Lock(); defer p.mu.Unlock(); return p.code }
func (p *process) Stderr() string        { p.mu.Lock(); defer p.mu.Unlock(); return p.stderr }
func (p *process) WriteLine(line []byte) error {
	if strings.ContainsAny(string(line), "\r\n") {
		return errors.New("stdin must be one line")
	}
	data, err := json.Marshal(string(line))
	if err != nil {
		return fmt.Errorf("encode stdin: %w", err)
	}
	return p.send(message{Type: "stdin", Data: data})
}
func (p *process) Kill() {
	p.killOnce.Do(func() {
		go func() { _ = p.send(message{Type: "kill"}) }()
		go func() {
			select {
			case <-p.done:
			case <-time.After(2 * time.Second):
				_ = p.conn.Close()
				<-p.done
			}
			// Give a reader a moment to take the last lines, then release the file and the goroutine.
			time.AfterFunc(2*time.Second, p.queue.drop)
		}()
	})
}

var _ agentrt.Host = (*Client)(nil)
var _ agentrt.Process = (*process)(nil)
