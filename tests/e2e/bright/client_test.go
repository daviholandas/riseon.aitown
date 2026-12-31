//go:build e2e

// Package e2e drives the REAL sandbox-broker (gVisor runsc, real Docker) over its Unix socket, exactly as
// Hermes does: uid 1000 in the broker socket group. See nodes/bright/compose.e2e.yaml and tests/e2e/bright/run.sh.
// Stdlib only; no fakes: every assertion is about what happens inside a runsc sandbox.
package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Wire types mirror internal/sandboxbroker (kept local on purpose: the harness is a black-box client).
type sandboxInfo struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	TaskID    string    `json:"task_id"`
	Image     string    `json:"image"`
	Runtime   string    `json:"runtime"`
	State     string    `json:"state"`
	MemoryMB  int64     `json:"memory_mb"`
	ExpiresAt time.Time `json:"expires_at"`
}

type execResult struct {
	ExitCode int    `json:"exit_code"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	TimedOut bool   `json:"timed_out"`
}

type execRequest struct {
	Command        []string          `json:"command"`
	Workdir        string            `json:"workdir,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	TimeoutSeconds int               `json:"timeout_seconds,omitempty"`
}

type createRequest struct {
	TaskID            string  `json:"task_id"`
	Image             string  `json:"image,omitempty"`
	MemoryMB          int64   `json:"memory_mb,omitempty"`
	CPUs              float64 `json:"cpus,omitempty"`
	TTLSeconds        int     `json:"ttl_seconds,omitempty"`
	WorkspaceReadOnly bool    `json:"workspace_read_only,omitempty"`
}

type config struct {
	socket          string
	image           string
	proxyContainer  string
	brokerContainer string
	maxConcurrent   int
	miseTOML        string
	prodMiseTOML    string
}

var cfg config

func envOr(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func TestMain(m *testing.M) {
	cfg = config{
		socket:          envOr("E2E_BROKER_SOCKET", "/run/sandbox-broker/broker.sock"),
		image:           envOr("E2E_SANDBOX_IMAGE", "aitown/sandbox-base:dev"),
		proxyContainer:  envOr("E2E_PROXY_CONTAINER", "aitown-e2e-egress-proxy"),
		brokerContainer: envOr("E2E_BROKER_CONTAINER", "aitown-e2e-broker"),
		miseTOML:        envOr("E2E_MISE_TOML", "mise.e2e.toml"),
		prodMiseTOML:    envOr("E2E_PROD_MISE_TOML", "../../../nodes/bright/sandbox/mise.toml"),
	}
	cfg.maxConcurrent, _ = strconv.Atoi(envOr("E2E_MAX_CONCURRENT", "3"))
	os.Exit(m.Run())
}

var httpClient = &http.Client{
	Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", cfg.socket)
		},
		DisableKeepAlives: true,
	},
	// Long execs are bounded per request by a context, not by the client.
}

// call performs a broker request and returns the status code and raw body.
func call(ctx context.Context, method, path string, payload any) (int, []byte, error) {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return 0, nil, err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://broker"+path, body)
	if err != nil {
		return 0, nil, err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	return resp.StatusCode, raw, err
}

func uniqueTask(prefix string) string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%s-%s", prefix, hex.EncodeToString(b))
}

// waitForBroker blocks until /healthz answers and reports the production runtime and limits.
func waitForBroker(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		code, raw, err := call(ctx, http.MethodGet, "/healthz", nil)
		cancel()
		if err == nil && code == http.StatusOK {
			var h struct {
				OK            bool   `json:"ok"`
				Runtime       string `json:"runtime"`
				MaxConcurrent int    `json:"max_concurrent"`
			}
			if jerr := json.Unmarshal(raw, &h); jerr != nil {
				t.Fatalf("healthz: %v: %s", jerr, raw)
			}
			if h.Runtime != "runsc" {
				t.Fatalf("broker runtime is %q, the e2e suite only proves the gVisor path (runsc)", h.Runtime)
			}
			if h.MaxConcurrent != cfg.maxConcurrent {
				t.Fatalf("broker max_concurrent=%d, want %d", h.MaxConcurrent, cfg.maxConcurrent)
			}
			return
		}
		last = fmt.Sprintf("code=%d err=%v", code, err)
		time.Sleep(2 * time.Second)
	}
	t.Fatalf("broker socket %s not healthy after 90s (%s)", cfg.socket, last)
}

