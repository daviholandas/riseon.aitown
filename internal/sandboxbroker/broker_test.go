package sandboxbroker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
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
	// execErr makes every exec fail, like a stream that breaks when the sandbox dies under the command;
	// execResult replaces the normal result (the exit 128 Docker reports for an exec in a container that died).
	execErr    error
	execResult *ExecResult
	inspects   int
	killed     map[string]bool // containers with a Docker `kill` event
	killErr    error
}

func newFakeRuntime() *fakeRuntime {
	return &fakeRuntime{sandboxes: make(map[string]SandboxInfo), containers: make(map[string]ContainerInfo), killed: map[string]bool{}}
}

// end makes container id look like a sandbox whose main process exited with code at finished.
func (f *fakeRuntime) end(id string, code int, oom bool, finished time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ci := f.containers[id]
	ci.State, ci.ExitCode, ci.OOMKilled, ci.FinishedAt = "exited", code, oom, finished
	f.containers[id] = ci
	f.containers[ci.Name] = ci
	if info, ok := f.sandboxes[id]; ok {
		info.State = "exited"
		f.sandboxes[id] = info
	}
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
	// The first sandbox of a task keeps the predictable ID the tests address; a recreation gets a new one, as
	// Docker would give a new container ID.
	id := "sbx-" + spec.TaskID
	if len(f.created) > 1 {
		id = fmt.Sprintf("%s-%d", id, len(f.created))
	}
	info := SandboxInfo{
		ID:       id,
		Name:     spec.Name,
		TaskID:   spec.TaskID,
		Image:    spec.Image,
		Runtime:  spec.Runtime,
		State:    "running",
		MemoryMB: spec.MemoryBytes / (1024 * 1024),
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
	f.inspects++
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
	if f.execErr != nil {
		return ExecResult{}, f.execErr
	}
	if f.execResult != nil {
		return *f.execResult, nil
	}
	return ExecResult{ExitCode: 0, Stdout: "ok\n"}, nil
}

func (f *fakeRuntime) Remove(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := f.containers[id].Name
	delete(f.sandboxes, id)
	delete(f.containers, id)
	delete(f.containers, name)
	delete(f.killed, id)
	f.removed = append(f.removed, id)
	return nil
}

func (f *fakeRuntime) WasKilled(_ context.Context, id string, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.killed[id], f.killErr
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
	// Omitting MemoryMB and TTLSeconds grants the full policy defaults (4096 MiB, >= 3600s + 150s grace).
	defSpec, err := p.ValidateAndBuild(CreateRequest{TaskID: "task_defaults"})
	if err != nil {
		t.Fatalf("default spec: %v", err)
	}
	if defSpec.MemoryBytes != 4096*1024*1024 {
		t.Fatalf("expected default MemoryBytes 4096 MiB, got %d", defSpec.MemoryBytes)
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
		{"excess memory", CreateRequest{TaskID: "t1", MemoryMB: 8192}},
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
	if len(mounts) != 4 || mounts[0]["Target"] != "/workspaces/review" {
		t.Fatalf("expected workspace, toolchains, disk cache and home, got %v", mounts)
	}
	if mounts[0]["ReadOnly"] != true || mounts[1]["ReadOnly"] != true {
		t.Fatalf("workspace and toolchains must stay read-only: %v", mounts)
	}
	cacheMount := mounts[2]
	cacheVO := cacheMount["VolumeOptions"].(map[string]any)
	if cacheMount["Target"] != CacheDir || cacheMount["ReadOnly"] != false || cacheVO["Subpath"] != ReadOnlyCacheRoot+"/review" {
		t.Fatalf("expected per-run disk cache outside read-only workspace, got %v", cacheMount)
	}
	homeVO := mounts[3]["VolumeOptions"].(map[string]any)
	if mounts[3]["Target"] != HomeDir || mounts[3]["ReadOnly"] != false || homeVO["Subpath"] != ReadOnlyCacheRoot+"/review/home" {
		t.Fatalf("expected the home inside the per-run disk cache, got %v", mounts[3])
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
	p.MaxTotalMemoryBytes = 2 * p.MaxMemoryBytes
	p.MaxDiskBytes = 1024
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
	if stopped := srv.EnforceDiskLimit(context.Background()); stopped != 1 {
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

// A sandbox that may write has the same limit: what it stops is the sandbox, and the project stays for the next run.
func TestDiskLimitOfAWritableSandbox(t *testing.T) {
	rt := newFakeRuntime()
	p := DefaultPolicy()
	p.WorkspacesRoot = t.TempDir()
	p.MaxConcurrent = 2
	p.MaxTotalMemoryBytes = 2 * p.MaxMemoryBytes
	p.MaxDiskBytes = 1024
	srv := NewServer(p, rt)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	over, small := createSandbox(t, ts, "rw_over"), createSandbox(t, ts, "rw_small")
	project := filepath.Join(p.WorkspacesRoot, "rw_over", "repo")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	// The project itself is not part of the limit.
	if err := os.WriteFile(filepath.Join(project, "main.go"), make([]byte, 8192), 0o600); err != nil {
		t.Fatal(err)
	}
	if stopped := srv.EnforceDiskLimit(context.Background()); stopped != 0 {
		t.Fatalf("nothing is over the limit, stopped %d", stopped)
	}
	if err := os.WriteFile(filepath.Join(p.WorkspacesRoot, "rw_over", ".aitown-cache", "home", "bundle"), make([]byte, 8192), 0o600); err != nil {
		t.Fatal(err)
	}
	if stopped := srv.EnforceDiskLimit(context.Background()); stopped != 1 {
		t.Fatalf("expected one sandbox stopped for the disk limit, got %d", stopped)
	}
	if _, err := os.Stat(filepath.Join(project, "main.go")); err != nil {
		t.Fatalf("the project must stay: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(p.WorkspacesRoot, "rw_over", ".aitown-cache")); !os.IsNotExist(err) {
		t.Fatalf("the cache must go: %v", err)
	}
	code, body := doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes/"+over+"/exec", ExecRequest{Command: []string{"true"}})
	if code != http.StatusGone || !strings.Contains(string(body), `"code":"out_of_disk"`) {
		t.Fatalf("the run must learn why its sandbox ended: %d %s", code, body)
	}
	if info, err := rt.Inspect(context.Background(), small); err != nil || !sandboxActive(info.State) {
		t.Fatalf("the other sandbox must go on: %+v %v", info, err)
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
	p.MaxTotalMemoryBytes = 2 * p.MaxMemoryBytes
	p.MaxDiskBytes = 1024 * 1024
	srv := NewServer(p, rt)

	// 1. A sandbox that chmods a cache subdirectory to 0000 cannot bypass EnforceDiskLimit.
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
	if stopped := srv.EnforceDiskLimit(context.Background()); stopped != 1 {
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
			if spec.Mounts[i].Target != CacheDir && spec.Mounts[i].Target != HomeDir {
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
	// The home has the room of the disk and allows execution: tools unpack programs there.
	if options, ok := spec.Tmpfs[HomeDir]; ok {
		t.Fatalf("the home must not be in the memory of the sandbox: %q", options)
	}
	var cache, home *MountSpec
	for i := range spec.Mounts {
		switch spec.Mounts[i].Target {
		case CacheDir:
			cache = &spec.Mounts[i]
		case HomeDir:
			home = &spec.Mounts[i]
		}
	}
	if cache == nil || cache.Type != "volume" || cache.Source != p.WorkspacesVolume || cache.Subpath != "task_a/.aitown-cache" || cache.ReadOnly {
		t.Fatalf("cache must mount only this task's private disk directory: %+v", cache)
	}
	if home == nil || home.Source != p.WorkspacesVolume || home.Subpath != "task_a/.aitown-cache/home" || home.ReadOnly {
		t.Fatalf("home must be a directory of this task's disk cache: %+v", home)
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
	if err := os.RemoveAll(cache); err != nil {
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
	ts := newTestServer(t, rt, func(p *Policy) {
		p.MaxConcurrent = 3
		// The concurrency test is about counts: give the memory pool room for its three sandboxes.
		p.MaxTotalMemoryBytes = 4 * p.MaxMemoryBytes
	})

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
	ts := newTestServer(t, rt, func(p *Policy) {
		p.MaxConcurrent = 3
		// The pre-seeded sandboxes carry no memory label, so each counts at the policy maximum.
		p.MaxTotalMemoryBytes = 4 * p.MaxMemoryBytes
	})
	code, _ := doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes", CreateRequest{TaskID: "t1"})
	if code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", code)
	}
}

// The sum of the memory limits of the open sandboxes is the admission rule (ADR-0016: any number of agents, the
// broker says what fits): a sandbox that does not fit in the pool is refused with 429 and nothing is created.
func TestTotalMemoryPoolRefusesWhatDoesNotFit(t *testing.T) {
	rt := newFakeRuntime()
	ts := newTestServer(t, rt, func(p *Policy) {
		p.MaxMemoryBytes = 2048 * 1024 * 1024
		p.MaxConcurrent = 8
		p.MaxTotalMemoryBytes = 4096 * 1024 * 1024
	})
	// Two sandboxes of half the pool, then a third that does not fit.
	for _, tc := range []struct {
		task   string
		memory int64
		code   int
	}{{"a", 2048, http.StatusCreated}, {"b", 2048, http.StatusCreated}, {"c", 1, http.StatusTooManyRequests}} {
		code, body := doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes", CreateRequest{TaskID: tc.task, MemoryMB: tc.memory})
		if code != tc.code {
			t.Fatalf("create %s (%d MiB): %d %s", tc.task, tc.memory, code, body)
		}
	}
	if len(rt.created) != 2 {
		t.Fatalf("only the sandboxes that fit may exist, created=%d", len(rt.created))
	}
	// A sandbox that fits again is accepted without touching the pool configuration.
	code, _ := doReq(t, http.MethodDelete, ts.URL+"/v1/sandboxes/sbx-a", nil)
	if code != http.StatusOK {
		t.Fatalf("remove a: %d", code)
	}
	code, body := doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes", CreateRequest{TaskID: "d", MemoryMB: 2048})
	if code != http.StatusCreated {
		t.Fatalf("create after a removal: %d %s", code, body)
	}
	// The refusal names the pool, the reservation and the need, so the caller can say when to try again.
	code, body = doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes", CreateRequest{TaskID: "e", MemoryMB: 2048})
	if code != http.StatusTooManyRequests || !strings.Contains(string(body), "sandbox memory pool full") {
		t.Fatalf("a refusal must name the pool: %d %s", code, body)
	}
}

// A sandbox from before the memory label is counted at the per-sandbox maximum, never as free.
func TestTotalMemoryCountsUnlabelledSandboxAsMaximum(t *testing.T) {
	rt := newFakeRuntime()
	rt.sandboxes["old"] = SandboxInfo{ID: "old", Name: "aitown-sbx-old", State: "running", TaskID: "old"}
	ts := newTestServer(t, rt, func(p *Policy) {
		p.MaxTotalMemoryBytes = p.MaxMemoryBytes
	})
	code, body := doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes", CreateRequest{TaskID: "new", MemoryMB: 64})
	if code != http.StatusTooManyRequests || !strings.Contains(string(body), "sandbox memory pool full") {
		t.Fatalf("an unlabelled sandbox must fill the pool: %d %s", code, body)
	}
}

// The pool check is off when MaxTotalMemoryBytes is unset: only the per-sandbox and count limits apply.
func TestTotalMemoryPoolDisabledWhenUnset(t *testing.T) {
	rt := newFakeRuntime()
	ts := newTestServer(t, rt, func(p *Policy) { p.MaxTotalMemoryBytes = 0 })
	for _, task := range []string{"one", "two"} {
		code, body := doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes", CreateRequest{TaskID: task})
		if code != http.StatusCreated {
			t.Fatalf("create %s without a pool: %d %s", task, code, body)
		}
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
	if got, _ := hc["Memory"].(float64); int64(got) != 4096*1024*1024 {
		t.Fatalf("HostConfig.Memory = %v, want %d", hc["Memory"], int64(4096*1024*1024))
	}
	// Memory plus swap is explicit: 1 GiB of swap above the 4 GiB limit, not Docker's default of another 4 GiB.
	if got, _ := hc["MemorySwap"].(float64); int64(got) != 5120*1024*1024 {
		t.Fatalf("HostConfig.MemorySwap = %v, want %d", hc["MemorySwap"], int64(5120*1024*1024))
	}
	// A dead sandbox must stay inspectable until the broker recorded how it ended.
	if auto, _ := hc["AutoRemove"].(bool); auto {
		t.Fatalf("HostConfig.AutoRemove must be false: %v", hc)
	}
	cmd, _ := created["Cmd"].([]any)
	if len(cmd) != 2 || cmd[0] != "sleep" || cmd[1] != "3900" {
		t.Fatalf("Cmd = %v, want [sleep 3900]", created["Cmd"])
	}
}

// A sandbox gets swap in proportion to its memory (a quarter), capped by the policy: a 256 MiB sandbox dies
// quickly instead of thrashing the host swap, and a 4 GiB one gets 1 GiB. Zero caps swap entirely.
func TestSwapAllowanceFollowsMemoryUpToThePolicyCap(t *testing.T) {
	for memoryMB, wantSwapMB := range map[int64]int64{4096: 1024, 2048: 512, 1024: 256, 256: 64, 128: 32} {
		spec, err := DefaultPolicy().ValidateAndBuild(CreateRequest{TaskID: "swap", MemoryMB: memoryMB})
		if err != nil {
			t.Fatalf("%d MiB: %v", memoryMB, err)
		}
		if got := spec.MemorySwapBytes - spec.MemoryBytes; got != wantSwapMB*1024*1024 {
			t.Errorf("%d MiB: swap = %d, want %d MiB", memoryMB, got, wantSwapMB*1024*1024)
		}
	}
	p := DefaultPolicy()
	p.MaxSwapBytes = 0
	spec, err := p.ValidateAndBuild(CreateRequest{TaskID: "swap"})
	if err != nil {
		t.Fatal(err)
	}
	if spec.MemorySwapBytes != spec.MemoryBytes {
		t.Fatalf("without a swap allowance MemorySwap must equal memory, got %d and %d", spec.MemorySwapBytes, spec.MemoryBytes)
	}
}

// Temporary files belong on the disk cache, not on the tmpfs charged to the sandbox memory: every TMPDIR-like
// setting and the JVM's own point at a per-run directory on /cache that the broker creates for both kinds of run.
func TestTemporaryFilesGoToTheDiskCache(t *testing.T) {
	root := t.TempDir()
	rt := newFakeRuntime()
	p := DefaultPolicy()
	p.WorkspacesRoot = root
	// Two default-size sandboxes at once: the memory pool must say so.
	p.MaxTotalMemoryBytes = 2 * p.MaxMemoryBytes
	ts := httptest.NewServer(NewServer(p, rt).Handler())
	defer ts.Close()
	for _, tc := range []struct {
		task     string
		readOnly bool
		cache    string
	}{{"tmp_rw", false, filepath.Join(root, "tmp_rw", ".aitown-cache")}, {"tmp_ro", true, filepath.Join(root, ReadOnlyCacheRoot, "tmp_ro")}} {
		code, body := doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes", CreateRequest{TaskID: tc.task, WorkspaceReadOnly: tc.readOnly})
		if code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", tc.task, code, body)
		}
		for _, d := range []string{tc.cache, filepath.Join(tc.cache, "tmp"), filepath.Join(tc.cache, "home")} {
			if fi, err := os.Stat(d); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
				t.Errorf("%s: %s must exist as a private directory, got %v %v", tc.task, d, fi, err)
			}
		}
	}
	env := map[string]string{}
	for _, entry := range rt.created[0].Env {
		if key, value, ok := strings.Cut(entry, "="); ok {
			env[key] = value
		}
	}
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		if env[key] != CacheTmpDir {
			t.Errorf("%s = %q, want %q", key, env[key], CacheTmpDir)
		}
	}
	if !strings.Contains(env["JAVA_TOOL_OPTIONS"], "-Djava.io.tmpdir="+CacheTmpDir) {
		t.Errorf("JAVA_TOOL_OPTIONS = %q: the JVM only reads java.io.tmpdir", env["JAVA_TOOL_OPTIONS"])
	}
	if _, ok := rt.created[0].Tmpfs["/tmp"]; !ok {
		t.Errorf("/tmp must stay mounted and usable: %v", rt.created[0].Tmpfs)
	}
	// The per-run directory must be a real directory, never a redirect planted in the cache volume.
	if err := os.Remove(filepath.Join(root, "tmp_rw", ".aitown-cache", "tmp")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, filepath.Join(root, "tmp_rw", ".aitown-cache", "tmp")); err != nil {
		t.Fatal(err)
	}
	rt.end("sbx-tmp_rw", 137, false, time.Now())
	code, body := doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes", CreateRequest{TaskID: "tmp_rw"})
	if code != http.StatusInternalServerError || !strings.Contains(string(body), "not a directory") {
		t.Fatalf("a symlinked tmp directory must refuse the create: %d %s", code, body)
	}
	if len(rt.created) != 2 {
		t.Fatalf("no sandbox may start on a refused workspace: %d creates", len(rt.created))
	}
}

// createSandbox creates task through the broker and returns the container ID.
func createSandbox(t *testing.T, ts *httptest.Server, task string) string {
	t.Helper()
	code, body := doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes", CreateRequest{TaskID: task, TTLSeconds: 600})
	if code != http.StatusCreated {
		t.Fatalf("create %s: %d %s", task, code, body)
	}
	var info SandboxInfo
	if err := json.Unmarshal(body, &info); err != nil || info.ID == "" {
		t.Fatalf("create %s: bad answer %s (%v)", task, body, err)
	}
	return info.ID
}

// A sandbox killed by the memory cgroup mid-command is reported with its cause, not as "not found": the command
// that died gets 410 out_of_memory with the limit, so does any later exec, and the replacement created for the
// same run takes the name over while the old ID keeps answering how it ended.
func TestExecReportsSandboxThatRanOutOfMemory(t *testing.T) {
	rt := newFakeRuntime()
	ts := newTestServer(t, rt, func(p *Policy) {
		// The replacement of the dead sandbox appears beside the still-running one.
		p.MaxTotalMemoryBytes = 2 * p.MaxMemoryBytes
	})
	id := createSandbox(t, ts, "oom")

	// The exec stream breaks under the command and the daemon records the death a moment later: the sentry of a
	// runsc container killed by the memory cgroup may carry OOMKilled=false and exit 137 (proved on real gVisor:
	// Docker 29 sets OOMKilled and emits an `oom` event, but no `kill` event).
	rt.execErr = errors.New("inspect exec: docker API GET returned 404")
	go func() {
		time.Sleep(400 * time.Millisecond)
		rt.end(id, 137, false, time.Now())
	}()
	rt.mu.Lock()
	inspects := rt.inspects
	rt.mu.Unlock()
	code, body := doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes/"+id+"/exec", ExecRequest{Command: []string{"make", "test"}})
	if code != http.StatusGone || !strings.Contains(string(body), `"code":"out_of_memory"`) ||
		!strings.Contains(string(body), `"memory_mb":4096`) || !strings.Contains(string(body), "ran out of memory") {
		t.Fatalf("exec on a sandbox killed by the memory cgroup: %d %s", code, body)
	}
	rt.mu.Lock()
	polled := rt.inspects - inspects
	rt.mu.Unlock()
	if polled < 2 {
		t.Fatalf("the broker must wait for the daemon to record the death (inspects: %d)", polled)
	}
	rt.execErr = nil

	// Any later exec on the dead sandbox answers the same, and so does exec by name.
	for _, ref := range []string{id, "aitown-sbx-oom"} {
		code, body = doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes/"+ref+"/exec", ExecRequest{Command: []string{"true"}})
		if code != http.StatusGone || !strings.Contains(string(body), `"code":"out_of_memory"`) {
			t.Fatalf("exec on %s after the kill: %d %s", ref, code, body)
		}
	}
	if rt.lastExecID != id {
		t.Fatalf("no command may run on a dead sandbox, exec reached %q", rt.lastExecID)
	}

	// Docker's own verdict, when the runtime reports it, needs no further evidence (Docker 29 and current runsc
	// set it), and an event log that cannot be read does not matter then.
	flagged := createSandbox(t, ts, "oom_flagged")
	rt.killErr = errors.New("docker unavailable")
	rt.end(flagged, 137, true, time.Now())
	code, body = doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes/"+flagged+"/exec", ExecRequest{Command: []string{"true"}})
	if code != http.StatusGone || !strings.Contains(string(body), `"code":"out_of_memory"`) {
		t.Fatalf("OOMKilled=true: %d %s", code, body)
	}
	rt.killErr = nil

	// The run recreates the sandbox: the dead container gives way, its read-only cache is kept for the run.
	code, body = doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes", CreateRequest{TaskID: "oom", TTLSeconds: 120})
	if code != http.StatusCreated {
		t.Fatalf("recreate after out of memory: %d %s", code, body)
	}
	var info SandboxInfo
	if err := json.Unmarshal(body, &info); err != nil || info.ID == id {
		t.Fatalf("the replacement must be a new container: %s (%v)", body, err)
	}
	if !slices.Contains(rt.removed, id) || len(rt.created) != 3 {
		t.Fatalf("the dead container must be replaced: removed=%v created=%d", rt.removed, len(rt.created))
	}
	if !info.ExpiresAt.After(time.Now()) || info.MemoryMB != 4096 {
		t.Fatalf("the create answer must carry the limit and the deadline: %+v", info)
	}
	code, body = doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes/"+id+"/exec", ExecRequest{Command: []string{"true"}})
	if code != http.StatusGone || !strings.Contains(string(body), `"code":"out_of_memory"`) {
		t.Fatalf("the replaced ID must still answer how it ended: %d %s", code, body)
	}
	code, body = doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes/"+info.ID+"/exec", ExecRequest{Command: []string{"true"}})
	if code != http.StatusOK {
		t.Fatalf("the replacement must run commands: %d %s", code, body)
	}
	code, body = doReq(t, http.MethodDelete, ts.URL+"/v1/sandboxes/"+id, nil)
	if code != http.StatusOK {
		t.Fatalf("DELETE of the replaced sandbox: %d %s", code, body)
	}
}

// Real gVisor: the exec of a sandbox the memory cgroup killed under it does not fail in the Docker API. It ends
// with exit 128 and the shim's "containerManager.WaitPID failed: EOF", and the container is dead. That is not a
// result: the broker waits for the daemon to record the death and reports how the sandbox ended.
func TestExecExit128OnKilledSandboxIsReportedAsItsEnd(t *testing.T) {
	rt := newFakeRuntime()
	ts := newTestServer(t, rt, nil)
	id := createSandbox(t, ts, "exit128")
	rt.execResult = &ExecResult{ExitCode: 128, Stderr: "waiting on pid 5: urpc method \"containerManager.WaitPID\" failed: EOF\n"}
	go func() {
		time.Sleep(400 * time.Millisecond)
		rt.end(id, 137, true, time.Now())
	}()
	code, body := doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes/"+id+"/exec", ExecRequest{Command: []string{"tail", "/dev/zero"}})
	if code != http.StatusGone || !strings.Contains(string(body), `"code":"out_of_memory"`) {
		t.Fatalf("exit 128 of a sandbox killed under the command: %d %s, want 410 out_of_memory", code, body)
	}

	// Exit 128 from a sandbox that is alive (Docker could not start the exec) stays an ordinary result.
	alive := createSandbox(t, ts, "exit128_alive")
	rt.execResult = &ExecResult{ExitCode: 128}
	code, body = doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes/"+alive+"/exec", ExecRequest{Command: []string{"true"}})
	if code != http.StatusOK || !strings.Contains(string(body), `"exit_code":128`) {
		t.Fatalf("exit 128 of a live sandbox: %d %s, want the result", code, body)
	}
}

// The other ways a sandbox ends are told apart the same way, and only a sandbox that never existed is a 404.
func TestExecDistinguishesExpiredRemovedAndUnknownEnds(t *testing.T) {
	rt := newFakeRuntime()
	ts := newTestServer(t, rt, nil)
	cases := []struct {
		task   string
		code   int
		oom    bool
		killed bool
		want   string
	}{
		{"ttl", 0, false, false, EndExpired},          // the idle `sleep TTL` ran out
		{"docker_kill", 137, false, true, EndRemoved}, // someone asked the daemon for SIGKILL
		{"docker_stop", 143, false, true, EndRemoved},
		{"panic", 2, false, false, EndUnknown},
	}
	ids := map[string]string{}
	for _, tc := range cases {
		ids[tc.task] = createSandbox(t, ts, tc.task)
		rt.killed[ids[tc.task]] = tc.killed
		rt.end(ids[tc.task], tc.code, tc.oom, time.Now())
		code, body := doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes/"+ids[tc.task]+"/exec", ExecRequest{Command: []string{"true"}})
		if code != http.StatusGone || !strings.Contains(string(body), `"code":"`+tc.want+`"`) {
			t.Errorf("%s (exit %d): %d %s, want 410 %s", tc.task, tc.code, code, body, tc.want)
		}
	}

	// A sandbox that was removed through the broker answers 410 removed by ID and 200 to a repeated DELETE.
	id := createSandbox(t, ts, "gone")
	if code, _ := doReq(t, http.MethodDelete, ts.URL+"/v1/sandboxes/"+id, nil); code != http.StatusOK {
		t.Fatalf("DELETE: %d", code)
	}
	code, body := doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes/"+id+"/exec", ExecRequest{Command: []string{"true"}})
	if code != http.StatusGone || !strings.Contains(string(body), `"code":"removed"`) {
		t.Fatalf("exec after DELETE: %d %s", code, body)
	}
	if code, _ := doReq(t, http.MethodDelete, ts.URL+"/v1/sandboxes/"+id, nil); code != http.StatusOK {
		t.Fatalf("DELETE of an already removed sandbox must confirm: %d", code)
	}

	// Never existed: 404, for exec and DELETE alike.
	for _, ref := range []string{"sbx-never", "aitown-sbx-never", "deadbeef"} {
		if code, _ := doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes/"+ref+"/exec", ExecRequest{Command: []string{"true"}}); code != http.StatusNotFound {
			t.Errorf("exec on %s: %d, want 404", ref, code)
		}
		if code, _ := doReq(t, http.MethodDelete, ts.URL+"/v1/sandboxes/"+ref, nil); code != http.StatusNotFound {
			t.Errorf("DELETE %s: %d, want 404", ref, code)
		}
	}

	// When the daemon's event log cannot be read, exit 137 is not guessed.
	rt.killErr = errors.New("docker unavailable")
	id = createSandbox(t, ts, "unattributed")
	rt.end(id, 137, false, time.Now())
	code, body = doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes/"+id+"/exec", ExecRequest{Command: []string{"true"}})
	if code != http.StatusGone || !strings.Contains(string(body), `"code":"unknown"`) {
		t.Fatalf("unreadable events: %d %s", code, body)
	}
}

// No dead container or record leaks: the reaper removes dead sandboxes after endRetention (with their read-only
// cache), forgets records after endRecordRetention and never keeps more than maxEndRecords of them.
func TestReaperRemovesDeadSandboxesAndOldRecords(t *testing.T) {
	root := t.TempDir()
	rt := newFakeRuntime()
	p := DefaultPolicy()
	p.WorkspacesRoot = root
	p.MaxTotalMemoryBytes = 2 * p.MaxMemoryBytes
	srv := NewServer(p, rt)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	fresh := createSandbox(t, ts, "dead_fresh")
	old := createSandbox(t, ts, "dead_old")
	rt.end(fresh, 137, false, time.Now())
	rt.end(old, 0, false, time.Now().Add(-endRetention-time.Minute))
	roCache := filepath.Join(root, ReadOnlyCacheRoot, "dead_old")
	if err := os.MkdirAll(roCache, 0o700); err != nil {
		t.Fatal(err)
	}
	if removed := srv.ReapExpired(context.Background(), time.Now()); removed != 1 || len(rt.removed) != 1 || rt.removed[0] != old {
		t.Fatalf("only the sandbox past endRetention may be removed now, got %d (removed=%v)", removed, rt.removed)
	}
	if _, err := os.Lstat(roCache); !os.IsNotExist(err) {
		t.Fatalf("the read-only cache goes with its dead container: %v", err)
	}
	for _, id := range []string{fresh, old} {
		code, body := doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes/"+id+"/exec", ExecRequest{Command: []string{"true"}})
		want := `"code":"out_of_memory"`
		if id == old {
			want = `"code":"expired"`
		}
		if code != http.StatusGone || !strings.Contains(string(body), want) {
			t.Fatalf("exec on %s after the sweep: %d %s, want 410 %s", id, code, body, want)
		}
	}
	// The next sandbox is not blocked by the dead one: it never counted as active.
	srv.policy.MaxConcurrent = 1
	createSandbox(t, ts, "after_death")

	// Everything past the retention goes, and the records follow after their own.
	later := time.Now().Add(endRetention + time.Minute)
	srv.ReapExpired(context.Background(), later)
	if !slices.Contains(rt.removed, fresh) {
		t.Fatalf("the fresh dead sandbox must go once past endRetention: removed=%v", rt.removed)
	}
	code, body := doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes/"+fresh+"/exec", ExecRequest{Command: []string{"true"}})
	if code != http.StatusGone || !strings.Contains(string(body), `"code":"out_of_memory"`) {
		t.Fatalf("the record outlives the container: %d %s", code, body)
	}
	srv.ReapExpired(context.Background(), later.Add(endRecordRetention+time.Minute))
	code, _ = doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes/"+fresh+"/exec", ExecRequest{Command: []string{"true"}})
	if code != http.StatusNotFound {
		t.Fatalf("a record past endRecordRetention must be forgotten: %d", code)
	}
	srv.recordEnd("overflow", endRecord{reason: EndOOM, endedAt: time.Now().Add(-time.Hour)})
	for i := range maxEndRecords {
		srv.recordEnd(fmt.Sprintf("bulk-%d", i), endRecord{reason: EndOOM, endedAt: time.Now()})
	}
	if _, kept := srv.endOf("overflow"); kept || len(srv.ended) != maxEndRecords {
		t.Fatalf("records must stay bounded: len=%d oldest kept=%v", len(srv.ended), kept)
	}
}

// A broker that restarts finds the sandboxes that died while it was down and still answers how they ended.
func TestBrokerRestartRecoversHowDeadSandboxesEnded(t *testing.T) {
	rt := newFakeRuntime()
	ts := newTestServer(t, rt, func(p *Policy) { p.MaxTotalMemoryBytes = 2 * p.MaxMemoryBytes })
	oom := createSandbox(t, ts, "down_oom")
	killed := createSandbox(t, ts, "down_killed")
	for _, id := range []string{oom, killed} {
		rt.end(id, 137, false, time.Now())
	}
	rt.killed[killed] = true

	// The new broker knows nothing of the first life: only Docker's state is left.
	restarted := NewServer(DefaultPolicy(), rt)
	restartedTs := httptest.NewServer(restarted.Handler())
	defer restartedTs.Close()
	for id, want := range map[string]string{oom: EndOOM, killed: EndRemoved} {
		code, body := doReq(t, http.MethodPost, restartedTs.URL+"/v1/sandboxes/"+id+"/exec", ExecRequest{Command: []string{"true"}})
		if code != http.StatusGone || !strings.Contains(string(body), `"code":"`+want+`"`) {
			t.Errorf("after restart exec on %s: %d %s, want 410 %s", id, code, body, want)
		}
	}
	if code, _ := doReq(t, http.MethodPost, restartedTs.URL+"/v1/sandboxes/sbx-never/exec", ExecRequest{Command: []string{"true"}}); code != http.StatusNotFound {
		t.Errorf("an unknown sandbox is still a 404 after restart: %d", code)
	}
	// The sweep at startup records them and lets exec keep answering after the containers are gone.
	restarted.ReapExpired(context.Background(), time.Now().Add(endRetention+time.Minute))
	if len(rt.removed) != 2 {
		t.Fatalf("dead containers past retention must be removed at the sweep: %v", rt.removed)
	}
	code, body := doReq(t, http.MethodPost, restartedTs.URL+"/v1/sandboxes/"+oom+"/exec", ExecRequest{Command: []string{"true"}})
	if code != http.StatusGone || !strings.Contains(string(body), `"code":"out_of_memory"`) {
		t.Fatalf("after the sweep: %d %s", code, body)
	}
}

// WasKilled reads the daemon's buffered `kill` events for the container only, between the start and now, and
// does not stream (the window closes by itself).
func TestWasKilledReadsBufferedKillEvents(t *testing.T) {
	queries := make(chan url.Values, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.45/events", func(w http.ResponseWriter, r *http.Request) {
		queries <- r.URL.Query()
		if !strings.Contains(r.URL.Query().Get("filters"), "container") {
			http.Error(w, "unfiltered", http.StatusBadRequest)
			return
		}
		if strings.Contains(r.URL.Query().Get("filters"), "other") {
			_, _ = w.Write([]byte(`{"Type":"container","Action":"die","Actor":{"ID":"cid"}}` + "\n"))
			return
		}
		_, _ = w.Write([]byte(`{"Type":"container","Action":"exec_create","Actor":{"ID":"cid"}}` + "\n" +
			`{"Type":"container","Action":"kill","Actor":{"ID":"cid","Attributes":{"signal":"9"}}}` + "\n" +
			`{"Type":"container","Action":"die","Actor":{"ID":"cid"}}` + "\n"))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewDockerClient(ts.URL)
	since := time.Now().Add(-time.Minute)
	killed, err := c.WasKilled(context.Background(), "cid", since)
	if err != nil || !killed {
		t.Fatalf("a kill event must be found: killed=%v err=%v", killed, err)
	}
	query := <-queries
	sinceValue, untilValue := query.Get("since"), query.Get("until")
	// The daemon filters with whole seconds and keeps events up to `until` only: both must carry the fraction,
	// or a kill in the current second is missed.
	if !strings.HasPrefix(sinceValue, strconv.FormatInt(since.Unix(), 10)+".") || !strings.Contains(untilValue, ".") {
		t.Fatalf("since/until must be sub-second timestamps: since=%q until=%q", sinceValue, untilValue)
	}
	if untilSeconds, _ := strconv.ParseFloat(untilValue, 64); untilSeconds > float64(time.Now().Unix()+1) {
		t.Fatalf("until must not be in the future (the stream would wait): %q", untilValue)
	}
	// Another container's kill is not this one's.
	if killed, err := c.WasKilled(context.Background(), "other", since); err != nil || killed {
		t.Fatalf("no kill event for this container: killed=%v err=%v", killed, err)
	}
}
