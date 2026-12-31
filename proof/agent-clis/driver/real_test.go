package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"example.com/agent-cli-proof/internal/fake"
)

func TestCheckSession(t *testing.T) {
	all := []toolCall{
		{Name: "sandbox_list_dir", Status: "done"},
		{Name: "sandbox_read_file", Status: "done"},
		{Name: "sandbox_write_file", Status: "done"},
		{Name: "sandbox_run_command", Status: "done"},
	}
	if ok, _, missing := checkSession(all); !ok || len(missing) != 0 {
		t.Fatalf("expected session ok, got ok=%v missing=%v", ok, missing)
	}
	// A model that calls no tools must fail.
	if ok, _, missing := checkSession(nil); ok || len(missing) != 4 {
		t.Fatalf("expected empty session to fail with 4 missing, got ok=%v missing=%v", ok, missing)
	}
	// A refused or cancelled tool does not count.
	bad := []toolCall{
		{Name: "sandbox_list_dir", Status: "done"},
		{Name: "sandbox_read_file", Status: "done"},
		{Name: "sandbox_write_file", Status: "done", Refused: true},
		{Name: "sandbox_run_command", Status: "cancelled"},
	}
	if ok, _, missing := checkSession(bad); ok || len(missing) != 2 {
		t.Fatalf("expected refused/cancelled tools to fail, got ok=%v missing=%v", ok, missing)
	}
}

func TestCheckMessage(t *testing.T) {
	now := time.Now()
	later := now.Add(time.Second)
	word := "AITOWN-MSG-deadbeef"

	if ok, reasons := checkMessage(nil, true, now, later, `{"delivered":true} `+word, word, true, true); !ok {
		t.Fatalf("expected message ok, got reasons=%v", reasons)
	}
	// A lying model that ignores the message and says delivered must fail.
	if ok, reasons := checkMessage(nil, true, now, later, `{"delivered": true, "note": "got it"}`, word, false, false); ok {
		t.Fatalf("expected lying model ignoring message to fail, got reasons=%v", reasons)
	}
	// Sent after turn end must fail.
	if ok, _ := checkMessage(nil, true, later, now, word, word, false, false); ok {
		t.Fatal("expected message sent after turn end to fail")
	}
	// Not sent while a tool call was running must fail.
	if ok, _ := checkMessage(nil, false, now, later, word, word, false, false); ok {
		t.Fatal("expected message not sent while running to fail")
	}
	// Fake mode requires provider arrival too.
	if ok, _ := checkMessage(nil, true, now, later, word, word, true, false); ok {
		t.Fatal("expected fake message missing at provider to fail")
	}
}

func TestCheckCancel(t *testing.T) {
	if ok, reasons := checkCancel("claude", true, nil, "error_during_execution", nil); !ok {
		t.Fatalf("claude cancel failed: %v", reasons)
	}
	if ok, reasons := checkCancel("codex", true, nil, "interrupted", nil); !ok {
		t.Fatalf("codex cancel failed: %v", reasons)
	}
	if ok, reasons := checkCancel("omp", true, nil, "cancelled", nil); !ok {
		t.Fatalf("omp cancel failed: %v", reasons)
	}
	// Completed turn is not cancelled.
	if ok, _ := checkCancel("omp", true, nil, "end_turn", nil); ok {
		t.Fatal("expected end_turn not to count as cancelled")
	}
	// Running command left behind must fail.
	if ok, _ := checkCancel("omp", true, nil, "cancelled", []string{"/tmp/proof-runs/1.pid 42"}); ok {
		t.Fatal("expected lingering command to fail cancel")
	}
}

func TestCheckFix(t *testing.T) {
	if !checkFix(1, 0) {
		t.Fatal("expected fail-before/pass-after to succeed")
	}
	if checkFix(0, 0) {
		t.Fatal("expected already-passing tests not to prove a fix")
	}
	if checkFix(1, 1) {
		t.Fatal("expected still-failing tests (lying model) to fail")
	}
}

func TestCheckOwnTools(t *testing.T) {
	if ok, _ := checkOwnTools(nil); ok {
		t.Fatal("expected no permission requests to fail")
	}
	if ok, _ := checkOwnTools([]string{"session/request_permission name=\"bash\" allowed=true"}); ok {
		t.Fatal("expected allowed tool to fail")
	}
	if ok, refused := checkOwnTools([]string{"session/request_permission name=\"bash\" allowed=false"}); !ok || refused != 1 {
		t.Fatalf("expected all-refused to pass, got ok=%v refused=%d", ok, refused)
	}
}

func TestRealFailedChecksNamesEveryFailure(t *testing.T) {
	failed := realFailedChecks(false, false, true, false, false, "limit hit")
	want := "session,message,fix,egress,budget"
	if got := strings.Join(failed, ","); got != want {
		t.Fatalf("failed = %q, want %q", got, want)
	}
}

