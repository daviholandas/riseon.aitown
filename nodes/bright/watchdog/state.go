package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const (
	stateDir          = "/var/lib/aitown-watchdog"
	reportDir         = "/var/lib/aitown-watchdog-report"
	settle            = 30 * time.Second
	repairWindow      = 30 * time.Minute
	alertDelay        = 2 * time.Minute
	maxObservationGap = 3 * time.Minute
)

type event struct {
	Seq      uint64 `json:"seq"`
	Code     string `json:"code"`
	Target   string `json:"target,omitempty"`
	Kind     string `json:"kind"`
	Attempts int    `json:"attempts"`
}

type cursor struct {
	Stream string `json:"stream"`
	Seq    uint64 `json:"seq"`
}

type snapshot struct {
	Stream  string  `json:"stream"`
	Checked int64   `json:"checked"`
	Paused  bool    `json:"paused"`
	Events  []event `json:"events"`
}

type episode struct {
	Attempts     int
	LastAttempt  time.Time
	HealthySince time.Time
	ObservedAt   time.Time
	BadSince     time.Time
	BadReads     int
	Warned       bool
	Code         string
	Target       string
	Repairable   bool
}

type budget struct {
	Attempts     int
	HealthySince time.Time
	LastHealthy  time.Time
}

type state struct {
	Stream         string
	Seq            uint64
	Events         []event
	Problems       map[string]episode
	Budgets        map[string]budget
	ManualPause    time.Time
	InstallPause   time.Time
	Boot           string
	OOM            uint64
	OOMUntil       time.Time
	MemoryLow      bool
	RootDiskLow    bool
	DockerDiskLow  bool
	DeployerLastOK time.Time
	Incidents      map[string]*incident // the history behind the health feed (health.go)
	noRepair       bool
}

type finding struct {
	Code      string
	Target    string
	Bad       bool
	Uncertain bool
	Fix       func()
}

func readJSON(path string, dst any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return json.NewDecoder(f).Decode(dst)
}

func writeJSON(path string, value any, mode os.FileMode) error {
	var body bytes.Buffer
	if err := json.NewEncoder(&body).Encode(value); err != nil {
		return err
	}
	return writeFile(path, body.Bytes(), mode)
}

// writeFile replaces path atomically.
func writeFile(path string, body []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".watchdog-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err := f.Write(body); err != nil {
		return err
	}
	if err := f.Chmod(mode); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func loadState(dir string) (*state, error) {
	s := &state{Problems: make(map[string]episode), Budgets: make(map[string]budget)}
	err := readJSON(filepath.Join(dir, "state.json"), s)
	if errors.Is(err, os.ErrNotExist) {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return nil, err
		}
		s.Stream = hex.EncodeToString(id[:])
		return s, nil
	}
	return s, err
}

func withState(fn func(*state, func() error) error) error {
	if err := os.MkdirAll(stateDir, 0755); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(stateDir, "lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	s, err := loadState(stateDir)
	if err != nil {
		return err
	}
	return fn(s, func() error { return writeJSON(filepath.Join(stateDir, "state.json"), s, 0600) })
}

func (s *state) paused(now time.Time) bool {
	return now.Before(s.ManualPause) || now.Before(s.InstallPause)
}

func (s *state) add(p episode, kind string) {
	s.Seq++
	s.Events = append(s.Events, event{s.Seq, p.Code, p.Target, kind, p.Attempts})
}

func (s *state) acknowledge(c cursor) {
	if c.Stream == s.Stream && c.Seq <= s.Seq {
		for len(s.Events) > 0 && s.Events[0].Seq <= c.Seq {
			s.Events = s.Events[1:]
		}
	}
}

func consecutive(now, last time.Time) bool {
	elapsed := now.Sub(last)
	return !last.IsZero() && elapsed >= 0 && elapsed <= maxObservationGap
}

func (s *state) interruptObservations() {
	for key, b := range s.Budgets {
		b.HealthySince, b.LastHealthy = time.Time{}, time.Time{}
		s.Budgets[key] = b
	}
	for key, p := range s.Problems {
		p.ObservedAt = time.Time{}
		s.Problems[key] = p
	}
}

// step reserves each attempt before acting and observes the result again.
// A spent budget ages only during a continuous run of healthy observations.
func (s *state) step(key string, now time.Time, observe func() finding, save func() error) error {
	f := observe()
	if s.noRepair {
		f.Fix = nil
	}
	p, exists := s.Problems[key]
	b := s.Budgets[key]
	if b.Attempts > 0 {
		switch {
		case f.Bad || f.Uncertain:
			b.HealthySince, b.LastHealthy = time.Time{}, time.Time{}
		case !consecutive(now, b.LastHealthy):
			b.HealthySince, b.LastHealthy = now, now
		default:
			b.LastHealthy = now
		}
		if !b.HealthySince.IsZero() && now.Sub(b.HealthySince) >= repairWindow {
			delete(s.Budgets, key)
			b = budget{}
		} else {
			s.Budgets[key] = b
		}
	}
	if !consecutive(now, p.ObservedAt) || f.Uncertain {
		p.HealthySince, p.BadSince, p.BadReads = time.Time{}, time.Time{}, 0
	}
	p.ObservedAt = now
	if f.Uncertain {
		if exists {
			s.Problems[key] = p
		}
		return nil
	}
	if !f.Bad {
		if !exists {
			return nil
		}
		if !p.Warned && p.Attempts == 0 {
			delete(s.Problems, key)
			return nil
		}
		if p.HealthySince.IsZero() {
			p.HealthySince = now
		}
		p.BadSince, p.BadReads = time.Time{}, 0
		if now.Sub(p.HealthySince) >= settle && (!p.Warned || b.Attempts == 0) {
			s.add(p, "resolved")
			delete(s.Problems, key)
		} else {
			s.Problems[key] = p
		}
		return nil
	}
	p.HealthySince = time.Time{}
	if p.Warned {
		s.Problems[key] = p
		return nil
	}
	if p.Code != f.Code || p.BadSince.IsZero() {
		p.BadSince, p.BadReads = now, 0
	}
	p.BadReads++
	p.Code, p.Target = f.Code, f.Target
	p.Repairable = p.Repairable || f.Fix != nil
	s.Problems[key] = p
	if f.Fix == nil && (p.BadReads < 3 || now.Sub(p.BadSince) < alertDelay) {
		return nil
	}
	if f.Fix != nil && b.Attempts < 2 {
		if !p.LastAttempt.IsZero() && now.Sub(p.LastAttempt) < settle {
			return nil
		}
		p.Attempts++
		p.LastAttempt = now
		s.Problems[key] = p
		b.Attempts++
		s.Budgets[key] = b
		if err := save(); err != nil {
			return err
		}
		f.Fix()
		verified := observe()
		if !verified.Bad || verified.Uncertain {
			return nil
		}
		if b.Attempts < 2 {
			return nil
		}
	}
	p.Attempts = b.Attempts
	s.add(p, "owner")
	p.Warned = true
	s.Problems[key] = p
	return nil
}
