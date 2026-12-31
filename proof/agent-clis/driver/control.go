package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"example.com/agent-cli-proof/internal/fake"
)

// controlCmd proves the three things the factory needs from a CLI while it
// works: a message can be sent to it, it can be cancelled, and the factory
// notices when it ends.
func controlCmd(ctx context.Context, args []string) error {
	names := positional(args)
	if len(names) == 0 {
		names = []string{"claude", "codex", "omp", "agy"}
	}
	prefix := flagValue(args, "-prefix", defaultPrefix)
	for _, name := range names {
		def, ok := cliDefs[name]
		if !ok {
			return fmt.Errorf("unknown cli %q", name)
		}
		if err := controlOne(ctx, prefix, def); err != nil {
			fmt.Fprintln(os.Stderr, name, "control failed:", err)
		}
	}
	return nil
}

func controlOne(ctx context.Context, prefix string, def cliDef) error {
	h, err := newHarness(ctx, prefix)
	if err != nil {
		return err
	}
	defer h.close(ctx)
	if err := h.sb.write(ctx, "/work/README.md", "# sample project\n"); err != nil {
		return err
	}

	// The model never answers, so the CLI stays busy while the factory sends a
	// message and then cancels the run.
	if err := h.setScenario(ctx, fake.Scenario{Name: "busy", Steps: []fake.Step{{Hang: 5 * time.Minute}}}); err != nil {
		return err
	}
	c, err := h.startCLI(ctx, def)
	if err != nil {
		return err
	}
	defer h.stopContainer(ctx, c)
	agent := def.New(c, h)
	startErr := agent.Start(ctx, promptText)
	if startErr != nil {
		emitReport(report{
			Check: "control", CLI: def.Name, Version: def.Version, OK: false,
			Detail: map[string]any{"start_error": startErr.Error(), "message_sent": false, "cancelled": false},
		})
		return nil
	}
	time.Sleep(3 * time.Second)

	sendErr := agent.Send(ctx, "Please also update the README when you are done.")
	time.Sleep(2 * time.Second)
	cancelErr := agent.Cancel(ctx)

	// The factory waits for the end of the run on its own.
	ended := false
	if w, ok := agent.(waitable); ok {
		select {
		case <-w.Done():
			ended = true
		case <-time.After(90 * time.Second):
		}
	}
	res := agent.Result()
	events := h.rec.snapshotEvents()

	sawCancel := false
	sawMessage := false
	queued := ""
	turnEnded := false
	for _, ev := range events {
		if ev.Kind == EvTurnEnd {
			turnEnded = true
		}
		raw := ev.Raw
		if strings.Contains(raw, "interrupt") || strings.Contains(raw, "cancel") {
			sawCancel = true
		}
		if strings.Contains(raw, "still_queued") {
			sawMessage = true
			queued = raw
		}
		if strings.Contains(raw, "README when you are done") {
			sawMessage = true
		}
	}
	if r, ok := agent.(messageReporter); ok {
		sawMessage = r.LastMessage() != ""
	}
	if r, ok := agent.(receiptReporter); ok {
		queued = r.InterruptReceipt()
	}
	emitReport(report{
		Check: "control", CLI: def.Name, Version: def.Version,
		OK: sendErr == nil && cancelErr == nil && (ended || turnEnded),
		Detail: map[string]any{
			"message_sent":         sendErr == nil,
			"message_seen":         sawMessage,
			"message_evidence":     queued,
			"cancel_accepted":      cancelErr == nil,
			"cancel_in_stream":     sawCancel,
			"run_ended":            ended,
			"turn_ended":           turnEnded,
			"stop_reason":          res.StopReason,
			"delivered":            res.Delivered,
			"exit_code":            res.ExitCode,
			"result_err":           res.Err,
			"events":               len(events),
			"model_requests":       0,
			"interface_note":       def.Interface,
			"cancel_contract":      "the factory asked the CLI to stop the turn it was running",
			"message_contract":     "the factory sent a message to the CLI while the turn was running",
			"events_are_untrusted": "messages from the owner are the only instructions accepted during a run",
		},
		Events: events,
	})
	return nil
}