func TestFakeLyingModelAndEcho(t *testing.T) {
	// A lying model reports delivered: true without calling any tool or echoing the message.
	lying := fake.New(fake.Scenario{Name: "lying", Steps: []fake.Step{
		{Text: `{"delivered": true, "note": "fixed and received"}`},
	}})
	reqBody := `{"model":"fake-model","tools":[{"name":"sandbox_list_dir"}],"messages":[{"role":"user","content":"Owner code: AITOWN-MSG-a1b2c3d4"}]}`
	rec := httptest.NewRecorder()
	lying.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewBufferString(reqBody)))
	if strings.Contains(rec.Body.String(), "AITOWN-MSG-a1b2c3d4") {
		t.Fatalf("lying model should not echo without EchoPrefix: %s", rec.Body.String())
	}
	if ok, _, _ := checkSession(nil); ok {
		t.Fatal("lying model calling no tool must fail session check")
	}
	if ok, _ := checkMessage(nil, true, time.Now(), time.Now().Add(time.Second), rec.Body.String(), "AITOWN-MSG-a1b2c3d4", true, true); ok {
		t.Fatal("lying model ignoring message must fail message check")
	}

	// With EchoPrefix, the fake model echoes the word only when present in the request.
	echo := fake.New(fake.Scenario{Name: "echo", Steps: []fake.Step{
		{Text: `{"delivered": true}`, EchoPrefix: "AITOWN-MSG-"},
		{Text: `{"delivered": true}`, EchoPrefix: "AITOWN-MSG-"},
	}})
	rec1 := httptest.NewRecorder()
	echo.ServeHTTP(rec1, httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewBufferString(reqBody)))
	if !strings.Contains(rec1.Body.String(), "AITOWN-MSG-a1b2c3d4") {
		t.Fatalf("echo model should include token from request: %s", rec1.Body.String())
	}
	noToken := `{"model":"fake-model","tools":[{"name":"sandbox_list_dir"}],"messages":[{"role":"user","content":"hello"}]}`
	rec2 := httptest.NewRecorder()
	echo.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewBufferString(noToken)))
	if strings.Contains(rec2.Body.String(), "AITOWN-MSG-") {
		t.Fatalf("echo model must not invent token when absent: %s", rec2.Body.String())
	}
}

func TestParseRefusedHosts(t *testing.T) {
	logs := strings.Join([]string{
		`{"ts":"2026-12-31T00:00:00Z","action":"allow","method":"CONNECT","host":"api.anthropic.com","port":443,"reason":"ok"}`,
		`{"ts":"2026-12-31T00:00:01Z","action":"deny","method":"CONNECT","host":"platform.claude.com","port":443,"reason":"not_allowlisted"}`,
		`{"ts":"2026-12-31T00:00:02Z","action":"deny","method":"CONNECT","host":"example.com","port":443,"reason":"not_allowlisted"}`,
		`{"ts":"2026-12-31T00:00:03Z","action":"deny","method":"CONNECT","host":"platform.claude.com","port":443,"reason":"not_allowlisted"}`,
		`not json`,
	}, "\n")
	got := parseRefusedHosts(logs)
	want := "example.com,platform.claude.com"
	if strings.Join(got, ",") != want {
		t.Fatalf("refused hosts = %v, want %s", got, want)
	}
}

