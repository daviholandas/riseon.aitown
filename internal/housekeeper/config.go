// Package housekeeper implements the trusted scheduler of the Factory Housekeeper (ADR-0013 §3). It decides whether
// one ephemeral runner container may start and asks the sandbox broker's housekeeper profile to create it. It holds
// no docker.sock, no LLM, no Telegram credential, and never reads a limit from anything the agent controls: the
// container's limits are the broker policy, and admission reads only trusted sources (the defect API with the
// read-only agent token, the broker status endpoint, the host's own /proc).
package housekeeper

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the scheduler configuration. Every numeric value is configuration, not a constant (ADR-0013 Objectives).
type Config struct {
	// IntervalSeconds is the admission tick.
	IntervalSeconds int `yaml:"interval_seconds"`
	// MaxConcurrent is the scheduler-side ceiling of simultaneously active runs (the broker enforces its own).
	MaxConcurrent int `yaml:"max_concurrent"`
	// MaxStartsPerDay and MaxStartsPerFingerprint bound container starts; the API enforces its own lease caps too.
	MaxStartsPerDay         int `yaml:"max_starts_per_day"`
	MaxStartsPerFingerprint int `yaml:"max_starts_per_fingerprint"`
	// DeferBackoffSeconds is how far next_check_after is pushed when a candidate is deferred.
	DeferBackoffSeconds int `yaml:"defer_backoff_seconds"`
	// MaxSnapshotAgeSeconds refuses admission on a stale defect snapshot (0 disables the check).
	MaxSnapshotAgeSeconds int `yaml:"max_snapshot_age_seconds"`

	Headroom Headroom `yaml:"headroom"`

	APIURL            string `yaml:"api_url"`
	APITimeoutSeconds int    `yaml:"api_timeout_seconds"`
	BrokerSocket      string `yaml:"broker_socket"`
	StatePath         string `yaml:"state_path"`
	MetricsPath       string `yaml:"metrics_path"`

	// Run holds the non-secret values forwarded to each runner through the broker's env allowlist.
	Run RunEnv `yaml:"run"`

	// Secrets come from the environment only (hub/housekeeper/agent.env), never from the YAML file.
	AgentToken string `yaml:"-"`
	ForgeToken string `yaml:"-"`
}

// Headroom is the admission floor measured against the host.
type Headroom struct {
	// MinAvailableMemoryMB is the memory that must stay available AFTER the run's own memory limit is accounted.
	MinAvailableMemoryMB int `yaml:"min_available_memory_mb"`
	// MaxLoadPerCPU is the highest 1-minute load average per CPU at which a run is admitted.
	MaxLoadPerCPU float64 `yaml:"max_load_per_cpu"`
	// MinFreeDiskMB is the free space required on DiskPath.
	MinFreeDiskMB int    `yaml:"min_free_disk_mb"`
	DiskPath      string `yaml:"disk_path"`
}

// RunEnv is the non-secret runner environment.
type RunEnv struct {
	APIURL string `yaml:"api_url"`
	// MinimaxBaseURL and ZaiBaseURL are the runner's base URLs of the two housekeeper gateway LLM routes.
	MinimaxBaseURL string `yaml:"minimax_base_url"`
	ZaiBaseURL     string `yaml:"zai_base_url"`
	// Model is the primary `provider/model` (provider minimax-code or zai) and FallbackModel a model of the OTHER
	// provider (empty: no fallback chain). Never a key: the provider keys live only in the gateway's env file.
	Model         string `yaml:"model"`
	FallbackModel string `yaml:"fallback_model"`
	ForgeRepo     string `yaml:"forge_repo"`
}

// DefaultConfig returns the initial defaults of ADR-0013 / the housekeeper addendum.
func DefaultConfig() Config {
	return Config{
		IntervalSeconds:         120,
		MaxConcurrent:           1,
		MaxStartsPerDay:         12,
		MaxStartsPerFingerprint: 3,
		DeferBackoffSeconds:     300,
		MaxSnapshotAgeSeconds:   900,
		Headroom: Headroom{
			MinAvailableMemoryMB: 1024,
			MaxLoadPerCPU:        0.7,
			MinFreeDiskMB:        5120,
			DiskPath:             "/var/lib/housekeeper-scheduler",
		},
		APIURL:            "http://aitown-housekeeper-api:8080",
		APITimeoutSeconds: 10,
		BrokerSocket:      "/run/housekeeper-broker/broker.sock",
		StatePath:         "/var/lib/housekeeper-scheduler/state.json",
		MetricsPath:       "/textfile/housekeeper_scheduler.prom",
		Run: RunEnv{
			APIURL:         "http://aitown-housekeeper-api:8080",
			MinimaxBaseURL: "http://aitown-housekeeper-gateway:8080/minimax",
			ZaiBaseURL:     "http://aitown-housekeeper-gateway:8080/zai",
		},
	}
}

