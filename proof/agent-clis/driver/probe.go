package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"example.com/agent-cli-proof/internal/fake"
)

// probeCmd starts every CLI once against the fake model and reports what the
// CLI exposed to the model, what it called and how the turn ended.
func probeCmd(ctx context.Context, args []string) error {
	names := positional(args)
	if len(names) == 0 {
		names = []string{"claude", "codex", "omp", "agy"}
	}
	prefix := flagValue(args, "-prefix", defaultPrefix)
	timeout := 150 * time.Second
	for _, name := range names {
		def, ok := cliDefs[name]
		if !ok {
			return fmt.Errorf("unknown cli %q", name)
		}
		if err := probeOne(ctx, prefix, def, timeout); err != nil {
			fmt.Fprintln(os.Stderr, name, "probe failed:", err)
		}
	}
	return nil
}

func probeOne(ctx context.Context, prefix string, def cliDef, timeout time.Duration) error {
	h, err := newHarness(ctx, prefix)
	if err != nil {
		return err
	}
	defer h.close(ctx)

	if err := h.sb.write(ctx, "/work/README.md", "# sample project\n"); err != nil {
		return err
	}
	sc := simpleScenario()
	if exact := os.Getenv("PROOF_PROBE_TOOL_EXACT"); exact != "" {
		sc.Steps[0].ToolExact = exact
	}
	if style := os.Getenv("PROOF_PROBE_QUOTA"); style != "" {
		sc = fake.Scenario{Name: "quota", QuotaStyle: style, Steps: []fake.Step{{Quota: true}}}
	}
	if err := h.setScenario(ctx, sc); err != nil {
		return err
	}

	r, err := h.run(ctx, def, promptText, timeout)
	if err != nil {
		return err
	}
	defer h.stopContainer(ctx, r.Container)

	debugLog := ""
	if out, _, err := r.Container.exec(ctx, nil, "sh", "-c", "cat /tmp/cc-debug.log 2>/dev/null | tail -c 8000"); err == nil {
		debugLog = out
	}

	rep := report{
		Check:   "probe",
		CLI:     def.Name,
		Version: def.Version,
		OK:      r.StartErr == nil && r.Result.Delivered && len(r.Calls) > 0,
		Detail: map[string]any{
			"interface":          def.Interface,
			"start_error":        errString(r.StartErr),
			"stop_reason":        r.Result.StopReason,
			"delivered":          r.Result.Delivered,
			"result_text":        r.Result.Text,
			"result_err":         r.Result.Err,
			"exit_code":          r.Result.ExitCode,
			"timed_out":          r.TimedOut,
			"cli_init_tools":     r.initTools(),
			"cli_tool_calls":     r.acpTools(),
			"permission_records": r.permissions(),
			"model_notes":        r.State.Notes,
			"cli_stderr":         r.stderr(),
			"cli_debug":          debugLog,
			"net_log":            r.State.Net,
			"model_requests":     r.State.Requests,
			"model_turns":        r.State.Turns,
		},
		Events: r.Events,
		Tools:  r.State.AllTools,
		Calls:  r.Calls,
	}
	if r.StartErr != nil && strings.Contains(r.StartErr.Error(), "auth") {
		rep.Notes = append(rep.Notes, "the CLI asked for a login before it would open a session")
	}
	emitReport(rep)
	return nil
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
