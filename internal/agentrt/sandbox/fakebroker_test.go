package sandbox

// This file is the test double of the sandbox broker. It speaks the broker's HTTP API on a Unix socket and really
// executes the commands it receives in a temporary directory, so the shell parts of the tools are exercised for
// real: process groups, timeouts, kill escalation, symlinks, binary files and byte-for-byte content. The 410
// answers (out of memory, expired, removed), the 429 of a full server and the DELETE retries are emulated at the
// API level the real broker documents in internal/sandboxbroker/server.go.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	fakeMaxExecSeconds   = 1800
	fakeDefaultExecSecs  = 600
	fakeKillAfter        = 3 * time.Second
	fakeMaxTTLSeconds    = 3900
	fakeDefaultMemoryMB  = 4096
	fakeOOMDelay         = 200 * time.Millisecond
	fakeOOMCommandMarker = "aitown-fake-oom"
)

type fakeOptions struct {
	// runtime is the value of the create answer; empty means runsc.
	runtime string
	// maxConcurrent bounds the active sandboxes; zero means 16.
	maxConcurrent int
	// maxMemoryMB bounds the memory of a sandbox; zero means 4096.
	maxMemoryMB int64
	// lieReadOnly makes the mount table report the workspace writable even for a read-only sandbox.
	lieReadOnly bool
	// dockerImage runs the sandboxes as real containers of that image instead of host processes.
	dockerImage string
}

type fakeBroker struct {
	t      *testing.T
	opts   fakeOptions
	root   string
	sock   string
	ln     net.Listener
	srv    *http.Server
	client *brokerClient

	mu           sync.Mutex
	containers   map[string]*fakeContainer
	ended        map[string]fakeEnd
	creates      []createRequest
	execs        []execRequest
	execBodies   []int
	deletes      int
	deleteFails  int
	hangExec     bool
	unhang       chan struct{}
	unhangClosed bool
}

type fakeContainer struct {
	id        string
	taskID    string
	readOnly  bool
	memoryMB  int64
	expiresAt time.Time
}

type fakeEnd struct {
	code     string
	memoryMB int64
}

func newFakeBroker(t *testing.T, opts fakeOptions) *fakeBroker {
	t.Helper()
	if opts.runtime == "" {
		opts.runtime = "runsc"
	}
	if opts.maxConcurrent == 0 {
		opts.maxConcurrent = 16
	}
	if opts.maxMemoryMB == 0 {
		opts.maxMemoryMB = fakeDefaultMemoryMB
	}
	dir, err := os.MkdirTemp("", "aitown-sbx-")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	f := &fakeBroker{
		t:          t,
		opts:       opts,
		root:       dir,
		sock:       filepath.Join(dir, "broker.sock"),
		containers: make(map[string]*fakeContainer),
		ended:      make(map[string]fakeEnd),
		unhang:     make(chan struct{}),
	}
	f.ln, err = net.Listen("unix", f.sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	f.srv = &http.Server{Handler: http.HandlerFunc(f.serveHTTP)}
	go func() { _ = f.srv.Serve(f.ln) }()
	f.client = newBrokerClient(f.sock)
	t.Cleanup(func() {
		f.mu.Lock()
		if !f.unhangClosed {
			f.unhangClosed = true
			close(f.unhang)
		}
		f.mu.Unlock()
		_ = f.srv.Close()
		if opts.dockerImage != "" {
			f.mu.Lock()
			for task := range f.containers {
				_ = exec.Command("docker", "rm", "-f", containerName(task)).Run()
			}
			f.mu.Unlock()
		}
		restorePerms(f.root)
		_ = os.RemoveAll(f.root)
	})
	return f
}

func restorePerms(root string) {
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err == nil && info.IsDir() {
			_ = os.Chmod(p, 0o755)
		}
		return nil
	})
}

func (f *fakeBroker) sandboxes() *Sandboxes {
	return New(Options{BrokerSocket: f.sock, Profiles: testProfiles()})
}

func (f *fakeBroker) wsDir(taskID string) string {
	return filepath.Join(f.root, "workspaces", taskID)
}

