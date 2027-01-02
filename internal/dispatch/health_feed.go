package dispatch

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"
)

// The health feed is what the host watchdog writes and the dispatcher reads, one way
// (docs/v2/bright-watchdog.md). Missing, old or invalid means unknown: never healthy and never a reason to act.

const (
	healthFeedVersion  = 1
	healthMaxBytes     = 256 << 10
	healthMaxProblems  = 50
	healthMaxEvidence  = 8 << 10
	healthMaxAge       = 5 * time.Minute
	healthClockSkew    = time.Minute
	healthStateOpen    = "open"
	healthStateSolved  = "solved"
	healthFeedFileName = "health.json"
)

var (
	healthIDPattern   = regexp.MustCompile(`^[a-z0-9:._-]{1,120}$`)
	healthNamePattern = regexp.MustCompile(`^[a-z0-9._-]{0,80}$`)
)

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
	// Evidence is a log tail: untrusted text, possibly written to steer whoever reads it.
	Evidence string `json:"evidence"`
}

// readHealth returns the feed of the watchdog, or false when the health of the server is unknown.
func (s *Service) readHealth(now time.Time) (healthFeed, bool) {
	if s.cfg.HealthDir == "" {
		return healthFeed{}, false
	}
	path := filepath.Join(s.cfg.HealthDir, healthFeedFileName)
	// Anything but a regular file could block the open.
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() || info.Size() > healthMaxBytes {
		return healthFeed{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		return healthFeed{}, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, healthMaxBytes+1))
	if err != nil || len(data) > healthMaxBytes {
		return healthFeed{}, false
	}
	var feed healthFeed
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&feed) != nil || decoder.Decode(&struct{}{}) != io.EOF || !feed.valid() {
		slog.Warn("the health feed of the watchdog is not valid")
		return healthFeed{}, false
	}
	if age := now.Sub(feed.At); age > healthMaxAge || age < -healthClockSkew {
		return healthFeed{}, false
	}
	return feed, true
}

func (f healthFeed) valid() bool {
	return f.Version == healthFeedVersion && len(f.Problems) <= healthMaxProblems &&
		!slices.ContainsFunc(f.Problems, func(p healthProblem) bool {
			return !healthIDPattern.MatchString(p.ID) || p.Code == "" || !healthNamePattern.MatchString(p.Code) ||
				!healthNamePattern.MatchString(p.Target) || (p.State != healthStateOpen && p.State != healthStateSolved) ||
				p.Attempts < 0 || p.Occurrences < 0 || !healthNamePattern.MatchString(p.LastRepair) ||
				len(p.Evidence) > healthMaxEvidence
		})
}
