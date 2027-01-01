// Package claude translates the agent contract to Claude Code, run as `claude -p` with stream-json in both directions.
// Claude Code has no tools of its own here: it only reaches the sandbox tools, through an MCP server over stdio.
package claude

import (
	"context"
	"encoding/json"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

const (
	provider   = "anthropic"
	serverName = "sandbox"
	toolPrefix = "mcp__" + serverName + "__"
	bridge     = "/usr/local/bin/agent-host"
)

type connector struct{}

// New returns the connector of Claude Code.
func New() agentrt.Connector { return connector{} }

func (connector) CLI() agentrt.CLI { return agentrt.Claude }

// Start opens the process and sends the prompt. A refused login or model is only known when the turn ends.
func (connector) Start(ctx context.Context, req agentrt.StartRequest) (agentrt.Session, error) {
	process, err := req.Host.Launch(ctx, agentrt.LaunchSpec{
		RunID:   req.RunID,
		Args:    arguments(req.Model, req.Instructions),
		MCP:     agentrt.MCPStdio,
		Handler: req.MCP,
	})
	if err != nil {
		return nil, launchFailure(err)
	}
	s := newSession(process, req.Tools, req.Emit)
	go s.read()
	if err := s.begin(ctx, req.Prompt); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// arguments are the command line of a run. --restricted is also what keeps an @path in a message from reading any
// file outside the empty directory of the run, where the login is.
func arguments(model, instructions string) func(string) []string {
	return func(endpoint string) []string {
		servers, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{
			serverName: map[string]any{"command": bridge, "args": []string{"mcp", endpoint}},
		}})
		args := []string{
			"-p",
			"--input-format", "stream-json",
			"--output-format", "stream-json",
			"--verbose",
			"--include-partial-messages",
			"--replay-user-messages",
			"--restricted",
			"--setting-sources", "",
			"--tools", "",
			"--strict-mcp-config",
			"--mcp-config", string(servers),
			"--allowedTools", "mcp__" + serverName,
			"--permission-prompts", "none",
			"--disable-slash-commands",
			"--no-session-persistence",
		}
		if model != "" {
			args = append(args, "--model", model)
		}
		if instructions != "" {
			args = append(args, "--append-system-prompt", instructions)
		}
		return args
	}
}
