// Package agentrt is the contract between the three parts of the agent runtime: the runtime itself, which owns a run
// and its sandbox; the connectors, which translate one agent CLI each; and the host, which keeps the unmodified CLI
// and its login in a container of its own. docs/v2/agent-runtime.md describes the parts and their limits.
package agentrt

import (
	"context"
	"encoding/json"
	"time"
)

// CLI names one agent program. The names are also the image, container and socket names.
type CLI string

// The agent programs the runtime knows. Hermes is not one of them: it is the coordinator.
const (
	Claude CLI = "claude"
	Codex  CLI = "codex"
	Pi     CLI = "pi"
	AGY    CLI = "agy"
)

// Role is the work a run does. Lead and Reviewer runs are read-only.
type Role string

// The roles an agent CLI can take.
const (
	Lead        Role = "lead"
	Engineer    Role = "engineer"
	Reviewer    Role = "reviewer"
	Housekeeper Role = "housekeeper"
)

// Tool is one tool the agent may call. Every tool acts on the sandbox of the run, never on the CLI container.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// The time of a command in the sandbox: the `timeout_seconds` argument of sandbox_run_command, its default and its
// maximum (the ceiling of the broker). MaxToolTime adds the time to kill the command and return the answer.
const (
	DefaultCommandSeconds = 600
	MaxCommandSeconds     = 1800
	MaxToolTime           = (MaxCommandSeconds + 60) * time.Second
)

// ToolResult is the answer of a tool. IsError is an answer for the agent, not a failure of the runtime.
type ToolResult struct {
	Text    string
	IsError bool
}

// Tools are the sandbox tools of one run. The set already follows the role: a read-only run has no tool that writes.
type Tools interface {
	List() []Tool
	// Call runs one tool. callID is unique in the run and is what Cancel takes.
	// It always returns: within MaxToolTime, when ctx ends, or when the call is canceled.
	Call(ctx context.Context, callID, name string, args json.RawMessage) ToolResult
	// Cancel stops the command of a call, including its process group in the sandbox.
	Cancel(callID string)
	// CancelAll stops every command that is still running. The runtime also calls it when a session ends.
	CancelAll()
}

// MCPHandler answers one MCP message from the CLI (a JSON-RPC request or notification). The reply is nil for a
// notification. The runtime implements it over Tools; a connector passes it to Host.Launch.
type MCPHandler func(ctx context.Context, message json.RawMessage) json.RawMessage

// MCPTransport says how the CLI reaches the sandbox tools inside its container.
type MCPTransport string

const (
	// MCPNone is for a CLI that receives the tools through its own protocol (Codex dynamic tools).
	MCPNone MCPTransport = ""
	// MCPStdio makes the CLI start `/usr/local/bin/agent-host mcp <Endpoint>`.
	MCPStdio MCPTransport = "stdio"
	// MCPHTTP makes the host listen on the container's loopback, on a path only this run knows.
	MCPHTTP MCPTransport = "http"
)

// LaunchSpec starts the CLI program once. The host chooses the program: a connector can only give its arguments.
type LaunchSpec struct {
	RunID string
	// Args builds the arguments. mcp is the endpoint of this run: the socket path for MCPStdio, the URL for MCPHTTP
	// and empty for MCPNone.
	Args func(mcp string) []string
	// Env has additional variables. The host refuses names outside its allowlist.
	Env map[string]string
	// Files are written to the private, empty working directory of the run before the start, by relative name. The
	// host replaces {{mcp}} in them by the endpoint, as in Args.
	Files map[string][]byte
	MCP   MCPTransport
	// Handler answers the MCP messages of this process. It is nil for MCPNone.
	Handler MCPHandler
}

// Host starts processes in the container of one CLI.
type Host interface {
	Launch(ctx context.Context, spec LaunchSpec) (Process, error)
	// Login says whether the CLI is signed in. It never returns a credential or an account identifier.
	Login(ctx context.Context) (LoginState, error)
}

// Process is a running CLI program.
type Process interface {
	// MCPEndpoint is the endpoint given to LaunchSpec.Args.
	MCPEndpoint() string
	// WorkDir is the private working directory of the run inside the CLI container.
	WorkDir() string
	// WriteLine writes one line to stdin; the newline is added.
	WriteLine(line []byte) error
	// Lines are the lines of stdout. The channel closes when the program ends.
	Lines() <-chan []byte
	// Stderr is the bounded end of stderr, for diagnostics.
	Stderr() string
	// Kill ends the whole process group.
	Kill()
	// Done closes after the program ended and ExitCode is valid.
	Done() <-chan struct{}
	ExitCode() int
}

// LoginState is shown on the Agentes screen.
type LoginState struct {
	SignedIn bool `json:"signed_in"`
	// ExpiresAt is zero when the CLI renews the login by itself or does not say.
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	// Version is the version of the CLI program.
	Version string `json:"version"`
}

