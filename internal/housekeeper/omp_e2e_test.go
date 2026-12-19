package housekeeper

// End-to-end proof of the Housekeeper LLM path without any provider key (ADR-0013 §4/§6, addendum item 5):
//
//	real omp binary  ->  real credential-gateway code with the real hub/housekeeper/gateway-routes.yaml  ->  fake provider
//
// omp is the unmodified `omp` on PATH (models.yml overrides the baseUrl of the catalog providers `minimax-code` and
// `zai` to the gateway and pins a placeholder key, exactly like the runner). The gateway is credgateway.New over the
// production route table; only its network hooks are replaced (the exported LookupNetIP/DialContext and the TLS roots,
// the same seams internal/credgateway's own tests use) so the two provider hosts resolve to a local TLS server. The
// compiled cmd/credential-gateway binary cannot be pointed at a loopback fake without weakening its SSRF guard
// (https + hostname-only upstreams, loopback refused), so it is not used here.
//
// The test is skipped, never failed, when `omp` is not installed. It needs no network and runs in a few seconds.

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/credgateway"
)

const (
	e2eMinimaxKey  = "e2e-real-minimax-key-0000000001"
	e2eZaiKey      = "e2e-real-zai-key-00000000000002"
	e2ePlaceholder = "housekeeper-gateway-placeholder"

	// Paths the providers really serve (route upstream base path + /v1/messages).
	e2eMinimaxPath = "/anthropic/v1/messages"
	e2eZaiPath     = "/api/anthropic/v1/messages"

	e2eMinimaxModel = "minimax-code/MiniMax-M4"
	e2eZaiModel     = "zai/glm-5.4"
)

// upstreamHit is one request as the fake provider saw it (after the gateway).
type upstreamHit struct {
	Path   string
	Header http.Header
	Body   string
}

func (h upstreamHit) model() string {
	var b struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal([]byte(h.Body), &b)
	return b.Model
}

type fakeProviders struct {
	mu   sync.Mutex
	hits []upstreamHit
	// failing lists upstream paths that answer 429 rate_limit_error with a long Retry-After: a retryable provider
	// error that omp does not sit out (Retry-After above retry.maxDelayMs), so its model-fallback chain takes over.
	failing map[string]bool
	// toolFirst makes the first answer of a conversation a `read` tool call, so omp must send a second request
	// (the only place a --max-cost ceiling can be enforced).
	toolFirst bool
	// inputTokens/outputTokens are reported in the usage of every successful answer (drives omp's cost accounting).
	inputTokens, outputTokens int
}

func (f *fakeProviders) hitsOn(path string) []upstreamHit {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []upstreamHit
	for _, h := range f.hits {
		if h.Path == path {
			out = append(out, h)
		}
	}
	return out
}

func (f *fakeProviders) all() []upstreamHit {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]upstreamHit(nil), f.hits...)
}

