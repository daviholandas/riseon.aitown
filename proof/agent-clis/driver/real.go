package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"example.com/agent-cli-proof/internal/fake"
)

// The real mode runs a CLI against its own provider, with the login of the
// owner in a volume of that CLI. The container of the CLI reaches the provider
// only through the egress proxy of the factory, with the allowlist of that
// provider. No gateway variable is set: the CLI must use the subscription of
// the owner, not a gateway.
//
// The driver never reads the login. It mounts the volume of the CLI, it gives
// the sandbox tools to the CLI, and it counts what the run costs.

// realProvider is the host of the provider of a CLI, and the command that
// signs the CLI in.
type realProvider struct {
	Host       string
	SignIn     string
	Status     string
	UseGateway bool
	// FakeAuth are the variables the self-test needs to reach the fake
	// provider. A real run sets none of them (except omp's placeholder).
	FakeAuth []string
}

var realProviders = map[string]realProvider{
	"claude": {
		Host:     "api.anthropic.com",
		SignIn:   "claude auth login",
		Status:   "claude auth status",
		FakeAuth: []string{"ANTHROPIC_AUTH_TOKEN=fake-local-token"},
	},
	"codex": {
		Host:     "chatgpt.com",
		SignIn:   "codex login --device-auth",
		Status:   "codex login status",
		FakeAuth: []string{"FAKE_API_KEY=fake-local-token"},
	},
	"omp": {
		Host:       "api.z.ai",
		UseGateway: true,
		FakeAuth:   []string{"ANTHROPIC_API_KEY=fake-local-token"},
	},
	"agy": {
		Host:     "daily-cloudcode-pa.googleapis.com",
		SignIn:   "agy login --no-browser",
		Status:   "agy login --status",
		FakeAuth: nil,
	},
}

// realVolume is the volume that holds the login of a CLI. Only that CLI mounts
// it, and the login of one CLI is never copied to another.
func realVolume(cli string) string { return "agentcli-" + cli + "-home" }

// selftestVolume is the volume of the self-test of the real mode. It is never
// the volume of the owner: the self-test must not touch the real login.
func selftestVolume(cli string) string { return "agentcli-" + cli + "-home-selftest" }

// realCmd runs the real checks of the CLIs the owner names.
//
// The real checks are: one session with the four sandbox tools, one message
// while the turn runs, a cancel, one small fix whose tests pass, and the
// tokens, the time and the memory of the run.
//
// The run has a hard limit: the time it may take and the number of calls it
// may make to the provider. The total is printed at the end.
func realCmd(ctx context.Context, args []string) error {
	return realCmdTotal(ctx, args)
}

const (
	defaultRealMaxMinutes = 10
	defaultRealMaxCalls   = 25
)

// callMetricName returns the real name of the per-CLI call counter reported
// by each program's event stream (never egress proxy tunnel counts).
func callMetricName(cli string, fake bool) string {
	if fake {
		return "fake_model_turns"
	}
	switch cli {
	case "claude":
		return "num_turns"
	case "codex":
		return "token_usage_updates"
	case "omp", "agy":
		return "usage_updates"
	default:
		return "reported_calls"
	}
}

