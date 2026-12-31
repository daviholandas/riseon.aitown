package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const bb = "docker.io/library/busybox:1.37.0-musl@sha256:ab3c17bffe320906cb217e1ef8d840a2c188a4a133b53216f6f10acb6360981d"

var good = `services:
  web:
    image: ` + bb + `
    user: "65534:65534"
    command: ["httpd", "-f", "-p", "8080"]
    volumes: ["./www:/www:ro", "data:/data"]
    ports: ["127.0.0.1:18080:8080"]
    healthcheck: {test: ["CMD", "true"]}
    cap_drop: [ALL]
    security_opt: ["no-new-privileges:true"]
    mem_limit: 64m
    cpus: 0.25
    pids_limit: 64
    networks: [default]
volumes:
  data: {}
`

func testConfig() Config {
	return Config{
		ThirdParty: []string{"docker.io/library/"},
		Apps:       map[string]App{"production/hello": {Ports: []int{18080}}},
	}
}

// check runs the same policy steps as prepare, with the real docker compose renderer.
func check(t *testing.T, c Config, files map[string]string) error {
	t.Helper()
	dir := t.TempDir()
	for n, content := range files {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := checkSource(dir, []byte(files["compose.yaml"])); err != nil {
		return err
	}
	if err := checkEnvFile(filepath.Join(dir, ".env")); err != nil {
		return err
	}
	out, err := c.compose("t", dir, "-f", filepath.Join(dir, "compose.yaml"), "config", "--format", "json")
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.checkRendered("production/hello", dir, out)
	return err
}

func TestPolicy(t *testing.T) {
	if exec.Command("docker", "compose", "version").Run() != nil {
		t.Skip("docker compose is not available")
	}
	// add appends a line to the web service; swap replaces a fragment of the good file.
	add := func(line string) string {
		return strings.Replace(good, "    pids_limit: 64\n", "    pids_limit: 64\n    "+line+"\n", 1)
	}
	swap := func(a, b string) string { return strings.Replace(good, a, b, 1) }
	cases := map[string]struct{ compose, env, want string }{
		"privileged":            {compose: add("privileged: true"), want: "privileged is not allowed"},
		"capability":            {compose: add("cap_add: [SYS_ADMIN]"), want: "capability SYS_ADMIN"},
		"cap drop missing":      {compose: swap("cap_drop: [ALL]", "cap_drop: []"), want: "cap_drop"},
		"bind outside":          {compose: swap("./www:/www:ro", "/etc:/host:ro"), want: "outside the app directory"},
		"bind parent":           {compose: swap("./www:/www:ro", "../other:/other"), want: "outside the app directory"},
		"bind interpolated":     {compose: swap("./www:/www:ro", "${SRC}:/host"), env: "SRC=/etc\n", want: "outside the app directory"},
		"writable bind":         {compose: swap("./www:/www:ro", "./www:/www"), want: "must set read_only: true"},
		"writable bind long":    {compose: swap(`"./www:/www:ro"`, "{type: bind, source: ./www, target: /www}"), want: "must set read_only: true"},
		"writable app dir":      {compose: swap("./www:/www:ro", "./:/app:rw"), want: "must set read_only: true"},
		"docker socket":         {compose: swap("./www:/www:ro", "/var/run/docker.sock:/var/run/docker.sock"), want: "outside the app directory"},
		"network host":          {compose: add("network_mode: host"), want: "network_mode is not allowed"},
		"pid host":              {compose: add("pid: host"), want: "pid is not allowed"},
		"ipc host":              {compose: add("ipc: host"), want: "ipc is not allowed"},
		"userns host":           {compose: add("userns_mode: host"), want: "userns_mode is not allowed"},
		"devices":               {compose: add("devices: [/dev/kmsg]"), want: "devices is not allowed"},
		"security opt":          {compose: swap("no-new-privileges:true", "seccomp:unconfined"), want: "security_opt"},
		"volume driver opts":    {compose: swap("data: {}", "data: {driver_opts: {type: none, o: bind, device: /}}"), want: "driver_opts is not allowed"},
		"foreign volume":        {compose: swap("data: {}", "data: {name: production-orders_db}"), want: "name is not allowed"},
		"external volume":       {compose: swap("data: {}", "data: {external: true}"), want: "external is not allowed"},
		"foreign network":       {compose: good + "networks:\n  default: {name: production-orders_data, external: true}\n", want: "is not allowed"},
		"project name":          {compose: "name: production-orders\n" + good, want: "name is not allowed"},
		"container name":        {compose: add("container_name: production-orders-db-1"), want: "container_name is not allowed"},
		"build":                 {compose: add("build: ."), want: "build is not allowed"},
		"extends":               {compose: add("extends: {file: ../x.yaml, service: a}"), want: "extends is not allowed"},
		"include":               {compose: "include: [/etc/x.yaml]\n" + good, want: "include is not allowed"},
		"env_file outside":      {compose: add("env_file: /etc/aitown-handover/restic.env"), want: "plain relative path"},
		"env_file interpolated": {compose: add("env_file: [\"${F}\"]"), want: "plain relative path"},
		"secrets":               {compose: good + "secrets:\n  k: {file: /etc/shadow}\n", want: "secrets is not allowed"},
		"second document":       {compose: good + "---\nservices: {x: {privileged: true}}\n", want: "more than one YAML document"},
		"merge key":             {compose: swap("    pids_limit: 64\n", "    pids_limit: 64\n    <<: {privileged: true}\n"), want: "privileged is not allowed"},
		"env steers docker":     {compose: good, env: "DOCKER_HOST=tcp://x:1\n", want: "DOCKER_"},
		"tag without digest":    {compose: swap(bb, "docker.io/library/busybox:latest"), want: "pinned by digest"},
		"unknown repository":    {compose: swap("docker.io/library/busybox", "docker.io/evil/busybox"), want: "not allowed on this node"},
		"public port":           {compose: swap("127.0.0.1:18080:8080", "0.0.0.0:18080:8080"), want: "publish on 127.0.0.1"},
		"port without host":     {compose: swap("127.0.0.1:18080:8080", "18080:8080"), want: "publish on 127.0.0.1"},
		"port of another app":   {compose: swap("127.0.0.1:18080:8080", "127.0.0.1:18081:8080"), want: "this node assigns"},
		"no memory limit":       {compose: swap("mem_limit: 64m", "restart: always"), want: "are required"},
		"no cpu limit":          {compose: swap("cpus: 0.25", "restart: always"), want: "are required"},
		"no pids limit":         {compose: swap("pids_limit: 64", "restart: always"), want: "are required"},
		"root user":             {compose: swap(`"65534:65534"`, `"0:0"`), want: "non-root"},
		"root by name":          {compose: swap(`"65534:65534"`, `root`), want: "non-root"},
		"no user":               {compose: swap(`user: "65534:65534"`, "restart: always"), want: "non-root"},
		"no healthcheck":        {compose: swap(`healthcheck: {test: ["CMD", "true"]}`, "restart: always"), want: "healthcheck"},
		"disabled healthcheck":  {compose: swap(`healthcheck: {test: ["CMD", "true"]}`, "healthcheck: {disable: true}"), want: "healthcheck"},
		"reserved label":        {compose: add("labels: {com.docker.compose.project: x}"), want: "is reserved"},
	}
	if err := check(t, testConfig(), map[string]string{"compose.yaml": good}); err != nil {
		t.Fatalf("the good file was refused: %v", err)
	}
	for title, tc := range cases {
		t.Run(title, func(t *testing.T) {
			t.Parallel()
			files := map[string]string{"compose.yaml": tc.compose}
			if tc.env != "" {
				files[".env"] = tc.env
			}
			err := check(t, testConfig(), files)
			var no refusal
			if !errors.As(err, &no) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want refusal containing %q, got %v", tc.want, err)
			}
		})
	}
}

