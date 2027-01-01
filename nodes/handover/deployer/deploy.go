// The per-application state machine. Everything it needs to resume after a crash or reboot is in state.json.
package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const removed = "removed"

type State struct {
	Key, Applied, Deploying, Status, Cause, Seen string
	Release                                      string // directory of the applied release
	MemMB                                        uint64 `json:",omitempty"` // sum of mem_limit of the applied release, rounded up to MiB
	Rejected                                     []string
	Attempt, Drift                               Retry
	Time                                         time.Time
}

// Retry counts the attempts on one thing (a content under a policy, or a release that drifted).
type Retry struct {
	Of    string
	Count int
	Next  time.Time
}

func (c Config) delay(count int) time.Time {
	d := time.Duration(c.RetrySeconds) * time.Second << min(count-1, 12)
	return time.Now().Add(min(d, time.Hour))
}

type app struct {
	Config
	State
	stack, home string
}

func (c Config) open(key string) (*app, error) {
	a := &app{Config: c, stack: c.StackPrefix + strings.ReplaceAll(key, "/", "-")}
	a.home = filepath.Join(c.StateDir, "apps", a.stack)
	if err := os.MkdirAll(a.home, 0o700); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(a.home, "state.json"))
	if err == nil {
		err = json.Unmarshal(raw, &a.State)
	} else if os.IsNotExist(err) {
		err = nil
	}
	a.Key = key
	return a, err
}

func (c Config) states() map[string]State {
	states := map[string]State{}
	paths, _ := filepath.Glob(filepath.Join(c.StateDir, "apps", "*", "state.json"))
	for _, p := range paths {
		var st State
		if raw, err := os.ReadFile(p); err == nil && json.Unmarshal(raw, &st) == nil {
			states[filepath.Base(filepath.Dir(p))] = st
		}
	}
	return states
}

func (a *app) save(status, cause string) error {
	if a.Status != status || a.Cause != cause {
		a.Status, a.Cause, a.Time = status, cause, time.Now().UTC()
	}
	raw, _ := json.MarshalIndent(a.State, "", "  ")
	tmp := filepath.Join(a.home, "state.tmp")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(a.home, "state.json"))
}

// restore brings the accepted release back.
func (a *app) restore() error {
	return a.up(a.stack, filepath.Join(a.home, a.Release))
}

func (c Config) deploy(key string) error {
	a, err := c.open(key)
	if err != nil {
		return err
	}
	// The tree hash of the app directory: commits that do not touch it change nothing.
	out, err := c.git("rev-parse", "deploy:"+key)
	if err != nil {
		return err
	}
	tree := strings.TrimSpace(string(out))
	a.Seen = tree
	// A failed rollback, or a deploy cut short whose content is no longer wanted: put the accepted release back first.
	if a.Applied != "" && (a.Status == "broken" || a.Deploying != "" && a.Deploying != tree) {
		if err := a.restore(); err != nil {
			a.Cause = "rollback failed: " + err.Error()
			a.Status = "broken"
		} else {
			a.Status, a.Deploying = "rolled_back", ""
		}
		if err := a.save(a.Status, a.Cause); err != nil {
			return err
		}
	}
	// A rejection holds for this content under this host policy; changing the policy re-evaluates it.
	policy, _ := json.Marshal([]any{c.ThirdParty, c.Signed, c.keyMaterial(), c.Apps[key]})
	content := fmt.Sprintf("%s+%x", tree, sha256.Sum256(policy))
	switch {
	case tree == a.Applied && a.Status != "broken":
		a.Deploying, a.Attempt = "", Retry{}
		if a.Status != "drifted" {
			a.Status, a.Cause = "ok", ""
		}
		return a.repair()
	case tree != a.Applied && !slices.Contains(a.Rejected, content) && (a.Attempt.Of != content || time.Now().After(a.Attempt.Next)):
		return a.attempt(tree, content)
	case a.Status == "broken":
		return errors.Join(fmt.Errorf("%s is broken: %s", key, a.Cause), a.save(a.Status, a.Cause))
	}
	return a.repair() // rejected or waiting to retry: the accepted release must still be running
}

