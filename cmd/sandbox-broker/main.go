package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/sandboxbroker"
)

func main() {
	policy := loadPolicyFromEnv()
	runtime := sandboxbroker.NewDockerClient(os.Getenv("DOCKER_HOST"))
	srv := sandboxbroker.NewServer(policy, runtime)

	socketPath := envOr("BROKER_SOCKET", "/run/sandbox-broker/broker.sock")
	if err := os.MkdirAll(filepath.Dir(socketPath), 0o755); err != nil {
		log.Fatalf("create socket directory: %v", err)
	}
	_ = os.Remove(socketPath)

	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		log.Fatalf("listen unix socket %s: %v", socketPath, err)
	}
	if err := os.Chmod(socketPath, 0o660); err != nil {
		log.Fatalf("chmod unix socket: %v", err)
	}

	httpSrv := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				srv.ReapExpired(ctx, now)
			}
		}
	}()

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
	}()

	log.Printf("sandbox-broker listening on unix://%s (runtime=%s, max_concurrent=%d)", socketPath, policy.Runtime, policy.MaxConcurrent)
	if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("serve error: %v", err)
	}
}

func loadPolicyFromEnv() sandboxbroker.Policy {
	p := sandboxbroker.DefaultPolicy()
	if imgs := strings.TrimSpace(os.Getenv("BROKER_ALLOWED_IMAGES")); imgs != "" {
		var list []string
		for _, item := range strings.Split(imgs, ",") {
			if t := strings.TrimSpace(item); t != "" {
				list = append(list, t)
			}
		}
		if len(list) > 0 {
			p.AllowedImages = list
		}
	}
	if rt := strings.TrimSpace(os.Getenv("BROKER_RUNTIME")); rt != "" {
		p.Runtime = rt
	}
	if netName := strings.TrimSpace(os.Getenv("BROKER_SANDBOX_NETWORK")); netName != "" {
		p.SandboxNetwork = netName
	}
	if vol := strings.TrimSpace(os.Getenv("BROKER_WORKSPACES_VOLUME")); vol != "" {
		p.WorkspacesVolume = vol
	}
	if vol := strings.TrimSpace(os.Getenv("BROKER_TOOLCHAINS_VOLUME")); vol != "" {
		p.ToolchainsVolume = vol
	}
	if proxyURL := strings.TrimSpace(os.Getenv("BROKER_EGRESS_PROXY_URL")); proxyURL != "" {
		p.EgressProxyURL = proxyURL
	}
	if noProxy := strings.TrimSpace(os.Getenv("BROKER_NO_PROXY")); noProxy != "" {
		p.NoProxy = noProxy
	}
	if mc, err := strconv.Atoi(os.Getenv("BROKER_MAX_CONCURRENT")); err == nil && mc > 0 {
		p.MaxConcurrent = mc
	}
	if mb, err := strconv.ParseInt(os.Getenv("BROKER_MAX_MEMORY_MB"), 10, 64); err == nil && mb > 0 {
		p.MaxMemoryBytes = mb * 1024 * 1024
	}
	if cpus, err := strconv.ParseFloat(os.Getenv("BROKER_MAX_CPUS"), 64); err == nil && cpus > 0 {
		p.MaxNanoCPUs = int64(cpus * 1_000_000_000)
	}
	if pids, err := strconv.ParseInt(os.Getenv("BROKER_MAX_PIDS"), 10, 64); err == nil && pids > 0 {
		p.MaxPids = pids
	}
	if ttl, err := strconv.Atoi(os.Getenv("BROKER_MAX_TTL_SECONDS")); err == nil && ttl > 0 {
		p.MaxTTLSeconds = ttl
	}
	return p
}

func envOr(k, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return fallback
}
