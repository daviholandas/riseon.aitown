package agenthost

import (
	"log"
	"os"
	"path/filepath"
	"sync"
)

// home prepares what a CLI keeps beside its login while no process runs, and cleans it after the last one.
type home struct {
	cfg     Config
	mu      sync.Mutex
	running int
}

// enter counts a process in. Alone, it starts from a clean home; a failure keeps the process from starting.
func (h *home) enter() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.running == 0 {
		if err := reset(h.cfg); err != nil {
			return err
		}
	}
	h.running++
	return nil
}

func (h *home) leave() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.running--
	if h.running == 0 {
		if err := reset(h.cfg); err != nil {
			log.Printf("agent-host: reset: %v", err)
		}
	}
}

// reset removes the reset paths and writes the fixed files. RemoveAll removes a link and never its target.
func reset(c Config) error {
	for _, pattern := range c.Reset {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			return err
		}
		for _, path := range matches {
			if err := os.RemoveAll(path); err != nil {
				return err
			}
		}
	}
	for dest, source := range c.Files {
		data, err := os.ReadFile(source)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			return err
		}
		if err := os.RemoveAll(dest); err != nil {
			return err
		}
		if err := os.WriteFile(dest, data, 0600); err != nil {
			return err
		}
	}
	return nil
}