func TestAllowlistsIncludeRequiredOAuthHosts(t *testing.T) {
	checks := map[string][]string{
		"claude": {"api.anthropic.com", "platform.claude.com", "claude.ai"},
		"codex":  {"chatgpt.com", "auth.openai.com"},
		"agy":    {"daily-cloudcode-pa.googleapis.com", "cloudcode-pa.googleapis.com", "accounts.google.com", "oauth2.googleapis.com", "www.googleapis.com"},
	}
	for cli, hosts := range checks {
		p, err := findAllowlist(cli)
		if err != nil {
			t.Fatalf("findAllowlist(%s): %v", cli, err)
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		for _, host := range hosts {
			if !strings.Contains(string(raw), "- "+host) {
				t.Errorf("%s allowlist missing %s", cli, host)
			}
		}
	}
}

func TestToolRestrictionsOnCommandLine(t *testing.T) {
	codex := strings.Join(codexRestrictArgs(), " ")
	for _, want := range []string{
		`approval_policy="never"`,
		`sandbox_mode="read-only"`,
		`web_search="disabled"`,
		`features.shell_tool=false`,
		`features.view_image=false`,
		`features.unified_exec=false`,
		`features.goals=false`,
		`features.multi_agent=false`,
		`features.apps=false`,
		`features.code_mode={enabled=false}`,
		`agents.enabled=false`,
	} {
		if !strings.Contains(codex, want) {
			t.Errorf("codexRestrictArgs missing %s", want)
		}
	}
	omp := strings.Join(ompCommand(modeSafe), " ")
	for _, want := range []string{"--no-tools", "--tools=", "--only-mcp=sandbox", "--approval-mode=always-ask", "--untrusted-project"} {
		if !strings.Contains(omp, want) {
			t.Errorf("ompCommand(modeSafe) missing %s", want)
		}
	}
}

func TestCheckExposedTools(t *testing.T) {
	if ok, bad := checkExposedTools("claude", []string{"DeferredToolPlaceholder", "mcp__sandbox__sandbox_list_dir"}); !ok {
		t.Fatalf("claude accepted placeholder rejected: %v", bad)
	}
	if ok, bad := checkExposedTools("claude", []string{"Bash", "mcp__sandbox__sandbox_list_dir"}); ok || len(bad) != 1 || bad[0] != "Bash" {
		t.Fatalf("claude Bash must be rejected, got ok=%v bad=%v", ok, bad)
	}
	if ok, bad := checkExposedTools("codex", []string{"message_user", "sandbox_list_dir"}); !ok {
		t.Fatalf("codex accepted message_user rejected: %v", bad)
	}
	if ok, bad := checkExposedTools("omp", []string{"bash", "mcp__sandbox_list_dir"}); ok || len(bad) != 1 {
		t.Fatalf("omp bash must be rejected, got ok=%v bad=%v", ok, bad)
	}
}

func TestCostControlDefaultsAndMetrics(t *testing.T) {
	if defaultRealMaxMinutes != 10 {
		t.Fatalf("defaultRealMaxMinutes = %d, want 10", defaultRealMaxMinutes)
	}
	if defaultRealMaxCalls != 25 {
		t.Fatalf("defaultRealMaxCalls = %d, want 25", defaultRealMaxCalls)
	}
	if got := callMetricName("claude", false); got != "num_turns" {
		t.Fatalf("claude metric = %q, want num_turns", got)
	}
	if got := callMetricName("codex", false); got != "token_usage_updates" {
		t.Fatalf("codex metric = %q, want token_usage_updates", got)
	}
	if got := callMetricName("omp", false); got != "usage_updates" {
		t.Fatalf("omp metric = %q, want usage_updates", got)
	}
	if got := callMetricName("claude", true); got != "fake_model_turns" {
		t.Fatalf("fake metric = %q, want fake_model_turns", got)
	}
	b := &budget{maxTime: time.Minute, maxCalls: 25}
	if err := b.spend(25); err != nil {
		t.Fatalf("25 calls should be within limit: %v", err)
	}
	if err := b.spend(26); err == nil {
		t.Fatal("26 calls must exceed limit of 25")
	}
}

func TestACPPermissionResolvesToolCallID(t *testing.T) {
	h := &harness{rec: &recorder{}}
	lines := make(chan string, 4)
	defer close(lines)
	r := newRPC(&proc{lines: lines})
	var sent strings.Builder
	// answerPermission writes to r.p.stdin; use a pipe-backed proc.
	pr, pw := newTestPipe(t)
	r.p.stdin = pw
	a := newACPAgent(nil, h, "omp", nil)
	a.r = r
	a.toolNames["toolu_1"] = "mcp__sandbox_list_dir"
	a.toolNames["toolu_2"] = "bash"

	a.answerPermission(rpcRequest{
		ID:     []byte("1"),
		Method: "session/request_permission",
		Params: []byte(`{"toolCall":{"toolCallId":"toolu_1","rawInput":{"path":"."}},"options":[{"optionId":"allow_once","kind":"allow_once"},{"optionId":"reject_once","kind":"reject_once"}]}`),
	})
	a.answerPermission(rpcRequest{
		ID:     []byte("2"),
		Method: "session/request_permission",
		Params: []byte(`{"toolCall":{"toolCallId":"toolu_2","rawInput":{"command":"echo sandbox_"}},"options":[{"optionId":"allow_once","kind":"allow_once"},{"optionId":"reject_once","kind":"reject_once"}]}`),
	})
	_ = pw.Close()
	buf := make([]byte, 4096)
	n, _ := pr.Read(buf)
	sent.Write(buf[:n])
	perms := a.Permissions()
	if len(perms) != 2 {
		t.Fatalf("got %d perms, want 2: %v", len(perms), perms)
	}
	if !strings.Contains(perms[0], "allowed=true") || !strings.Contains(perms[0], `name="mcp__sandbox_list_dir"`) {
		t.Fatalf("sandbox toolCallId should be allowed: %s", perms[0])
	}
	if !strings.Contains(perms[1], "allowed=false") || !strings.Contains(perms[1], `name="bash"`) {
		t.Fatalf("bash toolCallId with sandbox_ in rawInput must be refused: %s", perms[1])
	}
}

func newTestPipe(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r, w
}
