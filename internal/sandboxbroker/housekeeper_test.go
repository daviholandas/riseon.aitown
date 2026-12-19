package sandboxbroker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeHousekeeperRuntime struct {
	mu      sync.Mutex
	created []HousekeeperSpec
	runs    map[string]HousekeeperRun // by run id
	product []SandboxInfo
	removed []string
	listErr error
}

func newFakeHousekeeperRuntime() *fakeHousekeeperRuntime {
	return &fakeHousekeeperRuntime{runs: map[string]HousekeeperRun{}}
}

func (f *fakeHousekeeperRuntime) CreateOneShot(_ context.Context, spec HousekeeperSpec) (HousekeeperRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created = append(f.created, spec)
	run := HousekeeperRun{ID: "id-" + spec.RunID, Name: spec.Name, RunID: spec.RunID, DefectID: spec.DefectID,
		Runtime: spec.Runtime, State: "running", Deadline: spec.Deadline, Managed: true}
	f.runs[spec.RunID] = run
	return run, nil
}

func (f *fakeHousekeeperRuntime) ListRuns(context.Context) ([]HousekeeperRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := make([]HousekeeperRun, 0, len(f.runs))
	for _, r := range f.runs {
		out = append(out, r)
	}
	return out, nil
}

func (f *fakeHousekeeperRuntime) InspectRun(_ context.Context, runID string) (HousekeeperRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.runs[runID]
	if !ok {
		return HousekeeperRun{}, ErrNotFound
	}
	return r, nil
}

func (f *fakeHousekeeperRuntime) Remove(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, r := range f.runs {
		if r.ID == id {
			delete(f.runs, k)
		}
	}
	f.removed = append(f.removed, id)
	return nil
}

func (f *fakeHousekeeperRuntime) List(context.Context) ([]SandboxInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]SandboxInfo(nil), f.product...), nil
}

func (f *fakeHousekeeperRuntime) createdCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.created)
}

func testHousekeeperPolicy() HousekeeperPolicy {
	p := DefaultHousekeeperPolicy()
	p.Image = "registry.example/aitown-housekeeper@sha256:" + strings.Repeat("a", 64)
	return p
}

func validHousekeeperEnv() map[string]string {
	return map[string]string{
		"HOUSEKEEPER_API_URL":          "http://aitown-housekeeper-api:8080",
		"HOUSEKEEPER_AGENT_TOKEN":      "agent-token-value",
		"HOUSEKEEPER_MINIMAX_BASE_URL": "http://aitown-housekeeper-gateway:8080/minimax",
		"HOUSEKEEPER_ZAI_BASE_URL":     "http://aitown-housekeeper-gateway:8080/zai",
		"HOUSEKEEPER_MODEL":            "minimax-code/MiniMax-M4",
		"HOUSEKEEPER_FALLBACK_MODEL":   "zai/glm-5.4",
	}
}

func newHousekeeperTestServer(t *testing.T, rt *fakeHousekeeperRuntime, mutate func(*HousekeeperPolicy)) *httptest.Server {
	t.Helper()
	p := testHousekeeperPolicy()
	if mutate != nil {
		mutate(&p)
	}
	ts := httptest.NewServer(NewHousekeeperServer(p, rt).Handler())
	t.Cleanup(ts.Close)
	return ts
}

