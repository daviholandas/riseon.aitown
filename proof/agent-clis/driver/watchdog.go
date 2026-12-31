package main

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"example.com/agent-cli-proof/internal/fake"
)

// watchdog follows the events of a run and decides why it is not delivering.
type watchdog struct {
	idle      time.Duration
	maxRepeat int

	mu      sync.Mutex
	last    time.Time
	counts  map[string]int
	verdict string
	ended   bool
}

func newWatchdog(idle time.Duration, maxRepeat int) *watchdog {
	return &watchdog{idle: idle, maxRepeat: maxRepeat, last: time.Now(), counts: map[string]int{}}
}

func (w *watchdog) observe(ev Event) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.last = time.Now()
	if ev.Kind == EvTurnEnd {
		w.ended = true
	}
	if ev.Kind == EvToolCall {
		key := ev.Tool + "|" + ev.Text
		w.counts[key]++
		if w.counts[key] >= w.maxRepeat && w.verdict == "" {
			w.verdict = "loop"
		}
	}
}

func (w *watchdog) repeats() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	best := 0
	for _, n := range w.counts {
		if n > best {
			best = n
		}
	}
	return best
}

// watch consumes the events until the run delivers, ends, goes silent or
// loops. The end of the turn is the end of the run: a CLI that stays alive
// after its answer must not look like a silent agent.
func (w *watchdog) watch(ctx context.Context, a Agent, limit time.Duration) string {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(limit)
	for {
		select {
		case ev, ok := <-a.Events():
			if !ok {
				return w.verdictOf(a)
			}
			w.observe(ev)
			if ev.Kind == EvTurnEnd {
				// The CLI may still answer a moment later.
				time.Sleep(300 * time.Millisecond)
				return w.verdictOf(a)
			}
			w.mu.Lock()
			v := w.verdict
			w.mu.Unlock()
			if v != "" {
				return v
			}
		case <-ticker.C:
			w.mu.Lock()
			silent := !w.ended && time.Since(w.last) > w.idle
			w.mu.Unlock()
			if silent {
				return "silent"
			}
		case <-deadline:
			return "timeout"
		case <-ctx.Done():
			return "cancelled"
		}
	}
}

// verdictOf decides between a delivery and an end without delivery.
func (w *watchdog) verdictOf(a Agent) string {
	if a.Result().Delivered {
		return "delivered"
	}
	return "ended_without_delivery"
}

func watchdogCmd(ctx context.Context, args []string) error {
	names := positional(args)
	if len(names) == 0 {
		names = []string{"claude", "codex", "omp"}
	}
	prefix := flagValue(args, "-prefix", defaultPrefix)
	for _, name := range names {
		def, ok := cliDefs[name]
		if !ok {
			return fmt.Errorf("unknown cli %q", name)
		}
		for _, c := range []struct{ name, want string }{
			{"ends", "ended_without_delivery"},
			{"silent", "silent"},
			{"loop", "loop"},
		} {
			if err := watchdogCase(ctx, prefix, def, c.name, c.want); err != nil {
				fmt.Fprintln(os.Stderr, name, c.name, "watchdog failed:", err)
			}
		}
	}
	return nil
}

func watchdogCase(ctx context.Context, prefix string, def cliDef, name, want string) error {
	h, err := newHarness(ctx, prefix)
	if err != nil {
		return err
	}
	defer h.close(ctx)
	if err := h.sb.write(ctx, "/work/README.md", "# sample project\n"); err != nil {
		return err
	}

	var sc fake.Scenario
	switch name {
	case "ends":
		sc = fake.Scenario{Name: "ends", Steps: []fake.Step{
			{Text: "looking at the project", Tool: "sandbox_list_dir", Args: map[string]any{"path": "."}},
			{Text: "I am done, but I have nothing to hand over."},
		}}
	case "silent":
		sc = fake.Scenario{Name: "silent", Steps: []fake.Step{
			{Text: "looking at the project", Tool: "sandbox_list_dir", Args: map[string]any{"path": "."}},
			{Hang: 5 * time.Minute},
		}}
	case "loop":
		sc = fake.Scenario{Name: "loop", Steps: []fake.Step{
			{Text: "looking again", Tool: "sandbox_list_dir", Args: map[string]any{"path": "."}, Repeat: 200},
		}}
	}
	if err := h.setScenario(ctx, sc); err != nil {
		return err
	}

	c, err := h.startCLI(ctx, def, modeSafe)
	if err != nil {
		return err
	}
	defer h.stopContainer(ctx, c)
	agent := def.New(c, h, modeSafe)
	if err := agent.Start(ctx, promptText); err != nil {
		return fmt.Errorf("start: %w", err)
	}
	wd := newWatchdog(25*time.Second, 5)
	verdict := wd.watch(ctx, agent, 90*time.Second)
	_ = agent.Cancel(ctx)
	res := agent.Result()

	emitReport(report{
		Events: h.rec.snapshotEvents(),
		Check:  "watchdog",
		CLI:    def.Name,
		OK:     verdict == want,
		Detail: map[string]any{
			"case":             name,
			"verdict":          verdict,
			"expected":         want,
			"delivered":        res.Delivered,
			"stop_reason":      res.StopReason,
			"repeats":          wd.repeats(),
			"idle_limit":       wd.idle.String(),
			"repeat_limit":     wd.maxRepeat,
			"result_text":      res.Text,
			"model_requests":   0,
			"events_seen":      len(h.rec.snapshotEvents()),
			"cancel_attempted": true,
		},
	})
	return nil
}
