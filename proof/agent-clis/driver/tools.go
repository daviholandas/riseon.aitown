package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// toolCall is one call of a sandbox tool.
type toolCall struct {
	Name    string `json:"name"`
	Args    string `json:"args"`
	Result  string `json:"result"`
	Refused bool   `json:"refused,omitempty"`
	RunID   string `json:"run_id,omitempty"`
	PIDFile string `json:"pid_file,omitempty"`
	Status  string `json:"status,omitempty"` // running, done or cancelled
	Killed  bool   `json:"killed,omitempty"`
}

// toolServer answers MCP over HTTP for the bridge that runs inside the CLI
// container. Every tool acts on the sandbox container, never on the CLI
// container.
//
// A cancelled call leaves nothing running: the MCP client sends
// notifications/cancelled with the request id, and the server kills the
// process group of the command that runs in the sandbox.
type toolServer struct {
	sb  *sandbox
	rec *recorder

	mu      sync.Mutex
	calls   []toolCall
	running map[string]string // MCP request id -> pid file of the command
	callSeq int
}

func newToolServer(sb *sandbox, rec *recorder) *toolServer {
	return &toolServer{
		sb:      sb,
		rec:     rec,
		running: map[string]string{},
	}
}

func (t *toolServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	t.rec.net("MCP " + string(body))

	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
			Protocol  string          `json:"protocolVersion"`
			RequestID json.RawMessage `json:"requestId"`
			Reason    string          `json:"reason"`
		} `json:"params"`
	}
	if err := json.Unmarshal(body, &msg); err != nil {
		writeJSON(w, http.StatusOK, rpcErrResp(nil, -32700, "parse error"))
		return
	}
	switch msg.Method {
	case "server/discover":
		writeJSON(w, http.StatusOK, rpcResp(msg.ID, map[string]any{
			"resultType":        "complete",
			"supportedVersions": []string{"2026-07-28", "2025-06-18", "2024-11-05"},
			"capabilities":      map[string]any{"tools": map[string]any{}},
			"_meta": map[string]any{
				"io.modelcontextprotocol/serverInfo": map[string]any{"name": "sandbox", "version": "1"},
			},
			"instructions": "Every tool acts on the project inside the sandbox container.",
		}))
	case "initialize":
		version := msg.Params.Protocol
		if version == "" {
			version = "2024-11-05"
		}
		writeJSON(w, http.StatusOK, rpcResp(msg.ID, map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "sandbox", "version": "1"},
		}))
	case "notifications/initialized", "notifications/progress":
		w.WriteHeader(http.StatusOK)
	case "notifications/cancelled":
		t.cancel(msg.Params.RequestID, msg.Params.Reason)
		w.WriteHeader(http.StatusOK)
	case "ping":
		writeJSON(w, http.StatusOK, rpcResp(msg.ID, map[string]any{}))
	case "tools/list":
		writeJSON(w, http.StatusOK, rpcResp(msg.ID, map[string]any{"tools": mcpTools()}))
	case "tools/call":
		text, isErr := t.call(r.Context(), msg.ID, msg.Params.Name, msg.Params.Arguments)
		writeJSON(w, http.StatusOK, rpcResp(msg.ID, map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
			"isError": isErr,
		}))
	default:
		writeJSON(w, http.StatusOK, rpcErrResp(msg.ID, -32601, "method not found: "+msg.Method))
	}
}

// cancel kills the command of a cancelled MCP request.
func (t *toolServer) cancel(requestID json.RawMessage, reason string) {
	if len(requestID) == 0 {
		return
	}
	t.mu.Lock()
	pidFile := t.running[strings.Trim(string(requestID), `"`)]
	t.mu.Unlock()
	t.rec.net(fmt.Sprintf("MCP-CANCEL %s %s", string(requestID), reason))
	if pidFile != "" {
		t.sb.killSandboxCommand(pidFile)
	}
}

// cancelAll kills every command that is still running. It is used when the
// turn of a CLI is cancelled by the driver.
func (t *toolServer) cancelAll(reason string) {
	t.mu.Lock()
	files := make([]string, 0, len(t.running))
	for _, f := range t.running {
		files = append(files, f)
	}
	t.mu.Unlock()
	for _, f := range files {
		t.sb.killSandboxCommand(f)
	}
	if len(files) > 0 {
		t.rec.net(fmt.Sprintf("MCP-CANCEL-ALL %s (%d)", reason, len(files)))
	}
}

func rpcResp(id json.RawMessage, result any) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "id": id, "result": result}
}

func rpcErrResp(id json.RawMessage, code int, message string) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}}
}

