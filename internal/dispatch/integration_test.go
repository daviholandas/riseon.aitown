package dispatch

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

func itemView(s *Service, number int) (stage string, blocked bool) {
	s.viewMu.RLock()
	defer s.viewMu.RUnlock()
	for _, it := range s.view.Items {
		if it.Number == number {
			return it.Stage, it.Blocked
		}
	}
	return "", false
}

func TestFullPathWithWakeAndLongPollInterval(t *testing.T) {
	f := newFixture(t)
	f.f.labels([]string{"type:bug", "stage:backlog"}, testOwner)
	// Set before Run starts so the worker stub is never mutated concurrently.
	f.worker.reviewApproves = true
	cookie := loginFixture(t, f)

	var sawDraftCreate atomic.Bool
	var sawReadyPromotion atomic.Bool
	var triggerCI, triggerMerge atomic.Bool
	base := f.g.client.Transport
	f.g.client.Transport = testTransport(func(req *http.Request) (*http.Response, error) {
		if triggerCI.CompareAndSwap(true, false) {
			f.f.checksPass = true
		}
		if triggerMerge.CompareAndSwap(true, false) {
			f.f.prMerged = true
		}
		if req.Method == "POST" && req.URL.Path == "/repos/"+testRepo+"/pulls" {
			sawDraftCreate.Store(true)
		}
		if req.URL.Path == "/graphql" {
			sawReadyPromotion.Store(true)
		}
		return base.RoundTrip(req)
	})

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		f.s.Run(ctx, 15*time.Second)
	}()
	defer func() {
		cancel()
		<-runDone
	}()

	waitStage := func(want string, timeout time.Duration, label string) {
		t.Helper()
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			if got, _ := itemView(f.s, 12); got == want {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		got, _ := itemView(f.s, 12)
		t.Fatalf("%s: item did not reach stage %q within %v (current=%q)", label, want, timeout, got)
	}

	// Mark readiness passed for this bug, then move backlog -> ready via HTTP.
	f.s.mu.Lock()
	f.s.record(testRepo, 12).Readiness = &readinessState{
		State: board.ReadinessReady, Digest: contentVersion(f.f.i), CheckedTitle: f.f.i.Title, CheckedBody: f.f.i.Body, UpdatedAt: utcNow(),
	}
	_ = f.s.save()
	f.s.mu.Unlock()
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	if r := httpFixture(f, "POST", itemAPI+"/move", `{"from":"backlog","to":"ready"}`, cookie, true); r.Code != 200 {
		t.Fatalf("move backlog->ready: %d %s", r.Code, r.Body)
	}
	waitStage("review", 4*time.Second, "engineer->draft PR->review")
	if !sawDraftCreate.Load() {
		t.Fatal("expected PR creation call")
	}

	// External CI passes -> wake-up runs Reviewer, marks PR ready, and moves to pull-request.
	triggerCI.Store(true)
	f.s.signalWake()
	waitStage("pull-request", 4*time.Second, "reviewer approved->PR ready->pull-request")
	if !sawReadyPromotion.Load() {
		t.Fatal("expected GraphQL markPullRequestReadyForReview call")
	}

	// External merge event -> wake-up moves to staging.
	triggerMerge.Store(true)
	f.s.signalWake()
	waitStage("staging", 4*time.Second, "merge->staging")
	if elapsed := time.Since(start); elapsed >= 12*time.Second {
		t.Fatalf("full path took %v (expected well below 15s poll interval)", elapsed)
	}
	t.Logf("full path completed via wake-up in %v (poll interval 15s)", time.Since(start))
}

