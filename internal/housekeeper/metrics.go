package housekeeper

import (
	"fmt"
	"os"
	"strings"
)

// RenderMetrics renders the scheduler counters in the Prometheus text exposition format (node-exporter textfile
// collector). Everything comes from the scheduler's own accounting and the containers' own exit state, never from the
// agent's self-report.
func RenderMetrics(s *State) string {
	var b strings.Builder
	counter := func(name, help string) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s counter\n", name, help, name)
	}
	gauge := func(name, help string) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s gauge\n", name, help, name)
	}

	counter("housekeeper_scheduler_runs_started_total", "Runner containers started by the scheduler.")
	fmt.Fprintf(&b, "housekeeper_scheduler_runs_started_total %d\n", s.Started)

	counter("housekeeper_scheduler_deferred_total", "Admission refusals (no container created), by reason.")
	for _, k := range sortedKeys(s.Deferred) {
		fmt.Fprintf(&b, "housekeeper_scheduler_deferred_total{reason=%q} %d\n", k, s.Deferred[k])
	}

	counter("housekeeper_scheduler_runs_finished_total", "Finished runner containers, by how the container ended.")
	for _, k := range sortedKeys(s.Finished) {
		fmt.Fprintf(&b, "housekeeper_scheduler_runs_finished_total{outcome=%q} %d\n", k, s.Finished[k])
	}

	counter("housekeeper_scheduler_runs_reaped_total", "Run containers removed after they finished.")
	fmt.Fprintf(&b, "housekeeper_scheduler_runs_reaped_total %d\n", s.Reaped)

	counter("housekeeper_scheduler_run_seconds_total", "Wall-clock seconds of finished runs (container timestamps).")
	fmt.Fprintf(&b, "housekeeper_scheduler_run_seconds_total %g\n", s.RunSecondsTotal)

	gauge("housekeeper_scheduler_last_run_seconds", "Wall-clock seconds of the last finished run.")
	fmt.Fprintf(&b, "housekeeper_scheduler_last_run_seconds %g\n", s.LastRunSeconds)

	gauge("housekeeper_scheduler_day_starts", "Runs started on the current UTC day.")
	fmt.Fprintf(&b, "housekeeper_scheduler_day_starts %d\n", s.DayStarts)

	gauge("housekeeper_scheduler_last_start_timestamp_seconds", "Unix time of the last started run.")
	fmt.Fprintf(&b, "housekeeper_scheduler_last_start_timestamp_seconds %d\n", s.LastStartUnix)

	gauge("housekeeper_scheduler_last_tick_timestamp_seconds", "Unix time of the last admission tick.")
	fmt.Fprintf(&b, "housekeeper_scheduler_last_tick_timestamp_seconds %d\n", s.LastTickUnix)
	return b.String()
}

// WriteMetrics writes the textfile. It replaces the file atomically when it can create a sibling temp file; when the
// directory is not writable but the file is (a pre-created file in a root-owned textfile directory), it rewrites it in
// place. Empty path disables the output.
func WriteMetrics(path string, s *State) error {
	if path == "" {
		return nil
	}
	data := []byte(RenderMetrics(s))
	if err := writeFileAtomic(path, data, 0o644); err == nil {
		return nil
	}
	return os.WriteFile(path, data, 0o644)
}
