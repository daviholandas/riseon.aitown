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

const (
	defaultPrefix = "agentcli-proof"
	promptText    = "You are the engineer of the factory. Work only through the sandbox tools. " +
		"When the task is done, answer with a JSON object that has \"delivered\": true."
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: driver <probe|canary|takeover|watchdog|measure|control|real|all> [cli] [flags]")
		os.Exit(2)
	}
	ctx := context.Background()
	cmd, args := os.Args[1], os.Args[2:]
	var err error
	switch cmd {
	case "probe":
		err = probeCmd(ctx, args)
	case "canary":
		err = canaryCmd(ctx, args)
	case "takeover":
		err = takeoverCmd(ctx, args)
	case "watchdog":
		err = watchdogCmd(ctx, args)
	case "measure":
		err = measureCmd(ctx, args)
	case "control":
		err = controlCmd(ctx, args)
	case "real":
		err = realCmd(ctx, args)
	case "all":
		err = allCmd(ctx, args)
	default:
		err = fmt.Errorf("unknown command %q", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func flagValue(args []string, name, def string) string {
	for i := 0; i < len(args)-1; i++ {
		if args[i] == name {
			return args[i+1]
		}
	}
	return def
}

// hasFlag tells whether a flag is in the arguments, with or without a value.
// A flag can be written with one or with two dashes.
func hasFlag(args []string, name string) bool {
	for _, a := range args {
		if a == name || a == "-"+strings.TrimLeft(name, "-") || a == "--"+strings.TrimLeft(name, "-") {
			return true
		}
	}
	return false
}

func positional(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		if len(args[i]) > 1 && args[i][0] == '-' {
			// A flag with a value takes the next argument; a flag without one
			// does not.
			if i+1 < len(args) && len(args[i+1]) > 0 && args[i+1][0] != '-' {
				i++
			}
			continue
		}
		out = append(out, args[i])
	}
	return out
}

// report is what every check prints, so run.sh can keep the evidence.
type report struct {
	Check   string         `json:"check"`
	CLI     string         `json:"cli"`
	Version string         `json:"version,omitempty"`
	OK      bool           `json:"ok"`
	Detail  map[string]any `json:"detail,omitempty"`
	Notes   []string       `json:"notes,omitempty"`
	At      time.Time      `json:"at"`
	Events  []Event        `json:"events,omitempty"`
	Tools   []string       `json:"tools_exposed_to_model,omitempty"`
	Calls   []toolCall     `json:"sandbox_tool_calls,omitempty"`
}

func emitReport(r report) {
	r.At = time.Now()
	b, _ := json.MarshalIndent(r, "", "  ")
	fmt.Println(string(b))
}

// collectEvents drains the event channel of an agent into the recorder view.
func collectEvents(ctx context.Context, a Agent, timeout time.Duration) []Event {
	deadline := time.After(timeout)
	var out []Event
	for {
		select {
		case ev, ok := <-a.Events():
			if !ok {
				return out
			}
			out = append(out, ev)
		case <-deadline:
			return out
		case <-ctx.Done():
			return out
		}
	}
}

func simpleScenario() fake.Scenario {
	return fake.Scenario{Name: "probe", Steps: []fake.Step{
		{Text: "listing the project directory", Tool: "sandbox_list_dir", Args: map[string]any{"path": "."}},
		{Text: `{"delivered": true, "note": "probe finished"}`},
	}}
}