func TestHousekeeperSpecIsFixedByPolicy(t *testing.T) {
	p := testHousekeeperPolicy()
	now := time.Unix(1_800_000_000, 0)
	spec, err := p.ValidateRun(HousekeeperRunRequest{RunID: "hk-20261218-ab12", DefectID: "t_abc123", Env: validHousekeeperEnv()}, now)
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if spec.Runtime != "runsc" || spec.Network != "aitown-housekeeper-net" || spec.Image != p.Image {
		t.Fatalf("unexpected runtime/network/image: %+v", spec)
	}
	if spec.MemoryBytes != 2048*1024*1024 || spec.NanoCPUs != 1_000_000_000 || spec.PidsLimit != 256 || spec.TTLSeconds != 1200 {
		t.Fatalf("limits are not the policy defaults: %+v", spec)
	}
	if !spec.Deadline.Equal(now.Add(1200 * time.Second)) {
		t.Fatalf("deadline = %v", spec.Deadline)
	}
	env := strings.Join(spec.Env, "\n")
	for _, want := range []string{
		"HOUSEKEEPER_RUN_ID=hk-20261218-ab12", "HOUSEKEEPER_DEFECT_ID=t_abc123",
		"HOUSEKEEPER_MAX_TIME_S=900", "HOUSEKEEPER_MAX_COST_USD=2",
		"HTTPS_PROXY=http://aitown-housekeeper-egress-proxy:3128", "NO_PROXY=aitown-housekeeper-api,",
	} {
		if !strings.Contains(env, want) {
			t.Errorf("env missing %q:\n%s", want, env)
		}
	}

	body := housekeeperPayload(spec, []string{"aitown-housekeeper-api:172.30.0.2"})
	hc := body["HostConfig"].(map[string]any)
	if hc["Runtime"] != "runsc" || hc["ReadonlyRootfs"] != true || hc["Privileged"] != false || hc["AutoRemove"] != false {
		t.Fatalf("host config is not hardened: %v", hc)
	}
	if caps := hc["CapDrop"].([]string); len(caps) != 1 || caps[0] != "ALL" {
		t.Fatalf("CapDrop = %v", caps)
	}
	if opts := hc["SecurityOpt"].([]string); len(opts) != 1 || opts[0] != "no-new-privileges:true" {
		t.Fatalf("SecurityOpt = %v", opts)
	}
	if hc["Memory"] != hc["MemorySwap"] {
		t.Fatalf("swap must equal memory (no swap): %v", hc)
	}
	for _, forbidden := range []string{"Mounts", "Binds", "Devices", "CapAdd", "PidMode", "IpcMode", "UsernsMode"} {
		if _, ok := hc[forbidden]; ok {
			t.Errorf("host config must not set %s", forbidden)
		}
	}
	if _, ok := body["Cmd"]; ok {
		t.Error("housekeeper payload must not override the image entrypoint")
	}
	if body["User"] != "1000:1000" {
		t.Errorf("User = %v", body["User"])
	}
	labels := body["Labels"].(map[string]string)
	if labels[ManagedByLabel] != HousekeeperManagedByValue || labels[ManagedByLabel] == ManagedByValue {
		t.Errorf("housekeeper containers must not carry the product managed-by label: %v", labels)
	}
}

func TestHousekeeperRefusesAgentSuppliedSpecFields(t *testing.T) {
	rt := newFakeHousekeeperRuntime()
	ts := newHousekeeperTestServer(t, rt, nil)
	base := func() map[string]any {
		return map[string]any{"run_id": "hk-run-0001", "defect_id": "t_1", "env": validHousekeeperEnv()}
	}
	for field, value := range map[string]any{
		"image":       "evil/image:latest",
		"memory_mb":   65536,
		"cpus":        16,
		"pids_limit":  100000,
		"ttl_seconds": 999999,
		"network":     "host",
		"mounts":      []any{map[string]any{"source": "/", "target": "/host"}},
		"binds":       []string{"/var/run/docker.sock:/var/run/docker.sock"},
		"workdir":     "/",
		"command":     []string{"sh"},
		"privileged":  true,
		"runtime":     "runc",
		"cap_add":     []string{"SYS_ADMIN"},
		"user":        "0:0",
	} {
		body := base()
		body[field] = value
		code, raw := doReq(t, http.MethodPost, ts.URL+"/v1/housekeeper/runs", body)
		if code != http.StatusBadRequest {
			t.Errorf("field %q: status %d (%s), want 400", field, code, raw)
		}
	}
	if n := rt.createdCount(); n != 0 {
		t.Fatalf("a refused request created %d container(s)", n)
	}
}

