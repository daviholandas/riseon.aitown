package setup

import (
	"context"
	"github.com/daviholandas/riseon.aitown/internal/secrets"
)

// This file is the contract between the engine (actions, implemented in actions.go) and the TUI. The TUI never
// shells out and never touches files: it lists Actions per phase, collects Inputs, calls Runner.Run and renders the
// streamed Events. Everything that mutates the workstation or a VPS goes through Runner.Run.
//
// Secret handling: Input.Secret values travel only inside RunRequest.Values, are handed to child processes through
// their environment (never argv), are never put in an Event, a Result, State or a log, and are dropped when Run
// returns. API tokens are ephemeral (ADR-0012).

// InputOption is one selectable choice when Input.Options is non-empty.
type InputOption struct {
	Label string
	Value string
}

// Input is one value the TUI must collect before running an Action.
type Input struct {
	Key          string        // stable key in RunRequest.Values, e.g. "hostinger_token", "domain", "fingerprint"
	Label        string
	Help         string        // plain-language explanation of what it is and how to obtain it
	Secret       bool          // masked entry, never echoed, never stored
	Required     bool
	Default      string        // prefilled from config when known (never for Secret)
	Validate     string        // optional named validator: "domain" | "ipv4" | "fingerprint" | "duration" | ...
	Group        string        // optional wizard page title; consecutive/matching inputs share one page
	GroupSummary string        // introductory context shown on that wizard page
	Options      []InputOption // non-empty => rendered as a select picker instead of text input
	WhenKey      string        // conditional visibility: active only when Values[WhenKey] == WhenValue
	WhenValue    string
	Placeholder  string        // example format hint
}

// Action is one thing the operator can do in a phase.
type Action struct {
	ID          string // stable, e.g. "provider.discover", "hub.trust-hostkey", "hub.bring-up"
	Phase       PhaseID
	Title       string // imperative, short: "Detect my VPS from Hostinger"
	Why         string // one sentence: what it does and why it is needed
	Inputs      []Input
	Recommended bool   // the primary action of the phase right now (exactly one per phase at most)
	Disabled    string // non-empty = reason it cannot run yet (shown, not hidden)
	TwoStep     bool   // Run first returns Result.Approval (a plan to confirm), then runs again with RunRequest.Approve
}

// RunRequest asks the Runner to execute an action.
type RunRequest struct {
	ActionID string
	Values   map[string]string // Input.Key -> value (secrets included; never logged)
	Approve  string            // for TwoStep actions: the plan hash the operator confirmed
}

// Event is one line of progress. Line never contains a secret.
type Event struct {
	Step string // short label of the sub-step ("tailnet join hub")
	Line string
	Err  error
	Done bool
}

// Approval is a plan the operator must confirm before a TwoStep action runs for real.
type Approval struct {
	Hash    string   // the value to pass back in RunRequest.Approve
	Summary []string // human-readable plan lines (what will change)
}

// Result is the outcome of Run.
type Result struct {
	Message  string    // one-line outcome for the toast
	Approval *Approval // set only by the first call of a TwoStep action
	Changed  []string  // config keys / files that changed (paths and keys, never values of secrets)
	NextHint string    // what to do next, optional
}

// Runner exposes and executes actions.
type Runner interface {
	// Actions returns the actions of a phase for the current snapshot (disabled ones carry a reason).
	Actions(phase PhaseID, snap Snapshot) []Action
	// Run executes an action, streaming progress through emit. It must be safe to cancel through ctx.
	Run(ctx context.Context, req RunRequest, emit func(Event)) (Result, error)
}

// RunnerDeps are injected so tests never touch the network, SSH or the real workstation.
type RunnerDeps struct {
	Exec          func(ctx context.Context, env []string, name string, args ...string) (stdout string, err error) // child process; env is appended to a minimal base environment
	Self          string                                                                                          // path to the aitown binary used for sub-commands
	HomeDir       string
	SecretsRunner secrets.CommandRunner
}

// NewRunner builds the production Runner (implemented in actions.go).
func NewRunner(env Env, deps RunnerDeps) Runner { return newActionRunner(env, deps) }
