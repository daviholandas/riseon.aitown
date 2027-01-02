package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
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
	// Optional: the health feed of the host watchdog, and the sandbox limit of the broker.
	cfg.HealthDir = os.Getenv("DISPATCHER_HEALTH_DIR")
	if limit := os.Getenv("DISPATCHER_SANDBOX_MAX_MB"); limit != "" {
		if cfg.SandboxMaxMB, err = strconv.Atoi(limit); err != nil || cfg.SandboxMaxMB < 0 {
			return errors.New("invalid DISPATCHER_SANDBOX_MAX_MB")
		}
	}
	cfg.StaticDir = env("DISPATCHER_STATIC", "/srv/dashboard")
	cfg.Revision = os.Getenv("DISPATCHER_REVISION")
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
	servers := []*http.Server{h}
	listeners := []net.Listener{}
	var telegramKeyHash [32]byte
	telegramEnabled := false
	if path := os.Getenv("DISPATCHER_TELEGRAM_SOCKET"); path != "" {
		owner, err := strconv.ParseInt(os.Getenv("DISPATCHER_TELEGRAM_OWNER"), 10, 64)
		if err != nil {
			return errors.New("invalid Telegram command owner ID")
		}
		key, err := os.ReadFile(filepath.Join(filepath.Dir(path), "caller-key"))
		if err != nil {
			return errors.New("could not read the Telegram command key")
		}
		handler, err := service.TelegramHandler(owner, strings.TrimSpace(string(key)))
		telegramKeyHash = sha256.Sum256([]byte(strings.TrimSpace(string(key))))
		telegramEnabled = true
		clear(key)
		if err != nil {
			return err
		}
		socket, err := listenTelegram(path)
		if err != nil {
			return err
		}
		defer socket.Close()
		listeners = append(listeners, socket)
		servers = append(servers, &http.Server{Handler: handler, ReadHeaderTimeout: 3 * time.Second,
			ReadTimeout: 5 * time.Second, IdleTimeout: 5 * time.Second, MaxHeaderBytes: 4096,
			BaseContext: h.BaseContext})
	}
	if path := os.Getenv("DISPATCHER_GITHUB_SOCKET"); path != "" {
		socket, err := listenPrivateSocket(path, "agent GitHub")
		if err != nil {
			return err
		}
		defer socket.Close()
		listeners = append(listeners, socket)
		servers = append(servers, &http.Server{Handler: service.AgentGitHubHandler(), ReadHeaderTimeout: 3 * time.Second,
			ReadTimeout: 5 * time.Second, IdleTimeout: 5 * time.Second, MaxHeaderBytes: 4096,
			BaseContext: h.BaseContext})
	}
	if path := os.Getenv("DISPATCHER_COORDINATOR_SOCKET"); path != "" {
		if cfg.AgentsSocket == "" || !telegramEnabled {
			return errors.New("coordinator requires the agent runtime and Telegram commands")
		}
		key, err := os.ReadFile(filepath.Join(filepath.Dir(path), "caller-key"))
		if err != nil {
			return errors.New("could not read the coordinator key")
		}
		secret := strings.TrimSpace(string(key))
		clear(key)
		keyHash := sha256.Sum256([]byte(secret))
		if subtle.ConstantTimeCompare(keyHash[:], telegramKeyHash[:]) == 1 {
			return errors.New("coordinator and Telegram keys must differ")
		}
		handler, err := service.CoordinatorHandler(secret)
		if err != nil {
			return err
		}
		socket, err := listenCoordinator(path)
		if err != nil {
			return err
		}
		defer socket.Close()
		listeners = append(listeners, socket)
		servers = append(servers, &http.Server{Handler: handler, ReadHeaderTimeout: 3 * time.Second,
			ReadTimeout: 5 * time.Second, IdleTimeout: 5 * time.Second, MaxHeaderBytes: 4096,
			BaseContext: h.BaseContext})
	}
	pollDone := make(chan struct{})
	go func() { defer close(pollDone); service.Run(ctx, 15*time.Second) }()
	httpDone := make(chan error, len(servers))
	go func() { httpDone <- h.ListenAndServe() }()
	for i, listener := range listeners {
		go func() { httpDone <- servers[i+1].Serve(listener) }()
	}
	select {
	case err = <-httpDone:
		cancel()
	case <-ctx.Done():
	}
	shutdown, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	var shutdownErr error
	for _, server := range servers {
		shutdownErr = errors.Join(shutdownErr, server.Shutdown(shutdown))
	}
	<-pollDone
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return shutdownErr
}

func listenTelegram(path string) (net.Listener, error) {
	return listenPrivateSocket(path, "Telegram command")
}

func listenCoordinator(path string) (net.Listener, error) {
	return listenPrivateSocket(path, "coordinator")
}

func listenPrivateSocket(path, name string) (net.Listener, error) {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode().Type() != os.ModeSocket {
			return nil, fmt.Errorf("%s socket path is occupied", name)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	socket, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		_ = socket.Close()
		return nil, err
	}
	return socket, nil
}
