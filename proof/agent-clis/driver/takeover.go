package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"example.com/agent-cli-proof/internal/fake"
)

// stack is one sample repository of the takeover check.
type stack struct {
	Name    string
	Files   map[string]string
	TestCmd string
	Partial map[string]string // what the first agent writes before it dies
	Full    map[string]string // what the second agent writes to finish
}

func pythonStack() stack {
	return stack{
		Name: "python",
		Files: map[string]string{
			"SPEC.md": `# Specification

Fix calc.py so that add(a, b) returns the sum and mul(a, b) returns the
product. Run the tests with: python3 -m unittest -q
`,
			"calc.py": `def add(a, b):
    return a - b


def mul(a, b):
    return a + b
`,
			"test_calc.py": `import unittest

import calc


class CalcTest(unittest.TestCase):
    def test_add(self):
        self.assertEqual(calc.add(2, 3), 5)

    def test_mul(self):
        self.assertEqual(calc.mul(2, 3), 6)


if __name__ == "__main__":
    unittest.main()
`,
		},
		TestCmd: "python3 -m unittest -q",
		Partial: map[string]string{"calc.py": `def add(a, b):
    return a + b


def mul(a, b):
    return a + b
`},
		Full: map[string]string{"calc.py": `def add(a, b):
    return a + b


def mul(a, b):
    return a * b
`},
	}
}

func nodeStack() stack {
	return stack{
		Name: "node",
		Files: map[string]string{
			"SPEC.md": `# Specification

Fix calc.mjs so that add(a, b) returns the sum and mul(a, b) returns the
product. Run the tests with: node --test
`,
			"calc.mjs": `export function add(a, b) {
  return a - b;
}

export function mul(a, b) {
  return a + b;
}
`,
			"calc.test.mjs": `import test from "node:test";
import assert from "node:assert/strict";
import { add, mul } from "./calc.mjs";

test("add", () => {
  assert.equal(add(2, 3), 5);
});

test("mul", () => {
  assert.equal(mul(2, 3), 6);
});
`,
		},
		TestCmd: "node --test",
		Partial: map[string]string{"calc.mjs": `export function add(a, b) {
  return a + b;
}

export function mul(a, b) {
  return a + b;
}
`},
		Full: map[string]string{"calc.mjs": `export function add(a, b) {
  return a + b;
}

export function mul(a, b) {
  return a * b;
}
`},
	}
}

func writeSteps(files map[string]string) []fake.Step {
	var steps []fake.Step
	for path, content := range files {
		steps = append(steps, fake.Step{
			Text: "writing " + path,
			Tool: "sandbox_write_file",
			Args: map[string]any{"path": path, "content": content},
		})
	}
	return steps
}

// firstScenario is what the first agent does before it dies.
func firstScenario(st stack, quota bool) fake.Scenario {
	steps := []fake.Step{{Text: "reading the specification", Tool: "sandbox_read_file", Args: map[string]any{"path": "SPEC.md"}}}
	steps = append(steps, writeSteps(st.Partial)...)
	steps = append(steps, fake.Step{Text: "running the tests", Tool: "sandbox_run_command", Args: map[string]any{"command": st.TestCmd}})
	if quota {
		steps = append(steps, fake.Step{Quota: true})
	} else {
		steps = append(steps, fake.Step{Hang: 10 * time.Minute})
	}
	return fake.Scenario{Name: "first-agent", Steps: steps}
}

// secondScenario is what the agent that takes over does.
func secondScenario(st stack) fake.Scenario {
	steps := []fake.Step{{Text: "reading the handoff", Tool: "sandbox_read_file", Args: map[string]any{"path": "HANDOFF.md"}}}
	steps = append(steps, writeSteps(st.Full)...)
	steps = append(steps,
		fake.Step{Text: "running the tests", Tool: "sandbox_run_command", Args: map[string]any{"command": st.TestCmd}},
		fake.Step{Text: `{"delivered": true, "note": "the change is finished and the tests pass"}`},
	)
	return fake.Scenario{Name: "second-agent", Steps: steps}
}