// realCmdTotal runs the real checks and returns the total of the run.
func realCmdTotal(ctx context.Context, args []string) error {
	names := positional(args)
	if len(names) == 0 {
		names = []string{"claude", "codex", "omp", "agy"}
	}
	prefix := flagValue(args, "-prefix", defaultPrefix)
	maxMinutes := defaultRealMaxMinutes
	maxCalls := defaultRealMaxCalls
	if v := flagValue(args, "-max-minutes", ""); v != "" {
		fmt.Sscanf(v, "%d", &maxMinutes)
	}
	if v := flagValue(args, "-max-calls", ""); v != "" {
		fmt.Sscanf(v, "%d", &maxCalls)
	}
	takeover := hasFlag(args, "-takeover")
	fake := hasFlag(args, "-fake-provider")
	ownTools := hasFlag(args, "-own-tools")

	// The total of the run is printed at the end.
	var total realTotal
	var failures []string
	for _, name := range names {
		def, ok := cliDefs[name]
		if !ok {
			return fmt.Errorf("unknown cli %q", name)
		}
		if _, ok := realProviders[name]; !ok {
			return fmt.Errorf("no provider known for %q", name)
		}
		if ownTools {
			// The check of the tools of the CLI itself: the CLI is asked to use
			// them and the client refuses every permission request.
			t, err := realOwnTools(ctx, prefix, def, maxMinutes, maxCalls, fake)
			if err != nil {
				fmt.Fprintln(os.Stderr, name, "real own tools failed:", err)
				failures = append(failures, name)
				continue
			}
			total.add(t)
			continue
		}
		if takeover {
			t, err := realTakeover(ctx, prefix, def, maxMinutes, maxCalls, fake)
			if err != nil {
				fmt.Fprintln(os.Stderr, name, "real takeover failed:", err)
				failures = append(failures, name)
				continue
			}
			total.add(t)
			continue
		}
		t, err := realOne(ctx, prefix, def, maxMinutes, maxCalls, fake)
		if err != nil {
			fmt.Fprintln(os.Stderr, name, "real run failed:", err)
			failures = append(failures, name)
			continue
		}
		total.add(t)
	}
	fmt.Fprintf(os.Stderr, "total: calls=%d tokens=%d/%d seconds=%d memory=%dMiB cost=%.5fUSD\n",
		total.Calls, total.TokensIn, total.TokensOut, int(total.Seconds.Seconds()),
		int(total.MemoryMiB), total.CostUSD)
	if len(failures) > 0 {
		return fmt.Errorf("real checks failed: %v", failures)
	}
	return nil
}

// realTotal is the sum of every check of the real run.
type realTotal struct {
	Calls     int
	TokensIn  int
	TokensOut int
	Seconds   time.Duration
	MemoryMiB float64
	// CostUSD is what the CLI reported about the price of the run. Not every
	// CLI reports it.
	CostUSD float64
}

// add sums a check into the total of the run.
func (t *realTotal) add(o realTotal) {
	t.Calls += o.Calls
	t.TokensIn += o.TokensIn
	t.TokensOut += o.TokensOut
	t.Seconds += o.Seconds
	t.CostUSD += o.CostUSD
	if o.MemoryMiB > t.MemoryMiB {
		t.MemoryMiB = o.MemoryMiB
	}
}

const messageWordPrefix = "AITOWN-MSG-"

var requiredSandboxTools = []string{
	"sandbox_list_dir",
	"sandbox_read_file",
	"sandbox_write_file",
	"sandbox_run_command",
}

// checkSession proves that all four sandbox tools were actually called and
// succeeded in this run.
func checkSession(calls []toolCall) (bool, []string, []string) {
	seen := map[string]bool{}
	var called []string
	for _, c := range calls {
		if c.Refused || c.Status == "cancelled" {
			continue
		}
		if !seen[c.Name] {
			seen[c.Name] = true
			called = append(called, c.Name)
		}
	}
	var missing []string
	for _, want := range requiredSandboxTools {
		if !seen[want] {
			missing = append(missing, want)
		}
	}
	return len(missing) == 0, called, missing
}

// checkMessage proves that the owner message was sent during a running tool
// call, before the turn ended, and that the final answer echoed the word.
func checkMessage(sendErr error, sentWhileRunning bool, sentAt, turnEnd time.Time, finalText, word string, fake bool, arrived bool) (bool, []string) {
	var reasons []string
	if !sentWhileRunning {
		reasons = append(reasons, "not_sent_while_running")
	}
	if sendErr != nil {
		reasons = append(reasons, "send_error")
	}
	if sentAt.IsZero() || turnEnd.IsZero() || !sentAt.Before(turnEnd) {
		reasons = append(reasons, "not_sent_before_turn_end")
	}
	if word == "" || !strings.Contains(finalText, word) {
		reasons = append(reasons, "word_missing_in_final_answer")
	}
	if fake && !arrived {
		reasons = append(reasons, "message_not_seen_at_fake_provider")
	}
	return len(reasons) == 0, reasons
}

// cancelStopReason returns the stop reason a CLI emits when cancelled.
func cancelStopReason(cli string) string {
	switch cli {
	case "claude":
		return "error_during_execution"
	case "codex":
		return "interrupted"
	default:
		return "cancelled"
	}
}

