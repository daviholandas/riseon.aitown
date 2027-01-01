package agenthost

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

func environment(c Config, requested map[string]string, workDir string) ([]string, error) {
	allowed := map[string]bool{}
	for _, k := range c.AllowEnv {
		allowed[k] = true
	}
	env := make([]string, 0, len(c.Env)+len(requested))
	for k, v := range c.Env {
		env = append(env, k+"="+strings.ReplaceAll(v, "{{work_dir}}", workDir))
	}
	for k, v := range requested {
		if !allowed[k] || !validEnv(k) || strings.ContainsRune(v, 0) {
			return nil, errors.New("variable refused")
		}
		env = append(env, k+"="+v)
	}
	return env, nil
}
func run(conn net.Conn, s *bufio.Scanner, w *writer, root string, cfg Config, req message) error {
	dir, err := os.MkdirTemp(root, "run-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	env, err := environment(cfg, req.Env, dir)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "tmp")
	if err = os.Mkdir(tmp, 0700); err != nil {
		return err
	}
	filtered := env[:0]
	for _, entry := range env {
		if !strings.HasPrefix(entry, "TMPDIR=") {
			filtered = append(filtered, entry)
		}
	}
	env = append(filtered, "TMPDIR="+tmp)
	mcp, err := newMCP(req.MCP, dir, w)
	if err != nil {
		return err
	}
	defer mcp.close()
	for i := range req.Args {
		req.Args[i] = strings.ReplaceAll(req.Args[i], "{{mcp}}", mcp.endpoint)
	}
	// A CLI that reads its MCP servers only from a file gets the endpoint the same way as one that takes arguments.
	for name, data := range req.Files {
		req.Files[name] = bytes.ReplaceAll(data, []byte("{{mcp}}"), []byte(mcp.endpoint))
	}
	if err = makeFiles(dir, req.Files); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	ctlR, ctlW, err := os.Pipe()
	if err != nil {
		return err
	}
	defer ctlR.Close()
	defer ctlW.Close()
	statusR, statusW, err := os.Pipe()
	if err != nil {
		return err
	}
	defer statusR.Close()
	defer statusW.Close()
	args := append([]string{"__supervise", cfg.Program}, req.Args...)
	cmd := exec.Command(exe, args...)
	cmd.Env = env
	cmd.Dir = dir
	cmd.ExtraFiles = []*os.File{ctlR, statusW}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	mcp.setSupervisor(cmd.Process.Pid)
	ctlR.Close()
	statusW.Close()
	defer func() { ctlW.Close(); cmd.Wait() }()
	ready := make([]byte, 1)
	if _, err = io.ReadFull(statusR, ready); err != nil || ready[0] != 1 {
		return errors.New("start failed")
	}
	inputs, err := newInputQueue(tmp, stdin)
	if err != nil {
		return err
	}
	defer inputs.close()
	if err = w.send(message{Type: "started", WorkDir: dir, MCP: mcp.endpoint}); err != nil {
		return nil
	}
	var out sync.WaitGroup
	out.Add(2)
	forward := func(r io.Reader, kind string) {
		defer out.Done()
		sc := scan(r)
		for sc.Scan() {
			b, _ := json.Marshal(sc.Text())
			if w.send(message{Type: kind, Data: b}) != nil {
				conn.Close()
				return
			}
		}
		if sc.Err() != nil {
			conn.Close()
		}
	}
	go forward(stdout, "stdout")
	go forward(stderr, "stderr")
	ended := make(chan struct{})
	go func() { out.Wait(); close(ended) }()
	go func() {
		for s.Scan() {
			var m message
			if json.Unmarshal(s.Bytes(), &m) != nil {
				break
			}
			switch m.Type {
			case "stdin":
				var line string
				if json.Unmarshal(m.Data, &line) != nil || strings.ContainsAny(line, "\r\n") {
					break
				}
				if e := inputs.add(line); e != nil {
					ctlW.Close()
					conn.Close()
					return
				}
			case "mcp":
				mcp.reply(m.Conn, m.Data)
			case "kill":
				ctlW.Close()
				return
			}
		}
		ctlW.Close()
	}()
	<-ended
	// Wait for the supervisor before reporting exit; its exit code is the CLI code.
	err = cmd.Wait()
	ctlW.Close()
	code := 0
	if err != nil {
		code = -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
	}
	_ = os.RemoveAll(dir)
	_ = w.send(message{Type: "exit", Code: code})
	return nil
}
