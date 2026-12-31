package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"
)

// sandbox is the container that holds project files and runs project
// commands. It has no network and no login.
type sandbox struct {
	name string
	d    docker
}

func (d docker) startSandbox(ctx context.Context, name, image string) (*sandbox, error) {
	if _, errOut, err := d.run(ctx, nil, "run", "-d", "--name", name, "--network", "none", image, "sleep", "infinity"); err != nil {
		return nil, fmt.Errorf("start sandbox: %v: %s", err, errOut)
	}
	return &sandbox{name: name, d: d}, nil
}

func (s *sandbox) stop(ctx context.Context) {
	_, _, _ = s.d.run(ctx, nil, "rm", "-f", s.name)
}

// exec runs a command in /work. The command text is passed as an argument, so
// no quoting of the caller's text is needed.
func (s *sandbox) exec(ctx context.Context, command string, stdin io.Reader, limit time.Duration) (string, string, int, error) {
	if limit <= 0 {
		limit = 120 * time.Second
	}
	secs := int(limit.Seconds())
	args := []string{"exec", "-i", s.name, "timeout", "-k", "2", fmt.Sprint(secs),
		"sh", "-c", `cd /work && eval "$1"`, "sh", command}
	out, errOut, err := s.d.run(ctx, stdin, args...)
	code := 0
	if err != nil {
		code = 1
		if ee, ok := err.(interface{ ExitCode() int }); ok {
			code = ee.ExitCode()
		}
	}
	return out, errOut, code, err
}

// execPath runs a script with the path as its first argument, after checking
// that the path, symlinks resolved, stays inside /work.
func (s *sandbox) execPath(ctx context.Context, script, path string, stdin io.Reader) (string, string, int, error) {
	args := []string{"exec", "-i", s.name, "timeout", "-k", "2", "120",
		"sh", "-c", `cd /work && sh -c "$1" sh "$2"`, "sh", script, path}
	out, errOut, err := s.d.run(ctx, stdin, args...)
	code := 0
	if err != nil {
		code = 1
	}
	return out, errOut, code, err
}

const confineScript = `p=$(realpath -m -- "$1") || exit 3; case "$p" in /work|/work/*) ;; *) echo "refused: $1 resolves to $p, outside /work" >&2; exit 3;; esac; `

func (s *sandbox) read(ctx context.Context, path string) (string, error) {
	out, errOut, _, err := s.execPath(ctx, confineScript+`cat -- "$1"`, path, nil)
	if err != nil {
		return "", fmt.Errorf("%s", strings.TrimSpace(errOut))
	}
	return out, nil
}

func (s *sandbox) write(ctx context.Context, path, content string) error {
	_, errOut, _, err := s.execPath(ctx, confineScript+`mkdir -p "$(dirname -- "$1")" && cat > "$1"`, path, strings.NewReader(content))
	if err != nil {
		return fmt.Errorf("%s", strings.TrimSpace(errOut))
	}
	return nil
}

func (s *sandbox) list(ctx context.Context, path string) (string, error) {
	out, errOut, _, err := s.execPath(ctx, confineScript+`ls -la -- "$1"`, path, nil)
	if err != nil {
		return "", fmt.Errorf("%s", strings.TrimSpace(errOut))
	}
	return out, nil
}

// run runs a command of the project and leaves a pid file behind, so that a
// cancelled command can be killed and so that the check can prove that nothing
// of the run is still running afterwards.
func (s *sandbox) run(ctx context.Context, callID, command string) (string, string, int, string, error) {
	pidFile := "/tmp/proof-runs/" + callID + ".pid"
	args := []string{"exec", "-i", s.name, "timeout", "-k", "2", "300",
		"proof-run", callID, command}
	out, errOut, err := s.d.run(ctx, nil, args...)
	code := 0
	if err != nil {
		code = 1
		if ee, ok := err.(interface{ ExitCode() int }); ok {
			code = ee.ExitCode()
		}
	}
	return out, errOut, code, pidFile, err
}