func TestMergeDuringActiveReviewWithPerCardLockScope(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.until(t, func() bool { return f.current("review") })

	f.f.checksPass = true
	f.worker.hold = true
	f.worker.stopWait = true
	f.until(t, func() bool { return len(f.worker.req) == 2 })

	var triggerMerge atomic.Bool
	base := f.g.client.Transport
	f.g.client.Transport = testTransport(func(req *http.Request) (*http.Response, error) {
		if triggerMerge.CompareAndSwap(true, false) {
			f.f.prMerged = true
		}
		return base.RoundTrip(req)
	})

	cookie := loginFixture(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		f.s.Run(ctx, 15*time.Second)
	}()
	defer func() {
		cancel()
		<-runDone
	}()

	// Merge PR while Reviewer is actively running under the Run loop.
	triggerMerge.Store(true)
	f.s.signalWake()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		stage, blocked := itemView(f.s, 12)
		if stage == "staging" && !blocked {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if stage, blocked := itemView(f.s, 12); stage != "staging" || blocked {
		t.Fatalf("expected staging without block after merge during active review: stage=%q blocked=%v", stage, blocked)
	}

	// Retry on the merged item must return 409 WITH the updated item payload.
	resp := httpFixture(f, "POST", itemAPI+"/retry", `{}`, cookie, true)
	if resp.Code != 409 {
		t.Fatalf("expected 409 on retry of merged item, got %d %s", resp.Code, resp.Body)
	}
	var payload struct {
		Error string `json:"error"`
		Item  struct {
			Number int    `json:"number"`
			Stage  string `json:"stage"`
		} `json:"item"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode 409 payload: %v", err)
	}
	if payload.Item.Number != 12 {
		t.Fatalf("expected 409 payload to include item #12, got %+v", payload)
	}

	// Release runner stop confirmation cleanly.
	f.s.mu.Lock()
	active := f.record12().Active
	f.s.mu.Unlock()
	if active == nil {
		return
	}
}

func TestMoveAndRetryDuringSlowTickOnPullRequest(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.until(t, func() bool { return f.current("review") })
	f.f.checksPass = true
	f.worker.reviewApproves = true
	f.until(t, func() bool { return f.current("pull-request") })

	cookie := loginFixture(t, f)

	// Block the next GitHub issues listing inside a slow Tick (phase 1, no s.mu held).
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var blockOnce atomic.Bool
	blockOnce.Store(true)
	base := f.g.client.Transport
	f.g.client.Transport = testTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method == "GET" && req.URL.Path == "/repos/"+testRepo+"/issues" && blockOnce.CompareAndSwap(true, false) {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
		}
		return base.RoundTrip(req)
	})

	tickDone := make(chan struct{}, 1)
	go func() {
		f.s.Tick(context.Background())
		tickDone <- struct{}{}
	}()

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("slow Tick did not enter issues listing")
	}

	// Retry on unblocked pull-request item must return 409 immediately with item payload.
	startRetry := time.Now()
	retryResp := httpFixture(f, "POST", itemAPI+"/retry", `{}`, cookie, true)
	if retryResp.Code != 409 {
		close(release)
		t.Fatalf("expected 409 retry on pull-request, got %d %s", retryResp.Code, retryResp.Body)
	}
	var retryPayload struct {
		Item struct {
			Number int    `json:"number"`
			Stage  string `json:"stage"`
		} `json:"item"`
	}
	if err := json.Unmarshal(retryResp.Body.Bytes(), &retryPayload); err != nil || retryPayload.Item.Number != 12 {
		close(release)
		t.Fatalf("expected item #12 in 409 payload, got err=%v body=%s", err, retryResp.Body)
	}
	if elapsed := time.Since(startRetry); elapsed > 1*time.Second {
		close(release)
		t.Fatalf("retry blocked on slow Tick: %v", elapsed)
	}

	// Move pull-request -> backlog on an unblocked PR item must fail fast with 409 + item (never wait on Tick).
	startMove := time.Now()
	moveResp := httpFixture(f, "POST", itemAPI+"/move", `{"from":"pull-request","to":"backlog"}`, cookie, true)
	if moveResp.Code != 409 {
		close(release)
		t.Fatalf("expected 409 move on unblocked pull-request PR item, got %d %s", moveResp.Code, moveResp.Body)
	}
	if elapsed := time.Since(startMove); elapsed > 1*time.Second {
		close(release)
		t.Fatalf("move blocked on slow Tick: %v", elapsed)
	}

	close(release)
	<-tickDone
}
