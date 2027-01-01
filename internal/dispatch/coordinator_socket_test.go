package dispatch

import (
	"context"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCoordinatorAndTelegramSocketKeysAreSeparate(t *testing.T) {
	s, _, telegram, _, _ := newTelegramTestService(t)
	coordinator := coordinatorTestHandler(t, s)
	type socketServer struct {
		path     string
		server   *http.Server
		listener net.Listener
	}
	start := func(name string, handler http.Handler) socketServer {
		path := filepath.Join(t.TempDir(), name+".sock")
		listener, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		server := &http.Server{Handler: handler, ReadHeaderTimeout: time.Second}
		go func() { _ = server.Serve(listener) }()
		t.Cleanup(func() { _ = server.Close(); _ = listener.Close() })
		return socketServer{path, server, listener}
	}
	cs, ts := start("coordinator", coordinator), start("telegram", telegram)
	call := func(path, method, route, key, body string) int {
		transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		}}
		defer transport.CloseIdleConnections()
		req, err := http.NewRequest(method, "http://unix"+route, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := (&http.Client{Transport: transport, Timeout: time.Second}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if status := call(cs.path, "GET", "/v1/board", testTelegramKey, ""); status != 403 {
		t.Fatalf("Telegram key on coordinator: %d", status)
	}
	body := `{"owner":424242,"update":1,"command":"ajuda","args":""}`
	if status := call(ts.path, "POST", "/v1/command", coordinatorTestKey, body); status != 403 {
		t.Fatalf("coordinator key on Telegram: %d", status)
	}
	if status := call(cs.path, "GET", "/v1/board", coordinatorTestKey, ""); status != 200 {
		t.Fatalf("coordinator key: %d", status)
	}
	if status := call(ts.path, "POST", "/v1/command", testTelegramKey, body); status != 200 {
		t.Fatalf("Telegram key: %d", status)
	}
}
