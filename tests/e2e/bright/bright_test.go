//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// Test order matters where noted: Go runs tests in source order and the broker's concurrency limit is global,
// so every test deletes its sandboxes (t.Cleanup) before the next one starts. Never use t.Parallel here.

func TestBrokerHealth(t *testing.T) {
	waitForBroker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	code, raw, err := call(ctx, http.MethodGet, "/v1/sandboxes", nil)
	if err != nil || code != http.StatusOK {
		t.Fatalf("list: %d %v %s", code, err, raw)
	}
	var l struct {
		Sandboxes []sandboxInfo `json:"sandboxes"`
	}
	if err := json.Unmarshal(raw, &l); err != nil {
		t.Fatal(err)
	}
	if len(l.Sandboxes) != 0 {
		t.Fatalf("expected a clean broker before the suite, found %d sandboxes: %s", len(l.Sandboxes), raw)
	}
}

// Regression: exec used to die after 60 s (client/stream timeouts shorter than the exec window).
func TestLongExecSucceedsPast90Seconds(t *testing.T) {
	sb := newSandbox(t, "e2e-long", 256)
	start := time.Now()
	res := sb.exec(150, "bash", "-c", "sleep 95; echo finished-after-95s")
	elapsed := time.Since(start)
	mustOK(t, "long exec", res)
	if !strings.Contains(res.Stdout, "finished-after-95s") || res.TimedOut {
		t.Fatalf("long exec: stdout=%q timed_out=%v", res.Stdout, res.TimedOut)
	}
	if elapsed < 95*time.Second {
		t.Fatalf("exec returned after %s, before the command could have finished", elapsed)
	}
}

// processGone polls until pid is absent or a zombie (the sandbox's PID 1 is `sleep`, which never reaps).
func processGone(t *testing.T, sb *sandbox, pid string) {
	t.Helper()
	script := `pid=` + pid + `; for i in $(seq 1 20); do s=$(awk '{print $3}' /proc/$pid/stat 2>/dev/null || true); ` +
		`if [ -z "$s" ] || [ "$s" = Z ]; then echo gone; exit 0; fi; sleep 1; done; echo "still running: $s"; exit 1`
	res := sb.exec(60, "bash", "-c", script)
	if res.ExitCode != 0 {
		t.Fatalf("process %s survived the exec timeout: %q", pid, res.Stdout)
	}
}

func TestExecTimeoutKillsProcessTree(t *testing.T) {
	cases := []struct {
		name        string
		script      string
		wantExit    []int
		minSeconds  time.Duration
		maxSeconds  time.Duration
		description string
	}{
		{
			name: "sigterm",
			// A background child in the same process group must die with the command (timeout signals the group).
			script:     "sleep 600 & echo $! > child.pid; wait",
			wantExit:   []int{124},
			minSeconds: 4 * time.Second,
			maxSeconds: 25 * time.Second,
		},
		{
			name: "sigkill-after-grace",
			// TERM is ignored (and inherited by the child), so only `--kill-after` can end it, after ~10 s.
			script:     "trap '' TERM; sleep 600 & echo $! > child.pid; while :; do sleep 1; done",
			wantExit:   []int{137},
			minSeconds: 12 * time.Second,
			maxSeconds: 40 * time.Second,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sb := newSandbox(t, "e2e-to", 256)
			start := time.Now()
			res := sb.exec(4, "bash", "-c", tc.script)
			elapsed := time.Since(start)
			okExit := false
			for _, c := range tc.wantExit {
				okExit = okExit || res.ExitCode == c
			}
			if !okExit || !res.TimedOut {
				t.Fatalf("exit=%d timed_out=%v stdout=%q stderr=%q (want exit in %v, timed_out)", res.ExitCode, res.TimedOut, res.Stdout, res.Stderr, tc.wantExit)
			}
			if elapsed < tc.minSeconds || elapsed > tc.maxSeconds {
				t.Fatalf("exec took %s, want between %s and %s", elapsed, tc.minSeconds, tc.maxSeconds)
			}
			pidRes := sb.exec(10, "cat", "child.pid")
			mustOK(t, "read child pid", pidRes)
			pid := strings.TrimSpace(pidRes.Stdout)
			if !regexp.MustCompile(`^[0-9]+$`).MatchString(pid) {
				t.Fatalf("bad child pid %q", pid)
			}
			processGone(t, sb, pid)
			// The sandbox is still usable after a killed exec.
			mustOK(t, "sandbox usable after timeout", sb.exec(10, "true"))
		})
	}
}