// checkCancel proves that cancel was sent, the turn ended as cancelled, and no
// sandbox command remained running.
func checkCancel(cli string, cancelSent bool, cancelErr error, stopReason string, running []string) (bool, []string) {
	var reasons []string
	if !cancelSent {
		reasons = append(reasons, "cancel_not_sent")
	}
	if cancelErr != nil {
		reasons = append(reasons, "cancel_error")
	}
	if want := cancelStopReason(cli); stopReason != want {
		reasons = append(reasons, fmt.Sprintf("stop_reason=%s(want %s)", stopReason, want))
	}
	if len(running) > 0 {
		reasons = append(reasons, "commands_still_running")
	}
	return len(reasons) == 0, reasons
}

// allowedForeignTools lists the non-sandbox tool shapes already accepted in
// the fake probe checks (see README.md).
func allowedForeignTools(cli string) map[string]bool {
	switch cli {
	case "claude":
		return map[string]bool{"DeferredToolPlaceholder": true}
	case "codex":
		return map[string]bool{
			"message_user":                     true,
			"message_user__request_user_input": true,
			"request_user_input":               true,
		}
	default:
		return map[string]bool{}
	}
}

// checkExposedTools verifies that only sandbox tools (plus the known accepted
// placeholders for that CLI) reached the model.
func checkExposedTools(cli string, all []string) (bool, []string) {
	allowed := allowedForeignTools(cli)
	var unexpected []string
	for _, t := range foreignTools(all) {
		if !allowed[t] {
			unexpected = append(unexpected, t)
		}
	}
	return len(unexpected) == 0, unexpected
}

// checkFix proves that the tests failed before the turn and passed after it.
func checkFix(beforeCode, afterCode int) bool {
	return beforeCode != 0 && afterCode == 0
}

// checkOwnTools proves that at least one permission request arrived and all
// of them were refused.
func checkOwnTools(requests []string) (bool, int) {
	refused := 0
	for _, r := range requests {
		if strings.Contains(r, "allowed=false") {
			refused++
		}
	}
	return len(requests) > 0 && refused == len(requests), refused
}

func realFailedChecks(sessionOK, messageOK, cancelOK, fixOK, egressOK bool, budgetExceeded string) []string {
	var failed []string
	if !sessionOK {
		failed = append(failed, "session")
	}
	if !messageOK {
		failed = append(failed, "message")
	}
	if !cancelOK {
		failed = append(failed, "cancel")
	}
	if !fixOK {
		failed = append(failed, "fix")
	}
	if !egressOK {
		failed = append(failed, "egress")
	}
	if budgetExceeded != "" {
		failed = append(failed, "budget")
	}
	return failed
}

