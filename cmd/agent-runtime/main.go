package main

import (
	"context"
	"errors"
	"log"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}
func limit(name string) int {
	v := os.Getenv(name)
	if v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		log.Fatalf("invalid %s", name)
	}
	return n
}
func duration(name string) time.Duration {
	v := os.Getenv(name)
	if v == "" {
		return 0
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		log.Fatalf("invalid %s", name)
	}
	return d
}
func main() {
	sandboxes, connectors, hosts := dependencies()
	cfg := agentrt.Config{StateDir: env("AITOWN_AGENT_STATE_DIR", "/var/lib/agent-runtime"), ProfilesDir: env("AITOWN_AGENT_PROFILES_DIR", "/opt/aitown/factory/profiles"), Sandboxes: sandboxes, Connectors: connectors, Hosts: hosts, MaxRuns: limit("AITOWN_AGENT_MAX_RUNS"), CLIMaxRuns: map[agentrt.CLI]int{agentrt.Claude: limit("AITOWN_AGENT_CLAUDE_MAX_RUNS"), agentrt.Codex: limit("AITOWN_AGENT_CODEX_MAX_RUNS"), agentrt.OMP: limit("AITOWN_AGENT_OMP_MAX_RUNS"), agentrt.AGY: limit("AITOWN_AGENT_AGY_MAX_RUNS")}}
	cfg.Silence = duration("AITOWN_AGENT_SILENCE")
	cfg.LoopCount = limit("AITOWN_AGENT_LOOP_COUNT")
	runtime, err := agentrt.New(cfg)
	if err != nil {
		log.Fatal(err)
	}
	serverCtx, stopServer := context.WithCancel(context.Background())
	defer stopServer()
	served := make(chan error, 1)
	go func() {
		served <- runtime.ServeUnix(serverCtx, env("AITOWN_AGENT_RUNTIME_SOCKET", "/run/agent-runtime/runtime.sock"))
	}()
	sig, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	select {
	case err = <-served:
		if err != nil {
			log.Fatal(err)
		}
		return
	case <-sig.Done():
	}
	drainCtx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	if err = runtime.Drain(drainCtx); err != nil && !errors.Is(err, context.Canceled) {
		log.Printf("runtime drain: %v", err)
	}
	stopServer()
	if err = <-served; err != nil {
		log.Print(err)
	}
}
