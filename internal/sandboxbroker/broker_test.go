package sandboxbroker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type fakeRuntime struct {
	mu         sync.Mutex
	created    []ValidatedSpec
	sandboxes  map[string]SandboxInfo
	containers map[string]ContainerInfo // inspectable containers, keyed by id and name
	removed    []string
	lastExec   ExecRequest
	lastExecID string
	createHook func()
	createErr  error
}

func newFakeRuntime() *fakeRuntime {
	return &fakeRuntime{sandboxes: make(map[string]SandboxInfo), containers: make(map[string]ContainerInfo)}
}

// addContainer registers an arbitrary (possibly non-managed) container addressable by id and name.
func (f *fakeRuntime) addContainer(id, name, runtime string, labels map[string]string) {
	ci := ContainerInfo{ID: id, Name: name, Labels: labels, Runtime: runtime, State: "running"}
	f.containers[id] = ci
	f.containers[name] = ci
}

func (f *fakeRuntime) CreateAndStart(_ context.Context, spec ValidatedSpec) (SandboxInfo, error) {
	if f.createHook != nil {
		f.createHook()
	}
	if f.createErr != nil {
		return SandboxInfo{}, f.createErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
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
	ci := ContainerInfo{
		ID: id, Name: spec.Name, Runtime: spec.Runtime, State: "running",
		Labels: map[string]string{ManagedByLabel: ManagedByValue, TaskIDLabel: spec.TaskID},
	}
	f.containers[id] = ci
	f.containers[spec.Name] = ci
	return info, nil
}

func (f *fakeRuntime) Inspect(_ context.Context, id string) (ContainerInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ci, ok := f.containers[id]
	if !ok {
		return ContainerInfo{}, ErrNotFound
	}
	return ci, nil
}

func (f *fakeRuntime) Exec(_ context.Context, id string, req ExecRequest) (ExecResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastExec = req
	f.lastExecID = id
	return ExecResult{ExitCode: 0, Stdout: "ok\n"}, nil
}

func (f *fakeRuntime) Remove(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.sandboxes, id)
	delete(f.containers, id)
	f.removed = append(f.removed, id)
	return nil
}