func TestHousekeeperEnvAllowlist(t *testing.T) {
	p := testHousekeeperPolicy()
	run := func(mutate func(map[string]string)) error {
		env := validHousekeeperEnv()
		mutate(env)
		_, err := p.ValidateRun(HousekeeperRunRequest{RunID: "hk-run-0001", DefectID: "t_1", Env: env}, time.Now())
		return err
	}
	if err := run(func(env map[string]string) {
		env["HOUSEKEEPER_FORGE_TOKEN"] = "forge-token"
		env["HOUSEKEEPER_FORGE_REPO"] = "owner/repo"
	}); err != nil {
		t.Fatalf("allowlisted env refused: %v", err)
	}
	for _, name := range []string{
		"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "GOOGLE_API_KEY", "HOUSEKEEPER_MINIMAX_API_KEY", "HOUSEKEEPER_ZAI_API_KEY", "MINIMAX_API_KEY", "ZAI_API_KEY", "KILOCODE_API_KEY",
		"TELEGRAM_BOT_TOKEN", "HOUSEKEEPER_TELEGRAM_BOT_TOKEN", "HOUSEKEEPER_POLLER_TOKEN", "HOUSEKEEPER_WRITER_TOKEN",
		"AITOWN_WOODPECKER_TOKEN", "DOCKER_HOST", "LD_PRELOAD", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "HOME",
		"HOUSEKEEPER_RUN_ID", "HOUSEKEEPER_DEFECT_ID", "HOUSEKEEPER_MAX_COST_USD", "HOUSEKEEPER_MAX_TIME_S",
		"HOUSEKEEPER_UNKNOWN", "housekeeper_agent_token", "bad name",
	} {
		if err := run(func(env map[string]string) { env[name] = "x" }); err == nil {
			t.Errorf("env %q was accepted", name)
		}
	}
	for name, mutate := range map[string]func(map[string]string){
		"missing agent token": func(env map[string]string) { delete(env, "HOUSEKEEPER_AGENT_TOKEN") },
		"missing api url":     func(env map[string]string) { delete(env, "HOUSEKEEPER_API_URL") },
		"missing minimax url": func(env map[string]string) { delete(env, "HOUSEKEEPER_MINIMAX_BASE_URL") },
		"missing zai url":     func(env map[string]string) { delete(env, "HOUSEKEEPER_ZAI_BASE_URL") },
		"api url outside the housekeeper network": func(env map[string]string) {
			env["HOUSEKEEPER_API_URL"] = "http://metadata.example:8080"
		},
		"api url with credentials": func(env map[string]string) {
			env["HOUSEKEEPER_API_URL"] = "http://user:pw@aitown-housekeeper-api:8080"
		},
		"minimax url raw IP":        func(env map[string]string) { env["HOUSEKEEPER_MINIMAX_BASE_URL"] = "http://10.0.0.5/minimax" },
		"zai url raw IP":            func(env map[string]string) { env["HOUSEKEEPER_ZAI_BASE_URL"] = "http://10.0.0.5/zai" },
		"minimax url provider host": func(env map[string]string) { env["HOUSEKEEPER_MINIMAX_BASE_URL"] = "https://api.minimax.io/anthropic" },
		"zai url provider host":     func(env map[string]string) { env["HOUSEKEEPER_ZAI_BASE_URL"] = "https://api.z.ai/api/anthropic" },
		"zai url wrong scheme":      func(env map[string]string) { env["HOUSEKEEPER_ZAI_BASE_URL"] = "file://aitown-housekeeper-gateway/x" },
		"newline in value":          func(env map[string]string) { env["HOUSEKEEPER_MODEL"] = "a\nLD_PRELOAD=/x" },
		"oversize value":            func(env map[string]string) { env["HOUSEKEEPER_MODEL"] = strings.Repeat("a", 4096) },
	} {
		if err := run(mutate); err == nil {
			t.Errorf("%s: request was accepted", name)
		}
	}
}

func TestHousekeeperRunIdentityValidation(t *testing.T) {
	p := testHousekeeperPolicy()
	for _, runID := range []string{"", "Hk-Run-0001", "../x", "hk run", "a", strings.Repeat("a", 80)} {
		if _, err := p.ValidateRun(HousekeeperRunRequest{RunID: runID, DefectID: "t_1", Env: validHousekeeperEnv()}, time.Now()); err == nil {
			t.Errorf("run_id %q accepted", runID)
		}
	}
	for _, defect := range []string{"", "a b", "../x", "x\ny", strings.Repeat("a", 200)} {
		if _, err := p.ValidateRun(HousekeeperRunRequest{RunID: "hk-run-0001", DefectID: defect, Env: validHousekeeperEnv()}, time.Now()); err == nil {
			t.Errorf("defect_id %q accepted", defect)
		}
	}
}

func TestHousekeeperDisabledAndInsecureRuntimeAreRefused(t *testing.T) {
	req := HousekeeperRunRequest{RunID: "hk-run-0001", DefectID: "t_1", Env: validHousekeeperEnv()}
	if _, err := DefaultHousekeeperPolicy().ValidateRun(req, time.Now()); err == nil {
		t.Error("a policy without an image must refuse runs")
	}
	p := testHousekeeperPolicy()
	p.Runtime = "runc"
	if _, err := p.ValidateRun(req, time.Now()); err == nil {
		t.Error("runc must be refused")
	}
}

