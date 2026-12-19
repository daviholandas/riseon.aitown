package housekeeper

import (
	"context"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/sandboxbroker"
)

var testNow = time.Unix(1_800_000_000, 0)

type fakeAPI struct {
	list     DefectList
	err      error
	deferred []deferCall
	deferErr error
}

type deferCall struct {
	defectID, reason string
	next             int64
}

func (f *fakeAPI) Defects(context.Context) (DefectList, error) { return f.list, f.err }
func (f *fakeAPI) Defer(_ context.Context, id, reason string, next int64, _ string) error {
	f.deferred = append(f.deferred, deferCall{id, reason, next})
	return f.deferErr
}

type fakeBroker struct {
	mu        sync.Mutex
	status    sandboxbroker.HousekeeperStatus
	statusErr error
	runs      []sandboxbroker.HousekeeperRun
	runsErr   error
	startErr  error
	starts    []sandboxbroker.HousekeeperRunRequest
	removed   []string
	removeErr error
}

func (f *fakeBroker) Status(context.Context) (sandboxbroker.HousekeeperStatus, error) {
	return f.status, f.statusErr
}
func (f *fakeBroker) Runs(context.Context) ([]sandboxbroker.HousekeeperRun, error) {
	return append([]sandboxbroker.HousekeeperRun(nil), f.runs...), f.runsErr
}
func (f *fakeBroker) Start(_ context.Context, req sandboxbroker.HousekeeperRunRequest) (sandboxbroker.HousekeeperRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.startErr != nil {
		return sandboxbroker.HousekeeperRun{}, f.startErr
	}
	f.starts = append(f.starts, req)
	run := sandboxbroker.HousekeeperRun{RunID: req.RunID, DefectID: req.DefectID, State: "running"}
	f.runs = append(f.runs, run)
	f.status.Active++
	return run, nil
}
func (f *fakeBroker) Remove(_ context.Context, runID string) error {
	if f.removeErr != nil {
		return f.removeErr
	}
	f.removed = append(f.removed, runID)
	kept := f.runs[:0]
	for _, r := range f.runs {
		if r.RunID != runID {
			kept = append(kept, r)
		}
	}
	f.runs = kept
	return nil
}

type fakeHost struct {
	memMB   int64
	memErr  error
	load    float64
	loadErr error
	cpus    int
	diskMB  int64
	diskErr error
}

func (h fakeHost) AvailableMemoryMB() (int64, error) { return h.memMB, h.memErr }
func (h fakeHost) Load1() (float64, error)           { return h.load, h.loadErr }
func (h fakeHost) CPUs() int                         { return h.cpus }
func (h fakeHost) FreeDiskMB(string) (int64, error)  { return h.diskMB, h.diskErr }

func healthyHost() fakeHost { return fakeHost{memMB: 6000, load: 0.2, cpus: 2, diskMB: 50_000} }

func healthyStatus() sandboxbroker.HousekeeperStatus {
	return sandboxbroker.HousekeeperStatus{OK: true, MaxConcurrent: 1, MemoryBytes: 2048 * 1024 * 1024,
		TTLSeconds: 1200, MaxTimeSeconds: 900, MaxCostUSD: 2, WorkerPriorityHeld: true}
}

func testConfig() Config {
	cfg := DefaultConfig()
	cfg.AgentToken = "agent-token-value"
	cfg.ForgeToken = "forge-token-value"
	cfg.Run.Model = "minimax-code/MiniMax-M4"
	cfg.Run.FallbackModel = "zai/glm-5.4"
	cfg.Run.ForgeRepo = "owner/repo"
	return cfg
}

func openDefect(id, fp string) Defect {
	return Defect{ID: id, Fingerprint: fp, Status: "ready", Attempts: 0, AttemptCap: 3}
}

func apiWith(defects ...Defect) *fakeAPI {
	return &fakeAPI{list: DefectList{SnapshotTakenAt: testNow.Unix() - 30, Defects: defects}}
}

func newTestScheduler(api *fakeAPI, br *fakeBroker, host fakeHost) *Scheduler {
	n := 0
	return &Scheduler{
		Cfg: testConfig(), API: api, Broker: br, Host: host, State: NewState(),
		Now:      func() time.Time { return testNow },
		NewRunID: func() string { n++; return "hk-test-run-" + string(rune('a'+n)) },
	}
}

