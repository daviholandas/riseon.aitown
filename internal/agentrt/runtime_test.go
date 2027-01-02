package agentrt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type testHost struct{}

func (testHost) Login(context.Context) (LoginState, error) {
	return LoginState{SignedIn: true, Version: "test-version"}, nil
}
func (testHost) Launch(context.Context, LaunchSpec) (Process, error) {
	return nil, errors.New("unused")
}

type testTools struct {
	mu      sync.Mutex
	content string
	wait    chan struct{}
}

func (t *testTools) List() []Tool { return nil }
func (t *testTools) Call(_ context.Context, _, name string, args json.RawMessage) ToolResult {
	t.mu.Lock()
	wait := t.wait
	t.mu.Unlock()
	if wait != nil {
		<-wait
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if name == "sandbox_run_command" {
		var x struct {
			Content string `json:"command"`
		}
		_ = json.Unmarshal(args, &x)
		if strings.HasPrefix(x.Content, "printf %s ") {
			t.content = strings.Fields(x.Content)[2]
		}
	}
	return ToolResult{Text: t.content}
}
func (t *testTools) Cancel(string) {}
func (t *testTools) CancelAll()    {}

type testBox struct {
	tools    testTools
	end      chan struct{}
	notices  chan string
	reason   SandboxEnd
	closeErr error
}

func (b *testBox) Tools() Tools                { return &b.tools }
func (b *testBox) Ended() <-chan struct{}      { return b.end }
func (b *testBox) EndReason() SandboxEnd       { return b.reason }
func (b *testBox) Notices() <-chan string      { return b.notices }
func (b *testBox) Close(context.Context) error { return b.closeErr }

type testSandboxes struct {
	mu        sync.Mutex
	boxes     map[string]*testBox
	openErr   error
	removeErr error
	closeErr  error
	opens     int
}

func (s *testSandboxes) Open(_ context.Context, req SandboxRequest) (Sandbox, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.opens++
	if s.openErr != nil {
		return nil, s.openErr
	}
	b := &testBox{end: make(chan struct{}), notices: make(chan string), closeErr: s.closeErr}
	s.boxes[req.RunID] = b
	return b, nil
}
func (s *testSandboxes) Remove(context.Context, string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.removeErr
}

type testConnector struct {
	cli      CLI
	mode     string
	sessions chan *testSession
}

func (c *testConnector) CLI() CLI { return c.cli }
func (c *testConnector) Start(_ context.Context, r StartRequest) (Session, error) {
	s := &testSession{req: r, mode: c.mode, stop: make(chan struct{}), released: make(chan struct{})}
	if c.sessions != nil {
		c.sessions <- s
	}
	if c.mode == "check" {
		v := r.Tools.Call(context.Background(), "read", "sandbox_run_command", json.RawMessage(`{"command":"cat /tmp/agentrt-check"}`))
		s.output = `{"value":"` + v.Text + `"}`
	}
	return s, nil
}

type testSession struct {
	req      StartRequest
	mode     string
	stop     chan struct{}
	released chan struct{}
	once     sync.Once
	output   string
}

func (s *testSession) Send(_ context.Context, _ Message) (Delivery, error) { return Delivered, nil }
func (s *testSession) Cancel(context.Context) error                        { s.once.Do(func() { close(s.stop) }); return nil }
func (s *testSession) Prompt(context.Context, string) error                { return nil }
func (s *testSession) Close()                                              { s.once.Do(func() { close(s.stop) }) }
func (s *testSession) Wait(ctx context.Context) (Outcome, error) {
	switch s.mode {
	case "retry":
		s.req.Emit(Event{Kind: EventRetry, Failure: &Error{Kind: FailQuota, Message: "quota"}})
	case "eventerror":
		s.req.Emit(Event{Kind: EventModel, Provider: "provider", Model: "model", Usage: Usage{Input: 4, Output: 2, Known: true}})
		return Outcome{}, &Error{Kind: FailProvider, Message: "failed"}
	case "success":
		return Outcome{Text: `Text before {"done":true} after`}, nil
	case "check":
		return Outcome{Text: s.output}, nil
	case "nodelivery":
		return Outcome{Text: "missing"}, nil
	case "token":
		s.req.Emit(Event{Kind: EventModel, Usage: Usage{Input: 100, Known: true}})
	case "loop":
		for i := 0; i < 6; i++ {
			id := fmt.Sprint(i)
			s.req.Emit(Event{Kind: EventToolCall, CallID: id, Tool: "sandbox_read_file", Input: `{"path":"x"}`})
			s.req.Emit(Event{Kind: EventToolResult, CallID: id, Output: "same"})
		}
	case "secret":
		s.req.Emit(Event{Kind: EventToolResult, Output: `password=example-secret-value`})
		time.Sleep(30 * time.Millisecond)
		return Outcome{Text: `{"done":true}`}, nil
	}
	select {
	case <-s.stop:
		return Outcome{Canceled: true}, nil
	case <-s.released:
		return Outcome{Text: `{"done":true}`}, nil
	case <-ctx.Done():
		return Outcome{}, ctx.Err()
	}
}
func testRuntime(t *testing.T, mode string) (*Runtime, *testSandboxes, *http.Client, context.CancelFunc) {
	t.Helper()
	sb := &testSandboxes{boxes: map[string]*testBox{}}
	connectors := map[CLI]Connector{}
	hosts := map[CLI]Host{}
	for _, cli := range []CLI{Claude, Codex, AGY} {
		connectors[cli] = &testConnector{cli: cli, mode: mode, sessions: make(chan *testSession, 16)}
		hosts[cli] = testHost{}
	}
	r, err := New(Config{StateDir: t.TempDir(), ProfilesDir: filepath.Join("..", "..", "factory", "profiles"), Sandboxes: sb, Connectors: connectors, Hosts: hosts, Silence: 80 * time.Millisecond, CancelGrace: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.logins[Claude] = LoginState{SignedIn: true, Version: "test-version"}
	r.loginAvailable[Claude] = true
	r.logins[Codex] = LoginState{SignedIn: true, Version: "test-version"}
	r.loginAvailable[Codex] = true
	r.logins[AGY] = LoginState{SignedIn: true, Version: "test-version"}
	r.loginAvailable[AGY] = true
	r.checks[checkKey(Claude, "test-version", "")] = checkRecord{CLI: Claude, Version: "test-version", OK: true}
	r.checks[checkKey(Codex, "test-version", "")] = checkRecord{CLI: Codex, Version: "test-version", OK: true}
	r.mu.Unlock()
	path := filepath.Join(t.TempDir(), "runtime.sock")
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = r.ServeUnix(ctx, path) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		// The file exists before the server listens, so only a connection proves it is ready.
		var conn net.Conn
		if conn, err = net.Dial("unix", path); err == nil {
			_ = conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the runtime did not accept connections: %v", err)
		}
		time.Sleep(time.Millisecond)
	}
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}}
	return r, sb, client, cancel
}
func callTest(t *testing.T, c *http.Client, method, path string, body any) (int, []byte) {
	t.Helper()
	var data []byte
	if body != nil {
		data, _ = json.Marshal(body)
	}
	req, _ := http.NewRequest(method, "http://runtime"+path, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, b
}
func testID(i int) string { return fmt.Sprintf("%026d", i) }
func waitResult(t *testing.T, c *http.Client, id string) receipt {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_, b := callTest(t, c, "GET", "/runs/"+id, nil)
		var r receipt
		_ = json.Unmarshal(b, &r)
		if r.State != "running" && r.State != "queued" {
			return r
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("run did not end")
	return receipt{}
}
func TestRunEnds(t *testing.T) {
	for _, tc := range []struct{ mode, reason, state string }{{"success", "", "succeeded"}, {"nodelivery", "no_delivery", "failed"}, {"token", "token_limit", "failed"}, {"loop", "loop", "failed"}, {"silent", "silent", "failed"}, {"secret", "", "succeeded"}} {
		t.Run(tc.mode, func(t *testing.T) {
			r, _, client, cancel := testRuntime(t, tc.mode)
			defer cancel()
			id := testID(1)
			req := runRequest{ID: id, Role: Engineer, CLI: Claude, Prompt: "work", TokenLimit: 10}
			status, _ := callTest(t, client, "POST", "/runs", req)
			if status != 202 {
				t.Fatalf("start: %d", status)
			}
			result := waitResult(t, client, id)
			if result.State != tc.state || result.StopReason != tc.reason {
				t.Fatalf("result %#v", result)
			}
			if tc.mode == "secret" {
				_, b := callTest(t, client, "GET", "/runs/"+id+"/trace", nil)
				if strings.Contains(string(b), "example-secret-value") || !strings.Contains(string(b), "[REDACTED]") {
					t.Fatalf("trace %s", b)
				}
			}
			ctx, done := context.WithTimeout(context.Background(), time.Second)
			defer done()
			if err := r.Drain(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}
func TestConcurrentRunsAndStop(t *testing.T) {
	r, _, client, cancel := testRuntime(t, "hold")
	defer cancel()
	r.cfg.Silence = 10 * time.Second
	for i := 0; i < 6; i++ {
		cli := Claude
		if i%2 != 0 {
			cli = Codex
		}
		status, b := callTest(t, client, "POST", "/runs", runRequest{ID: testID(i), Role: Engineer, CLI: cli, Prompt: "work"})
		if status != 202 {
			t.Fatalf("start %d: %d %s", i, status, b)
		}
	}
	callTest(t, client, "DELETE", "/runs/"+testID(2), nil)
	got := waitResult(t, client, testID(2))
	if got.State != "stopped" {
		t.Fatal(got)
	}
	for i := 0; i < 6; i++ {
		if i == 2 {
			continue
		}
		_, b := callTest(t, client, "GET", "/runs/"+testID(i), nil)
		if !bytes.Contains(b, []byte(`"state":"running"`)) {
			t.Fatalf("other run: %s", b)
		}
	}
	ctx, done := context.WithTimeout(context.Background(), time.Second)
	defer done()
	if err := r.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	status, _ := callTest(t, client, "POST", "/runs", runRequest{ID: testID(99), Role: Engineer, CLI: Claude, Prompt: "work"})
	if status != 503 {
		t.Fatalf("run admitted while draining: %d", status)
	}
}

func TestTimeoutAndOOM(t *testing.T) {
	for _, tc := range []struct {
		name   string
		oom    bool
		reason string
	}{{"timeout", false, "timeout"}, {"oom", true, "out_of_memory"}} {
		t.Run(tc.name, func(t *testing.T) {
			r, sb, client, cancel := testRuntime(t, "hold")
			defer cancel()
			r.cfg.Silence = 5 * time.Second
			id := testID(7)
			st, b := callTest(t, client, "POST", "/runs", runRequest{ID: id, CLI: Claude, Role: Engineer, Prompt: "work", TimeoutSeconds: 1})
			if st != 202 {
				t.Fatalf("%d %s", st, b)
			}
			if tc.oom {
				<-r.cfg.Connectors[Claude].(*testConnector).sessions
				sb.mu.Lock()
				box := sb.boxes[id]
				box.reason = EndOutOfMemory
				close(box.end)
				sb.mu.Unlock()
			}
			got := waitResult(t, client, id)
			if got.StopReason != tc.reason {
				t.Fatalf("%#v", got)
			}
		})
	}
}
func TestMessagesAndCheck(t *testing.T) {
	r, _, client, cancel := testRuntime(t, "hold")
	defer cancel()
	r.cfg.Silence = 5 * time.Second
	id := testID(9)
	callTest(t, client, "POST", "/runs", runRequest{ID: id, CLI: Claude, Role: Engineer, Prompt: "work"})
	<-r.cfg.Connectors[Claude].(*testConnector).sessions
	m := Message{ID: "message1", From: AuthorOwner, Text: "Change direction"}
	for i := 0; i < 2; i++ {
		status, b := callTest(t, client, "POST", "/runs/"+id+"/messages", m)
		if status != 202 || bytes.Contains(b, []byte("not_delivered")) {
			t.Fatalf("message %d %s", status, b)
		}
	}
	// A message that comes before the session is ready is "sent", and delivered right after.
	_, b := callTest(t, client, "GET", "/runs/"+id+"/messages", nil)
	for end := time.Now().Add(5 * time.Second); !bytes.Contains(b, []byte(`"delivered"`)) && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
		_, b = callTest(t, client, "GET", "/runs/"+id+"/messages", nil)
	}
	if !bytes.Contains(b, []byte(`"delivered"`)) {
		t.Fatal(string(b))
	}
	if bytes.Count(b, []byte(`"id":"message1"`)) != 1 || bytes.Contains(b, []byte(m.Text)) {
		t.Fatal(string(b))
	}
	callTest(t, client, "DELETE", "/runs/"+id, nil)
	waitResult(t, client, id)
	m.ID = "message2"
	_, b = callTest(t, client, "POST", "/runs/"+id+"/messages", m)
	if !bytes.Contains(b, []byte("not_delivered")) {
		t.Fatal(string(b))
	}
	r.cfg.Connectors[Codex] = &testConnector{cli: Codex, mode: "check"}
	status, b := callTest(t, client, "POST", "/clis/codex/check", map[string]string{"model": "model"})
	if status != 200 || !bytes.Contains(b, []byte(`"check_ok":true`)) {
		t.Fatalf("check %d %s", status, b)
	}
}
func TestNoRoomAndIdempotence(t *testing.T) {
	r, sb, client, cancel := testRuntime(t, "hold")
	defer cancel()
	r.cfg.Silence = 5 * time.Second
	sb.mu.Lock()
	sb.openErr = ErrNoRoom
	sb.mu.Unlock()
	input := runRequest{ID: testID(10), Role: Engineer, CLI: Claude, Prompt: "work"}
	status, _ := callTest(t, client, "POST", "/runs", input)
	if status != 429 {
		t.Fatal(status)
	}
	sb.mu.Lock()
	sb.openErr = nil
	sb.mu.Unlock()
	status, _ = callTest(t, client, "POST", "/runs", input)
	if status != 202 {
		t.Fatal(status)
	}
	status, _ = callTest(t, client, "POST", "/runs", input)
	if status != 200 {
		t.Fatal(status)
	}
	input.Prompt = "different"
	status, _ = callTest(t, client, "POST", "/runs", input)
	if status != 409 {
		t.Fatal(status)
	}
	ctx, done := context.WithTimeout(context.Background(), time.Second)
	defer done()
	if err := r.Drain(ctx); err != nil {
		t.Fatal(err)
	}
}
func TestRecoveryRefusesRunsUntilRemoval(t *testing.T) {
	dir := t.TempDir()
	s, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	id := testID(11)
	if err = s.save(id, runRecord{Fingerprint: "x", Result: receipt{State: "running", CLI: Claude}, Messages: []storedMessage{{ID: "m", State: Sent}}}); err != nil {
		t.Fatal(err)
	}
	sb := &testSandboxes{boxes: map[string]*testBox{}, removeErr: errors.New("unavailable")}
	r, err := New(Config{StateDir: dir, Sandboxes: sb, Hosts: map[CLI]Host{Claude: testHost{}}, Connectors: map[CLI]Connector{Claude: &testConnector{cli: Claude}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = r.Drain(ctx)
	}()
	rec, _ := s.load(id)
	if rec.Result.State != "running" {
		t.Fatalf("premature final: %#v", rec)
	}
	r.mu.Lock()
	recovering := r.recovering
	r.mu.Unlock()
	if !recovering {
		t.Fatal("not recovering")
	}
	sb.mu.Lock()
	sb.removeErr = nil
	sb.mu.Unlock()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		recovering = r.recovering
		r.mu.Unlock()
		if !recovering {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	rec, err = s.load(id)
	if err != nil || rec.Result.State != "failed" || rec.Messages[0].State != NotDelivered {
		t.Fatalf("recovery %#v %v", rec, err)
	}
}
func TestRemovalFailureBlocksFinal(t *testing.T) {
	r, sb, client, cancel := testRuntime(t, "hold")
	defer cancel()
	r.cfg.Silence = 5 * time.Second
	sb.mu.Lock()
	sb.closeErr = errors.New("cannot close")
	sb.removeErr = errors.New("cannot remove")
	sb.mu.Unlock()
	id := testID(12)
	callTest(t, client, "POST", "/runs", runRequest{ID: id, Role: Engineer, CLI: Claude, Prompt: "work"})
	<-r.cfg.Connectors[Claude].(*testConnector).sessions
	callTest(t, client, "DELETE", "/runs/"+id, nil)
	deadline := time.Now().Add(time.Second)
	for {
		r.mu.Lock()
		cleaning := r.cleanup > 0
		r.mu.Unlock()
		if cleaning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("cleanup did not start")
		}
		time.Sleep(time.Millisecond)
	}
	_, b := callTest(t, client, "GET", "/runs/"+id, nil)
	if !bytes.Contains(b, []byte(`"state":"running"`)) {
		t.Fatalf("final before removal: %s", b)
	}
	status, _ := callTest(t, client, "POST", "/runs", runRequest{ID: testID(13), Role: Engineer, CLI: Codex, Prompt: "work"})
	if status != 503 {
		t.Fatal(status)
	}
	sb.mu.Lock()
	sb.removeErr = nil
	sb.mu.Unlock()
	result := waitResult(t, client, id)
	if result.State != "failed" || result.FailureKind != FailInfra {
		t.Fatalf("%#v", result)
	}
}

func TestSilencePausesDuringToolCall(t *testing.T) {
	r, sb, client, cancel := testRuntime(t, "hold")
	defer cancel()
	id := testID(15)
	status, _ := callTest(t, client, "POST", "/runs", runRequest{ID: id, Role: Engineer, CLI: Claude, Prompt: "work"})
	if status != 202 {
		t.Fatal(status)
	}
	session := <-r.cfg.Connectors[Claude].(*testConnector).sessions
	sb.mu.Lock()
	box := sb.boxes[id]
	sb.mu.Unlock()
	release := make(chan struct{})
	box.tools.mu.Lock()
	box.tools.wait = release
	box.tools.mu.Unlock()
	done := make(chan struct{})
	go func() { session.req.Tools.Call(context.Background(), "held", "sandbox_read_file", nil); close(done) }()
	time.Sleep(250 * time.Millisecond)
	_, b := callTest(t, client, "GET", "/runs/"+id, nil)
	if !bytes.Contains(b, []byte(`"state":"running"`)) {
		t.Fatalf("stopped while tool running: %s", b)
	}
	close(release)
	<-done
	result := waitResult(t, client, id)
	if result.StopReason != "silent" {
		t.Fatalf("%#v", result)
	}
}

func TestEligibilityUsesAnyCheckedModel(t *testing.T) {
	r, _, client, cancel := testRuntime(t, "hold")
	defer cancel()
	r.mu.Lock()
	delete(r.checks, checkKey(Claude, "test-version", ""))
	r.checks[checkKey(Claude, "test-version", "good")] = checkRecord{CLI: Claude, Version: "test-version", Model: "good", OK: true}
	r.checks[checkKey(Claude, "test-version", "bad")] = checkRecord{CLI: Claude, Version: "test-version", Model: "bad"}
	r.mu.Unlock()
	status, b := callTest(t, client, "GET", "/clis", nil)
	if status != 200 || !bytes.Contains(b, []byte(`"model":"good"`)) || !bytes.Contains(b, []byte(`"check_ok":true`)) {
		t.Fatalf("%d %s", status, b)
	}
	status, b = callTest(t, client, "POST", "/runs", runRequest{ID: testID(51), Role: Engineer, CLI: Claude, Model: "other", Prompt: "work"})
	if status != 202 {
		t.Fatalf("%d %s", status, b)
	}
	ctx, done := context.WithTimeout(context.Background(), time.Second)
	defer done()
	if err := r.Drain(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestAGYCheckUsesReviewer(t *testing.T) {
	r, _, _, cancel := testRuntime(t, "hold")
	defer cancel()
	connector := &testConnector{cli: AGY, mode: "check", sessions: make(chan *testSession, 1)}
	if err := r.performCheck(context.Background(), AGY, "", testHost{}, connector); err != nil {
		t.Fatal(err)
	}
	session := <-connector.sessions
	if session.req.Role != Reviewer {
		t.Fatalf("role %s", session.req.Role)
	}
}

// An unapproved CLI is signed in to and checked, shows as not available and takes no run.
func TestUnapprovedCLIIsCheckedAndTakesNoRun(t *testing.T) {
	r, _, client, cancel := testRuntime(t, "hold")
	defer cancel()
	r.cfg.Connectors[AGY].(*testConnector).mode = "check"
	r.cfg.Unapproved = map[CLI]bool{AGY: true}
	status, b := callTest(t, client, "POST", "/clis/agy/check", map[string]string{"model": ""})
	var got cliStatus
	if status != 200 || json.Unmarshal(b, &got) != nil || !got.CheckOK || !got.SignedIn || got.Available {
		t.Fatalf("check: %d %s", status, b)
	}
	status, b = callTest(t, client, "POST", "/runs", runRequest{ID: testID(61), Role: Reviewer, CLI: AGY, Prompt: "work"})
	if status != 503 || !strings.Contains(string(b), "not approved") {
		t.Fatalf("run: %d %s", status, b)
	}
	r.cfg.Unapproved = nil
	if s := r.status(context.Background(), AGY, ""); !s.Available || !s.CheckOK {
		t.Fatalf("approved: %+v", s)
	}
}

type slowLoginHost struct{ testHost }

func (slowLoginHost) Login(ctx context.Context) (LoginState, error) {
	<-ctx.Done()
	return LoginState{}, ctx.Err()
}
func TestLoginRefreshDoesNotBlockStatus(t *testing.T) {
	sb := &testSandboxes{boxes: map[string]*testBox{}}
	r, err := New(Config{StateDir: t.TempDir(), Sandboxes: sb, Hosts: map[CLI]Host{Claude: slowLoginHost{}}, Connectors: map[CLI]Connector{Claude: &testConnector{cli: Claude}}})
	if err != nil {
		t.Fatal(err)
	}
	defer r.loginStop()
	start := time.Now()
	status := r.status(context.Background(), Claude, "")
	if status.Available || time.Since(start) > 100*time.Millisecond {
		t.Fatalf("status blocked or available: %#v", status)
	}
}

func TestErrorKeepsUsageAndModel(t *testing.T) {
	_, _, c, cancel := testRuntime(t, "eventerror")
	defer cancel()
	id := testID(52)
	callTest(t, c, "POST", "/runs", runRequest{ID: id, Role: Engineer, CLI: Claude, Prompt: "work"})
	result := waitResult(t, c, id)
	if result.Input != 4 || result.Output != 2 || result.Provider != "provider" || result.Model != "model" || result.FailureKind != FailProvider {
		t.Fatalf("%#v", result)
	}
}

func TestRetryWithoutTime(t *testing.T) {
	_, _, c, cancel := testRuntime(t, "retry")
	defer cancel()
	id := testID(53)
	callTest(t, c, "POST", "/runs", runRequest{ID: id, Role: Engineer, CLI: Claude, Prompt: "work"})
	result := waitResult(t, c, id)
	if result.FailureKind != FailQuota || result.RetryAt != 0 {
		t.Fatalf("%#v", result)
	}
}

func TestExtractFinalObjectVerbatim(t *testing.T) {
	text := `example {"a":1}; quoted "{not an object}" then { "type": "token: string", "v": 2 } trailing`
	if got := extractObject(text); got != `{ "type": "token: string", "v": 2 }` {
		t.Fatalf("%q", got)
	}
	if got := extractObject(`{"x":"` + strings.Repeat("a", 128<<10) + `"}`); got != "" {
		t.Fatal("oversized object accepted")
	}
}

func TestCheckReportsFailureStep(t *testing.T) {
	r, sb, c, cancel := testRuntime(t, "hold")
	defer cancel()
	sb.mu.Lock()
	sb.openErr = errors.New("not available")
	sb.mu.Unlock()
	status, b := callTest(t, c, "POST", "/clis/claude/check", map[string]string{"model": "bad"})
	if status != 200 || !bytes.Contains(b, []byte("sandbox open")) {
		t.Fatalf("%d %s", status, b)
	}
	_ = r
}

func TestTraceIsLiveBeforePeriodicWrite(t *testing.T) {
	r, _, c, cancel := testRuntime(t, "hold")
	defer cancel()
	r.cfg.Silence = 10 * time.Second
	id := testID(54)
	status, _ := callTest(t, c, "POST", "/runs", runRequest{ID: id, Role: Engineer, CLI: Claude, Prompt: "work"})
	if status != 202 {
		t.Fatal(status)
	}
	s := <-r.cfg.Connectors[Claude].(*testConnector).sessions
	s.req.Emit(Event{Kind: EventText, Text: "live update"})
	deadline := time.Now().Add(time.Second)
	for {
		_, b := callTest(t, c, "GET", "/runs/"+id+"/trace", nil)
		if bytes.Contains(b, []byte("live update")) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("live trace absent")
		}
		time.Sleep(time.Millisecond)
	}
	tracePath := filepath.Join(r.store.dir, id+".trace.json")
	if _, err := os.Stat(tracePath); !os.IsNotExist(err) {
		t.Fatalf("trace written before interval: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(tracePath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("trace not persisted")
		}
		time.Sleep(10 * time.Millisecond)
	}
	callTest(t, c, "DELETE", "/runs/"+id, nil)
	waitResult(t, c, id)
}
func TestDetectionDefaults(t *testing.T) {
	r, err := New(Config{StateDir: t.TempDir(), Sandboxes: &testSandboxes{boxes: map[string]*testBox{}}})
	if err != nil {
		t.Fatal(err)
	}
	defer r.loginStop()
	if r.cfg.Silence != 10*time.Minute || r.cfg.LoopCount != 6 {
		t.Fatalf("defaults: %v %d", r.cfg.Silence, r.cfg.LoopCount)
	}
}
