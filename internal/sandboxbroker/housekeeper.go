package sandboxbroker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The housekeeper profile (ADR-0013 §3) is a second, separately served policy of this broker. It creates one-shot
// runner containers for the Factory Housekeeper under a FIXED specification: the caller (the trusted
// housekeeper-scheduler, never the agent) supplies only a run id, a defect id and a short allowlist of
// HOUSEKEEPER_* environment values. Image, network, limits, mounts, user, capabilities and runtime are policy,
// never request fields: the request decoder rejects unknown fields, so an attempt to pass `image`, `memory_mb`,
// `mounts`, `network`, `ttl_seconds` ... answers 400 instead of being ignored.
//
// The profile is served on its own Unix socket (BROKER_HOUSEKEEPER_SOCKET), shared only with the scheduler, so
// Hermes (member of the product socket group) can never reach it, and its containers carry a different
// managed-by label so the product API can neither list, exec into nor delete them.

const (
	// HousekeeperManagedByValue marks housekeeper containers; it differs from ManagedByValue on purpose, so the
	// product API (resolveManaged, List, concurrency accounting) never sees them.
	HousekeeperManagedByValue = "sandbox-broker-housekeeper"
	// HousekeeperRunIDLabel, HousekeeperDefectLabel and HousekeeperDeadlineLabel carry the run identity and the TTL
	// deadline (unix seconds), so reaping survives a broker restart.
	HousekeeperRunIDLabel    = "aitown.io/housekeeper-run-id"
	HousekeeperDefectLabel   = "aitown.io/housekeeper-defect-id"
	HousekeeperDeadlineLabel = "aitown.io/housekeeper-deadline"
	// HousekeeperNamePrefix prefixes the container name of every housekeeper run.
	HousekeeperNamePrefix = "aitown-hk-"
	// HousekeeperWorkdir is the only writable working directory (tmpfs) of a run.
	HousekeeperWorkdir = "/work"
	// MaxHousekeeperWaitSeconds bounds the long-poll of GET /v1/housekeeper/runs/{id}?wait=N.
	MaxHousekeeperWaitSeconds = 60
)

