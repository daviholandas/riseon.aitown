package hostclient

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

func listener(t *testing.T) (string, net.Listener) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "host.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return path, l
}
func TestLaunchAndMessages(t *testing.T) {
	path, l := listener(t)
	failure := make(chan string, 1)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			failure <- err.Error()
			return
		}
		defer conn.Close()
		dec := json.NewDecoder(bufio.NewReader(conn))
		enc := json.NewEncoder(conn)
		var start message
		if dec.Decode(&start) != nil || len(start.Args) != 1 || start.Args[0] != "--mcp={{mcp}}" {
			failure <- "bad start"
			return
		}
		_ = enc.Encode(message{Type: "started", MCP: "endpoint", WorkDir: "work"})
		raw := json.RawMessage(`{"id":1,"method":"test"}`)
		_ = enc.Encode(message{Type: "mcp", Conn: "1", Data: raw})
		var reply message
		if dec.Decode(&reply) != nil || reply.Conn != "1" || string(reply.Data) != `{"id":1,"result":true}` {
			failure <- "bad MCP reply"
			return
		}
		data, _ := json.Marshal(strings.Repeat("x", 1<<20))
		_ = enc.Encode(message{Type: "stdout", Data: data})
		data, _ = json.Marshal("diagnostic")
		_ = enc.Encode(message{Type: "stderr", Data: data})
		_ = enc.Encode(message{Type: "exit", Code: 7})
		failure <- ""
	}()
	p, err := New(path).Launch(context.Background(), agentrt.LaunchSpec{Args: func(s string) []string { return []string{"--mcp=" + s} }, MCP: agentrt.MCPStdio, Handler: func(_ context.Context, _ json.RawMessage) json.RawMessage {
		return json.RawMessage(`{"id":1,"result":true}`)
	}})
	if err != nil {
		t.Fatal(err)
	}
	if p.MCPEndpoint() != "endpoint" || p.WorkDir() != "work" {
		t.Fatal("incorrect start metadata")
	}
	line := <-p.Lines()
	if len(line) != 1<<20 {
		t.Fatalf("line length %d", len(line))
	}
	<-p.Done()
	if p.ExitCode() != 7 || p.Stderr() != "diagnostic\n" {
		t.Fatalf("exit %d stderr %q", p.ExitCode(), p.Stderr())
	}
	if msg := <-failure; msg != "" {
		t.Fatal(msg)
	}
}
func TestDisconnectAndUnavailable(t *testing.T) {
	path, l := listener(t)
	go func() {
		c, e := l.Accept()
		if e != nil {
			return
		}
		defer c.Close()
		var m message
		_ = json.NewDecoder(c).Decode(&m)
		_ = json.NewEncoder(c).Encode(message{Type: "started"})
	}()
	p, e := New(path).Launch(context.Background(), agentrt.LaunchSpec{})
	if e != nil {
		t.Fatal(e)
	}
	select {
	case <-p.Done():
		if p.ExitCode() != -1 {
			t.Fatal("disconnect must fail")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("disconnect hung")
	}
	_, e = New(filepath.Join(t.TempDir(), "missing")).Launch(context.Background(), agentrt.LaunchSpec{})
	if x, ok := e.(*agentrt.Error); !ok || x.Kind != agentrt.FailInfra {
		t.Fatalf("unexpected error: %v", e)
	}
}
func TestLoginOutput(t *testing.T) {
	path, l := listener(t)
	go func() {
		c, e := l.Accept()
		if e != nil {
			return
		}
		defer c.Close()
		var m message
		_ = json.NewDecoder(c).Decode(&m)
		_, _ = c.Write([]byte(`{"type":"login","signed_in":true,"version":"1"}` + "\n"))
	}()
	state, err := New(path).Login(context.Background())
	if err != nil || !state.SignedIn || state.Version != "1" {
		t.Fatalf("login: %+v %v", state, err)
	}
}

func TestMCPCallsRunConcurrently(t *testing.T) {
	path, l := listener(t)
	finished := make(chan string, 1)
	release := make(chan struct{})
	go func() {
		c, e := l.Accept()
		if e != nil {
			finished <- e.Error()
			return
		}
		defer c.Close()
		dec, enc := json.NewDecoder(c), json.NewEncoder(c)
		var m message
		if dec.Decode(&m) != nil {
			finished <- "start read failed"
			return
		}
		_ = enc.Encode(message{Type: "started"})
		_ = enc.Encode(message{Type: "mcp", Conn: "slow", Data: json.RawMessage(`{"method":"slow"}`)})
		_ = enc.Encode(message{Type: "mcp", Conn: "cancel", Data: json.RawMessage(`{"method":"cancel"}`)})
		if dec.Decode(&m) != nil || m.Conn != "cancel" {
			finished <- "cancel did not pass slow call"
			return
		}
		close(release)
		if dec.Decode(&m) != nil || m.Conn != "slow" {
			finished <- "slow call did not finish"
			return
		}
		_ = enc.Encode(message{Type: "exit"})
		finished <- ""
	}()
	p, e := New(path).Launch(context.Background(), agentrt.LaunchSpec{Handler: func(_ context.Context, data json.RawMessage) json.RawMessage {
		if strings.Contains(string(data), "slow") {
			<-release
		}
		return json.RawMessage(`{"result":true}`)
	}})
	if e != nil {
		t.Fatal(e)
	}
	select {
	case <-p.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("concurrent MCP calls hung")
	}
	if msg := <-finished; msg != "" {
		t.Fatal(msg)
	}
}
