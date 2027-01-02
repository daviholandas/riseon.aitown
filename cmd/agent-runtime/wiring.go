package main

import (
	"os"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/connector/agy"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/connector/claude"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/connector/codex"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/connector/pi"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/hostclient"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/sandbox"
)

func profilesDir() string { return env("AITOWN_AGENT_PROFILES_DIR", "/opt/aitown/factory/profiles") }

// unapproved lists the CLIs that are installed but take no work yet.
func unapproved() map[agentrt.CLI]bool {
	// agy is signed in and checked with its real login on the server before it gets work
	// (docs/v2/agent-runtime.md).
	return map[agentrt.CLI]bool{agentrt.AGY: os.Getenv("AITOWN_AGENT_AGY_APPROVED") != "1"}
}

func dependencies() (agentrt.Sandboxes, map[agentrt.CLI]agentrt.Connector, map[agentrt.CLI]agentrt.Host) {
	hosts := map[agentrt.CLI]agentrt.Host{}
	for _, cli := range []agentrt.CLI{agentrt.Claude, agentrt.Codex, agentrt.Pi, agentrt.AGY} {
		path := env("AITOWN_AGENT_"+strings.ToUpper(string(cli))+"_SOCKET", "/run/agents/"+string(cli)+"/host.sock")
		hosts[cli] = hostclient.New(path)
	}
	connectors := map[agentrt.CLI]agentrt.Connector{
		agentrt.Claude: claude.New(),
		agentrt.Codex:  codex.New(),
		agentrt.Pi:     pi.New(),
		agentrt.AGY:    agy.New(),
	}
	sandboxes := sandbox.New(sandbox.Options{
		BrokerSocket: env("AITOWN_AGENT_BROKER_SOCKET", "/run/sandbox-broker/broker.sock"),
		Profiles:     os.DirFS(profilesDir()),
		// Empty leaves the image digest tool out.
		ImageDigestSocket: os.Getenv("AITOWN_AGENT_IMAGE_DIGEST_SOCKET"),
		// Empty leaves the GitHub tool out.
		GitHubSocket: os.Getenv("AITOWN_AGENT_GITHUB_SOCKET"),
	})
	return sandboxes, connectors, hosts
}