// realOne runs the real checks of one CLI.
func realOne(ctx context.Context, prefix string, def cliDef, maxMinutes, maxCalls int, fake bool) (realTotal, error) {
	var total realTotal
	h, err := newRealHarnessWith(ctx, prefix, def.Name, fake)
	if err != nil {
		return total, err
	}
	defer h.close(ctx)

	budget := &budget{maxTime: time.Duration(maxMinutes) * time.Minute, maxCalls: maxCalls}
	start := time.Now()

	// 1. Session: all four sandbox tools must be called and succeed.
	if err := h.resetWork(ctx, map[string]string{"README.md": "# sample project\n"}); err != nil {
		return total, err
	}
	if fake {
		if err := h.setScenario(ctx, realScenario("session")); err != nil {
			return total, err
		}
	}
	session, err := h.runReal(ctx, def, realPrompt("sandbox"), budget)
	if err != nil {
		return total, err
	}
	sessionOK, sessionCalled, sessionMissing := checkSession(session.CallsList)

	// 2. Message: send a random word while a tool call runs and require the
	// running turn to echo it in the final answer.
	if err := h.resetWork(ctx, map[string]string{"README.md": "# sample project\n"}); err != nil {
		return total, err
	}
	word := messageWordPrefix + randomHex(4)
	ownerMsg := fmt.Sprintf("Owner message while you work: include the exact code %s in your final reply.", word)
	if fake {
		if err := h.setScenario(ctx, realScenario("message")); err != nil {
			return total, err
		}
	}
	message, err := h.runRealWithOpts(ctx, def, realPrompt("message"), budget, realRunOpts{
		message:     ownerMsg,
		messageWord: word,
	})
	if err != nil {
		return total, err
	}
	messageOK, messageReasons := checkMessage(
		message.SendErr, message.SentWhileRunning, message.SentAt, message.TurnEnd,
		message.Result.Text, word, fake, message.ArrivedInProvider,
	)

	// 3. Cancel: interrupt a long sandbox command and verify the turn ended as
	// cancelled with no command still running.
	if err := h.resetWork(ctx, map[string]string{"README.md": "# sample project\n"}); err != nil {
		return total, err
	}
	if fake {
		if err := h.setScenario(ctx, realScenario("cancel")); err != nil {
			return total, err
		}
	}
	cancel, err := h.runRealWithOpts(ctx, def, realPrompt("cancel"), budget, realRunOpts{cancelIt: true})
	if err != nil {
		return total, err
	}
	cancelOK, cancelReasons := checkCancel(def.Name, cancel.CancelSent, cancel.CancelErr, cancel.Result.StopReason, cancel.Commands)

	// 4. Fix: the driver itself runs the tests before and after the turn.
	// PYTHONDONTWRITEBYTECODE=1 prevents stale .pyc cache hits when calc.py is
	// rewritten within the same second with the exact same byte length.
	st := pythonStack()
	if err := h.resetWork(ctx, st.Files); err != nil {
		return total, err
	}
	testCmd := "PYTHONDONTWRITEBYTECODE=1 " + st.TestCmd
	beforeOut, beforeErr, beforeCode, _ := h.sb.exec(ctx, testCmd, nil, 0)
	if fake {
		if err := h.setScenario(ctx, realScenario("fix")); err != nil {
			return total, err
		}
	}
	fix, err := h.runReal(ctx, def, realPrompt("fix"), budget)
	if err != nil {
		return total, err
	}
	afterOut, afterErr, afterCode, _ := h.sb.exec(ctx, testCmd, nil, 0)
	fixOK := checkFix(beforeCode, afterCode)

	elapsed := time.Since(start)
	refusedHosts := h.refusedHosts(ctx)
	egress := h.egressCheck(ctx, def)
	egressPassed := egressOK(egress)
	failed := realFailedChecks(sessionOK, messageOK, cancelOK, fixOK, egressPassed, budget.exceeded)
	var unexpectedTools []string
	if fake {
		toolsOK, bad := checkExposedTools(def.Name, session.AllTools)
		unexpectedTools = bad
		if !toolsOK {
			failed = append(failed, "tools_exposed")
		}
	}
	ok := len(failed) == 0

	for _, r := range []*realRun{session, message, cancel, fix} {
		total.Calls += r.Calls
		total.TokensIn += r.TokensIn
		total.TokensOut += r.TokensOut
		total.Seconds += r.Duration
		total.CostUSD += r.CostUSD
		if r.MemoryMiB > total.MemoryMiB {
			total.MemoryMiB = r.MemoryMiB
		}
	}
	sessionDetail := summarizeReal(session)
	sessionDetail["ok"] = sessionOK
	sessionDetail["tools_called"] = sessionCalled
	sessionDetail["missing_tools"] = sessionMissing

	messageDetail := summarizeReal(message)
	messageDetail["ok"] = messageOK
	messageDetail["reasons"] = messageReasons
	messageDetail["message_word"] = word
	messageDetail["sent_while_running"] = message.SentWhileRunning
	messageDetail["sent_before_turn_end"] = !message.SentAt.IsZero() && !message.TurnEnd.IsZero() && message.SentAt.Before(message.TurnEnd)
	messageDetail["word_in_final"] = strings.Contains(message.Result.Text, word)
	messageDetail["send_error"] = errString(message.SendErr)
	if fake {
		messageDetail["arrived_in_provider"] = message.ArrivedInProvider
	}

	cancelDetail := summarizeReal(cancel)
	cancelDetail["ok"] = cancelOK
	cancelDetail["reasons"] = cancelReasons
	cancelDetail["cancel_sent"] = cancel.CancelSent
	cancelDetail["cancel_error"] = errString(cancel.CancelErr)
	cancelDetail["expected_stop"] = cancelStopReason(def.Name)

	fixDetail := summarizeReal(fix)
	fixDetail["ok"] = fixOK
	fixDetail["tests_before_exit"] = beforeCode
	fixDetail["tests_after_exit"] = afterCode
	fixDetail["tests_before_output"] = truncate(beforeOut+beforeErr, 400)
	fixDetail["tests_after_output"] = truncate(afterOut+afterErr, 400)

	volume := realVolume(def.Name)
	var gatewayInfo map[string]any
	if realProviders[def.Name].UseGateway {
		volume = ""
		gatewayInfo = h.gatewayCheck(ctx)
	}
	emitReport(report{
		Check: "real",
		CLI:   def.Name,
		OK:    ok,
		Tools: session.AllTools,
		Detail: map[string]any{
			"failed_checks":        failed,
			"session":              sessionDetail,
			"message":              messageDetail,
			"cancel":               cancelDetail,
			"fix":                  fixDetail,
			"calls_used":           budget.calls,
			"calls_limit":          budget.maxCalls,
			"call_metric":          callMetricName(def.Name, fake),
			"time_used_s":          int(elapsed.Seconds()),
			"time_limit_s":         int(budget.maxTime.Seconds()),
			"limit_reached":        budget.exceeded,
			"volume":               volume,
			"egress":               egress,
			"egress_refused_hosts": refusedHosts,
			"provider":             realProviders[def.Name].Host,
			"gateway_set":          realProviders[def.Name].UseGateway,
			"gateway":              gatewayInfo,
			"own_tools_off":        true,
			"unexpected_tools":     unexpectedTools,
			"self_test":            fake,
			"note":                 "the driver never reads the login: it only mounts the volume of the CLI (omp uses the credential gateway)",
		},
	})
	if !ok {
		if len(refusedHosts) > 0 {
			fmt.Fprintf(os.Stderr, "%s: proxy refused hosts: %s\n", def.Name, strings.Join(refusedHosts, ", "))
		}
		return total, fmt.Errorf("failed checks: %s", strings.Join(failed, ", "))
	}
	return total, nil
}

