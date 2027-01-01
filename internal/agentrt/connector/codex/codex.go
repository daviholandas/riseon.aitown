// Package codex translates the agent contract to `codex app-server`, which speaks JSON-RPC over stdio without the
// "jsonrpc" field. The sandbox tools are dynamic tools of the thread, answered by this connector, so nothing of the
// sandbox runs inside the container of Codex.
package codex

import (
	"context"
	"encoding/json"
	"path"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

const clientName = "aitown"

// disabledFeatures are the features of Codex that give the model a tool, run a program or reach another host.
var disabledFeatures = []string{
	"apps", "browser_use", "browser_use_external", "computer_use", "goals", "hooks", "image_generation", "in_app_browser",
	"memories", "multi_agent", "plugins", "remote_plugin", "shell_snapshot", "shell_tool", "skill_mcp_dependency_install",
	"sleep_tool", "tool_suggest", "unbounded_connection_retries", "unified_exec", "view_image", "workspace_dependencies",
}

type connector struct{}

// New returns the connector of Codex.
func New() agentrt.Connector { return connector{} }

func (connector) CLI() agentrt.CLI { return agentrt.Codex }

// arguments go on the command line, so nothing saved in the volume of the login turns a tool back on. The state and
// the logs stay in the directory of the run: sessions that share a login do not share them.
func arguments(string) []string {
	settings := []string{
		`approval_policy="never"`,
		`sandbox_mode="read-only"`,
		`web_search="disabled"`,
		`notify=[]`,
		`analytics.enabled=false`,
		`project_doc_max_bytes=0`,
		`history.persistence="none"`,
		`sqlite_home="state"`,
		`agents.enabled=false`,
		`skills.bundled.enabled=false`,
		`include_apps_instructions=false`,
		`features.code_mode={enabled=false}`,
	}
	for _, feature := range disabledFeatures {
		settings = append(settings, "features."+feature+"=false")
	}
	args := []string{"app-server", "--listen", "stdio://", "--log-dir", "log"}
	for _, setting := range settings {
		args = append(args, "-c", setting)
	}
	return args
}

// Start opens a thread and its first turn.
func (connector) Start(ctx context.Context, req agentrt.StartRequest) (agentrt.Session, error) {
	process, err := req.Host.Launch(ctx, agentrt.LaunchSpec{RunID: req.RunID, Args: arguments, MCP: agentrt.MCPNone})
	if err != nil {
		return nil, launchFailure(err)
	}
	s := newSession(process, req.Tools, req.Emit)
	go s.read()
	err = s.open(ctx, req)
	if err == nil {
		err = s.begin(ctx, req.Prompt)
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// open makes the handshake and starts the thread.
func (s *session) open(ctx context.Context, req agentrt.StartRequest) error {
	if err := s.call(ctx, "initialize", map[string]any{
		"clientInfo":   map[string]any{"name": clientName, "title": "AI Town", "version": "1"},
		"capabilities": map[string]any{"experimentalApi": true},
	}, nil); err != nil {
		return err
	}
	if err := s.notify("initialized"); err != nil {
		return err
	}
	var account struct {
		Account      json.RawMessage `json:"account"`
		RequiresAuth bool            `json:"requiresOpenaiAuth"`
	}
	if err := s.call(ctx, "account/read", map[string]any{}, &account); err != nil {
		return err
	}
	if account.RequiresAuth && (len(account.Account) == 0 || string(account.Account) == "null") {
		return &agentrt.Error{Kind: agentrt.FailLogin, Message: msgLogin}
	}
	settings, err := s.threadSettings(ctx)
	if err != nil {
		return err
	}
	tools := []map[string]any{}
	for _, tool := range s.tools.List() {
		s.toolNames[tool.Name] = true
		tools = append(tools, map[string]any{"type": "function", "name": tool.Name, "description": tool.Description, "inputSchema": tool.InputSchema})
	}
	params := map[string]any{
		"cwd":            s.process.WorkDir(),
		"approvalPolicy": "never",
		"sandbox":        "read-only",
		"ephemeral":      true,
		// With no environment Codex offers no tool that touches files or runs commands.
		"environments": []any{},
		"dynamicTools": tools,
		"config":       settings,
	}
	if req.Model != "" {
		params["model"] = req.Model
	}
	if req.Instructions != "" {
		params["developerInstructions"] = req.Instructions
	}
	var started struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
		Model    string `json:"model"`
		Provider string `json:"modelProvider"`
	}
	if err := s.call(ctx, "thread/start", params, &started); err != nil {
		return err
	}
	if started.Thread.ID == "" {
		return &agentrt.Error{Kind: agentrt.FailAgent, Message: "codex opened no thread"}
	}
	s.mu.Lock()
	s.thread, s.model, s.provider = started.Thread.ID, started.Model, started.Provider
	s.mu.Unlock()
	return nil
}

// threadSettings turns off the MCP servers saved in the configuration of Codex. An empty table on the command line
// does not remove them, so each one is disabled by name.
func (s *session) threadSettings(ctx context.Context) (map[string]any, error) {
	var read struct {
		Config struct {
			Servers map[string]json.RawMessage `json:"mcp_servers"`
		} `json:"config"`
	}
	if err := s.call(ctx, "config/read", map[string]any{"cwd": s.process.WorkDir(), "includeLayers": false}, &read); err != nil {
		return nil, err
	}
	// Codex reads the configuration again for these, and then needs the paths in full.
	settings := map[string]any{
		"sqlite_home": path.Join(s.process.WorkDir(), "state"),
		"log_dir":     path.Join(s.process.WorkDir(), "log"),
	}
	if len(read.Config.Servers) > 0 {
		servers := map[string]any{}
		for name := range read.Config.Servers {
			servers[name] = map[string]any{"enabled": false}
		}
		settings["mcp_servers"] = servers
	}
	return settings, nil
}