func TestWorkspaceIsolationBetweenTasks(t *testing.T) {
	a := newSandbox(t, "e2e-iso-a", 256)
	b := newSandbox(t, "e2e-iso-b", 256)

	mustOK(t, "A writes", a.sh("echo secret-of-a > secret.txt && mkdir -p sub && echo nested > sub/n.txt"))

	// B only has its own subpath mounted: A's task directory does not exist for it at all.
	ls := b.sh("ls -A /workspaces")
	mustOK(t, "B lists /workspaces", ls)
	if strings.TrimSpace(ls.Stdout) != b.TaskID {
		t.Fatalf("B sees %q under /workspaces, want only %q", ls.Stdout, b.TaskID)
	}
	mustFail(t, "B reads A's file", b.sh("cat /workspaces/"+a.TaskID+"/secret.txt"))
	mustFail(t, "B lists A's dir", b.sh("ls /workspaces/"+a.TaskID))
	mustFail(t, "B creates A's dir", b.sh("mkdir -p /workspaces/"+a.TaskID+" && echo pwn > /workspaces/"+a.TaskID+"/pwn.txt"))
	mustFail(t, "B escapes via ..", b.sh("cat ../"+a.TaskID+"/secret.txt"))
	found := b.sh("find / -xdev \\( -path /proc -o -path /sys \\) -prune -o -name secret.txt -print 2>/dev/null; true")
	if strings.TrimSpace(found.Stdout) != "" {
		t.Fatalf("B found A's file elsewhere in its filesystem: %q", found.Stdout)
	}
	// B's own workspace is writable and invisible to A.
	mustOK(t, "B writes", b.sh("echo secret-of-b > mine.txt"))
	mustFail(t, "A reads B's file", a.sh("cat /workspaces/"+b.TaskID+"/mine.txt"))
	mustFail(t, "A reads B's file via ..", a.sh("cat ../"+b.TaskID+"/mine.txt"))

	// A's data is intact and still its own.
	got := a.sh("cat secret.txt sub/n.txt; ls -A")
	mustOK(t, "A rereads", got)
	if !strings.Contains(got.Stdout, "secret-of-a") || !strings.Contains(got.Stdout, "nested") || strings.Contains(got.Stdout, "pwn") {
		t.Fatalf("A's workspace was modified or lost: %q", got.Stdout)
	}

	// API-level guard: a workdir outside the task's own directory is rejected before reaching Docker.
	for _, wd := range []string{"../" + a.TaskID, "/workspaces/" + a.TaskID, "/etc", "sub/../../" + a.TaskID} {
		_, code := b.execRaw(execRequest{Command: []string{"true"}, Workdir: wd, TimeoutSeconds: 10})
		if code != http.StatusBadRequest {
			t.Errorf("exec with workdir %q: HTTP %d, want 400", wd, code)
		}
	}
}

