package main

import (
	"context"
	"errors"
	"log"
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

	socketGID := -1
	if raw := strings.TrimSpace(os.Getenv("BROKER_SOCKET_GID")); raw != "" {
		gid, err := strconv.Atoi(raw)
		if err != nil || gid < 0 {
			log.Fatalf("invalid BROKER_SOCKET_GID %q", raw)
		}
		socketGID = gid
	} else {
		log.Printf("warning: BROKER_SOCKET_GID unset; socket group is the broker's primary group")
	}
	ln, err := sandboxbroker.ListenUnix(socketPath, socketGID)
	if err != nil {
		log.Fatalf("listen unix socket %s: %v", socketPath, err)
	}

	httpSrv := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// The housekeeper profile (ADR-0013) is served on its OWN socket, shared only with the housekeeper-scheduler, and
	// only when an image is configured: Hermes (product socket group) can never reach it.
	var hkServer *sandboxbroker.HousekeeperServer
	var hkHTTP *http.Server
	if hkPolicy := loadHousekeeperPolicyFromEnv(); hkPolicy.Enabled() {
		hkServer = sandboxbroker.NewHousekeeperServer(hkPolicy, runtime)
		hkSocket := envOr("BROKER_HOUSEKEEPER_SOCKET", "/run/housekeeper-broker/broker.sock")
		if err := os.MkdirAll(filepath.Dir(hkSocket), 0o755); err != nil {
			log.Fatalf("create housekeeper socket directory: %v", err)
		}
		hkGID := -1
		if raw := strings.TrimSpace(os.Getenv("BROKER_HOUSEKEEPER_SOCKET_GID")); raw != "" {
			gid, err := strconv.Atoi(raw)
			if err != nil || gid < 0 {
				log.Fatalf("invalid BROKER_HOUSEKEEPER_SOCKET_GID %q", raw)
			}
			hkGID = gid
		} else {
			log.Printf("warning: BROKER_HOUSEKEEPER_SOCKET_GID unset; housekeeper socket group is the broker's primary group")
		}
		hkLn, err := sandboxbroker.ListenUnix(hkSocket, hkGID)
		if err != nil {
			log.Fatalf("listen housekeeper unix socket %s: %v", hkSocket, err)
		}
		hkHTTP = &http.Server{Handler: hkServer.Handler(), ReadHeaderTimeout: 10 * time.Second}
		go func() {
			if err := hkHTTP.Serve(hkLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Fatalf("housekeeper serve error: %v", err)
			}
		}()
		log.Printf("sandbox-broker housekeeper profile listening on unix://%s (runtime=%s, max_concurrent=%d, ttl=%ds)",
			hkSocket, hkPolicy.Runtime, hkPolicy.MaxConcurrent, hkPolicy.TTLSeconds)
	}

	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				srv.ReapExpired(ctx, now)
				if hkServer != nil {
					if n := hkServer.ReapExpired(ctx, now); n > 0 {
						log.Printf("housekeeper: reaped %d run container(s)", n)
					}
				}
			}
		}
	}()

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
		if hkHTTP != nil {
			_ = hkHTTP.Shutdown(shutdownCtx)
		}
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
	if root := strings.TrimSpace(os.Getenv("BROKER_WORKSPACES_ROOT")); root != "" {
		p.WorkspacesRoot = root
	}
	if v, err := strconv.Atoi(os.Getenv("BROKER_MAX_EXEC_SECONDS")); err == nil && v > 0 {
		p.MaxExecSeconds = v
	}
	if v, err := strconv.Atoi(os.Getenv("BROKER_DEFAULT_EXEC_SECONDS")); err == nil && v > 0 {
		p.DefaultExecSeconds = v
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

// loadHousekeeperPolicyFromEnv reads the housekeeper profile. Without BROKER_HOUSEKEEPER_IMAGE the profile stays
// disabled (no socket, no container).
func loadHousekeeperPolicyFromEnv() sandboxbroker.HousekeeperPolicy {
	p := sandboxbroker.DefaultHousekeeperPolicy()
	p.Image = strings.TrimSpace(os.Getenv("BROKER_HOUSEKEEPER_IMAGE"))
	if v := strings.TrimSpace(os.Getenv("BROKER_HOUSEKEEPER_RUNTIME")); v != "" {
		p.Runtime = v
	}
	if v := strings.TrimSpace(os.Getenv("BROKER_HOUSEKEEPER_NETWORK")); v != "" {
		p.Network = v
	}
	if v := strings.TrimSpace(os.Getenv("BROKER_HOUSEKEEPER_EGRESS_PROXY_URL")); v != "" {
		p.EgressProxyURL = v
	}
	if v := strings.TrimSpace(os.Getenv("BROKER_HOUSEKEEPER_NO_PROXY")); v != "" {
		p.NoProxy = v
	}
	if hosts := sandboxbroker.HousekeeperHosts(os.Getenv("BROKER_HOUSEKEEPER_PIN_HOSTS")); len(hosts) > 0 {
		p.PinHosts = hosts
	}
	if v, err := strconv.Atoi(os.Getenv("BROKER_HOUSEKEEPER_MAX_CONCURRENT")); err == nil && v > 0 {
		p.MaxConcurrent = v
	}
	if v, err := strconv.ParseInt(os.Getenv("BROKER_HOUSEKEEPER_MEMORY_MB"), 10, 64); err == nil && v > 0 {
		p.MemoryBytes = v * 1024 * 1024
	}
	if v, err := strconv.ParseFloat(os.Getenv("BROKER_HOUSEKEEPER_CPUS"), 64); err == nil && v > 0 {
		p.NanoCPUs = int64(v * 1_000_000_000)
	}
	if v, err := strconv.ParseInt(os.Getenv("BROKER_HOUSEKEEPER_PIDS"), 10, 64); err == nil && v > 0 {
		p.PidsLimit = v
	}
	if v, err := strconv.Atoi(os.Getenv("BROKER_HOUSEKEEPER_TTL_SECONDS")); err == nil && v > 0 {
		p.TTLSeconds = v
	}
	if v, err := strconv.Atoi(os.Getenv("BROKER_HOUSEKEEPER_MAX_TIME_SECONDS")); err == nil && v > 0 {
		p.MaxTimeSeconds = v
	}
	if v, err := strconv.ParseFloat(os.Getenv("BROKER_HOUSEKEEPER_MAX_COST_USD"), 64); err == nil && v > 0 {
		p.MaxCostUSD = v
	}
	if v, err := strconv.Atoi(os.Getenv("BROKER_HOUSEKEEPER_EXITED_RETENTION_SECONDS")); err == nil && v > 0 {
		p.ExitedRetentionSeconds = v
	}
	if p.Enabled() && p.TTLSeconds <= p.MaxTimeSeconds {
		log.Fatalf("BROKER_HOUSEKEEPER_TTL_SECONDS (%d) must exceed BROKER_HOUSEKEEPER_MAX_TIME_SECONDS (%d)", p.TTLSeconds, p.MaxTimeSeconds)
	}
	return p
}

func envOr(k, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return fallback
}
