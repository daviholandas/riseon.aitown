package agents

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// runs is where agent-host keeps the private directory of each run.
const runs = "/run/agent/work"

// mount is where a container sees the directory it shares with the test.
const mount = "/run/aitown-e2e"

func randomHex() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b) // crypto/rand does not fail.
	return hex.EncodeToString(b)
}

func docker(ctx context.Context, stdin string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdin = strings.NewReader(stdin)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("docker %s: %w: %s", args[0], err, strings.TrimSpace(errOut.String()))
	}
	return out.String(), nil
}

// image is the image of a CLI, or a skip. AITOWN_E2E_IMAGE_<CLI> replaces the image of the factory.
func image(t *testing.T, cli agentCLI) string {
	t.Helper()
	if testing.Short() {
		t.Skip("short mode")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker is not installed")
	}
	name := os.Getenv("AITOWN_E2E_IMAGE_" + strings.ToUpper(string(cli.name)))
	if name == "" {
		name = "aitown/agent-" + string(cli.name) + ":dev"
	}
	if _, err := docker(context.Background(), "", "image", "inspect", name); err != nil {
		t.Skipf("image %s is not available", name)
	}
	return name
}

var fake struct {
	sync.Once
	path string
	err  error
}

// fakeBinary builds the fake provider once, for the containers.
func fakeBinary(t *testing.T) string {
	t.Helper()
	fake.Do(func() {
		dir, err := os.MkdirTemp("", "aitown-e2e-bin-")
		if err != nil {
			fake.err = err
			return
		}
		fake.path = filepath.Join(dir, "fakeprovider")
		build := exec.Command("go", "build", "-o", fake.path, "./fakeprovider")
		build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)
		if out, err := build.CombinedOutput(); err != nil {
			fake.err = fmt.Errorf("build the fake provider: %w: %s", err, out)
			return
		}
		fake.err = os.Chmod(dir, 0o755)
	})
	if fake.err != nil {
		t.Fatal(fake.err)
	}
	return fake.path
}

// asInstalled are the limits of a CLI container on the server (nodes/bright/compose.agents.yaml): nothing in the image
// can be written, and the directory of the runs is a small tmpfs without execution.
func asInstalled(cli agentCLI) []string {
	flags := []string{"--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--pids-limit", "256",
		"--tmpfs", "/tmp:size=67108864,mode=1777", "--tmpfs", runs + ":size=134217728,uid=1000,gid=1000,mode=0700"}
	if cli.name != agentrt.OMP {
		flags = append(flags, "-v", home) // The volume of the login.
	}
	return flags
}

// container is one container without network, removed at the end of the test.
type container struct {
	t      *testing.T
	name   string
	shared string // directory of the test mounted at mount
}

func startContainer(t *testing.T, image string, env map[string]string, flags ...string) *container {
	t.Helper()
	// A unix socket path is short, which t.TempDir is not.
	shared, err := os.MkdirTemp("", "ae-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shared) })
	if err := os.Chmod(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	c := &container{t: t, name: "aitown-e2e-" + randomHex(), shared: shared}
	args := []string{"run", "-d", "--rm", "--init", "--name", c.name, "--network", "none", "--add-host", "aitown-agent-omp-gateway:127.0.0.1", "--entrypoint", "sleep", "-v", shared + ":" + mount}
	args = append(args, flags...)
	for name, value := range env {
		if value != "" {
			args = append(args, "-e", name+"="+value)
		}
	}
	args = append(args, image, "600")
	if _, err := docker(context.Background(), "", args...); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = docker(context.Background(), "", "rm", "-f", c.name) })
	return c
}

// sh runs a script in the container and returns its output.
func (c *container) sh(stdin, script string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	return docker(ctx, stdin, append([]string{"exec", "-i", c.name, "sh", "-c", script, "sh"}, args...)...)
}

func (c *container) must(stdin, script string, args ...string) string {
	c.t.Helper()
	out, err := c.sh(stdin, script, args...)
	if err != nil {
		c.t.Fatal(err)
	}
	return out
}

func (c *container) write(path, content string) {
	c.t.Helper()
	c.must(content, `mkdir -p "$(dirname "$1")" && cat > "$1"`, path)
}

// processes are the command lines of the processes of the container.
func (c *container) processes() string {
	return c.must("", `for f in /proc/[0-9]*/cmdline; do tr '\0' ' ' < "$f" 2>/dev/null; echo; done`)
}