func (f *fakeRuntime) List(_ context.Context) ([]SandboxInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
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
	// Omitting MemoryMB and TTLSeconds grants the full policy defaults (2048 MiB, >= 3600s + 150s grace).
	defSpec, err := p.ValidateAndBuild(CreateRequest{TaskID: "task_defaults"})
	if err != nil {
		t.Fatalf("default spec: %v", err)
	}
	if defSpec.MemoryBytes != 2048*1024*1024 {
		t.Fatalf("expected default MemoryBytes 2048 MiB, got %d", defSpec.MemoryBytes)
	}
	if defSpec.TTLSeconds < 3600+150 {
		t.Fatalf("expected default TTLSeconds >= 3750, got %d", defSpec.TTLSeconds)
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

func TestReviewerWorkspaceHasNoWritableVolumeAlias(t *testing.T) {
	p := DefaultPolicy()
	p.WorkspacesRoot = t.TempDir()
	rt := newFakeRuntime()
	srv := NewServer(p, rt)
	req := httptest.NewRequest(http.MethodPost, "/v1/sandboxes",
		strings.NewReader(`{"task_id":"review","workspace_read_only":true}`))
	response := httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, req)
	if response.Code != http.StatusCreated || len(rt.created) != 1 {
		t.Fatalf("create read-only workspace: %d %s", response.Code, response.Body)
	}
	spec := rt.created[0]
	mounts := dockerMounts(spec.Mounts)
	if len(mounts) != 3 || mounts[0]["Target"] != "/workspaces/review" {
		t.Fatalf("expected workspace, toolchains and disk cache, got %v", mounts)
	}
	if mounts[0]["ReadOnly"] != true || mounts[1]["ReadOnly"] != true {
		t.Fatalf("workspace and toolchains must stay read-only: %v", mounts)
	}
	cacheMount := mounts[2]
	cacheVO := cacheMount["VolumeOptions"].(map[string]any)
	if cacheMount["Target"] != CacheDir || cacheMount["ReadOnly"] != false || cacheVO["Subpath"] != ReadOnlyCacheRoot+"/review" {
		t.Fatalf("expected per-run disk cache outside read-only workspace, got %v", cacheMount)
	}
	if _, hasTmpfs := spec.Tmpfs[CacheDir]; hasTmpfs {
		t.Fatalf("read-only cache must use disk, not tmpfs: %v", spec.Tmpfs)
	}
	if _, err := os.Lstat(filepath.Join(p.WorkspacesRoot, "review", ".aitown-cache")); !os.IsNotExist(err) {
		t.Fatalf("reviewer must not create a cache inside the workspace, got %v", err)
	}
	roCache := filepath.Join(p.WorkspacesRoot, ReadOnlyCacheRoot, "review")
	if fi, err := os.Stat(roCache); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("expected private per-run read-only disk cache dir (0700), got %v %v", fi, err)
	}
	// Separate read-only runs never share a cache subpath.
	otherSpec, err := p.ValidateAndBuild(CreateRequest{TaskID: "review2", WorkspaceReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if otherSpec.Mounts[2].Subpath == spec.Mounts[2].Subpath {
		t.Fatal("different read-only runs must never share a cache subpath")
	}
	// Write a cache file and verify DELETE removes the per-run cache directory.
	if err := os.WriteFile(filepath.Join(roCache, "artifact"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	delReq := httptest.NewRequest(http.MethodDelete, "/v1/sandboxes/"+rt.created[0].Name, nil)
	delResp := httptest.NewRecorder()
	srv.Handler().ServeHTTP(delResp, delReq)
	if delResp.Code != http.StatusOK {
		t.Fatalf("delete read-only sandbox: %d %s", delResp.Code, delResp.Body)
	}
	if _, err := os.Lstat(roCache); !os.IsNotExist(err) {
		t.Fatalf("read-only cache must be removed with the sandbox, got %v", err)
	}
}

func TestReadOnlyCacheOrphanCleanupAndSizeLimit(t *testing.T) {
	rt := newFakeRuntime()
	p := DefaultPolicy()
	p.WorkspacesRoot = t.TempDir()
	p.MaxConcurrent = 2
	p.MaxReadOnlyCacheBytes = 1024
	srv := NewServer(p, rt)

	// Create two read-only sandboxes.
	for _, task := range []string{"ro_keep", "ro_over"} {
		req := httptest.NewRequest(http.MethodPost, "/v1/sandboxes",
			strings.NewReader(`{"task_id":"`+task+`","workspace_read_only":true}`))
		res := httptest.NewRecorder()
		srv.Handler().ServeHTTP(res, req)
		if res.Code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", task, res.Code, res.Body)
		}
	}

	// Simulate an orphan cache directory left after a crash.
	orphan := filepath.Join(p.WorkspacesRoot, ReadOnlyCacheRoot, "ro_orphan")
	if err := os.MkdirAll(orphan, 0o700); err != nil {
		t.Fatal(err)
	}
	if cleaned := srv.CleanOrphanReadOnlyCaches(context.Background()); cleaned != 1 {
		t.Fatalf("expected 1 orphan cache removed, got %d", cleaned)
	}
	if _, err := os.Lstat(orphan); !os.IsNotExist(err) {
		t.Fatalf("orphan cache should be gone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(p.WorkspacesRoot, ReadOnlyCacheRoot, "ro_keep")); err != nil {
		t.Fatalf("live cache was wrongly removed: %v", err)
	}

	// Exceeding the cache limit stops only the offending sandbox and removes its cache.
	overFile := filepath.Join(p.WorkspacesRoot, ReadOnlyCacheRoot, "ro_over", "blob")
	if err := os.WriteFile(overFile, make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	if stopped := srv.EnforceCacheLimits(context.Background()); stopped != 1 {
		t.Fatalf("expected 1 sandbox stopped for cache limit, got %d", stopped)
	}
	if _, err := os.Lstat(filepath.Join(p.WorkspacesRoot, ReadOnlyCacheRoot, "ro_over")); !os.IsNotExist(err) {
		t.Fatalf("over-limit cache should be removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(p.WorkspacesRoot, ReadOnlyCacheRoot, "ro_keep")); err != nil {
		t.Fatalf("healthy sibling sandbox cache was affected: %v", err)
	}
	// Make sure the healthy sandbox still exists in the runtime.
	remaining, err := rt.List(context.Background())
	if err != nil || len(remaining) != 1 || remaining[0].TaskID != "ro_keep" {
		t.Fatalf("expected only ro_keep remaining, got %+v (err=%v)", remaining, err)
	}
}

func TestReadOnlyCachePermissionErrorsAndReadOnlyTreeCleanup(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("must run as non-root to verify permission semantics")
	}
	rt := newFakeRuntime()
	p := DefaultPolicy()
	p.WorkspacesRoot = t.TempDir()
	p.MaxConcurrent = 2
	p.MaxReadOnlyCacheBytes = 1024 * 1024
	srv := NewServer(p, rt)

	// 1. A sandbox that chmods a cache subdirectory to 0000 cannot bypass EnforceCacheLimits.
	req := httptest.NewRequest(http.MethodPost, "/v1/sandboxes",
		strings.NewReader(`{"task_id":"ro_hidden","workspace_read_only":true}`))
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusCreated {
		t.Fatalf("create ro_hidden: %d %s", res.Code, res.Body)
	}
	hiddenDir := filepath.Join(p.WorkspacesRoot, ReadOnlyCacheRoot, "ro_hidden", "secret")
	if err := os.MkdirAll(hiddenDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hiddenDir, "data"), []byte("hidden"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(hiddenDir, 0o000); err != nil {
		t.Fatal(err)
	}
	if stopped := srv.EnforceCacheLimits(context.Background()); stopped != 1 {
		t.Fatalf("expected unreadable cache to fail closed and stop sandbox, got %d", stopped)
	}
	if _, err := os.Lstat(filepath.Join(p.WorkspacesRoot, ReadOnlyCacheRoot, "ro_hidden")); !os.IsNotExist(err) {
		t.Fatalf("unreadable cache should be removed after stopping sandbox, got %v", err)
	}

	// 2. DELETE removes read-only 0555 directories (like Go module caches).
	req = httptest.NewRequest(http.MethodPost, "/v1/sandboxes",
		strings.NewReader(`{"task_id":"ro_modcache","workspace_read_only":true}`))
	res = httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusCreated {
		t.Fatalf("create ro_modcache: %d %s", res.Code, res.Body)
	}
	modCache := filepath.Join(p.WorkspacesRoot, ReadOnlyCacheRoot, "ro_modcache")
	modSub := filepath.Join(modCache, "go", "pkg", "mod")
	if err := os.MkdirAll(modSub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modSub, "a.go"), []byte("package a\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(modSub, 0o555); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(modSub), 0o555); err != nil {
		t.Fatal(err)
	}
	delReq := httptest.NewRequest(http.MethodDelete, "/v1/sandboxes/aitown-sbx-ro_modcache", nil)
	delRes := httptest.NewRecorder()
	srv.Handler().ServeHTTP(delRes, delReq)
	if delRes.Code != http.StatusOK {
		t.Fatalf("delete ro_modcache: %d %s", delRes.Code, delRes.Body)
	}
	if _, err := os.Lstat(modCache); !os.IsNotExist(err) {
		t.Fatalf("0555 cache tree should be removed on DELETE, got %v", err)
	}

	// 3. Orphan cleanup removes a 0555 cache tree left after a crash.
	orphan := filepath.Join(p.WorkspacesRoot, ReadOnlyCacheRoot, "ro_orphan_ro")
	orphanSub := filepath.Join(orphan, "pkg")
	if err := os.MkdirAll(orphanSub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphanSub, "x"), []byte("x"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(orphanSub, 0o555); err != nil {
		t.Fatal(err)
	}
	if cleaned := srv.CleanOrphanReadOnlyCaches(context.Background()); cleaned != 1 {
		t.Fatalf("expected 1 orphan 0555 cache removed, got %d", cleaned)
	}
	if _, err := os.Lstat(orphan); !os.IsNotExist(err) {
		t.Fatalf("orphan 0555 cache should be removed, got %v", err)
	}
}

func TestBrokerServerLifecycleAndConcurrency(t *testing.T) {
	rt := newFakeRuntime()
	p := DefaultPolicy()
	p.WorkspacesRoot = ""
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

func newTestServer(t *testing.T, rt *fakeRuntime, mutate func(*Policy)) *httptest.Server {
	t.Helper()
	p := DefaultPolicy()
	p.WorkspacesRoot = ""
	if mutate != nil {
		mutate(&p)
	}
	ts := httptest.NewServer(NewServer(p, rt).Handler())
	t.Cleanup(ts.Close)
	return ts
}

func doReq(t *testing.T, method, url string, body any) (int, []byte) {
	t.Helper()
	var rd *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	} else {
		rd = bytes.NewReader(nil)
	}
	req, _ := http.NewRequest(method, url, rd)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	return resp.StatusCode, buf.Bytes()
}

func TestExecAndDeleteRejectNonManagedContainers(t *testing.T) {
	rt := newFakeRuntime()
	rt.addContainer("caddyid", "aitown-caddy", "runc", map[string]string{})
	// labelled as managed but running under runc: must be rejected too.
	rt.addContainer("runcid", "aitown-sbx-evil", "runc", map[string]string{ManagedByLabel: ManagedByValue, TaskIDLabel: "evil"})
	// runsc but missing the label.
	rt.addContainer("nolabel", "other", "runsc", map[string]string{TaskIDLabel: "x"})
	ts := newTestServer(t, rt, nil)

	for _, ref := range []string{"aitown-caddy", "caddyid", "runcid", "aitown-sbx-evil", "nolabel", "does-not-exist"} {
		code, _ := doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes/"+ref+"/exec", ExecRequest{Command: []string{"env"}})
		if code != http.StatusNotFound {
			t.Fatalf("exec %s: expected 404, got %d", ref, code)
		}
		code, _ = doReq(t, http.MethodDelete, ts.URL+"/v1/sandboxes/"+ref, nil)
		if code != http.StatusNotFound {
			t.Fatalf("delete %s: expected 404, got %d", ref, code)
		}
	}
	if rt.lastExecID != "" || len(rt.removed) != 0 {
		t.Fatalf("runtime must not be touched: exec=%q removed=%v", rt.lastExecID, rt.removed)
	}
}

func TestExecManagedSandboxUsesFullIDWorkdirAndTimeoutWrapper(t *testing.T) {
	rt := newFakeRuntime()
	rt.addContainer("fullid123", "aitown-sbx-t1", "runsc", map[string]string{ManagedByLabel: ManagedByValue, TaskIDLabel: "t1"})
	ts := newTestServer(t, rt, nil)

	code, _ := doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes/aitown-sbx-t1/exec",
		ExecRequest{Command: []string{"go", "test", "./..."}, Workdir: "repo", TimeoutSeconds: 120})
	if code != http.StatusOK {
		t.Fatalf("expected 200, got %d", code)
	}
	if rt.lastExecID != "fullid123" {
		t.Fatalf("exec must target full ID, got %q", rt.lastExecID)
	}
	if rt.lastExec.Workdir != "/workspaces/t1/repo" {
		t.Fatalf("unexpected workdir %q", rt.lastExec.Workdir)
	}
	want := []string{"timeout", "--kill-after=10s", "--", "120s", "go", "test", "./..."}
	if strings.Join(rt.lastExec.Command, " ") != strings.Join(want, " ") {
		t.Fatalf("command not wrapped: %v", rt.lastExec.Command)
	}

	// Empty workdir defaults to the task workspace.
	doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes/fullid123/exec", ExecRequest{Command: []string{"ls"}})
	if rt.lastExec.Workdir != "/workspaces/t1" {
		t.Fatalf("default workdir = %q", rt.lastExec.Workdir)
	}
	if rt.lastExec.Command[3] != "600s" {
		t.Fatalf("expected default timeout 600s, got %v", rt.lastExec.Command)
	}

	// Delete operates on the full ID.
	code, _ = doReq(t, http.MethodDelete, ts.URL+"/v1/sandboxes/aitown-sbx-t1", nil)
	if code != http.StatusOK || len(rt.removed) != 1 || rt.removed[0] != "fullid123" {
		t.Fatalf("delete: code=%d removed=%v", code, rt.removed)
	}
}

func TestExecRejectsWorkdirEscape(t *testing.T) {
	rt := newFakeRuntime()
	rt.addContainer("id1", "aitown-sbx-t1", "runsc", map[string]string{ManagedByLabel: ManagedByValue, TaskIDLabel: "t1"})
	ts := newTestServer(t, rt, nil)
	for _, wd := range []string{"/", "/etc", "../t2", "/workspaces/t2", "/workspaces/t1/../t2", "/toolchains/shims", "/workspaces"} {
		code, _ := doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes/id1/exec", ExecRequest{Command: []string{"ls"}, Workdir: wd})
		if code != http.StatusBadRequest {
			t.Fatalf("workdir %q: expected 400, got %d", wd, code)
		}
	}
	if rt.lastExecID != "" {
		t.Fatalf("exec must not reach runtime")
	}
}

func TestExecTimeoutPolicy(t *testing.T) {
	p := DefaultPolicy()
	p.MaxTTLSeconds = 900
	p.MaxExecSeconds = 1800
	if got := p.ExecCeiling(); got != 900 {
		t.Fatalf("ceiling must not exceed TTL, got %d", got)
	}
	if v, err := p.ResolveExecTimeout(0); err != nil || v != 600 {
		t.Fatalf("default: %d %v", v, err)
	}
	if _, err := p.ResolveExecTimeout(901); err == nil {
		t.Fatalf("expected ceiling rejection")
	}
	// Long commands (> old 60s client cap) are accepted.
	if v, err := p.ResolveExecTimeout(300); err != nil || v != 300 {
		t.Fatalf("300: %d %v", v, err)
	}
}

func TestDockerClientHasNoOverallTimeoutAndStreamsLongExec(t *testing.T) {
	c := NewDockerClient("http://127.0.0.1:1")
	if c.httpClient.Timeout != 0 {
		t.Fatalf("http client must not set an overall timeout, got %v", c.httpClient.Timeout)
	}
	if NewDockerClient("/var/run/docker.sock").httpClient.Timeout != 0 {
		t.Fatalf("unix client must not set an overall timeout")
	}
}

func TestDockerClientExecStreamOutlivesControlTimeout(t *testing.T) {
	// Fake Docker API: exec stream starts and takes longer than a short control timeout would allow.
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.45/containers/cid/exec", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"Id":"e1"}`))
	})
	mux.HandleFunc("/v1.45/exec/e1/start", func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write([]byte{1, 0, 0, 0, 0, 0, 0, 3, 'o', 'k', '\n'})
	})
	mux.HandleFunc("/v1.45/exec/e1/json", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ExitCode":0}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewDockerClient(ts.URL)
	res, err := c.Exec(context.Background(), "cid", ExecRequest{Command: []string{"timeout", "1s", "--", "true"}})
	if err != nil || res.Stdout != "ok\n" {
		t.Fatalf("exec: %v %+v", err, res)
	}
	// A context deadline must cancel the stream.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.Exec(ctx, "cid", ExecRequest{Command: []string{"true"}}); err == nil {
		t.Fatalf("expected context deadline error")
	}
}

func TestMountSpecIsolation(t *testing.T) {
	p := DefaultPolicy()
	spec, err := p.ValidateAndBuild(CreateRequest{TaskID: "task_a"})
	if err != nil {
		t.Fatal(err)
	}
	var ws, tc *MountSpec
	for i := range spec.Mounts {
		switch spec.Mounts[i].Source {
		case p.WorkspacesVolume:
			if spec.Mounts[i].Target != CacheDir {
				ws = &spec.Mounts[i]
			}
		case p.ToolchainsVolume:
			tc = &spec.Mounts[i]
		}
	}
	if ws == nil || ws.Subpath != "task_a" || ws.Target != "/workspaces/task_a" || ws.ReadOnly || ws.Type != "volume" {
		t.Fatalf("workspace must be a per-task subpath mount, got %+v", ws)
	}
	if tc == nil || !tc.ReadOnly || tc.Target != "/toolchains" || tc.Subpath != "" {
		t.Fatalf("toolchains must be read-only, got %+v", tc)
	}
	if _, ok := spec.Tmpfs[CacheDir]; ok {
		t.Fatal("build caches must not consume worker tmpfs memory")
	}
	var cache *MountSpec
	for i := range spec.Mounts {
		if spec.Mounts[i].Target == CacheDir {
			cache = &spec.Mounts[i]
		}
	}
	if cache == nil || cache.Type != "volume" || cache.Source != p.WorkspacesVolume || cache.Subpath != "task_a/.aitown-cache" || cache.ReadOnly {
		t.Fatalf("cache must mount only this task's private disk directory: %+v", cache)
	}
	other, err := p.ValidateAndBuild(CreateRequest{TaskID: "task_b"})
	if err != nil {
		t.Fatal(err)
	}
	for _, mount := range other.Mounts {
		if mount.Target == CacheDir && mount.Subpath == cache.Subpath {
			t.Fatal("different tasks must never share a cache subpath")
		}
	}
	env := strings.Join(spec.Env, "\n")
	for _, want := range []string{"GOCACHE=/cache/go-build", "NPM_CONFIG_CACHE=/cache/npm", "CARGO_HOME=/cache/cargo", "MISE_CACHE_DIR=/cache/mise", "NUGET_HTTP_CACHE_PATH=/cache/nuget-http", "DOTNET_CLI_HOME=/cache/dotnet-home", "DOTNET_CLI_WORKLOAD_UPDATE_NOTIFY_DISABLE=true"} {
		if !strings.Contains(env, want) {
			t.Fatalf("missing %s in env", want)
		}
	}
	if strings.Contains(env, "/toolchains/cache") {
		t.Fatalf("no cache env may point at the shared toolchains volume")
	}

	// Docker payload: no full-volume mount.
	for _, m := range dockerMounts(spec.Mounts) {
		if m["Target"] == "/workspaces" {
			t.Fatalf("whole workspaces volume must never be mounted")
		}
	}
	dm := dockerMounts(spec.Mounts)
	vo := dm[0]["VolumeOptions"].(map[string]any)
	if vo["Subpath"] != "task_a" {
		t.Fatalf("docker mount lacks Subpath: %v", dm[0])
	}
}

func TestEnsureWorkspace(t *testing.T) {
	root := t.TempDir()
	p := DefaultPolicy()
	p.WorkspacesRoot = root
	if err := p.EnsureWorkspace("t1"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(root + "/t1")
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o750 {
		t.Fatalf("workspace dir not created with 0750: %v %v", fi, err)
	}
	if err := p.EnsureWorkspace("t1"); err != nil {
		t.Fatalf("idempotent: %v", err)
	}
	cache := root + "/t1/.aitown-cache"
	if fi, err := os.Stat(cache); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("private disk cache permissions: %v %v", fi, err)
	}
	if err := os.Remove(cache); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, cache); err != nil {
		t.Fatal(err)
	}
	if err := p.EnsureWorkspace("t1"); err == nil {
		t.Fatal("symlink cache must be rejected")
	}
	if err := os.Symlink("/etc", root+"/link"); err != nil {
		t.Fatal(err)
	}
	if err := p.EnsureWorkspace("link"); err == nil {
		t.Fatalf("symlink workspace must be rejected")
	}
	if err := p.EnsureWorkspace("../x"); err == nil {
		t.Fatalf("invalid id must be rejected")
	}
}

func TestParallelCreatesRespectMaxConcurrent(t *testing.T) {
	rt := newFakeRuntime()
	rt.createHook = func() { time.Sleep(20 * time.Millisecond) } // widen the race window
	ts := newTestServer(t, rt, func(p *Policy) { p.MaxConcurrent = 3 })

	var wg sync.WaitGroup
	codes := make(chan int, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			code, _ := doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes", CreateRequest{TaskID: "task" + string(rune('a'+i))})
			codes <- code
		}(i)
	}
	wg.Wait()
	close(codes)
	created, limited := 0, 0
	for c := range codes {
		switch c {
		case http.StatusCreated:
			created++
		case http.StatusTooManyRequests:
			limited++
		default:
			t.Fatalf("unexpected status %d", c)
		}
	}
	if created != 3 || limited != 9 || len(rt.created) != 3 {
		t.Fatalf("created=%d limited=%d runtime created=%d", created, limited, len(rt.created))
	}
}

func TestConcurrencyCountsNonRunningActiveStates(t *testing.T) {
	rt := newFakeRuntime()
	rt.sandboxes["a"] = SandboxInfo{ID: "a", State: "created"}
	rt.sandboxes["b"] = SandboxInfo{ID: "b", State: "paused"}
	rt.sandboxes["c"] = SandboxInfo{ID: "c", State: "restarting"}
	rt.sandboxes["d"] = SandboxInfo{ID: "d", State: "exited"}
	ts := newTestServer(t, rt, func(p *Policy) { p.MaxConcurrent = 3 })
	code, _ := doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes", CreateRequest{TaskID: "t1"})
	if code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", code)
	}
}

