package agenthost

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"os/exec"
	"regexp"
	"syscall"
	"time"
)

var versionPattern = regexp.MustCompile(`(?:^|\s)v?([0-9]+\.[0-9]+(?:\.[0-9]+)?(?:[-+][0-9A-Za-z.-]+)?)(?:\s|$)`)

type cappedBuffer struct{ bytes.Buffer }

func (b *cappedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	remaining := 4096 - b.Len()
	if remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
		}
		_, _ = b.Buffer.Write(p)
	}
	return n, nil
}

// statusTimeout leaves room for a CLI that starts slowly while builds use the processor.
const statusTimeout = 20 * time.Second

func queryCommand(argv, env []string, output io.Writer) bool {
	if len(argv) == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), statusTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = env
	cmd.Stdout = output
	cmd.Stderr = io.Discard
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	err := cmd.Run()
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	return err == nil && ctx.Err() == nil
}
func login(w *writer, cfg Config) {
	env, err := environment(cfg, nil, os.TempDir())
	if err != nil {
		_ = w.send(message{Type: "error", Message: "login unavailable"})
		return
	}
	signed := cfg.NoLogin || queryCommand(cfg.Login, env, io.Discard)
	var out cappedBuffer
	var version string
	if queryCommand(cfg.Version, env, &out) {
		m := versionPattern.FindStringSubmatch(out.String())
		if len(m) == 2 {
			version = m[1]
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = json.NewEncoder(w.conn).Encode(struct {
		Type    string `json:"type"`
		Signed  bool   `json:"signed_in"`
		Version string `json:"version"`
	}{"login", signed, version})
}

// Healthcheck verifies that the server accepts and answers a protocol request.
func Healthcheck(socket string) error {
	c, err := net.DialTimeout("unix", socket, 2*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	if err = json.NewEncoder(c).Encode(message{Type: "health"}); err != nil {
		return err
	}
	var reply message
	if err = json.NewDecoder(c).Decode(&reply); err != nil {
		return err
	}
	if reply.Type != "health" {
		return io.ErrUnexpectedEOF
	}
	return nil
}
