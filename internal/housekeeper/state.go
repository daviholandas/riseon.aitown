package housekeeper

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// State is the scheduler's small durable record: start counters for the caps and monotonic counters for the metrics
// file. It is the scheduler's own accounting; the defect API keeps its own lease caps and the two are independent.
type State struct {
	// Day is the UTC date (YYYY-MM-DD) DayStarts belongs to.
	Day       string `json:"day"`
	DayStarts int    `json:"day_starts"`
	// FingerprintStarts counts container starts per defect fingerprint, across generations.
	FingerprintStarts map[string]int `json:"fingerprint_starts"`

	Started  int64            `json:"started_total"`
	Deferred map[string]int64 `json:"deferred_total"`
	Finished map[string]int64 `json:"finished_total"`
	Reaped   int64            `json:"reaped_total"`
	// RunSecondsTotal and LastRunSeconds come from the container's own timestamps (Docker), never from the agent.
	RunSecondsTotal float64 `json:"run_seconds_total"`
	LastRunSeconds  float64 `json:"last_run_seconds"`
	LastStartUnix   int64   `json:"last_start_unix"`
	LastTickUnix    int64   `json:"last_tick_unix"`
	LastOutcome     string  `json:"last_outcome"`
	LastReason      string  `json:"last_reason"`
	// Accounted holds finished run ids already counted (run id -> unix), so a failed removal never double counts.
	Accounted map[string]int64 `json:"accounted"`
}

// NewState returns an empty state.
func NewState() *State {
	return &State{
		FingerprintStarts: map[string]int{},
		Deferred:          map[string]int64{},
		Finished:          map[string]int64{},
		Accounted:         map[string]int64{},
	}
}

// LoadState reads path; a missing file yields an empty state, a corrupt one is an error (the caps must not silently
// reset).
func LoadState(path string) (*State, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return NewState(), nil
	}
	if err != nil {
		return nil, err
	}
	st := NewState()
	if err := json.Unmarshal(raw, st); err != nil {
		return nil, fmt.Errorf("parse scheduler state %s: %w", path, err)
	}
	if st.FingerprintStarts == nil {
		st.FingerprintStarts = map[string]int{}
	}
	if st.Deferred == nil {
		st.Deferred = map[string]int64{}
	}
	if st.Finished == nil {
		st.Finished = map[string]int64{}
	}
	if st.Accounted == nil {
		st.Accounted = map[string]int64{}
	}
	return st, nil
}

// Save writes the state atomically (temp file + rename in the same directory).
func (s *State) Save(path string) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return writeFileAtomic(path, raw, 0o600)
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	cleanup := func() { _ = os.Remove(name) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(name, path); err != nil {
		cleanup()
		return err
	}
	return nil
}

func (s *State) rollDay(now time.Time) {
	if day := now.UTC().Format("2006-01-02"); s.Day != day {
		s.Day = day
		s.DayStarts = 0
	}
}

// pruneAccounted forgets run ids older than two days.
func (s *State) pruneAccounted(now time.Time) {
	cutoff := now.Add(-48 * time.Hour).Unix()
	for id, at := range s.Accounted {
		if at < cutoff {
			delete(s.Accounted, id)
		}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
