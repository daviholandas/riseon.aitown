package sandboxbroker

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Server exposes the restricted Sandbox Broker HTTP API over Unix socket or loopback.
type Server struct {
	policy  Policy
	runtime ContainerRuntime

	mu        sync.Mutex
	deadlines map[string]time.Time
}

// NewServer constructs a broker HTTP server with the given policy and runtime backend.
func NewServer(policy Policy, runtime ContainerRuntime) *Server {
	return &Server{
		policy:    policy,
		runtime:   runtime,
		deadlines: make(map[string]time.Time),
	}
}

// Handler returns the HTTP handler for sandbox lifecycle endpoints.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealth)
	mux.HandleFunc("/v1/sandboxes", s.handleSandboxes)
	mux.HandleFunc("/v1/sandboxes/", s.handleSandboxItem)
	return mux
}

// ReapExpired stops and deletes sandboxes whose TTL has elapsed.
func (s *Server) ReapExpired(ctx context.Context, now time.Time) int {
	s.mu.Lock()
	var expired []string
	for id, dl := range s.deadlines {
		if !now.Before(dl) {
			expired = append(expired, id)
		}
	}
	s.mu.Unlock()

	reaped := 0
	for _, id := range expired {
		if err := s.runtime.Remove(ctx, id); err == nil {
			s.mu.Lock()
			delete(s.deadlines, id)
			s.mu.Unlock()
			reaped++
		}
	}
	return reaped
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"runtime":        s.policy.Runtime,
		"max_concurrent": s.policy.MaxConcurrent,
	})
}

func (s *Server) handleSandboxes(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		items, err := s.runtime.List(r.Context())
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"sandboxes": items})

	case http.MethodPost:
		var req CreateRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON: %v", err))
			return
		}
		spec, err := s.policy.ValidateAndBuild(req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		existing, err := s.runtime.List(r.Context())
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		active := 0
		for _, item := range existing {
			if item.State == "running" {
				active++
			}
		}
		if s.policy.MaxConcurrent > 0 && active >= s.policy.MaxConcurrent {
			writeError(w, http.StatusTooManyRequests, fmt.Sprintf("concurrency limit reached (%d active sandboxes)", active))
			return
		}
		info, err := s.runtime.CreateAndStart(r.Context(), spec)
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		s.mu.Lock()
		s.deadlines[info.ID] = time.Now().Add(time.Duration(spec.TTLSeconds) * time.Second)
		s.mu.Unlock()
		writeJSON(w, http.StatusCreated, info)

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleSandboxItem(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/")
	if rest == "" {
		writeError(w, http.StatusNotFound, "missing sandbox id")
		return
	}
	if strings.HasSuffix(rest, "/exec") {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		id := strings.TrimSuffix(rest, "/exec")
		if id == "" || strings.Contains(id, "/") {
			writeError(w, http.StatusBadRequest, "invalid sandbox id")
			return
		}
		var req ExecRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON: %v", err))
			return
		}
		ctx := r.Context()
		if req.TimeoutSeconds > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, time.Duration(req.TimeoutSeconds)*time.Second)
			defer cancel()
		}
		res, err := s.runtime.Exec(ctx, id, req)
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
		return
	}

	if strings.Contains(rest, "/") {
		writeError(w, http.StatusNotFound, "unknown endpoint")
		return
	}
	if r.Method != http.MethodDelete {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if err := s.runtime.Remove(r.Context(), rest); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	s.mu.Lock()
	delete(s.deadlines, rest)
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"removed": true, "id": rest})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
