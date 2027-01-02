package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

const (
	traceMaxSteps         = 500
	traceKeepHeadSteps    = 100
	traceKeepTailSteps    = 400
	traceMaxCommandBytes  = 8 << 10
	traceMaxOutputBytes   = 16 << 10
	traceMaxRunBytes      = 2 << 20
	traceMaxAge           = 30 * 24 * time.Hour
	traceMaxTotalBytes    = 200 << 20
	traceMaxActivityBytes = 200
	traceFetchTimeout     = 1800 * time.Millisecond
	traceMiddleCut        = "\n[... truncated ...]\n"
	traceRedacted         = "[REDACTED]"
)

// Redaction patterns mirroring nodes/bright/images/hermes/run_trace.py using RE2.
var (
	tracePEMRE        = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*(?:PRIVATE KEY|CERTIFICATE|RSA|EC|OPENSSH)-----[\s\S]*?(?:-----END [A-Z0-9 ]*(?:PRIVATE KEY|CERTIFICATE|RSA|EC|OPENSSH)-----|$)`)
	traceURLCredsRE   = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@]+:)[^@\s/]+(@)`)
	traceJSONKVRE     = regexp.MustCompile(`(?i)("(?:[A-Za-z0-9_-]*(?:api_?key|auth_?token|access_?token|refresh_?token|client_?secret|private_?key|secret|password|passwd|token|x-api-key|x-auth-token))"\s*:\s*)"(?:\\.|[^"\\])*"`)
	traceAuthHeaderRE = regexp.MustCompile(`(?i)((?:proxy-)?authorization["']?\s*[:=]\s*["']?(?:bearer|basic|token|digest)\s+)[^\s"',;}\]]+`)
	traceHeaderKeyRE  = regexp.MustCompile(`(?i)(x-(?:api-key|auth-token|access-token|anthropic-api-key)\s*[:=]\s*["']?)[^\s"',;}\]()]+`)
	traceBearerRE     = regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9._~+/=-]{16,}`)
	traceEnvKVRE      = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9])([A-Za-z0-9_-]*(?:_|-|\b)(?:key|token|secret|password|passwd)["']?\s*[:=]\s*)(?:"[^"\n]*"|'[^'\n]*'|[^\s"',;}\]()]+)`)
	traceJWTRE        = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*`)
	traceKnownTokRE   = regexp.MustCompile(`\b(?:sk-ant-[A-Za-z0-9_-]{12,}|sk-(?:proj-|svcacct-|admin-)?[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|AKIA[0-9A-Z]{16}|xox[baprs]-[A-Za-z0-9-]{10,}|ya29\.[A-Za-z0-9_.-]{20,}|1//0[A-Za-z0-9_-]{30,}|AIza[0-9A-Za-z_-]{30,}|hf_[A-Za-z0-9]{20,}|glpat-[A-Za-z0-9_-]{20,}|npm_[A-Za-z0-9]{20,}|\d{8,12}:AA[A-Za-z0-9_-]{25,})`)
)

func redactTraceSecrets(text string) string {
	if text == "" {
		return ""
	}
	out := tracePEMRE.ReplaceAllString(text, traceRedacted)
	out = traceURLCredsRE.ReplaceAllString(out, "${1}"+traceRedacted+"${2}")
	out = traceJSONKVRE.ReplaceAllString(out, `${1}"`+traceRedacted+`"`)
	out = traceAuthHeaderRE.ReplaceAllString(out, "${1}"+traceRedacted)
	out = traceHeaderKeyRE.ReplaceAllString(out, "${1}"+traceRedacted)
	out = traceBearerRE.ReplaceAllString(out, "${1}"+traceRedacted)
	out = traceEnvKVRE.ReplaceAllStringFunc(out, func(m string) string {
		sub := traceEnvKVRE.FindStringSubmatch(m)
		if len(sub) < 3 {
			return m
		}
		val := strings.Trim(m[len(sub[1])+len(sub[2]):], `"'`)
		// The value matcher stops before the closing bracket; leave an
		// already-redacted marker intact on repeated sanitization.
		if val == traceRedacted || val == strings.TrimSuffix(traceRedacted, "]") {
			return m
		}
		return sub[1] + sub[2] + traceRedacted
	})
	out = traceJWTRE.ReplaceAllString(out, traceRedacted)
	out = traceKnownTokRE.ReplaceAllString(out, traceRedacted)
	return out
}

// sanitizeTraceText redacts secrets before middle-truncating to maxBytes UTF-8 bytes.
func sanitizeTraceText(text string, maxBytes int) string {
	if text == "" {
		return ""
	}
	clean := redactTraceSecrets(text)
	clean, _ = truncateMiddleUTF8(clean, maxBytes)
	return clean
}

// latestLocalActivity returns the sanitized title of the latest persisted local
// trace step for an active run, without making any network call to the runner.
func (s *Service) latestLocalActivity(runID string) string {
	if !validTraceRunID(runID) {
		return ""
	}
	s.state.traceMu.Lock()
	st := s.readStoredTrace(runID)
	s.state.traceMu.Unlock()
	if st == nil {
		return ""
	}
	for i := len(st.LocalSteps) - 1; i >= 0; i-- {
		title := strings.TrimSpace(st.LocalSteps[i].Title)
		if title != "" {
			return sanitizeTraceText(title, traceMaxActivityBytes)
		}
	}
	return ""
}

var traceRunIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// TraceStep matches the contract for one detailed run history event.
type TraceStep struct {
	Seq          int    `json:"seq"`
	At           string `json:"at"`
	Kind         string `json:"kind"`
	Status       string `json:"status"`
	Title        string `json:"title"`
	Provider     string `json:"provider,omitempty"`
	FromProvider string `json:"from_provider,omitempty"`
	ReasonClass  string `json:"reason_class,omitempty"`
	Model        string `json:"model,omitempty"`
	Tool         string `json:"tool,omitempty"`
	Command      string `json:"command,omitempty"`
	Output       string `json:"output,omitempty"`
	ExitCode     *int   `json:"exit_code,omitempty"`
	DurationMs   *int64 `json:"duration_ms,omitempty"`
	InputTokens  *int64 `json:"input_tokens,omitempty"`
	OutputTokens *int64 `json:"output_tokens,omitempty"`
	Truncated    bool   `json:"truncated,omitempty"`
}

// RunTraceResponse is returned by GET /api/v1/items/{owner}/{repo}/{number}/runs/{run_id}.
type RunTraceResponse struct {
	Run         board.Run   `json:"run"`
	Live        bool        `json:"live"`
	Available   bool        `json:"available"`
	Truncated   bool        `json:"truncated"`
	Steps       []TraceStep `json:"steps"`
	Diagnostics string      `json:"diagnostics"`
}

type runnerTracePayload struct {
	Live        bool        `json:"live"`
	Available   bool        `json:"available"`
	Truncated   bool        `json:"truncated"`
	Steps       []TraceStep `json:"steps"`
	Diagnostics string      `json:"diagnostics"`
}

type storedTrace struct {
	Finalized       bool        `json:"finalized"`
	Available       bool        `json:"available"`
	RunnerTruncated bool        `json:"runner_truncated,omitempty"`
	UpdatedAt       time.Time   `json:"updated_at"`
	LocalSteps      []TraceStep `json:"local_steps,omitempty"`
	RunnerSteps     []TraceStep `json:"runner_steps,omitempty"`
	Diagnostics     string      `json:"diagnostics,omitempty"`
}

func validTraceRunID(id string) bool {
	return traceRunIDPattern.MatchString(id)
}

func (s *Service) traceDir() string {
	return filepath.Join(s.cfg.StateDir, "traces")
}

func (s *Service) traceFilePath(runID string) (string, error) {
	if !validTraceRunID(runID) {
		return "", errors.New("invalid trace run id")
	}
	return filepath.Join(s.traceDir(), runID+".json"), nil
}

func (s *Service) readStoredTrace(runID string) *storedTrace {
	path, err := s.traceFilePath(runID)
	if err != nil {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) > traceMaxRunBytes+64*1024 {
		return nil
	}
	var st storedTrace
	if json.Unmarshal(raw, &st) != nil {
		return nil
	}
	return &st
}

func (s *Service) writeStoredTrace(runID string, st *storedTrace) error {
	path, err := s.traceFilePath(runID)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	st.UpdatedAt = utcNow()
	// Bound stored steps and diagnostics before writing so disk never exceeds 2 MiB per run.
	st.Diagnostics, _ = truncateMiddleUTF8(st.Diagnostics, traceMaxOutputBytes)
	for i := range st.LocalSteps {
		st.LocalSteps[i], _ = boundTraceStep(st.LocalSteps[i])
	}
	for i := range st.RunnerSteps {
		st.RunnerSteps[i], _ = boundTraceStep(st.RunnerSteps[i])
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if len(raw) > traceMaxRunBytes {
		st.RunnerSteps, st.RunnerTruncated = trimStepsForCap(st.RunnerSteps, len(st.LocalSteps), st.RunnerTruncated)
		raw, err = json.Marshal(st)
		if err != nil {
			return err
		}
		for len(raw) > traceMaxRunBytes && len(st.RunnerSteps) > 2 {
			mid := len(st.RunnerSteps) / 2
			st.RunnerSteps = append(st.RunnerSteps[:mid], st.RunnerSteps[mid+1:]...)
			st.RunnerTruncated = true
			raw, err = json.Marshal(st)
			if err != nil {
				return err
			}
		}
	}
	f, err := os.CreateTemp(dir, ".trace-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err = f.Write(raw); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	pruneTraces(dir, utcNow())
	return nil
}

func (s *Service) tracePhase(runID, status, title string) {
	s.appendLocalStep(runID, "phase", status, title, "")
}

// traceQueuedAt records the dispatcher queue wait as the first phase only when
// the item genuinely waited for a slot or daily quota (non-zero r.Waiting).
func (s *Service) traceQueuedAt(runID string, waitedAt, startedAt time.Time) {
	if !validTraceRunID(runID) || waitedAt.IsZero() {
		return
	}
	dur := startedAt.Sub(waitedAt).Milliseconds()
	if dur < 0 {
		dur = 0
	}
	s.state.traceMu.Lock()
	defer s.state.traceMu.Unlock()
	st := s.readStoredTrace(runID)
	if st == nil {
		st = &storedTrace{}
	}
	if len(st.LocalSteps) > 0 && st.LocalSteps[0].Title == "Na fila do despachante" {
		return
	}
	step := TraceStep{
		At:         waitedAt.UTC().Format(time.RFC3339Nano),
		Kind:       "phase",
		Status:     "ok",
		Title:      "Na fila do despachante",
		DurationMs: &dur,
	}
	st.LocalSteps = append([]TraceStep{step}, st.LocalSteps...)
	st.Available = true
	if err := s.writeStoredTrace(runID, st); err == nil {
		slog.Info("run phase", "run_id", runID, "kind", "phase", "status", "ok", "phase", step.Title, "duration_ms", dur)
	}
}

// formatRunProblems lists the run's contract problems, one per line, for its
// error step. Problems never hold raw model text.
func formatRunProblems(run *board.Run) string {
	lines := make([]string, len(run.Problems))
	for i, p := range run.Problems {
		lines[i] = p.Field + ": " + p.Problem
	}
	return strings.Join(lines, "\n")
}

func closeRunningPhases(steps []TraceStep, finalStatus string, now time.Time) bool {
	changed := false
	for i := range steps {
		if steps[i].Kind == "phase" && steps[i].Status == "running" {
			steps[i].Status = finalStatus
			if started, err := time.Parse(time.RFC3339Nano, steps[i].At); err == nil {
				dur := now.Sub(started).Milliseconds()
				if dur < 0 {
					dur = 0
				}
				steps[i].DurationMs = &dur
			}
			changed = true
		}
	}
	return changed
}

func (s *Service) traceFinishLocal(runID, state, reason, problems string) {
	now := utcNow()
	closeStatus := "ok"
	switch state {
	case "failed":
		closeStatus = "failed"
	case "stopped":
		closeStatus = "info"
	}
	output := reason
	if problems != "" {
		if output != "" {
			output += "\n" + problems
		} else {
			output = problems
		}
	}
	s.closeLocalPhases(runID, closeStatus, now)
	switch state {
	case "succeeded":
		if output != "" {
			s.appendLocalStepAt(runID, now, "phase", "info", "Concluído com pendência", output, false)
		} else {
			s.appendLocalStepAt(runID, now, "phase", "ok", "Concluído", "", false)
		}
	case "stopped":
		if output != "" {
			s.appendLocalStepAt(runID, now, "error", "failed", "Execução parada", output, false)
		} else {
			s.appendLocalStepAt(runID, now, "phase", "info", "Execução parada", "", false)
		}
	default:
		s.appendLocalStepAt(runID, now, "error", "failed", "Execução falhou", output, false)
	}
}

func (s *Service) closeLocalPhases(runID, status string, now time.Time) {
	if !validTraceRunID(runID) {
		return
	}
	s.state.traceMu.Lock()
	defer s.state.traceMu.Unlock()
	st := s.readStoredTrace(runID)
	if st == nil {
		return
	}
	if closeRunningPhases(st.LocalSteps, status, now) {
		_ = s.writeStoredTrace(runID, st)
	}
}

func (s *Service) traceFinish(ctx context.Context, runID, state, reason, problems string) []TraceStep {
	s.traceFinishLocal(runID, state, reason, problems)
	return s.snapshotFinalTrace(ctx, runID)
}

func (s *Service) appendLocalStep(runID, kind, status, title, output string) {
	closePrev := kind == "phase" && (status == "running" || status == "ok")
	s.appendLocalStepAt(runID, utcNow(), kind, status, title, output, closePrev)
}

func (s *Service) appendLocalStepAt(runID string, now time.Time, kind, status, title, output string, closePrev bool) {
	if !validTraceRunID(runID) {
		return
	}
	s.state.traceMu.Lock()
	defer s.state.traceMu.Unlock()
	st := s.readStoredTrace(runID)
	if st == nil {
		st = &storedTrace{}
	}
	if n := len(st.LocalSteps); n > 0 {
		last := st.LocalSteps[n-1]
		if last.Kind == kind && last.Status == status && last.Title == title && last.Output == output {
			return
		}
	}
	if closePrev {
		closeRunningPhases(st.LocalSteps, "ok", now)
	}
	step := TraceStep{
		At:     now.UTC().Format(time.RFC3339Nano),
		Kind:   kind,
		Status: status,
		Title:  title,
		Output: output,
	}
	step, _ = boundTraceStep(step)
	st.LocalSteps = append(st.LocalSteps, step)
	st.Available = true
	if err := s.writeStoredTrace(runID, st); err == nil {
		slog.Info("run phase", "run_id", runID, "kind", kind, "status", status, "phase", title)
	}
}

// snapshotFinalTrace fetches the runner trace once at the end of a run so the
// complete history survives Hermes restarts and container recreation.
// Never returns an error and never blocks longer than traceFetchTimeout.
func (s *Service) snapshotFinalTrace(ctx context.Context, runID string) []TraceStep {
	if !validTraceRunID(runID) {
		return nil
	}
	payload, err := s.runnerFor(runID).trace(ctx, runID)
	if err != nil {
		return nil
	}
	s.state.traceMu.Lock()
	defer s.state.traceMu.Unlock()
	st := s.readStoredTrace(runID)
	if st == nil {
		st = &storedTrace{}
	}
	st.RunnerSteps = payload.Steps
	st.RunnerTruncated = payload.Truncated
	st.Diagnostics = payload.Diagnostics
	st.Available = st.Available || payload.Available || len(payload.Steps) > 0 || payload.Diagnostics != ""
	st.Finalized = payload.Available || len(payload.Steps) > 0 || payload.Diagnostics != ""
	_ = s.writeStoredTrace(runID, st)
	return payload.Steps
}

func (s *Service) runTrace(w http.ResponseWriter, r *http.Request) {
	repo, n, ok := s.reference(w, r)
	if !ok {
		return
	}
	runID := r.PathValue("run_id")
	if !validTraceRunID(runID) {
		fail(w, 404, "Execução não encontrada.")
		return
	}
	s.viewMu.RLock()
	d, found := s.details[key(repo, n)]
	s.viewMu.RUnlock()
	if !found {
		fail(w, 404, "Issue não encontrada.")
		return
	}
	var target *board.Run
	for i := range d.Runs {
		if d.Runs[i].ID == runID {
			copied := d.Runs[i]
			target = &copied
			break
		}
	}
	if target == nil {
		fail(w, 404, "Execução não encontrada.")
		return
	}
	reply(w, 200, s.loadRunTrace(r.Context(), *target))
}

func (s *Service) loadRunTrace(ctx context.Context, run board.Run) RunTraceResponse {
	live := run.State == "queued" || run.State == "running"
	resp := RunTraceResponse{
		Run:   run,
		Live:  live,
		Steps: []TraceStep{},
	}
	s.state.traceMu.Lock()
	st := s.readStoredTrace(run.ID)
	s.state.traceMu.Unlock()

	if live {
		var localSteps []TraceStep
		var diag string
		if st != nil {
			localSteps = st.LocalSteps
			diag = st.Diagnostics
		}
		var runnerSteps []TraceStep
		runnerTruncated := false
		runnerAvail := false
		if payload, err := s.runnerFor(run.ID).trace(ctx, run.ID); err == nil {
			runnerSteps = payload.Steps
			runnerTruncated = payload.Truncated
			runnerAvail = payload.Available
			if payload.Diagnostics != "" {
				diag = payload.Diagnostics
			}
		}
		steps, truncated := mergeAndBoundTraceSteps(localSteps, runnerSteps, runnerTruncated)
		resp.Steps = steps
		resp.Truncated = truncated
		resp.Diagnostics = diag
		resp.Available = runnerAvail || len(steps) > 0 || diag != ""
		return resp
	}

	// Finished run: serve persisted snapshot directly when finalized.
	if st != nil && st.Finalized {
		localSteps := slices.Clone(st.LocalSteps)
		closeStatus := "ok"
		if run.State == "failed" {
			closeStatus = "failed"
		} else if run.State == "stopped" {
			closeStatus = "info"
		}
		endAt := st.UpdatedAt
		if run.FinishedAt != nil && !run.FinishedAt.IsZero() {
			endAt = *run.FinishedAt
		}
		closeRunningPhases(localSteps, closeStatus, endAt)
		steps, truncated := mergeAndBoundTraceSteps(localSteps, st.RunnerSteps, st.RunnerTruncated)
		resp.Steps = steps
		resp.Truncated = truncated
		resp.Diagnostics = st.Diagnostics
		resp.Available = st.Available || len(steps) > 0 || st.Diagnostics != ""
		return resp
	}

	// Expired runs must not resurrect from the runner.
	if st == nil && run.FinishedAt != nil && utcNow().Sub(*run.FinishedAt) > traceMaxAge {
		return resp
	}

	// Missing runner portion on a recent finished run: make one best-effort fetch and persist it.
	if payload, err := s.runnerFor(run.ID).trace(ctx, run.ID); err == nil && (payload.Available || len(payload.Steps) > 0 || payload.Diagnostics != "") {
		s.state.traceMu.Lock()
		cur := s.readStoredTrace(run.ID)
		if cur == nil {
			cur = &storedTrace{}
		}
		cur.RunnerSteps = payload.Steps
		cur.RunnerTruncated = payload.Truncated
		cur.Diagnostics = payload.Diagnostics
		cur.Available = true
		cur.Finalized = true
		_ = s.writeStoredTrace(run.ID, cur)
		st = cur
		s.state.traceMu.Unlock()
	}

	if st == nil {
		return resp
	}
	localSteps := slices.Clone(st.LocalSteps)
	closeStatus := "ok"
	if run.State == "failed" {
		closeStatus = "failed"
	} else if run.State == "stopped" {
		closeStatus = "info"
	}
	endAt := st.UpdatedAt
	if run.FinishedAt != nil && !run.FinishedAt.IsZero() {
		endAt = *run.FinishedAt
	}
	closeRunningPhases(localSteps, closeStatus, endAt)
	steps, truncated := mergeAndBoundTraceSteps(localSteps, st.RunnerSteps, st.RunnerTruncated)
	resp.Steps = steps
	resp.Truncated = truncated
	resp.Diagnostics = st.Diagnostics
	resp.Available = st.Available || len(steps) > 0 || st.Diagnostics != ""
	return resp
}

type indexedStep struct {
	step    TraceStep
	at      time.Time
	hasTime bool
	isLocal bool
	origIdx int
}

func mergeAndBoundTraceSteps(local, runner []TraceStep, prevTruncated bool) ([]TraceStep, bool) {
	truncated := prevTruncated
	combined := make([]indexedStep, 0, len(local)+len(runner))
	add := func(src []TraceStep, isLocal bool) {
		for i, raw := range src {
			step, cut := boundTraceStep(raw)
			if cut {
				truncated = true
			}
			at, err := time.Parse(time.RFC3339Nano, step.At)
			combined = append(combined, indexedStep{
				step:    step,
				at:      at,
				hasTime: err == nil,
				isLocal: isLocal,
				origIdx: i,
			})
		}
	}
	add(local, true)
	add(runner, false)
	slices.SortStableFunc(combined, func(a, b indexedStep) int {
		if a.hasTime && b.hasTime {
			if c := a.at.Compare(b.at); c != 0 {
				return c
			}
		}
		if a.isLocal != b.isLocal {
			if a.isLocal {
				return -1
			}
			return 1
		}
		return a.origIdx - b.origIdx
	})
	out := make([]TraceStep, len(combined))
	for i := range combined {
		out[i] = combined[i].step
	}
	if len(out) > traceMaxSteps {
		head := out[:traceKeepHeadSteps]
		tail := out[len(out)-traceKeepTailSteps:]
		trimmed := make([]TraceStep, 0, traceMaxSteps)
		trimmed = append(trimmed, head...)
		trimmed = append(trimmed, tail...)
		out = trimmed
		truncated = true
	}
	for i := range out {
		out[i].Seq = i + 1
	}
	// Ensure serialized response steps stay comfortably within the 2 MiB run limit.
	for len(out) > 2 && encodedStepsSize(out) > traceMaxRunBytes-64*1024 {
		mid := len(out) / 2
		out = append(out[:mid], out[mid+1:]...)
		truncated = true
		for i := range out {
			out[i].Seq = i + 1
		}
	}
	return out, truncated
}

func encodedStepsSize(steps []TraceStep) int {
	b, err := json.Marshal(steps)
	if err != nil {
		return 0
	}
	return len(b)
}

func trimStepsForCap(runnerSteps []TraceStep, localCount int, truncated bool) ([]TraceStep, bool) {
	maxRunner := traceMaxSteps - localCount
	if maxRunner < 2 {
		maxRunner = 2
	}
	if len(runnerSteps) <= maxRunner {
		return runnerSteps, truncated
	}
	head := maxRunner / 5
	if head < 1 {
		head = 1
	}
	tail := maxRunner - head
	trimmed := make([]TraceStep, 0, maxRunner)
	trimmed = append(trimmed, runnerSteps[:head]...)
	trimmed = append(trimmed, runnerSteps[len(runnerSteps)-tail:]...)
	return trimmed, true
}

func boundTraceStep(step TraceStep) (TraceStep, bool) {
	cut := step.Truncated
	if step.Command != "" {
		var c bool
		step.Command, c = truncateMiddleUTF8(step.Command, traceMaxCommandBytes)
		if c {
			step.Truncated = true
			cut = true
		}
	}
	if step.Output != "" {
		var c bool
		step.Output, c = truncateMiddleUTF8(step.Output, traceMaxOutputBytes)
		if c {
			step.Truncated = true
			cut = true
		}
	}
	return step, cut
}

func truncateMiddleUTF8(s string, maxBytes int) (string, bool) {
	if len(s) <= maxBytes {
		return s, false
	}
	if maxBytes <= len(traceMiddleCut)+2 {
		end := maxBytes
		for end > 0 && !utf8.RuneStart(s[end]) {
			end--
		}
		return s[:end], true
	}
	budget := maxBytes - len(traceMiddleCut)
	headLimit := budget / 2
	tailLimit := budget - headLimit
	headEnd := headLimit
	for headEnd > 0 && !utf8.RuneStart(s[headEnd]) {
		headEnd--
	}
	tailStart := len(s) - tailLimit
	for tailStart < len(s) && !utf8.RuneStart(s[tailStart]) {
		tailStart++
	}
	return s[:headEnd] + traceMiddleCut + s[tailStart:], true
}

// pruneTraces removes trace files older than traceMaxAge and then removes the
// oldest remaining files until total size is within traceMaxTotalBytes.
func pruneTraces(dir string, now time.Time) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	type fileInfo struct {
		name  string
		path  string
		size  int64
		mtime time.Time
	}
	var kept []fileInfo
	removed := 0
	var total int64
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		full := filepath.Join(dir, entry.Name())
		if now.Sub(info.ModTime()) > traceMaxAge {
			if os.Remove(full) == nil {
				removed++
			}
			continue
		}
		kept = append(kept, fileInfo{name: entry.Name(), path: full, size: info.Size(), mtime: info.ModTime()})
		total += info.Size()
	}
	if total <= traceMaxTotalBytes {
		return removed
	}
	slices.SortFunc(kept, func(a, b fileInfo) int {
		if c := a.mtime.Compare(b.mtime); c != 0 {
			return c
		}
		return strings.Compare(a.name, b.name)
	})
	for _, item := range kept {
		if total <= traceMaxTotalBytes {
			break
		}
		if os.Remove(item.path) == nil {
			total -= item.size
			removed++
		}
	}
	return removed
}
