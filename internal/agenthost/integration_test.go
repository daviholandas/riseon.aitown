package agenthost_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agenthost"
	"github.com/daviholandas/riseon.aitown/internal/agentrt"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/hostclient"
)

type fixture struct {
	host, fake, socket, root string
	cmd                      *exec.Cmd
}

func build(t *testing.T) *fixture {
	t.Helper()
	tmp, err := os.MkdirTemp("", "aht-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(tmp) })
	f := &fixture{host: filepath.Join(tmp, "host"), fake: filepath.Join(tmp, "fake"), socket: filepath.Join(tmp, "host.sock"), root: filepath.Join(tmp, "work")}
	for out, pkg := range map[string]string{f.host: "../../cmd/agent-host", f.fake: "./testdata/fake"} {
		c := exec.Command("go", "build", "-o", out, pkg)
		if b, e := c.CombinedOutput(); e != nil {
			t.Fatalf("build: %v: %s", e, b)
		}
	}
	return f
}
func (f *fixture) start(t *testing.T, program string) {
	t.Helper()
	cfg := agenthost.Config{Program: program, AllowEnv: []string{"OPTION"}, Env: map[string]string{"HOST_BINARY": f.host}, Login: []string{f.fake, "login"}, Version: []string{f.fake, "version"}, MaxProcesses: 20}
	data, _ := json.Marshal(cfg)
	path := filepath.Join(filepath.Dir(f.host), "config.json")
	if e := os.WriteFile(path, data, 0600); e != nil {
		t.Fatal(e)
	}
	f.cmd = exec.Command(f.host)
	f.cmd.Env = append(os.Environ(), "AGENT_HOST_CONFIG="+path, "AGENT_HOST_SOCKET="+f.socket, "AGENT_HOST_WORK_ROOT="+f.root)
	if e := f.cmd.Start(); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		if f.cmd.Process != nil {
			_ = f.cmd.Process.Signal(syscall.SIGTERM)
			_ = f.cmd.Wait()
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if agenthost.Healthcheck(f.socket) == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("host did not start")
}
func launch(t *testing.T, f *fixture, mode string, extra ...string) agentrt.Process {
	t.Helper()
	p, e := hostclient.New(f.socket).Launch(context.Background(), agentrt.LaunchSpec{Args: func(string) []string { return append([]string{mode}, extra...) }})
	if e != nil {
		t.Fatal(e)
	}
	return p
}
func done(t *testing.T, p agentrt.Process) {
	t.Helper()
	select {
	case <-p.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("process did not end")
	}
}
func lines(p agentrt.Process) []string {
	var out []string
	for b := range p.Lines() {
		out = append(out, string(b))
	}
	return out
}
func TestHostProcesses(t *testing.T) {
	f := build(t)
	f.start(t, f.fake)
	h := hostclient.New(f.socket)
	t.Run("lines and files", func(t *testing.T) {
		p, e := h.Launch(context.Background(), agentrt.LaunchSpec{Files: map[string][]byte{"sub/input": []byte("file contents")}, Args: func(string) []string { return []string{"echo", "sub/input"} }})
		if e != nil {
			t.Fatal(e)
		}
		if string(<-p.Lines()) != "file contents" {
			t.Fatal("file contents")
		}
		if e = p.WriteLine([]byte("hello")); e != nil {
			t.Fatal(e)
		}
		if string(<-p.Lines()) != "hello" {
			t.Fatal("stdin")
		}
		dir := p.WorkDir()
		p.Kill()
		done(t, p)
		if _, e = os.Stat(dir); !os.IsNotExist(e) {
			t.Fatal("work directory not removed")
		}
	})
	t.Run("the endpoint in a file", func(t *testing.T) {
		p, e := h.Launch(context.Background(), agentrt.LaunchSpec{MCP: agentrt.MCPStdio, Files: map[string][]byte{"sub/input": []byte(`{"args":["mcp","{{mcp}}"]}`)}, Args: func(string) []string { return []string{"echo", "sub/input"} }})
		if e != nil {
			t.Fatal(e)
		}
		defer p.Kill()
		if got := string(<-p.Lines()); got != `{"args":["mcp","`+p.MCPEndpoint()+`"]}` {
			t.Fatalf("file %s", got)
		}
	})
	t.Run("large and many lines", func(t *testing.T) {
		p := launch(t, f, "flood")
		out := lines(p)
		done(t, p)
		if p.ExitCode() != 0 || len(out) != 5001 || len(out[0]) != 1<<20 || out[5000] != "4999" {
			t.Fatalf("exit %d count %d", p.ExitCode(), len(out))
		}
		if len(p.Stderr()) > 65536 || len(p.Stderr()) == 0 {
			t.Fatal("stderr bound")
		}
	})
	t.Run("refused inputs", func(t *testing.T) {
		for _, spec := range []agentrt.LaunchSpec{{Env: map[string]string{"NO": "x"}}, {Files: map[string][]byte{"../outside": []byte("x")}}} {
			if _, e := h.Launch(context.Background(), spec); e == nil {
				t.Fatal("start accepted")
			}
		}
	})
	t.Run("login", func(t *testing.T) {
		state, e := h.Login(context.Background())
		if e != nil || !state.SignedIn || state.Version != "1.2.3" {
			t.Fatalf("login %+v %v", state, e)
		}
	})
	t.Run("concurrency", func(t *testing.T) {
		var ps []agentrt.Process
		dirs := map[string]bool{}
		endpoints := map[string]bool{}
		for i := 0; i < 6; i++ {
			p, e := h.Launch(context.Background(), agentrt.LaunchSpec{MCP: agentrt.MCPStdio, Args: func(string) []string { return []string{"wait"} }})
			if e != nil {
				t.Fatal(e)
			}
			if endpoints[p.MCPEndpoint()] {
				t.Fatal("duplicate endpoint")
			}
			endpoints[p.MCPEndpoint()] = true
			ps = append(ps, p)
			if dirs[p.WorkDir()] {
				t.Fatal("duplicate working directory")
			}
			dirs[p.WorkDir()] = true
		}
		for _, p := range ps {
			p.Kill()
		}
		for _, p := range ps {
			done(t, p)
		}
	})
	t.Run("kill with blocked stdin", func(t *testing.T) {
		p := launch(t, f, "wait")
		if e := p.WriteLine([]byte(strings.Repeat("x", 1<<20))); e != nil {
			t.Fatal(e)
		}
		p.Kill()
		done(t, p)
	})
	t.Run("escaped child", func(t *testing.T) {
		p := launch(t, f, "escape")
		v := string(<-p.Lines())
		pid, e := strconv.Atoi(v)
		if e != nil {
			t.Fatal(v)
		}
		p.Kill()
		done(t, p)
		if e = syscall.Kill(pid, 0); e != syscall.ESRCH {
			t.Fatalf("child still exists: %v", e)
		}
	})
	t.Run("connection lost", func(t *testing.T) {
		c, e := net.Dial("unix", f.socket)
		if e != nil {
			t.Fatal(e)
		}
		_ = json.NewEncoder(c).Encode(map[string]any{"type": "start", "args": []string{"escape"}})
		dec := json.NewDecoder(c)
		var first struct {
			WorkDir string `json:"work_dir"`
		}
		if dec.Decode(&first) != nil {
			t.Fatal("no start")
		}
		var out struct {
			Data string `json:"data"`
		}
		if dec.Decode(&out) != nil {
			t.Fatal("no child")
		}
		pid, e := strconv.Atoi(out.Data)
		if e != nil {
			t.Fatal(e)
		}
		c.Close()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			_, err := os.Stat(first.WorkDir)
			if os.IsNotExist(err) && syscall.Kill(pid, 0) == syscall.ESRCH {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("disconnect left process or work directory")
	})
}
func TestStartFailure(t *testing.T) {
	f := build(t)
	f.start(t, filepath.Join(filepath.Dir(f.fake), "missing"))
	_, e := hostclient.New(f.socket).Launch(context.Background(), agentrt.LaunchSpec{})
	if e == nil {
		t.Fatal("missing program accepted")
	}
}
func TestMCP(t *testing.T) {
	f := build(t)
	f.start(t, f.fake)
	for _, kind := range []agentrt.MCPTransport{agentrt.MCPStdio, agentrt.MCPHTTP} {
		t.Run(string(kind), func(t *testing.T) {
			released := make(chan struct{})
			var once sync.Once
			handler := func(ctx context.Context, data json.RawMessage) json.RawMessage {
				var m struct {
					ID     int    `json:"id"`
					Method string `json:"method"`
				}
				_ = json.Unmarshal(data, &m)
				if m.Method == "slow" {
					select {
					case <-released:
					case <-ctx.Done():
						return nil
					}
				}
				if m.Method == "cancel" {
					once.Do(func() { close(released) })
				}
				if m.ID == 0 {
					return nil
				}
				b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": "ok"})
				return b
			}
			spec := agentrt.LaunchSpec{MCP: kind, Handler: handler, Args: func(endpoint string) []string { return []string{"mcp-" + string(kind), endpoint} }}
			p, e := hostclient.New(f.socket).Launch(context.Background(), spec)
			if e != nil {
				t.Fatal(e)
			}
			out := lines(p)
			done(t, p)
			if len(out) != 2 || p.ExitCode() != 0 {
				t.Fatalf("MCP output %v exit %d", out, p.ExitCode())
			}
			for _, s := range out {
				if !strings.Contains(s, `"result":"ok"`) {
					t.Fatal(s)
				}
			}
		})
	}
}

var _ = fmt.Sprint

func TestEndpointRestrictions(t *testing.T) {
	f := build(t)
	f.start(t, f.fake)
	h := hostclient.New(f.socket)
	b, e := h.Launch(context.Background(), agentrt.LaunchSpec{MCP: agentrt.MCPStdio, Args: func(string) []string { return []string{"wait"} }})
	if e != nil {
		t.Fatal(e)
	}
	a := launch(t, f, "probe", b.MCPEndpoint())
	out := lines(a)
	done(t, a)
	if len(out) != 1 || out[0] != "refused" {
		t.Fatalf("cross-run socket access: %v", out)
	}
	b.Kill()
	done(t, b)
	p, e := h.Launch(context.Background(), agentrt.LaunchSpec{MCP: agentrt.MCPHTTP, Args: func(string) []string { return []string{"wait"} }})
	if e != nil {
		t.Fatal(e)
	}
	defer p.Kill()
	u, e := url.Parse(p.MCPEndpoint())
	if e != nil {
		t.Fatal(e)
	}
	u.Path = "/wrong"
	r, e := http.Post(u.String(), "application/json", strings.NewReader(`{}`))
	if e != nil {
		t.Fatal(e)
	}
	r.Body.Close()
	if r.StatusCode != http.StatusNotFound {
		t.Fatalf("wrong path: %d", r.StatusCode)
	}
	req, _ := http.NewRequest("POST", p.MCPEndpoint(), strings.NewReader(`{}`))
	req.Header.Set("Origin", "https://example.invalid")
	r, e = http.DefaultClient.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	r.Body.Close()
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("origin: %d", r.StatusCode)
	}
	p.Kill()
	done(t, p)
}

func TestHostCrashCleanup(t *testing.T) {
	f := build(t)
	f.start(t, f.fake)
	p := launch(t, f, "escape")
	pid, e := strconv.Atoi(string(<-p.Lines()))
	if e != nil {
		t.Fatal(e)
	}
	if e = f.cmd.Process.Kill(); e != nil {
		t.Fatal(e)
	}
	done(t, p)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if syscall.Kill(pid, 0) == syscall.ESRCH {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("escaped child survived host crash")
}
func TestStartupCleanup(t *testing.T) {
	f := build(t)
	stale := filepath.Join(f.root, "stale")
	if e := os.MkdirAll(stale, 0700); e != nil {
		t.Fatal(e)
	}
	f.start(t, f.fake)
	if _, e := os.Stat(stale); !os.IsNotExist(e) {
		t.Fatal("stale directory remains")
	}
	c := exec.Command(f.host, "healthcheck")
	c.Env = append(os.Environ(), "AGENT_HOST_SOCKET="+f.socket)
	if e := c.Run(); e != nil {
		t.Fatal("healthcheck failed", e)
	}
}
