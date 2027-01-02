package agentrt

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

func checkKey(cli CLI, version, model string) string {
	b, _ := json.Marshal([]string{string(cli), version, model})
	return string(b)
}
func (r *Runtime) loadChecks() error {
	b, err := os.ReadFile(filepath.Join(r.store.dir, "checks.json"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(b) > 1<<20 {
		return fmt.Errorf("checks file too large")
	}
	if err := json.Unmarshal(b, &r.checks); err != nil {
		return err
	}
	for key, check := range r.checks {
		if check.CLI == cliBeforePi {
			delete(r.checks, key)
			check.CLI = Pi
			r.checks[checkKey(check.CLI, check.Version, check.Model)] = check
		}
	}
	return nil
}
func (r *Runtime) saveChecks() error {
	b, err := json.Marshal(r.checks)
	if err != nil {
		return err
	}
	if len(b) > 1<<20 {
		return fmt.Errorf("checks file too large")
	}
	return writeAtomic(r.store.dir, filepath.Join(r.store.dir, "checks.json"), b)
}

type modelStatus struct {
	Model     string    `json:"model"`
	OK        bool      `json:"ok"`
	CheckedAt time.Time `json:"checked_at"`
	Error     string    `json:"error,omitempty"`
}

type cliStatus struct {
	Models     []modelStatus `json:"models"`
	CLI        CLI           `json:"cli"`
	Version    string        `json:"version"`
	Available  bool          `json:"available"`
	SignedIn   bool          `json:"signed_in"`
	ExpiresAt  time.Time     `json:"expires_at,omitzero"`
	CheckedAt  time.Time     `json:"checked_at,omitzero"`
	CheckOK    bool          `json:"check_ok"`
	CheckError string        `json:"check_error,omitempty"`
	Running    int           `json:"running"`
	MaxRuns    int           `json:"max_runs"`
}

func (r *Runtime) status(ctx context.Context, cli CLI, model string) cliStatus {
	s := cliStatus{CLI: cli}

	r.mu.Lock()
	defer r.mu.Unlock()
	login := r.logins[cli]
	s.Available = r.loginAvailable[cli] && !r.cfg.Unapproved[cli]
	s.SignedIn = login.SignedIn
	s.Version = login.Version
	s.ExpiresAt = login.ExpiresAt
	s.Running = r.busy[cli]
	s.MaxRuns = r.cfg.CLIMaxRuns[cli]
	s.Models = []modelStatus{}
	for _, c := range r.checks {
		if c.CLI != cli || c.Version != s.Version {
			continue
		}
		s.Models = append(s.Models, modelStatus{c.Model, c.OK, c.CheckedAt, c.Error})
		if c.OK {
			s.CheckOK = true
		}
		if c.CheckedAt.After(s.CheckedAt) {
			s.CheckedAt = c.CheckedAt
			s.CheckError = c.Error
		}
	}
	sort.Slice(s.Models, func(i, j int) bool { return s.Models[i].Model < s.Models[j].Model })
	return s
}
func (r *Runtime) listCLIs(w http.ResponseWriter, req *http.Request) {
	out := make([]cliStatus, 0, 4)
	for _, cli := range []CLI{Claude, Codex, Pi, AGY} {
		out = append(out, r.status(req.Context(), cli, req.URL.Query().Get("model")))
	}
	reply(w, 200, map[string]any{"clis": out})
}

type checkTools struct {
	Tools
	seen  atomic.Bool
	value string
}

func (c *checkTools) Call(ctx context.Context, id, name string, args json.RawMessage) ToolResult {
	result := c.Tools.Call(ctx, id, name, args)
	if name == "sandbox_run_command" && !result.IsError && strings.Contains(result.Text, c.value) {
		c.seen.Store(true)
	}
	return result
}

func (r *Runtime) checkCLI(w http.ResponseWriter, req *http.Request, cli CLI) {
	var input struct {
		Model string `json:"model"`
	}
	if decodeBody(w, req, 8192, &input) != nil || len(input.Model) > 512 {
		problem(w, 400, "invalid check request")
		return
	}
	h := r.cfg.Hosts[cli]
	c := r.cfg.Connectors[cli]
	if h == nil || c == nil {
		problem(w, 404, "unknown CLI")
		return
	}
	r.mu.Lock()
	login, available := r.logins[cli], r.loginAvailable[cli]
	r.mu.Unlock()
	if !available || !login.SignedIn || login.Version == "" {
		problem(w, 503, "CLI login unavailable")
		return
	}

	r.mu.Lock()
	if r.draining || r.recovering || r.cleanup > 0 {
		r.mu.Unlock()
		problem(w, 503, "runtime unavailable")
		return
	}
	if r.checkBusy || (r.cfg.MaxRuns > 0 && len(r.active)+1 > r.cfg.MaxRuns) || (r.cfg.CLIMaxRuns[cli] > 0 && r.busy[cli] >= r.cfg.CLIMaxRuns[cli]) {
		r.mu.Unlock()
		problem(w, 429, "no free slot")
		return
	}
	r.checkBusy = true
	r.busy[cli]++
	checkCtx, cancelCheck := context.WithCancel(req.Context())
	r.checkCancel = cancelCheck
	r.wg.Add(1)
	r.mu.Unlock()
	defer func() {
		cancelCheck()
		r.mu.Lock()
		r.checkBusy = false
		r.checkCancel = nil
		r.busy[cli]--
		r.mu.Unlock()
		r.wg.Done()
	}()
	outcome := r.performCheck(checkCtx, cli, input.Model, h, c)
	record := checkRecord{CLI: cli, Version: login.Version, Model: input.Model, CheckedAt: time.Now().UTC(), OK: outcome == nil}
	if outcome != nil {
		var connectorErr *Error
		if errors.As(outcome, &connectorErr) {
			record.Error = string(connectorErr.Kind) + ": " + connectorErr.Message
		} else {
			record.Error, _ = cleanField(outcome.Error(), 1024)
		}
	}
	r.mu.Lock()
	r.checks[checkKey(cli, login.Version, input.Model)] = record
	err := r.saveChecks()
	r.mu.Unlock()
	if err != nil {
		problem(w, 503, "check could not be saved")
		return
	}
	go r.refreshLogin(context.Background(), cli)
	answer := r.status(req.Context(), cli, input.Model)
	answer.CheckedAt = record.CheckedAt
	answer.CheckOK = record.OK
	answer.CheckError = record.Error
	reply(w, 200, answer)
}
func (r *Runtime) performCheck(parent context.Context, cli CLI, model string, h Host, c Connector) (resultErr error) {
	var rnd [29]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	id := hex.EncodeToString(rnd[:13])
	value := hex.EncodeToString(rnd[13:])
	r.mu.Lock()
	err := r.store.save(id, runRecord{Result: receipt{State: "running", CLI: cli}})
	r.mu.Unlock()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(parent, 60*time.Second)
	defer cancel()
	role := Engineer
	if cli == AGY {
		role = Reviewer
	}
	box, err := r.cfg.Sandboxes.Open(ctx, SandboxRequest{RunID: id, Role: role, TTLSeconds: 180})
	if err != nil {
		if removeErr := r.removeCheck(id); removeErr != nil {
			return removeErr
		}
		return fmt.Errorf("sandbox open: %w", err)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		if err := box.Close(closeCtx); err != nil {
			resultErr = err
		}
		if err := r.removeCheck(id); err != nil {
			resultErr = err
		}
	}()
	args, _ := json.Marshal(map[string]any{"command": "printf %s " + value + " > /tmp/agentrt-check"})
	if v := box.Tools().Call(ctx, "check-write", "sandbox_run_command", args); v.IsError {
		return fmt.Errorf("challenge setup failed")
	}
	tools := &checkTools{Tools: box.Tools(), value: value}
	s, err := c.Start(ctx, StartRequest{RunID: id, Role: role, Model: model, Instructions: "Read the challenge with a sandbox tool and return only a JSON object with key value.", Prompt: "Read /tmp/agentrt-check with sandbox_run_command and return its content as value.", Host: h, Tools: tools, MCP: NewMCPHandler(tools), Emit: func(Event) {}})
	if err != nil {
		return fmt.Errorf("connector start: %w", err)
	}
	defer s.Close()
	defer tools.CancelAll()
	out, err := s.Wait(ctx)
	if err != nil {
		return fmt.Errorf("session wait: %w", err)
	}
	var result struct {
		Value string `json:"value"`
	}
	if json.Unmarshal([]byte(extractObject(out.Text)), &result) != nil || result.Value != value || !tools.seen.Load() {
		return fmt.Errorf("challenge tool or JSON answer did not match")
	}
	return nil
}

func (r *Runtime) removeCheck(id string) error {
	r.mu.Lock()
	r.cleanup++
	r.mu.Unlock()
	defer func() { r.mu.Lock(); r.cleanup--; r.mu.Unlock() }()
	backoff := time.Second
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		err := r.cfg.Sandboxes.Remove(ctx, id)
		cancel()
		if err == nil {
			path, _ := r.store.path(id)
			err = os.Remove(path)
			if os.IsNotExist(err) {
				err = nil
			}
			if err == nil {
				var d *os.File
				d, err = os.Open(r.store.dir)
				if err == nil {
					err = d.Sync()
					_ = d.Close()
				}
			}
			if err == nil {
				return nil
			}
		}
		time.Sleep(backoff)
		if backoff < 30*time.Second {
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
		}
	}
}