func (f *fakeProviders) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	hit := upstreamHit{Path: r.URL.Path, Header: r.Header.Clone(), Body: string(body)}
	f.mu.Lock()
	f.hits = append(f.hits, hit)
	failing := f.failing[r.URL.Path]
	f.mu.Unlock()

	answer := ""
	switch r.URL.Path {
	case e2eMinimaxPath:
		answer = "pong-from-minimax"
	case e2eZaiPath:
		answer = "pong-from-zai"
	default:
		http.NotFound(w, r)
		return
	}
	if failing {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"rate limited"}}`)
		return
	}
	// Anthropic Messages streaming shape (what both providers' Anthropic-compatible endpoints return).
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	event := func(name string, data any) {
		raw, _ := json.Marshal(data)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, raw)
	}
	type m = map[string]any
	event("message_start", m{"type": "message_start", "message": m{
		"id": "msg_e2e", "type": "message", "role": "assistant", "model": hit.model(), "content": []any{},
		"stop_reason": nil, "usage": m{"input_tokens": f.inputTokens, "output_tokens": 1},
	}})
	stop := "end_turn"
	if f.toolFirst && !strings.Contains(hit.Body, "tool_result") {
		stop = "tool_use"
		event("content_block_start", m{"type": "content_block_start", "index": 0, "content_block": m{"type": "tool_use", "id": "toolu_e2e", "name": "read", "input": m{}}})
		event("content_block_delta", m{"type": "content_block_delta", "index": 0, "delta": m{"type": "input_json_delta", "partial_json": `{"path":"missing.txt"}`}})
	} else {
		event("content_block_start", m{"type": "content_block_start", "index": 0, "content_block": m{"type": "text", "text": ""}})
		event("content_block_delta", m{"type": "content_block_delta", "index": 0, "delta": m{"type": "text_delta", "text": answer}})
	}
	event("content_block_stop", m{"type": "content_block_stop", "index": 0})
	event("message_delta", m{"type": "message_delta", "delta": m{"stop_reason": stop}, "usage": m{"output_tokens": f.outputTokens}})
	event("message_stop", m{"type": "message_stop"})
}

type e2eEnv struct {
	up      *fakeProviders
	gateway *httptest.Server
	audit   *bytes.Buffer
}

// newE2EEnv serves the production housekeeper route table over a loopback listener, forwarding to the fake providers.
// keys selects which route has a credential (an unset one is a disabled route, answered with 503).
func newE2EEnv(t *testing.T, keys map[string]string) *e2eEnv {
	t.Helper()
	up := &fakeProviders{failing: map[string]bool{}, inputTokens: 100, outputTokens: 5}
	provider := httptest.NewTLSServer(up)
	t.Cleanup(provider.Close)

	cfg, err := credgateway.LoadConfig(repoFile(t, "hub/housekeeper/gateway-routes.yaml"), func(k string) string { return keys[k] })
	if err != nil {
		t.Fatalf("production routes: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(provider.Certificate())
	gw, err := credgateway.New(cfg, &tls.Config{RootCAs: pool, ServerName: "example.com", MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}
	public := netip.MustParseAddr("203.0.113.7") // a routable address, so the gateway's SSRF filter passes it
	gw.LookupNetIP = func(context.Context, string, string) ([]netip.Addr, error) { return []netip.Addr{public}, nil }
	gw.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, provider.Listener.Addr().String())
	}
	audit := &bytes.Buffer{}
	gw.Audit = audit
	srv := httptest.NewServer(gw)
	t.Cleanup(srv.Close)
	return &e2eEnv{up: up, gateway: srv, audit: audit}
}

// ompRun is the outcome of one omp invocation.
type ompRun struct {
	exit   int
	stdout string
	stderr string
}

// runOmp runs the real omp in print mode in a throwaway HOME/agent dir whose models.yml points both providers at the
// gateway with the runner's placeholder key, and whose config.yml carries the retry settings under test.
func runOmp(t *testing.T, env *e2eEnv, model string, config string, extraArgs ...string) ompRun {
	t.Helper()
	home := t.TempDir()
	agent := filepath.Join(home, "agent")
	work := filepath.Join(home, "work")
	for _, d := range []string{agent, work} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	models := fmt.Sprintf(`providers:
  minimax-code:
    baseUrl: %s/minimax
    apiKey: %s
  zai:
    baseUrl: %s/zai
    apiKey: %s
