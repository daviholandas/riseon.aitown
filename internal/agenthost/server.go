package agenthost

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/sys/unix"
)

const maxLine = 32 << 20

type message struct {
	Type    string            `json:"type"`
	RunID   string            `json:"run_id,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Files   map[string][]byte `json:"files,omitempty"`
	MCP     string            `json:"mcp,omitempty"`
	WorkDir string            `json:"work_dir,omitempty"`
	Conn    string            `json:"conn,omitempty"`
	Data    json.RawMessage   `json:"data,omitempty"`
	Code    int               `json:"code,omitempty"`
	Message string            `json:"message,omitempty"`
}
type writer struct {
	mu   sync.Mutex
	conn net.Conn
}

func (w *writer) send(m message) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return json.NewEncoder(w.conn).Encode(m)
}
func scan(r io.Reader) *bufio.Scanner {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 64<<10), maxLine)
	return s
}

// Serve removes stale work directories while holding an exclusive lock and serves until ctx ends.
func Serve(ctx context.Context, socket, root string, cfg Config) error {
	if cfg.MaxProcesses < 1 || !filepath.IsAbs(cfg.Program) {
		return errors.New("invalid host configuration")
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	if err := os.Chmod(root, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(root, ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return err
	}
	defer unix.Flock(int(lock.Fd()), unix.LOCK_UN)
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() != ".lock" {
			if err = os.RemoveAll(filepath.Join(root, e.Name())); err != nil {
				return err
			}
		}
	}
	home := &home{cfg: cfg}
	// Data of runs that a crash left goes now. An error here does not stop the server: each start tries again.
	if err = reset(cfg); err != nil {
		log.Printf("agent-host: reset: %v", err)
	}
	if err = os.MkdirAll(filepath.Dir(socket), 0700); err != nil {
		return err
	}
	if err = os.Remove(socket); err != nil && !os.IsNotExist(err) {
		return err
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	defer ln.Close()
	defer os.Remove(socket)
	if err = os.Chmod(socket, 0600); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	sem := make(chan struct{}, cfg.MaxProcesses)
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer conn.Close()
			stop := context.AfterFunc(ctx, func() { conn.Close() })
			defer stop()
			handle(conn, root, home, sem)
		}()
	}
}
func handle(conn net.Conn, root string, home *home, sem chan struct{}) {
	cfg := home.cfg
	s := scan(conn)
	if !s.Scan() {
		return
	}
	var req message
	w := &writer{conn: conn}
	if json.Unmarshal(s.Bytes(), &req) != nil {
		return
	}
	switch req.Type {
	case "health":
		_ = w.send(message{Type: "health"})
		return
	case "login":
		login(w, cfg)
		return
	case "start":
	default:
		_ = w.send(message{Type: "error", Message: "invalid request"})
		return
	}
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	default:
		_ = w.send(message{Type: "error", Message: "process limit reached"})
		return
	}
	if err := home.enter(); err != nil {
		_ = w.send(message{Type: "error", Message: "cannot prepare the home of the CLI"})
		return
	}
	defer home.leave()
	if err := run(conn, s, w, root, cfg, req); err != nil {
		_ = w.send(message{Type: "error", Message: "cannot start process"})
	}
}