func TestAdmissionDefersAndCreatesNoContainer(t *testing.T) {
	cases := []struct {
		name       string
		setup      func(*fakeAPI, *fakeBroker, *fakeHost, *Scheduler)
		reason     string
		reportedTo bool // the deferral is recorded on the candidate defect in the API
	}{
		{"paused", func(a *fakeAPI, _ *fakeBroker, _ *fakeHost, _ *Scheduler) { a.list.Paused = true }, ReasonPaused, false},
		{"api down", func(a *fakeAPI, _ *fakeBroker, _ *fakeHost, _ *Scheduler) { a.err = errors.New("boom") }, ReasonAPIUnavailable, false},
		{"snapshot stale", func(a *fakeAPI, _ *fakeBroker, _ *fakeHost, _ *Scheduler) {
			a.list.SnapshotTakenAt = testNow.Unix() - 99999
		}, ReasonSnapshotStale, false},
		{"snapshot never published", func(a *fakeAPI, _ *fakeBroker, _ *fakeHost, _ *Scheduler) { a.list.SnapshotTakenAt = 0 }, ReasonSnapshotStale, false},
		{"broker status down", func(_ *fakeAPI, b *fakeBroker, _ *fakeHost, _ *Scheduler) { b.statusErr = errors.New("down") }, ReasonBrokerUnavailable, false},
		{"broker runs down", func(_ *fakeAPI, b *fakeBroker, _ *fakeHost, _ *Scheduler) { b.runsErr = errors.New("down") }, ReasonBrokerUnavailable, false},
		{"product sandbox active", func(_ *fakeAPI, b *fakeBroker, _ *fakeHost, _ *Scheduler) { b.status.ProductActive = 1 }, ReasonProductActive, true},
		{"concurrency reached (broker)", func(_ *fakeAPI, b *fakeBroker, _ *fakeHost, _ *Scheduler) { b.status.Active = 1 }, ReasonConcurrency, true},
		{"concurrency reached (scheduler cap below broker)", func(_ *fakeAPI, b *fakeBroker, _ *fakeHost, s *Scheduler) {
			b.status.MaxConcurrent = 4
			b.status.Active = 1
		}, ReasonConcurrency, true},
		{"daily cap", func(_ *fakeAPI, _ *fakeBroker, _ *fakeHost, s *Scheduler) {
			s.State.Day, s.State.DayStarts = testNow.UTC().Format("2006-01-02"), s.Cfg.MaxStartsPerDay
		}, ReasonDailyCap, true},
		{"memory headroom (run limit + reserve)", func(_ *fakeAPI, _ *fakeBroker, h *fakeHost, _ *Scheduler) { h.memMB = 2048 + 1024 - 1 }, ReasonHeadroomMemory, true},
		{"cpu load headroom", func(_ *fakeAPI, _ *fakeBroker, h *fakeHost, _ *Scheduler) { h.load = 1.5 }, ReasonHeadroomLoad, true},
		{"disk headroom", func(_ *fakeAPI, _ *fakeBroker, h *fakeHost, _ *Scheduler) { h.diskMB = 100 }, ReasonHeadroomDisk, true},
		{"memory unreadable", func(_ *fakeAPI, _ *fakeBroker, h *fakeHost, _ *Scheduler) { h.memErr = errors.New("no /proc") }, ReasonHeadroomUnknown, true},
		{"load unreadable", func(_ *fakeAPI, _ *fakeBroker, h *fakeHost, _ *Scheduler) { h.loadErr = errors.New("no /proc") }, ReasonHeadroomUnknown, true},
		{"disk unreadable", func(_ *fakeAPI, _ *fakeBroker, h *fakeHost, _ *Scheduler) { h.diskErr = errors.New("statfs") }, ReasonHeadroomUnknown, true},
		{"broker refuses: product active", func(_ *fakeAPI, b *fakeBroker, _ *fakeHost, _ *Scheduler) { b.startErr = &BrokerError{Code: 423} }, ReasonProductActive, true},
		{"broker refuses: concurrency", func(_ *fakeAPI, b *fakeBroker, _ *fakeHost, _ *Scheduler) { b.startErr = &BrokerError{Code: 429} }, ReasonConcurrency, true},
		{"broker refuses: policy", func(_ *fakeAPI, b *fakeBroker, _ *fakeHost, _ *Scheduler) { b.startErr = &BrokerError{Code: 400} }, ReasonBrokerRefused, true},
		{"broker start fails", func(_ *fakeAPI, b *fakeBroker, _ *fakeHost, _ *Scheduler) { b.startErr = errors.New("docker down") }, ReasonStartFailed, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api, br, host := apiWith(openDefect("t_1", "fp1")), &fakeBroker{status: healthyStatus()}, healthyHost()
			s := newTestScheduler(api, br, host)
			tc.setup(api, br, &host, s)
			s.Host = host
			d := s.Tick(context.Background())
			if d.Outcome != OutcomeDeferred || d.Reason != tc.reason {
				t.Fatalf("decision = %+v, want deferred %q", d, tc.reason)
			}
			if len(br.starts) != 0 || len(br.runs) != 0 {
				t.Fatalf("a refused admission created a container: %+v", br.starts)
			}
			if s.State.DayStarts != 0 && tc.reason != ReasonDailyCap || s.State.Started != 0 {
				t.Fatalf("a refused admission consumed a start: %+v", s.State)
			}
			if tc.reportedTo {
				if len(api.deferred) != 1 || api.deferred[0].defectID != "t_1" || api.deferred[0].reason != tc.reason {
					t.Fatalf("deferral not recorded on the candidate: %+v", api.deferred)
				}
				if want := testNow.Unix() + int64(s.Cfg.DeferBackoffSeconds); api.deferred[0].next != want {
					t.Fatalf("next_check_after = %d, want %d", api.deferred[0].next, want)
				}
			} else if len(api.deferred) != 0 {
				t.Fatalf("unexpected deferral report: %+v", api.deferred)
			}
			if s.State.Deferred[tc.reason] != 1 {
				t.Fatalf("deferral not counted: %v", s.State.Deferred)
			}
		})
	}
}