`, env.gateway.URL, e2ePlaceholder, env.gateway.URL, e2ePlaceholder)
	for name, content := range map[string]string{"models.yml": models, "config.yml": config} {
		if err := os.WriteFile(filepath.Join(agent, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	args := append([]string{
		"-p", "--no-session", "--no-tools", "--no-skills", "--no-extensions", "--no-lsp", "--no-rules",
		"--no-context-files", "--no-title", "--no-pty", "--no-judge", "--no-spotlight",
		"--cwd", work,
	}, extraArgs...)
	if model != "" {
		args = append(args, "--model", model)
	}
	args = append(args, "Reply with the single word pong.")

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "omp", args...)
	cmd.Dir = work
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "PI_CODING_AGENT_DIR=" + agent, "TMPDIR=" + home, "NO_COLOR=1"}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	res := ompRun{stdout: out.String(), stderr: errb.String()}
	if ee, ok := err.(*exec.ExitError); ok {
		res.exit = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("run omp: %v", err)
	}
	return res
}

func (r ompRun) String() string {
	return fmt.Sprintf("exit=%d\nstdout:\n%s\nstderr:\n%s", r.exit, r.stdout, r.stderr)
}

// retryConfig makes provider errors cheap to provoke: one quick retry, then the fallback chain of the default role
// (primary first, the OTHER provider second), which is the shape the runner profile renders.
func retryConfig(primary, fallback string) string {
	return fmt.Sprintf(`modelRoles:
  default: %s
retry:
  enabled: true
  maxRetries: 1
  baseDelayMs: 10
  maxDelayMs: 50
  modelFallback: true
  fallbackChains:
    default:
      - %s
      - %s
    %s:
      - %s
