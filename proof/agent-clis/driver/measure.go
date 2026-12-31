package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"example.com/agent-cli-proof/internal/fake"
)

// measureCmd records the start time and the memory of every CLI, at rest and
// while it works.
func measureCmd(ctx context.Context, args []string) error {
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
		if err := measureOne(ctx, prefix, def); err != nil {
			fmt.Fprintln(os.Stderr, name, "measure failed:", err)
		}
	}
	return nil
}

func measureOne(ctx context.Context, prefix string, def cliDef) error {
	h, err := newHarness(ctx, prefix)
	if err != nil {
		return err
	}
	defer h.close(ctx)
	if err := h.sb.write(ctx, "/work/README.md", "# sample project\n"); err != nil {
		return err
	}

	detail := map[string]any{"interface": def.Interface}

	// At rest: the model never answers, the CLI waits.
	if err := h.setScenario(ctx, fake.Scenario{Name: "rest", Steps: []fake.Step{{Hang: 5 * time.Minute}}}); err != nil {
		return err
	}
	c, err := h.startCLI(ctx, def, modeSafe)
	if err != nil {
		return err
	}
	containerStart := time.Now()
	agent := def.New(c, h, modeSafe)
	ready, startErr := readyTime(ctx, agent, promptText)
	if startErr != nil {
		detail["start_error"] = startErr.Error()
	}
	detail["container_start_ms"] = time.Since(containerStart).Milliseconds()
	detail["ready_ms"] = ready.Milliseconds()
	time.Sleep(4 * time.Second)
	if mem, err := h.memUsage(ctx, c.name); err == nil {
		detail["rest_mib"] = mem
	} else {
		detail["rest_mib_error"] = err.Error()
	}
	_ = agent.Cancel(ctx)
	h.stopContainer(ctx, c)

	// Working: a long command in the sandbox while the CLI waits for it.
	if startErr == nil {
		if err := h.setScenario(ctx, fake.Scenario{Name: "work", Steps: []fake.Step{
			{Text: "running a long command", Tool: "sandbox_run_command", Args: map[string]any{"command": "sleep 12; echo done"}},
			{Text: `{"delivered": true, "note": "measured"}`},
		}}); err != nil {
			return err
		}
		c2, err := h.startCLI(ctx, def, modeSafe)
		if err != nil {
			return err
		}
		agent2 := def.New(c2, h, modeSafe)
		if err := agent2.Start(ctx, promptText); err != nil {
			detail["work_start_error"] = err.Error()
		} else {
			peak := 0.0
			deadline := time.Now().Add(20 * time.Second)
			for time.Now().Before(deadline) {
				if mem, err := h.memUsage(ctx, c2.name); err == nil && mem > peak {
					peak = mem
				}
				if len(h.tools.snapshot()) > 0 && peak > 0 {
					// keep sampling while the command runs
				}
				time.Sleep(500 * time.Millisecond)
			}
			detail["working_peak_mib"] = peak
		}
		h.stopContainer(ctx, c2)
	} else {
		detail["working_peak_mib"] = nil
		detail["working_note"] = "not measured: the CLI did not open a session"
	}

	emitReport(report{
		Check:   "measure",
		CLI:     def.Name,
		Version: def.Version,
		OK:      startErr == nil,
		Detail:  detail,
	})
	return nil
}

// readyTime measures how long the CLI takes from the first command to the
// moment it is ready to work: the handshake is done and the first event came.
func readyTime(ctx context.Context, a Agent, prompt string) (time.Duration, error) {
	start := time.Now()
	type outcome struct {
		err error
	}
	done := make(chan outcome, 1)
	go func() { done <- outcome{a.Start(ctx, prompt)} }()

	first := make(chan struct{})
	go func() {
		for range a.Events() {
			select {
			case first <- struct{}{}:
			default:
			}
		}
	}()

	var err error
	select {
	case o := <-done:
		err = o.err
	case <-time.After(120 * time.Second):
		err = fmt.Errorf("start did not return")
	}
	if err != nil {
		return time.Since(start), err
	}
	select {
	case <-first:
	case <-time.After(60 * time.Second):
	}
	return time.Since(start), nil
}

// memUsage reads the memory of a container in MiB.
func (h *harness) memUsage(ctx context.Context, name string) (float64, error) {
	out, errOut, err := h.d.run(ctx, nil, "stats", "--no-stream", "--format", "{{.MemUsage}}", name)
	if err != nil {
		return 0, fmt.Errorf("%v: %s", err, strings.TrimSpace(errOut))
	}
	field := strings.TrimSpace(strings.SplitN(strings.TrimSpace(out), "/", 2)[0])
	return parseSize(field)
}

func parseSize(s string) (float64, error) {
	units := []struct {
		suffix string
		factor float64
	}{{"GiB", 1024}, {"MiB", 1}, {"KiB", 1.0 / 1024}, {"GB", 1000 * 1000 * 1000 / (1024 * 1024)}, {"MB", 1000 * 1000 / (1024 * 1024)}, {"B", 1.0 / (1024 * 1024)}}
	for _, u := range units {
		if strings.HasSuffix(s, u.suffix) {
			v, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(s, u.suffix)), 64)
			if err != nil {
				return 0, err
			}
			return v * u.factor, nil
		}
	}
	return 0, fmt.Errorf("unknown size %q", s)
}