// Exceptions come from the host configuration only.
func TestHostExceptions(t *testing.T) {
	if exec.Command("docker", "compose", "version").Run() != nil {
		t.Skip("docker compose is not available")
	}
	c := testConfig()
	c.Apps["production/hello"] = App{Ports: []int{18080}, Allow: map[string][]string{"web": {"root", "cap:CHOWN"}}}
	file := strings.Replace(good, `user: "65534:65534"`, "user: root\n    cap_add: [CHOWN]", 1)
	if err := check(t, c, map[string]string{"compose.yaml": file}); err != nil {
		t.Fatal(err)
	}
	// No exception buys a writable bind mount, least of all root.
	var no refusal
	if err := check(t, c, map[string]string{"compose.yaml": strings.Replace(file, "./www:/www:ro", "./www:/www", 1)}); !errors.As(err, &no) {
		t.Fatalf("writable bind for a root service: %v", err)
	}
}

func TestExtractRefusesSymlinks(t *testing.T) {
	work := t.TempDir()
	c := Config{StateDir: t.TempDir(), Repo: work, Branch: "main"}
	git := func(args ...string) {
		if out, err := exec.Command("git", append([]string{"-C", work, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...).CombinedOutput(); err != nil {
			t.Fatal(string(out))
		}
	}
	git("init", "-q", "-b", "main")
	if err := os.MkdirAll(filepath.Join(work, "production/hello"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc", filepath.Join(work, "production/hello/www")); err != nil {
		t.Fatal(err)
	}
	git("add", "-A")
	git("commit", "-qm", "link")
	if err := c.fetch(); err != nil {
		t.Fatal(err)
	}
	var no refusal
	if err := c.extract("deploy:production/hello", t.TempDir()); !errors.As(err, &no) {
		t.Fatalf("symlink accepted: %v", err)
	}
}

// Only a failure that is clearly the application's own rejects content for good.
func TestCrashed(t *testing.T) {
	const started = "2026-01-01T00:00:00Z"
	for title, tc := range map[string]struct {
		json string
		want bool
	}{
		"unhealthy":                {`{"State":{"Status":"running","StartedAt":"` + started + `","Health":{"Status":"unhealthy"}}}`, true},
		"crash loop":               {`{"RestartCount":2,"State":{"Status":"restarting","StartedAt":"` + started + `"}}`, true},
		"exit code":                {`{"State":{"Status":"exited","ExitCode":1,"StartedAt":"` + started + `"}}`, true},
		"out of its own memory":    {`{"State":{"Status":"exited","ExitCode":137,"OOMKilled":true,"StartedAt":"` + started + `"}}`, true},
		"killed from outside":      {`{"State":{"Status":"exited","ExitCode":137,"StartedAt":"` + started + `"}}`, false},
		"still starting":           {`{"State":{"Status":"running","StartedAt":"` + started + `","Health":{"Status":"starting"}}}`, false},
		"old restart, fine now":    {`{"RestartCount":1,"State":{"Status":"running","StartedAt":"` + started + `","Health":{"Status":"healthy"}}}`, false},
		"port taken":               {`{"State":{"Status":"created","Error":"port is already allocated","ExitCode":128,"StartedAt":"0001-01-01T00:00:00Z"}}`, false},
		"never started":            {`{"State":{"Status":"created","StartedAt":"0001-01-01T00:00:00Z"}}`, false},
		"healthy next to a victim": {`{"State":{"Status":"running","StartedAt":"` + started + `","Health":{"Status":"healthy"}}}`, false},
	} {
		var x container
		if err := json.Unmarshal([]byte(tc.json), &x); err != nil {
			t.Fatal(err)
		}
		if x.crashed() != tc.want {
			t.Errorf("%s: crashed() = %v", title, !tc.want)
		}
	}
}

func TestDelayGrowsAndIsCapped(t *testing.T) {
	c := Config{RetrySeconds: 60}
	for count, want := range map[int]time.Duration{1: time.Minute, 2: 2 * time.Minute, 4: 8 * time.Minute, 40: time.Hour} {
		if got := time.Until(c.delay(count)); got > want || got < want-time.Second {
			t.Errorf("delay(%d) = %v, want %v", count, got, want)
		}
	}
}

func TestDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(path, []byte(`{"Repo":"x","StabilitySeconds":5}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := load(path)
	if err != nil || c.StabilitySeconds != 5 || c.MaxAttempts != 8 || c.RetrySeconds != 60 || c.MaxRemovals != 2 || c.ReserveMB != 2048 || c.NodeMemoryMB != 0 {
		t.Fatal(c, err)
	}
	if c, _ = load(filepath.Join(t.TempDir(), "missing")); c.StabilitySeconds != 120 || c.ReserveMB != 2048 {
		t.Fatal(c.StabilitySeconds, c.ReserveMB)
	}
}

// The messages below are what cosign 3.1.7 prints.
func TestBadSignature(t *testing.T) {
	for message, want := range map[string]bool{
		"cosign: exit status 10: error during command execution: no signatures found":                                                 true,
		"cosign: exit status 1: no matching attestations: failed to verify signature: could not verify envelope":                      true,
		`cosign: exit status 1: Get "https://127.0.0.1:1/v2/": dial tcp 127.0.0.1:1: connect: connection refused`:                     false,
		"cosign: exit status 1: loading verifier from key opts: loading public key: open /nonexistent.pub: no such file or directory": false,
		"cosign: exit status 1: GET https://ghcr.io/token: UNAUTHORIZED: authentication required":                                     false,
	} {
		if badSignature(errors.New(message)) != want {
			t.Errorf("badSignature(%q) = %v", message, !want)
		}
	}
}

// An own image with no key, and third-party images, never reach cosign.
func TestVerifyWithoutKey(t *testing.T) {
	c := Config{Signed: []Signed{{Prefix: "ghcr.io/example-org/"}}}
	var no refusal
	if err := c.verify("ghcr.io/example-org/app@sha256:x"); !errors.As(err, &no) {
		t.Fatalf("own image without a key: %v", err)
	}
	if err := c.verify("docker.io/library/busybox@sha256:x"); err != nil {
		t.Fatal(err)
	}
}

func TestParseMemTotalMB(t *testing.T) {
	got, err := parseMemTotalMB([]byte("MemTotal:       16384000 kB\nMemFree: 1000 kB\n"))
	if err != nil || got != 16000 {
		t.Fatalf("got (%d, %v), want (16000, nil)", got, err)
	}
	if _, err := parseMemTotalMB([]byte("MemFree: 1000 kB\n")); err == nil {
		t.Fatal("expected error when MemTotal is missing")
	}
	if got, err := (Config{}).nodeMemoryMB(); err != nil || got == 0 {
		t.Fatalf("nodeMemoryMB() from /proc/meminfo = (%d, %v)", got, err)
	}
}

func TestRenderedMemoryMB(t *testing.T) {
	cases := map[string]struct {
		json string
		want uint64
		err  bool
	}{
		"bytes as string":      {`{"services":{"web":{"mem_limit":"67108864"}}}`, 64, false},
		"bytes as number":      {`{"services":{"web":{"mem_limit":134217728}}}`, 128, false},
		"mixed and summed":     {`{"services":{"web":{"mem_limit":"67108864"},"db":{"mem_limit":402653184}}}`, 448, false},
		"rounds up fraction":   {`{"services":{"web":{"mem_limit":"1048577"}}}`, 2, false},
		"two small summed":     {`{"services":{"a":{"mem_limit":"524288"},"b":{"mem_limit":"524288"}}}`, 1, false},
		"large bytes number":   {`{"services":{"web":{"mem_limit":8589934592}}}`, 8192, false},
		"zero refused":         {`{"services":{"web":{"mem_limit":"0"}}}`, 0, true},
		"negative refused":     {`{"services":{"web":{"mem_limit":-1}}}`, 0, true},
		"missing value":        {`{"services":{"web":{}}}`, 0, true},
		"non-numeric refused":  {`{"services":{"web":{"mem_limit":"64m"}}}`, 0, true},
		"malformed json error": {`{`, 0, true},
	}
	for title, tc := range cases {
		t.Run(title, func(t *testing.T) {
			got, err := renderedMemoryMB([]byte(tc.json))
			if (err != nil) != tc.err || got != tc.want {
				t.Fatalf("renderedMemoryMB(%s) = (%d, %v), want (%d, err=%v)", tc.json, got, err, tc.want, tc.err)
			}
		})
	}
}

func TestMemoryBudgetCheck(t *testing.T) {
	writeApp := func(t *testing.T, stateDir, stack string, st State, composeJSON string) {
		t.Helper()
		home := filepath.Join(stateDir, "apps", stack)
		if err := os.MkdirAll(home, 0o700); err != nil {
			t.Fatal(err)
		}
		if composeJSON != "" {
			relDir := filepath.Join(home, st.Release)
			if err := os.MkdirAll(relDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(relDir, "compose.json"), []byte(composeJSON), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		raw, err := json.Marshal(st)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, "state.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	stateDir := t.TempDir()
	c := Config{StateDir: stateDir, NodeMemoryMB: 2560, ReserveMB: 2048} // 512 MiB available

	// Other app in another environment with MemMB stored.
	writeApp(t, stateDir, "staging-alpha", State{
		Key: "staging/alpha", Applied: "t1", Release: "t1-1", Status: "ok", MemMB: 256,
	}, "")
	// Removed app must not count.
	writeApp(t, stateDir, "production-gone", State{
		Key: "production/gone", Status: removed, MemMB: 400,
	}, "")
	// App never accepted must not count.
	writeApp(t, stateDir, "production-never", State{
		Key: "production/never", Status: "failed",
	}, "")
	// Replaced app itself must not be counted twice.
	writeApp(t, stateDir, "production-beta", State{
		Key: "production/beta", Applied: "t2", Release: "t2-1", Status: "ok", MemMB: 192,
	}, "")

	// Fits exactly: staging-alpha (256) + new production-beta (256) = 512 <= 512.
	if err := c.checkBudget("production/beta", "production-beta", 256); err != nil {
		t.Fatalf("expected fit when replacing self, got %v", err)
	}
	// Over budget by 1 MiB.
	err := c.checkBudget("production/beta", "production-beta", 257)
	var over overBudget
	if !errors.As(err, &over) {
		t.Fatalf("want overBudget, got %v", err)
	}
	for _, want := range []string{"257 MiB", "256 MiB used", "512 MiB available"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q missing %q", err.Error(), want)
		}
	}

	// Old state without MemMB must be computed from compose.json, never counted as zero.
	writeApp(t, stateDir, "production-legacy", State{
		Key: "production/legacy", Applied: "t3", Release: "t3-1", Status: "ok",
	}, `{"services":{"web":{"mem_limit":"134217728"}}}`) // 128 MiB
	err = c.checkBudget("production/beta", "production-beta", 129)
	if !errors.As(err, &over) || !strings.Contains(err.Error(), "384 MiB used") {
		t.Fatalf("legacy state not counted: %v", err)
	}
	if err := c.checkBudget("production/beta", "production-beta", 128); err != nil {
		t.Fatalf("expected 256+128+128 to fit: %v", err)
	}

	// Old state without compose.json must fail rather than silently counting as zero.
	writeApp(t, stateDir, "production-corrupt", State{
		Key: "production/corrupt", Applied: "t4", Release: "t4-1", Status: "ok",
	}, "")
	err = c.checkBudget("production/beta", "production-beta", 1)
	if err == nil || errors.As(err, &over) {
		t.Fatalf("corrupt legacy state should return error (not overBudget or nil), got %v", err)
	}

	// Reserve larger than node memory yields 0 MiB available (no underflow).
	cSmall := Config{StateDir: t.TempDir(), NodeMemoryMB: 1024, ReserveMB: 2048}
	err = cSmall.checkBudget("production/beta", "production-beta", 1)
	if !errors.As(err, &over) || !strings.Contains(err.Error(), "0 MiB available") {
		t.Fatalf("expected 0 MiB available, got %v", err)
	}
}

func TestMemoryBudgetDeployLifecycle(t *testing.T) {
	work := t.TempDir()
	bin := t.TempDir()
	upLog := filepath.Join(t.TempDir(), "up.log")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	// Fake docker CLI: renders rendered.json as compose config output, logs up calls, reports healthy containers.
	dockerScript := `#!/bin/sh
case "$*" in
  *" config --format json"*)
    dir=""
    prev=""
    for a in "$@"; do
      if [ "$prev" = "--project-directory" ]; then dir="$a"; fi
      prev="$a"
    done
    cat "$dir/rendered.json"
    ;;
  *" pull "*)
    exit 0
    ;;
  *" up "*)
    echo "$*" >>'` + upLog + `'
    exit 0
    ;;
  "ps -aq "*)
    echo "cid-web"
    ;;
  "inspect "*)
    printf '[{"Name":"/web","RestartCount":0,"Config":{"Labels":{"com.docker.compose.service":"web"}},"State":{"Status":"running","StartedAt":"2026-01-01T00:00:00Z","Health":{"Status":"healthy"}}}]'
    ;;
  *" down "*)
    exit 0
    ;;
  *)
    echo "unexpected docker call: $*" >&2
    exit 1
    ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(dockerScript), 0o755); err != nil {
		t.Fatal(err)
	}

	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", work, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	writeRelease := func(appKey string, memBytes any) {
		t.Helper()
		dir := filepath.Join(work, appKey)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services: {web: {image: "+bb+"}}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		rendered, _ := json.Marshal(map[string]any{
			"services": map[string]any{
				"web": map[string]any{
					"image":        bb,
					"user":         "65534:65534",
					"cap_drop":     []string{"ALL"},
					"security_opt": []string{"no-new-privileges:true"},
					"mem_limit":    memBytes,
					"cpus":         0.25,
					"pids_limit":   64,
					"healthcheck":  map[string]any{"test": []string{"CMD", "true"}},
					"ports":        []any{map[string]any{"host_ip": "127.0.0.1", "published": "18080"}},
				},
			},
		})
		if err := os.WriteFile(filepath.Join(dir, "rendered.json"), rendered, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	readState := func(c Config, key string) State {
		t.Helper()
		a, err := c.open(key)
		if err != nil {
			t.Fatal(err)
		}
		return a.State
	}

	git("init", "-q", "-b", "main")
	writeRelease("production/app", "67108864") // 64 MiB as string
	writeRelease("staging/other", 134217728)   // 128 MiB as number
	git("add", "-A")
	git("commit", "-qm", "initial")

	c := Config{
		StateDir:         t.TempDir(),
		Repo:             work,
		Branch:           "main",
		Environments:     []string{"production", "staging"},
		WaitSeconds:      5,
		StabilitySeconds: 0,
		RetrySeconds:     1,
		MaxAttempts:      2,
		MaxRemovals:      2,
		MinFreeMB:        1,
		ReserveMB:        2048,
		NodeMemoryMB:     2240, // 192 MiB available
		ThirdParty:       []string{"docker.io/library/"},
		Apps: map[string]App{
			"production/app": {Ports: []int{18080}},
			"staging/other":  {Ports: []int{18080}},
		},
	}
	if err := c.fetch(); err != nil {
		t.Fatal(err)
	}
	// Both fit: 64 + 128 = 192 MiB.
	if err := c.deploy("production/app"); err != nil {
		t.Fatal(err)
	}
	if err := c.deploy("staging/other"); err != nil {
		t.Fatal(err)
	}
	appBefore := readState(c, "production/app")
	if appBefore.Status != "ok" || appBefore.MemMB != 64 {
		t.Fatalf("app state = %+v", appBefore)
	}
	if other := readState(c, "staging/other"); other.Status != "ok" || other.MemMB != 128 {
		t.Fatalf("other state = %+v", other)
	}

	// Bump production/app to 128 MiB -> 128 + 128 = 256 > 192 MiB.
	writeRelease("production/app", "134217728")
	git("add", "-A")
	git("commit", "-qm", "bigger app")
	if err := c.fetch(); err != nil {
		t.Fatal(err)
	}
	upsBefore, _ := os.ReadFile(upLog)
	// Even repeated beyond MaxAttempts, it is never rejected and spends no attempts.
	for range 4 {
		if err := c.deploy("production/app"); err != nil {
			t.Fatalf("budget refusal should not error: %v", err)
		}
	}
	upsAfter, _ := os.ReadFile(upLog)
	if string(upsBefore) != string(upsAfter) {
		t.Fatalf("over-budget deploy must not call docker up:\nbefore:\n%s\nafter:\n%s", upsBefore, upsAfter)
	}
	refused := readState(c, "production/app")
	if refused.Status != "refused" || refused.Applied != appBefore.Applied || refused.Release != appBefore.Release ||
		len(refused.Rejected) != 0 || refused.Attempt.Count != 0 {
		t.Fatalf("unexpected state after budget refusals: %+v", refused)
	}
	for _, want := range []string{"128 MiB", "128 MiB used", "192 MiB available"} {
		if !strings.Contains(refused.Cause, want) {
			t.Fatalf("cause %q missing %q", refused.Cause, want)
		}
	}

	// Restore/repair of an already accepted release is never blocked even if node memory shrinks below it.
	cTight := c
	cTight.NodeMemoryMB = 2048 // 0 MiB available
	a, err := cTight.open("production/app")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.restore(); err != nil {
		t.Fatalf("restore must not be blocked by budget: %v", err)
	}
	upsRestored, _ := os.ReadFile(upLog)
	if !strings.Contains(string(upsRestored[len(upsAfter):]), appBefore.Release) {
		t.Fatalf("restore did not run up for accepted release %s", appBefore.Release)
	}

	// Shrink staging/other to 64 MiB; production/app is retried WITHOUT a new commit to it and accepted.
	writeRelease("staging/other", 67108864)
	git("add", "-A")
	git("commit", "-qm", "smaller other")
	if err := c.fetch(); err != nil {
		t.Fatal(err)
	}
	if err := c.deploy("staging/other"); err != nil {
		t.Fatal(err)
	}
	if err := c.deploy("production/app"); err != nil {
		t.Fatal(err)
	}
	accepted := readState(c, "production/app")
	if accepted.Status != "ok" || accepted.MemMB != 128 || accepted.Applied == appBefore.Applied {
		t.Fatalf("expected production/app to be accepted after other shrank: %+v", accepted)
	}

	// Bump production/app to 192 MiB (192 + 64 = 256 > 192), refuse, then remove staging/other and retry.
	writeRelease("production/app", "201326592")
	git("add", "-A")
	git("commit", "-qm", "192m app")
	if err := c.fetch(); err != nil {
		t.Fatal(err)
	}
	if err := c.deploy("production/app"); err != nil {
		t.Fatal(err)
	}
	if st := readState(c, "production/app"); st.Status != "refused" || len(st.Rejected) != 0 {
		t.Fatalf("expected refused without rejection: %+v", st)
	}
	if err := os.RemoveAll(filepath.Join(work, "staging/other")); err != nil {
		t.Fatal(err)
	}
	writeRelease("staging/keep", 33554432) // so staging is non-empty for removeMissing
	git("add", "-A")
	git("commit", "-qm", "remove other")
	if err := c.fetch(); err != nil {
		t.Fatal(err)
	}
	if err := c.removeMissing("staging", []string{"keep"}); err != nil {
		t.Fatal(err)
	}
	if err := c.deploy("production/app"); err != nil {
		t.Fatal(err)
	}
	if st := readState(c, "production/app"); st.Status != "ok" || st.MemMB != 192 {
		t.Fatalf("expected production/app to be accepted after other was removed: %+v", st)
	}
}
