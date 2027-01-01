// Package pi is the connector for pi: its RPC mode (one JSON object per line on stdin and stdout), the sandbox MCP
// server over stdio and its own credential gateway for the model keys. pi holds no key: it calls the gateway with a
// placeholder and the gateway injects the key of the provider.
//
// pi never asks for permission. Two things keep it to the sandbox tools: its built-in tools are off and only the
// names of the sandbox server are allowed, and the extension of the image blocks every other name.
package pi

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

const (
	// gateway is the origin of the credential gateway of pi inside its container. Its routes are the ones of
	// nodes/bright/agents/gateway/pi-routes.yaml.
	gateway = "http://aitown-agent-pi-gateway:8080"
	// placeholder is the key pi sends. The gateway drops it and injects the real key.
	placeholder = "gateway-managed"

	bridge = "/usr/local/bin/agent-host"
	// guard is the extension of the image (nodes/bright/images/agent-pi/guard.js). pi does not start without it.
	guard = "/usr/local/lib/aitown/pi-guard.js"
	// guardStatus is what the guard reports once it is loaded.
	guardStatus = "aitown-guard"

	serverName = "sandbox"
	toolPrefix = "mcp__" + serverName + "__"

	// systemFile replaces the system prompt of pi, which speaks of tools it does not have here.
	systemFile = "system.md"
	// toolNote tells the model what pi does to a large result: it cuts the middle and points to a file that no tool
	// of the run can read.
	toolNote = "A tool result over 20 KB reaches you with its middle removed, and the file it names cannot be read. " +
		"Ask for less instead: sandbox_read_file with offset and limit, or a command that filters its output."
)

// provider says how one model provider of the factory is reached through the gateway of pi. zai and minimax are
// built into pi, which knows the context window, the output limit and the reasoning of their models: only the base
// URL changes. zai keeps the Coding Plan, on its OpenAI-compatible endpoint. pi has no kilo: it is declared whole.
type provider struct {
	path string
	// api is set for a provider pi does not have, which also needs its model declared.
	api string
}

var providers = map[string]provider{
	"zai":     {path: "/zai/api/coding/paas/v4"},
	"minimax": {path: "/minimax/anthropic"},
	"kilo":    {path: "/kilocode", api: "openai-completions"},
}

type connector struct{}

// New returns the connector of pi.
func New() agentrt.Connector { return connector{} }

func (connector) CLI() agentrt.CLI { return agentrt.Pi }

// Start opens pi, waits until it has the guard and the sandbox tools, picks the model and sends the prompt.
func (connector) Start(ctx context.Context, req agentrt.StartRequest) (agentrt.Session, error) {
	name, model, ok := strings.Cut(req.Model, "/")
	if _, known := providers[name]; !ok || !known || model == "" {
		return nil, &agentrt.Error{Kind: agentrt.FailProvider, Message: "pi takes a model as provider/model of zai, minimax or kilo"}
	}
	// The runtime answers the MCP messages. The answer to tools/list is how the connector knows that pi has the tools.
	listed := make(chan struct{})
	var once sync.Once
	handler := func(ctx context.Context, message json.RawMessage) json.RawMessage {
		answer := req.MCP(ctx, message)
		var asked struct {
			Method string `json:"method"`
		}
		if json.Unmarshal(message, &asked) == nil && asked.Method == "tools/list" && answer != nil {
			once.Do(func() { close(listed) })
		}
		return answer
	}
	process, err := req.Host.Launch(ctx, agentrt.LaunchSpec{
		RunID:   req.RunID,
		Args:    arguments,
		Files:   files(req.Instructions, name, model),
		MCP:     agentrt.MCPStdio,
		Handler: handler,
	})
	if err != nil {
		return nil, launchFailure(err)
	}
	s := newSession(process, req.Tools, req.Emit)
	go s.read()
	err = s.open(ctx, listed, name, model)
	if err == nil {
		err = s.begin(ctx, req.Prompt)
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// arguments are the command line of a run. Nothing of the directory of the run or of the home configures pi: no
// project trust, context files, extensions, skills or templates. The session stays in memory.
func arguments(string) []string {
	return []string{
		"--mode", "rpc",
		"--offline",
		"--no-session",
		"--no-approve",
		"--no-context-files",
		"--no-extensions", "-e", "builtin:mcp", "-e", guard,
		"--no-skills",
		"--no-prompt-templates",
		"--no-themes",
		"--no-builtin-tools",
		"--tools", toolPrefix + "*",
		"--system-prompt", systemFile,
	}
}

// files are the configuration of one run, in the agent directory that the image sets inside the private directory of
// the run (PI_CODING_AGENT_DIR). Only the provider of the run is there, so pi has no other one to fall back to.
func files(instructions, name, model string) map[string][]byte {
	p := providers[name]
	entry := map[string]any{"baseUrl": gateway + p.path, "apiKey": placeholder}
	if p.api != "" {
		entry["api"] = p.api
		entry["models"] = []any{map[string]any{"id": model}}
	}
	encode := func(v any) []byte {
		data, _ := json.Marshal(v) // Maps of strings and numbers do not fail.
		return data
	}
	system := toolNote
	if instructions != "" {
		system = instructions + "\n\n" + toolNote
	}
	return map[string][]byte{
		systemFile:          []byte(system),
		"agent/models.json": encode(map[string]any{"providers": map[string]any{name: entry}}),
		"agent/mcp.json": encode(map[string]any{
			"autoEnableCodemode": false,
			"mcpServers": map[string]any{serverName: map[string]any{
				"command": bridge,
				// The host replaces {{mcp}} by the socket of the run.
				"args": []string{"mcp", "{{mcp}}"},
				// Declared to the model as they are, not behind a search or a script.
				"exposure": "direct",
				// The default of 60 s is shorter than a command of the sandbox may take.
				"timeout": int((agentrt.MaxToolTime + 40*time.Second) / time.Second),
			}},
		}),
		// One repeated turn is enough: the dispatcher then changes the agent.
		"agent/settings.json": encode(map[string]any{
			"defaultProjectTrust":    "never",
			"enableInstallTelemetry": false,
			"retry":                  map[string]any{"enabled": true, "maxRetries": 1, "maxAgentDelayMs": 30000},
		}),
	}
}
