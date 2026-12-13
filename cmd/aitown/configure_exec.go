package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
)

// childEnv is the minimal environment handed to a child process: it never inherits the parent's other variables,
// so a token exported in the operator's shell cannot reach a sub-command unless the action passes it explicitly.
func childEnv(additions []string) []string {
	env := []string{}
	for _, k := range []string{"PATH", "HOME", "USER", "LANG", "TERM", "SSH_AUTH_SOCK", "AITOWN_CONFIG", "TMPDIR"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return append(env, additions...)
}

// tailBytes keeps only the last n bytes written to it, so a chatty child cannot exhaust memory.
type tailBytes struct {
	buf []byte
	max int
}

func (t *tailBytes) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
	}
	return len(p), nil
}

// execChild runs a command with a minimal environment and no stdin (an unexpected prompt fails fast instead of
// hanging). It returns stdout; on failure the error carries the tail of stderr so the operator sees the reason.
func execChild(ctx context.Context, additions []string, name string, args ...string) (string, error) {
	c := exec.CommandContext(ctx, name, args...)
	c.Env = childEnv(additions)
	var stdout bytes.Buffer
	stderr := &tailBytes{max: 2048}
	c.Stdout = &limitWriter{w: &stdout, left: 8 << 20}
	c.Stderr = stderr
	err := c.Run()
	if err != nil {
		msg := strings.TrimSpace(string(stderr.buf))
		if msg == "" {
			return stdout.String(), err
		}
		return stdout.String(), errors.New(err.Error() + ": " + msg)
	}
	return stdout.String(), nil
}

type limitWriter struct {
	w    *bytes.Buffer
	left int
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.left <= 0 {
		return len(p), nil
	}
	if len(p) > l.left {
		l.w.Write(p[:l.left])
		l.left = 0
		return len(p), nil
	}
	l.left -= len(p)
	return l.w.Write(p)
}