`, primary, primary, fallback, primary, fallback)
}

func requireOmp(t *testing.T) {
	t.Helper()
	path, err := exec.LookPath("omp")
	if err != nil {
		t.Skip("omp is not installed; the end-to-end proof needs the real omp binary")
	}
	out, _ := exec.Command(path, "--version").CombinedOutput()
	t.Logf("omp binary %s: %s", path, strings.TrimSpace(string(out)))
}

// assertCredentialHygiene: whatever reached a provider carries the injected real key of that route, never the
// placeholder, never the other provider's key, no caller-side key header, and no stripped beta token.
func assertCredentialHygiene(t *testing.T, env *e2eEnv) {
	t.Helper()
	for _, h := range env.up.all() {
		want := map[string]string{e2eMinimaxPath: e2eMinimaxKey, e2eZaiPath: e2eZaiKey}[h.Path]
		if got := h.Header.Get("Authorization"); got != "Bearer "+want {
			t.Errorf("%s: Authorization = %q, want the injected route key", h.Path, got)
		}
		for name, vals := range h.Header {
			for _, v := range vals {
				if strings.Contains(v, e2ePlaceholder) || (strings.Contains(v, e2eMinimaxKey) && h.Path != e2eMinimaxPath) ||
					(strings.Contains(v, e2eZaiKey) && h.Path != e2eZaiPath) {
					t.Errorf("%s: header %s leaks a placeholder or another route's key: %q", h.Path, name, v)
				}
			}
		}
		if strings.Contains(h.Body, e2ePlaceholder) {
			t.Errorf("%s: the placeholder key reached the provider in the body", h.Path)
		}
		if h.Header.Get("X-Api-Key") != "" {
			t.Errorf("%s: a caller x-api-key reached the provider", h.Path)
		}
		if h.Path == e2eMinimaxPath && (strings.Contains(h.Header.Get("Anthropic-Beta"), "fine-grained-tool-streaming") ||
			strings.Contains(h.Header.Get("Anthropic-Beta"), "context-1m")) {
			t.Errorf("minimax: a beta MiniMax rejects was forwarded: %q", h.Header.Get("Anthropic-Beta"))
		}
	}
	if strings.Contains(env.audit.String(), e2eMinimaxKey) || strings.Contains(env.audit.String(), e2eZaiKey) {
		t.Error("the gateway audit log contains a provider key")
	}
}

func TestOmpThroughHousekeeperGateway(t *testing.T) {
	requireOmp(t)
	both := map[string]string{"HOUSEKEEPER_MINIMAX_API_KEY": e2eMinimaxKey, "HOUSEKEEPER_ZAI_API_KEY": e2eZaiKey}

	for _, tc := range []struct {
		name, model, wantPath, wantAnswer, wantModel string
		otherPath                                    string
	}{
		{"minimax primary", e2eMinimaxModel, e2eMinimaxPath, "pong-from-minimax", "MiniMax-M4", e2eZaiPath},
		{"zai primary", e2eZaiModel, e2eZaiPath, "pong-from-zai", "glm-5.4", e2eMinimaxPath},
	} {
		t.Run("route and credential injection: "+tc.name, func(t *testing.T) {
			env := newE2EEnv(t, both)
			res := runOmp(t, env, tc.model, "retry:\n  maxRetries: 0\n")
			if res.exit != 0 || !strings.Contains(res.stdout, tc.wantAnswer) {
				t.Fatalf("omp did not get the provider's answer through the gateway:\n%s", res)
			}
			hits := env.up.hitsOn(tc.wantPath)
			if len(hits) == 0 {
				t.Fatalf("no request reached %s:\n%s\nupstream: %+v", tc.wantPath, res, env.up.all())
			}
			if got := hits[0].model(); got != tc.wantModel {
				t.Errorf("provider model = %q, want %q", got, tc.wantModel)
			}
			if n := len(env.up.hitsOn(tc.otherPath)); n != 0 {
				t.Errorf("%d request(s) leaked to the other provider's route", n)
			}
			assertCredentialHygiene(t, env)
		})
	}

	t.Run("retryable primary error falls back to the other provider", func(t *testing.T) {
		env := newE2EEnv(t, both)
		env.up.failing[e2eMinimaxPath] = true
		res := runOmp(t, env, "", retryConfig(e2eMinimaxModel, e2eZaiModel))
		if res.exit != 0 || !strings.Contains(res.stdout, "pong-from-zai") {
			t.Fatalf("omp did not fall back to zai:\n%s\nminimax hits=%d zai hits=%d", res,
				len(env.up.hitsOn(e2eMinimaxPath)), len(env.up.hitsOn(e2eZaiPath)))
		}
		if len(env.up.hitsOn(e2eMinimaxPath)) == 0 {
			t.Error("the primary provider was never tried")
		}
		zai := env.up.hitsOn(e2eZaiPath)
		if len(zai) == 0 || zai[0].model() != "glm-5.4" {
			t.Errorf("fallback request = %+v, want a glm-5.4 request on the zai route", zai)
		}
		assertCredentialHygiene(t, env)
	})

	t.Run("--offline blocks the cross-provider fallback", func(t *testing.T) {
		// omp's --offline restricts retry fallbacks to the active model's provider, so a runner that passes it has
		// no minimax<->zai chain at all. This pins that pitfall: the runner profile must not use --offline.
		env := newE2EEnv(t, both)
		env.up.failing[e2eMinimaxPath] = true
		res := runOmp(t, env, "", retryConfig(e2eMinimaxModel, e2eZaiModel), "--offline")
		if res.exit == 0 || len(env.up.hitsOn(e2eZaiPath)) != 0 {
			t.Fatalf("with --offline omp unexpectedly crossed providers:\n%s", res)
		}
	})

	t.Run("without a fallback chain a primary error is not masked", func(t *testing.T) {
		env := newE2EEnv(t, both)
		env.up.failing[e2eMinimaxPath] = true
		res := runOmp(t, env, e2eMinimaxModel, "retry:\n  maxRetries: 0\n  maxDelayMs: 50\n  modelFallback: true\n")
		if res.exit == 0 || len(env.up.hitsOn(e2eZaiPath)) != 0 {
			t.Fatalf("omp must fail on the primary error and never touch the other route without a chain:\n%s", res)
		}
	})

	t.Run("max-cost accounting uses the catalog prices", func(t *testing.T) {
		// MiniMax-M4 is priced in omp's catalog (0.8 / 3.1 USD per million tokens), so a first answer reporting 1M
		// input tokens costs about 0.80 USD. The ceiling is checked between turns: with 0.05 USD omp must stop before
		// sending the follow-up request that the tool call makes necessary; with 5 USD the same conversation finishes.
		over := newE2EEnv(t, both)
		over.up.inputTokens, over.up.outputTokens, over.up.toolFirst = 1_000_000, 100, true
		res := runOmp(t, over, e2eMinimaxModel, "retry:\n  maxRetries: 0\n", "--tools", "read", "--max-cost", "0.05")
		if res.exit != 3 || len(over.up.hitsOn(e2eMinimaxPath)) != 1 {
			t.Fatalf("--max-cost 0.05 after a ~0.80 USD turn: want exit 3 and no second request, got:\n%s\nrequests=%d", res, len(over.up.hitsOn(e2eMinimaxPath)))
		}
		under := newE2EEnv(t, both)
		under.up.inputTokens, under.up.outputTokens, under.up.toolFirst = 1_000_000, 100, true
		res = runOmp(t, under, e2eMinimaxModel, "retry:\n  maxRetries: 0\n", "--tools", "read", "--max-cost", "5")
		if res.exit != 0 || !strings.Contains(res.stdout, "pong-from-minimax") || len(under.up.hitsOn(e2eMinimaxPath)) < 2 {
			t.Fatalf("--max-cost 5 must let the two-turn conversation finish:\n%s\nrequests=%d", res, len(under.up.hitsOn(e2eMinimaxPath)))
		}
	})
}

// TestHousekeeperGatewayRefusesWhatTheRunnerNeverSends drives the production route table directly (no omp): the exact
// path allowlist, POST only, and caller credentials never forwarded.
func TestHousekeeperGatewayRefusesWhatTheRunnerNeverSends(t *testing.T) {
	env := newE2EEnv(t, map[string]string{"HOUSEKEEPER_MINIMAX_API_KEY": e2eMinimaxKey, "HOUSEKEEPER_ZAI_API_KEY": e2eZaiKey})
	// A route without a key is disabled: 503, nothing forwarded (checked first, on its own gateway).
	off := newE2EEnv(t, map[string]string{"HOUSEKEEPER_MINIMAX_API_KEY": e2eMinimaxKey})
	resp, err := http.Post(off.gateway.URL+"/zai/v1/messages", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || len(off.up.all()) != 0 {
		t.Fatalf("a route without a key must answer 503 and forward nothing: %d, %d forwarded", resp.StatusCode, len(off.up.all()))
	}
	do := func(method, path string, hdr map[string]string) int {
		t.Helper()
		req, _ := http.NewRequest(method, env.gateway.URL+path, strings.NewReader(`{"model":"x"}`))
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if got := do(http.MethodPost, "/minimax/v1/messages", map[string]string{
		"Authorization": "Bearer " + e2ePlaceholder, "X-Api-Key": "caller-key", "Content-Type": "application/json",
	}); got != http.StatusOK {
		t.Fatalf("the allowed request was refused: %d", got)
	}
	if h := env.up.hitsOn(e2eMinimaxPath); len(h) != 1 || h[0].Header.Get("Authorization") != "Bearer "+e2eMinimaxKey || h[0].Header.Get("X-Api-Key") != "" {
		t.Fatalf("caller credentials were not replaced: %+v", h)
	}
	before := len(env.up.all())
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/minimax/v1/messages"},
		{http.MethodPut, "/zai/v1/messages"},
		{http.MethodPost, "/minimax/v1/models"},
		{http.MethodPost, "/zai/v1/messages/count_tokens"},
		{http.MethodPost, "/zai/chat/completions"},
		{http.MethodPost, "/minimax/v1/messages/../models"},
		{http.MethodPost, "/llm/v1/messages"},
		{http.MethodPost, "/telegram/v1/messages"},
	} {
		if got := do(tc.method, tc.path, nil); got < 400 {
			t.Errorf("%s %s answered %d, want a refusal", tc.method, tc.path, got)
		}
	}
	if n := len(env.up.all()); n != before {
		t.Errorf("%d refused request(s) were forwarded to a provider", n-before)
	}
}
