package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/egressproxy"
)

func main() {
	listenAddr := envOr("EGRESS_PROXY_LISTEN", ":3128")
	allowlistPath := envOr("EGRESS_ALLOWLIST_PATH", "/etc/aitown/egress-allowlist.yaml")

	cfg, err := egressproxy.LoadConfig(allowlistPath)
	if err != nil {
		log.Fatalf("load egress allowlist: %v", err)
	}

	extraDomains := splitCSV(os.Getenv("EGRESS_EXTRA_ALLOWED_DOMAINS"))
	extraTailnet := splitCSV(os.Getenv("EGRESS_EXTRA_TAILNET_HOSTS"))
	if len(extraDomains) > 0 || len(extraTailnet) > 0 {
		if err := cfg.AddExtraHosts(extraDomains, extraTailnet); err != nil {
			log.Fatalf("apply extra allowlist hosts: %v", err)
		}
	}

	px, err := egressproxy.New(cfg)
	if err != nil {
		log.Fatalf("initialize egress proxy: %v", err)
	}

	srv := &http.Server{
		Addr:              listenAddr,
		Handler:           px,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       time.Duration(cfg.IdleTimeoutSeconds) * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	log.Printf("sandbox-egress-proxy listening on %s (%d domains, %d tailnet hosts)",
		listenAddr, len(cfg.AllowedDomains), len(cfg.AllowedTailnetHosts))
	listener, err := net.Listen("tcp", listenAddr)
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	if err := srv.Serve(egressproxy.BoundedListener{Listener: listener}); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("egress proxy error: %v", err)
	}
}

func envOr(k, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return fallback
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}
