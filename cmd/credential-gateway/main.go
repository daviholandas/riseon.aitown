// Command credential-gateway holds the Hub's provider and platform credentials outside the Hermes container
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

// legacyImportTokenEnv was the personal-access-token variable replaced by the GitHub App; it is never read.
const legacyImportTokenEnv = "AITOWN_IMPORT_GITHUB_TOKEN"

// legacyImportRepositoriesEnv was the static owner/repo allowlist. Importable repositories are now the live
// repository membership of the GitHub App installation, so the variable is never read.
const legacyImportRepositoriesEnv = "AITOWN_IMPORT_GITHUB_REPOSITORIES"

func main() {
	listenAddr := envOr("CREDENTIAL_GATEWAY_LISTEN", ":8080")
	routesPath := envOr("CREDENTIAL_GATEWAY_ROUTES", "/etc/aitown/credential-gateway/routes.yaml")

	cfg, err := credgateway.LoadConfig(routesPath, os.Getenv)
	if err != nil {
		log.Fatalf("load credential gateway routes: %v", err)
	}
	// The secrets now live only in the route table; drop them from this process environment as well.
	for _, r := range cfg.Routes {
		for _, name := range r.SecretEnvNames() {
			_ = os.Unsetenv(name)
		}
	}
	// Private imports authenticate only through the GitHub App; a leftover personal access token is ignored and dropped.
	if _, legacy := os.LookupEnv(legacyImportTokenEnv); legacy {
		log.Printf("%s is set but ignored: private GitHub imports use the GitHub App only, there is no token fallback", legacyImportTokenEnv)
		_ = os.Unsetenv(legacyImportTokenEnv)
	}
	// The repository list no longer authorises anything: GitHub installation membership is checked live per import.
	if _, legacy := os.LookupEnv(legacyImportRepositoriesEnv); legacy {
		log.Printf("%s is set but ignored: importable repositories are the live repositories of the GitHub App installation, manage them in GitHub", legacyImportRepositoriesEnv)
		_ = os.Unsetenv(legacyImportRepositoriesEnv)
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
