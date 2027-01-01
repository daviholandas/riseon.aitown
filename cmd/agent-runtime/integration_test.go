package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/hostclient"
)

type integrationTools struct {
	mu    sync.Mutex
	value string
}

func (*integrationTools) List() []agentrt.Tool {
	return []agentrt.Tool{{Name: "sandbox_run_command", InputSchema: json.RawMessage(`{"type":"object"}`)}}
}
func (t *integrationTools) Call(_ context.Context, _, _ string, args json.RawMessage) agentrt.ToolResult {
	t.mu.Lock()
	defer t.mu.Unlock()
	var a struct {
		Command string `json:"command"`
	}
	_ = json.Unmarshal(args, &a)
	if strings.HasPrefix(a.Command, "printf %s ") {
		t.value = strings.Fields(a.Command)[2]
	}
	return agentrt.ToolResult{Text: t.value}
}
func (*integrationTools) Cancel(string) {}
func (*integrationTools) CancelAll()    {}

type integrationBox struct {
	tools        integrationTools
	end, notices chan struct{}
}

func (b *integrationBox) Tools() agentrt.Tools          { return &b.tools }
func (b *integrationBox) Ended() <-chan struct{}        { return b.end }
func (b *integrationBox) EndReason() agentrt.SandboxEnd { return agentrt.EndLost }
func (*integrationBox) Notices() <-chan string          { return nil }
func (*integrationBox) Close(context.Context) error     { return nil }

type integrationSandboxes struct{}

func (integrationSandboxes) Open(context.Context, agentrt.SandboxRequest) (agentrt.Sandbox, error) {
	return &integrationBox{end: make(chan struct{})}, nil
}
func (integrationSandboxes) Remove(context.Context, string) error { return nil }

type integrationConnector struct{}

func (integrationConnector) CLI() agentrt.CLI { return agentrt.Claude }
func (integrationConnector) Start(ctx context.Context, req agentrt.StartRequest) (agentrt.Session, error) {
	mode := "run"
	if req.Prompt == "hold" {
		mode = "hold"
	}
	p, err := req.Host.Launch(ctx, agentrt.LaunchSpec{RunID: req.RunID, MCP: agentrt.MCPHTTP, Handler: req.MCP, Args: func(endpoint string) []string { return []string{mode, endpoint} }})
	if err != nil {
		return nil, err
	}
	return &integrationSession{process: p}, nil
}

type integrationSession struct{ process agentrt.Process }

func (*integrationSession) Send(context.Context, agentrt.Message) (agentrt.Delivery, error) {
	return agentrt.Sent, nil
}
func (s *integrationSession) Cancel(context.Context) error       { s.process.Kill(); return nil }
func (*integrationSession) Prompt(context.Context, string) error { return fmt.Errorf("no retry") }
func (s *integrationSession) Close()                             { s.process.Kill() }
func (s *integrationSession) Wait(ctx context.Context) (agentrt.Outcome, error) {
	var text string
	for {
		select {
		case line, ok := <-s.process.Lines():
			if ok {
				text = string(line)
			} else {
				<-s.process.Done()
				if s.process.ExitCode() != 0 {
					return agentrt.Outcome{}, &agentrt.Error{Kind: agentrt.FailInfra, Message: "host process ended"}
				}
				return agentrt.Outcome{Text: text}, nil
			}
		case <-ctx.Done():
			return agentrt.Outcome{}, ctx.Err()
		}
	}
}
func TestRuntimeRealHost(t *testing.T) {
	dir := t.TempDir()
	host := filepath.Join(dir, "host")
	fake := filepath.Join(dir, "fake")
	for path, pkg := range map[string]string{host: "../agent-host", fake: "./testdata/fakecli"} {
		if out, err := exec.Command("go", "build", "-o", path, pkg).CombinedOutput(); err != nil {
			t.Fatalf("build %v %s", err, out)
		}
	}
	sock := filepath.Join(dir, "h.sock")
	config, _ := json.Marshal(map[string]any{"program": fake, "max_processes": 10, "login": []string{fake, "login"}, "version": []string{fake, "version"}})
	cfg := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfg, config, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(host)
	cmd.Env = append(os.Environ(), "AGENT_HOST_CONFIG="+cfg, "AGENT_HOST_SOCKET="+sock, "AGENT_HOST_WORK_ROOT="+filepath.Join(dir, "work"))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	for until := time.Now().Add(5 * time.Second); ; {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		if time.Now().After(until) {
			t.Fatal("host unavailable")
		}
		time.Sleep(10 * time.Millisecond)
	}
	rt, err := agentrt.New(agentrt.Config{StateDir: filepath.Join(dir, "state"), ProfilesDir: filepath.Join("..", "..", "factory", "profiles"), Sandboxes: integrationSandboxes{}, Hosts: map[agentrt.CLI]agentrt.Host{agentrt.Claude: hostclient.New(sock)}, Connectors: map[agentrt.CLI]agentrt.Connector{agentrt.Claude: integrationConnector{}}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rt.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go rt.ServeUnix(ctx, path)
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}}
	call := func(method, url string, body any) (int, []byte) {
		data, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, "http://x"+url, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		resp, e := client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}
	for until := time.Now().Add(5 * time.Second); ; {
		if _, err := os.Stat(path); err == nil {
			_, b := call("GET", "/clis", nil)
			if bytes.Contains(b, []byte(`"signed_in":true`)) {
				break
			}
		}
		if time.Now().After(until) {
			t.Fatal("login unavailable")
		}
		time.Sleep(20 * time.Millisecond)
	}
	status, b := call("POST", "/clis/claude/check", map[string]string{"model": ""})
	if status != 200 || !bytes.Contains(b, []byte(`"check_ok":true`)) {
		t.Fatalf("check %d %s", status, b)
	}
	run := func(id, prompt string) {
		status, b := call("POST", "/runs", map[string]any{"id": id, "role": "engineer", "cli": "claude", "prompt": prompt})
		if status != 202 {
			t.Fatalf("run %d %s", status, b)
		}
	}
	wait := func(id, state string) {
		for until := time.Now().Add(5 * time.Second); time.Now().Before(until); {
			_, b := call("GET", "/runs/"+id, nil)
			if bytes.Contains(b, []byte(`"state":"`+state+`"`)) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("%s not %s", id, state)
	}
	id1 := "00000000000000000000000001"
	run(id1, "normal")
	wait(id1, "succeeded")
	id2 := "00000000000000000000000002"
	run(id2, "hold")
	call("DELETE", "/runs/"+id2, nil)
	wait(id2, "stopped")
	id3 := "00000000000000000000000003"
	run(id3, "hold")
	time.Sleep(100 * time.Millisecond)
	_ = cmd.Process.Kill()
	wait(id3, "failed")
}
