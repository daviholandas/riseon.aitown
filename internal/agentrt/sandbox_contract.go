package agentrt

import (
	"context"
	"errors"
)

// ErrNoRoom is returned by Sandboxes.Open, possibly wrapped, when the broker has no room for the sandbox now. Nothing
// was created, and the same request may work later. Test it with errors.Is.
var ErrNoRoom = errors.New("no room for another sandbox now")

// SandboxRequest opens the sandbox of one run. The runtime opens it before the CLI starts.
type SandboxRequest struct {
	RunID string
	Role  Role
	// TTLSeconds is the time limit of the run plus the time the runtime needs to stop it.
	TTLSeconds int
	// MemoryMB is the memory of the sandbox. Several runs share the server, so the dispatcher chooses it. Zero means
	// the limit of the broker.
	MemoryMB int64
}

// Sandboxes opens and removes sandboxes through the broker. internal/agentrt/sandbox implements it.
type Sandboxes interface {
	// Open creates the sandbox and proves its isolation: gVisor, and a read-only project for a read-only role. It
	// fails with ErrNoRoom or with an *Error of kind FailInfra, and leaves no sandbox behind.
	Open(ctx context.Context, req SandboxRequest) (Sandbox, error)
	// Remove removes whatever sandbox a run may have left and returns nil only when the broker confirmed it. It is
	// safe for a run that has none. The runtime uses it after a restart.
	Remove(ctx context.Context, runID string) error
}

// Sandbox is the isolated place of one run.
type Sandbox interface {
	// Tools are the tools of the run's role, including read_skill.
	Tools() Tools
	// Ended closes when the sandbox is gone for good and the run cannot continue. EndReason is valid after it.
	Ended() <-chan struct{}
	EndReason() SandboxEnd
	// Notices receives what the owner should see in the history, such as a restart after running out of memory. It is
	// closed by Close.
	Notices() <-chan string
	// Close stops every command and removes the sandbox. It returns nil only when the broker confirmed the removal.
	Close(ctx context.Context) error
}

// SandboxEnd says why a sandbox ended by itself.
type SandboxEnd string

const (
	EndOutOfMemory SandboxEnd = "out_of_memory" // once more than the restarts allowed
	EndExpired     SandboxEnd = "expired"
	EndLost        SandboxEnd = "lost" // removed by someone else, or the broker cannot be reached
)

// ReadOnlyRole says whether the project of a role is mounted read-only.
func ReadOnlyRole(role Role) bool { return role != Engineer && role != Housekeeper }