func TestHousekeeperWorkerPriorityAndConcurrency(t *testing.T) {
	create := func(ts *httptest.Server, runID string) int {
		code, _ := doReq(t, http.MethodPost, ts.URL+"/v1/housekeeper/runs",
			map[string]any{"run_id": runID, "defect_id": "t_1", "env": validHousekeeperEnv()})
		return code
	}

	t.Run("product sandbox active refuses", func(t *testing.T) {
		rt := newFakeHousekeeperRuntime()
		rt.product = []SandboxInfo{{ID: "p1", State: "running"}}
		ts := newHousekeeperTestServer(t, rt, nil)
		if code := create(ts, "hk-run-0001"); code != http.StatusLocked {
			t.Fatalf("status = %d, want 423", code)
		}
		if rt.createdCount() != 0 {
			t.Fatal("container created while a product sandbox is active")
		}
	})
	t.Run("exited product sandbox does not block", func(t *testing.T) {
		rt := newFakeHousekeeperRuntime()
		rt.product = []SandboxInfo{{ID: "p1", State: "exited"}}
		ts := newHousekeeperTestServer(t, rt, nil)
		if code := create(ts, "hk-run-0001"); code != http.StatusCreated {
			t.Fatalf("status = %d, want 201", code)
		}
	})
	t.Run("concurrency ceiling", func(t *testing.T) {
		rt := newFakeHousekeeperRuntime()
		ts := newHousekeeperTestServer(t, rt, nil)
		if code := create(ts, "hk-run-0001"); code != http.StatusCreated {
			t.Fatalf("first status = %d", code)
		}
		if code := create(ts, "hk-run-0002"); code != http.StatusTooManyRequests {
			t.Fatalf("second status = %d, want 429", code)
		}
		if rt.createdCount() != 1 {
			t.Fatalf("created %d containers, want 1", rt.createdCount())
		}
	})
	t.Run("finished runs do not hold a slot but keep their id", func(t *testing.T) {
		rt := newFakeHousekeeperRuntime()
		rt.runs["hk-run-0001"] = HousekeeperRun{ID: "id1", RunID: "hk-run-0001", State: "exited", Managed: true, Runtime: "runsc"}
		ts := newHousekeeperTestServer(t, rt, nil)
		if code := create(ts, "hk-run-0002"); code != http.StatusCreated {
			t.Fatalf("status = %d, want 201", code)
		}
		if code := create(ts, "hk-run-0001"); code != http.StatusConflict {
			t.Fatalf("duplicate run id status = %d, want 409", code)
		}
	})
	t.Run("unreadable accounting refuses", func(t *testing.T) {
		rt := newFakeHousekeeperRuntime()
		rt.listErr = errors.New("docker unavailable")
		ts := newHousekeeperTestServer(t, rt, nil)
		if code := create(ts, "hk-run-0001"); code != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", code)
		}
		if rt.createdCount() != 0 {
			t.Fatal("container created without accounting")
		}
	})
}

func TestHousekeeperStatusReportsFixedLimits(t *testing.T) {
	rt := newFakeHousekeeperRuntime()
	rt.product = []SandboxInfo{{State: "running"}, {State: "exited"}}
	ts := newHousekeeperTestServer(t, rt, nil)
	code, raw := doReq(t, http.MethodGet, ts.URL+"/v1/housekeeper/status", nil)
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	var st HousekeeperStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	if st.ProductActive != 1 || st.Active != 0 || st.MaxConcurrent != 1 || st.MemoryBytes != 2048*1024*1024 ||
		st.MaxTimeSeconds != 900 || st.MaxCostUSD != 2 || !st.WorkerPriorityHeld {
		t.Fatalf("status = %+v", st)
	}
}

