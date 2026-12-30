package sandboxbroker

import (
	"context"
	"encoding/json"
	"errors"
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

	// createMu serializes the concurrency check and container creation (no TOCTOU over MaxConcurrent).
	createMu sync.Mutex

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
		info, status, err := s.createLocked(r.Context(), spec, req.WorkspaceReadOnly)
		if err != nil {
			writeError(w, status, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, info)

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// createLocked checks the concurrency limit and creates the sandbox under createMu.
func (s *Server) createLocked(ctx context.Context, spec ValidatedSpec, readOnly bool) (SandboxInfo, int, error) {
	s.createMu.Lock()
	defer s.createMu.Unlock()

	existing, err := s.runtime.List(ctx)
	if err != nil {
		return SandboxInfo{}, http.StatusBadGateway, err
	}
	active := 0
	for _, item := range existing {
		switch item.State {
		case "created", "running", "restarting", "paused":
			active++
		}
	}
	if s.policy.MaxConcurrent > 0 && active >= s.policy.MaxConcurrent {
		return SandboxInfo{}, http.StatusTooManyRequests, fmt.Errorf("concurrency limit reached (%d active sandboxes)", active)
	}
	created, err := s.policy.ensureWorkspace(spec.TaskID, readOnly)
	if err != nil {
		return SandboxInfo{}, http.StatusInternalServerError, fmt.Errorf("prepare workspace: %w", err)
	}
	info, err := s.runtime.CreateAndStart(ctx, spec)
	if err != nil {
		if created {
			s.policy.removeNewWorkspace(spec.TaskID)
		}
		return SandboxInfo{}, http.StatusBadGateway, err
	}
	s.mu.Lock()
	s.deadlines[info.ID] = time.Now().Add(time.Duration(spec.TTLSeconds) * time.Second)
	s.mu.Unlock()
	return info, http.StatusCreated, nil
}

// resolveManaged inspects ref and returns it only if it is a broker-managed runsc sandbox.
// Any other container (or a missing one) yields ok=false so the API never confirms other containers exist.
func (s *Server) resolveManaged(w http.ResponseWriter, ctx context.Context, ref string) (ContainerInfo, bool) {
	info, err := s.runtime.Inspect(ctx, ref)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeError(w, http.StatusNotFound, "sandbox not found")
		} else {
			writeError(w, http.StatusBadGateway, "inspect failed")
		}
		return ContainerInfo{}, false
	}
	if info.Labels[ManagedByLabel] != ManagedByValue || info.Runtime != s.policy.Runtime || info.ID == "" {
		writeError(w, http.StatusNotFound, "sandbox not found")
		return ContainerInfo{}, false
	}
	return info, true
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
		if len(req.Command) == 0 {
			writeError(w, http.StatusBadRequest, "exec command cannot be empty")
			return
		}
		// Request-shape errors are the caller's (400); the runtime re-validates env as defence in depth.
		if _, err := validateEnv(req.Env); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		timeout, err := s.policy.ResolveExecTimeout(req.TimeoutSeconds)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		info, ok := s.resolveManaged(w, r.Context(), id)
		if !ok {
			return
		}
		taskID := info.Labels[TaskIDLabel]
		if !taskIDRegexp.MatchString(taskID) {
			writeError(w, http.StatusNotFound, "sandbox not found")
			return
		}
		workdir, err := sanitizeWorkspaceSubpath(taskID, req.Workdir)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		execReq := ExecRequest{
			Command:        WrapWithTimeout(req.Command, timeout),
			Workdir:        workdir,
			Env:            req.Env,
			TimeoutSeconds: timeout,
		}
		// The in-container `timeout` kills the process; this context is only a backstop for the stream.
		ctx, cancel := context.WithTimeout(r.Context(), time.Duration(timeout+ExecKillAfterSeconds+ExecStreamGraceSeconds)*time.Second)
		defer cancel()
		started := time.Now()
		res, err := s.runtime.Exec(ctx, info.ID, execReq)
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		if (res.ExitCode == 124 || res.ExitCode == 137) && time.Since(started) >= time.Duration(timeout)*time.Second-time.Second {
			res.TimedOut = true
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
	info, ok := s.resolveManaged(w, r.Context(), rest)
	if !ok {
		return
	}
	if err := s.runtime.Remove(r.Context(), info.ID); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	s.mu.Lock()
	delete(s.deadlines, info.ID)
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"removed": true, "id": info.ID})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
