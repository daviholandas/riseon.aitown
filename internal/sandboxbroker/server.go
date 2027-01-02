package sandboxbroker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/fsx"
)

type sandboxEntry struct {
	deadline time.Time
	taskID   string
	memoryMB int64
}

// How a managed sandbox stopped existing. The values are the stable `code` of the 410 answer to exec on it.
const (
	// EndOOM: the memory cgroup killed the sandbox (its processes, the sentry included).
	EndOOM = "out_of_memory"
	// EndExpired: the idle PID 1 `sleep TTL` ran out, or the broker removed the sandbox at its deadline.
	EndExpired = "expired"
	// EndOutOfDisk: the broker stopped it because its caches, temporaries and home passed the disk limit.
	EndOutOfDisk = "out_of_disk"
	// EndRemoved: the broker or someone with Docker access stopped it (DELETE, docker kill/stop).
	EndRemoved = "removed"
	// EndUnknown: it ended in a way the broker cannot attribute.
	EndUnknown = "unknown"
)

const (
	// endRetention is how long a dead sandbox container stays in Docker, inspectable, before the broker removes it.
	endRetention = 15 * time.Minute
	// endRecordRetention is how long exec on a removed sandbox still answers how it ended.
	endRecordRetention = time.Hour
	// maxEndRecords bounds the records kept in memory (oldest dropped first).
	maxEndRecords = 1024
	// endSettle is how long exec waits for the daemon to record a sandbox that died under the command.
	endSettle = 3 * time.Second
)

// endRecord is what the broker remembers about a sandbox that ended.
type endRecord struct {
	reason   string
	taskID   string
	memoryMB int64
	endedAt  time.Time
}

// Server exposes the restricted Sandbox Broker HTTP API over Unix socket or loopback.
type Server struct {
	policy  Policy
	runtime ContainerRuntime

	// createMu serializes the concurrency check and container creation (no TOCTOU over MaxConcurrent).
	createMu sync.Mutex

	mu        sync.Mutex
	deadlines map[string]sandboxEntry
	// ended holds, by container ID, how a sandbox ended: from the moment the broker sees it dead until
	// endRecordRetention after, whether or not the container still exists.
	ended map[string]endRecord
}

// NewServer constructs a broker HTTP server with the given policy and runtime backend.
func NewServer(policy Policy, runtime ContainerRuntime) *Server {
	return &Server{
		policy:    policy,
		runtime:   runtime,
		deadlines: make(map[string]sandboxEntry),
		ended:     make(map[string]endRecord),
	}
}

// Handler returns the HTTP handler for sandbox lifecycle endpoints.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealth)
	mux.HandleFunc("/v1/sandboxes", s.handleSandboxes)
	mux.HandleFunc("/v1/sandboxes/", s.handleSandboxItem)
	return mux
}

// ReapExpired removes sandboxes whose TTL has elapsed (and cleans their read-only caches), then the dead sandbox
// containers that passed endRetention, and the end records that passed endRecordRetention. Each dead container
// it sees for the first time is classified and recorded, so the same call recovers the state after a broker
// restart. It returns how many containers it removed.
func (s *Server) ReapExpired(ctx context.Context, now time.Time) int {
	s.mu.Lock()
	var expired []struct {
		id     string
		taskID string
	}
	for id, entry := range s.deadlines {
		if !now.Before(entry.deadline) {
			expired = append(expired, struct {
				id     string
				taskID string
			}{id: id, taskID: entry.taskID})
		}
	}
	s.mu.Unlock()

	reaped := 0
	for _, item := range expired {
		if err := s.runtime.Remove(ctx, item.id); err == nil || isContainerNotFound(err) {
			_ = s.policy.removeReadOnlyCache(item.taskID)
			s.mu.Lock()
			delete(s.deadlines, item.id)
			s.mu.Unlock()
			s.recordEnd(item.id, endRecord{reason: EndExpired, taskID: item.taskID, endedAt: now})
			reaped++
		}
	}
	reaped += s.reapEnded(ctx, now)
	return reaped
}

// sandboxActive reports whether a container state still holds a usable sandbox.
func sandboxActive(state string) bool {
	switch state {
	case "created", "running", "restarting", "paused":
		return true
	}
	return false
}