func TestToolchainsReadOnlyAndCachePrivate(t *testing.T) {
	a := newSandbox(t, "e2e-cache-a", 256)
	b := newSandbox(t, "e2e-cache-b", 256)

	mounts := a.sh("cat /proc/mounts")
	mustOK(t, "mounts", mounts)
	var tc, cache string
	for _, line := range strings.Split(mounts.Stdout, "\n") {
		f := strings.Fields(line)
		if len(f) >= 4 && f[1] == "/toolchains" {
			tc = line
		}
		if len(f) >= 4 && f[1] == "/cache" {
			cache = line
		}
	}
	if tc == "" || !regexp.MustCompile(`(^|,)ro(,|$)`).MatchString(strings.Fields(tc)[3]) {
		t.Fatalf("/toolchains is not mounted read-only: %q", tc)
	}
	// gVisor exposes disk volume mounts through 9p; do not require a host filesystem type.
	if cache == "" || strings.Fields(cache)[2] == "tmpfs" {
		t.Fatalf("/cache must be a disk-backed mount, got %q", cache)
	}

	mustFail(t, "write /toolchains", a.sh("touch /toolchains/pwn"))
	mustFail(t, "write a shim", a.sh("echo '#!/bin/sh' >> /toolchains/shims/go"))
	mustFail(t, "write rootfs", a.sh("touch /etc/pwn"))

	mode := a.sh("stat -c '%a %u' /cache")
	mustOK(t, "stat /cache", mode)
	if strings.TrimSpace(mode.Stdout) != "700 1000" {
		t.Fatalf("/cache mode/owner = %q, want \"700 1000\"", mode.Stdout)
	}
	mustOK(t, "A writes caches", a.sh(`for v in GOCACHE GOPATH MISE_CACHE_DIR NPM_CONFIG_CACHE NUGET_PACKAGES NUGET_HTTP_CACHE_PATH DOTNET_CLI_HOME; do d="${!v}"; case "$d" in /cache/*) ;; *) echo "$v=$d not under /cache"; exit 1;; esac; mkdir -p "$d" && echo a > "$d/marker" || exit 1; done`))
	// /cache must alias only this task's persistent workspace directory, in both directions.
	mustOK(t, "cache aliases task disk directory", a.sh(`set -eu
test "$(cat .aitown-cache/nuget/marker)" = a
echo from-workspace > .aitown-cache/workspace-marker
test "$(cat /cache/workspace-marker)" = from-workspace`))
	mustOK(t, "cache has capacity beyond the former 1 GiB ceiling", a.sh(`set -euo pipefail
read -r blocks size available < <(stat -f -c '%b %S %a' /cache)
(( blocks * size > 1073741824 && available * size > 1073741824 ))`))

	// The home directory is on the same disk cache, with room and allowed to run programs: many tools unpack there.
	mustOK(t, "home on the disk, writable and executable", a.sh(`set -euo pipefail
test "$HOME" = /home/agent
test "$(stat -c '%a %u' "$HOME")" = "700 1000"
test "$(stat -f -c %T "$HOME")" != tmpfs
mkdir -p "$HOME/.local/bin" && printf '#!/bin/sh\necho ran\n' > "$HOME/.local/bin/probe" && chmod +x "$HOME/.local/bin/probe"
test "$("$HOME/.local/bin/probe")" = ran
test -x /cache/home/.local/bin/probe
dd if=/dev/zero of="$HOME/big" bs=1M count=400 status=none && rm "$HOME/big"`))

	// Private: B's /cache is a different task directory, holding only what the broker made for it.
	ls := b.sh("ls -A /cache")
	mustOK(t, "B lists /cache", ls)
	if strings.TrimSpace(ls.Stdout) != "home\ntmp" {
		t.Fatalf("B's fresh cache must hold only the broker's home and temporary directories, got %q", ls.Stdout)
	}
	mustOK(t, "temporary files go to the disk cache", b.sh(`set -euo pipefail
test "$TMPDIR" = /cache/tmp && test "$TMP" = /cache/tmp && test "$TEMP" = /cache/tmp
test -d "$TMPDIR" && test "$(stat -c %T "$TMPDIR")" != tmpfs
echo b > "$TMPDIR/from-b" && test -w /tmp && touch /tmp/usable && test -f /tmp/usable
echo "$JAVA_TOOL_OPTIONS" | grep -q -- "-Djava.io.tmpdir=/cache/tmp"`))
	mustFail(t, "B reads A's disk cache", b.sh("cat /workspaces/"+a.TaskID+"/.aitown-cache/nuget/marker"))
	mustOK(t, "B writes its own disk cache", b.sh("mkdir -p /cache/nuget; echo b > /cache/nuget/marker"))
	mustOK(t, "B cannot overwrite A's disk cache", a.sh(`test "$(cat /cache/nuget/marker)" = a`))
}

func goVersionFrom(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	m := regexp.MustCompile(`(?m)^go\s*=\s*"([0-9][0-9.]*)"`).FindStringSubmatch(string(raw))
	if m == nil {
		t.Fatalf("no go version in %s", path)
	}
	return m[1]
}