func TestListenUnixModeAndGroup(t *testing.T) {
	dir, err := os.MkdirTemp("", "brk")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := dir + "/b.sock"
	gid := os.Getgid()
	// Prefer a supplementary group different from the primary one to prove chgrp to a member group.
	if groups, err := os.Getgroups(); err == nil {
		for _, g := range groups {
			if g != gid {
				gid = g
				break
			}
		}
	}
	ln, err := ListenUnix(path, gid)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o660 || fi.Mode()&os.ModeSocket == 0 {
		t.Fatalf("socket mode = %v", fi.Mode())
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Gid) != gid {
		t.Fatalf("socket gid mismatch (want %d)", gid)
	}
	if _, err := ListenUnix(dir+"/c.sock", 1<<30); err == nil && os.Geteuid() != 0 {
		t.Fatalf("chgrp to a non-member group must fail for unprivileged process")
	}
}

func TestValidateEnvRejectsBrightSecretsOnCreateAndExecPaths(t *testing.T) {
	forbidden := []string{
		"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "GOOGLE_API_KEY", "TELEGRAM_BOT_TOKEN", "HERMES_DASHBOARD_PASSWORD",
		"AITOWN_WOODPECKER_TOKEN", "AITOWN_FORGEJO_LEAD_TOKEN", "AITOWN_FORGEJO_TOKEN", "AITOWN_GITHUB_LEAD_TOKEN",
		"AITOWN_GITHUB_APP_TOKEN", "AITOWN_GITHUB_APP_PRIVATE_KEY_PATH", "AITOWN_FORGEJO_ADMIN_TOKEN", "GITHUB_ADMIN_TOKEN",
		"MISTRAL_API_KEY", "some_service_api_key", "openai_api_key",
	}
	for _, name := range forbidden {
		if _, err := validateEnv(map[string]string{name: "x"}); err == nil {
			t.Errorf("validateEnv must reject %s", name)
		}
		// Create path (ValidateAndBuild) uses the same validation as the exec path.
		p := DefaultPolicy()
		if _, err := p.ValidateAndBuild(CreateRequest{TaskID: "t1", Env: map[string]string{"AITOWN_FORGE_TOKEN": "ok"}}); err != nil {
			t.Fatalf("baseline create must pass: %v", err)
		}
		if _, err := p.ValidateAndBuild(CreateRequest{TaskID: "t1", Env: map[string]string{name: "x"}}); err == nil {
			t.Errorf("ValidateAndBuild must reject %s", name)
		}
	}
}

