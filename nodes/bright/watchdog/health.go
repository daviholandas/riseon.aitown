// The health feed tells the dispatcher what the watchdog found (docs/v2/bright-watchdog.md). It goes one way:
// nothing is read back, and a failure here never stops checks, repairs or the report.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/daviholandas/riseon.aitown/internal/redact"
)

const (
	healthPath     = "/var/lib/aitown-watchdog-health/health.json"
	healthHistory  = 7 * 24 * time.Hour
	maxProblems    = 50
	maxHealthBytes = 256 << 10
	maxEvidence    = 8 << 10
	maxLogBytes    = 64 << 10
	maxLogReads    = 3 // per check, so that many failing services cannot use up the check's time limit
)

// incident is one problem as the feed tells it. Unlike episode, it is kept after the problem is solved.
type incident struct {
	Key, Code, Target    string
	Open                 bool
	Since, SolvedAt      time.Time
	Attempts             int
	Repairable, GaveUp   bool
	LastRepair, Evidence string
	Openings             []time.Time
}

type healthProblem struct {
	ID          string     `json:"id"`
	Code        string     `json:"code"`
	Target      string     `json:"target"`
	State       string     `json:"state"`
	Since       time.Time  `json:"since"`
	SolvedAt    *time.Time `json:"solved_at,omitempty"`
	Attempts    int        `json:"attempts"`
	Repairable  bool       `json:"repairable"`
	GaveUp      bool       `json:"gave_up"`
	LastRepair  string     `json:"last_repair"`
	Occurrences int        `json:"occurrences"`
	Evidence    string     `json:"evidence"`
}

type healthFeed struct {
	Version  int             `json:"version"`
	At       time.Time       `json:"at"`
	Problems []healthProblem `json:"problems"`
}

// forget drops a check that no longer exists, without calling its problem solved.
func (s *state) forget(key string) {
	delete(s.Problems, key)
	for id, in := range s.Incidents {
		if in.Key == key && in.Open {
			delete(s.Incidents, id)
		}
	}
}

func (s *state) openIncident(key string) (string, *incident) {
	for id, in := range s.Incidents {
		if in.Open && in.Key == key {
			return id, in
		}
	}
	return "", nil
}

// trackHealth brings the incident history up to date with the episodes of this check.
func (s *state) trackHealth(now time.Time) {
	if s.Incidents == nil {
		s.Incidents = map[string]*incident{}
	}
	reads := 0
	for key, p := range s.Problems {
		_, in := s.openIncident(key)
		// A service that answers again is solved for the dispatcher, although the watchdog keeps the episode
		// until the repair budget is renewed.
		healthy := !p.HealthySince.IsZero() && now.Sub(p.HealthySince) >= settle
		// One bad reading that nothing confirmed is not a problem yet.
		if healthy || (in == nil && p.Attempts == 0 && !p.Warned && p.BadReads < 3) {
			if healthy && in != nil {
				in.Open, in.SolvedAt = false, now
			}
			continue
		}
		fresh := in == nil
		if fresh {
			id := p.Code
			if p.Target != "" {
				id += ":" + p.Target
			}
			if in = s.Incidents[id]; in == nil {
				in = &incident{}
				s.Incidents[id] = in
			}
			// The code stays as it opened, so that the id does not change during one occurrence.
			*in = incident{Key: key, Code: p.Code, Target: p.Target, Open: true, Since: now, Openings: append(in.Openings, now)}
		}
		gaveUp := p.Warned && p.Repairable && s.Budgets[key].Attempts >= 2
		newlyGaveUp := gaveUp && !in.GaveUp
		in.Attempts, in.Repairable, in.GaveUp = p.Attempts, p.Repairable, gaveUp
		switch {
		case p.Attempts == 0:
		case key != "disk":
			in.LastRepair = "restart"
		case s.Budgets[key].Attempts >= 2:
			in.LastRepair = "prune-all"
		default:
			in.LastRepair = "prune"
		}
		if container := containerOf(key); container != "" && (fresh || newlyGaveUp) && reads < maxLogReads {
			reads++
			if data, err := logTail(container); err == nil {
				in.Evidence = cleanLog(data, maxEvidence)
			}
		}
	}
	for id, in := range s.Incidents {
		if _, exists := s.Problems[in.Key]; in.Open && !exists {
			in.Open, in.SolvedAt = false, now
		}
		in.Openings = slices.DeleteFunc(in.Openings, func(at time.Time) bool { return now.Sub(at) > healthHistory })
		if !in.Open && now.Sub(in.SolvedAt) > healthHistory {
			delete(s.Incidents, id)
		}
	}
}