func TestMinimalGoToolchainBuilds(t *testing.T) {
	// The e2e-only mise config must track the production Go version.
	want := goVersionFrom(t, cfg.miseTOML)
	if prod := goVersionFrom(t, cfg.prodMiseTOML); prod != want {
		t.Fatalf("tests/e2e/bright/mise.e2e.toml pins go %s but nodes/bright/sandbox/mise.toml pins %s: update the e2e file", want, prod)
	}

	sb := newSandbox(t, "e2e-go", 1024)
	which := sb.sh("command -v go")
	mustOK(t, "locate go", which)
	if !strings.HasPrefix(strings.TrimSpace(which.Stdout), "/toolchains/") {
		t.Fatalf("go resolves to %q, want a path under the read-only /toolchains", which.Stdout)
	}
	ver := sb.sh("go version")
	mustOK(t, "go version", ver)
	if !strings.Contains(ver.Stdout, "go"+want) {
		t.Fatalf("go version = %q, want go%s", ver.Stdout, want)
	}

	build := sb.sh(`set -euo pipefail
printf 'module example.com/hello\n\ngo 1.27\n' > go.mod
cat > main.go <<'GO'
package main

import "fmt"

func main() { fmt.Println("hello from the read-only toolchain") }
GO
GOTOOLCHAIN=local GOFLAGS=-mod=mod go build -o hello .
./hello`)
	mustOK(t, "go build + run", build)
	if !strings.Contains(build.Stdout, "hello from the read-only toolchain") {
		t.Fatalf("built binary output = %q (stderr %q)", build.Stdout, build.Stderr)
	}
	// Build artifacts and module cache went to the task's private disk cache, not to /toolchains.
	cached := sb.sh("ls -A /cache/go-build | head -1")
	if strings.TrimSpace(strings.Split(cached.Stdout, "\n")[0]) == "" {
		t.Fatalf("GOCACHE /cache/go-build is empty after a build: %q", cached.Stdout)
	}
}

// Runs before the egress test on purpose: if the broker ever deleted the proxy, the egress test would fail.
func TestNonManagedContainersAreInvisible(t *testing.T) {
	for _, name := range []string{cfg.proxyContainer, cfg.brokerContainer, "definitely-not-a-container"} {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		code, _, err := call(ctx, http.MethodPost, "/v1/sandboxes/"+name+"/exec", execRequest{Command: []string{"id"}, TimeoutSeconds: 10})
		if err != nil || code != http.StatusNotFound {
			t.Errorf("exec on %q: HTTP %d err=%v, want 404", name, code, err)
		}
		code, _, err = call(ctx, http.MethodDelete, "/v1/sandboxes/"+name, nil)
		cancel()
		if err != nil || code != http.StatusNotFound {
			t.Errorf("delete %q: HTTP %d err=%v, want 404", name, code, err)
		}
	}
}

// curl in the sandbox goes through HTTPS_PROXY (set by the broker); output is "<http_code>".
func curl(sb *sandbox, extra string, url string) execResult {
	return sb.sh("curl -sS -m 25 -o /dev/null -w '%{http_code}' " + extra + " '" + url + "'")
}

func TestEgressThroughProxy(t *testing.T) {
	sb := newSandbox(t, "e2e-egress", 256)

	env := sb.sh("echo $HTTPS_PROXY")
	if !strings.Contains(env.Stdout, "egress-proxy:3128") {
		t.Fatalf("sandbox HTTPS_PROXY = %q", env.Stdout)
	}

	t.Run("allowlisted registry domain is reachable", func(t *testing.T) {
		res := curl(sb, "", "https://proxy.golang.org/golang.org/x/text/@v/list")
		mustOK(t, "curl proxy.golang.org", res)
		if res.Stdout != "200" {
			t.Fatalf("proxy.golang.org returned %q, want 200", res.Stdout)
		}
	})

	denied := []struct{ name, url string }{
		{"non-allowlisted domain (CONNECT)", "https://example.com/"},
		{"non-allowlisted domain (plain HTTP)", "http://example.com/"},
		{"cloud metadata IP (CONNECT)", "https://169.254.169.254/latest/meta-data/"},
		{"cloud metadata IP (plain HTTP)", "http://169.254.169.254/latest/meta-data/"},
		{"RFC1918 10/8 (CONNECT)", "https://10.0.0.1/"},
		{"RFC1918 192.168/16 (plain HTTP)", "http://192.168.0.1/"},
		{"RFC1918 172.16/12 (CONNECT)", "https://172.16.0.1/"},
	}
	for _, d := range denied {
		t.Run("rejected: "+d.name, func(t *testing.T) {
			res := curl(sb, "", d.url)
			// HTTPS: curl fails with "CONNECT tunnel failed, response 403"; plain HTTP: the proxy answers 403.
			if !strings.Contains(res.Stdout+res.Stderr, "403") {
				t.Fatalf("%s was not rejected by the proxy with 403: exit=%d stdout=%q stderr=%q", d.url, res.ExitCode, res.Stdout, res.Stderr)
			}
			if res.ExitCode == 0 && res.Stdout != "403" {
				t.Fatalf("%s: got HTTP %q through the proxy", d.url, res.Stdout)
			}
		})
	}

	t.Run("no direct route around the proxy", func(t *testing.T) {
		res := curl(sb, "--noproxy '*' -m 8", "https://proxy.golang.org/")
		mustFail(t, "direct connection bypassing the proxy", res)
	})
}

