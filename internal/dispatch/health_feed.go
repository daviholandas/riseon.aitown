package dispatch

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"
)

// The watchdog of the server writes this file; the dispatcher only reads it (docs/v2/bright-watchdog.md).
const (
	healthFileName    = "health.json"
	healthMaxBytes    = 256 << 10
	healthMaxProblems = 50
	healthMaxEvidence = 8 << 10
	healthStaleAfter  = 5 * time.Minute
	healthStateOpen   = "open"
	healthStateSolved = "solved"
)

var healthNamePattern = regexp.MustCompile(`^[a-z0-9:._-]{1,120}$`)

type healthFeed struct {
	Version  int             `json:"version"`
	At       time.Time       `json:"at"`
	Problems []healthProblem `json:"problems"`
}

type healthProblem struct {
	ID          string    `json:"id"`
	Code        string    `json:"code"`
	Target      string    `json:"target"`
	State       string    `json:"state"`
	Since       time.Time `json:"since"`
	SolvedAt    time.Time `json:"solved_at,omitzero"`
	Attempts    int       `json:"attempts"`
	Repairable  bool      `json:"repairable"`
	GaveUp      bool      `json:"gave_up"`
	LastRepair  string    `json:"last_repair"`
	Occurrences int       `json:"occurrences"`
	Evidence    string    `json:"evidence"` // may hold hostile text
}

// readHealth returns false when the health is unknown: no file, an old one or one that is not exactly the format.
// Unknown never means healthy and never starts anything.
func (s *Service) readHealth(now time.Time) (healthFeed, bool) {
	var feed healthFeed
	if s.cfg.HealthDir == "" {
		return feed, false
	}
	f, err := os.OpenFile(filepath.Join(s.cfg.HealthDir, healthFileName), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return feed, false
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return feed, false
	}
	data, err := io.ReadAll(io.LimitReader(f, healthMaxBytes+1))
	if err != nil || len(data) > healthMaxBytes {
		return feed, false
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(&feed) != nil || dec.Decode(new(json.RawMessage)) != io.EOF || !feed.valid(now) {
		slog.Warn("the health feed of the watchdog is old or not valid")
		return healthFeed{}, false
	}
	return feed, true
}

func (f healthFeed) valid(now time.Time) bool {
	// A little into the future is the difference between two clocks.
	if f.Version != 1 || f.At.Before(now.Add(-healthStaleAfter)) || f.At.After(now.Add(time.Minute)) || len(f.Problems) > healthMaxProblems {
		return false
	}
	seen := map[string]bool{}
	for _, p := range f.Problems {
		switch {
		case !healthNamePattern.MatchString(p.ID) || !healthNamePattern.MatchString(p.Code) || seen[p.ID]:
		case p.Target != "" && !healthNamePattern.MatchString(p.Target):
		case p.LastRepair != "" && !healthNamePattern.MatchString(p.LastRepair):
		case p.State != healthStateOpen && p.State != healthStateSolved:
		case p.Attempts < 0 || p.Occurrences < 0 || len(p.Evidence) > healthMaxEvidence:
		default:
			seen[p.ID] = true
			continue
		}
		return false
	}
	return true
}