func TestHousekeeperRunStatusWaitAndDelete(t *testing.T) {
	rt := newFakeHousekeeperRuntime()
	rt.runs["hk-run-0001"] = HousekeeperRun{ID: "id1", RunID: "hk-run-0001", State: "running", Managed: true, Runtime: "runsc"}
	rt.runs["hk-run-0002"] = HousekeeperRun{ID: "id2", RunID: "hk-run-0002", State: "exited", ExitCode: 3, Managed: true, Runtime: "runsc"}
	ts := newHousekeeperTestServer(t, rt, nil)

	code, raw := doReq(t, http.MethodGet, ts.URL+"/v1/housekeeper/runs/hk-run-0002?wait=5", nil)
	var run HousekeeperRun
	if err := json.Unmarshal(raw, &run); code != http.StatusOK || err != nil || run.State != "exited" || run.ExitCode != 3 {
		t.Fatalf("finished run: %d %s", code, raw)
	}
	// A running run with a 0s wait returns immediately with its live state.
	code, raw = doReq(t, http.MethodGet, ts.URL+"/v1/housekeeper/runs/hk-run-0001?wait=0", nil)
	if err := json.Unmarshal(raw, &run); code != http.StatusOK || err != nil || run.State != "running" {
		t.Fatalf("running run: %d %s", code, raw)
	}
	if code, _ = doReq(t, http.MethodGet, ts.URL+"/v1/housekeeper/runs/hk-run-0001?wait=9999", nil); code != http.StatusBadRequest {
		t.Fatalf("oversized wait status = %d, want 400", code)
	}
	if code, _ = doReq(t, http.MethodGet, ts.URL+"/v1/housekeeper/runs/hk-missing-0001", nil); code != http.StatusNotFound {
		t.Fatalf("missing run status = %d", code)
	}
	if code, _ = doReq(t, http.MethodDelete, ts.URL+"/v1/housekeeper/runs/hk-run-0002", nil); code != http.StatusOK {
		t.Fatalf("delete status = %d", code)
	}
	if len(rt.removed) != 1 || rt.removed[0] != "id2" {
		t.Fatalf("removed = %v", rt.removed)
	}
}

func TestHousekeeperProfileDoesNotExposeProductEndpoints(t *testing.T) {
	ts := newHousekeeperTestServer(t, newFakeHousekeeperRuntime(), nil)
	for _, path := range []string{"/v1/sandboxes", "/v1/sandboxes/x/exec"} {
		if code, _ := doReq(t, http.MethodPost, ts.URL+path, map[string]any{"task_id": "x"}); code != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404 on the housekeeper socket", path, code)
		}
	}
}

// Housekeeper containers carry a different managed-by label: the product API (Hermes) can neither exec into nor
// delete them.
func TestProductAPICannotReachHousekeeperContainers(t *testing.T) {
	rt := newFakeRuntime()
	rt.addContainer("hk1", "aitown-hk-hk-run-0001", "runsc", map[string]string{
		ManagedByLabel: HousekeeperManagedByValue, HousekeeperRunIDLabel: "hk-run-0001", TaskIDLabel: "task",
	})
	ts := newTestServer(t, rt, nil)
	if code, _ := doReq(t, http.MethodPost, ts.URL+"/v1/sandboxes/hk1/exec", ExecRequest{Command: []string{"id"}}); code != http.StatusNotFound {
		t.Fatalf("exec status = %d, want 404", code)
	}
	if code, _ := doReq(t, http.MethodDelete, ts.URL+"/v1/sandboxes/hk1", nil); code != http.StatusNotFound {
		t.Fatalf("delete status = %d, want 404", code)
	}
}

func TestHousekeeperReapsByTTLAndRetention(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	rt := newFakeHousekeeperRuntime()
	rt.runs["hk-live-0001"] = HousekeeperRun{ID: "live", RunID: "hk-live-0001", State: "running", Managed: true, Deadline: now.Add(time.Minute)}
	rt.runs["hk-late-0001"] = HousekeeperRun{ID: "late", RunID: "hk-late-0001", State: "running", Managed: true, Deadline: now.Add(-time.Second)}
	rt.runs["hk-fresh-0001"] = HousekeeperRun{ID: "fresh", RunID: "hk-fresh-0001", State: "exited", Managed: true,
		Deadline: now.Add(time.Hour), FinishedAt: now.Add(-10 * time.Second)}
	rt.runs["hk-old-0001"] = HousekeeperRun{ID: "old", RunID: "hk-old-0001", State: "exited", Managed: true,
		Deadline: now.Add(time.Hour), FinishedAt: now.Add(-10 * time.Minute)}
	rt.runs["hk-notime-0001"] = HousekeeperRun{ID: "notime", RunID: "hk-notime-0001", State: "dead", Managed: true, Deadline: now.Add(time.Hour)}
	rt.runs["other"] = HousekeeperRun{ID: "other", RunID: "other", State: "running", Managed: false, Deadline: now.Add(-time.Hour)}

	got := NewHousekeeperServer(testHousekeeperPolicy(), rt).ReapExpired(context.Background(), now)
	if got != 2 {
		t.Fatalf("reaped %d, want 2 (removed=%v)", got, rt.removed)
	}
	removed := strings.Join(rt.removed, ",")
	for _, id := range []string{"late", "old"} {
		if !strings.Contains(removed, id) {
			t.Errorf("%s not reaped: %v", id, rt.removed)
		}
	}
	for _, id := range []string{"live", "fresh", "notime", "other"} {
		if strings.Contains(removed, id) {
			t.Errorf("%s was reaped: %v", id, rt.removed)
		}
	}
}

