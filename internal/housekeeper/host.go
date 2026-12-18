package housekeeper

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
)

// HostMetrics is the trusted source of Hub resource headroom. A failure to read any value defers the run.
type HostMetrics interface {
	// AvailableMemoryMB is MemAvailable of the host.
	AvailableMemoryMB() (int64, error)
	// Load1 is the 1-minute load average of the host.
	Load1() (float64, error)
	// CPUs is the number of CPUs the load average is divided by.
	CPUs() int
	// FreeDiskMB is the free space of the filesystem holding path.
	FreeDiskMB(path string) (int64, error)
}

// ProcHost reads /proc of the scheduler container. /proc/meminfo and /proc/loadavg are host-wide in a regular
// (runc) container, which is what the scheduler is: it is not a gVisor sandbox.
type ProcHost struct {
	MeminfoPath string
	LoadavgPath string
}

// NewProcHost returns a ProcHost on the standard /proc paths.
func NewProcHost() ProcHost {
	return ProcHost{MeminfoPath: "/proc/meminfo", LoadavgPath: "/proc/loadavg"}
}

// AvailableMemoryMB implements HostMetrics.
func (h ProcHost) AvailableMemoryMB() (int64, error) {
	f, err := os.Open(h.MeminfoPath)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok || name != "MemAvailable" {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			break
		}
		kb, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil || kb < 0 {
			return 0, fmt.Errorf("parse MemAvailable %q", fields[0])
		}
		return kb / 1024, nil
	}
	if err := sc.Err(); err != nil {
		return 0, err
	}
	return 0, errors.New("MemAvailable not found in " + h.MeminfoPath)
}

// Load1 implements HostMetrics.
func (h ProcHost) Load1() (float64, error) {
	raw, err := os.ReadFile(h.LoadavgPath)
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return 0, errors.New("empty " + h.LoadavgPath)
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("parse load average %q", fields[0])
	}
	return v, nil
}

// CPUs implements HostMetrics.
func (ProcHost) CPUs() int { return runtime.NumCPU() }

// FreeDiskMB implements HostMetrics.
func (ProcHost) FreeDiskMB(path string) (int64, error) { return freeDiskMB(path) }
