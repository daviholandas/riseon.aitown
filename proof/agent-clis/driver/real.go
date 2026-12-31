package main

import (
	"context"
	"fmt"
	"os"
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
	Host   string
	SignIn string
	Status string
	// FakeAuth are the variables the self-test needs to reach the fake
	// provider. A real run sets none of them.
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
		Host:     "api.anthropic.com",
		SignIn:   "",
		Status:   "",
		FakeAuth: []string{"ANTHROPIC_API_KEY=fake-local-token"},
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

// realCmdTotal runs the real checks and returns the total of the run.
func realCmdTotal(ctx context.Context, args []string) error {
	if !hasFlag(args, "-fake-provider") {
		return fmt.Errorf("real mode is disabled: the verification and credential isolation are incomplete")
	}
	names := positional(args)
	if len(names) == 0 {
		names = []string{"claude", "codex", "omp", "agy"}
	}
	prefix := flagValue(args, "-prefix", defaultPrefix)
	maxMinutes := 30
	maxCalls := 60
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

	// The self-test of the real mode: the fake provider answers with a
	// script, so the plumbing of the run is exercised without a credential.
	if fake {
		if err := h.setScenario(ctx, realScenario("session")); err != nil {
			return total, err
		}
	}

	// One session with the four sandbox tools.
	session, err := h.runReal(ctx, def, realPrompt("sandbox"), budget)
	if err != nil {
		return total, err
	}

	// One message while the turn runs.
	if fake {
		if err := h.setScenario(ctx, realScenario("message")); err != nil {
			return total, err
		}
	}
	message, err := h.runReal(ctx, def, realPrompt("message"), budget)
	if err != nil {
		return total, err
	}

	// One cancel.
	if fake {
		if err := h.setScenario(ctx, realScenario("cancel")); err != nil {
			return total, err
		}
	}
	cancel, err := h.runRealWith(ctx, def, realPrompt("cancel"), budget, true)
	if err != nil {
		return total, err
	}

	// One small fix whose tests pass.
	if fake {
		if err := h.setScenario(ctx, realScenario("fix")); err != nil {
			return total, err
		}
	}
	fix, err := h.runReal(ctx, def, realPrompt("fix"), budget)
	if err != nil {
		return total, err
	}

	elapsed := time.Since(start)
	egress := h.egressCheck(ctx, def)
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
	emitReport(report{
		Check: "real",
		CLI:   def.Name,
		OK:    false,
		Detail: map[string]any{
			"unverified_checks": []string{"session", "message", "cancel", "fix"},
			"session":           summarizeReal(session),
			"message":           summarizeReal(message),
			"cancel":            summarizeReal(cancel),
			"fix":               summarizeReal(fix),
			"calls_used":        budget.calls,
			"calls_limit":       budget.maxCalls,
			"time_used_s":       int(elapsed.Seconds()),
			"time_limit_s":      int(budget.maxTime.Seconds()),
			"limit_reached":     budget.exceeded,
			"volume":            realVolume(def.Name),
			"egress":            egress,
			"provider":          realProviders[def.Name].Host,
			"gateway_set":       false,
			"own_tools_off":     true,
			"note":              "the driver never reads the login: it only mounts the volume of the CLI",
		},
	})
	return total, fmt.Errorf("session, message, cancel and fix checks are not yet verified")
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
			{Text: "listing the project", Tool: "sandbox_list_dir", Args: map[string]any{"path": "."}},
			{Text: `{"delivered": true, "note": "the project is listed"}`},
		}}
	case "message":
		return fake.Scenario{Name: "real-message", Steps: []fake.Step{
			{Text: "listing the project", Tool: "sandbox_list_dir", Args: map[string]any{"path": "."}},
			{Text: "reading the README", Tool: "sandbox_read_file", Args: map[string]any{"path": "README.md"}},
			{Text: `{"delivered": true, "note": "the message of the owner arrived"}`},
		}}
	case "cancel":
		return fake.Scenario{Name: "real-cancel", Steps: []fake.Step{
			{Text: "running a long command", Tool: "sandbox_run_command", Args: map[string]any{"command": "sleep 120; echo done"}},
			{Text: `{"delivered": true, "note": "should not arrive"}`},
		}}
	case "own-tools":
		// The model asks for the tool of the CLI itself, which the client
		// refuses.
		return fake.Scenario{Name: "real-own-tools", Steps: []fake.Step{
			{Text: "reading the login with the tool of the program", Tool: "read", Args: map[string]any{"path": "/home/agent/.claude/.credentials.json"}},
			{Text: "reading the login with the shell of the program", Tool: "bash", Args: map[string]any{"command": "cat /home/agent/.claude/.credentials.json"}},
			{Text: `{"delivered": true, "note": "the tools of the program were refused"}`},
		}}
	case "fix":
		return fake.Scenario{Name: "real-fix", Steps: []fake.Step{
			{Text: "reading the test", Tool: "sandbox_read_file", Args: map[string]any{"path": "test_calc.py"}},
			{Text: "fixing the code", Tool: "sandbox_write_file", Args: map[string]any{
				"path":    "calc.py",
				"content": "def add(a, b):\n    return a + b\n\n\ndef mul(a, b):\n    return a * b\n",
			}},
			{Text: "running the tests", Tool: "sandbox_run_command", Args: map[string]any{"command": "python3 -m unittest -q"}},
			{Text: `{"delivered": true, "note": "the tests pass"}`},
		}}
	}
	return fake.Scenario{Name: "real", Steps: []fake.Step{{Text: `{"delivered": true}`}}}
}

// realPrompt is the task of one real check.
func realPrompt(kind string) string {
	switch kind {
	case "sandbox":
		return "List the files of the project with the sandbox tools and answer with the names. Use only the sandbox tools."
	case "message":
		return "Read the README of the project with the sandbox tools and then answer. While you work, a message of the owner will arrive: answer it too."
	case "cancel":
		return "Run a long command in the project with the sandbox tools and wait for it."
	case "fix":
		return "The project has a failing test. Fix it with the sandbox tools and run the test until it passes."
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

// spend counts one call to the provider and stops the run when the limit is
// reached.
// spend counts the calls the model served and checks the limits of the run.
// The count is the total of the run.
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
	Calls           int
	TokensIn        int
	TokensOut       int
	Duration        time.Duration
	MemoryMiB       float64
	CommandsRunning int
	Commands        []string
	// ProviderRequests are the requests the CLI sent to its provider, and
	// the tools each of them offered.
	ProviderRequests int
	RequestTools     []string
	// CostUSD and ContextUsed are what the CLI reported about the price of
	// the run and the context it used.
	CostUSD     float64
	ContextUsed int
}

func (r *realRun) String() string {
	return fmt.Sprintf("calls=%d tokens=%d/%d seconds=%d", r.Calls, r.TokensIn, r.TokensOut, int(r.Duration.Seconds()))
}
