package agenthost

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

type mcpServer struct {
	w        *writer
	listener net.Listener
	server   *http.Server
	endpoint string
	done     chan struct{}
	mu       sync.Mutex
	pending  map[string]chan json.RawMessage
	seq      atomic.Uint64
}

func newMCP(kind, dir string, w *writer) (*mcpServer, error) {
	m := &mcpServer{w: w, done: make(chan struct{}), pending: map[string]chan json.RawMessage{}}
	if kind == "" {
		return m, nil
	}
	var err error
	switch kind {
	case "stdio":
		m.endpoint = filepath.Join(dir, "mcp.sock")
		m.listener, err = net.Listen("unix", m.endpoint)
		if err == nil {
			go m.accept()
		}
	case "http":
		var token [32]byte
		if _, err = rand.Read(token[:]); err != nil {
			return nil, err
		}
		m.listener, err = net.Listen("tcp", "127.0.0.1:0")
		if err == nil {
			path := "/" + hex.EncodeToString(token[:])
			m.endpoint = "http://" + m.listener.Addr().String() + path
			mux := http.NewServeMux()
			mux.HandleFunc(path, m.serveHTTP)
			m.server = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
			go func() { _ = m.server.Serve(m.listener) }()
		}
	default:
		return nil, errors.New("unknown MCP transport")
	}
	if err != nil {
		return nil, err
	}
	return m, nil
}
func (m *mcpServer) close() {
	close(m.done)
	if m.server != nil {
		_ = m.server.Close()
	}
	if m.listener != nil {
		_ = m.listener.Close()
	}
}
func (m *mcpServer) reply(id string, data json.RawMessage) {
	m.mu.Lock()
	ch := m.pending[id]
	if ch != nil {
		delete(m.pending, id)
	}
	m.mu.Unlock()
	if ch != nil {
		ch <- append(json.RawMessage(nil), data...)
	}
}
func (m *mcpServer) request(ctx context.Context, data json.RawMessage) (json.RawMessage, bool, error) {
	var object map[string]json.RawMessage
	if json.Unmarshal(data, &object) != nil || object == nil {
		return nil, false, errors.New("invalid MCP message")
	}
	_, expects := object["id"]
	id := strconv.FormatUint(m.seq.Add(1), 10)
	var ch chan json.RawMessage
	if expects {
		ch = make(chan json.RawMessage, 1)
		m.mu.Lock()
		m.pending[id] = ch
		m.mu.Unlock()
		defer func() { m.mu.Lock(); delete(m.pending, id); m.mu.Unlock() }()
	}
	if err := m.w.send(message{Type: "mcp", Conn: id, Data: data}); err != nil {
		return nil, false, err
	}
	if !expects {
		return nil, false, nil
	}
	select {
	case result := <-ch:
		return result, true, nil
	case <-ctx.Done():
		return nil, false, ctx.Err()
	case <-m.done:
		return nil, false, errors.New("MCP endpoint closed")
	}
}
func (m *mcpServer) accept() {
	for {
		c, err := m.listener.Accept()
		if err != nil {
			return
		}
		go m.serveStdio(c)
	}
}
func (m *mcpServer) serveStdio(c net.Conn) {
	defer c.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	s := scan(c)
	for s.Scan() {
		data := append(json.RawMessage(nil), s.Bytes()...)
		go func() {
			reply, ok, err := m.request(ctx, data)
			if err != nil {
				_ = c.Close()
				return
			}
			if ok {
				mu.Lock()
				_, err = c.Write(append(reply, '\n'))
				mu.Unlock()
				if err != nil {
					_ = c.Close()
				}
			}
		}()
	}
}
func (m *mcpServer) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxLine))
	if err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	reply, ok, err := m.request(r.Context(), b)
	if err != nil {
		http.Error(w, "request failed", http.StatusBadGateway)
		return
	}
	if !ok {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(reply)
}