func TestAdmissionStartsExactlyOneRunWithTheFixedRequest(t *testing.T) {
	api := apiWith(openDefect("t_new", "fp-new"), openDefect("t_old", "fp-old"))
	br := &fakeBroker{status: healthyStatus()}
	s := newTestScheduler(api, br, healthyHost())

	d := s.Tick(context.Background())
	if d.Outcome != OutcomeStarted || d.DefectID != "t_old" {
		t.Fatalf("decision = %+v, want the oldest eligible defect started", d)
	}
	if len(br.starts) != 1 {
		t.Fatalf("starts = %d", len(br.starts))
	}
	req := br.starts[0]
	if req.RunID == "" || req.DefectID != "t_old" {
		t.Fatalf("request = %+v", req)
	}
	var names []string
	for k := range req.Env {
		names = append(names, k)
	}
	sort.Strings(names)
	want := "HOUSEKEEPER_AGENT_TOKEN,HOUSEKEEPER_API_URL,HOUSEKEEPER_FALLBACK_MODEL,HOUSEKEEPER_FORGE_REPO,HOUSEKEEPER_FORGE_TOKEN,HOUSEKEEPER_MINIMAX_BASE_URL,HOUSEKEEPER_MODEL,HOUSEKEEPER_ZAI_BASE_URL"
	if strings.Join(names, ",") != want {
		t.Fatalf("env names = %v", names)
	}
	if s.State.DayStarts != 1 || s.State.FingerprintStarts["fp-old"] != 1 || s.State.Started != 1 {
		t.Fatalf("state = %+v", s.State)
	}

	// One task per run: while the run is active the next tick starts nothing else.
	d = s.Tick(context.Background())
	if d.Outcome != OutcomeDeferred || d.Reason != ReasonConcurrency || len(br.starts) != 1 {
		t.Fatalf("second tick = %+v, starts = %d", d, len(br.starts))
	}
}

func TestStartedRunSurvivesIntoNextCandidateSelection(t *testing.T) {
	api := apiWith(openDefect("t_a", "fp-a"), openDefect("t_b", "fp-b"))
	br := &fakeBroker{status: healthyStatus()}
	br.status.MaxConcurrent = 2
	s := newTestScheduler(api, br, healthyHost())
	s.Cfg.MaxConcurrent = 2
	s.Tick(context.Background())
	s.Tick(context.Background())
	if len(br.starts) != 2 || br.starts[0].DefectID == br.starts[1].DefectID {
		t.Fatalf("a defect with a live run was started twice: %+v", br.starts)
	}
}