// StartRequest is what a connector needs to open a session.
type StartRequest struct {
	RunID string
	Role  Role
	// Model is the model identifier as the CLI knows it. Empty means the default of the CLI.
	Model string
	// Instructions are the rules of the role. They go to the system or developer channel of the CLI.
	Instructions string
	// Prompt is the first message: the task, written by the factory.
	Prompt string
	Host   Host
	Tools  Tools
	// MCP answers the MCP messages with the same Tools.
	MCP MCPHandler
	// Emit receives every event in order. It never blocks.
	Emit func(Event)
}

// Connector translates the contract to one CLI.
type Connector interface {
	CLI() CLI
	// Start opens the session and sends the prompt. It returns when the CLI accepted the prompt, or an *Error.
	Start(ctx context.Context, req StartRequest) (Session, error)
}

// Session is one agent working on one run.
type Session interface {
	// Send delivers a message of the owner. Delivered means that the CLI confirmed it read the message in the turn;
	// Sent means that the CLI accepted it and will read it at its next step.
	Send(ctx context.Context, message Message) (Delivery, error)
	// Cancel asks the CLI to end its turn. The caller kills the process if Wait does not return in time.
	Cancel(ctx context.Context) error
	// Prompt starts another turn after the previous one ended. The runtime uses it to ask for a missing delivery.
	Prompt(ctx context.Context, text string) error
	// Wait returns when the current turn ends.
	Wait(ctx context.Context) (Outcome, error)
	// Close ends the program and releases everything. It is safe to call it twice.
	Close()
}

// Author says who wrote a message. Repository text and command output never become a message.
type Author string

const (
	AuthorOwner Author = "owner"
	AuthorLead  Author = "lead"
)

// Message is an instruction of the owner or of the Lead during a run.
type Message struct {
	ID   string `json:"id"`
	From Author `json:"from"`
	Text string `json:"text"`
}

// Delivery is the state of a message.
type Delivery string

const (
	Sent         Delivery = "sent"
	Delivered    Delivery = "delivered"
	NotDelivered Delivery = "not_delivered"
)

// EventKind is the kind of a normalized event.
type EventKind string

const (
	EventModel      EventKind = "model"       // a model call ended; Provider, Model and Usage are set
	EventText       EventKind = "text"        // the agent wrote text
	EventToolCall   EventKind = "tool_call"   // a tool started; CallID, Tool and Input are set
	EventToolResult EventKind = "tool_result" // a tool ended; CallID, Output and IsError are set
	EventRetry      EventKind = "retry"       // the CLI is retrying the provider; Failure is set
	EventRefused    EventKind = "refused"     // the connector refused something the CLI asked for
	EventDelivery   EventKind = "delivery"    // a message of the owner changed state; MessageID and Delivery are set
	EventNotice     EventKind = "notice"      // anything else the owner should see in the history
)

// Event is one step of a run. Text, Input and Output may hold repository content: the runtime redacts and bounds them
// before they are stored.
type Event struct {
	Kind      EventKind
	At        time.Time
	Text      string
	CallID    string
	Tool      string
	Input     string
	Output    string
	IsError   bool
	Provider  string
	Model     string
	Usage     Usage
	Failure   *Error
	MessageID string
	Delivery  Delivery
}

// Usage counts tokens. Input is the whole prompt, CachedInput the part of it read from or written to a cache, and
// Output includes reasoning. An event has the tokens of its call; an Outcome has the total of the turn.
type Usage struct {
	Input       int64 `json:"input_tokens"`
	CachedInput int64 `json:"cached_input_tokens"`
	Output      int64 `json:"output_tokens"`
	// Known is false when the CLI did not report tokens.
	Known bool `json:"usage_known"`
}

// Outcome is how a turn ended. Ending a turn is not delivering: the runtime checks Text.
type Outcome struct {
	// Text is the last answer of the agent.
	Text string
	// Canceled is true when the turn ended because of Cancel.
	Canceled bool
	Provider string
	Model    string
	Usage    Usage
}

// FailureKind says who can act on a failure. The dispatcher uses it to change the agent (docs/v2/agent-runtime.md).
type FailureKind string

const (
	FailQuota     FailureKind = "quota"     // the plan has no room now; RetryAt is set when the CLI says when it returns
	FailLogin     FailureKind = "login"     // not signed in, or the login was refused
	FailProvider  FailureKind = "provider"  // the provider is down or refused the model
	FailAgent     FailureKind = "agent"     // the CLI ended, hung, looped or did not deliver
	FailInfra     FailureKind = "infra"     // the host, the sandbox or the broker failed
	FailCancelled FailureKind = "cancelled" // the owner or the factory stopped it
)

// Error is the only error type a connector returns for a run. Message has no credential and no raw provider answer.
type Error struct {
	Kind    FailureKind
	Message string
	RetryAt time.Time
}

func (e *Error) Error() string { return string(e.Kind) + ": " + e.Message }
