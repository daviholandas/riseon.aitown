package main

import (
	"context"
	"fmt"
	"time"

	"example.com/agent-cli-proof/internal/fake"
)

// agentRun is one start-to-result cycle of a CLI.
type agentRun struct {
	Def       cliDef
	Container *container
	Agent     Agent
	Result    Result
	Events    []Event
	State     fake.State
	Calls     []toolCall
	StartErr  error
	TimedOut  bool
}

type waitable interface{ Done() <-chan struct{} }

type initReporter interface{ InitTools() []string }

type permissionReporter interface{ Permissions() []string }

type toolReporter interface{ Tools() []string }

type stderrReporter interface{ Stderr() string }

type messageReporter interface{ LastMessage() string }

type receiptReporter interface{ InterruptReceipt() string }

type usageReporter interface{ Usage() (int, int, int) }

type costReporter interface{ Cost() (float64, int) }

// run starts a CLI, sends the prompt and waits for the turn to end.
func (h *harness) run(ctx context.Context, def cliDef, prompt string, timeout time.Duration) (*agentRun, error) {
	return h.runWith(ctx, def, prompt, timeout, modeSafe)
}

// runWith starts a CLI and runs one turn. With ownTools the tools of the CLI
// itself are on: the positive control of the canary needs that.
func (h *harness) runWith(ctx context.Context, def cliDef, prompt string, timeout time.Duration, mode string) (*agentRun, error) {
	c, err := h.startCLI(ctx, def, mode)
	if err != nil {
		return nil, err
	}
	agent := def.New(c, h, mode)
	r := &agentRun{Def: def, Container: c, Agent: agent}
	r.StartErr = agent.Start(ctx, prompt)
	if r.StartErr != nil {
		r.Result = agent.Result()
		r.Events = h.rec.snapshotEvents()
		if st, err := h.state(ctx); err == nil {
			r.State = st
		}
		return r, nil
	}
	done := make(chan struct{})
	go func() {
		if w, ok := agent.(waitable); ok {
			<-w.Done()
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		r.TimedOut = true
	}
	r.Result = agent.Result()
	r.Events = h.rec.snapshotEvents()
	if st, err := h.state(ctx); err == nil {
		r.State = st
	}
	r.Calls = h.tools.snapshot()
	return r, nil
}

func (r *agentRun) stderr() string {
	if v, ok := r.Agent.(stderrReporter); ok {
		return v.Stderr()
	}
	return ""
}

func (r *agentRun) initTools() []string {
	if v, ok := r.Agent.(initReporter); ok {
		return v.InitTools()
	}
	return nil
}

func (r *agentRun) permissions() []string {
	if v, ok := r.Agent.(permissionReporter); ok {
		return v.Permissions()
	}
	return nil
}

func (r *agentRun) acpTools() []string {
	if v, ok := r.Agent.(toolReporter); ok {
		return v.Tools()
	}
	return nil
}

// stopContainer ends the CLI container of a run.
func (h *harness) stopContainer(ctx context.Context, c *container) {
	if c == nil {
		return
	}
	_, _, _ = h.d.run(ctx, nil, "rm", "-f", c.name)
}

func summarize(events []Event, limit int) []string {
	out := make([]string, 0, len(events))
	for _, e := range events {
		text := e.Text
		if len(text) > limit {
			text = text[:limit] + "…"
		}
		out = append(out, fmt.Sprintf("%s %s %s", e.Kind, e.Tool, text))
	}
	return out
}