type sandbox struct {
	t      *testing.T
	ID     string
	TaskID string
}

// newSandbox creates a sandbox and registers its deletion. Sizes are small so three fit a CI runner.
func newSandbox(t *testing.T, prefix string, memMB int64) *sandbox {
	return newSandboxWith(t, prefix, memMB, false)
}

func newSandboxWith(t *testing.T, prefix string, memMB int64, readOnly bool) *sandbox {
	t.Helper()
	task := uniqueTask(prefix)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	code, raw, err := call(ctx, http.MethodPost, "/v1/sandboxes", createRequest{
		TaskID: task, Image: cfg.image, MemoryMB: memMB, CPUs: 0.5, TTLSeconds: 1800, WorkspaceReadOnly: readOnly,
	})
	if err != nil || code != http.StatusCreated {
		t.Fatalf("create sandbox %s: code=%d err=%v body=%s", task, code, err, raw)
	}
	var info sandboxInfo
	if err := json.Unmarshal(raw, &info); err != nil || info.ID == "" {
		t.Fatalf("create sandbox %s: bad response %s (%v)", task, raw, err)
	}
	if info.Runtime != "runsc" {
		t.Fatalf("sandbox %s runs under %q, want runsc", task, info.Runtime)
	}
	sb := &sandbox{t: t, ID: info.ID, TaskID: task}
	t.Cleanup(func() { sb.delete() })
	return sb
}

func (s *sandbox) delete() {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	_, _, _ = call(ctx, http.MethodDelete, "/v1/sandboxes/"+s.ID, nil)
}

// exec runs argv with the broker timeout; the HTTP wait is bounded by timeout + kill-after + stream grace.
func (s *sandbox) exec(timeoutSeconds int, argv ...string) execResult {
	s.t.Helper()
	res, code := s.execRaw(execRequest{Command: argv, TimeoutSeconds: timeoutSeconds})
	if code != http.StatusOK {
		s.t.Fatalf("exec %v: HTTP %d", argv, code)
	}
	return res
}

func (s *sandbox) execRaw(req execRequest) (execResult, int) {
	s.t.Helper()
	wait := time.Duration(req.TimeoutSeconds+10+15+30) * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	code, raw, err := call(ctx, http.MethodPost, "/v1/sandboxes/"+s.ID+"/exec", req)
	if err != nil {
		s.t.Fatalf("exec %v: %v", req.Command, err)
	}
	var res execResult
	if code == http.StatusOK {
		if err := json.Unmarshal(raw, &res); err != nil {
			s.t.Fatalf("exec %v: bad JSON %s", req.Command, raw)
		}
	}
	return res, code
}

// sh runs a bash script with a 120 s timeout.
func (s *sandbox) sh(script string) execResult {
	s.t.Helper()
	return s.exec(120, "bash", "-c", script)
}

func mustOK(t *testing.T, what string, r execResult) {
	t.Helper()
	if r.ExitCode != 0 {
		t.Fatalf("%s: exit=%d stdout=%q stderr=%q", what, r.ExitCode, r.Stdout, r.Stderr)
	}
}

func mustFail(t *testing.T, what string, r execResult) {
	t.Helper()
	if r.ExitCode == 0 {
		t.Fatalf("%s: expected a failure, got exit 0 stdout=%q stderr=%q", what, r.Stdout, r.Stderr)
	}
}
