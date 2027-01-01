package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"
)

// The agent runtime keeps the receipts and traces of the Hermes runner, so the same client reads them. What
// differs is the request of a run and the list of CLIs (docs/v2/agent-runtime.md).

type agentRunRequest struct {
	ID             string `json:"id"`
	Role           string `json:"role"`
	CLI            string `json:"cli"`
	Model          string `json:"model"`
	Prompt         string `json:"prompt"`
	TokenLimit     int64  `json:"token_limit,omitempty"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
	MemoryMB       int    `json:"memory_mb,omitempty"`
}

func (r runner) startAgentRun(ctx context.Context, body agentRunRequest) (result, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return result{}, err
	}
	return r.send(ctx, http.MethodPost, "/runs", b)
}

// cliModelCheck is the result of the last check of one model.
type cliModelCheck struct {
	Model     string    `json:"model"`
	OK        bool      `json:"ok"`
	CheckedAt time.Time `json:"checked_at,omitzero"`
	Error     string    `json:"error"`
}

// cliStatus is one entry of GET /clis. CheckOK means that a check of the version in use passed with some model.
type cliStatus struct {
	CLI        string    `json:"cli"`
	Version    string    `json:"version"`
	Available  bool      `json:"available"`
	SignedIn   bool      `json:"signed_in"`
	ExpiresAt  time.Time `json:"expires_at,omitzero"`
	CheckedAt  time.Time `json:"checked_at,omitzero"`
	CheckOK    bool      `json:"check_ok"`
	CheckError string    `json:"check_error"`
	Running    int       `json:"running"`
	MaxRuns    int       `json:"max_runs"`
	// Models only warns the owner: a model never tested does not take the CLI away.
	Models []cliModelCheck `json:"models"`
}

// model returns the last check of one model. The empty model is the default of the CLI.
func (c cliStatus) model(name string) (cliModelCheck, bool) {
	n := slices.IndexFunc(c.Models, func(m cliModelCheck) bool { return m.Model == name })
	if n < 0 {
		return cliModelCheck{}, false
	}
	return c.Models[n], true
}

const (
	cliListTimeout = 3 * time.Second
	cliCheckWait   = 150 * time.Second
	maxCLIBody     = 64 << 10
)

func (r runner) listCLIs(ctx context.Context) ([]cliStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, cliListTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://runner/clis", nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		CLIs []cliStatus `json:"clis"`
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, errors.New("agent runtime unavailable")
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCLIBody+1))
	if resp.StatusCode != http.StatusOK || err != nil || len(data) > maxCLIBody || json.Unmarshal(data, &out) != nil {
		return nil, errors.New("invalid agent runtime CLI list")
	}
	return out.CLIs, nil
}

// checkCLI runs one short task with the real login of a CLI. The answer is the object of GET /clis, about the
// model that was asked: either the whole list or the entry of that CLI.
func (r runner) checkCLI(ctx context.Context, cli, model string) (cliStatus, int, error) {
	payload, err := json.Marshal(map[string]string{"model": model})
	if err != nil {
		return cliStatus{}, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://runner/clis/"+cli+"/check", bytes.NewReader(payload))
	if err != nil {
		return cliStatus{}, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.clientWithTimeout(cliCheckWait).Do(req)
	if err != nil {
		return cliStatus{}, 0, errors.New("agent runtime unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return cliStatus{}, resp.StatusCode, errors.New("agent runtime refused the check")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCLIBody+1))
	if err != nil || len(data) > maxCLIBody {
		return cliStatus{}, resp.StatusCode, errors.New("invalid check answer")
	}
	var out struct {
		cliStatus
		CLIs []cliStatus `json:"clis"`
	}
	if json.Unmarshal(data, &out) != nil {
		return cliStatus{}, resp.StatusCode, errors.New("invalid check answer")
	}
	if out.CLI == cli {
		return out.cliStatus, resp.StatusCode, nil
	}
	if n := slices.IndexFunc(out.CLIs, func(c cliStatus) bool { return c.CLI == cli }); n >= 0 {
		return out.CLIs[n], resp.StatusCode, nil
	}
	return cliStatus{}, resp.StatusCode, errors.New("check answer without the CLI")
}

// healthy asks the agent runtime whether it serves.
func (r runner) healthy(ctx context.Context) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://runner/healthz", nil)
	if err != nil {
		return false
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// noRuntime answers 404 to everything: a run of the agent runtime is gone when the dispatcher no longer has one.
type noRuntime struct{}

func (noRuntime) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(bytes.NewReader(nil)), Header: http.Header{}, Request: r}, nil
}

// runRoutes remembers which runs belong to the agent runtime. Run IDs alone reach the stop and trace calls, some
// of them without the state lock, so the set has its own.
type runRoutes struct {
	mu    sync.Mutex
	agent map[string]bool
}

func (rt *runRoutes) add(runID string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.agent == nil {
		rt.agent = map[string]bool{}
	}
	rt.agent[runID] = true
}

func (rt *runRoutes) isAgent(runID string) bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.agent[runID]
}

func isRuntimeCLI(cli string) bool { return slices.Contains(runtimeCLIs, cli) }

// runnerFor picks the server that holds a run.
func (s *Service) runnerFor(runID string) runner {
	if !s.routes.isAgent(runID) {
		return s.runner
	}
	if !s.agentMode() {
		return runner{&http.Client{Transport: noRuntime{}}}
	}
	return s.agentRuntime
}

// agentMode reports whether the agent runtime is configured. Without it every run goes to Hermes as before.
func (s *Service) agentMode() bool { return s.agentRuntime.client != nil }
