package agents

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// host starts the CLI with docker exec, as agent-host does inside the real images.
type host struct {
	t         *testing.T
	container *container
	program   []string
	// files are written to the directory of the run before the CLI starts.
	files map[string]string

	mu     sync.Mutex
	stdout []string // everything every process printed
}

func (h *host) printed() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.stdout)
}

func (h *host) Login(context.Context) (agentrt.LoginState, error) {
	return agentrt.LoginState{SignedIn: true}, nil
}

func (h *host) Launch(ctx context.Context, spec agentrt.LaunchSpec) (agentrt.Process, error) {
	id := randomHex()
	p := &process{container: h.container, dir: runs + "/" + id, lines: make(chan []byte, 256), done: make(chan struct{})}
	if _, err := h.container.sh("", `mkdir -p "$1" && chmod 700 "$1"`, p.dir); err != nil {
		return nil, err
	}
	for name, content := range h.files {
		h.container.write(p.dir+"/"+name, content)
	}
	if spec.MCP == agentrt.MCPStdio {
		listener, err := net.Listen("unix", h.container.shared+"/"+id)
		if err != nil {
			return nil, err
		}
		if err := os.Chmod(h.container.shared+"/"+id, 0o777); err != nil {
			return nil, err
		}
		h.t.Cleanup(func() { _ = listener.Close() })
		p.listener, p.endpoint = listener, mount+"/"+id
		go serveMCP(context.WithoutCancel(ctx), listener, spec.Handler)
	}
	// As agent-host does, the files of the connector get the endpoint of the run.
	for name, content := range spec.Files {
		h.container.write(p.dir+"/"+name, strings.ReplaceAll(string(content), "{{mcp}}", p.endpoint))
	}
	// The process leads its own group, so Kill ends everything it started.
	args := []string{"exec", "-i", "-w", p.dir}
	if h.program[0] == "pi" {
		for name, value := range imageEnv(h.t, agentrt.Pi) {
			args = append(args, "-e", name+"="+strings.ReplaceAll(value, "{{work_dir}}", p.dir))
		}
	}
	args = append(args, h.container.name, "setsid", "-w", "sh", "-c", `echo $$ > "$0.pid"; exec "$@"`, p.dir)
	args = append(append(args, h.program...), spec.Args(p.endpoint)...)
	p.cmd = exec.Command("docker", args...)
	stdin, err := p.cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := p.cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	p.cmd.Stderr = &p.stderr
	p.stdin = stdin
	if err := p.cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		reader := bufio.NewReader(stdout)
		for {
			line, err := reader.ReadBytes('\n')
			if len(line) > 1 {
				h.mu.Lock()
				h.stdout = append(h.stdout, string(line))
				h.mu.Unlock()
				p.lines <- line[:len(line)-1]
			}
			if err != nil {
				break
			}
		}
		_ = p.cmd.Wait()
		p.remove()
		close(p.lines)
		close(p.done)
	}()
	h.t.Cleanup(p.Kill)
	return p, nil
}

// imageEnv is the environment agent-host gives the CLI, from the agent.json of its image.
func imageEnv(t *testing.T, cli agentrt.CLI) map[string]string {
	t.Helper()
	data, err := os.ReadFile("../../../nodes/bright/agents/clis/" + string(cli) + "/agent.json")
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Env map[string]string `json:"env"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	return config.Env
}

// serveMCP answers the bridge of one run. Each message has its goroutine, so a cancellation reaches a running call.
func serveMCP(ctx context.Context, listener net.Listener, handle agentrt.MCPHandler) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			defer conn.Close()
			var write sync.Mutex
			var calls sync.WaitGroup
			defer calls.Wait()
			scanner := bufio.NewScanner(conn)
			scanner.Buffer(nil, 16<<20)
			for scanner.Scan() {
				message := json.RawMessage(slices.Clone(scanner.Bytes()))
				calls.Go(func() {
					if reply := handle(ctx, message); reply != nil {
						write.Lock()
						defer write.Unlock()
						_, _ = conn.Write(append(reply, '\n'))
					}
				})
			}
		}()
	}
}

type process struct {
	container *container
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	listener  net.Listener
	endpoint  string
	dir       string
	lines     chan []byte
	done      chan struct{}
	stderr    tail
	kill      sync.Once
}

// tail keeps the end of stderr.
type tail struct {
	mu   sync.Mutex
	data []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.data = append(t.data, p...)
	if len(t.data) > 8<<10 {
		t.data = t.data[len(t.data)-8<<10:]
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.data)
}

func (p *process) MCPEndpoint() string { return p.endpoint }
func (p *process) WorkDir() string     { return p.dir }

func (p *process) WriteLine(line []byte) error {
	_, err := fmt.Fprintf(p.stdin, "%s\n", line)
	return err
}

func (p *process) Lines() <-chan []byte  { return p.lines }
func (p *process) Stderr() string        { return p.stderr.String() }
func (p *process) Done() <-chan struct{} { return p.done }

func (p *process) ExitCode() int {
	<-p.done
	return p.cmd.ProcessState.ExitCode()
}

func (p *process) Kill() {
	p.kill.Do(func() {
		_, _ = p.container.sh("", `kill -KILL -"$(cat "$1.pid")" 2>/dev/null; true`, p.dir)
		_ = p.stdin.Close()
	})
}

// remove deletes the directory of the run, as the host does when the process ends.
func (p *process) remove() {
	_, _ = p.container.sh("", `rm -rf "$1" "$1.pid"`, p.dir)
	if p.listener != nil {
		_ = p.listener.Close()
	}
}