// reapEnded classifies every dead managed container the broker has not recorded yet, then removes those whose
// exit is older than endRetention and the records older than endRecordRetention. A container that vanishes
// between the listing and its inspection is left alone: nothing is known about how it ended.
func (s *Server) reapEnded(ctx context.Context, now time.Time) int {
	existing, err := s.runtime.List(ctx)
	if err != nil {
		log.Printf("dead sandbox sweep skipped: list containers failed: %v", err)
		return 0
	}
	removed := 0
	for _, item := range existing {
		if item.ID == "" || sandboxActive(item.State) {
			continue
		}
		info, err := s.runtime.Inspect(ctx, item.ID)
		if err != nil {
			if !isContainerNotFound(err) {
				log.Printf("sandbox %s: cannot inspect dead container: %v", item.Name, err)
			}
			continue
		}
		if !isManaged(info, s.policy.Runtime) {
			continue
		}
		s.recordDead(ctx, info)
		if info.FinishedAt.IsZero() || now.Sub(info.FinishedAt) >= endRetention {
			if err := s.runtime.Remove(ctx, info.ID); err != nil && !isContainerNotFound(err) {
				log.Printf("sandbox %s: failed to remove dead container: %v", info.Name, err)
				continue
			}
			s.mu.Lock()
			delete(s.deadlines, info.ID)
			s.mu.Unlock()
			if info.Labels[TaskIDLabel] != "" {
				_ = s.policy.removeReadOnlyCache(info.Labels[TaskIDLabel])
			}
			removed++
		}
	}
	s.mu.Lock()
	for id, record := range s.ended {
		if now.Sub(record.endedAt) >= endRecordRetention {
			delete(s.ended, id)
		}
	}
	s.mu.Unlock()
	return removed
}

// isManaged tells whether an inspected container is one of this broker's sandboxes.
func isManaged(info ContainerInfo, runtime string) bool {
	return info.Labels[ManagedByLabel] == ManagedByValue && info.Runtime == runtime && info.ID != ""
}

// classifyEnd decides how a managed container that is no longer active ended, from Docker's own record of its
// exit plus the daemon's event log. A runsc sandbox whose sentry the memory cgroup killed shows OOMKilled=true
// and exit 137 on Docker 29 with runsc release-20261231 (proved in the gVisor lab), which needs no more. When a
// runtime reports no OOM event, exit 137 is read as follows: if nobody asked the daemon for a signal on this
// container, only the memory cgroup kills with SIGKILL. The idle PID 1 ends with 0 exactly when the TTL sleep
// ran out.
func (s *Server) classifyEnd(ctx context.Context, info ContainerInfo) string {
	switch {
	case info.OOMKilled:
		return EndOOM
	case info.ExitCode == 0:
		return EndExpired
	case info.ExitCode == 137 || info.ExitCode == 143:
		if s.deadlineEntry(info.ID).passed(time.Now()) {
			return EndExpired
		}
		if info.ExitCode == 143 {
			return EndRemoved
		}
		killed, err := s.runtime.WasKilled(ctx, info.ID, info.StartedAt)
		if err != nil {
			log.Printf("sandbox %s: cannot tell whether exit 137 was a kill or the memory cgroup: %v", info.Name, err)
			return EndUnknown
		}
		if killed {
			return EndRemoved
		}
		return EndOOM
	default:
		return EndUnknown
	}
}

// endOf returns the recorded end of sandbox id.
func (s *Server) endOf(id string) (endRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.ended[id]
	return record, ok
}

// deadlineEntry returns the TTL bookkeeping of sandbox id (zero when the broker never created it in this life).
func (s *Server) deadlineEntry(id string) sandboxEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deadlines[id]
}

// passed reports whether the TTL deadline elapsed at the given time (never for a zero entry).
func (e sandboxEntry) passed(now time.Time) bool {
	return !e.deadline.IsZero() && !now.Before(e.deadline)
}

