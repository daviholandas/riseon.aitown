// Command housekeeper-scheduler is the trusted admission loop of the Factory Housekeeper (ADR-0013 §3). It holds no
// docker.sock: it asks the sandbox broker's housekeeper profile (its own Unix socket) to create one runner container
// per admitted defect.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/housekeeper"
)

func main() {
	cfg, err := housekeeper.LoadConfig(os.Getenv("HOUSEKEEPER_SCHEDULER_CONFIG"), os.Getenv)
	if err != nil {
		log.Fatalf("housekeeper-scheduler config: %v", err)
	}
	if err := cfg.RequireSecrets(); err != nil {
		log.Fatalf("housekeeper-scheduler: %v", err)
	}
	api, err := housekeeper.NewAPIClient(cfg.APIURL, cfg.AgentToken, time.Duration(cfg.APITimeoutSeconds)*time.Second)
	if err != nil {
		log.Fatalf("housekeeper-scheduler: %v", err)
	}
	state, err := housekeeper.LoadState(cfg.StatePath)
	if err != nil {
		log.Fatalf("housekeeper-scheduler: %v", err)
	}
	broker := housekeeper.NewBrokerClient(cfg.BrokerSocket, 30*time.Second)
	sched := housekeeper.NewScheduler(cfg, api, broker, housekeeper.NewProcHost(), state, os.Stdout)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	log.Printf("housekeeper-scheduler running (interval=%ds, max_concurrent=%d, max_starts_per_day=%d)",
		cfg.IntervalSeconds, cfg.MaxConcurrent, cfg.MaxStartsPerDay)
	tick := func() {
		sched.Tick(ctx)
		if err := state.Save(cfg.StatePath); err != nil {
			log.Printf("save state: %v", err)
		}
		if err := housekeeper.WriteMetrics(cfg.MetricsPath, state); err != nil {
			log.Printf("write metrics: %v", err)
		}
	}
	tick()
	ticker := time.NewTicker(cfg.Interval())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			tick()
		}
	}
}