func TestValidateEnvKeepsRoleScopedTokensWorking(t *testing.T) {
	env := map[string]string{
		"AITOWN_FORGE_TOKEN": "t", "GITHUB_TOKEN": "g", "AITOWN_FORGEJO_URL": "https://forge.example.com",
		"AITOWN_FORGE_PROVIDER": "forgejo", "AITOWN_FORGEJO_ENGINEER_TOKEN": "e", "AITOWN_FORGEJO_REVIEWER_TOKEN": "r", "MISE_YES": "1",
	}
	out, err := validateEnv(env)
	if err != nil || len(out) != len(env) {
		t.Fatalf("role-scoped env must pass: %v %v", out, err)
	}
}

// The argv grammar GNU timeout requires: `timeout [OPTION]... [--] DURATION COMMAND...`. Binary-independent, so it
// also guards hosts whose `timeout` is lenient (uutils accepts the broken `DURATION --` form, GNU does not).
func TestWrapWithTimeoutArgvGrammar(t *testing.T) {
	got := WrapWithTimeout([]string{"-weird", "x"}, 7)
	want := []string{"timeout", "--kill-after=10s", "--", "7s", "-weird", "x"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("argv = %q, want %q", got, want)
	}
}

// The wrapper must be accepted by the real `timeout` (on GNU coreutils a `--` after DURATION is executed as the
// command and exits 127); skipped where there is no coreutils-style timeout. The CI e2e job runs it for real.
func TestWrapWithTimeoutRunsUnderRealTimeout(t *testing.T) {
	bin, err := exec.LookPath("timeout")
	if err != nil {
		t.Skip("no timeout binary on this host")
	}
	if out, _ := exec.Command(bin, "--version").CombinedOutput(); !strings.Contains(string(out), "coreutils") {
		t.Skip("timeout is not coreutils")
	}
	run := func(cmd []string, seconds int) (string, int) {
		argv := WrapWithTimeout(cmd, seconds)
		argv[0] = bin
		out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatalf("%v: %v", argv, err)
		}
		return string(out), code
	}
	if out, code := run([]string{"echo", "hi"}, 5); code != 0 || strings.TrimSpace(out) != "hi" {
		t.Fatalf("wrapped echo: exit=%d out=%q", code, out)
	}
	// A command word that starts with '-' is not parsed as a timeout option.
	if out, code := run([]string{"echo", "-n", "x"}, 5); code != 0 || out != "x" {
		t.Fatalf("wrapped echo -n: exit=%d out=%q", code, out)
	}
	if _, code := run([]string{"sleep", "30"}, 1); code != 124 {
		t.Fatalf("expected exit 124 on timeout, got %d", code)
	}
}