// attempt deploys one new content. It is accepted only after staying healthy; otherwise the accepted release returns.
func (a *app) attempt(tree, content string) error {
	if a.Attempt.Of != content {
		a.Attempt = Retry{Of: content}
	}
	// Counted before trying: only a run that was killed mid-attempt, again and again, gets here at the limit.
	if a.Attempt.Count >= a.MaxAttempts {
		a.Rejected, a.Deploying = append(a.Rejected, content), ""
		if a.Applied == "" {
			return a.save("failed", "interrupted on every attempt")
		}
		if err := a.restore(); err != nil {
			return errors.Join(err, a.save("broken", "rollback failed: "+err.Error()))
		}
		return a.save("rolled_back", "interrupted on every attempt")
	}
	a.Attempt.Count++
	if err := a.save(a.Status, a.Cause); err != nil {
		return err
	}
	// Every attempt gets its own directory: a container may still be bind-mounted to an earlier one, and recreating
	// that path would leave it looking at a deleted directory.
	dir := filepath.Join(a.home, fmt.Sprintf("%.12s-%d", tree, time.Now().UnixNano()))
	needMB, cause := a.prepare(a.Key, a.stack, tree, dir)
	var no refusal
	if errors.As(cause, &no) {
		_ = os.RemoveAll(dir)
		a.Rejected = append(a.Rejected, content)
		return a.save("refused", cause.Error())
	}
	var over overBudget
	if errors.As(cause, &over) {
		_ = os.RemoveAll(dir)
		a.Attempt.Count--
		if a.Attempt.Count <= 0 {
			a.Attempt = Retry{}
		}
		if a.Deploying != "" {
			a.Deploying = ""
			if a.Applied != "" {
				if err := a.restore(); err != nil {
					return errors.Join(err, a.save("broken", "rollback failed: "+err.Error()))
				}
			}
		}
		if err := a.save("refused", cause.Error()); err != nil {
			return err
		}
		return a.repair()
	}
	final, broken := false, false
	if cause == nil {
		a.Deploying = tree
		if err := a.save("deploying", ""); err != nil {
			return err
		}
		if cause = a.up(a.stack, dir); cause == nil {
			cause = a.stable(a.stack, dir)
		}
		if cause != nil {
			final = a.appFailed(a.stack) // read before the rollback replaces the containers
			var back error
			if a.Applied == "" {
				_, back = a.release(a.stack, dir, "down")
			} else {
				back = a.restore()
			}
			if broken = back != nil; broken {
				cause = fmt.Errorf("%w; rollback failed: %w", cause, back)
			}
		}
	}
	if cause == nil {
		a.Applied, a.Release, a.MemMB, a.Deploying, a.Attempt, a.Drift = tree, filepath.Base(dir), needMB, "", Retry{}, Retry{}
		entries, _ := os.ReadDir(a.home)
		for _, e := range entries {
			if e.IsDir() && e.Name() != a.Release {
				_ = os.RemoveAll(filepath.Join(a.home, e.Name()))
			}
		}
		return a.save("ok", "")
	}
	a.Deploying = ""
	if !broken {
		_ = os.RemoveAll(dir)
	}
	status := "retrying"
	switch {
	case final || a.Attempt.Count >= a.MaxAttempts:
		a.Rejected = append(a.Rejected, content)
		status = map[bool]string{true: "rolled_back", false: "failed"}[a.Applied != ""]
	default:
		a.Attempt.Next = a.delay(a.Attempt.Count)
	}
	if broken && a.Applied != "" {
		status = "broken"
	}
	err := a.save(status, cause.Error())
	if !final || broken {
		return errors.Join(fmt.Errorf("%s, attempt %d: %w", a.Key, a.Attempt.Count, cause), err)
	}
	return err
}

// repair re-applies the accepted release when one of its containers is stopped or gone, with the same backoff and limit.
func (a *app) repair() error {
	if a.Applied == "" {
		return a.save(a.Status, a.Cause)
	}
	down, err := a.stopped(a.stack, filepath.Join(a.home, a.Release))
	if err != nil {
		return errors.Join(err, a.save(a.Status, a.Cause))
	}
	if a.Drift.Of != a.Release {
		a.Drift = Retry{Of: a.Release}
	}
	due := time.Now().After(a.Drift.Next)
	switch {
	case down == "":
		if a.Status == "drifted" {
			a.Status, a.Cause = "ok", ""
		}
		if due {
			a.Drift.Count = 0 // it stayed up past the last delay
		}
	case due && a.Drift.Count < a.MaxAttempts:
		a.Drift.Count++
		a.Drift.Next = a.delay(a.Drift.Count)
		if err := a.restore(); err != nil {
			return errors.Join(err, a.save("drifted", err.Error()))
		}
		if a.Status == "drifted" {
			a.Status, a.Cause = "ok", ""
		}
	case a.Drift.Count >= a.MaxAttempts:
		return a.save("drifted", "gave up re-applying: "+down)
	}
	return a.save(a.Status, a.Cause)
}

// removeMissing stops (never deleting volumes) the apps that left the repository. An absent or empty environment, or
// too many apps at once, is taken for a mistake and stops nothing.
func (c Config) removeMissing(env string, present []string) error {
	var gone []State
	for _, st := range c.states() {
		if rest, ok := strings.CutPrefix(st.Key, env+"/"); ok && st.Status != removed && !slices.Contains(present, rest) {
			gone = append(gone, st)
		}
	}
	if len(gone) == 0 {
		return nil
	}
	if len(present) == 0 || len(gone) > c.MaxRemovals {
		return fmt.Errorf("%s: %d apps left the repository and %d remain: nothing was stopped", env, len(gone), len(present))
	}
	var errs []error
	for _, st := range gone {
		a, err := c.open(st.Key)
		if err == nil {
			_, err = c.docker(a.home, "compose", "-p", a.stack, "down", "--remove-orphans")
		}
		if err == nil {
			a.State = State{Key: st.Key}
			err = a.save(removed, "")
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
