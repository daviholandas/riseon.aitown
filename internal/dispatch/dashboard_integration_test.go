package dispatch

import (
	"context"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Run against the built dashboard (`make dashboard-build`) and its Chrome test driver, for example
// DISPATCHER_DASHBOARD=/path/to/web/dashboard go test -run TestDashboardIntegration ./internal/dispatch
func TestDashboardIntegration(t *testing.T) {
	staticDir := os.Getenv("DISPATCHER_DASHBOARD")
	if staticDir == "" {
		t.Skip("set DISPATCHER_DASHBOARD to the dashboard directory")
	}
	staticDir, err := filepath.Abs(staticDir)
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t)
	f.f.i.Body += specMarker + testSpec
	tick(f, 1)
	f.s.cfg.StaticDir = filepath.Join(staticDir, "dist")
	server := httptest.NewUnstartedServer(nil)
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	f.s.auth, err = newAuth("https://"+server.Listener.Addr().String(), f.cfg.PasswordHash)
	if err != nil {
		server.Close()
		t.Fatal(err)
	}
	server.Config.Handler = f.s.Handler()
	server.StartTLS()
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "node", "testdata/dashboard-integration.mjs", server.URL, staticDir).CombinedOutput()
	if err != nil {
		t.Fatalf("Chrome integration: %v\n%s", err, out)
	}
	t.Log(string(out))
}