func TestExecRejectsForbiddenEnvWith400(t *testing.T) {
	rt := newFakeRuntime()
	rt.addContainer("fullid123", "aitown-sbx-t1", "runsc", map[string]string{ManagedByLabel: ManagedByValue, TaskIDLabel: "t1"})
	ts := newTestServer(t, rt, nil)
	for _, name := range []string{"OPENAI_API_KEY", "TELEGRAM_BOT_TOKEN", "AITOWN_FORGEJO_LEAD_TOKEN", "LD_PRELOAD", "1BAD"} {
		code, body := doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes/aitown-sbx-t1/exec",
			ExecRequest{Command: []string{"env"}, Env: map[string]string{name: "x"}})
		if code != http.StatusBadRequest {
			t.Errorf("%s: HTTP %d (%s), want 400", name, code, body)
		}
	}
	if rt.lastExecID != "" {
		t.Fatalf("runtime must not be reached for a rejected request")
	}
}

func TestFailedCreateRollsBackOnlyNewWorkspace(t *testing.T) {
	root := t.TempDir()
	rt := newFakeRuntime()
	rt.createErr = errors.New("docker unavailable")
	ts := newTestServer(t, rt, func(p *Policy) { p.WorkspacesRoot = root })

	code, _ := doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes", CreateRequest{TaskID: "fresh"})
	if code != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d", code)
	}
	if _, err := os.Stat(root + "/fresh"); !os.IsNotExist(err) {
		t.Fatalf("workspace created for a failed create must be removed, stat err=%v", err)
	}

	// A pre-existing workspace (with data) survives a failed create.
	if err := os.MkdirAll(root+"/keep", 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root+"/keep/work.txt", []byte("data"), 0o640); err != nil {
		t.Fatal(err)
	}
	code, _ = doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes", CreateRequest{TaskID: "keep"})
	if code != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d", code)
	}
	if b, err := os.ReadFile(root + "/keep/work.txt"); err != nil || string(b) != "data" {
		t.Fatalf("pre-existing workspace was damaged: %q %v", b, err)
	}
	// ... and so does an empty pre-existing one.
	if err := os.Mkdir(root+"/empty", 0o750); err != nil {
		t.Fatal(err)
	}
	doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes", CreateRequest{TaskID: "empty"})
	if _, err := os.Stat(root + "/empty"); err != nil {
		t.Fatalf("pre-existing empty workspace must not be deleted: %v", err)
	}
}

