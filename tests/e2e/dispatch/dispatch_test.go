//go:build e2e

// End-to-end proof of the dispatcher flow with the real images: dispatcher,
// Hermes, sandbox broker and the three proxies, a fake GitHub (API + git over
// HTTPS) and a fake LLM. Run it with tests/e2e/dispatch/run.sh.
package dispatch

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"testing"
	"time"
)

var (
	repo       = env("E2E_REPO", "octo-org/example")
	appBot     = env("E2E_APP_BOT", "factory-bot[bot]")
	owner      = env("E2E_OWNER", "owner")
	gitRoot    = env("E2E_GIT_ROOT", "/srv/git")
	hermesC    = env("E2E_HERMES_CONTAINER", "aitown-e2e-dispatch-hermes")
	dispatchC  = env("E2E_DISPATCHER_CONTAINER", "aitown-e2e-dispatch-dispatcher")
	brokerSock = env("E2E_BROKER_SOCKET", "/run/sandbox-broker/broker.sock")

	gh  *github
	llm *fakeLLM
	api *client
)

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func TestMain(m *testing.M) {
	if err := initRepo(); err != nil {
		fmt.Fprintln(os.Stderr, "repository:", err)
		os.Exit(1)
	}
	gh = newGitHub(repo, appBot, owner, gitRoot)
	llm = newLLM()
	if socket := os.Getenv("E2E_AGENTS_SOCKET"); socket != "" {
		if err := startRuntime(socket); err != nil {
			fmt.Fprintln(os.Stderr, "agent runtime:", err)
			os.Exit(1)
		}
	}

	dispatchURL, err := url.Parse(env("E2E_DISPATCH_URL", "http://dispatcher:8080"))
	if err != nil || dispatchURL.Host == "" {
		fmt.Fprintln(os.Stderr, "invalid dispatcher URL:", err)
		os.Exit(1)
	}
	dashboard := httputil.NewSingleHostReverseProxy(dispatchURL)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Host, "api.github.com") {
			gh.ServeHTTP(w, r)
			return
		}
		if r.Host == env("E2E_HOST", "localhost") {
			dashboard.ServeHTTP(w, r)
			return
		}
		gh.gitHandler(w, r)
	})
	cert, err := tls.LoadX509KeyPair(env("E2E_TLS_CERT", "/tls/server.crt"), env("E2E_TLS_KEY", "/tls/server.key"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "tls:", err)
		os.Exit(1)
	}
	ln, err := net.Listen("tcp", ":443")
	if err != nil {
		fmt.Fprintln(os.Stderr, "listen:", err)
		os.Exit(1)
	}
	go func() { _ = http.Serve(tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}}), mux) }()
	go func() { _ = http.ListenAndServe(":8080", llm) }()

	api = &client{base: env("E2E_DISPATCH_URL", "http://dispatcher:8080"),
		origin:   env("E2E_ORIGIN", "https://localhost"),
		host:     env("E2E_HOST", "localhost"),
		password: env("E2E_PASSWORD", "e2e-dispatcher-password")}
	if err := api.waitReady(2 * time.Minute); err != nil {
		fmt.Fprintln(os.Stderr, "dispatcher:", err)
		dump()
		os.Exit(1)
	}
	code := m.Run()
	if code != 0 {
		dump()
	}
	os.Exit(code)
}

// ---------------------------------------------------------------- repository

func git(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=e2e", "GIT_AUTHOR_EMAIL=e2e@example.com",
		"GIT_COMMITTER_NAME=e2e", "GIT_COMMITTER_EMAIL=e2e@example.com",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("git %v: %v: %s", args, err, out)
	}
	return string(out), nil
}

func initRepo() error {
	bare := path.Join(gitRoot, repo+".git")
	if err := os.MkdirAll(bare, 0o755); err != nil {
		return err
	}
	if _, err := git(bare, "init", "--bare", "--initial-branch=main"); err != nil {
		return err
	}
	if _, err := git(bare, "config", "http.receivepack", "true"); err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "e2e-work")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	if _, err := git(work, "init", "--initial-branch=main"); err != nil {
		return err
	}
	files := map[string]string{
		"factory.yaml": "sensitive_paths:\n  - src/payments\n",
		"src/app.txt":  "placeholder\n",
		"tests/run.sh": "#!/bin/sh\nset -eu\ngrep -qx hello \"$1\"\necho E2E_TEST_PASSED\n",
	}
	for name, body := range files {
		full := path.Join(work, name)
		if err := os.MkdirAll(path.Dir(full), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			return err
		}
	}
	if _, err := git(work, "add", "-A"); err != nil {
		return err
	}
	if _, err := git(work, "commit", "-m", "initial"); err != nil {
		return err
	}
	if _, err := git(work, "push", bare, "main:main"); err != nil {
		return err
	}
	_, err = git(bare, "symbolic-ref", "HEAD", "refs/heads/main")
	return err
}