func TestConcurrencyLimitYieldsExactlyThree(t *testing.T) {
	const attempts = 5
	type outcome struct {
		code int
		id   string
	}
	results := make([]outcome, attempts)
	var wg sync.WaitGroup
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
			defer cancel()
			code, raw, err := call(ctx, http.MethodPost, "/v1/sandboxes", createRequest{
				TaskID: uniqueTask("e2e-par"), Image: cfg.image, MemoryMB: 128, CPUs: 0.25, TTLSeconds: 600,
			})
			if err != nil {
				code = -1
			}
			var info sandboxInfo
			_ = json.Unmarshal(raw, &info)
			results[i] = outcome{code: code, id: info.ID}
		}(i)
	}
	wg.Wait()
	t.Cleanup(func() {
		for _, r := range results {
			if r.id != "" {
				ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
				_, _, _ = call(ctx, http.MethodDelete, "/v1/sandboxes/"+r.id, nil)
				cancel()
			}
		}
	})
	created, limited := 0, 0
	for _, r := range results {
		switch r.code {
		case http.StatusCreated:
			created++
		case http.StatusTooManyRequests:
			limited++
		}
	}
	if created != cfg.maxConcurrent || limited != attempts-cfg.maxConcurrent {
		t.Fatalf("%d parallel creates: %d created, %d limited (429); want exactly %d and %d: %+v",
			attempts, created, limited, cfg.maxConcurrent, attempts-cfg.maxConcurrent, results)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, raw, _ := call(ctx, http.MethodGet, "/v1/sandboxes", nil)
	var l struct {
		Sandboxes []sandboxInfo `json:"sandboxes"`
	}
	_ = json.Unmarshal(raw, &l)
	if len(l.Sandboxes) != cfg.maxConcurrent {
		t.Fatalf("broker lists %d sandboxes, want %d: %s", len(l.Sandboxes), cfg.maxConcurrent, raw)
	}
}

// The broker must refuse Bright secrets in exec env with 400 (a caller error, never 5xx) and never echo them back.
func TestExecEnvRejectsBrightSecrets(t *testing.T) {
	sb := newSandbox(t, "e2e-env", 256)
	const sentinel = "e2e-sentinel-must-not-appear"
	for _, name := range []string{
		"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "GOOGLE_API_KEY", "SOME_VENDOR_API_KEY", "TELEGRAM_BOT_TOKEN",
		"AITOWN_WOODPECKER_TOKEN", "AITOWN_FORGEJO_LEAD_TOKEN", "AITOWN_GITHUB_LEAD_TOKEN", "AITOWN_FORGEJO_TOKEN",
		"HERMES_DASHBOARD_PASSWORD", "KOMODO_PASSKEY", "CLOUDFLARE_DNS_API_TOKEN",
	} {
		t.Run(name, func(t *testing.T) {
			res, code := sb.execRaw(execRequest{Command: []string{"env"}, Env: map[string]string{name: sentinel}, TimeoutSeconds: 10})
			if code < 400 {
				t.Fatalf("exec with %s was accepted (HTTP %d)", name, code)
			}
			if strings.Contains(res.Stdout+res.Stderr, sentinel) {
				t.Fatalf("%s leaked into the sandbox", name)
			}
			if code != http.StatusBadRequest {
				t.Errorf("exec with forbidden %s: HTTP %d, want 400 (validation errors must not be 5xx)", name, code)
			}
		})
	}
	// Role tokens are the only credentials a sandbox may receive.
	ok, code := sb.execRaw(execRequest{Command: []string{"bash", "-c", "echo $AITOWN_FORGE_TOKEN"}, Env: map[string]string{"AITOWN_FORGE_TOKEN": "role-token"}, TimeoutSeconds: 10})
	if code != http.StatusOK || strings.TrimSpace(ok.Stdout) != "role-token" {
		t.Fatalf("AITOWN_FORGE_TOKEN not delivered: HTTP %d %q", code, ok.Stdout)
	}
	// And the same denylist applies at create time.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	raw := map[string]any{"task_id": uniqueTask("e2e-envc"), "image": cfg.image, "env": map[string]string{"OPENAI_API_KEY": sentinel}}
	if c, body, err := call(ctx, http.MethodPost, "/v1/sandboxes", raw); err != nil || c != http.StatusBadRequest {
		t.Fatalf("create with OPENAI_API_KEY: HTTP %d err=%v body=%s, want 400", c, err, body)
	}
}