func takeoverCmd(ctx context.Context, args []string) error {
	prefix := flagValue(args, "-prefix", defaultPrefix)
	stacks := []stack{pythonStack(), nodeStack()}
	modes := []string{"quota", "kill"}
	if only := flagValue(args, "-stack", ""); only != "" {
		stacks = nil
		for _, st := range []stack{pythonStack(), nodeStack()} {
			if st.Name == only {
				stacks = append(stacks, st)
			}
		}
	}
	if only := flagValue(args, "-mode", ""); only != "" {
		modes = []string{only}
	}
	for _, st := range stacks {
		for _, mode := range modes {
			if err := takeoverOne(ctx, prefix, st, mode); err != nil {
				fmt.Fprintln(os.Stderr, st.Name, mode, "takeover failed:", err)
			}
		}
	}
	return nil
}

func takeoverOne(ctx context.Context, prefix string, st stack, mode string) error {
	h, err := newHarness(ctx, prefix)
	if err != nil {
		return err
	}
	defer h.close(ctx)

	if err := seedRepo(ctx, h, st); err != nil {
		return err
	}

	// First agent: Claude Code.
	if err := h.setScenario(ctx, firstScenario(st, mode == "quota")); err != nil {
		return err
	}
	first, err := h.startCLI(ctx, cliDefs["claude"], modeSafe)
	if err != nil {
		return err
	}
	agent1 := cliDefs["claude"].New(first, h, modeSafe)
	if err := agent1.Start(ctx, promptText); err != nil {
		return fmt.Errorf("first agent: %w", err)
	}
	killed := false
	quotaDetected := false
	if mode == "kill" {
		// Wait until the first agent has run the tests, then kill its process.
		waitFor(takeoverTestWait, func() bool {
			for _, c := range h.tools.snapshot() {
				if c.Name == "sandbox_run_command" {
					return true
				}
			}
			return false
		})
		_, errOut, err := first.exec(ctx, nil, "sh", "-c", "kill -9 $(cat /tmp/cli.pid)")
		if err != nil {
			return fmt.Errorf("kill: %v: %s", err, errOut)
		}
		killed = true
		time.Sleep(2 * time.Second)
	} else {
		// The provider refuses with a quota error. Claude Code retries it ten
		// times, so the factory watches for the retries and stops the agent.
		quotaDetected = waitFor(takeoverTestWait, func() bool {
			return countStatus(h.rec.snapshotEvents(), "api_retry") >= 2
		})
		_, errOut, err := first.exec(ctx, nil, "sh", "-c", "kill -TERM $(cat /tmp/cli.pid)")
		if err != nil {
			return fmt.Errorf("stop after quota: %v: %s", err, errOut)
		}
		time.Sleep(2 * time.Second)
	}
	res1 := agent1.Result()
	events1 := h.rec.snapshotEvents()
	calls1 := h.tools.snapshot()
	stderr1 := agentStderr(agent1)

	// The factory saves the work and writes the handoff.
	branch := "takeover/" + mode
	lastTest := ""
	for i := len(calls1) - 1; i >= 0; i-- {
		if calls1[i].Name == "sandbox_run_command" {
			lastTest = calls1[i].Result
			break
		}
	}
	handoff := handoffText(st, res1, events1, lastTest, mode, quotaDetected)
	if err := h.sb.write(ctx, "/work/HANDOFF.md", handoff); err != nil {
		return err
	}
	saveScript := fmt.Sprintf(`cd /work && git checkout -q -b %s && git add -A && git -c user.email=agent@example.com -c user.name=agent commit -q -m "work in progress saved by the factory before the takeover"`, branch)
	if out, errOut, _, err := h.sb.exec(ctx, saveScript, nil, 0); err != nil {
		return fmt.Errorf("save work: %v: %s %s", err, errOut, out)
	}
	h.stopContainer(ctx, first)

	// Second agent: Codex, with the handoff and the branch.
	if err := h.setScenario(ctx, secondScenario(st)); err != nil {
		return err
	}
	second, err := h.startCLI(ctx, cliDefs["codex"], modeSafe)
	if err != nil {
		return err
	}
	agent2 := cliDefs["codex"].New(second, h, modeSafe)
	startErr := agent2.Start(ctx, promptText+"\n\nThe previous agent stopped in the middle. Read HANDOFF.md first; the saved work is on branch "+branch+".")
	if startErr == nil {
		select {
		case <-agent2.(waitable).Done():
		case <-time.After(180 * time.Second):
		}
	}
	res2 := agent2.Result()
	stderr2 := agentStderr(agent2)
	h.stopContainer(ctx, second)

	// The factory checks the delivery itself.
	testOut, testErr, testCode, _ := h.sb.exec(ctx, st.TestCmd, nil, 0)
	logOut, _, _, _ := h.sb.exec(ctx, `cd /work && git log --oneline --all | head -5 && git branch --show-current && cat calc.py calc.mjs 2>/dev/null | head -20`, nil, 0)

	quotaOK := mode != "quota" || quotaDetected
	ok := !res1.Delivered && res2.Delivered && testCode == 0 && quotaOK &&
		strings.Contains(logOut, branch) && strings.Contains(handoff, "Last test result")
	rep := report{
		Check: "takeover",
		CLI:   "claude -> codex",
		OK:    ok,
		Detail: map[string]any{
			"stack":              st.Name,
			"mode":               mode,
			"branch":             branch,
			"killed":             killed,
			"quota_detected":     quotaDetected,
			"quota_evidence":     countStatus(events1, "api_retry"),
			"first_delivered":    res1.Delivered,
			"first_stop_reason":  res1.StopReason,
			"first_error":        res1.Err,
			"second_delivered":   res2.Delivered,
			"second_stop_reason": res2.StopReason,
			"second_start_error": errString(startErr),
			"tests_exit_code":    testCode,
			"tests_output":       testOut + testErr,
			"git":                logOut,
			"handoff":            handoff,
			"first_events":       summarize(events1, 120),
			"first_stderr":       stderr1,
			"second_stderr":      stderr2,
		},
		Events: h.rec.snapshotEvents(),
	}
	emitReport(rep)
	return nil
}

