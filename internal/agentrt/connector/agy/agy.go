// Package agy is the connector for agy: the Agent Client Protocol over stdio and the sandbox MCP
// server over HTTP. agy is the Reviewer and takes no role that writes.
//
// Only initialize was proved against a real agy: it opens no session without a login. The rest
// follows the ACP protocol and the initialize answer of agy.
package agy

import (
	"github.com/daviholandas/riseon.aitown/internal/agentrt"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/connector/acp"
)

// New returns the connector for agy.
func New() agentrt.Connector {
	return acp.New(acp.Spec{
		CLI:     agentrt.AGY,
		Roles:   []agentrt.Role{agentrt.Reviewer},
		Args:    args,
		MCP:     agentrt.MCPHTTP,
		Sandbox: sandbox,
		// agy advertises _meta.antigravity.systemPrompt.append in its initialize answer: the
		// instructions of the role go to session/new instead of the prompt.
		SystemPrompt: systemPrompt,
		// agy takes no model argument on its command line; session/set_model picks the model of the
		// session.
		SetModel: func(sessionID, model string) (string, map[string]any) {
			return "session/set_model", map[string]any{"sessionId": sessionID, "model": model}
		},
	})
}

// args builds the command line of agy. The sandbox restricts the terminal, the default
// customizations stay off, every session gets its own worker process and its own application data
// under the login home, where the login itself stays shared.
func args(req agentrt.StartRequest) []string {
	return []string{
		"acp",
		"--sandbox",
		"--include-default-customizations=false",
		"--process-per-session",
		"--disable-telemetry",
		// The sessions and settings of one run live in its own application data directory under
		// the .gemini directory of the home, apart from those of every other run.
		"--app-data-dir", acp.RunName(req.RunID),
	}
}

// sandbox is the mcpServers entry of session/new. A server over stdio makes agy exit: only the
// HTTP server of the sandbox broker works.
func sandbox(endpoint string) map[string]any {
	return map[string]any{
		"name": "sandbox",
		"http": map[string]any{"url": endpoint, "headers": []map[string]string{}},
	}
}

// systemPrompt adds the instructions of the role to the session parameters in the system channel of
// agy.
func systemPrompt(params map[string]any, instructions string) {
	params["_meta"] = map[string]any{
		"antigravity": map[string]any{
			"systemPrompt": map[string]any{"append": instructions},
		},
	}
}
