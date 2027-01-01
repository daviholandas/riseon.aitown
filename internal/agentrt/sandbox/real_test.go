package sandbox

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// dockerFixture runs the sandboxes as real containers of the sandbox-base image, through the same fake broker API.
type dockerFixture struct {
	f *fakeBroker
	n atomic.Int64
}

// newBox creates the container through the broker create endpoint and builds the sandbox directly: the gVisor and
// read-only proof of Open are the fake broker's tests; here the shell parts of the tools must hold in a real
// container with real mounts, dash and coreutils.
func (x *dockerFixture) newBox(t *testing.T, role agentrt.Role) *box {
	t.Helper()
	runID := "d-" + strconv.FormatInt(x.n.Add(1), 10)
	req := agentrt.SandboxRequest{RunID: runID, Role: role, TTLSeconds: 600, MemoryMB: 512}
	info, err := x.f.client.create(context.Background(), createRequest{
		TaskID:            runID,
		TTLSeconds:        600,
		MemoryMB:          512,
		WorkspaceReadOnly: agentrt.ReadOnlyRole(role),
	})
	if err != nil {
		t.Fatalf("create real container: %v", err)
	}
	b := newBox(New(Options{BrokerSocket: x.f.sock, Profiles: testProfiles()}), req, info, parseExpires(info.ExpiresAt))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := b.Close(ctx); err != nil {
			t.Errorf("close real container: %v", err)
		}
	})
	return b
}

func (x *dockerFixture) workspace(b *box) string { return x.f.wsDir(b.taskID) }

func (x *dockerFixture) alive(b *box, pid int) bool {
	// A process of a container is checked inside the container: the host cannot see its pids. PID 1 of the
	// sandbox is the TTL sleep and does not reap orphans, so a dead process stays a zombie: it is not running.
	res, err := x.f.client.exec(context.Background(), b.name, execRequest{
		Command: []string{"sh", "-c",
			`s=$(cat /proc/"$1"/stat 2>/dev/null) || exit 1; s=${s##*") "}; st=${s%% *}; [ "$st" != Z ] && [ "$st" != X ]`,
			"sh", strconv.Itoa(pid)},
		Workdir:        b.root,
		TimeoutSeconds: 10,
	})
	if err != nil {
		return true
	}
	return res.ExitCode == 0
}

// TestRealContainer runs the tool suite in real containers of the sandbox-base image. Skipped by default; run it
// with AITOWN_SANDBOX_REAL_TEST=1 on a machine with docker and an image named aitown/sandbox-base:*.
func TestRealContainer(t *testing.T) {
	if os.Getenv("AITOWN_SANDBOX_REAL_TEST") != "1" {
		t.Skip("set AITOWN_SANDBOX_REAL_TEST=1 to run the tool suite in real sandbox-base containers")
	}
	image := findSandboxImage(t)
	if image == "" {
		t.Skip("no aitown/sandbox-base image on this machine")
	}
	f := newFakeBroker(t, fakeOptions{dockerImage: image})
	fx := &dockerFixture{f: f}

	t.Run("RealReadOnlyMountProof", func(t *testing.T) {
		b := fx.newBox(t, agentrt.Reviewer)
		if err := b.proveReadOnly(context.Background()); err != nil {
			t.Fatalf("the real read-only mount was not proven: %v", err)
		}
	})
	t.Run("RealWritableMountRefused", func(t *testing.T) {
		b := fx.newBox(t, agentrt.Engineer)
		if err := b.proveReadOnly(context.Background()); err == nil {
			t.Fatal("the read-only proof accepted a writable project mount")
		}
	})

	runToolSuite(t, fx)
}

func findSandboxImage(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("docker", "images", "--format", "{{.Repository}}:{{.Tag}}").Output()
	if err != nil {
		return ""
	}
	preferred := ""
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "aitown/sandbox-base:") {
			continue
		}
		if line == "aitown/sandbox-base:dev" {
			return line
		}
		if preferred == "" {
			preferred = line
		}
	}
	return preferred
}