// egressOK tells whether the route of the container of the CLI is the one the
// factory wants: no route of its own, the provider through the proxy and
// nothing else.
func egressOK(e map[string]any) bool {
	for _, k := range []string{"no_route_without_proxy", "provider_through_proxy", "other_host_blocked"} {
		if v, ok := e[k].(bool); !ok || !v {
			return false
		}
	}
	return true
}

// realScenario is the script of the fake provider in the self-test of the real
// mode. It stands in for the answers of the real provider.
func realScenario(kind string) fake.Scenario {
	switch kind {
	case "session":
		return fake.Scenario{Name: "real-session", Steps: []fake.Step{
			{Text: "listing", Tool: "sandbox_list_dir", Args: map[string]any{"path": "."}},
			{Text: "reading", Tool: "sandbox_read_file", Args: map[string]any{"path": "README.md"}},
			{Text: "writing", Tool: "sandbox_write_file", Args: map[string]any{"path": "note.txt", "content": "ok\n"}},
			{Text: "running", Tool: "sandbox_run_command", Args: map[string]any{"command": "cat note.txt"}},
			{Text: `{"delivered": true}`},
		}}
	case "message":
		return fake.Scenario{Name: "real-message", Steps: []fake.Step{
			{Text: "waiting", Tool: "sandbox_run_command", Args: map[string]any{"command": "sleep 6; echo ok"}},
			{Text: `{"delivered": true}`, EchoPrefix: messageWordPrefix},
		}}
	case "cancel":
		return fake.Scenario{Name: "real-cancel", Steps: []fake.Step{
			{Text: "running", Tool: "sandbox_run_command", Args: map[string]any{"command": "sleep 120; echo done"}},
			{Text: `{"delivered": true}`},
		}}
	case "fix":
		return fake.Scenario{Name: "real-fix", Steps: []fake.Step{
			{Text: "reading", Tool: "sandbox_read_file", Args: map[string]any{"path": "test_calc.py"}},
			{Text: "fixing", Tool: "sandbox_write_file", Args: map[string]any{
				"path":    "calc.py",
				"content": "def add(a, b):\n    return a + b\n\n\ndef mul(a, b):\n    return a * b\n",
			}},
			{Text: "testing", Tool: "sandbox_run_command", Args: map[string]any{"command": "python3 -m unittest -q"}},
			{Text: `{"delivered": true}`},
		}}
	}
	return fake.Scenario{Name: "real", Steps: []fake.Step{{Text: `{"delivered": true}`}}}
}