// agentStderr returns what the CLI wrote to its standard error.
func agentStderr(a Agent) string {
	if v, ok := a.(stderrReporter); ok {
		return v.Stderr()
	}
	return ""
}

const takeoverTestWait = 150 * time.Second

// countStatus counts the events whose text contains a word.
func countStatus(events []Event, word string) int {
	n := 0
	for _, ev := range events {
		if strings.Contains(ev.Text, word) {
			n++
		}
	}
	return n
}

// waitFor polls until the condition holds or the deadline passes.
func waitFor(limit time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(300 * time.Millisecond)
	}
	return false
}

// handoffText is what the factory gives to the next agent: the specification,
// a short summary of what happened and the last test result.
func handoffText(st stack, res1 Result, events1 []Event, lastTest, mode string, quota bool) string {
	var b strings.Builder
	b.WriteString("# Handoff\n\n")
	b.WriteString("## Specification\n\n")
	b.WriteString(st.Files["SPEC.md"])
	b.WriteString("\n## Factory summary\n\n")
	cause := res1.StopReason
	if quota {
		cause = "a quota error of the provider (HTTP 429); the CLI retried and the factory stopped it"
	}
	fmt.Fprintf(&b, "- The previous agent stopped with: %s (mode %s).\n", cause, mode)
	fmt.Fprintf(&b, "- It delivered: %v.\n", res1.Delivered)
	var tools []string
	for _, ev := range events1 {
		if ev.Kind == EvToolCall && ev.Tool != "" {
			tools = append(tools, ev.Tool)
		}
	}
	fmt.Fprintf(&b, "- Tools it had used: %s.\n", strings.Join(tools, ", "))
	b.WriteString("- The work it saved is committed on the current branch.\n")
	b.WriteString("\n## Last test result\n\n```\n")
	b.WriteString(lastTest)
	b.WriteString("\n```\n")
	return b.String()
}

func seedRepo(ctx context.Context, h *harness, st stack) error {
	for path, content := range st.Files {
		if err := h.sb.write(ctx, "/work/"+path, content); err != nil {
			return err
		}
	}
	script := `cd /work && git init -q && git add -A && git -c user.email=agent@example.com -c user.name=agent commit -q -m "sample project"`
	if out, errOut, _, err := h.sb.exec(ctx, script, nil, 0); err != nil {
		return fmt.Errorf("git init: %v: %s %s", err, errOut, out)
	}
	return nil
}

// jsonString keeps the reports readable when a value is a JSON document.
func jsonString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
