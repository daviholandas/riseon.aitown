// Package sandbox implements agentrt.Sandboxes over the sandbox broker: it opens the gVisor sandbox of one run,
// proves its isolation, and gives the tools of the run's role (files, search, command and skills) with bounded
// output. docs/v2/agent-runtime.md describes the run and the sandbox.
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"regexp"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// The task ID of a run is also the name of its workspace and the key of its sandbox: the broker accepts only
// ^[a-z0-9][a-z0-9_-]{0,63}$.
var taskIDRegexp = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// sandboxIDRegexp is the container ID the broker returns: 64 lowercase hex characters.
var sandboxIDRegexp = regexp.MustCompile(`^[a-f0-9]{64}$`)

// Sandboxes opens and removes sandboxes through the broker on its Unix socket.
type Sandboxes struct {
	broker     *brokerClient
	profiles   fs.FS
	digestHTTP *http.Client // nil when no digest socket is configured: the tool is not offered
	githubHTTP *http.Client // the same for github_read
}

var _ agentrt.Sandboxes = (*Sandboxes)(nil)

// Options configures the sandbox side of the agent runtime. cmd/agent-runtime fills them from its environment.
type Options struct {
	// BrokerSocket is the sandbox broker's Unix socket (empty uses /run/sandbox-broker/broker.sock).
	BrokerSocket string
	// Profiles is an fs.FS of factory/profiles, used by read_skill to read the skills of the role:
	// <profile dir>/skills/<skill>/SKILL.md. The profile of a role is architect-lead for lead, engineer for
	// engineer, reviewer for reviewer and housekeeper for housekeeper.
	Profiles fs.FS
	// ImageDigestSocket is the Unix socket of the credential gateway's image-digest endpoint
	// (AITOWN_AGENT_IMAGE_DIGEST_SOCKET). Empty leaves the resolve_image_digest tool out.
	ImageDigestSocket string
	// GitHubSocket is the Unix socket where the dispatcher reads GitHub for a run (AITOWN_AGENT_GITHUB_SOCKET).
	// Empty leaves the github_read tool out.
	GitHubSocket string
}

// New returns the sandbox side of the agent runtime.
func New(opts Options) *Sandboxes {
	return &Sandboxes{
		broker:     newBrokerClient(opts.BrokerSocket),
		profiles:   opts.Profiles,
		digestHTTP: newSocketClient(opts.ImageDigestSocket),
		githubHTTP: newSocketClient(opts.GitHubSocket),
	}
}

// Open creates the sandbox of a run and proves its isolation: the runsc runtime, and for a read-only role that the
// project mount is read-only. It returns agentrt.ErrNoRoom (wrapped) when the broker has no room for another
// sandbox now, and an *agentrt.Error of kind FailInfra for any other failure. A failed Open leaves no sandbox
// behind.
func (s *Sandboxes) Open(ctx context.Context, req agentrt.SandboxRequest) (agentrt.Sandbox, error) {
	if !taskIDRegexp.MatchString(req.RunID) {
		return nil, infraError(fmt.Sprintf("invalid run id %q: it must match ^[a-z0-9][a-z0-9_-]{0,63}$", req.RunID))
	}
	if req.TTLSeconds < 0 || req.MemoryMB < 0 {
		return nil, infraError("invalid sandbox request: negative time to live or memory")
	}
	b := newBox(s, req, sandboxInfo{}, time.Time{})
	if err := b.createAndProve(ctx, req.TTLSeconds); err != nil {
		var status *statusError
		if errors.As(err, &status) && status.status == 429 {
			return nil, fmt.Errorf("the sandbox broker has no room for another sandbox now: %w", agentrt.ErrNoRoom)
		}
		if errors.Is(err, agentrt.ErrNoRoom) {
			return nil, err
		}
		return nil, infraError("cannot open the sandbox: " + errText(err))
	}
	return b, nil
}

// Remove removes whatever sandbox a run may have left and returns nil only when the broker confirmed it. It is
// safe for a run that has none.
func (s *Sandboxes) Remove(ctx context.Context, runID string) error {
	if !taskIDRegexp.MatchString(runID) {
		return infraError(fmt.Sprintf("invalid run id %q", runID))
	}
	if err := s.remove(ctx, containerName(runID)); err != nil {
		return infraError("cannot remove the sandbox: " + errText(err))
	}
	return nil
}

// remove deletes the sandbox by its stable name, retrying with a bounded backoff until the broker confirms it, the
// context ends or the attempts are used. A 404 is a confirmation: there is nothing to remove.
func (s *Sandboxes) remove(ctx context.Context, name string) error {
	backoff := removeBackoffMin
	var last error
	for range removeAttempts {
		err := s.broker.remove(ctx, name)
		if err == nil {
			return nil
		}
		var status *statusError
		if errors.As(err, &status) && status.status == 404 {
			return nil
		}
		last = err
		if ctx.Err() != nil {
			return ctx.Err()
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		backoff *= 2
		if backoff > removeBackoffMax {
			backoff = removeBackoffMax
		}
	}
	if last == nil {
		last = errors.New("the broker did not confirm the removal")
	}
	return last
}

// removeAfterFailure removes a sandbox whose proof failed. Best effort with a short bound: Open still fails.
func (s *Sandboxes) removeAfterFailure(name string) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(removeAttempts)*time.Second)
	defer cancel()
	_ = s.remove(ctx, name)
}

func parseExpires(value string) time.Time {
	if value == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}
	}
	return t
}

func infraError(message string) error {
	return &agentrt.Error{Kind: agentrt.FailInfra, Message: message}
}
