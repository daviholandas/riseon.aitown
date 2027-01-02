package dispatch

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

func TestActionLatencyDuringSlowTick(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"type:bug", "stage:backlog"}, testOwner)
	other := f.f.i
	other.Number = 13
	other.Title = "Other issue"
	other.NodeID = "ISSUE_13"
	other.Labels = []label{{Name: "type:bug"}, {Name: "stage:refining"}}
	f.f.other = &other
	f.f.otherTimeline = append([]timelineEntry{}, f.f.timeline...)
	f.s.Tick(context.Background())

	cookie := loginFixture(t, f)

	var tickInProgress atomic.Bool
	tickStarted := make(chan struct{})
	var startOnce sync.Once
	const slowDelay = 250 * time.Millisecond

	base := f.g.client.Transport
	f.g.client.Transport = testTransport(func(req *http.Request) (*http.Response, error) {
		if tickInProgress.Load() && req.URL.Path == "/repos/"+testRepo+"/issues" && req.Method == "GET" {
			startOnce.Do(func() { close(tickStarted) })
			time.Sleep(slowDelay)
		}
		if tickInProgress.Load() && req.URL.Path == "/repos/"+testRepo+"/issues/13/timeline" && req.Method == "GET" {
			time.Sleep(slowDelay)
		}
		return base.RoundTrip(req)
	})

	tickDone := make(chan struct{})
	go func() {
		defer close(tickDone)
		tickInProgress.Store(true)
		f.s.Tick(context.Background())
		tickInProgress.Store(false)
	}()

	<-tickStarted
	time.Sleep(20 * time.Millisecond)

	start := time.Now()
	r := httpFixture(f, "POST", itemAPI+"/move", `{"from":"backlog","to":"refining"}`, cookie, true)
	elapsed := time.Since(start)
	if r.Code != 200 {
		t.Fatalf("move failed: %d %s", r.Code, r.Body)
	}
	t.Logf("move latency during slow Tick (slowDelay=%v): %v", slowDelay, elapsed)
	if elapsed > 150*time.Millisecond {
		t.Fatalf("expected move to bypass slow Tick Phase 1, took %v", elapsed)
	}

	<-tickDone

	// Verify the concurrent move was not overwritten by the slow Tick.
	if got := boardItem(t, f, 12).Stage; got != "refining" {
		t.Fatalf("board item #12 reverted to %q after slow Tick", got)
	}
}

func TestActionAndCreateSurviveSlowPhase1(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"type:bug", "stage:backlog"}, testOwner)
	other := f.f.i
	other.Number = 13
	other.Title = "Slow timeline issue"
	other.NodeID = "ISSUE_13"
	other.Labels = []label{{Name: "type:bug"}, {Name: "stage:refining"}}
	f.f.other = &other
	f.f.otherTimeline = append([]timelineEntry{}, f.f.timeline...)
	f.s.Tick(context.Background())

	cookie := loginFixture(t, f)
	paused := make(chan struct{})
	release := make(chan struct{})
	var pauseOnce sync.Once

	base := f.g.client.Transport
	f.g.client.Transport = testTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/repos/"+testRepo+"/issues/13/timeline" && req.Method == "GET" {
			pauseOnce.Do(func() { close(paused) })
			<-release
		}
		return base.RoundTrip(req)
	})

	tickDone := make(chan struct{})
	go func() {
		defer close(tickDone)
		f.s.Tick(context.Background())
	}()

	<-paused

	// Both move (#12) and create (#99) run while Tick is paused in Phase 1.
	mr := httpFixture(f, "POST", itemAPI+"/move", `{"from":"backlog","to":"refining"}`, cookie, true)
	if mr.Code != 200 {
		t.Fatalf("move failed: %d %s", mr.Code, mr.Body)
	}
	cr := httpFixture(f, "POST", "/api/v1/items", `{"repo":"octo-org/example","title":"Created mid-tick","body":"Body","type":"bug","priority":"low"}`, cookie, true)
	if cr.Code != 201 {
		t.Fatalf("create failed: %d %s", cr.Code, cr.Body)
	}

	close(release)
	<-tickDone

	if got := boardItem(t, f, 12).Stage; got != "refining" {
		t.Fatalf("item #12 overwritten to %q by Tick", got)
	}
	if got := boardItem(t, f, 99).Title; got != "Created mid-tick" {
		t.Fatalf("created item #99 lost or overwritten: %q", got)
	}
}