func TestCandidateEligibility(t *testing.T) {
	future := testNow.Unix() + 600
	past := testNow.Unix() - 600
	mk := func(mut func(*Defect)) Defect {
		d := openDefect("t_x", "fp-x")
		mut(&d)
		return d
	}
	pending := &struct {
		State string `json:"state"`
	}{State: "pending_apply"}
	rejected := &struct {
		State string `json:"state"`
	}{State: "rejected"}
	cases := map[string]struct {
		d        Defect
		eligible bool
	}{
		"open":                        {mk(func(*Defect) {}), true},
		"done":                        {mk(func(d *Defect) { d.Status = "done" }), false},
		"live lease":                  {mk(func(d *Defect) { d.Lease = &Lease{RunID: "r", ExpiresAt: future} }), false},
		"expired lease":               {mk(func(d *Defect) { d.Lease = &Lease{RunID: "r", ExpiresAt: past} }), true},
		"handed off":                  {mk(func(d *Defect) { d.Handoff = true }), false},
		"attempt cap reached":         {mk(func(d *Defect) { d.Attempts = 3 }), false},
		"next check in the future":    {mk(func(d *Defect) { d.NextCheckAfter = &future }), false},
		"next check elapsed":          {mk(func(d *Defect) { d.NextCheckAfter = &past }), true},
		"pending apply":               {mk(func(d *Defect) { d.ApplyState = "pending_apply" }), false},
		"closure pending apply":       {mk(func(d *Defect) { d.ClosureRequest = pending }), false},
		"closure rejected":            {mk(func(d *Defect) { d.ClosureRequest = rejected }), true},
		"no attempt cap reported (0)": {mk(func(d *Defect) { d.AttemptCap = 0; d.Attempts = 99 }), true},
		"empty id":                    {mk(func(d *Defect) { d.ID = "" }), false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s := newTestScheduler(apiWith(tc.d), &fakeBroker{status: healthyStatus()}, healthyHost())
			d := s.Tick(context.Background())
			if got := d.Outcome == OutcomeStarted; got != tc.eligible {
				t.Fatalf("started = %v, want %v (%+v)", got, tc.eligible, d)
			}
			if !tc.eligible && d.Outcome != OutcomeIdle {
				t.Fatalf("an ineligible defect must idle, not defer: %+v", d)
			}
		})
	}
}

func TestPerFingerprintStartCapIsAcrossRuns(t *testing.T) {
	api := apiWith(openDefect("t_1", "fp-same"))
	br := &fakeBroker{status: healthyStatus()}
	s := newTestScheduler(api, br, healthyHost())
	s.Cfg.MaxStartsPerFingerprint = 2
	for range 5 {
		s.Tick(context.Background())
		br.runs, br.status.Active = nil, 0 // the run finished and was reaped
	}
	if len(br.starts) != 2 {
		t.Fatalf("starts = %d, want the per-fingerprint cap of 2", len(br.starts))
	}
}

func TestReconcileAccountsOnceAndReapsFinishedRuns(t *testing.T) {
	started := testNow.Add(-10 * time.Minute)
	br := &fakeBroker{status: healthyStatus(), runs: []sandboxbroker.HousekeeperRun{
		{RunID: "hk-run-ok-01", DefectID: "t_1", State: "exited", ExitCode: 0, StartedAt: started, FinishedAt: started.Add(5 * time.Minute)},
		{RunID: "hk-run-cost-1", DefectID: "t_2", State: "exited", ExitCode: 3, StartedAt: started, FinishedAt: started.Add(2 * time.Minute)},
		{RunID: "hk-run-oom-01", DefectID: "t_3", State: "exited", ExitCode: 137, OOMKilled: true},
		{RunID: "hk-run-live-1", DefectID: "t_4", State: "running"},
	}}
	s := newTestScheduler(apiWith(), br, healthyHost())
	s.Tick(context.Background())

	if got := strings.Join(br.removed, ","); got != "hk-run-ok-01,hk-run-cost-1,hk-run-oom-01" {
		t.Fatalf("removed = %s", got)
	}
	if s.State.Finished["exit_ok"] != 1 || s.State.Finished["max_cost"] != 1 || s.State.Finished["oom_killed"] != 1 || s.State.Reaped != 3 {
		t.Fatalf("finished = %v reaped = %d", s.State.Finished, s.State.Reaped)
	}
	if s.State.RunSecondsTotal != 7*60 || s.State.LastRunSeconds != 120 {
		t.Fatalf("seconds = %v / %v", s.State.RunSecondsTotal, s.State.LastRunSeconds)
	}

	// A removal that fails must not double count on the next tick, and is retried.
	br2 := &fakeBroker{status: healthyStatus(), removeErr: errors.New("busy"),
		runs: []sandboxbroker.HousekeeperRun{{RunID: "hk-run-ok-02", State: "exited"}}}
	s2 := newTestScheduler(apiWith(), br2, healthyHost())
	s2.Tick(context.Background())
	s2.Tick(context.Background())
	if s2.State.Finished["exit_ok"] != 1 || s2.State.Reaped != 0 {
		t.Fatalf("finished = %v reaped = %d", s2.State.Finished, s2.State.Reaped)
	}
	br2.removeErr = nil
	s2.Tick(context.Background())
	if s2.State.Reaped != 1 || len(br2.runs) != 0 {
		t.Fatalf("run was not reaped once removal worked: reaped=%d runs=%v", s2.State.Reaped, br2.runs)
	}
}