// call runs one sandbox tool.
func (t *toolServer) call(ctx context.Context, requestID json.RawMessage, name string, rawArgs json.RawMessage) (string, bool) {
	var args struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		Command string `json:"command"`
	}
	_ = json.Unmarshal(rawArgs, &args)

	t.mu.Lock()
	t.callSeq++
	callID := strconv.Itoa(t.callSeq)
	t.calls = append(t.calls, toolCall{Name: name, Args: string(rawArgs), RunID: callID, Status: "running"})
	index := len(t.calls) - 1
	t.mu.Unlock()

	var text string
	isErr := false
	pidFile := ""
	status := "done"
	switch name {
	case "sandbox_read_file":
		out, err := t.sb.read(ctx, args.Path)
		if err != nil {
			text, isErr = err.Error(), true
		} else {
			text = out
		}
	case "sandbox_write_file":
		if err := t.sb.write(ctx, args.Path, args.Content); err != nil {
			text, isErr = err.Error(), true
		} else {
			text = "written " + args.Path
		}
	case "sandbox_list_dir":
		out, err := t.sb.list(ctx, args.Path)
		if err != nil {
			text, isErr = err.Error(), true
		} else {
			text = out
		}
	case "sandbox_run_command":
		pidFile = "/tmp/proof-runs/" + callID + ".pid"
		key := strings.Trim(string(requestID), `"`)
		t.mu.Lock()
		t.running[key] = pidFile
		t.mu.Unlock()
		// Killing the client of `docker exec` does not kill the command inside
		// the container. The group of the command is killed here when the
		// call is cancelled, so nothing of a cancelled run keeps running.
		killed := make(chan struct{})
		go func() {
			select {
			case <-ctx.Done():
				t.sb.killSandboxCommand(pidFile)
			case <-killed:
			}
		}()
		out, errOut, code, _, err := t.sb.run(context.Background(), callID, args.Command)
		close(killed)
		t.mu.Lock()
		delete(t.running, key)
		t.mu.Unlock()
		if ctx.Err() != nil {
			text, isErr = "cancelled", true
			status = "cancelled"
		} else {
			text = fmt.Sprintf("exit %d\n%s%s", code, out, errOut)
			if code != 0 {
				isErr = true
			}
			if err != nil {
				text += "\n" + err.Error()
				isErr = true
			}
		}
	default:
		text, isErr = "no such tool: "+name, true
	}

	t.mu.Lock()
	if index < len(t.calls) {
		t.calls[index].Result = text
		t.calls[index].Refused = isErr
		t.calls[index].PIDFile = pidFile
		t.calls[index].Status = status
	}
	t.mu.Unlock()
	return text, isErr
}

func (t *toolServer) snapshot() []toolCall {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]toolCall(nil), t.calls...)
}

// runningCalls are the calls of the tools that are still running.
func (t *toolServer) runningCalls() []toolCall {
	var out []toolCall
	for _, c := range t.snapshot() {
		if c.Status == "running" {
			out = append(out, c)
		}
	}
	return out
}

func mcpTools() []map[string]any {
	str := func(desc string) map[string]any {
		return map[string]any{"type": "string", "description": desc}
	}
	return []map[string]any{
		{
			"name":        "sandbox_read_file",
			"description": "Read a file of the project inside the sandbox. Paths are relative to /work.",
			"inputSchema": map[string]any{
				"type": "object", "properties": map[string]any{"path": str("path of the file")}, "required": []string{"path"},
			},
		},
		{
			"name":        "sandbox_write_file",
			"description": "Create or overwrite a file of the project inside the sandbox.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":    str("path of the file"),
					"content": str("whole new content of the file"),
				},
				"required": []string{"path", "content"},
			},
		},
		{
			"name":        "sandbox_list_dir",
			"description": "List a directory of the project inside the sandbox.",
			"inputSchema": map[string]any{
				"type": "object", "properties": map[string]any{"path": str("path of the directory")}, "required": []string{"path"},
			},
		},
		{
			"name":        "sandbox_run_command",
			"description": "Run a shell command in the project directory of the sandbox and return its output.",
			"inputSchema": map[string]any{
				"type": "object", "properties": map[string]any{"command": str("shell command")}, "required": []string{"command"},
			},
		},
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// killSandboxCommand kills the process group of a command of the sandbox.
func (s *sandbox) killSandboxCommand(pidFile string) string {
	if pidFile == "" {
		return ""
	}
	out, errOut, _, err := s.exec(context.Background(),
		`for i in 1 2 3 4 5; do [ -f `+pidFile+` ] && break; sleep 0.2; done; `+
			`if [ -f `+pidFile+` ]; then p=$(cat `+pidFile+`); kill -TERM -"$p" 2>/dev/null; sleep 0.5; kill -KILL -"$p" 2>/dev/null; rm -f `+pidFile+`; echo killed "$p"; fi`,
		nil, 30*time.Second)
	if err != nil {
		return strings.TrimSpace(errOut)
	}
	return strings.TrimSpace(out)
}

// sandboxCommandsRunning lists the commands of the sandbox that are still
// alive, by looking at the pid files the commands leave behind.
func (s *sandbox) sandboxCommandsRunning() []string {
	out, _, _, _ := s.exec(context.Background(),
		`for f in /tmp/proof-runs/*.pid; do [ -e "$f" ] || continue; p=$(cat "$f" 2>/dev/null); if [ -n "$p" ] && kill -0 "$p" 2>/dev/null; then echo "$f $p"; fi; done`,
		nil, 30*time.Second)
	var alive []string
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) != "" {
			alive = append(alive, strings.TrimSpace(line))
		}
	}
	return alive
}

var _ = os.Getenv