func (f *fakeBroker) cacheDir(taskID string) string {
	return filepath.Join(f.root, "cache", taskID)
}

func (f *fakeBroker) cacheTmp(taskID string) string {
	return filepath.Join(f.cacheDir(taskID), "tmp")
}

func (f *fakeBroker) setHangExec(hang bool) {
	f.mu.Lock()
	f.hangExec = hang
	f.mu.Unlock()
}

// unhangAll releases every handler blocked by setHangExec(true) and lets new ones answer again.
func (f *fakeBroker) unhangAll() {
	f.mu.Lock()
	f.hangExec = false
	if !f.unhangClosed {
		f.unhangClosed = true
		close(f.unhang)
	}
	f.mu.Unlock()
}

func (f *fakeBroker) setDeleteFailures(n int) {
	f.mu.Lock()
	f.deleteFails = n
	f.mu.Unlock()
}

func (f *fakeBroker) deleteCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.deletes
}

func (f *fakeBroker) activeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.containers)
}

func (f *fakeBroker) lastCreate() createRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.creates) == 0 {
		return createRequest{}
	}
	return f.creates[len(f.creates)-1]
}

func (f *fakeBroker) execRequests() []execRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]execRequest(nil), f.execs...)
}

func (f *fakeBroker) lastExec() execRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.execs) == 0 {
		return execRequest{}
	}
	return f.execs[len(f.execs)-1]
}

func (f *fakeBroker) maxExecBody() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	most := 0
	for _, n := range f.execBodies {
		if n > most {
			most = n
		}
	}
	return most
}

// setRuntime changes the runtime the create answer reports (a broker that lost its isolation).
func (f *fakeBroker) setRuntime(runtime string) {
	f.mu.Lock()
	f.opts.runtime = runtime
	f.mu.Unlock()
}

// vanish removes the sandbox of taskID without leaving an end record, as a docker rm the broker never saw.
func (f *fakeBroker) vanish(taskID string) {
	f.mu.Lock()
	delete(f.containers, taskID)
	delete(f.ended, taskID)
	f.mu.Unlock()
	restoreDirPerms(f.wsDir(taskID))
}

// expire forces the sandbox of taskID past its time to live.
func (f *fakeBroker) expire(taskID string) {
	f.mu.Lock()
	if c, ok := f.containers[taskID]; ok {
		c.expiresAt = time.Now().Add(-time.Second)
	}
	f.mu.Unlock()
}

// removeContainer is another actor removing the sandbox of taskID (a docker kill, a cache limit, a person).
func (f *fakeBroker) removeContainer(taskID, reason string) {
	f.mu.Lock()
	c, ok := f.containers[taskID]
	if ok {
		record := fakeEnd{code: reason, memoryMB: c.memoryMB}
		delete(f.containers, taskID)
		f.ended[taskID] = record
	}
	f.mu.Unlock()
	if ok {
		if f.opts.dockerImage != "" {
			_ = exec.Command("docker", "rm", "-f", containerName(taskID)).Run()
		}
		restoreDirPerms(f.wsDir(taskID))
	}
}

func restoreDirPerms(dir string) {
	_ = os.Chmod(dir, 0o755)
}

func (f *fakeBroker) writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeBroker) writeError(w http.ResponseWriter, code int, message string) {
	f.writeJSON(w, code, map[string]string{"error": message})
}

func (f *fakeBroker) serveHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/healthz":
		f.writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case r.URL.Path == "/v1/sandboxes":
		if r.Method != http.MethodPost {
			f.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		f.handleCreate(w, r)
	case strings.HasPrefix(r.URL.Path, "/v1/sandboxes/"):
		rest := strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/")
		if strings.HasSuffix(rest, "/exec") {
			ref := strings.TrimSuffix(rest, "/exec")
			f.handleExec(w, r, ref)
			return
		}
		if r.Method != http.MethodDelete {
			f.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		f.handleDelete(w, r, rest)
	default:
		f.writeError(w, http.StatusNotFound, "unknown endpoint")
	}
}

