package agenthost

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Supervise runs in a separate subreaper so orphaned descendants remain attributable to one run.
// File descriptors 3 and 4 are the host's lifetime pipe and the startup acknowledgement.
func Supervise(program string, args []string) int {
	control := os.NewFile(3, "control")
	status := os.NewFile(4, "status")
	if control == nil || status == nil {
		return 125
	}
	defer control.Close()
	defer status.Close()
	unix.CloseOnExec(3)
	unix.CloseOnExec(4)
	if unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) != nil {
		return 125
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sig)
	cmd := exec.Command(program, args...)
	cmd.Env = os.Environ()
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if cmd.Start() != nil {
		_, _ = status.Write([]byte{0})
		return 125
	}
	_, _ = status.Write([]byte{1})
	status.Close()
	finished := make(chan error, 1)
	go func() { finished <- cmd.Wait() }()
	closed := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, control); close(closed) }()
	var err error
	select {
	case err = <-finished:
	case <-closed:
		killTree(cmd.Process.Pid)
		err = <-finished
	case <-sig:
		killTree(cmd.Process.Pid)
		err = <-finished
	}
	killTree(cmd.Process.Pid)
	// Reap adopted children after killing them, including children that created a session.
	for {
		var ws syscall.WaitStatus
		pid, e := syscall.Wait4(-1, &ws, syscall.WNOHANG, nil)
		if e == syscall.ECHILD {
			break
		}
		if pid == 0 {
			killTree(cmd.Process.Pid)
			time.Sleep(5 * time.Millisecond)
		}
		if e != nil && e != syscall.EINTR {
			break
		}
	}
	if err == nil {
		return 0
	}
	if e, ok := err.(*exec.ExitError); ok {
		if code := e.ExitCode(); code >= 0 {
			return code
		}
	}
	return 128
}
func killTree(group int) {
	_ = syscall.Kill(-group, syscall.SIGKILL)
	for i := 0; i < 5; i++ {
		children := descendants(os.Getpid())
		if len(children) == 0 {
			return
		}
		for _, pid := range children {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		// A killed parent can reparent another generation to the subreaper.
		time.Sleep(time.Millisecond * 5)
	}
}
func descendants(root int) []int {
	entries, _ := os.ReadDir("/proc")
	parents := map[int]int{}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		f, err := os.Open(filepath.Join("/proc", e.Name(), "status"))
		if err != nil {
			continue
		}
		s := bufio.NewScanner(f)
		for s.Scan() {
			if strings.HasPrefix(s.Text(), "PPid:") {
				fields := strings.Fields(s.Text())
				if len(fields) == 2 {
					parents[pid], _ = strconv.Atoi(fields[1])
				}
				break
			}
		}
		f.Close()
	}
	var result []int
	known := map[int]bool{root: true}
	for changed := true; changed; {
		changed = false
		for pid, ppid := range parents {
			if !known[pid] && known[ppid] {
				known[pid] = true
				result = append(result, pid)
				changed = true
			}
		}
	}
	return result
}