// awaitEnd looks for the container's death: once for a command that ended with exit 137, polling for endSettle
// when the exec stream broke (the daemon records the death a moment after the stream of a killed sandbox ends).
func (s *Server) awaitEnd(ctx context.Context, info ContainerInfo, poll bool) (endRecord, bool) {
	deadline := time.Now().Add(endSettle)
	for {
		current, err := s.runtime.Inspect(ctx, info.ID)
		if err == nil && !sandboxActive(current.State) {
			return s.recordDead(ctx, current), true
		}
		// The broker itself stopped it, for the disk limit or its time.
		if record, ok := s.endOf(info.ID); ok && isContainerNotFound(err) {
			return record, true
		}
		if !poll || time.Now().After(deadline) {
			return endRecord{}, false
		}
		select {
		case <-ctx.Done():
			return endRecord{}, false
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// recordDead classifies a dead managed container once and remembers it.
func (s *Server) recordDead(ctx context.Context, info ContainerInfo) endRecord {
	s.mu.Lock()
	record, ok := s.ended[info.ID]
	s.mu.Unlock()
	if ok {
		return record
	}
	entry := s.deadlineEntry(info.ID)
	record = endRecord{
		reason:   s.classifyEnd(ctx, info),
		taskID:   info.Labels[TaskIDLabel],
		memoryMB: entry.memoryMB,
		endedAt:  time.Now(),
	}
	s.recordEnd(info.ID, record)
	return record
}

// recordEnd remembers how sandbox id ended, keeping at most maxEndRecords (oldest first).
func (s *Server) recordEnd(id string, record endRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.ended[id]; ok {
		return // the first verdict stands: removing a dead container is not how it ended
	}
	s.ended[id] = record
	if len(s.ended) > maxEndRecords {
		ids := make([]string, 0, len(s.ended))
		for candidate := range s.ended {
			ids = append(ids, candidate)
		}
		sort.Slice(ids, func(i, j int) bool { return s.ended[ids[i]].endedAt.Before(s.ended[ids[j]].endedAt) })
		for _, id := range ids[:len(s.ended)-maxEndRecords] {
			delete(s.ended, id)
		}
	}
}

// writeGone answers exec on a sandbox that ended: 410 with the stable code and a short message.
func writeGone(w http.ResponseWriter, record endRecord) {
	message := "sandbox is no longer running"
	switch record.reason {
	case EndOOM:
		message = fmt.Sprintf("sandbox ran out of memory (limit %d MB) and was killed", record.memoryMB)
	case EndOutOfDisk:
		message = "sandbox used more disk than its limit for caches, temporary files and home, and was stopped"
	case EndExpired:
		message = "sandbox expired: its time to live elapsed"
	case EndRemoved:
		message = "sandbox was removed"
	}
	body := map[string]any{"error": message, "code": record.reason}
	if record.memoryMB > 0 {
		body["memory_mb"] = record.memoryMB
	}
	writeJSON(w, http.StatusGone, body)
}

func isContainerNotFound(err error) bool {
	if errors.Is(err, ErrNotFound) {
		return true
	}
	var ae *apiError
	return errors.As(err, &ae) && ae.status == http.StatusNotFound
}

// CleanOrphanReadOnlyCaches removes per-run read-only disk cache directories that have no
// corresponding broker-managed container (e.g. left behind after a crash).
// It fails closed if listing containers fails, and holds createMu so an in-flight create is never swept.
func (s *Server) CleanOrphanReadOnlyCaches(ctx context.Context) int {
	if s.policy.WorkspacesRoot == "" {
		return 0
	}
	s.createMu.Lock()
	defer s.createMu.Unlock()

	root := s.policy.readOnlyCacheDir()
	fi, err := os.Lstat(root)
	if err != nil || !fi.IsDir() {
		return 0
	}
	existing, err := s.runtime.List(ctx)
	if err != nil {
		log.Printf("orphan read-only cache cleanup skipped: list containers failed: %v", err)
		return 0
	}
	active := make(map[string]bool, len(existing))
	for _, item := range existing {
		if item.TaskID != "" {
			active[item.TaskID] = true
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return 0
	}
	removed := 0
	for _, entry := range entries {
		name := entry.Name()
		if !taskIDRegexp.MatchString(name) || active[name] {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		if err := fsx.RemoveTree(filepath.Join(root, name)); err != nil {
			log.Printf("orphan read-only cache %s: failed to remove: %v", name, err)
			continue
		}
		removed++
	}
	return removed
}

// diskUser is the cache of one sandbox on the disk.
type diskUser struct {
	taskID string
	dir    string
	remove func() error
}

// diskUsers lists the caches to measure: every read-only one, and the one beside the project of each sandbox that
// runs and may write.
func (s *Server) diskUsers(ctx context.Context) []diskUser {
	var users []diskUser
	root := s.policy.readOnlyCacheDir()
	if fi, err := os.Lstat(root); err == nil && fi.IsDir() {
		entries, _ := os.ReadDir(root)
		for _, entry := range entries {
			if taskID := entry.Name(); entry.IsDir() && taskIDRegexp.MatchString(taskID) {
				users = append(users, diskUser{taskID, filepath.Join(root, taskID), func() error { return s.policy.removeReadOnlyCache(taskID) }})
			}
		}
	}
	existing, err := s.runtime.List(ctx)
	if err != nil {
		log.Printf("disk limit: list containers failed: %v", err)
		return users
	}
	for _, item := range existing {
		if !sandboxActive(item.State) || !taskIDRegexp.MatchString(item.TaskID) {
			continue
		}
		dir := filepath.Join(s.policy.WorkspacesRoot, item.TaskID, ".aitown-cache")
		if fi, err := os.Lstat(dir); err == nil && fi.IsDir() {
			users = append(users, diskUser{item.TaskID, dir, func() error { return fsx.RemoveTree(dir) }})
		}
	}
	return users
}

// EnforceDiskLimit stops and removes any sandbox whose caches, temporaries and home use more than MaxDiskBytes, then
// deletes them so a runaway run affects only itself and not the host disk. The project in the workspace stays.
func (s *Server) EnforceDiskLimit(ctx context.Context) int {
	limit := s.policy.MaxDiskBytes
	if s.policy.WorkspacesRoot == "" || limit <= 0 {
		return 0
	}
	stopped := 0
	for _, user := range s.diskUsers(ctx) {
		taskID := user.taskID
		size, err := dirSizeBytes(user.dir, limit)
		if err != nil {
			if errors.Is(err, fs.ErrPermission) {
				// Fail closed: a sandbox that chmods a cache directory to 0000 cannot hide usage.
				log.Printf("sandbox %s: disk cache unreadable (%v); treating as limit exceeded and stopping sandbox", taskID, err)
			} else {
				log.Printf("sandbox %s: disk cache size check failed: %v", taskID, err)
				continue
			}
		} else if size <= limit {
			continue
		} else {
			log.Printf("sandbox %s: disk cache exceeded limit (%d > %d bytes); stopping sandbox", taskID, size, limit)
		}
		name := "aitown-sbx-" + taskID
		info, err := s.runtime.Inspect(ctx, name)
		if err != nil {
			if !isContainerNotFound(err) {
				log.Printf("sandbox %s: failed to inspect after disk limit overrun: %v", taskID, err)
				continue
			}
			_ = user.remove()
			stopped++
			continue
		}
		if !isManaged(info, s.policy.Runtime) {
			continue
		}
		// Before the removal: a command that is running asks how the sandbox ended as soon as its stream breaks.
		s.recordEnd(info.ID, endRecord{reason: EndOutOfDisk, taskID: taskID, endedAt: time.Now()})
		if err := s.runtime.Remove(ctx, info.ID); err != nil && !isContainerNotFound(err) {
			log.Printf("sandbox %s: failed to stop after disk limit overrun: %v", taskID, err)
			continue
		}
		if err := user.remove(); err != nil {
			log.Printf("sandbox %s: failed to remove the disk cache: %v", taskID, err)
		}
		s.mu.Lock()
		delete(s.deadlines, info.ID)
		s.mu.Unlock()
		stopped++
	}
	return stopped
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                  true,
		"runtime":             s.policy.Runtime,
		"max_concurrent":      s.policy.MaxConcurrent,
		"max_memory_mb":       s.policy.MaxMemoryBytes / (1024 * 1024),
		"max_swap_mb":         min(s.policy.MaxSwapBytes, s.policy.MaxMemoryBytes/4) / (1024 * 1024),
		"max_total_memory_mb": s.policy.MaxTotalMemoryBytes / (1024 * 1024),
	})
}

// checkTotalMemory refuses a sandbox whose memory limit does not fit in the pool of every open sandbox
// (MaxTotalMemoryBytes). A sandbox the broker created before it labelled its memory is counted at the per-sandbox
// maximum, so an unlabelled one can never make the pool overcommit.
func (s *Server) checkTotalMemory(existing []SandboxInfo, memoryBytes int64) error {
	if s.policy.MaxTotalMemoryBytes <= 0 {
		return nil
	}
	reserved := int64(0)
	for _, item := range existing {
		if !sandboxActive(item.State) {
			continue
		}
		if item.MemoryMB > 0 {
			reserved += item.MemoryMB * 1024 * 1024
		} else {
			reserved += s.policy.MaxMemoryBytes
		}
	}
	if reserved+memoryBytes > s.policy.MaxTotalMemoryBytes {
		return fmt.Errorf("sandbox memory pool full: %d MiB reserved of %d MiB, this sandbox needs %d MiB",
			reserved/(1024*1024), s.policy.MaxTotalMemoryBytes/(1024*1024), memoryBytes/(1024*1024))
	}
	return nil
}

func (s *Server) handleSandboxes(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		items, err := s.runtime.List(r.Context())
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"sandboxes": items})

	case http.MethodPost:
		var req CreateRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON: %v", err))
			return
		}
		spec, err := s.policy.ValidateAndBuild(req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		info, status, err := s.createLocked(r.Context(), spec, req.WorkspaceReadOnly)
		if err != nil {
			writeError(w, status, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, info)

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// createLocked checks the concurrency limit and creates the sandbox under createMu.
func (s *Server) createLocked(ctx context.Context, spec ValidatedSpec, readOnly bool) (SandboxInfo, int, error) {
	s.createMu.Lock()
	defer s.createMu.Unlock()

	existing, err := s.runtime.List(ctx)
	if err != nil {
		return SandboxInfo{}, http.StatusBadGateway, err
	}
	active := 0
	for _, item := range existing {
		if sandboxActive(item.State) {
			active++
		} else if item.Name == spec.Name {
			// The sandbox of this run that died (it ran out of memory) keeps its container until the broker sweeps
			// it; its name must be free for the replacement. Its cache stays: the run continues with it.
			s.replaceDead(ctx, item.ID)
		}
	}
	if s.policy.MaxConcurrent > 0 && active >= s.policy.MaxConcurrent {
		return SandboxInfo{}, http.StatusTooManyRequests, fmt.Errorf("concurrency limit reached (%d active sandboxes)", active)
	}
	if err := s.checkTotalMemory(existing, spec.MemoryBytes); err != nil {
		return SandboxInfo{}, http.StatusTooManyRequests, err
	}
	created, roCacheCreated, err := s.policy.ensureWorkspace(spec.TaskID, readOnly)
	if err != nil {
		return SandboxInfo{}, http.StatusInternalServerError, fmt.Errorf("prepare workspace: %w", err)
	}
	info, err := s.runtime.CreateAndStart(ctx, spec)
	if err != nil {
		if roCacheCreated {
			_ = s.policy.removeReadOnlyCache(spec.TaskID)
		}
		if created {
			s.policy.removeNewWorkspace(spec.TaskID)
		}
		return SandboxInfo{}, http.StatusBadGateway, err
	}
	deadline := time.Now().Add(time.Duration(spec.TTLSeconds) * time.Second)
	s.mu.Lock()
	s.deadlines[info.ID] = sandboxEntry{
		deadline: deadline,
		taskID:   spec.TaskID,
		memoryMB: spec.MemoryBytes / (1024 * 1024),
	}
	s.mu.Unlock()
	info.MemoryMB = spec.MemoryBytes / (1024 * 1024)
	info.ExpiresAt = deadline.UTC()
	return info, http.StatusCreated, nil
}

// replaceDead removes the dead managed container id, recording how it ended. Its read-only cache stays: the
// replacement created for the same run continues with it.
func (s *Server) replaceDead(ctx context.Context, id string) {
	info, err := s.runtime.Inspect(ctx, id)
	if err != nil || !isManaged(info, s.policy.Runtime) {
		return
	}
	s.recordDead(ctx, info)
	if err := s.runtime.Remove(ctx, info.ID); err != nil && !isContainerNotFound(err) {
		log.Printf("sandbox %s: failed to replace dead container: %v", info.Name, err)
		return
	}
	s.mu.Lock()
	delete(s.deadlines, info.ID)
	s.mu.Unlock()
}

// resolveManaged inspects ref and returns it only if it is a broker-managed runsc sandbox.
// Any other container (or a missing one) yields ok=false so the API never confirms other containers exist.
// A missing container the broker saw ending returns its record: exec answers 410 then, never 404.
func (s *Server) resolveManaged(w http.ResponseWriter, ctx context.Context, ref string) (info ContainerInfo, gone endRecord, ok bool) {
	info, err := s.runtime.Inspect(ctx, ref)
	if err != nil {
		if isContainerNotFound(err) {
			if record, recorded := s.endOf(ref); recorded {
				return ContainerInfo{}, record, false
			}
			writeError(w, http.StatusNotFound, "sandbox not found")
		} else {
			writeError(w, http.StatusBadGateway, "inspect failed")
		}
		return ContainerInfo{}, endRecord{}, false
	}
	if !isManaged(info, s.policy.Runtime) {
		writeError(w, http.StatusNotFound, "sandbox not found")
		return ContainerInfo{}, endRecord{}, false
	}
	return info, endRecord{}, true
}

func (s *Server) handleSandboxItem(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/")
	if rest == "" {
		writeError(w, http.StatusNotFound, "missing sandbox id")
		return
	}
	if strings.HasSuffix(rest, "/exec") {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		id := strings.TrimSuffix(rest, "/exec")
		if id == "" || strings.Contains(id, "/") {
			writeError(w, http.StatusBadRequest, "invalid sandbox id")
			return
		}
		var req ExecRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON: %v", err))
			return
		}
		if len(req.Command) == 0 {
			writeError(w, http.StatusBadRequest, "exec command cannot be empty")
			return
		}
		// Request-shape errors are the caller's (400); the runtime re-validates env as defence in depth.
		if _, err := validateEnv(req.Env); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		timeout, err := s.policy.ResolveExecTimeout(req.TimeoutSeconds)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		info, gone, ok := s.resolveManaged(w, r.Context(), id)
		if !ok {
			if gone.reason != "" {
				writeGone(w, gone)
			}
			return
		}
		taskID := info.Labels[TaskIDLabel]
		if !taskIDRegexp.MatchString(taskID) {
			writeError(w, http.StatusNotFound, "sandbox not found")
			return
		}
		if !sandboxActive(info.State) {
			writeGone(w, s.recordDead(r.Context(), info))
			return
		}
		workdir, err := sanitizeWorkspaceSubpath(taskID, req.Workdir)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		execReq := ExecRequest{
			Command:        WrapWithTimeout(req.Command, timeout),
			Workdir:        workdir,
			Env:            req.Env,
			TimeoutSeconds: timeout,
		}
		// The in-container `timeout` kills the process; this context is only a backstop for the stream.
		ctx, cancel := context.WithTimeout(r.Context(), time.Duration(timeout+ExecKillAfterSeconds+ExecStreamGraceSeconds)*time.Second)
		defer cancel()
		started := time.Now()
		res, err := s.runtime.Exec(ctx, info.ID, execReq)
		// A sandbox killed under the command (memory cgroup) ends the exec without a normal exit status: the
		// stream breaks, or Docker reports exit 128 (its code for an exec that could not run in a container that
		// died; gVisor's shim: "containerManager.WaitPID failed: EOF"). The exit 137 of a command the timeout
		// wrapper killed is not that. The daemon records the death a moment after the exec ends, and the probe must
		// outlive an exec context that expired with the stream.
		if err != nil || res.ExitCode == 128 || res.ExitCode == 137 {
			probeCtx, cancelProbe := context.WithTimeout(context.WithoutCancel(r.Context()), endSettle+controlTimeout)
			record, ended := s.awaitEnd(probeCtx, info, err != nil || res.ExitCode == 128)
			cancelProbe()
			if ended {
				writeGone(w, record)
				return
			}
		}
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		if (res.ExitCode == 124 || res.ExitCode == 137) && time.Since(started) >= time.Duration(timeout)*time.Second-time.Second {
			res.TimedOut = true
		}
		writeJSON(w, http.StatusOK, res)
		return
	}

	if strings.Contains(rest, "/") {
		writeError(w, http.StatusNotFound, "unknown endpoint")
		return
	}
	if r.Method != http.MethodDelete {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	info, gone, ok := s.resolveManaged(w, r.Context(), rest)
	if !ok {
		if gone.reason != "" {
			// Already gone: the caller only needs it gone.
			writeJSON(w, http.StatusOK, map[string]any{"removed": true, "id": rest})
		}
		return
	}
	if err := s.runtime.Remove(r.Context(), info.ID); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	taskID := info.Labels[TaskIDLabel]
	if taskID != "" {
		_ = s.policy.removeReadOnlyCache(taskID)
	}
	s.mu.Lock()
	entry := s.deadlines[info.ID]
	delete(s.deadlines, info.ID)
	s.mu.Unlock()
	s.recordEnd(info.ID, endRecord{reason: EndRemoved, taskID: taskID, memoryMB: entry.memoryMB, endedAt: time.Now()})
	writeJSON(w, http.StatusOK, map[string]any{"removed": true, "id": info.ID})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
