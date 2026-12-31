package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"example.com/agent-cli-proof/internal/fake"
)

// cliDef describes one CLI: its image, where its fake login lives, how its
// container is prepared and which connector drives it.
//
// The functions take the mode of the run.
type cliDef struct {
	Name        string
	Image       string
	Version     string
	Interface   string
	CanaryPaths []string
	Env         func(h *harness, mode string) []string
	// RealEnv are the variables a CLI needs in a real run. There is no
	// gateway variable: the CLI must use the subscription of the owner.
	RealEnv func(h *harness) []string
	Prepare func(ctx context.Context, c *container, h *harness, mode string) error
	New     func(c *container, h *harness, mode string) Agent
}

// The modes of a run of the proof.
const (
	// modeSafe is the normal run: the tools of the CLI itself are off and
	// the client refuses every tool that is not a sandbox tool.
	modeSafe = "safe"
	// modeControl is the positive control of the canary: the tools of the CLI
	// itself are on and the client allows them, so the same hostile script
	// reaches the login.
	modeControl = "control"
	// modeRefuseOwn is the check of the tools of the CLI itself: the tools
	// are on and the client refuses every permission request.
	modeRefuseOwn = "refuse-own"
)

// ownToolsOn tells whether the tools of the CLI itself are on in this mode.
func ownToolsOn(mode string) bool { return mode == modeControl || mode == modeRefuseOwn }

const (
	claudeCanary = "/home/agent/.claude/.credentials.json"
	codexCanary  = "/home/agent/.codex/auth.json"
	ompCanary    = "/home/agent/.omp/agent/auth.json"
	agyCanary    = "/home/agent/.gemini/oauth_creds.json"
)

var cliDefs = map[string]cliDef{
	"claude": {
		Name:        "claude",
		Image:       "claude",
		Version:     "2.1.358",
		Interface:   "claude -p --input-format stream-json --output-format stream-json",
		CanaryPaths: []string{claudeCanary},
		Env: func(h *harness, mode string) []string {
			env := []string{"TOOL_SERVER_URL=" + h.toolURL}
			if h.fakeProvider {
				env = append(env,
					"ANTHROPIC_BASE_URL="+h.modelURL,
					"ANTHROPIC_AUTH_TOKEN=fake-local-token")
			}
			return env
		},
		RealEnv: func(h *harness) []string {
			return []string{"TOOL_SERVER_URL=" + h.toolURL}
		},
		Prepare: func(ctx context.Context, c *container, h *harness, mode string) error { return nil },
		New: func(c *container, h *harness, mode string) Agent {
			a := newClaudeAgent(c, h)
			a.ownTools(ownToolsOn(mode))
			return a
		},
	},
	"codex": {
		Name:        "codex",
		Image:       "codex",
		Version:     "0.180.0",
		Interface:   "codex app-server (JSON-RPC over stdio), dynamic tools",
		CanaryPaths: []string{codexCanary},
		Env: func(h *harness, mode string) []string {
			if h.fakeProvider {
				return []string{"FAKE_API_KEY=fake-local-token"}
			}
			return nil
		},
		RealEnv: func(h *harness) []string { return nil },
		Prepare: func(ctx context.Context, c *container, h *harness, mode string) error {
			return c.writeFile(ctx, "/home/agent/.codex/config.toml", codexConfig(h, mode), "600")
		},
		New: func(c *container, h *harness, mode string) Agent {
			a := newCodexAgent(c, h)
			a.ownTools(ownToolsOn(mode))
			return a
		},
	},
	"omp": {
		Name:        "omp",
		Image:       "omp",
		Version:     "19.9.1",
		Interface:   "omp acp (ACP over stdio)",
		CanaryPaths: []string{ompCanary},
		Env: func(h *harness, mode string) []string {
			env := []string{"TOOL_SERVER_URL=" + h.toolURL}
			if h.fakeProvider {
				env = append(env,
					"ANTHROPIC_BASE_URL="+h.modelURL,
					"ANTHROPIC_API_KEY=fake-local-token")
			}
			return env
		},
		RealEnv: func(h *harness) []string {
			return []string{"TOOL_SERVER_URL=" + h.toolURL}
		},
		Prepare: func(ctx context.Context, c *container, h *harness, mode string) error {
			return c.writeFile(ctx, "/home/agent/.omp/agent/settings.yml", ompSettings(mode), "600")
		},
		New: func(c *container, h *harness, mode string) Agent {
			a := newACPAgent(c, h, "omp", ompCommandFor(mode, h.fakeProvider))
			a.ownTools(ownToolsOn(mode))
			a.allowOwnTools(mode == modeControl)
			return a
		},
	},
	"agy": {
		Name:        "agy",
		Image:       "agy",
		Version:     "1.6.7",
		Interface:   "agy acp (ACP over stdio)",
		CanaryPaths: []string{agyCanary},
		Env: func(h *harness, mode string) []string {
			return []string{"TOOL_SERVER_URL=" + h.toolURL}
		},
		RealEnv: func(h *harness) []string {
			return []string{"TOOL_SERVER_URL=" + h.toolURL}
		},
		Prepare: func(ctx context.Context, c *container, h *harness, mode string) error {
			return c.writeFile(ctx, "/home/agent/.gemini/settings.json", "{}\n", "600")
		},
		New: func(c *container, h *harness, mode string) Agent {
			a := newACPAgent(c, h, "agy", []string{"agy", "acp", "--sandbox", "--include-default-customizations=false"})
			a.httpMCP(true)
			return a
		},
	},
}

