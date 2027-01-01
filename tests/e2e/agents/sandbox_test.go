package agents

import (
	"context"
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"sync"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// workspace is where the project is, in the sandbox.
const workspace = "/tmp/work"

// sandbox gives the sandbox tools over a container. It stands for the broker: it only has to run commands and stop
// them, not to isolate them.
type sandbox struct {
	container *container

	mu      sync.Mutex
	calls   []string // name and arguments of every call
	results []string
	running map[string]context.CancelFunc
}

func newSandbox(c *container) *sandbox {
	return &sandbox{container: c, running: map[string]context.CancelFunc{}}
}

func (s *sandbox) List() []agentrt.Tool {
	tool := func(name, description string, fields ...string) agentrt.Tool {
		properties := map[string]any{}
		for _, field := range fields {
			properties[field] = map[string]string{"type": "string"}
		}
		schema, _ := json.Marshal(map[string]any{"type": "object", "properties": properties, "required": fields, "additionalProperties": false})
		return agentrt.Tool{Name: name, Description: description, InputSchema: schema}
	}
	return []agentrt.Tool{
		tool("sandbox_read_file", "Read a file of the project", "path"),
		tool("sandbox_write_file", "Write a file of the project", "path", "content"),
		tool("sandbox_list_dir", "List a directory of the project", "path"),
		tool("sandbox_run_command", "Run a command in the project", "command"),
	}
}

func (s *sandbox) Call(ctx context.Context, id, name string, args json.RawMessage) agentrt.ToolResult {
	var in struct{ Path, Content, Command string }
	_ = json.Unmarshal(args, &in)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.mu.Lock()
	s.calls = append(s.calls, name+" "+string(args))
	s.running[id] = cancel
	s.mu.Unlock()

	// Each command leads a process group that Cancel can kill.
	pid := "/tmp/call-" + id
	var script, stdin, arg string
	switch name {
	case "sandbox_read_file":
		script, arg = `cat -- "$1"`, in.Path
	case "sandbox_write_file":
		script, arg, stdin = `cat > "$1" && echo written`, in.Path, in.Content
	case "sandbox_list_dir":
		script, arg = `ls -la -- "$1"/`, in.Path
	case "sandbox_run_command":
		script, arg = `sh -c "$1" 2>&1`, in.Command
	}
	cmd := exec.CommandContext(ctx, "docker", "exec", "-i", "-w", workspace, s.container.name,
		"setsid", "-w", "sh", "-c", `echo $$ > "$0"; `+script, pid, arg)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		_, _ = s.container.sh("", `kill -KILL -"$(cat "$1")" 2>/dev/null; true`, pid)
	}
	result := agentrt.ToolResult{Text: string(out), IsError: err != nil || script == ""}
	s.mu.Lock()
	delete(s.running, id)
	s.results = append(s.results, result.Text)
	s.mu.Unlock()
	return result
}

func (s *sandbox) Cancel(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cancel := s.running[id]; cancel != nil {
		cancel()
	}
}

func (s *sandbox) CancelAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, cancel := range s.running {
		cancel()
	}
}

func (s *sandbox) seen() (calls, results []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls), slices.Clone(s.results)
}
