package housekeeper

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func envLookup(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestLoadConfigDefaultsYAMLAndEnvPrecedence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "scheduler.yaml")
	if err := os.WriteFile(path, []byte("interval_seconds: 60\nmax_starts_per_day: 5\nheadroom:\n  min_free_disk_mb: 100\n  max_load_per_cpu: 0.5\n  disk_path: /x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path, envLookup(map[string]string{
		"HOUSEKEEPER_MAX_LEASES_PER_DAY": "7",
		"HOUSEKEEPER_AGENT_TOKEN":        "agent",
		"HOUSEKEEPER_FORGE_TOKEN":        "forge",
		"HOUSEKEEPER_MODEL":              "m",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.IntervalSeconds != 60 || cfg.MaxStartsPerDay != 7 || cfg.MaxStartsPerFingerprint != 3 || cfg.MaxConcurrent != 1 {
		t.Fatalf("cfg = %+v", cfg)
	}
	if cfg.Headroom.MinFreeDiskMB != 100 || cfg.Headroom.MinAvailableMemoryMB != 1024 {
		t.Fatalf("headroom = %+v (unset YAML keys keep their defaults)", cfg.Headroom)
	}
	if cfg.AgentToken != "agent" || cfg.ForgeToken != "forge" || cfg.Run.Model != "m" {
		t.Fatalf("secrets/env not applied: %+v", cfg)
	}
	if err := cfg.RequireSecrets(); err != nil {
		t.Fatal(err)
	}
}

func TestLoadConfigRejectsUnsafeInput(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) string {
		p := filepath.Join(dir, "c.yaml")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for name, tc := range map[string]struct {
		path string
		env  map[string]string
	}{
		"unknown key (a typo must not silently keep a default)": {write("max_starts_per_dya: 1\n"), nil},
		"agent token in YAML is not a key":                      {write("agent_token: x\n"), nil},
		"zero interval":                                         {write("interval_seconds: 0\n"), nil},
		"non-numeric env":                                       {"", map[string]string{"HOUSEKEEPER_MAX_LEASES_PER_DAY": "many"}},
		"negative cap":                                          {"", map[string]string{"HOUSEKEEPER_MAX_LEASES_PER_FINGERPRINT": "-1"}},
		"bad api url":                                           {"", map[string]string{"HOUSEKEEPER_SCHEDULER_API_URL": "ftp://x"}},
		"missing file":                                          {filepath.Join(dir, "nope.yaml"), nil},
	} {
		if _, err := LoadConfig(tc.path, envLookup(tc.env)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	cfg, err := LoadConfig("", envLookup(nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RequireSecrets() == nil {
		t.Error("a scheduler without the agent token must refuse to start")
	}
}

func TestProcHostParsing(t *testing.T) {
	dir := t.TempDir()
	mem := filepath.Join(dir, "meminfo")
	load := filepath.Join(dir, "loadavg")
	if err := os.WriteFile(mem, []byte("MemTotal:       8000000 kB\nMemFree:  100 kB\nMemAvailable:    5242880 kB\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(load, []byte("1.25 0.80 0.50 2/300 12345\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := ProcHost{MeminfoPath: mem, LoadavgPath: load}
	if v, err := h.AvailableMemoryMB(); err != nil || v != 5120 {
		t.Fatalf("mem = %d, %v", v, err)
	}
	if v, err := h.Load1(); err != nil || v != 1.25 {
		t.Fatalf("load = %v, %v", v, err)
	}
	if v, err := h.FreeDiskMB(dir); err != nil || v <= 0 {
		t.Fatalf("disk = %d, %v", v, err)
	}
	for name, body := range map[string]string{"no MemAvailable": "MemTotal: 1 kB\n", "garbage": "MemAvailable: lots kB\n"} {
		bad := filepath.Join(dir, "bad")
		_ = os.WriteFile(bad, []byte(body), 0o600)
		if _, err := (ProcHost{MeminfoPath: bad}).AvailableMemoryMB(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := (ProcHost{LoadavgPath: filepath.Join(dir, "missing")}).Load1(); err == nil {
		t.Error("missing loadavg accepted")
	}
}

func TestAPIClientUsesTheAgentTokenAndNeverFollowsRedirects(t *testing.T) {
	var seen []string
	var auth string
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/defects", func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		auth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"paused":true,"snapshot_taken_at":5,"defects":[{"id":"t_1","fingerprint":"f","attempts":1,"attempt_cap":3,"lease":null,"unknown_field":1}]}`))
	})
	mux.HandleFunc("/v1/defects/t_1/deferral", func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		_, _ = w.Write([]byte(`{}`))
	})
	mux.HandleFunc("/r/v1/defects", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/v1/defects", http.StatusFound)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	c, err := NewAPIClient(ts.URL, "tok", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	list, err := c.Defects(context.Background())
	if err != nil || !list.Paused || list.SnapshotTakenAt != 5 || len(list.Defects) != 1 || list.Defects[0].Lease != nil {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if auth != "Bearer tok" {
		t.Fatalf("Authorization = %q", auth)
	}
	if err := c.Defer(context.Background(), "t_1", "headroom_memory", 99, "key-1"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(seen, ";") != "GET /v1/defects;POST /v1/defects/t_1/deferral" {
		t.Fatalf("routes called = %v", seen)
	}

	seen = nil
	redirecting, err := NewAPIClient(ts.URL+"/r", "tok", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := redirecting.Defects(context.Background()); err == nil {
		t.Fatal("a redirect must be an error, not followed with the token")
	}
	if len(seen) != 0 {
		t.Fatalf("the redirect target was requested: %v", seen)
	}

	if _, err := NewAPIClient("file:///x", "t", time.Second); err == nil {
		t.Fatal("non-http URL accepted")
	}
}

func TestRenderMetrics(t *testing.T) {
	s := NewState()
	s.Started = 2
	s.Deferred["product_sandbox_active"] = 3
	s.Finished["exit_ok"] = 1
	s.Reaped = 1
	s.RunSecondsTotal = 12.5
	out := RenderMetrics(s)
	for _, want := range []string{
		"housekeeper_scheduler_runs_started_total 2",
		`housekeeper_scheduler_deferred_total{reason="product_sandbox_active"} 3`,
		`housekeeper_scheduler_runs_finished_total{outcome="exit_ok"} 1`,
		"housekeeper_scheduler_runs_reaped_total 1",
		"housekeeper_scheduler_run_seconds_total 12.5",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("metrics missing %q:\n%s", want, out)
		}
	}

	// Falls back to an in-place rewrite when only the file (not its directory) is writable.
	dir := t.TempDir()
	path := filepath.Join(dir, "m.prom")
	if err := os.WriteFile(path, nil, 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(dir, 0o700) }()
	if os.Getuid() != 0 { // root ignores directory modes
		if err := WriteMetrics(path, s); err != nil {
			t.Fatalf("in-place fallback: %v", err)
		}
		if raw, _ := os.ReadFile(path); !strings.Contains(string(raw), "runs_started_total 2") {
			t.Fatalf("file = %q", raw)
		}
	}
	if err := WriteMetrics("", s); err != nil {
		t.Fatalf("empty path must disable the output: %v", err)
	}
}

func TestStatePersistsCountersAndRejectsCorruption(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s := NewState()
	s.DayStarts, s.FingerprintStarts["fp"], s.Deferred["paused"] = 4, 2, 9
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	got, err := LoadState(path)
	if err != nil || got.DayStarts != 4 || got.FingerprintStarts["fp"] != 2 || got.Deferred["paused"] != 9 {
		t.Fatalf("state = %+v, %v", got, err)
	}
	if st, err := LoadState(filepath.Join(t.TempDir(), "absent.json")); err != nil || st.DayStarts != 0 {
		t.Fatalf("absent state = %+v, %v", st, err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadState(path); err == nil {
		t.Fatal("a corrupt state file must not silently reset the caps")
	}
}
