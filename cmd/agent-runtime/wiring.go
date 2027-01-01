package main

import (
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/hostclient"
)

func dependencies() (agentrt.Sandboxes, map[agentrt.CLI]agentrt.Connector, map[agentrt.CLI]agentrt.Host) {
	hosts := map[agentrt.CLI]agentrt.Host{}
	for _, cli := range []agentrt.CLI{agentrt.Claude, agentrt.Codex, agentrt.OMP, agentrt.AGY} {
		path := env("AITOWN_AGENT_"+strings.ToUpper(string(cli))+"_SOCKET", "/run/agents/"+string(cli)+"/host.sock")
		hosts[cli] = hostclient.New(path)
	}
	// The sandbox and connector registrations are supplied at integration.
	return nil, map[agentrt.CLI]agentrt.Connector{}, hosts
}