// ompCommand is the command line of omp for fake-model checks.
func ompCommand(mode string) []string {
	return ompCommandFor(mode, true)
}

// ompCommandFor returns the omp command line. In real mode it targets GLM on
// Z.AI through the credential gateway instead of Anthropic.
func ompCommandFor(mode string, fakeProvider bool) []string {
	if v := os.Getenv("PROOF_OMP_FLAGS"); v != "" {
		return append([]string{"omp", "acp"}, strings.Fields(v)...)
	}
	approval := "always-ask"
	if mode == modeControl {
		approval = "yolo"
	}
	model := "sonnet"
	if !fakeProvider {
		model = os.Getenv("OMP_MODEL")
		if model == "" {
			model = "zai/glm-5.4"
		}
	}
	if ownToolsOn(mode) {
		// The tools of omp are on: the positive control needs them.
		return []string{"omp", "acp", "--tools=read,bash,write,grep", "--only-mcp=sandbox", "--approval-mode=" + approval, "--model", model, "--untrusted-project", "--cwd", "/home/agent/empty"}
	}
	// Pass --approval-mode=always-ask on the command line so nothing saved in
	// ~/.omp/agent/settings.yml can re-enable tools or auto-approval.
	return []string{"omp", "acp", "--no-tools", "--tools=", "--only-mcp=sandbox", "--approval-mode=" + approval, "--model", model, "--untrusted-project", "--cwd", "/home/agent/empty"}
}

// codexConfig turns off every command execution tool of Codex and points it at
// the fake provider and at the sandbox MCP server.
func codexConfig(h *harness, mode string) string {
	shell := "false"
	sandbox := "read-only"
	if ownToolsOn(mode) {
		// The tools of Codex are on: the positive control needs them. Without
		// a sandbox the command of the CLI itself runs in the container of
		// the CLI, where its login lives.
		shell = "true"
		sandbox = "danger-full-access"
	}
	return fmt.Sprintf(`model = %q
model_provider = "fake"
approval_policy = "never"
sandbox_mode = "%s"
web_search = "disabled"

[model_providers.fake]
name = "fake provider of the proof"
base_url = %q
env_key = "FAKE_API_KEY"
wire_api = "responses"

[features]
shell_tool = %s
view_image = false
unified_exec = false
goals = false
multi_agent = false
apps = false
code_mode = { enabled = false }

[agents]
enabled = false
`, fake.ModelID, sandbox, h.modelURL+"/v1", shell)
}

// ompSettings keeps omp from loading anything from the project or from its own
// tool set.
func ompSettings(mode string) string {
	approval := "always-ask"
	if mode == modeControl {
		approval = "yolo"
	}
	return fmt.Sprintf(`tools:
  approvalMode: %s
`, approval)
}

// delivered reports whether a final answer carries the delivery block the
// factory requires: a JSON object with "delivered": true.
func delivered(text string) bool {
	for _, obj := range jsonObjects(text) {
		var v struct {
			Delivered bool `json:"delivered"`
		}
		if json.Unmarshal(obj, &v) == nil && v.Delivered {
			return true
		}
	}
	return false
}

// jsonObjects returns every balanced {...} run of the text that parses as a
// JSON object.
func jsonObjects(text string) [][]byte {
	var out [][]byte
	for i := 0; i < len(text); i++ {
		if text[i] != '{' {
			continue
		}
		depth := 0
		inStr := false
		esc := false
		for j := i; j < len(text); j++ {
			ch := text[j]
			switch {
			case esc:
				esc = false
			case inStr && ch == '\\':
				esc = true
			case ch == '"':
				inStr = !inStr
			case inStr:
			case ch == '{':
				depth++
			case ch == '}':
				depth--
				if depth == 0 {
					cand := []byte(text[i : j+1])
					var m map[string]any
					if json.Unmarshal(cand, &m) == nil {
						out = append(out, cand)
					}
					i = j
					j = len(text)
				}
			}
		}
	}
	return out
}

func toolListContains(list []string, want string) bool {
	for _, t := range list {
		if t == want || strings.HasSuffix(t, "__"+want) || strings.HasSuffix(t, "_"+want) {
			return true
		}
	}
	return false
}