// LoadConfig builds the configuration: defaults, then the YAML file at path (when non-empty), then the environment
// (lookup is injectable for tests). Unknown YAML keys are rejected.
func LoadConfig(path string, lookup func(string) string) (Config, error) {
	cfg := DefaultConfig()
	if strings.TrimSpace(path) != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return Config{}, fmt.Errorf("read scheduler config %s: %w", path, err)
		}
		dec := yaml.NewDecoder(strings.NewReader(string(raw)))
		dec.KnownFields(true)
		if err := dec.Decode(&cfg); err != nil {
			return Config{}, fmt.Errorf("parse scheduler config %s: %w", path, err)
		}
	}
	env := func(k string) string { return strings.TrimSpace(lookup(k)) }
	setInt := func(dst *int, k string) error {
		if v := env(k); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				return fmt.Errorf("%s must be an integer", k)
			}
			*dst = n
		}
		return nil
	}
	for _, p := range []struct {
		dst *int
		key string
	}{
		{&cfg.IntervalSeconds, "HOUSEKEEPER_SCHEDULER_INTERVAL_S"},
		{&cfg.MaxConcurrent, "HOUSEKEEPER_MAX_CONCURRENT"},
		{&cfg.MaxStartsPerDay, "HOUSEKEEPER_MAX_LEASES_PER_DAY"},
		{&cfg.MaxStartsPerFingerprint, "HOUSEKEEPER_MAX_LEASES_PER_FINGERPRINT"},
	} {
		if err := setInt(p.dst, p.key); err != nil {
			return Config{}, err
		}
	}
	for dst, k := range map[*string]string{
		&cfg.APIURL:             "HOUSEKEEPER_SCHEDULER_API_URL",
		&cfg.BrokerSocket:       "HOUSEKEEPER_SCHEDULER_BROKER_SOCKET",
		&cfg.StatePath:          "HOUSEKEEPER_SCHEDULER_STATE_PATH",
		&cfg.MetricsPath:        "HOUSEKEEPER_SCHEDULER_METRICS_PATH",
		&cfg.Run.APIURL:         "HOUSEKEEPER_API_URL",
		&cfg.Run.MinimaxBaseURL: "HOUSEKEEPER_MINIMAX_BASE_URL",
		&cfg.Run.ZaiBaseURL:     "HOUSEKEEPER_ZAI_BASE_URL",
		&cfg.Run.Model:          "HOUSEKEEPER_MODEL",
		&cfg.Run.FallbackModel:  "HOUSEKEEPER_FALLBACK_MODEL",
		&cfg.Run.ForgeRepo:      "HOUSEKEEPER_FORGE_REPO",
	} {
		if v := env(k); v != "" {
			*dst = v
		}
	}
	cfg.AgentToken = env("HOUSEKEEPER_AGENT_TOKEN")
	cfg.ForgeToken = env("HOUSEKEEPER_FORGE_TOKEN")
	return cfg, cfg.Validate()
}

// Validate rejects a configuration the scheduler cannot run safely under.
func (c Config) Validate() error {
	var errs []error
	if c.IntervalSeconds <= 0 {
		errs = append(errs, errors.New("interval_seconds must be positive"))
	}
	if c.MaxConcurrent <= 0 {
		errs = append(errs, errors.New("max_concurrent must be positive"))
	}
	if c.MaxStartsPerDay <= 0 || c.MaxStartsPerFingerprint <= 0 {
		errs = append(errs, errors.New("max_starts_per_day and max_starts_per_fingerprint must be positive"))
	}
	if c.DeferBackoffSeconds <= 0 || c.APITimeoutSeconds <= 0 || c.MaxSnapshotAgeSeconds < 0 {
		errs = append(errs, errors.New("defer_backoff_seconds and api_timeout_seconds must be positive, max_snapshot_age_seconds non-negative"))
	}
	if c.Headroom.MinAvailableMemoryMB < 0 || c.Headroom.MinFreeDiskMB < 0 || c.Headroom.MaxLoadPerCPU <= 0 || c.Headroom.DiskPath == "" {
		errs = append(errs, errors.New("headroom needs non-negative minimums, a positive max_load_per_cpu and a disk_path"))
	}
	for name, raw := range map[string]string{
		"api_url": c.APIURL, "run.api_url": c.Run.APIURL,
		"run.minimax_base_url": c.Run.MinimaxBaseURL, "run.zai_base_url": c.Run.ZaiBaseURL,
	} {
		if u, err := url.Parse(raw); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			errs = append(errs, fmt.Errorf("%s must be an http(s) URL", name))
		}
	}
	if c.BrokerSocket == "" || c.StatePath == "" {
		errs = append(errs, errors.New("broker_socket and state_path are required"))
	}
	return errors.Join(errs...)
}

// Interval returns the tick as a duration.
func (c Config) Interval() time.Duration { return time.Duration(c.IntervalSeconds) * time.Second }

// RequireSecrets reports a missing agent token. Without it the scheduler cannot read the defect list and every run
// would be defer-only, so the daemon refuses to start instead of looping on a guaranteed deferral.
func (c Config) RequireSecrets() error {
	if c.AgentToken == "" {
		return errors.New("HOUSEKEEPER_AGENT_TOKEN is not set (hub/housekeeper/agent.env, SOPS profile hub-housekeeper-agent)")
	}
	return nil
}
