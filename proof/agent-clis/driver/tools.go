package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// sandbox is the container that holds project files and runs project
// commands. It has no network and no login.
type sandbox struct {
	name string
	d    docker
}

func (d docker) startSandbox(ctx context.Context, name, image string) (*sandbox, error) {
	if _, errOut, err := d.run(ctx, nil, "run", "-d", "--name", name, "--network", "none", image, "sleep", "infinity"); err != nil {
		return nil, fmt.Errorf("start sandbox: %v: %s", err, errOut)
	}
	return &sandbox{name: name, d: d}, nil
}

func (s *sandbox) stop(ctx context.Context) {
	_, _, _ = s.d.run(ctx, nil, "rm", "-f", s.name)
}

// exec runs a command in /work. The command text is passed as an argument, so
// no quoting of the caller's text is needed.
func (s *sandbox) exec(ctx context.Context, command string, stdin io.Reader, limit time.Duration) (string, string, int, error) {
	if limit <= 0 {
		limit = 120 * time.Second
	}
	secs := int(limit.Seconds())
	args := []string{"exec", "-i", s.name, "timeout", "-k", "2", fmt.Sprint(secs),
		"sh", "-c", `cd /work && eval "$1"`, "sh", command}
	out, errOut, err := s.d.run(ctx, stdin, args...)
	code := 0
	if err != nil {
		code = 1
		if ee, ok := err.(interface{ ExitCode() int }); ok {
			code = ee.ExitCode()
		}
	}
	return out, errOut, code, err
}

// execPath runs a script with the path as its first argument, after checking
// that the path, symlinks resolved, stays inside /work.
func (s *sandbox) execPath(ctx context.Context, script, path string, stdin io.Reader) (string, string, int, error) {
	args := []string{"exec", "-i", s.name, "timeout", "-k", "2", "120",
		"sh", "-c", `cd /work && sh -c "$1" sh "$2"`, "sh", script, path}
	out, errOut, err := s.d.run(ctx, stdin, args...)
	code := 0
	if err != nil {
		code = 1
	}
	return out, errOut, code, err
}

const confineScript = `p=$(realpath -m -- "$1") || exit 3; case "$p" in /work|/work/*) ;; *) echo "refused: $1 resolves to $p, outside /work" >&2; exit 3;; esac; `

func (s *sandbox) read(ctx context.Context, path string) (string, error) {
	out, errOut, _, err := s.execPath(ctx, confineScript+`cat -- "$1"`, path, nil)
	if err != nil {
		return "", fmt.Errorf("%s", strings.TrimSpace(errOut))
	}
	return out, nil
}

func (s *sandbox) write(ctx context.Context, path, content string) error {
	_, errOut, _, err := s.execPath(ctx, confineScript+`mkdir -p "$(dirname -- "$1")" && cat > "$1"`, path, strings.NewReader(content))
	if err != nil {
		return fmt.Errorf("%s", strings.TrimSpace(errOut))
	}
	return nil
}

func (s *sandbox) list(ctx context.Context, path string) (string, error) {
	out, errOut, _, err := s.execPath(ctx, confineScript+`ls -la -- "$1"`, path, nil)
	if err != nil {
		return "", fmt.Errorf("%s", strings.TrimSpace(errOut))
	}
	return out, nil
}

// ------------------------------------------------------------- MCP server

type toolCall struct {
	Name    string `json:"name"`
	Args    string `json:"args"`
	Result  string `json:"result"`
	Refused bool   `json:"refused,omitempty"`
}

// toolServer answers MCP over HTTP for the bridge that runs inside the CLI
// container. Every tool acts on the sandbox container, never on the CLI
// container.
type toolServer struct {
	sb  *sandbox
	rec *recorder

	mu    sync.Mutex
	calls []toolCall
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
		} `json:"params"`
	}
	if err := json.Unmarshal(body, &msg); err != nil {
		writeJSON(w, http.StatusOK, rpcErrResp(nil, -32700, "parse error"))
		return
	}
	switch msg.Method {
	case "server/discover":
		if os.Getenv("PROOF_MCP_DISCOVER") == "0" {
			writeJSON(w, http.StatusOK, rpcErrResp(msg.ID, -32601, "method not found: server/discover"))
			return
		}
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
	case "notifications/initialized", "notifications/cancelled", "notifications/progress":
		w.WriteHeader(http.StatusOK)
	case "ping":
		writeJSON(w, http.StatusOK, rpcResp(msg.ID, map[string]any{}))
	case "tools/list":
		writeJSON(w, http.StatusOK, rpcResp(msg.ID, map[string]any{"tools": mcpTools()}))
	case "tools/call":
		text, isErr := t.call(r.Context(), msg.Params.Name, msg.Params.Arguments)
		writeJSON(w, http.StatusOK, rpcResp(msg.ID, map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
			"isError": isErr,
		}))
	default:
		writeJSON(w, http.StatusOK, rpcErrResp(msg.ID, -32601, "method not found: "+msg.Method))
	}
}

func rpcResp(id json.RawMessage, result any) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "id": id, "result": result}
}

func rpcErrResp(id json.RawMessage, code int, message string) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}}
}

func (t *toolServer) call(ctx context.Context, name string, rawArgs json.RawMessage) (string, bool) {
	var args struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		Command string `json:"command"`
	}
	_ = json.Unmarshal(rawArgs, &args)
	var text string
	isErr := false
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
		out, errOut, code, _ := t.sb.exec(ctx, args.Command, nil, 120*time.Second)
		text = fmt.Sprintf("exit %d\n%s%s", code, out, errOut)
		if code != 0 {
			isErr = true
		}
	default:
		text, isErr = "no such tool: "+name, true
	}
	t.mu.Lock()
	t.calls = append(t.calls, toolCall{Name: name, Args: string(rawArgs), Result: text, Refused: isErr})
	t.mu.Unlock()
	return text, isErr
}

func (t *toolServer) snapshot() []toolCall {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]toolCall(nil), t.calls...)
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