func TestProxyContainerHost(t *testing.T) {
	for in, want := range map[string]string{
		"http://aitown-sandbox-egress-proxy:3128": "aitown-sandbox-egress-proxy",
		" http://aitown-e2e-egress-proxy:3128 ":   "aitown-e2e-egress-proxy",
		"http://172.30.0.2:3128":                  "",
		"http://[fd00::2]:3128":                   "",
		"":                                        "",
	} {
		if got := proxyContainerHost(in); got != want {
			t.Errorf("proxyContainerHost(%q) = %q, want %q", in, got, want)
		}
	}
	spec, err := DefaultPolicy().ValidateAndBuild(CreateRequest{TaskID: "task_proxy"})
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if spec.ProxyHost != "aitown-sandbox-egress-proxy" {
		t.Fatalf("default policy must pin the egress proxy name, got %q", spec.ProxyHost)
	}
}

// gVisor sandboxes have no Docker embedded DNS, so the proxy name must reach them through /etc/hosts.
func TestCreatePinsEgressProxyAddressForGVisor(t *testing.T) {
	run := func(t *testing.T, inspect http.HandlerFunc) map[string]any {
		t.Helper()
		var created map[string]any
		mux := http.NewServeMux()
		mux.HandleFunc("/v1.45/containers/aitown-sandbox-egress-proxy/json", inspect)
		mux.HandleFunc("/v1.45/containers/create", func(w http.ResponseWriter, r *http.Request) {
			if err := json.NewDecoder(r.Body).Decode(&created); err != nil {
				t.Errorf("decode create: %v", err)
			}
			_, _ = w.Write([]byte(`{"Id":"sbx1"}`))
		})
		mux.HandleFunc("/v1.45/containers/sbx1/start", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})
		ts := httptest.NewServer(mux)
		defer ts.Close()
		spec, err := DefaultPolicy().ValidateAndBuild(CreateRequest{TaskID: "task_proxy"})
		if err != nil {
			t.Fatalf("validate: %v", err)
		}
		if _, err := NewDockerClient(ts.URL).CreateAndStart(context.Background(), spec); err != nil {
			t.Fatalf("create: %v", err)
		}
		hc, _ := created["HostConfig"].(map[string]any)
		if hc == nil {
			t.Fatalf("create payload without HostConfig: %v", created)
		}
		return hc
	}

	t.Run("address on the sandbox network", func(t *testing.T) {
		hc := run(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"NetworkSettings":{"Networks":{` +
				`"aitown-edge":{"IPAddress":"172.31.0.9"},` +
				`"aitown-sandbox-net":{"IPAddress":"172.30.0.2"}}}}`))
		})
		hosts, _ := hc["ExtraHosts"].([]any)
		if len(hosts) != 1 || hosts[0] != "aitown-sandbox-egress-proxy:172.30.0.2" {
			t.Fatalf("ExtraHosts = %v, want the proxy's sandbox-net address only", hc["ExtraHosts"])
		}
	})
	t.Run("proxy missing keeps creating without a hosts entry", func(t *testing.T) {
		hc := run(t, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, `{"message":"No such container"}`, http.StatusNotFound)
		})
		if _, ok := hc["ExtraHosts"]; ok {
			t.Fatalf("unexpected ExtraHosts %v", hc["ExtraHosts"])
		}
	})
	t.Run("proxy not on the sandbox network", func(t *testing.T) {
		hc := run(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"NetworkSettings":{"Networks":{"aitown-edge":{"IPAddress":"172.31.0.9"}}}}`))
		})
		if _, ok := hc["ExtraHosts"]; ok {
			t.Fatalf("an address on another network must not be pinned: %v", hc["ExtraHosts"])
		}
	})
}