var (
	houseRunIDRegexp    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{3,62}$`)
	houseDefectIDRegexp = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
)

// housekeeperEnvAllowlist is the exact set of environment names the caller may set. Everything else is refused,
// including every LLM key, Telegram token, forge administrator credential and proxy variable. The broker itself adds
// HOUSEKEEPER_RUN_ID, HOUSEKEEPER_DEFECT_ID, HOUSEKEEPER_MAX_TIME_S and HOUSEKEEPER_MAX_COST_USD, which the caller
// can therefore never override.
//
// The LLM side is exactly two model names (primary and fallback, `provider/model` with provider minimax-code or zai)
// and the two gateway base URLs. The provider keys live only in the housekeeper gateway's own env file.
var housekeeperEnvAllowlist = map[string]bool{
	"HOUSEKEEPER_API_URL":          true,
	"HOUSEKEEPER_AGENT_TOKEN":      true,
	"HOUSEKEEPER_FORGE_TOKEN":      true,
	"HOUSEKEEPER_FORGE_REPO":       true,
	"HOUSEKEEPER_MINIMAX_BASE_URL": true,
	"HOUSEKEEPER_ZAI_BASE_URL":     true,
	"HOUSEKEEPER_MODEL":            true,
	"HOUSEKEEPER_FALLBACK_MODEL":   true,
}

// housekeeperEnvRequired are the names a run cannot work without. HOUSEKEEPER_FALLBACK_MODEL is optional (a Hub
// with one provider key has no fallback chain); both base URLs are always sent so the runner profile is static.
var housekeeperEnvRequired = []string{"HOUSEKEEPER_API_URL", "HOUSEKEEPER_AGENT_TOKEN", "HOUSEKEEPER_MINIMAX_BASE_URL", "HOUSEKEEPER_ZAI_BASE_URL"}

// housekeeperURLEnv are the allowlisted names whose value must be an http(s) URL on a host the policy pins.
var housekeeperURLEnv = []string{"HOUSEKEEPER_API_URL", "HOUSEKEEPER_MINIMAX_BASE_URL", "HOUSEKEEPER_ZAI_BASE_URL"}

const maxHousekeeperEnvValue = 2048

// ErrRunExists is returned by CreateOneShot when a container for the run id already exists.
var ErrRunExists = errors.New("housekeeper run already exists")

// HousekeeperPolicy is the immutable bound of the housekeeper profile. An empty Image disables the profile.
type HousekeeperPolicy struct {
	Image          string
	Runtime        string
	Network        string
	EgressProxyURL string
	NoProxy        string
	// PinHosts are the container names a run may reach on Network. gVisor has no Docker embedded DNS, so each is
	// pinned into /etc/hosts at creation; creation fails when one cannot be resolved. Run URLs may only name them.
	PinHosts      []string
	MaxConcurrent int
	MemoryBytes   int64
	NanoCPUs      int64
	PidsLimit     int64
	// TTLSeconds is the hard wall-clock life of a run container; MaxTimeSeconds and MaxCostUSD are the budgets the
	// runner passes to omp (--max-time, --max-cost). The TTL must exceed MaxTimeSeconds.
	TTLSeconds     int
	MaxTimeSeconds int
	MaxCostUSD     float64
	// ExitedRetentionSeconds is how long a finished container stays inspectable (exit code, timings) before reaping.
	ExitedRetentionSeconds int
	// AllowWithProductActive lifts the worker-priority refusal. Never set in production.
	AllowWithProductActive bool
}

// DefaultHousekeeperPolicy returns the initial defaults of ADR-0013 (calibrated from the §8 benchmark). The image
// is empty: the profile is off until the operator configures one.
func DefaultHousekeeperPolicy() HousekeeperPolicy {
	return HousekeeperPolicy{
		Runtime:                "runsc",
		Network:                "aitown-housekeeper-net",
		EgressProxyURL:         "http://aitown-housekeeper-egress-proxy:3128",
		NoProxy:                "aitown-housekeeper-api,aitown-housekeeper-gateway,localhost,127.0.0.1",
		PinHosts:               []string{"aitown-housekeeper-egress-proxy", "aitown-housekeeper-api", "aitown-housekeeper-gateway"},
		MaxConcurrent:          1,
		MemoryBytes:            2048 * 1024 * 1024,
		NanoCPUs:               1_000_000_000,
		PidsLimit:              256,
		TTLSeconds:             1200,
		MaxTimeSeconds:         900,
		MaxCostUSD:             2.0,
		ExitedRetentionSeconds: 120,
	}
}

// Enabled reports whether the profile has an image to run.
func (p HousekeeperPolicy) Enabled() bool { return strings.TrimSpace(p.Image) != "" }

// HousekeeperRunRequest is the whole caller-controlled surface of a run. Unknown JSON fields are rejected.
type HousekeeperRunRequest struct {
	RunID    string            `json:"run_id"`
	DefectID string            `json:"defect_id"`
	Env      map[string]string `json:"env"`
}

// HousekeeperSpec is the resolved, policy-fixed container specification of one run.
type HousekeeperSpec struct {
	RunID       string
	DefectID    string
	Name        string
	Image       string
	Runtime     string
	Network     string
	MemoryBytes int64
	NanoCPUs    int64
	PidsLimit   int64
	TTLSeconds  int
	Deadline    time.Time
	Workdir     string
	Env         []string
	Tmpfs       map[string]string
	PinHosts    []string
}

// HousekeeperRun is the externally visible state of one run container.
type HousekeeperRun struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	RunID      string    `json:"run_id"`
	DefectID   string    `json:"defect_id"`
	Image      string    `json:"image,omitempty"`
	Runtime    string    `json:"-"`
	State      string    `json:"state"`
	ExitCode   int       `json:"exit_code"`
	OOMKilled  bool      `json:"oom_killed,omitempty"`
	StartedAt  time.Time `json:"started_at,omitzero"`
	FinishedAt time.Time `json:"finished_at,omitzero"`
	Deadline   time.Time `json:"deadline,omitzero"`
	// Managed is true when the container carries the housekeeper labels and runs under the policy runtime.
	Managed bool `json:"-"`
}

// Active reports whether the container still occupies a housekeeper slot.
func (r HousekeeperRun) Active() bool { return isActiveState(r.State) }

// HousekeeperStatus is what GET /v1/housekeeper/status reports: the live counters the scheduler admits against and
// the fixed limits a run will get (the scheduler sizes its headroom check from these, never from its own config).
type HousekeeperStatus struct {
	OK                 bool    `json:"ok"`
	Runtime            string  `json:"runtime"`
	ProductActive      int     `json:"product_active"`
	Active             int     `json:"active"`
	MaxConcurrent      int     `json:"max_concurrent"`
	MemoryBytes        int64   `json:"memory_bytes"`
	NanoCPUs           int64   `json:"nano_cpus"`
	PidsLimit          int64   `json:"pids_limit"`
	TTLSeconds         int     `json:"ttl_seconds"`
	MaxTimeSeconds     int     `json:"max_time_seconds"`
	MaxCostUSD         float64 `json:"max_cost_usd"`
	WorkerPriorityHeld bool    `json:"worker_priority"`
}

func isActiveState(state string) bool {
	switch state {
	case "created", "running", "restarting", "paused":
		return true
	}
	return false
}

// ValidateRun validates a run request against the policy and returns the fixed container specification.
func (p HousekeeperPolicy) ValidateRun(req HousekeeperRunRequest, now time.Time) (HousekeeperSpec, error) {
	if !p.Enabled() {
		return HousekeeperSpec{}, errors.New("housekeeper profile is not configured")
	}
	if rt := strings.TrimSpace(p.Runtime); rt != "runsc" {
		return HousekeeperSpec{}, fmt.Errorf("unsupported or insecure runtime %q: only runsc (gVisor) is allowed", rt)
	}
	if strings.TrimSpace(p.Network) == "" {
		return HousekeeperSpec{}, errors.New("housekeeper policy has no network")
	}
	if p.MemoryBytes <= 0 || p.NanoCPUs <= 0 || p.PidsLimit <= 0 || p.TTLSeconds <= 0 {
		return HousekeeperSpec{}, errors.New("housekeeper policy limits are not configured")
	}
	runID := strings.TrimSpace(req.RunID)
	if !houseRunIDRegexp.MatchString(runID) {
		return HousekeeperSpec{}, fmt.Errorf("invalid run_id %q: must match ^[a-z0-9][a-z0-9-]{3,62}$", req.RunID)
	}
	defectID := strings.TrimSpace(req.DefectID)
	if !houseDefectIDRegexp.MatchString(defectID) {
		return HousekeeperSpec{}, fmt.Errorf("invalid defect_id %q", req.DefectID)
	}
	env, err := p.buildEnv(req.Env, runID, defectID)
	if err != nil {
		return HousekeeperSpec{}, err
	}
	return HousekeeperSpec{
		RunID:       runID,
		DefectID:    defectID,
		Name:        HousekeeperNamePrefix + runID,
		Image:       strings.TrimSpace(p.Image),
		Runtime:     "runsc",
		Network:     strings.TrimSpace(p.Network),
		MemoryBytes: p.MemoryBytes,
		NanoCPUs:    p.NanoCPUs,
		PidsLimit:   p.PidsLimit,
		TTLSeconds:  p.TTLSeconds,
		Deadline:    now.Add(time.Duration(p.TTLSeconds) * time.Second),
		Workdir:     HousekeeperWorkdir,
		Env:         env,
		Tmpfs: map[string]string{
			HousekeeperWorkdir: "rw,nosuid,nodev,size=1024m,uid=1000,gid=1000,mode=0700",
			"/tmp":             "rw,noexec,nosuid,nodev,size=256m",
			"/home/agent":      "rw,nosuid,nodev,size=128m,uid=1000,gid=1000",
		},
		PinHosts: append([]string(nil), p.PinHosts...),
	}, nil
}

func (p HousekeeperPolicy) buildEnv(reqEnv map[string]string, runID, defectID string) ([]string, error) {
	names := make([]string, 0, len(reqEnv))
	for k := range reqEnv {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make([]string, 0, len(names)+12)
	for _, k := range names {
		// Allowlist AND the shared credential-shaped refusal: an allowlist entry can never be an LLM/Telegram key.
		if !housekeeperEnvAllowlist[k] || secretEnvRegexp.MatchString(k) {
			return nil, fmt.Errorf("forbidden env var %q: housekeeper runs accept only %s", k, housekeeperEnvNames())
		}
		v := reqEnv[k]
		if err := checkHousekeeperEnvValue(k, v); err != nil {
			return nil, err
		}
		out = append(out, k+"="+v)
	}
	for _, k := range housekeeperEnvRequired {
		if strings.TrimSpace(reqEnv[k]) == "" {
			return nil, fmt.Errorf("missing required env var %q", k)
		}
	}
	for _, k := range housekeeperURLEnv {
		if v := reqEnv[k]; v != "" {
			if err := p.checkPinnedURL(k, v); err != nil {
				return nil, err
			}
		}
	}
	out = append(out,
		"HOUSEKEEPER_RUN_ID="+runID,
		"HOUSEKEEPER_DEFECT_ID="+defectID,
		"HOUSEKEEPER_MAX_TIME_S="+strconv.Itoa(p.MaxTimeSeconds),
		"HOUSEKEEPER_MAX_COST_USD="+strconv.FormatFloat(p.MaxCostUSD, 'f', -1, 64),
		"HOME=/home/agent",
	)
	if proxyURL := strings.TrimSpace(p.EgressProxyURL); proxyURL != "" {
		out = append(out, "HTTP_PROXY="+proxyURL, "HTTPS_PROXY="+proxyURL, "http_proxy="+proxyURL, "https_proxy="+proxyURL)
	}
	if noProxy := strings.TrimSpace(p.NoProxy); noProxy != "" {
		out = append(out, "NO_PROXY="+noProxy, "no_proxy="+noProxy)
	}
	return out, nil
}

func housekeeperEnvNames() string {
	names := make([]string, 0, len(housekeeperEnvAllowlist))
	for k := range housekeeperEnvAllowlist {
		names = append(names, k)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

func checkHousekeeperEnvValue(name, v string) error {
	if len(v) > maxHousekeeperEnvValue {
		return fmt.Errorf("env var %q is too long", name)
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("env var %q contains a control character", name)
		}
	}
	return nil
}

func (p HousekeeperPolicy) checkPinnedURL(name, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return fmt.Errorf("env var %q must be an http(s) URL without credentials", name)
	}
	host := strings.ToLower(u.Hostname())
	for _, pinned := range p.PinHosts {
		if host == strings.ToLower(pinned) {
			return nil
		}
	}
	return fmt.Errorf("env var %q names host %q, which is not a housekeeper network service", name, host)
}

// HousekeeperRuntime is the container backend of the housekeeper profile (DockerClient in production).
type HousekeeperRuntime interface {
	// CreateOneShot creates and starts spec. It returns ErrRunExists when the run's container already exists.
	CreateOneShot(ctx context.Context, spec HousekeeperSpec) (HousekeeperRun, error)
	// ListRuns returns every housekeeper container, finished ones included.
	ListRuns(ctx context.Context) ([]HousekeeperRun, error)
	// InspectRun returns the container of a run id, or ErrNotFound.
	InspectRun(ctx context.Context, runID string) (HousekeeperRun, error)
	Remove(ctx context.Context, id string) error
	// List returns the product sandboxes (worker priority input).
	List(ctx context.Context) ([]SandboxInfo, error)
}

// HousekeeperServer serves the housekeeper profile.
type HousekeeperServer struct {
	policy  HousekeeperPolicy
	runtime HousekeeperRuntime
	now     func() time.Time
	// createMu serializes admission accounting and creation (no TOCTOU over MaxConcurrent or worker priority).
	createMu sync.Mutex
}

// NewHousekeeperServer constructs the housekeeper profile server.
func NewHousekeeperServer(policy HousekeeperPolicy, runtime HousekeeperRuntime) *HousekeeperServer {
	return &HousekeeperServer{policy: policy, runtime: runtime, now: time.Now}
}

// Handler returns the HTTP handler of the housekeeper socket. It exposes no product sandbox endpoint.
func (s *HousekeeperServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealth)
	mux.HandleFunc("/v1/housekeeper/status", s.handleStatus)
	mux.HandleFunc("/v1/housekeeper/runs", s.handleRuns)
	mux.HandleFunc("/v1/housekeeper/runs/", s.handleRunItem)
	return mux
}

// ReapExpired removes housekeeper containers past their TTL deadline (force, whatever they are doing) and finished
// containers once their retention elapsed. It returns the number removed. State comes from the container labels,
// so a broker restart leaks nothing.
func (s *HousekeeperServer) ReapExpired(ctx context.Context, now time.Time) int {
	runs, err := s.runtime.ListRuns(ctx)
	if err != nil {
		return 0
	}
	retention := time.Duration(s.policy.ExitedRetentionSeconds) * time.Second
	reaped := 0
	for _, r := range runs {
		if !r.Managed {
			continue
		}
		expired := !r.Deadline.IsZero() && !now.Before(r.Deadline)
		// A finished run whose time cannot be read waits for its deadline instead of being dropped early.
		retained := !r.Active() && !r.FinishedAt.IsZero() && !now.Before(r.FinishedAt.Add(retention))
		if expired || retained {
			if err := s.runtime.Remove(ctx, r.ID); err == nil {
				reaped++
			}
		}
	}
	return reaped
}

func (s *HousekeeperServer) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "profile": "housekeeper"})
}

func (s *HousekeeperServer) status(ctx context.Context) (HousekeeperStatus, []HousekeeperRun, error) {
	product, err := s.runtime.List(ctx)
	if err != nil {
		return HousekeeperStatus{}, nil, err
	}
	runs, err := s.runtime.ListRuns(ctx)
	if err != nil {
		return HousekeeperStatus{}, nil, err
	}
	st := HousekeeperStatus{
		OK:                 true,
		Runtime:            s.policy.Runtime,
		MaxConcurrent:      s.policy.MaxConcurrent,
		MemoryBytes:        s.policy.MemoryBytes,
		NanoCPUs:           s.policy.NanoCPUs,
		PidsLimit:          s.policy.PidsLimit,
		TTLSeconds:         s.policy.TTLSeconds,
		MaxTimeSeconds:     s.policy.MaxTimeSeconds,
		MaxCostUSD:         s.policy.MaxCostUSD,
		WorkerPriorityHeld: !s.policy.AllowWithProductActive,
	}
	for _, sb := range product {
		if isActiveState(sb.State) {
			st.ProductActive++
		}
	}
	for _, r := range runs {
		if r.Managed && r.Active() {
			st.Active++
		}
	}
	return st, runs, nil
}

func (s *HousekeeperServer) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	st, _, err := s.status(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *HousekeeperServer) handleRuns(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		runs, err := s.runtime.ListRuns(r.Context())
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		out := make([]HousekeeperRun, 0, len(runs))
		for _, run := range runs {
			if run.Managed {
				out = append(out, run)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"runs": out})
	case http.MethodPost:
		var req HousekeeperRunRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON: %v", err))
			return
		}
		if dec.More() {
			writeError(w, http.StatusBadRequest, "invalid JSON: trailing data")
			return
		}
		spec, err := s.policy.ValidateRun(req, s.now())
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		run, code, err := s.createLocked(r.Context(), spec)
		if err != nil {
			writeError(w, code, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, run)
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// createLocked applies worker priority and the concurrency ceiling, then creates the run under createMu. Any
// failure to read the accounting inputs refuses the run (fail closed).
func (s *HousekeeperServer) createLocked(ctx context.Context, spec HousekeeperSpec) (HousekeeperRun, int, error) {
	s.createMu.Lock()
	defer s.createMu.Unlock()

	st, runs, err := s.status(ctx)
	if err != nil {
		return HousekeeperRun{}, http.StatusBadGateway, err
	}
	if st.ProductActive > 0 && !s.policy.AllowWithProductActive {
		return HousekeeperRun{}, http.StatusLocked, fmt.Errorf("product sandboxes are active (%d): housekeeper runs yield to workers", st.ProductActive)
	}
	for _, r := range runs {
		if r.RunID == spec.RunID {
			return HousekeeperRun{}, http.StatusConflict, fmt.Errorf("run %q already exists", spec.RunID)
		}
	}
	if s.policy.MaxConcurrent <= 0 || st.Active >= s.policy.MaxConcurrent {
		return HousekeeperRun{}, http.StatusTooManyRequests, fmt.Errorf("housekeeper concurrency limit reached (%d active runs)", st.Active)
	}
	run, err := s.runtime.CreateOneShot(ctx, spec)
	if errors.Is(err, ErrRunExists) {
		return HousekeeperRun{}, http.StatusConflict, err
	}
	if err != nil {
		return HousekeeperRun{}, http.StatusBadGateway, err
	}
	return run, http.StatusCreated, nil
}

func (s *HousekeeperServer) resolveRun(w http.ResponseWriter, ctx context.Context, runID string) (HousekeeperRun, bool) {
	if !houseRunIDRegexp.MatchString(runID) {
		writeError(w, http.StatusNotFound, "run not found")
		return HousekeeperRun{}, false
	}
	run, err := s.runtime.InspectRun(ctx, runID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeError(w, http.StatusNotFound, "run not found")
		} else {
			writeError(w, http.StatusBadGateway, "inspect failed")
		}
		return HousekeeperRun{}, false
	}
	if !run.Managed || run.ID == "" || run.Runtime != s.policy.Runtime {
		writeError(w, http.StatusNotFound, "run not found")
		return HousekeeperRun{}, false
	}
	return run, true
}

func (s *HousekeeperServer) handleRunItem(w http.ResponseWriter, r *http.Request) {
	runID := strings.TrimPrefix(r.URL.Path, "/v1/housekeeper/runs/")
	if runID == "" || strings.Contains(runID, "/") {
		writeError(w, http.StatusNotFound, "unknown endpoint")
		return
	}
	switch r.Method {
	case http.MethodGet:
		run, ok := s.resolveRun(w, r.Context(), runID)
		if !ok {
			return
		}
		if raw := r.URL.Query().Get("wait"); raw != "" {
			wait, err := strconv.Atoi(raw)
			if err != nil || wait < 0 || wait > MaxHousekeeperWaitSeconds {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("wait must be 0..%d seconds", MaxHousekeeperWaitSeconds))
				return
			}
			deadline := time.NewTimer(time.Duration(wait) * time.Second)
			defer deadline.Stop()
			tick := time.NewTicker(time.Second)
			defer tick.Stop()
			for run.Active() {
				select {
				case <-r.Context().Done():
					return
				case <-deadline.C:
					writeJSON(w, http.StatusOK, run)
					return
				case <-tick.C:
					if run, ok = s.resolveRun(w, r.Context(), runID); !ok {
						return
					}
				}
			}
		}
		writeJSON(w, http.StatusOK, run)
	case http.MethodDelete:
		run, ok := s.resolveRun(w, r.Context(), runID)
		if !ok {
			return
		}
		if err := s.runtime.Remove(r.Context(), run.ID); err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"removed": true, "run_id": run.RunID})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// HousekeeperHosts returns the hostnames of a comma-separated list, trimmed and without empties.
func HousekeeperHosts(csv string) []string {
	var out []string
	for _, h := range strings.Split(csv, ",") {
		if h = strings.TrimSpace(h); h != "" && net.ParseIP(h) == nil {
			out = append(out, h)
		}
	}
	return out
}
