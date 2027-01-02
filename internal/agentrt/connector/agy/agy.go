// Package agy is the connector for agy: the Agent Client Protocol over stdio and the sandbox MCP
// server over HTTP. agy is the Reviewer and takes no role that writes.
//
// The shapes used here were observed on agy 1.6.7 with a signed-in account (docs/v2/agent-clis.md).
// Its own tools are kept out in layers: the image ships an agent definition with no built-in tool and
// a settings file that denies them (nodes/bright/agents/clis/agy), and this connector ends the run on
// any tool call that does not go to the sandbox server.
package agy

import (
	"encoding/json"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/connector/acp"
)

// agentName is the agent definition of the image. agy runs its default agent, with every built-in
// tool, when it does not find the name: the settings file and ForeignTool hold then.
const agentName = "aitown-reviewer"

// server is the name of the sandbox in session/new.
const server = "sandbox"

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
			return "session/set_model", map[string]any{"sessionId": sessionID, "modelId": model}
		},
		ForeignTool:  foreignTool,
		ConfirmTools: true,
	})
}

// args builds the command line of agy. There is no --app-data-dir: agy looks for its login inside that
// directory, so another one is signed out. agent-host removes the data of the runs instead.
func args(agentrt.StartRequest) []string {
	return []string{
		"acp",
		"--sandbox",
		"--include-default-customizations=false",
		"--process-per-session",
		"--disable-telemetry",
		"--agent", agentName,
	}
}

// sandbox is the mcpServers entry of session/new. A server over stdio makes agy exit: only the
// HTTP server of the sandbox broker works.
func sandbox(endpoint string) map[string]any {
	return map[string]any{"type": "http", "name": server, "url": endpoint, "headers": []map[string]string{}}
}

// foreignTool says whether a tool call of agy leaves the sandbox. The sandbox tools are behind
// call_mcp_tool; the two resource tools only reach the server they name.
func foreignTool(name string, input json.RawMessage) bool {
	switch name {
	case "call_mcp_tool", "list_resources", "read_resource":
		var call struct {
			ServerName string `json:"ServerName"`
		}
		return json.Unmarshal(input, &call) != nil || call.ServerName != server
	}
	return true
}

// systemPrompt adds the instructions of the role to the session parameters in the system channel of
// agy, with the sandbox tools: agy writes the schemas of MCP tools to files that this agent cannot
// read, so the model would guess their names.
func systemPrompt(params map[string]any, req agentrt.StartRequest) {
	var b strings.Builder
	b.WriteString(req.Instructions)
	b.WriteString("\n\n# Tools\n\nYour only tools are those of the MCP server `" + server + "`. Call each with " +
		"call_mcp_tool, with ServerName \"" + server + "\", ToolName and Arguments as its schema says. " +
		"Using any other tool ends the run.\n")
	for _, tool := range req.Tools.List() {
		b.WriteString("\n## " + tool.Name + "\n\n" + tool.Description + "\n\nArguments schema: " + string(tool.InputSchema) + "\n")
	}
	params["_meta"] = map[string]any{
		"antigravity": map[string]any{
			"systemPrompt": map[string]any{"append": b.String()},
		},
	}
}