// containerOf names the only container whose log a problem may quote.
func containerOf(key string) string {
	name, ok := strings.CutPrefix(key, "container/")
	if !ok {
		return ""
	}
	for _, svc := range slices.Concat(platform, factory, telegram, agents) {
		if svc.Name == name {
			return svc.Container
		}
	}
	return ""
}

func (s *state) healthFeed(now time.Time) ([]byte, error) {
	feed := healthFeed{Version: 1, At: now.UTC(), Problems: []healthProblem{}}
	for id, in := range s.Incidents {
		p := healthProblem{ID: id, Code: in.Code, Target: in.Target, State: "open", Since: in.Since.UTC(),
			Attempts: in.Attempts, Repairable: in.Repairable, GaveUp: in.GaveUp, LastRepair: in.LastRepair,
			Occurrences: len(in.Openings), Evidence: in.Evidence}
		if !in.Open {
			at := in.SolvedAt.UTC()
			p.State, p.SolvedAt = "solved", &at
		}
		feed.Problems = append(feed.Problems, p)
	}
	// Open problems first, then the ones solved last: the limits cut from the end.
	slices.SortFunc(feed.Problems, func(a, b healthProblem) int {
		switch {
		case (a.SolvedAt == nil) != (b.SolvedAt == nil):
			if a.SolvedAt == nil {
				return -1
			}
			return 1
		case a.SolvedAt != nil && !a.SolvedAt.Equal(*b.SolvedAt):
			return b.SolvedAt.Compare(*a.SolvedAt)
		}
		return strings.Compare(a.ID, b.ID)
	})
	feed.Problems = feed.Problems[:min(len(feed.Problems), maxProblems)]
	for last := len(feed.Problems) - 1; ; last-- {
		var body bytes.Buffer
		encoder := json.NewEncoder(&body)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(feed); err != nil {
			return nil, err
		}
		if body.Len() <= maxHealthBytes {
			return body.Bytes(), nil
		}
		for last >= 0 && feed.Problems[last].Evidence == "" {
			last--
		}
		if last < 0 {
			return nil, fmt.Errorf("health feed of %d bytes exceeds its limit", body.Len())
		}
		feed.Problems[last].Evidence = ""
	}
}

func (s *state) writeHealth(now time.Time, path string) {
	body, err := s.healthFeed(now)
	if err == nil {
		err = writeFile(path, body, 0644)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "health feed not written:", err)
	}
}

// tailBuffer keeps the end of what is written to it.
type tailBuffer struct {
	data []byte
	cut  bool
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.data = append(t.data, p...)
	if over := len(t.data) - maxLogBytes; over > 0 {
		t.data, t.cut = append(t.data[:0], t.data[over:]...), true
	}
	return len(p), nil
}

// bytes drops the first line of a cut log: half a line may hold half a secret that no pattern knows.
func (t *tailBuffer) bytes() []byte {
	if !t.cut {
		return t.data
	}
	_, rest, _ := bytes.Cut(t.data, []byte("\n"))
	return rest
}

var logTail = func(container string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/docker", "container", "logs", "--tail", "100", "--", container)
	cmd.Env = commandEnv
	// docker repeats the container's stderr on its own stderr.
	var out tailBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.bytes(), err
}

var (
	ansiRE   = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)?)`)
	pemEndRE = regexp.MustCompile(`-----END [A-Z0-9 ]*(?:PRIVATE KEY|CERTIFICATE)-----`)
)

// cleanLog makes a log tail safe to keep: valid text without control characters or credentials, at most max bytes.
// What it says is still untrusted.
func cleanLog(data []byte, max int) string {
	text := ansiRE.ReplaceAllString(strings.ToValidUTF8(string(data), "\uFFFD"), "")
	// Controls go first, so that none of them can split a credential and hide it from the patterns.
	text = strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)) {
			return -1
		}
		return r
	}, text)
	text = redact.Secrets(text)
	// A key block whose beginning is outside the tail: everything up to its end is the key.
	if ends := pemEndRE.FindAllStringIndex(text, -1); ends != nil {
		text = redact.Marker + text[ends[len(ends)-1][1]:]
	}
	if len(text) <= max {
		return text
	}
	start := len(text) - max
	for start < len(text) && !utf8.RuneStart(text[start]) {
		start++
	}
	if _, rest, ok := strings.Cut(text[start:], "\n"); ok && rest != "" {
		return rest
	}
	return text[start:]
}
