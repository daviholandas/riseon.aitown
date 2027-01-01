package main

import (
	"os"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/connector/agy"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/connector/claude"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/connector/codex"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/connector/omp"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/hostclient"
)

func dependencies() (agentrt.Sandboxes, map[agentrt.CLI]agentrt.Connector, map[agentrt.CLI]agentrt.Host) {
	hosts := map[agentrt.CLI]agentrt.Host{}
	for _, cli := range []agentrt.CLI{agentrt.Claude, agentrt.Codex, agentrt.OMP, agentrt.AGY} {
		path := env("AITOWN_AGENT_"+strings.ToUpper(string(cli))+"_SOCKET", "/run/agents/"+string(cli)+"/host.sock")
		hosts[cli] = hostclient.New(path)
	}
	connectors := map[agentrt.CLI]agentrt.Connector{
		agentrt.Claude: claude.New(),
		agentrt.Codex:  codex.New(),
		agentrt.OMP:    omp.New(),
	}
	// The own tools of agy cannot be turned off, only refused when it asks. It gets no work before the hostile
	// test passed with its real login (docs/v2/agent-runtime.md).
	if os.Getenv("AITOWN_AGENT_AGY_APPROVED") == "1" {
		connectors[agentrt.AGY] = agy.New()
	}
	// The sandbox registration is supplied at integration.
	return nil, connectors, hosts
}