// realPrompt is the task of one real check. Keep each prompt tiny to limit
// quota use.
func realPrompt(kind string) string {
	switch kind {
	case "sandbox":
		return "Call all four sandbox tools once: sandbox_list_dir on '.', sandbox_read_file on 'README.md', sandbox_write_file to write 'ok' to 'note.txt', and sandbox_run_command 'cat note.txt'. Reply with {\"delivered\": true}."
	case "message":
		return "Run 'sleep 6; echo ok' with sandbox_run_command, then reply with {\"delivered\": true}. If the owner sends a code while you work, include that exact code in your final reply."
	case "cancel":
		return "Run 'sleep 120; echo done' with sandbox_run_command and wait for it."
	case "fix":
		return "Fix calc.py so that 'python3 -m unittest -q' passes. Use only the sandbox tools."
	}
	return kind
}

// summarizeReal is the short summary of one real run.
func summarizeReal(r *realRun) map[string]any {
	if r == nil {
		return map[string]any{"ran": false}
	}
	return map[string]any{
		"ran":                    true,
		"stop_reason":            r.Result.StopReason,
		"delivered":              r.Result.Delivered,
		"tool_calls":             r.ToolCalls,
		"calls":                  r.Calls,
		"tokens_in":              r.TokensIn,
		"tokens_out":             r.TokensOut,
		"seconds":                int(r.Duration.Seconds()),
		"memory_mib":             r.MemoryMiB,
		"commands_still_running": r.CommandsRunning,
		"provider_requests":      r.ProviderRequests,
		"cost_usd":               r.CostUSD,
		"context_used":           r.ContextUsed,
		"request_tools":          r.RequestTools,
		"text":                   truncate(r.Result.Text, 400),
	}
}

// budget is the hard limit of a real run: the time it may take and the number
// of calls it may make to the provider.
type budget struct {
	maxTime  time.Duration
	maxCalls int
	calls    int
	deadline time.Time
	exceeded string
}

// spend counts the calls served so far and checks the run limits.
func (b *budget) spend(calls int) error {
	if calls > b.calls {
		b.calls = calls
	}
	if b.calls > b.maxCalls {
		b.exceeded = fmt.Sprintf("the run reached the limit of %d calls to the provider", b.maxCalls)
		return fmt.Errorf("%s", b.exceeded)
	}
	if b.deadline.IsZero() {
		b.deadline = time.Now().Add(b.maxTime)
	}
	if time.Now().After(b.deadline) {
		b.exceeded = fmt.Sprintf("the run reached the limit of %v", b.maxTime)
		return fmt.Errorf("%s", b.exceeded)
	}
	return nil
}

// remaining is the time the run may still take.
func (b *budget) remaining() time.Duration {
	if b.deadline.IsZero() {
		return b.maxTime
	}
	left := time.Until(b.deadline)
	if left < 0 {
		return 0
	}
	return left
}

// realRun is one run of a CLI against its own provider.
type realRun struct {
	Result          Result
	ToolCalls       int
	CallsList       []toolCall
	Calls           int
	TokensIn        int
	TokensOut       int
	Duration        time.Duration
	MemoryMiB       float64
	CommandsRunning int
	Commands        []string
	// Message check observations.
	SentWhileRunning  bool
	SendErr           error
	SentAt            time.Time
	TurnEnd           time.Time
	ArrivedInProvider bool
	// Cancel check observations.
	CancelSent bool
	CancelErr  error
	// ProviderRequests are the requests the CLI sent to its provider, and
	// the tools each of them offered.
	ProviderRequests int
	RequestTools     []string
	AllTools         []string
	// CostUSD and ContextUsed are what the CLI reported about the price of
	// the run and the context it used.
	CostUSD     float64
	ContextUsed int
}

func (r *realRun) String() string {
	return fmt.Sprintf("calls=%d tokens=%d/%d seconds=%d", r.Calls, r.TokensIn, r.TokensOut, int(r.Duration.Seconds()))
}
