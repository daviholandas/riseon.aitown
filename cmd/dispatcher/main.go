package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/dispatch"
	"gopkg.in/yaml.v3"
)

func main() {
	// `dispatcher check-config` reads and validates the configuration file and nothing else: no App key, no
	// password hash, no network, no state. The installer runs it before touching a node.
	if len(os.Args) > 1 && os.Args[1] == "check-config" {
		if err := checkConfig(env("DISPATCHER_CONFIG", "/etc/aitown/dispatcher.yaml")); err != nil {
			fmt.Fprintf(os.Stderr, "dispatcher: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func checkConfig(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	y := yaml.NewDecoder(io.LimitReader(f, 1<<20))
	y.KnownFields(true)
	var cfg dispatch.Config
	if err := y.Decode(&cfg); err != nil {
		return fmt.Errorf("invalid dispatcher configuration: %w", err)
	}
	return dispatch.ValidateConfig(&cfg)
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func run() error {
	f, err := os.Open(env("DISPATCHER_CONFIG", "/etc/aitown/dispatcher.yaml"))
	if err != nil {
		return err
	}
	y := yaml.NewDecoder(io.LimitReader(f, 1<<20))
	y.KnownFields(true)
	var cfg dispatch.Config
	err = y.Decode(&cfg)
	_ = f.Close()
	if err != nil {
		return errors.New("invalid dispatcher configuration YAML")
	}
	cfg.PasswordHash = os.Getenv("DISPATCHER_PASSWORD_HASH")
	cfg.StateDir = env("DISPATCHER_STATE", "/var/lib/aitown/dispatcher")
	cfg.Workspaces = env("DISPATCHER_WORKSPACES", "/workspaces")
	cfg.Socket = env("DISPATCHER_RUNNER_SOCKET", "/run/hermes-runner/runner.sock")
	// Optional: with it, roles run on agent CLIs through the agent runtime.
	cfg.AgentsSocket = os.Getenv("DISPATCHER_AGENTS_SOCKET")
	cfg.StaticDir = env("DISPATCHER_STATIC", "/srv/dashboard")
	cfg.MetricsToken = os.Getenv("DISPATCHER_METRICS_TOKEN")
	cfg.NotifyKey = os.Getenv("DISPATCHER_NOTIFY_KEY")
	key, err := os.ReadFile(env("DISPATCHER_APP_KEY", "/run/secrets/dispatcher-app.pem"))
	if err != nil {
		return errors.New("could not read dispatcher GitHub App key")
	}
	defer clear(key)
	g, err := dispatch.NewGitHub(os.Getenv("DISPATCHER_APP_ID"), os.Getenv("DISPATCHER_INSTALLATION_ID"), key)
	if err != nil {
		return err
	}
	clear(key)
	service, err := dispatch.New(cfg, g)
	if err != nil {
		return err
	}
	defer service.Close()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	h := &http.Server{Addr: env("DISPATCHER_LISTEN", ":8080"), Handler: service.Handler(), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	pollDone := make(chan struct{})
	go func() { defer close(pollDone); service.Run(ctx, 15*time.Second) }()
	httpDone := make(chan error, 1)
	go func() { httpDone <- h.ListenAndServe() }()
	select {
	case err = <-httpDone:
		cancel()
	case <-ctx.Done():
	}
	shutdown, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	shutdownErr := h.Shutdown(shutdown)
	<-pollDone
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return shutdownErr
}