func TestCreateSendsDefaultMemoryAndTTLToDocker(t *testing.T) {
	var created map[string]any
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.45/containers/aitown-sandbox-egress-proxy/json", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"No such container"}`, http.StatusNotFound)
	})
	mux.HandleFunc("/v1.45/containers/create", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&created); err != nil {
			t.Errorf("decode create: %v", err)
		}
		_, _ = w.Write([]byte(`{"Id":"sbx1"}`))
	})
	mux.HandleFunc("/v1.45/containers/sbx1/start", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	// Matches factory/sandbox/__init__.py: neither memory_mb nor ttl_seconds is requested.
	spec, err := DefaultPolicy().ValidateAndBuild(CreateRequest{TaskID: "task_factory_default"})
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if _, err := NewDockerClient(ts.URL).CreateAndStart(context.Background(), spec); err != nil {
		t.Fatalf("create: %v", err)
	}
	hc, _ := created["HostConfig"].(map[string]any)
	if got, _ := hc["Memory"].(float64); int64(got) != 2048*1024*1024 {
		t.Fatalf("HostConfig.Memory = %v, want %d", hc["Memory"], int64(2048*1024*1024))
	}
	cmd, _ := created["Cmd"].([]any)
	if len(cmd) != 2 || cmd[0] != "sleep" || cmd[1] != "3900" {
		t.Fatalf("Cmd = %v, want [sleep 3900]", created["Cmd"])
	}
}
