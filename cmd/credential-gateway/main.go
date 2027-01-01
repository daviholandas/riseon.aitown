// Command credential-gateway holds the Bright's provider and platform credentials outside the Hermes container
// and injects them on fixed upstream routes (see internal/credgateway and docs/en/adr/0010-credential-gateway.md).
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/credgateway"
)

// repository membership of the GitHub App installation, so the variable is never read.

func main() {
	listenAddr := envOr("CREDENTIAL_GATEWAY_LISTEN", ":8080")
	routesPath := envOr("CREDENTIAL_GATEWAY_ROUTES", "/etc/aitown/credential-gateway/routes.yaml")

	cfg, err := credgateway.LoadConfig(routesPath, os.Getenv)
	if err != nil {
		log.Fatalf("load credential gateway routes: %v", err)
	}
	// The secrets now live only in the route table; drop them from this process environment as well.
	for _, r := range cfg.Routes {
		if r.CredentialEnv != "" {
			_ = os.Unsetenv(r.CredentialEnv)
		}
		if r.CallerKeyEnv != "" {
			_ = os.Unsetenv(r.CallerKeyEnv)
		}
		if r.ChatIDEnv != "" {
			_ = os.Unsetenv(r.ChatIDEnv)
		}
	}
	gw, err := credgateway.New(cfg, nil)
	if err != nil {
		log.Fatalf("initialize credential gateway: %v", err)
	}

	srv := &http.Server{
		Addr:              listenAddr,
		Handler:           gw,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	// The agent runtime has no network: when CREDENTIAL_GATEWAY_DIGEST_SOCKET is set it reaches the read-only
	// image-digest lookup on that Unix socket, where no credential route is served.
	if socket := strings.TrimSpace(os.Getenv(credgateway.DigestSocketEnv)); socket != "" {
		ln, err := credgateway.ListenDigestSocket(socket)
		if err != nil {
			log.Fatalf("listen image digest socket: %v", err)
		}
		digestSrv := &http.Server{
			Handler:           gw.DigestSocketHandler(),
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       120 * time.Second,
			MaxHeaderBytes:    64 << 10,
		}
		go func() {
			<-ctx.Done()
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = digestSrv.Shutdown(shutdownCtx)
		}()
		go func() {
			if err := digestSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Printf("image digest socket error: %v", err)
			}
		}()
		log.Printf("image digest socket listening on %s", socket)
	}

	log.Printf("credential-gateway listening on %s (enabled routes: %s)", listenAddr, strings.Join(gw.EnabledRoutes(), ", "))
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("credential gateway error: %v", err)
	}
}

func envOr(k, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return fallback
}