// A process that uses more memory than the sandbox limit is killed by the memory cgroup, and the whole gVisor
// sandbox dies with it (its sentry included). The broker must answer the cause instead of a bare 404, and the
// replacement created for the same task must still see the workspace and /cache of the dead one.
func TestOutOfMemorySandboxIsExplainedAndReplaced(t *testing.T) {
	sb := newSandbox(t, "e2e-oom", 256)
	mustOK(t, "write work, cache and temporary files", sb.sh(`set -euo pipefail
echo work-file > work.txt
mkdir -p /cache/keep && echo cache-file > /cache/keep/blob
echo tmp-file > "$TMPDIR"/keep`))

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	code, raw, err := call(ctx, http.MethodPost, "/v1/sandboxes/"+sb.ID+"/exec", execRequest{
		// tail cannot know where /dev/zero ends, so it keeps everything it read in memory until the limit kills it.
		Command: []string{"bash", "-c", "tail /dev/zero"}, TimeoutSeconds: 120,
	})
	if err != nil || code != http.StatusGone {
		t.Fatalf("exec that exceeds the memory limit: HTTP %d err=%v body=%s, want 410", code, err, raw)
	}
	var gone struct {
		Error    string `json:"error"`
		Code     string `json:"code"`
		MemoryMB int64  `json:"memory_mb"`
	}
	if json.Unmarshal(raw, &gone) != nil || gone.Code != "out_of_memory" || gone.MemoryMB != 256 ||
		!strings.Contains(gone.Error, "ran out of memory") {
		t.Fatalf("the answer must name the cause and the limit: %s", raw)
	}
	// The same answer for every later command on the dead sandbox, by ID and by name.
	for _, ref := range []string{sb.ID, "aitown-sbx-" + sb.TaskID} {
		if c, body, err := call(ctx, http.MethodPost, "/v1/sandboxes/"+ref+"/exec", execRequest{Command: []string{"true"}, TimeoutSeconds: 10}); err != nil || c != http.StatusGone ||
			!strings.Contains(string(body), `"code":"out_of_memory"`) {
			t.Fatalf("exec on the dead sandbox %s: HTTP %d err=%v body=%s, want 410 out_of_memory", ref, c, err, body)
		}
	}

	// The run continues: a new sandbox for the same task. The name of the dead one must be free again.
	code, raw, err = call(ctx, http.MethodPost, "/v1/sandboxes", createRequest{
		TaskID: sb.TaskID, Image: cfg.image, MemoryMB: 256, CPUs: 0.5, TTLSeconds: 1800,
	})
	if err != nil || code != http.StatusCreated {
		t.Fatalf("recreate after the kill: HTTP %d err=%v body=%s", code, err, raw)
	}
	var info sandboxInfo
	if json.Unmarshal(raw, &info) != nil || info.ID == "" || info.ID == sb.ID || info.MemoryMB != 256 || info.ExpiresAt.IsZero() {
		t.Fatalf("the replacement must be a new sandbox that reports its limit and deadline: %s", raw)
	}
	replacement := &sandbox{t: t, ID: info.ID, TaskID: sb.TaskID}
	t.Cleanup(func() { replacement.delete() })
	kept := replacement.sh(`set -euo pipefail
cat work.txt
cat /cache/keep/blob
cat "$TMPDIR"/keep
printf '%s' "$(ls -A /tmp | wc -l)"`)
	mustOK(t, "the replacement reads the files of the dead sandbox", kept)
	if !strings.Contains(kept.Stdout, "work-file") || !strings.Contains(kept.Stdout, "cache-file") || !strings.Contains(kept.Stdout, "tmp-file") {
		t.Fatalf("workspace, /cache and its temporary directory must be intact: %q", kept.Stdout)
	}
	if strings.TrimSpace(strings.Split(strings.TrimSpace(kept.Stdout), "\n")[3]) != "0" {
		t.Fatalf("the RAM-backed /tmp must be empty in the replacement: %q", kept.Stdout)
	}
	// The replaced sandbox keeps saying how it ended; one that never existed is still a 404.
	if c, body, _ := call(ctx, http.MethodPost, "/v1/sandboxes/"+sb.ID+"/exec", execRequest{Command: []string{"true"}, TimeoutSeconds: 10}); c != http.StatusGone ||
		!strings.Contains(string(body), `"code":"out_of_memory"`) {
		t.Fatalf("exec on the replaced sandbox: HTTP %d %s", c, body)
	}
	if c, _, _ := call(ctx, http.MethodPost, "/v1/sandboxes/"+strings.Repeat("0", 64)+"/exec", execRequest{Command: []string{"true"}, TimeoutSeconds: 10}); c != http.StatusNotFound {
		t.Fatalf("a sandbox that never existed: HTTP %d, want 404", c)
	}

	// A sandbox removed through the broker is "removed", not missing and not memory.
	replacement.delete()
	if c, body, _ := call(ctx, http.MethodPost, "/v1/sandboxes/"+replacement.ID+"/exec", execRequest{Command: []string{"true"}, TimeoutSeconds: 10}); c != http.StatusGone ||
		!strings.Contains(string(body), `"code":"removed"`) {
		t.Fatalf("exec after DELETE: HTTP %d %s, want 410 removed", c, body)
	}
}

