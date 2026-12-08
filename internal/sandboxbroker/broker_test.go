package sandboxbroker

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeRuntime struct {
	created   []ValidatedSpec
	sandboxes map[string]SandboxInfo
	removed   []string
	lastExec  ExecRequest
}

func newFakeRuntime() *fakeRuntime {
	return &fakeRuntime{sandboxes: make(map[string]SandboxInfo)}
}

func (f *fakeRuntime) CreateAndStart(_ context.Context, spec ValidatedSpec) (SandboxInfo, error) {
	f.created = append(f.created, spec)
	id := "sbx-" + spec.TaskID
	info := SandboxInfo{
		ID:      id,
		Name:    spec.Name,
		TaskID:  spec.TaskID,
		Image:   spec.Image,
		Runtime: spec.Runtime,
		State:   "running",
	}
	f.sandboxes[id] = info
	return info, nil
}

func (f *fakeRuntime) Exec(_ context.Context, _ string, req ExecRequest) (ExecResult, error) {
	f.lastExec = req
	return ExecResult{ExitCode: 0, Stdout: "ok\n"}, nil
}

func (f *fakeRuntime) Remove(_ context.Context, id string) error {
	delete(f.sandboxes, id)
	f.removed = append(f.removed, id)
	return nil
}

func (f *fakeRuntime) List(_ context.Context) ([]SandboxInfo, error) {
	out := make([]SandboxInfo, 0, len(f.sandboxes))
	for _, s := range f.sandboxes {
		out = append(out, s)
	}
	return out, nil
}

func TestPolicyEnforcesGVisorAndIsolation(t *testing.T) {
	p := DefaultPolicy()
	spec, err := p.ValidateAndBuild(CreateRequest{
		TaskID:   "task_123",
		MemoryMB: 1024,
		CPUs:     1.0,
		Workdir:  "repo",
		Env:      map[string]string{"CI": "true"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if spec.Runtime != "runsc" {
		t.Fatalf("expected runsc runtime, got %q", spec.Runtime)
	}
	if spec.Workdir != "/workspaces/task_123/repo" {
		t.Fatalf("unexpected workdir: %q", spec.Workdir)
	}
	if spec.Network != "aitown-sandbox-net" {
		t.Fatalf("unexpected network: %q", spec.Network)
	}
	if spec.PidsLimit != 512 {
		t.Fatalf("expected PidsLimit 512, got %d", spec.PidsLimit)
	}
	hasHTTPProxy, hasHTTPSProxy := false, false
	for _, kv := range spec.Env {
		if kv == "HTTP_PROXY=http://aitown-sandbox-egress-proxy:3128" {
			hasHTTPProxy = true
		}
		if kv == "HTTPS_PROXY=http://aitown-sandbox-egress-proxy:3128" {
			hasHTTPSProxy = true
		}
	}
	if !hasHTTPProxy || !hasHTTPSProxy {
		t.Fatalf("expected HTTP_PROXY and HTTPS_PROXY injected in spec.Env, got %v", spec.Env)
	}
}

func TestPolicyRejectsUnsafeInputs(t *testing.T) {
	p := DefaultPolicy()

	cases := []struct {
		name string
		req  CreateRequest
	}{
		{"bad task_id", CreateRequest{TaskID: "../escape"}},
		{"unlisted image", CreateRequest{TaskID: "t1", Image: "ubuntu:latest"}},
		{"excess memory", CreateRequest{TaskID: "t1", MemoryMB: 4096}},
		{"excess cpus", CreateRequest{TaskID: "t1", CPUs: 4.0}},
		{"excess ttl", CreateRequest{TaskID: "t1", TTLSeconds: 99999}},
		{"traversal workdir", CreateRequest{TaskID: "t1", Workdir: "../../etc"}},
		{"outside workdir", CreateRequest{TaskID: "t1", Workdir: "/etc/passwd"}},
		{"forbidden env", CreateRequest{TaskID: "t1", Env: map[string]string{"DOCKER_HOST": "unix:///var/run/docker.sock"}}},
		{"forbidden proxy override", CreateRequest{TaskID: "t1", Env: map[string]string{"HTTP_PROXY": "http://evil:8080"}}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := p.ValidateAndBuild(tc.req); err == nil {
				t.Fatalf("expected policy rejection for %s, got nil", tc.name)
			}
		})
	}
}

func TestBrokerServerLifecycleAndConcurrency(t *testing.T) {
	rt := newFakeRuntime()
	p := DefaultPolicy()
	p.MaxConcurrent = 1
	srv := NewServer(p, rt)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Create first sandbox
	body, _ := json.Marshal(CreateRequest{TaskID: "t_alpha", TTLSeconds: 60})
	resp, err := http.Post(ts.URL+"/v1/sandboxes", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("post create: %v", err)
	}
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201, got %d", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// Concurrency cap rejects second concurrent sandbox
	body2, _ := json.Marshal(CreateRequest{TaskID: "t_beta", TTLSeconds: 60})
	resp2, err := http.Post(ts.URL+"/v1/sandboxes", "application/json", bytes.NewReader(body2))
	if err != nil {
		t.Fatalf("post second create: %v", err)
	}
	if resp2.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on concurrency limit, got %d", resp2.StatusCode)
	}
	_ = resp2.Body.Close()

	// Exec inside sandbox
	execBody, _ := json.Marshal(ExecRequest{Command: []string{"echo", "ok"}})
	resp3, err := http.Post(ts.URL+"/v1/sandboxes/sbx-t_alpha/exec", "application/json", bytes.NewReader(execBody))
	if err != nil {
		t.Fatalf("post exec: %v", err)
	}
	if resp3.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on exec, got %d", resp3.StatusCode)
	}
	var execRes ExecResult
	_ = json.NewDecoder(resp3.Body).Decode(&execRes)
	_ = resp3.Body.Close()
	if execRes.Stdout != "ok\n" {
		t.Fatalf("unexpected stdout: %q", execRes.Stdout)
	}

	// TTL reaper removes expired sandbox
	reaped := srv.ReapExpired(context.Background(), time.Now().Add(2*time.Minute))
	if reaped != 1 {
		t.Fatalf("expected 1 reaped sandbox, got %d", reaped)
	}
	if len(rt.removed) != 1 || rt.removed[0] != "sbx-t_alpha" {
		t.Fatalf("unexpected removed slice: %#v", rt.removed)
	}

	// Health endpoint
	hResp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatalf("get healthz: %v", err)
	}
	defer func() { _ = hResp.Body.Close() }()
	if hResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 healthz, got %d", hResp.StatusCode)
	}
	if !strings.Contains(rt.created[0].Runtime, "runsc") {
		t.Fatalf("expected runsc runtime recorded")
	}
}
