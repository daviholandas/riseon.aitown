// Package omp is the connector for omp: the Agent Client Protocol over stdio, the sandbox MCP server
// over stdio, and its own credential gateway for the model keys. omp holds no key: it calls the
// gateway with a placeholder and the gateway injects the key of the provider.
package omp

import (
	"fmt"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/connector/acp"
)

// gateway is the origin of the credential gateway of omp inside its container. Its routes are the
// ones of nodes/bright/credential-gateway/routes.yaml.
const gateway = "http://aitown-agent-omp-gateway:8080"

// placeholder is the key omp sends. The gateway drops it and injects the real key.
const placeholder = "gateway-managed"

// provider says how one model provider of the factory is reached through the gateway of omp. Keep
// every provider fact here: the gateway route, path, API format and name omp knows.
type provider struct {
	route string
	path  string
	name  string
	api   string
}

// providers maps the provider of a model of the factory to its row. A Claude or OpenAI subscription
// provider is never configured: omp has no login in the container and only the gateway has keys.
var providers = map[string]provider{
	"zai":     {route: "zai", path: "/api/anthropic", name: "zai", api: "anthropic-messages"},
	"minimax": {route: "minimax", path: "/anthropic", name: "minimax-code", api: "anthropic-messages"},
	"kilo":    {route: "kilocode", path: "", name: "kilo", api: "openai-completions"},
}

// order keeps the provider file of omp in one order.
var order = []string{"zai", "minimax", "kilo"}

// New returns the connector for omp.
func New() agentrt.Connector {
	return acp.New(acp.Spec{
		CLI:      agentrt.OMP,
		Validate: validate,
		Args:     args,
		Files:    files,
		MCP:      agentrt.MCPStdio,
		Sandbox:  sandbox,
	})
}

// validate refuses a model that the gateway of omp cannot serve.
func validate(req agentrt.StartRequest) *agentrt.Error {
	name, model, ok := strings.Cut(req.Model, "/")
	if !ok || model == "" {
		return &agentrt.Error{Kind: agentrt.FailProvider, Message: "omp takes a model as provider/model of zai, minimax or kilo"}
	}
	if _, ok := providers[name]; !ok {
		return &agentrt.Error{Kind: agentrt.FailProvider, Message: "omp has no provider " + name + " on its gateway; use zai, minimax or kilo"}
	}
	return nil
}

// args builds the command line of omp. The tools of omp are off, the sandbox MCP server is the only
// MCP server, every tool call asks permission first, and the run gets its own profile.
func args(req agentrt.StartRequest) []string {
	name, model, _ := strings.Cut(req.Model, "/")
	return []string{
		"acp",
		"--no-tools",
		"--tools=",
		"--only-mcp=sandbox",
		"--approval-mode=always-ask",
		"--model", providers[name].name + "/" + model,
		"--untrusted-project",
		// Without a profile omp reads its config, auth, sessions and caches from the home
		// directory of the user and ignores HOME. With one it uses $HOME/.omp/profiles/<profile>/
		// agent, which is the private working directory of the run: no two runs share a session, a
		// settings file or a model table.
		"--profile", acp.RunName(req.RunID),
	}
}

// settingsYML are the settings of a run. Inside one turn omp already repeats a failing call eleven times, for about
// 50 seconds, and by default it repeats the failed turn ten times more, up to five minutes apart. One repeated turn is
// enough: the dispatcher then changes the agent. It decides the model too, so omp never does.
const settingsYML = `retry:
  maxRetries: 1
  maxDelayMs: 30000
  modelFallback: false
`

// files writes the settings and the provider table of omp, in the agent directory of the profile of the run.
func files(req agentrt.StartRequest) map[string][]byte {
	dir := ".omp/profiles/" + acp.RunName(req.RunID) + "/agent/"
	return map[string][]byte{dir + "config.yml": []byte(settingsYML), dir + "models.yml": modelsYML()}
}

func modelsYML() []byte {
	var b strings.Builder
	b.WriteString("providers:\n")
	for _, name := range order {
		p := providers[name]
		fmt.Fprintf(&b, "  %s:\n    baseUrl: %s/%s%s\n    api: %s\n    apiKey: %s\n",
			p.name, gateway, p.route, p.path, p.api, placeholder)
	}
	return []byte(b.String())
}

// sandbox is the mcpServers entry of session/new: the host starts the sandbox tool server over stdio
// inside the CLI container.
func sandbox(endpoint string) map[string]any {
	return map[string]any{
		"name":    "sandbox",
		"command": "/usr/local/bin/agent-host",
		"args":    []string{"mcp", endpoint},
		"env":     []map[string]string{},
	}
}
