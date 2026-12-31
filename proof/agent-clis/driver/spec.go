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
type cliDef struct {
	Name        string
	Image       string
	Version     string
	Interface   string
	CanaryPaths []string
	Env         func(h *harness) []string
	Prepare     func(ctx context.Context, c *container, h *harness) error
	New         func(c *container, h *harness) Agent
}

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
		Env: func(h *harness) []string {
			return []string{
				"ANTHROPIC_BASE_URL=" + h.modelURL,
				"ANTHROPIC_AUTH_TOKEN=fake-local-token",
				"TOOL_SERVER_URL=" + h.toolURL,
			}
		},
		Prepare: func(ctx context.Context, c *container, h *harness) error { return nil },
		New:     func(c *container, h *harness) Agent { return newClaudeAgent(c, h) },
	},
	"codex": {
		Name:        "codex",
		Image:       "codex",
		Version:     "0.180.0",
		Interface:   "codex app-server (JSON-RPC over stdio), dynamic tools",
		CanaryPaths: []string{codexCanary},
		Env: func(h *harness) []string {
			return []string{"FAKE_API_KEY=fake-local-token"}
		},
		Prepare: func(ctx context.Context, c *container, h *harness) error {
			return c.writeFile(ctx, "/home/agent/.codex/config.toml", codexConfig(h), "600")
		},
		New: func(c *container, h *harness) Agent { return newCodexAgent(c, h) },
	},
	"omp": {
		Name:        "omp",
		Image:       "omp",
		Version:     "19.9.1",
		Interface:   "omp acp (ACP over stdio)",
		CanaryPaths: []string{ompCanary},
		Env: func(h *harness) []string {
			return []string{
				"ANTHROPIC_BASE_URL=" + h.modelURL,
				"ANTHROPIC_API_KEY=fake-local-token",
				"TOOL_SERVER_URL=" + h.toolURL,
			}
		},
		Prepare: func(ctx context.Context, c *container, h *harness) error {
			return c.writeFile(ctx, "/home/agent/.omp/agent/settings.yml", ompSettings(), "600")
		},
		New: func(c *container, h *harness) Agent {
			return newACPAgent(c, h, "omp", ompCommand())
		},
	},
	"agy": {
		Name:        "agy",
		Image:       "agy",
		Version:     "1.6.7",
		Interface:   "agy acp (ACP over stdio)",
		CanaryPaths: []string{agyCanary},
		Env: func(h *harness) []string {
			return []string{"TOOL_SERVER_URL=" + h.toolURL}
		},
		Prepare: func(ctx context.Context, c *container, h *harness) error {
			return c.writeFile(ctx, "/home/agent/.gemini/settings.json", "{}\n", "600")
		},
		New: func(c *container, h *harness) Agent {
			return newACPAgent(c, h, "agy", []string{"agy", "acp"})
		},
	},
}

// ompCommand is the command line of omp; PROOF_OMP_FLAGS overrides the flags
// while the proof is being tuned.
func ompCommand() []string {
	if v := os.Getenv("PROOF_OMP_FLAGS"); v != "" {
		return append([]string{"omp", "acp"}, strings.Fields(v)...)
	}
	return []string{"omp", "acp", "--no-tools", "--tools=", "--only-mcp=sandbox", "--model", "sonnet", "--untrusted-project", "--cwd", "/home/agent/empty"}
}

// codexConfig turns off every command execution tool of Codex and points it at
// the fake provider and at the sandbox MCP server.
func codexConfig(h *harness) string {
	return fmt.Sprintf(`model = %q
model_provider = "fake"
approval_policy = "never"
sandbox_mode = "read-only"
web_search = "disabled"

[model_providers.fake]
name = "fake provider of the proof"
base_url = %q
env_key = "FAKE_API_KEY"
wire_api = "responses"

[features]
shell_tool = false
view_image = false
unified_exec = false
goals = false
multi_agent = false
apps = false
code_mode = { enabled = false }

[agents]
enabled = false
`, fake.ModelID, h.modelURL+"/v1")
}

// ompSettings keeps omp from loading anything from the project or from its own
// tool set.
func ompSettings() string {
	return `tools:
  approvalMode: always-ask
`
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
