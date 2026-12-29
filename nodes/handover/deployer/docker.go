// What the containers of a stack are doing, and what that says about a release.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type container struct {
	Name         string
	RestartCount int
	Config       struct{ Labels map[string]string }
	State        struct {
		Status, Error, StartedAt string
		ExitCode                 int
		OOMKilled                bool
		Health                   struct{ Status string }
	}
}

func (c Config) up(stack, dir string) error {
	_, err := c.release(stack, dir, "up", "-d", "--remove-orphans", "--wait", "--wait-timeout", strconv.Itoa(c.WaitSeconds))
	return err
}

func (c Config) containers(stack string) (list []container, err error) {
	ids, err := c.docker("", "ps", "-aq", "--filter", "label=com.docker.compose.project="+stack,
		"--filter", "label=com.docker.compose.oneoff=False")
	if err != nil || len(strings.Fields(string(ids))) == 0 {
		return nil, err
	}
	out, err := c.docker("", append([]string{"inspect"}, strings.Fields(string(ids))...)...)
	if err != nil {
		return nil, err
	}
	return list, json.Unmarshal(out, &list)
}

// services returns the services of a release; true marks a one-shot, one that another waits to see completed.
func services(dir string) (map[string]bool, error) {
	var project struct {
		Services map[string]struct {
			DependsOn map[string]struct{ Condition string } `json:"depends_on"`
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, "compose.json"))
	if err == nil {
		err = json.Unmarshal(raw, &project)
	}
	oneShot := map[string]bool{}
	for n := range project.Services {
		oneShot[n] = oneShot[n]
		for dep, d := range project.Services[n].DependsOn {
			oneShot[dep] = oneShot[dep] || d.Condition == "service_completed_successfully"
		}
	}
	return oneShot, err
}

// stopped names a service of the release without a running (or, for a one-shot, successfully finished) container.
func (c Config) stopped(stack, dir string) (string, error) {
	want, err := services(dir)
	if err != nil {
		return "", err
	}
	list, err := c.containers(stack)
	if err != nil {
		return "", err
	}
	up := map[string]bool{}
	for _, x := range list {
		s := x.Config.Labels["com.docker.compose.service"]
		// "restarting" is the daemon already acting on it.
		if x.State.Status == "running" || x.State.Status == "restarting" || want[s] && x.State.Status == "exited" && x.State.ExitCode == 0 {
			up[s] = true
		}
	}
	for s := range want {
		if !up[s] {
			return s + " is not running", nil
		}
	}
	return "", nil
}

// stable watches a release that passed --wait: every container must stay running and healthy, with no restart.
func (c Config) stable(stack, dir string) error {
	want, err := services(dir)
	if err != nil {
		return err
	}
	started := map[string]string{}
	for end := time.Now().Add(time.Duration(c.StabilitySeconds) * time.Second); ; time.Sleep(min(2*time.Second, time.Until(end))) {
		list, err := c.containers(stack)
		if err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, x := range list {
			s := x.Config.Labels["com.docker.compose.service"]
			done := want[s] && x.State.Status == "exited" && x.State.ExitCode == 0
			healthy := x.State.Status == "running" && (x.State.Health.Status == "" || x.State.Health.Status == "healthy")
			run := fmt.Sprint(x.RestartCount, x.State.StartedAt)
			if before, ok := started[x.Name]; !done && !healthy || ok && before != run {
				return fmt.Errorf("not stable: %s is %s %s after %d restarts", x.Name, x.State.Status, x.State.Health.Status, x.RestartCount)
			}
			seen[s], started[x.Name] = true, run
		}
		if len(seen) < len(want) {
			return fmt.Errorf("not stable: a container disappeared")
		}
		if !time.Now().Before(end) {
			return nil
		}
	}
}

// appFailed reports whether a failure is clearly the application's own, and so final. Anything else (nothing started,
// the daemon refused to start it, still starting, killed from outside, disk nearly full) is retried.
func (c Config) appFailed(stack string) bool {
	var fs syscall.Statfs_t
	if syscall.Statfs(c.StateDir, &fs) != nil || fs.Bavail*uint64(fs.Bsize)>>20 < c.MinFreeMB {
		return false
	}
	list, err := c.containers(stack)
	if err != nil {
		return false
	}
	for _, x := range list {
		if x.crashed() {
			return true
		}
	}
	return false
}

func (x container) crashed() bool {
	s := x.State
	if s.Error != "" || s.StartedAt == "" || strings.HasPrefix(s.StartedAt, "0001-") {
		return false
	}
	exit := s.Status == "exited" && s.ExitCode != 0 && s.ExitCode != 137 && s.ExitCode != 143
	// An old restart count on a container that is fine now says nothing about this release.
	restarted := x.RestartCount > 0 && (s.Status != "running" || s.Health.Status == "starting")
	return exit || s.OOMKilled || s.Status == "restarting" || restarted || s.Health.Status == "unhealthy"
}