func TestStopReleasesLockAndRejectsDuplicateStop(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.worker.hold = true
	f.until(t, func() bool {
		rec := f.record12()
		return rec != nil && rec.Active != nil && rec.Active.Phase == "running"
	})
	cookie := loginFixture(t, f)

	baseTransport := f.s.runner.client.Transport
	deleteEntered := make(chan struct{})
	releaseDelete := make(chan struct{})
	var once sync.Once
	f.s.runner.client.Transport = testTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method == "DELETE" {
			once.Do(func() { close(deleteEntered) })
			<-releaseDelete
		}
		return baseTransport.RoundTrip(req)
	})

	stop1Done := make(chan int, 1)
	go func() {
		r := httpFixture(f, "POST", itemAPI+"/stop", `{}`, cookie, true)
		stop1Done <- r.Code
	}()

	<-deleteEntered

	// While runner DELETE is blocked, a duplicate stop must immediately return 409 without blocking.
	start := time.Now()
	dup := httpFixture(f, "POST", itemAPI+"/stop", `{}`, cookie, true)
	if dup.Code != 409 {
		t.Fatalf("duplicate stop: got %d %s, want 409", dup.Code, dup.Body)
	}
	if elapsed := time.Since(start); elapsed > 150*time.Millisecond {
		t.Fatalf("duplicate stop blocked behind runner DELETE: %v", elapsed)
	}

	close(releaseDelete)
	if code := <-stop1Done; code != 202 {
		t.Fatalf("first stop: got %d, want 202", code)
	}
}

func TestMutatingEndpointsReturnUpdatedItem(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"type:bug", "stage:backlog"}, testOwner)
	f.s.Tick(context.Background())
	cookie := loginFixture(t, f)

	// create -> 201 + board.Item
	cr := httpFixture(f, "POST", "/api/v1/items", `{"repo":"octo-org/example","title":"New item","body":"Details","type":"bug","priority":"high"}`, cookie, true)
	if cr.Code != 201 {
		t.Fatalf("create: %d %s", cr.Code, cr.Body)
	}
	var created board.Item
	if err := json.Unmarshal(cr.Body.Bytes(), &created); err != nil || created.Number != 99 || created.Stage != "backlog" {
		t.Fatalf("invalid create item body: %v %s", err, cr.Body)
	}

	// move -> 200 + board.Item
	mr := httpFixture(f, "POST", itemAPI+"/move", `{"from":"backlog","to":"refining"}`, cookie, true)
	if mr.Code != 200 {
		t.Fatalf("move: %d %s", mr.Code, mr.Body)
	}
	var moved board.Item
	if err := json.Unmarshal(mr.Body.Bytes(), &moved); err != nil || moved.Number != 12 || moved.Stage != "refining" {
		t.Fatalf("invalid move item body: %v %s", err, mr.Body)
	}

	// retry on blocked item -> 202 + board.Item with blocked=false
	ready(f, "bug", testOwner)
	f.worker.exit = 2
	f.until(t, f.blocked)
	rr := httpFixture(f, "POST", itemAPI+"/retry", `{}`, cookie, true)
	if rr.Code != 202 {
		t.Fatalf("retry: %d %s", rr.Code, rr.Body)
	}
	var retried board.Item
	if err := json.Unmarshal(rr.Body.Bytes(), &retried); err != nil || retried.Number != 12 || retried.Blocked {
		t.Fatalf("invalid retry item body: %v %s", err, rr.Body)
	}
}

func TestTwoTabsMoveConflict(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"type:bug", "stage:backlog"}, testOwner)
	f.s.Tick(context.Background())
	cookie := loginFixture(t, f)

	codes := make(chan int, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := httpFixture(f, "POST", itemAPI+"/move", `{"from":"backlog","to":"refining"}`, cookie, true)
			codes <- r.Code
		}()
	}
	wg.Wait()
	close(codes)
	counts := map[int]int{}
	for c := range codes {
		counts[c]++
	}
	if counts[200] != 1 || counts[409] != 1 {
		t.Fatalf("expected one 200 and one 409, got %v", counts)
	}
}

