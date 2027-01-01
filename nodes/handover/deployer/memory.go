// Memory budget across all deployed applications so products cannot promise more RAM than the node has.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	mib = 1024 * 1024
	// Platform containers in nodes/handover/platform/compose.yaml cap at 608 MiB
	// (caddy 256m + node-exporter 96m + vmagent 256m), leaving ~1440 MiB for the
	// kernel, systemd, Docker/containerd, Tailscale, journald, backup bursts and
	// page cache on an 8 GB host.
	defaultReserveMB   = 2048
	defaultNodeMemPath = "/proc/meminfo"
)

// overBudget means the release is valid but does not fit right now. Unlike refusal, it is never added to Rejected
// and does not spend an attempt: the next run tries again once another app shrinks or is removed.
type overBudget string

func (o overBudget) Error() string { return "over memory budget: " + string(o) }

func memLimitBytes(v any) (uint64, error) {
	switch x := v.(type) {
	case json.Number:
		if n, err := strconv.ParseUint(x.String(), 10, 64); err == nil && n > 0 {
			return n, nil
		}
		if f, err := x.Float64(); err == nil && f > 0 && !math.IsInf(f, 0) && !math.IsNaN(f) && f < 1e18 {
			return uint64(math.Ceil(f)), nil
		}
	case string:
		s := strings.TrimSpace(x)
		if n, err := strconv.ParseUint(s, 10, 64); err == nil && n > 0 {
			return n, nil
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil && f > 0 && !math.IsInf(f, 0) && !math.IsNaN(f) && f < 1e18 {
			return uint64(math.Ceil(f)), nil
		}
	}
	return 0, fmt.Errorf("invalid mem_limit %v", v)
}

// renderedMemoryMB sums mem_limit across all services in a rendered compose.json, rounding up to whole MiB.
func renderedMemoryMB(rendered []byte) (uint64, error) {
	var project struct{ Services map[string]service }
	d := json.NewDecoder(bytes.NewReader(rendered))
	d.UseNumber()
	if err := d.Decode(&project); err != nil {
		return 0, err
	}
	var total uint64
	for n, s := range project.Services {
		b, err := memLimitBytes(s.MemLimit)
		if err != nil {
			return 0, fmt.Errorf("%s: %w", n, err)
		}
		if b > math.MaxUint64-total {
			return 0, fmt.Errorf("%s: mem_limit overflows uint64", n)
		}
		total += b
	}
	if total == 0 {
		return 0, nil
	}
	return (total-1)/mib + 1, nil
}

func parseMemTotalMB(raw []byte) (uint64, error) {
	for _, line := range strings.Split(string(raw), "\n") {
		if rest, ok := strings.CutPrefix(line, "MemTotal:"); ok {
			fields := strings.Fields(rest)
			if len(fields) >= 1 {
				kb, err := strconv.ParseUint(fields[0], 10, 64)
				if err == nil && kb > 0 {
					return kb / 1024, nil
				}
			}
		}
	}
	return 0, errors.New("MemTotal not found in /proc/meminfo")
}

func (c Config) nodeMemoryMB() (uint64, error) {
	if c.NodeMemoryMB > 0 {
		return c.NodeMemoryMB, nil
	}
	raw, err := os.ReadFile(defaultNodeMemPath)
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", defaultNodeMemPath, err)
	}
	return parseMemTotalMB(raw)
}

// usedMemoryMB sums the memory of every accepted app across all environments except excludeStack.
// Old state files without MemMB are computed from their accepted release's compose.json, never counted as zero.
func (c Config) usedMemoryMB(excludeStack string) (uint64, error) {
	var used uint64
	for stack, st := range c.states() {
		if stack == excludeStack || st.Status == removed || st.Applied == "" {
			continue
		}
		mb := st.MemMB
		if mb == 0 {
			if st.Release == "" {
				return 0, fmt.Errorf("%s has an accepted release without a release directory", stack)
			}
			raw, err := os.ReadFile(filepath.Join(c.StateDir, "apps", stack, st.Release, "compose.json"))
			if err != nil {
				return 0, fmt.Errorf("read accepted release for %s: %w", stack, err)
			}
			mb, err = renderedMemoryMB(raw)
			if err != nil {
				return 0, fmt.Errorf("compute memory for %s: %w", stack, err)
			}
		}
		if mb > math.MaxUint64-used {
			return 0, fmt.Errorf("memory sum overflows uint64 at %s", stack)
		}
		used += mb
	}
	return used, nil
}

func (c Config) checkBudget(key, excludeStack string, needMB uint64) error {
	totalMB, err := c.nodeMemoryMB()
	if err != nil {
		return err
	}
	var availMB uint64
	if totalMB > c.ReserveMB {
		availMB = totalMB - c.ReserveMB
	}
	usedMB, err := c.usedMemoryMB(excludeStack)
	if err != nil {
		return err
	}
	if needMB > availMB || usedMB > availMB-needMB {
		return overBudget(fmt.Sprintf("%s needs %d MiB, %d MiB used by other apps, %d MiB available (%d MiB total - %d MiB reserve)",
			key, needMB, usedMB, availMB, totalMB, c.ReserveMB))
	}
	return nil
}
