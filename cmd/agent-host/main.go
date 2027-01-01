// agent-host runs an image-selected agent program for each runtime connection.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/daviholandas/riseon.aitown/internal/agenthost"
)

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
func main() { os.Exit(run()) }
func run() int {
	args := os.Args[1:]
	command := "serve"
	if len(args) > 0 {
		command = args[0]
		args = args[1:]
	}
	socket := env("AGENT_HOST_SOCKET", "/run/agent/host.sock")
	switch command {
	case "__supervise":
		if len(args) < 1 {
			return 125
		}
		return agenthost.Supervise(args[0], args[1:])
	case "mcp":
		if len(args) != 1 {
			return 2
		}
		if err := agenthost.Bridge(args[0]); err != nil {
			fmt.Fprintln(os.Stderr, "MCP bridge failed")
			return 1
		}
		return 0
	case "healthcheck":
		if len(args) != 0 {
			return 2
		}
		if agenthost.Healthcheck(socket) != nil {
			return 1
		}
		return 0
	case "serve":
		if len(args) != 0 {
			return 2
		}
		cfg, err := agenthost.LoadConfig(env("AGENT_HOST_CONFIG", "/etc/aitown/agent.json"))
		if err != nil {
			fmt.Fprintln(os.Stderr, "invalid agent configuration:", err)
			return 1
		}
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
		defer stop()
		if err = agenthost.Serve(ctx, socket, env("AGENT_HOST_WORK_ROOT", "/run/agent/work"), cfg); err != nil {
			fmt.Fprintln(os.Stderr, "agent host failed:", err)
			return 1
		}
		return 0
	default:
		fmt.Fprintln(os.Stderr, "usage: agent-host [serve|mcp <socket>|healthcheck]")
		return 2
	}
}
