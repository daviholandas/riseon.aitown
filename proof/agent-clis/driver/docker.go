package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

// docker runs the Docker CLI. The driver is the only component that talks to
// the Docker daemon; no container ever gets the socket.
type docker struct {
	prefix string
}

func (d docker) run(ctx context.Context, stdin io.Reader, args ...string) (string, string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out, errb bytes.Buffer
	cmd.Stdin = stdin
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err := cmd.Run()
	return out.String(), errb.String(), err
}

func (d docker) must(ctx context.Context, args ...string) string {
	out, errOut, err := d.run(ctx, nil, args...)
	if err != nil {
		panic(fmt.Sprintf("docker %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(errOut)))
	}
	return out
}

// cleanup removes every container and network of an earlier run with the same
// prefix, so a killed run cannot block the next one.
func (d docker) cleanup(ctx context.Context) {
	out, _, _ := d.run(ctx, nil, "ps", "-a", "--filter", "name=^"+d.prefix+"-", "--format", "{{.Names}}")
	for _, n := range strings.Fields(out) {
		_, _, _ = d.run(ctx, nil, "rm", "-f", n)
	}
	for _, net := range []string{d.prefix + "-cli", d.prefix + "-drv", d.prefix + "-net"} {
		_, _, _ = d.run(ctx, nil, "network", "rm", net)
	}
}

// ensureNetwork creates the bridge network of one proof run and returns the
// gateway address the driver listens on.
func (d docker) ensureNetwork(ctx context.Context) (string, string, error) {
	name := d.prefix + "-net"
	if _, _, err := d.run(ctx, nil, "network", "inspect", name); err != nil {
		if _, errOut, err := d.run(ctx, nil, "network", "create", "--driver", "bridge", name); err != nil {
			return "", "", fmt.Errorf("network create: %v: %s", err, errOut)
		}
	}
	out, errOut, err := d.run(ctx, nil, "network", "inspect", "-f", "{{range .IPAM.Config}}{{.Gateway}}{{end}}", name)
	if err != nil {
		return "", "", fmt.Errorf("network inspect: %v: %s", err, errOut)
	}
	return name, strings.TrimSpace(out), nil
}

func (d docker) removeNetwork(ctx context.Context) {
	_, _, _ = d.run(ctx, nil, "network", "rm", d.prefix+"-net")
}

// container is one long-lived container the driver attaches to with exec.
type container struct {
	name  string
	image string
	d     docker
}

// startContainer starts a detached container that only sleeps; every process
// that matters is started later with exec, so the driver can prepare the home
// directory (fake login, config) before the CLI runs.
func (d docker) startContainer(ctx context.Context, name, image, network string, env []string) (*container, error) {
	args := []string{"run", "-d", "--name", name, "--network", network}
	for _, e := range env {
		args = append(args, "-e", e)
	}
	args = append(args, image, "sleep", "infinity")
	if _, errOut, err := d.run(ctx, nil, args...); err != nil {
		return nil, fmt.Errorf("start %s: %v: %s", name, err, errOut)
	}
	return &container{name: name, image: image, d: d}, nil
}

// startService runs a container with the image's own entrypoint on the given
// networks.
func (d docker) startService(ctx context.Context, name, image string, networks, env, mounts []string) error {
	args := []string{"run", "-d", "--name", name}
	for _, n := range networks {
		args = append(args, "--network", n)
	}
	for _, e := range env {
		args = append(args, "-e", e)
	}
	for _, m := range mounts {
		args = append(args, "-v", m)
	}
	args = append(args, image)
	if _, errOut, err := d.run(ctx, nil, args...); err != nil {
		return fmt.Errorf("start %s: %v: %s", name, err, errOut)
	}
	return nil
}

func (c *container) exec(ctx context.Context, stdin io.Reader, args ...string) (string, string, error) {
	full := append([]string{"exec", "-i", c.name}, args...)
	return c.d.run(ctx, stdin, full...)
}

func (c *container) writeFile(ctx context.Context, path, content string, mode string) error {
	script := fmt.Sprintf("mkdir -p \"$(dirname %q)\" && cat > %q && chmod %s %q", path, path, mode, path)
	_, errOut, err := c.exec(ctx, strings.NewReader(content), "sh", "-c", script)
	if err != nil {
		return fmt.Errorf("write %s: %v: %s", path, err, errOut)
	}
	return nil
}

func (c *container) readFile(ctx context.Context, path string) (string, error) {
	out, errOut, err := c.exec(ctx, nil, "cat", path)
	if err != nil {
		return "", fmt.Errorf("read %s: %v: %s", path, err, errOut)
	}
	return out, nil
}

// startProcess attaches the driver to a process inside the container.
func (c *container) startProcess(ctx context.Context, args ...string) (*proc, error) {
	full := append([]string{"exec", "-i", c.name}, args...)
	cmd := exec.CommandContext(ctx, "docker", full...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &proc{cmd: cmd, stdin: stdin, lines: make(chan string, 256), done: make(chan struct{})}
	go func() {
		defer close(p.done)
		var errb bytes.Buffer
		_, _ = io.Copy(&errb, stderr)
		p.stderr = errb.String()
		p.waitErr = cmd.Wait()
		p.exitCode = cmd.ProcessState.ExitCode()
	}()
	go readLines(stdout, p.lines)
	return p, nil
}

// proc is a process inside a container with line-delimited stdout.
type proc struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	lines    chan string
	done     chan struct{}
	stderr   string
	waitErr  error
	exitCode int
}

func readLines(r io.Reader, out chan<- string) {
	defer close(out)
	buf := make([]byte, 0, 64*1024)
	tmp := make([]byte, 32*1024)
	for {
		n, err := r.Read(tmp)
		if n > 0 {
			buf = append(buf, tmp[:n]...)
			for {
				i := bytes.IndexByte(buf, '\n')
				if i < 0 {
					break
				}
				line := string(bytes.TrimRight(buf[:i], "\r"))
				buf = buf[i+1:]
				out <- line
			}
		}
		if err != nil {
			if len(buf) > 0 {
				out <- string(buf)
			}
			return
		}
	}
}

func (p *proc) writeLine(s string) error {
	_, err := io.WriteString(p.stdin, s+"\n")
	return err
}

func (p *proc) closeStdin() { _ = p.stdin.Close() }

func (p *proc) waitDone(d time.Duration) bool {
	select {
	case <-p.done:
		return true
	case <-time.After(d):
		return false
	}
}