func TestDockerCreateOneShotPinsHostsAndRefusesUnresolvedOnes(t *testing.T) {
	var created map[string]any
	creates := 0
	pinned := map[string]string{"aitown-housekeeper-egress-proxy": "172.30.1.2", "aitown-housekeeper-api": "172.30.1.3", "aitown-housekeeper-gateway": "172.30.1.4"}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.45/containers/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1.45/containers/"), "/json")
		if ip, ok := pinned[name]; ok && strings.HasSuffix(r.URL.Path, "/json") {
			_, _ = w.Write([]byte(`{"NetworkSettings":{"Networks":{"aitown-housekeeper-net":{"IPAddress":"` + ip + `"}}}}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/start") {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.Error(w, `{"message":"No such container"}`, http.StatusNotFound)
	})
	mux.HandleFunc("/v1.45/containers/create", func(w http.ResponseWriter, r *http.Request) {
		creates++
		if r.URL.Query().Get("name") == "aitown-hk-hk-run-dupe" {
			http.Error(w, `{"message":"Conflict"}`, http.StatusConflict)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&created)
		_, _ = w.Write([]byte(`{"Id":"hk1"}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	p := testHousekeeperPolicy()
	spec := func(runID string) HousekeeperSpec {
		s, err := p.ValidateRun(HousekeeperRunRequest{RunID: runID, DefectID: "t_1", Env: validHousekeeperEnv()}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	c := NewDockerClient(ts.URL)

	run, err := c.CreateOneShot(context.Background(), spec("hk-run-0001"))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if run.ID != "hk1" || !run.Managed || run.State != "running" {
		t.Fatalf("run = %+v", run)
	}
	hosts, _ := created["HostConfig"].(map[string]any)["ExtraHosts"].([]any)
	if len(hosts) != 3 || hosts[0] != "aitown-housekeeper-egress-proxy:172.30.1.2" {
		t.Fatalf("ExtraHosts = %v", hosts)
	}

	if _, err := c.CreateOneShot(context.Background(), spec("hk-run-dupe")); !errors.Is(err, ErrRunExists) {
		t.Fatalf("duplicate: %v, want ErrRunExists", err)
	}

	delete(pinned, "aitown-housekeeper-gateway")
	before := creates
	if _, err := c.CreateOneShot(context.Background(), spec("hk-run-0002")); err == nil {
		t.Fatal("a run whose gateway cannot be pinned must be refused")
	}
	if creates != before {
		t.Fatal("a container was created although a host could not be pinned")
	}
}

func TestDockerInspectRunParsesState(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.45/containers/aitown-hk-hk-run-0001/json", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"Id":"full","Name":"/aitown-hk-hk-run-0001","Config":{"Image":"img","Labels":{` +
			`"aitown.io/managed-by":"sandbox-broker-housekeeper","aitown.io/housekeeper-run-id":"hk-run-0001",` +
			`"aitown.io/housekeeper-defect-id":"t_1","aitown.io/housekeeper-deadline":"1800000000"}},` +
			`"HostConfig":{"Runtime":"runsc"},"State":{"Status":"exited","ExitCode":4,"OOMKilled":true,` +
			`"StartedAt":"2026-12-18T10:00:00.5Z","FinishedAt":"2026-12-18T10:05:00Z"}}`))
	})
	mux.HandleFunc("/v1.45/containers/aitown-hk-hk-gone-0001/json", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"No such container"}`, http.StatusNotFound)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := NewDockerClient(ts.URL)
	run, err := c.InspectRun(context.Background(), "hk-run-0001")
	if err != nil {
		t.Fatal(err)
	}
	if !run.Managed || run.RunID != "hk-run-0001" || run.DefectID != "t_1" || run.State != "exited" || run.ExitCode != 4 ||
		!run.OOMKilled || run.Runtime != "runsc" || run.Deadline.Unix() != 1_800_000_000 ||
		run.FinishedAt.Sub(run.StartedAt) != 4*time.Minute+59*time.Second+500*time.Millisecond {
		t.Fatalf("run = %+v", run)
	}
	if _, err := c.InspectRun(context.Background(), "hk-gone-0001"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}