func TestWakeStartsReadyCardWithoutWaitingForInterval(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"type:bug", "stage:backlog"}, testOwner)
	cookie := loginFixture(t, f)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		f.s.Run(ctx, 15*time.Second)
	}()

	// Wait briefly for initial Tick to settle, then mark readiness passed.
	f.s.mu.Lock()
	f.s.record(testRepo, 12).Readiness = &readinessState{
		State: board.ReadinessReady, Digest: contentVersion(f.f.i), CheckedTitle: f.f.i.Title, CheckedBody: f.f.i.Body, UpdatedAt: utcNow(),
	}
	_ = f.s.save()
	f.s.mu.Unlock()
	time.Sleep(50 * time.Millisecond)

	start := time.Now()
	if r := httpFixture(f, "POST", itemAPI+"/move", `{"from":"backlog","to":"ready"}`, cookie, true); r.Code != 200 {
		t.Fatalf("move to ready: %d %s", r.Code, r.Body)
	}

	stageOf := func(n int) string {
		f.s.viewMu.RLock()
		defer f.s.viewMu.RUnlock()
		for _, i := range f.s.view.Items {
			if i.Number == n {
				return i.Stage
			}
		}
		return ""
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if stageOf(12) == "review" {
			t.Logf("ready card reached review via wake-up in %v (poll interval 15s)", time.Since(start))
			cancel()
			<-runDone
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	cancel()
	<-runDone
	t.Fatalf("ready card did not start and reach review within 3s (stage=%q)", stageOf(12))
}

func TestWakeDoesNotSpinOnFailingStep(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)

	var ticks atomic.Int32
	base := f.g.client.Transport
	f.g.client.Transport = testTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/repos/"+testRepo+"/issues" && req.Method == "GET" {
			ticks.Add(1)
			return testResponse(500, map[string]string{"message": "boom"}, ""), nil
		}
		return base.RoundTrip(req)
	})

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		f.s.Run(ctx, 15*time.Second)
	}()

	time.Sleep(400 * time.Millisecond)
	cancel()
	<-runDone

	if got := ticks.Load(); got > 2 {
		t.Fatalf("failing Tick spun %d times in 400ms", got)
	}
}

func TestTokenLimitBlocksViaWakeWithoutWaitingForInterval(t *testing.T) {
	f := newFixture(t)
	f.s.cfg.RunTokenReserve = 100
	f.s.cfg.RunTokenLimit = 250
	f.s.cfg.DailyTokens = 1000
	f.f.labels([]string{"type:bug", "stage:backlog"}, testOwner)
	cookie := loginFixture(t, f)

	// Return a token_limit stop receipt on the first GET once the run is submitted.
	var submitted atomic.Bool
	baseTransport := f.s.runner.client.Transport
	f.s.runner.client.Transport = testTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method == "POST" && req.URL.Path == "/runs" {
			submitted.Store(true)
			return testResponse(202, result{State: "running"}, ""), nil
		}
		if req.Method == "GET" && strings.HasPrefix(req.URL.Path, "/runs/") && submitted.Load() {
			return testResponse(200, result{
				State:       "failed",
				Provider:    "openai-codex",
				Model:       "gpt-6.2-sol",
				Input:       260,
				FreshInput:  60,
				CachedInput: 200,
				Output:      10,
				UsageKnown:  true,
				Exit:        130,
				StopReason:  "token_limit",
			}, ""), nil
		}
		return baseTransport.RoundTrip(req)
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		f.s.Run(ctx, 15*time.Second)
	}()

	f.s.mu.Lock()
	f.s.record(testRepo, 12).Readiness = &readinessState{
		State: board.ReadinessReady, Digest: contentVersion(f.f.i), CheckedTitle: f.f.i.Title, CheckedBody: f.f.i.Body, UpdatedAt: utcNow(),
	}
	_ = f.s.save()
	f.s.mu.Unlock()
	time.Sleep(50 * time.Millisecond)

	if r := httpFixture(f, "POST", itemAPI+"/move", `{"from":"backlog","to":"ready"}`, cookie, true); r.Code != 200 {
		t.Fatalf("move to ready: %d %s", r.Code, r.Body)
	}

	// Wait until the run is submitted (running), then trigger a single poll tick;
	// the token_limit receipt must transition returned -> blocked via phaseWake
	// without waiting for another 15-second polling interval.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if submitted.Load() {
			f.s.mu.Lock()
			rec := f.s.state.data.Items[key(testRepo, 12)]
			running := rec != nil && rec.Active != nil && rec.Active.Phase == "running"
			f.s.mu.Unlock()
			if running {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !submitted.Load() {
		cancel()
		<-runDone
		t.Fatal("run was not submitted via wake-up")
	}

	wakeStart := time.Now()
	f.s.signalWake()

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		f.s.viewMu.RLock()
		var blocked bool
		var reason string
		for _, item := range f.s.view.Items {
			if item.Number == 12 {
				blocked = item.Blocked
				if item.BlockedReason != nil {
					reason = *item.BlockedReason
				}
			}
		}
		f.s.viewMu.RUnlock()
		if blocked {
			if !strings.Contains(reason, "run_token_limit") {
				cancel()
				<-runDone
				t.Fatalf("blocked reason must name run_token_limit, got %q", reason)
			}
			t.Logf("token_limit run reached blocked via wake-up in %v (poll interval 15s)", time.Since(wakeStart))
			cancel()
			<-runDone
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	cancel()
	<-runDone
	t.Fatal("token_limit run did not reach blocked state within 3s")
}