func branchHead(t *testing.T, branch string) string {
	t.Helper()
	out, err := git(path.Join(gitRoot, repo+".git"), "rev-parse", "--verify", "refs/heads/"+branch)
	if err != nil {
		t.Fatalf("branch %s: %v", branch, err)
	}
	return strings.TrimSpace(out)
}

func branchFile(t *testing.T, branch, name string) string {
	t.Helper()
	out, err := git(path.Join(gitRoot, repo+".git"), "show", "refs/heads/"+branch+":"+name)
	if err != nil {
		t.Fatalf("file %s on %s: %v", name, branch, err)
	}
	return out
}

// ---------------------------------------------------------------- dispatcher API

type client struct {
	base, origin, host, password, cookie string
}

func (c *client) request(t *testing.T, method, p string, body any) (int, []byte, http.Header) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		encoded, _ := json.Marshal(body)
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequest(method, c.base+p, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = c.host
	req.Header.Set("Origin", c.origin)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.cookie != "" {
		req.Header.Set("Cookie", c.cookie)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, p, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, data, resp.Header
}

func (c *client) waitReady(timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		resp, err := http.Get(c.base + "/healthz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				if err := c.login(); err != nil {
					return err
				}
				return c.waitBoard(deadline)
			}
		}
		time.Sleep(2 * time.Second)
	}
	return fmt.Errorf("dispatcher never became ready")
}

// waitBoard waits for the first poll: a dispatcher that just started answers with an empty board marked stale.
func (c *client) waitBoard(deadline time.Time) error {
	for time.Now().Before(deadline) {
		req, _ := http.NewRequest("GET", c.base+"/api/v1/board", nil)
		req.Host = c.host
		req.Header.Set("Cookie", c.cookie)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			var board struct {
				Stale *bool `json:"stale"`
			}
			err = json.NewDecoder(resp.Body).Decode(&board)
			resp.Body.Close()
			if err == nil && resp.StatusCode == 200 && board.Stale != nil && !*board.Stale {
				return nil
			}
		}
		time.Sleep(time.Second)
	}
	return fmt.Errorf("the board never left its stale start")
}

func (c *client) login() error {
	body, _ := json.Marshal(map[string]string{"password": c.password})
	req, _ := http.NewRequest("POST", c.base+"/api/v1/login", bytes.NewReader(body))
	req.Host = c.host
	req.Header.Set("Origin", c.origin)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 204 {
		return fmt.Errorf("login returned %d", resp.StatusCode)
	}
	for _, cookie := range resp.Cookies() {
		if cookie.Name == "factory_session" {
			c.cookie = cookie.Name + "=" + cookie.Value
		}
	}
	if c.cookie == "" {
		return fmt.Errorf("login returned no session cookie")
	}
	return nil
}

func (c *client) json(t *testing.T, method, p string, body any, want int) map[string]any {
	t.Helper()
	status, data, _ := c.request(t, method, p, body)
	if status != want {
		t.Fatalf("%s %s: status %d (want %d): %s", method, p, status, want, data)
	}
	if len(data) == 0 {
		return nil
	}
	var out map[string]any
	if json.Unmarshal(data, &out) != nil {
		t.Fatalf("%s %s: invalid JSON: %s", method, p, data)
	}
	return out
}

func (c *client) itemPath(n int) string {
	ownerName, name, _ := strings.Cut(repo, "/")
	return "/api/v1/items/" + ownerName + "/" + name + "/" + strconv.Itoa(n)
}

func (c *client) board(t *testing.T) []map[string]any {
	t.Helper()
	data := c.json(t, "GET", "/api/v1/board", nil, 200)
	items, _ := data["items"].([]any)
	out := make([]map[string]any, 0, len(items))
	for _, raw := range items {
		if item, ok := raw.(map[string]any); ok {
			out = append(out, item)
		}
	}
	return out
}