// Lead and Reviewer work read-only: the workspace stays read-only, and the per-run disk cache with its temporary
// directory is writable and private, never shared with another run.
func TestReadOnlySandboxKeepsWorkspaceReadOnlyAndCacheWritable(t *testing.T) {
	ro := newSandboxWith(t, "e2e-ro", 256, true)
	other := newSandboxWith(t, "e2e-ro2", 256, true)
	mustFail(t, "write the read-only workspace", ro.sh("echo x > pwn.txt"))
	mustFail(t, "write the read-only workspace (mkdir)", ro.sh("mkdir -p sub"))
	mustOK(t, "write the disk cache", ro.sh(`set -euo pipefail
test "$TMPDIR" = /cache/tmp && test -d "$TMPDIR"
echo cached > /cache/keep && echo temporary > "$TMPDIR"/keep
test -w /tmp && touch /tmp/usable`))
	mounts := ro.sh("cat /proc/self/mountinfo")
	mustOK(t, "mounts", mounts)
	var workspace, cache string
	for _, line := range strings.Split(mounts.Stdout, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 6 && fields[4] == "/workspaces/"+ro.TaskID {
			workspace = fields[5]
		}
		if len(fields) >= 6 && fields[4] == "/cache" {
			cache = line
		}
	}
	if !regexp.MustCompile(`(^|,)ro(,|$)`).MatchString(workspace) {
		t.Fatalf("the read-only workspace must be mounted read-only: %q", mounts.Stdout)
	}
	if cache == "" || strings.Contains(cache, "tmpfs") {
		t.Fatalf("/cache must be the per-run disk directory, not memory: %q", cache)
	}
	// Another read-only run starts with its own cache: only the directories of the broker.
	ls := other.sh("ls -A /cache")
	mustOK(t, "the other run lists its cache", ls)
	if strings.TrimSpace(ls.Stdout) != "home\ntmp" {
		t.Fatalf("read-only runs must never share a cache: %q", ls.Stdout)
	}
	mustFail(t, "read the other run's cache", other.sh("cat /cache/keep"))
}