func TestDayRollResetsDailyCap(t *testing.T) {
	api := apiWith(openDefect("t_1", "fp1"))
	br := &fakeBroker{status: healthyStatus()}
	s := newTestScheduler(api, br, healthyHost())
	s.State.Day, s.State.DayStarts = "1999-01-01", s.Cfg.MaxStartsPerDay
	if d := s.Tick(context.Background()); d.Outcome != OutcomeStarted {
		t.Fatalf("a new UTC day must reset the cap: %+v", d)
	}
}

// The scheduler and the broker are two halves of one contract: the exact request the scheduler builds must pass the
// broker's policy, and a deferred tick must leave the broker with no container.
func TestSchedulerAgainstTheRealBrokerProfile(t *testing.T) {
	rt := &memRuntime{}
	policy := sandboxbroker.DefaultHousekeeperPolicy()
	policy.Image = "registry.example/aitown-housekeeper@sha256:" + strings.Repeat("b", 64)
	sock := filepath.Join(t.TempDir(), "hk.sock")
	ln, err := sandboxbroker.ListenUnix(sock, -1)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: sandboxbroker.NewHousekeeperServer(policy, rt).Handler()}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close(); _ = net.Listener(ln).Close() })

	api := apiWith(openDefect("t_1", "fp1"))
	s := newTestScheduler(api, nil, healthyHost())
	s.Broker = NewBrokerClient(sock, 5*time.Second)

	rt.product = []sandboxbroker.SandboxInfo{{ID: "p", State: "running"}}
	if d := s.Tick(context.Background()); d.Outcome != OutcomeDeferred || d.Reason != ReasonProductActive {
		t.Fatalf("with a product sandbox active: %+v", d)
	}
	if len(rt.created) != 0 {
		t.Fatal("container created while a product sandbox was active")
	}

	rt.product = nil
	s.State = NewState()
	d := s.Tick(context.Background())
	if d.Outcome != OutcomeStarted || len(rt.created) != 1 {
		t.Fatalf("decision = %+v, created = %d", d, len(rt.created))
	}
	env := strings.Join(rt.created[0].Env, "\n")
	if !strings.Contains(env, "HOUSEKEEPER_DEFECT_ID=t_1") || !strings.Contains(env, "HOUSEKEEPER_AGENT_TOKEN=agent-token-value") {
		t.Fatalf("env = %s", env)
	}
	if rt.created[0].MemoryBytes != 2048*1024*1024 || rt.created[0].Runtime != "runsc" {
		t.Fatalf("limits are not the broker policy: %+v", rt.created[0])
	}
}

type memRuntime struct {
	mu      sync.Mutex
	product []sandboxbroker.SandboxInfo
	created []sandboxbroker.HousekeeperSpec
	runs    []sandboxbroker.HousekeeperRun
}

func (m *memRuntime) CreateOneShot(_ context.Context, spec sandboxbroker.HousekeeperSpec) (sandboxbroker.HousekeeperRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.created = append(m.created, spec)
	r := sandboxbroker.HousekeeperRun{ID: "id-" + spec.RunID, RunID: spec.RunID, DefectID: spec.DefectID, Runtime: "runsc", State: "running", Managed: true}
	m.runs = append(m.runs, r)
	return r, nil
}
func (m *memRuntime) ListRuns(context.Context) ([]sandboxbroker.HousekeeperRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]sandboxbroker.HousekeeperRun(nil), m.runs...), nil
}
func (m *memRuntime) InspectRun(_ context.Context, id string) (sandboxbroker.HousekeeperRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.runs {
		if r.RunID == id {
			return r, nil
		}
	}
	return sandboxbroker.HousekeeperRun{}, sandboxbroker.ErrNotFound
}
func (m *memRuntime) Remove(context.Context, string) error { return nil }
func (m *memRuntime) List(context.Context) ([]sandboxbroker.SandboxInfo, error) {
	return m.product, nil
}
