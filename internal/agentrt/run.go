package agentrt

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"
)

type turnResult struct {
	outcome Outcome
	err     error
}

func extractObject(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] != '{' {
			continue
		}
		dec := json.NewDecoder(strings.NewReader(s[i:]))
		var obj map[string]json.RawMessage
		if dec.Decode(&obj) == nil && obj != nil {
			b, e := json.Marshal(obj)
			if e == nil {
				return string(b)
			}
		}
	}
	return ""
}
func (r *Runtime) execute(ctx context.Context, a *activeRun, c Connector, h Host) {
	defer r.wg.Done()
	timeout := a.req.TimeoutSeconds
	if timeout == 0 {
		timeout = 3600
	}
	ctx, done := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer done()
	box, err := r.cfg.Sandboxes.Open(ctx, SandboxRequest{RunID: a.req.ID, Role: a.req.Role, TTLSeconds: timeout + 180, MemoryMB: a.req.MemoryMB})
	r.mu.Lock()
	if errors.Is(err, ErrNoRoom) && !a.admitted {
		path, _ := r.store.path(a.req.ID)
		e := os.Remove(path)
		if e == nil {
			d, openErr := os.Open(r.store.dir)
			if openErr == nil {
				e = d.Sync()
				_ = d.Close()
			} else {
				e = openErr
			}
		}
		if e == nil {
			a.noRoom = true
			delete(r.active, a.req.ID)
			r.busy[a.req.CLI]--
			close(a.admission)
			r.mu.Unlock()
			return
		}
	}
	close(a.admission)
	r.mu.Unlock()
	if err != nil {
		result := receipt{State: "failed", CLI: a.req.CLI, ExitCode: 4, FailureKind: FailInfra}
		if errors.Is(err, ErrNoRoom) {
			result.StopReason = "no_room"
		}
		r.finish(a, result, true)
		return
	}
	var result receipt
	defer func() {
		box.Tools().CancelAll()
		closeCtx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		err := box.Close(closeCtx)
		cancel()
		if err != nil {
			result.State = "failed"
			result.ExitCode = 4
			result.FailureKind = FailInfra
			r.finish(a, result, true)
			return
		}
		r.finish(a, result, false)
	}()
	text, err := instructions(r.cfg.ProfilesDir, a.req.Role)
	if err != nil {
		result = receipt{State: "failed", CLI: a.req.CLI, ExitCode: 4, FailureKind: FailInfra}
		return
	}
	events := make(chan Event, 1024)
	overflow := make(chan struct{}, 1)
	emit := func(e Event) {
		select {
		case events <- e:
		default:
			select {
			case overflow <- struct{}{}:
			default:
			}
		}
	}
	session, err := c.Start(ctx, StartRequest{RunID: a.req.ID, Role: a.req.Role, Model: a.req.Model, Instructions: text, Prompt: a.req.Prompt, Host: h, Tools: box.Tools(), MCP: NewMCPHandler(box.Tools()), Emit: emit})
	if err != nil {
		result = errorReceipt(a.req.CLI, err)
		return
	}
	r.mu.Lock()
	a.session = session
	r.mu.Unlock()
	defer func() { r.mu.Lock(); a.session = nil; r.mu.Unlock(); session.Close() }()
	result = r.follow(ctx, a, box, session, events, overflow)
}
func errorReceipt(cli CLI, err error) receipt {
	result := receipt{State: "failed", CLI: cli, ExitCode: 4, FailureKind: FailInfra}
	var e *Error
	if errors.As(err, &e) {
		result.FailureKind = e.Kind
		if !e.RetryAt.IsZero() {
			result.RetryAt = e.RetryAt.Unix()
		}
	}
	return result
}
func (r *Runtime) follow(ctx context.Context, a *activeRun, box Sandbox, s Session, events <-chan Event, overflow <-chan struct{}) receipt {
	res := receipt{State: "failed", CLI: a.req.CLI, ExitCode: 1, FailureKind: FailAgent}
	wait := func() <-chan turnResult {
		ch := make(chan turnResult, 1)
		go func() { o, e := s.Wait(ctx); ch <- turnResult{o, e} }()
		return ch
	}
	turn := wait()
	silence := time.NewTimer(r.cfg.Silence)
	defer silence.Stop()
	calls := map[string]Event{}
	activeCommands := map[string]time.Time{}
	last := ""
	repeats := 0
	retried := false
	notices := box.Notices()
	stop := func(reason string, kind FailureKind) receipt {
		box.Tools().CancelAll()
		go s.Cancel(context.Background())
		finished := make(chan struct{})
		go func() {
			select {
			case <-turn:
			case <-time.After(r.cfg.CancelGrace):
				s.Close()
			}
			close(finished)
		}()
		<-finished
		res.StopReason = reason
		res.FailureKind = kind
		if kind == FailCancelled {
			res.State = "stopped"
			res.ExitCode = 130
		}
		return res
	}
	for {
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return stop("timeout", FailAgent)
			}
			return stop("", FailCancelled)
		case <-box.Ended():
			switch box.EndReason() {
			case EndOutOfMemory:
				return stop("out_of_memory", FailInfra)
			case EndExpired:
				return stop("timeout", FailInfra)
			default:
				return stop("", FailInfra)
			}
		case <-overflow:
			return stop("", FailInfra)
		case notice, ok := <-notices:
			if !ok {
				notices = nil
			} else {
				r.event(a, Event{Kind: EventNotice, Text: notice})
			}
		case <-silence.C:
			commandRunning := false
			for _, deadline := range activeCommands {
				if time.Now().Before(deadline) {
					commandRunning = true
					break
				}
			}
			if commandRunning {
				silence.Reset(r.cfg.Silence)
			} else {
				return stop("silent", FailAgent)
			}
		case e := <-events:
			if !silence.Stop() {
				select {
				case <-silence.C:
				default:
				}
			}
			silence.Reset(r.cfg.Silence)
			r.event(a, e)
			switch e.Kind {
			case EventModel:
				res.Input += e.Usage.Input
				res.CachedInput += e.Usage.CachedInput
				res.Output += e.Usage.Output
				res.UsageKnown = res.UsageKnown || e.Usage.Known
				res.FreshInput = res.Input - res.CachedInput
				if res.FreshInput < 0 {
					res.FreshInput = 0
				}
				if a.req.TokenLimit > 0 && res.Input+res.Output >= a.req.TokenLimit {
					return stop("token_limit", FailAgent)
				}
			case EventToolCall:
				calls[e.CallID] = e
				if e.Tool == "sandbox_run_command" {
					var args struct {
						TimeoutSeconds int `json:"timeout_seconds"`
					}
					_ = json.Unmarshal([]byte(e.Input), &args)
					if args.TimeoutSeconds <= 0 || args.TimeoutSeconds > 300 {
						args.TimeoutSeconds = 300
					}
					activeCommands[e.CallID] = time.Now().Add(time.Duration(args.TimeoutSeconds) * time.Second)
				}
			case EventToolResult:
				delete(activeCommands, e.CallID)
				if call, ok := calls[e.CallID]; ok {
					sig := call.Tool + "\x00" + call.Input + "\x00" + e.Output
					if sig == last {
						repeats++
					} else {
						last = sig
						repeats = 1
					}
					delete(calls, e.CallID)
					if repeats >= r.cfg.LoopCount {
						return stop("loop", FailAgent)
					}
				}
			case EventRetry:
				if e.Failure != nil && e.Failure.Kind == FailQuota {
					res.RetryAt = e.Failure.RetryAt.Unix()
					return stop("", FailQuota)
				}
			}
		case t := <-turn:
			if len(events) > 0 {
				pending := make(chan turnResult, 1)
				pending <- t
				turn = pending
				continue
			}
			if ctx.Err() != nil {
				if errors.Is(ctx.Err(), context.DeadlineExceeded) {
					return stop("timeout", FailAgent)
				}
				return stop("", FailCancelled)
			}
			if t.err != nil {
				return errorReceipt(a.req.CLI, t.err)
			}
			if t.outcome.Canceled {
				res.State = "stopped"
				res.ExitCode = 130
				res.FailureKind = FailCancelled
				return res
			}
			res.Provider = t.outcome.Provider
			res.Model = t.outcome.Model
			if res.Input == 0 && res.Output == 0 {
				res.Input = t.outcome.Usage.Input
				res.CachedInput = t.outcome.Usage.CachedInput
				res.FreshInput = res.Input - res.CachedInput
				res.Output = t.outcome.Usage.Output
				res.UsageKnown = t.outcome.Usage.Known
			}
			if a.req.TokenLimit > 0 && res.Input+res.Output >= a.req.TokenLimit {
				res.StopReason = "token_limit"
				return res
			}
			if obj := extractObject(t.outcome.Text); obj != "" {
				res.State = "succeeded"
				res.ExitCode = 0
				res.FailureKind = ""
				res.Summary, _ = cleanField(obj, 128<<10)
				return res
			}
			if retried {
				res.StopReason = "no_delivery"
				return res
			}
			retried = true
			if err := s.Prompt(ctx, "Return the requested JSON object now."); err != nil {
				return errorReceipt(a.req.CLI, err)
			}
			turn = wait()
		}
	}
}