func (c *client) item(t *testing.T, n int) map[string]any {
	t.Helper()
	for _, item := range c.board(t) {
		if number, _ := item["number"].(float64); int(number) == n {
			return item
		}
	}
	t.Fatalf("item %d is not on the board", n)
	return nil
}

func (c *client) detail(t *testing.T, n int) map[string]any {
	t.Helper()
	return c.json(t, "GET", c.itemPath(n), nil, 200)
}

func (c *client) create(t *testing.T, kind, title, body string) int {
	t.Helper()
	item := c.json(t, "POST", "/api/v1/items", map[string]string{"repo": repo, "title": title,
		"body": body, "type": kind, "priority": "medium"}, 201)
	number, _ := item["number"].(float64)
	return int(number)
}

func (c *client) answer(t *testing.T, n int, runID, answer string) map[string]any {
	t.Helper()
	return c.json(t, "POST", c.itemPath(n)+"/answer", map[string]string{"run_id": runID, "answer": answer}, 202)
}

func (c *client) move(t *testing.T, n int, from, to string) {
	t.Helper()
	c.json(t, "POST", c.itemPath(n)+"/move", map[string]string{"to": to, "from": from}, 200)
}

func str(item map[string]any, key string) string {
	value, _ := item[key].(string)
	return value
}

func runState(item map[string]any) string {
	run, _ := item["run"].(map[string]any)
	if run == nil {
		return ""
	}
	state, _ := run["state"].(string)
	return state
}

func runRole(item map[string]any) string {
	run, _ := item["run"].(map[string]any)
	if run == nil {
		return ""
	}
	role, _ := run["role"].(string)
	return role
}

func pullCount() int {
	gh.mu.Lock()
	defer gh.mu.Unlock()
	return len(gh.pulls)
}

func dump() {
	for _, name := range []string{dispatchC, hermesC} {
		out, err := exec.Command("docker", "logs", "--tail", "60", name).CombinedOutput()
		fmt.Fprintf(os.Stderr, "=== %s logs ===\n%s\n%v\n", name, out, err)
	}
}

func dockerExec(t *testing.T, container string, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", append([]string{"exec", container}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker exec %s: %v: %s", container, err, out)
	}
	return string(out)
}

// ---------------------------------------------------------------- broker

type unixClient struct{ socket string }

func (u unixClient) call(t *testing.T, method, route string, body any) map[string]any {
	t.Helper()
	conn, err := net.Dial("unix", u.socket)
	if err != nil {
		t.Fatalf("broker socket: %v", err)
	}
	defer conn.Close()
	var reader io.Reader
	if body != nil {
		encoded, _ := json.Marshal(body)
		reader = bytes.NewReader(encoded)
	}
	req, _ := http.NewRequest(method, "http://broker"+route, reader)
	req.Header.Set("Content-Type", "application/json")
	if err := req.Write(conn); err != nil {
		t.Fatalf("broker write: %v", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		t.Fatalf("broker read: %v", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		t.Fatalf("broker %s %s: %d %s", method, route, resp.StatusCode, data)
	}
	var out map[string]any
	_ = json.Unmarshal(data, &out)
	return out
}

func sandbox(t *testing.T) (string, func()) {
	t.Helper()
	u := unixClient{socket: brokerSock}
	created := u.call(t, "POST", "/v1/sandboxes", map[string]any{"task_id": "e2eprobe", "ttl_seconds": 120})
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatalf("broker returned no sandbox id: %v", created)
	}
	if created["runtime"] != "runsc" {
		t.Fatalf("broker probe did not start under runsc: %v", created)
	}
	return id, func() { u.call(t, "DELETE", "/v1/sandboxes/"+id, nil) }
}

func sandboxExec(t *testing.T, id, script string) string {
	t.Helper()
	u := unixClient{socket: brokerSock}
	out := u.call(t, "POST", "/v1/sandboxes/"+id+"/exec", map[string]any{
		"command": []string{"bash", "-c", script}, "timeout_seconds": 60})
	if out["exit_code"] != float64(0) {
		t.Fatalf("sandbox probe failed: %v", out)
	}
	stdout, _ := out["stdout"].(string)
	return stdout
}