func decodeBody(w http.ResponseWriter, r *http.Request, v any) (int, bool) {
	data, err := io.ReadAll(io.LimitReader(r.Body, maxBrokerBody+2))
	if err != nil {
		http.Error(w, "read body failed", http.StatusBadRequest)
		return 0, false
	}
	if len(data) > maxBrokerBody {
		http.Error(w, `{"error":"invalid JSON: request body too large"}`, http.StatusBadRequest)
		return len(data), false
	}
	if err := json.Unmarshal(data, v); err != nil {
		http.Error(w, `{"error":"invalid JSON"}`, http.StatusBadRequest)
		return len(data), false
	}
	return len(data), true
}

func (f *fakeBroker) handleCreate(w http.ResponseWriter, r *http.Request) {
	var req createRequest
	if _, ok := decodeBody(w, r, &req); !ok {
		return
	}
	if !taskIDRegexp.MatchString(req.TaskID) {
		f.writeError(w, http.StatusBadRequest, "invalid task_id")
		return
	}
	if req.MemoryMB < 0 || req.MemoryMB > f.opts.maxMemoryMB {
		f.writeError(w, http.StatusBadRequest, "requested memory exceeds policy maximum")
		return
	}
	if req.TTLSeconds < 0 || req.TTLSeconds > fakeMaxTTLSeconds {
		f.writeError(w, http.StatusBadRequest, "requested ttl exceeds policy maximum")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.creates = append(f.creates, req)
	if len(f.containers) >= f.opts.maxConcurrent {
		f.writeError(w, http.StatusTooManyRequests, fmt.Sprintf("concurrency limit reached (%d active sandboxes)", len(f.containers)))
		return
	}
	if _, exists := f.containers[req.TaskID]; exists {
		f.writeError(w, http.StatusBadGateway, "create container: container name already in use")
		return
	}
	id := make([]byte, 32)
	_, _ = rand.Read(id)
	ttl := req.TTLSeconds
	if ttl == 0 {
		ttl = fakeMaxTTLSeconds
	}
	memory := req.MemoryMB
	if memory == 0 {
		memory = f.opts.maxMemoryMB
	}
	c := &fakeContainer{
		id:        hex.EncodeToString(id),
		taskID:    req.TaskID,
		readOnly:  req.WorkspaceReadOnly,
		memoryMB:  memory,
		expiresAt: time.Now().Add(time.Duration(ttl) * time.Second),
	}
	if err := f.prepareContainer(c, ttl); err != nil {
		f.writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	f.containers[req.TaskID] = c
	delete(f.ended, req.TaskID)
	f.writeJSON(w, http.StatusCreated, sandboxInfo{
		ID:        c.id,
		Name:      containerName(c.taskID),
		TaskID:    c.taskID,
		Image:     "aitown/sandbox-base:1.0.0",
		Runtime:   f.opts.runtime,
		State:     "running",
		MemoryMB:  c.memoryMB,
		ExpiresAt: c.expiresAt.UTC().Format(time.RFC3339Nano),
	})
}

// prepareContainer makes the directories (host runner) or starts the container (docker runner).
func (f *fakeBroker) prepareContainer(c *fakeContainer, ttl int) error {
	ws := f.wsDir(c.taskID)
	if err := os.MkdirAll(ws, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(f.cacheTmp(c.taskID), 0o755); err != nil {
		return err
	}
	if f.opts.dockerImage != "" {
		// A real container runs as uid 1000: the bind-mounted directories are world-writable for this test.
		_ = os.Chmod(ws, 0o777)
		_ = os.Chmod(f.cacheDir(c.taskID), 0o777)
		_ = os.Chmod(f.cacheTmp(c.taskID), 0o777)
	} else if c.readOnly {
		if err := os.Chmod(ws, 0o555); err != nil {
			return err
		}
	}
	if c.readOnly {
		if err := os.Chmod(ws, 0o555); err != nil {
			return err
		}
	}
	if f.opts.dockerImage != "" {
		return f.dockerStart(c, ttl)
	}
	return nil
}

func (f *fakeBroker) dockerStart(c *fakeContainer, ttl int) error {
	args := []string{"run", "-d",
		"--name", containerName(c.taskID),
		"--network", "none",
		"--read-only",
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges:true",
		"--memory", fmt.Sprintf("%dm", c.memoryMB),
		"--pids-limit", "512",
		"--tmpfs", "/tmp:rw,noexec,nosuid,nodev,size=64m",
		"--tmpfs", "/home/agent:rw,noexec,nosuid,nodev,size=64m,uid=1000,gid=1000",
		"--mount", fmt.Sprintf("type=bind,source=%s,target=/workspaces/%s%s", f.wsDir(c.taskID), c.taskID, roSuffix(c.readOnly)),
		"--mount", fmt.Sprintf("type=bind,source=%s,target=/cache", f.cacheDir(c.taskID)),
		"--workdir", "/workspaces",
		f.opts.dockerImage,
		"sleep", fmt.Sprintf("%d", ttl),
	}
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker run: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func roSuffix(readOnly bool) string {
	if readOnly {
		return ",readonly"
	}
	return ""
}

func (f *fakeBroker) handleExec(w http.ResponseWriter, r *http.Request, ref string) {
	if r.Method != http.MethodPost {
		f.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req execRequest
	bodyLen, ok := decodeBody(w, r, &req)
	if !ok {
		return
	}
	f.mu.Lock()
	f.execBodies = append(f.execBodies, bodyLen)
	f.mu.Unlock()
	if len(req.Command) == 0 {
		f.writeError(w, http.StatusBadRequest, "exec command cannot be empty")
		return
	}
	if req.TimeoutSeconds < 0 || req.TimeoutSeconds > fakeMaxExecSeconds {
		f.writeError(w, http.StatusBadRequest, "requested timeout exceeds policy maximum")
		return
	}
	seconds := req.TimeoutSeconds
	if seconds == 0 {
		seconds = fakeDefaultExecSecs
	}
	f.mu.Lock()
	hang := f.hangExec
	if hang {
		unhang := f.unhang
		f.mu.Unlock()
		select {
		case <-unhang:
		case <-r.Context().Done():
		}
		f.writeError(w, http.StatusBadGateway, "exec stream failed")
		return
	}
	c, record, found := f.resolve(ref)
	if !found {
		f.mu.Unlock()
		if record.code != "" {
			f.writeGone(w, record)
		} else {
			f.writeError(w, http.StatusNotFound, "sandbox not found")
		}
		return
	}
	if time.Now().After(c.expiresAt) {
		record := fakeEnd{code: codeExpired, memoryMB: c.memoryMB}
		delete(f.containers, c.taskID)
		f.ended[c.taskID] = record
		restoreDirPerms(f.wsDir(c.taskID))
		f.mu.Unlock()
		if f.opts.dockerImage != "" {
			_ = exec.Command("docker", "rm", "-f", containerName(c.taskID)).Run()
		}
		f.writeGone(w, record)
		return
	}
	f.execs = append(f.execs, req)
	f.mu.Unlock()

	workdir, err := sanitizeWorkdir(c.taskID, req.Workdir)
	if err != nil {
		f.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if f.opts.dockerImage != "" {
		f.execDocker(w, c, req, workdir, seconds)
		return
	}
	f.execHost(w, c, req, workdir, seconds)
}

// findLocked finds the active container by name or id. Callers hold f.mu.
func (f *fakeBroker) findLocked(ref string) (*fakeContainer, bool) {
	taskID := strings.TrimPrefix(ref, "aitown-sbx-")
	if c, ok := f.containers[taskID]; ok && (c.id == ref || ref == containerName(taskID)) {
		return c, true
	}
	for _, c := range f.containers {
		if c.id == ref {
			return c, true
		}
	}
	return nil, false
}

// resolve finds the active container by name or id. A ref that is gone answers with the recorded end.
func (f *fakeBroker) resolve(ref string) (*fakeContainer, fakeEnd, bool) {
	taskID := strings.TrimPrefix(ref, "aitown-sbx-")
	if c, ok := f.findLocked(ref); ok {
		return c, fakeEnd{}, true
	}
	if record, ok := f.ended[taskID]; ok {
		return nil, record, false
	}
	return nil, fakeEnd{}, false
}

func (f *fakeBroker) writeGone(w http.ResponseWriter, record fakeEnd) {
	message := "sandbox is no longer running"
	switch record.code {
	case codeOutOfMemory:
		message = fmt.Sprintf("sandbox ran out of memory (limit %d MB) and was killed", record.memoryMB)
	case codeExpired:
		message = "sandbox expired: its time to live elapsed"
	case codeRemoved:
		message = "sandbox was removed"
	}
	body := map[string]any{"error": message, "code": record.code}
	if record.memoryMB > 0 {
		body["memory_mb"] = record.memoryMB
	}
	f.writeJSON(w, http.StatusGone, body)
}

func (f *fakeBroker) handleDelete(w http.ResponseWriter, r *http.Request, ref string) {
	f.mu.Lock()
	f.deletes++
	fail := f.deleteFails > 0
	if fail {
		f.deleteFails--
	}
	if fail {
		f.mu.Unlock()
		f.writeError(w, http.StatusBadGateway, "docker daemon unavailable")
		return
	}
	c, found := f.findLocked(ref)
	taskID := strings.TrimPrefix(ref, "aitown-sbx-")
	hasRecord := false
	if found {
		taskID = c.taskID
		record := fakeEnd{code: codeRemoved, memoryMB: c.memoryMB}
		delete(f.containers, taskID)
		f.ended[taskID] = record
	} else {
		_, hasRecord = f.ended[taskID]
	}
	f.mu.Unlock()
	switch {
	case found:
		if f.opts.dockerImage != "" {
			_ = exec.Command("docker", "rm", "-f", containerName(taskID)).Run()
		}
		if c.readOnly {
			_ = os.RemoveAll(f.cacheDir(taskID))
		}
		restoreDirPerms(f.wsDir(taskID))
		f.writeJSON(w, http.StatusOK, map[string]any{"removed": true, "id": c.id})
	case hasRecord:
		f.writeJSON(w, http.StatusOK, map[string]any{"removed": true, "id": ref})
	default:
		f.writeError(w, http.StatusNotFound, "sandbox not found")
	}
}

// sanitizeWorkdir mirrors the broker: the work directory stays strictly under /workspaces/<taskID>.
func sanitizeWorkdir(taskID, raw string) (string, error) {
	base := "/workspaces/" + taskID
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "." {
		return base, nil
	}
	if strings.Contains(trimmed, "\x00") || strings.Contains(trimmed, "..") {
		return "", fmt.Errorf("unsafe workdir %q: path traversal is forbidden", raw)
	}
	var candidate string
	if strings.HasPrefix(trimmed, "/") {
		candidate = path.Clean(trimmed)
	} else {
		candidate = path.Clean(path.Join(base, trimmed))
	}
	if candidate != base && !strings.HasPrefix(candidate, base+"/") {
		return "", fmt.Errorf("unsafe workdir %q: must remain inside %s", raw, base)
	}
	return candidate, nil
}

func (f *fakeBroker) translate(c *fakeContainer, s string) string {
	ws := "/workspaces/" + c.taskID
	switch {
	case s == ws:
		return f.wsDir(c.taskID)
	case strings.HasPrefix(s, ws+"/"):
		return f.wsDir(c.taskID) + s[len(ws):]
	case s == "/cache":
		return f.cacheDir(c.taskID)
	case strings.HasPrefix(s, "/cache/"):
		return f.cacheDir(c.taskID) + s[len("/cache"):]
	}
	return s
}

func (f *fakeBroker) mapWorkdir(c *fakeContainer, workdir string) string {
	base := "/workspaces/" + c.taskID
	if workdir == base {
		return f.wsDir(c.taskID)
	}
	return f.wsDir(c.taskID) + strings.TrimPrefix(workdir, base)
}

func hasOOMMarker(argv []string) bool {
	for _, arg := range argv {
		if strings.Contains(arg, fakeOOMCommandMarker) {
			return true
		}
	}
	return false
}

// execHost runs the command as a host process inside the mapped directories, with the timeout and process-group
// behavior of the broker.
func (f *fakeBroker) execHost(w http.ResponseWriter, c *fakeContainer, req execRequest, workdir string, seconds int) {
	// The mount table read of the read-only proof answers as the container kernel would.
	if len(req.Command) == 3 && req.Command[0] == "cat" && req.Command[1] == "--" && req.Command[2] == "/proc/self/mountinfo" {
		options := "rw"
		if c.readOnly && !f.opts.lieReadOnly {
			options = "ro"
		}
		mountinfo := "1 0 8:1 / / rw,relatime - ext4 /dev/root rw\n" +
			fmt.Sprintf("2 1 0:20 / /workspaces/%s %s,relatime - volume /dev/null rw\n", c.taskID, options)
		f.writeJSON(w, http.StatusOK, execResponse{ExitCode: 0, Stdout: mountinfo})
		return
	}
	argv := make([]string, len(req.Command))
	for i, arg := range req.Command {
		argv[i] = f.translate(c, arg)
	}
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + f.cacheDir(c.taskID),
		"TMPDIR=" + f.cacheTmp(c.taskID),
		"LANG=C.UTF-8",
	}
	for k, v := range req.Env {
		env = append(env, k+"="+v)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = f.mapWorkdir(c, workdir)
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	start := time.Now()
	if err := cmd.Start(); err != nil {
		f.writeError(w, http.StatusBadGateway, "start exec: "+err.Error())
		return
	}
	pid := cmd.Process.Pid
	var finishMu sync.Mutex
	finished := false
	timer := time.AfterFunc(time.Duration(seconds)*time.Second, func() {
		finishMu.Lock()
		if finished {
			finishMu.Unlock()
			return
		}
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		finishMu.Unlock()
		time.AfterFunc(fakeKillAfter, func() {
			finishMu.Lock()
			if !finished {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
			finishMu.Unlock()
		})
	})
	oom := hasOOMMarker(argv)
	if oom {
		time.AfterFunc(fakeOOMDelay, func() {
			finishMu.Lock()
			if !finished {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
			finishMu.Unlock()
		})
	}
	err := cmd.Wait()
	timer.Stop()
	finishMu.Lock()
	finished = true
	finishMu.Unlock()

	if oom {
		f.mu.Lock()
		record := fakeEnd{code: codeOutOfMemory, memoryMB: c.memoryMB}
		if cur, ok := f.containers[c.taskID]; ok && cur == c {
			delete(f.containers, c.taskID)
			f.ended[c.taskID] = record
		}
		f.mu.Unlock()
		restoreDirPerms(f.wsDir(c.taskID))
		f.writeGone(w, record)
		return
	}
	code := 0
	if err != nil {
		code = 1
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
			if code < 0 {
				// A process killed by a signal reports 128+signal, as Docker does.
				code = 128 + int(exitErr.Sys().(syscall.WaitStatus).Signal())
			}
		}
	}
	res := execResponse{ExitCode: code, Stdout: stdout.String(), Stderr: stderr.String()}
	if (code == 124 || code == 137) && time.Since(start) >= time.Duration(seconds)*time.Second-time.Second {
		res.TimedOut = true
	}
	f.writeJSON(w, http.StatusOK, res)
}

// execDocker runs the command in the real container of the sandbox with coreutils timeout, as the broker does.
func (f *fakeBroker) execDocker(w http.ResponseWriter, c *fakeContainer, req execRequest, workdir string, seconds int) {
	args := []string{"exec", "-w", workdir}
	for k, v := range req.Env {
		args = append(args, "--env", k+"="+v)
	}
	args = append(args, containerName(c.taskID), "timeout", "--kill-after=2s", "--", fmt.Sprintf("%ds", seconds))
	args = append(args, req.Command...)
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds)*time.Second+30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	start := time.Now()
	err := cmd.Run()
	code := 0
	if err != nil {
		code = 1
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
		}
	}
	res := execResponse{ExitCode: code, Stdout: stdout.String(), Stderr: stderr.String()}
	if (code == 124 || code == 137) && time.Since(start) >= time.Duration(seconds)*time.Second-time.Second {
		res.TimedOut = true
	}
	f.writeJSON(w, http.StatusOK, res)
}
