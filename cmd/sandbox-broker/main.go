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
	socketPath := envOr("BROKER_SOCKET", "/run/sandbox-broker/broker.sock")
	if len(os.Args) == 2 && os.Args[1] == "healthcheck" {
		if err := checkHealth(socketPath); err != nil {
			log.Fatalf("sandbox-broker healthcheck: %v", err)
		}
		return
	}
	policy := loadPolicyFromEnv()
	runtime := sandboxbroker.NewDockerClient(os.Getenv("DOCKER_HOST"))
	srv := sandboxbroker.NewServer(policy, runtime)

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

	if cleaned := srv.CleanOrphanReadOnlyCaches(ctx); cleaned > 0 {
		log.Printf("removed %d orphan read-only cache director(ies)", cleaned)
	}
	// Sandboxes that died while the broker was down still carry their exit state in Docker: record how they ended
	// now, so exec on them answers with the cause instead of a bare "not found".
	srv.ReapExpired(ctx, time.Now())

	go func() {
		reapTicker := time.NewTicker(30 * time.Second)
		cacheTicker := time.NewTicker(5 * time.Second)
		defer reapTicker.Stop()
		defer cacheTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-reapTicker.C:
				srv.ReapExpired(ctx, now)
			case <-cacheTicker.C:
				srv.EnforceCacheLimits(ctx)
			}
		}
	}()

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
	}()

	log.Printf("sandbox-broker listening on unix://%s (runtime=%s, max_concurrent=%d, max_memory=%d MiB + %d MiB swap, max_total_memory=%d MiB)",
		socketPath, policy.Runtime, policy.MaxConcurrent, policy.MaxMemoryBytes/(1024*1024),
		min(policy.MaxSwapBytes, policy.MaxMemoryBytes/4)/(1024*1024), policy.MaxTotalMemoryBytes/(1024*1024))
	if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("serve error: %v", err)
	}
}

func checkHealth(socketPath string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	dialer := net.Dialer{}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socketPath)
		},
		DisableKeepAlives: true,
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New(resp.Status)
	}
	return nil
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
	// The pool every open sandbox shares: a sandbox that does not fit is refused with 429, not queued here. Without
	// the variable only the count and the per-sandbox limit apply; a value that is not a positive number leaves room
	// for one full sandbox, never for an unlimited sum.
	if raw := os.Getenv("BROKER_MAX_TOTAL_MEMORY_MB"); raw != "" {
		p.MaxTotalMemoryBytes = p.MaxMemoryBytes
		if mb, err := strconv.ParseInt(raw, 10, 64); err == nil && mb > 0 {
			p.MaxTotalMemoryBytes = mb * 1024 * 1024
		}
	}
	if mb, err := strconv.ParseInt(os.Getenv("BROKER_MAX_SWAP_MB"), 10, 64); err == nil && mb >= 0 {
		p.MaxSwapBytes = mb * 1024 * 1024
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
	if mb, err := strconv.ParseInt(os.Getenv("BROKER_MAX_RO_CACHE_MB"), 10, 64); err == nil && mb > 0 {
		p.MaxReadOnlyCacheBytes = mb * 1024 * 1024
	}
	return p
}

func envOr(k, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return fallback
}
