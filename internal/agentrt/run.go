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
	var last string
	quoted, escape := false, false
	for i := 0; i < len(s); i++ {
		// A quoted text ends with its line: a stray quote in a sentence must not hide the answer after it.
		if s[i] == '\n' {
			quoted, escape = false, false
			continue
		}
		if quoted {
			if escape {
				escape = false
			} else if s[i] == '\\' {
				escape = true
			} else if s[i] == '"' {
				quoted = false
			}
			continue
		}
		if s[i] == '"' {
			quoted = true
			continue
		}
		if s[i] != '{' {
			continue
		}
		d := json.NewDecoder(strings.NewReader(s[i:]))
		var object json.RawMessage
		if d.Decode(&object) == nil && len(object) > 1 && object[0] == '{' {
			last = string(object)
			i += int(d.InputOffset()) - 1
		}
	}
	if len(last) > 128<<10 {
		return ""
	}
	return last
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
	stopTrace := r.traceWriter(a)
	defer stopTrace()
	text, err := instructions(r.cfg.ProfilesDir, a.req.Role)
	if err != nil {
		result = receipt{State: "failed", CLI: a.req.CLI, ExitCode: 4, FailureKind: FailInfra}
		return
	}
	events := newEventQueue()
	emit := events.push
	tools := newMonitoredTools(box.Tools())
	type startResult struct {
		session Session
		err     error
	}
	started := make(chan startResult)
	go func() {
		s, e := c.Start(ctx, StartRequest{RunID: a.req.ID, Role: a.req.Role, Model: a.req.Model, Instructions: text, Prompt: a.req.Prompt, Host: h, Tools: tools, MCP: NewMCPHandler(tools), Emit: emit})
		select {
		case started <- startResult{s, e}:
		case <-ctx.Done():
			if s != nil {
				s.Close()
			}
		}
	}()
	var session Session
	select {
	case start := <-started:
		session, err = start.session, start.err
	case <-ctx.Done():
		result = receipt{State: "stopped", CLI: a.req.CLI, ExitCode: 130, FailureKind: FailCancelled}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			result.State = "failed"
			result.ExitCode = 1
			result.FailureKind = FailAgent
			result.StopReason = "timeout"
		}
		return
	}
	if err != nil {
		result = errorReceipt(a.req.CLI, err)
		return
	}
	if session == nil {
		result = receipt{State: "failed", CLI: a.req.CLI, ExitCode: 4, FailureKind: FailInfra}
		return
	}
	r.mu.Lock()
	a.session = session
	pending := append([]storedMessage(nil), a.record.Messages...)
	r.mu.Unlock()
	for _, m := range pending {
		if m.State != Sent {
			continue
		}
		delivery, sendErr := session.Send(ctx, Message{ID: m.ID, From: m.From, Text: m.Text})
		if sendErr != nil || (delivery != Sent && delivery != Delivered) {
			delivery = NotDelivered
		}
		r.mu.Lock()
		for i := range a.record.Messages {
			if a.record.Messages[i].ID == m.ID && a.record.Messages[i].State == Sent {
				a.record.Messages[i].State = delivery
				break
			}
		}
		_ = r.store.save(a.req.ID, a.record)
		r.mu.Unlock()
	}
	defer func() { r.mu.Lock(); a.session = nil; r.mu.Unlock(); session.Close() }()
	result = r.follow(ctx, a, box, session, tools, events)
	session.Close()
	for {
		queued, ok, exceeded := events.pop()
		if ok {
			r.event(a, queued.event)
			e := queued.event
			if e.Kind == EventModel && e.Usage.Input >= 0 && e.Usage.Output >= 0 && e.Usage.CachedInput >= 0 && e.Usage.CachedInput <= e.Usage.Input && result.Input <= 1e12-e.Usage.Input && result.Output <= 1e12-e.Usage.Output {
				result.Input += e.Usage.Input
				result.Output += e.Usage.Output
				result.CachedInput += e.Usage.CachedInput
				result.FreshInput = result.Input - result.CachedInput
				result.UsageKnown = result.UsageKnown || e.Usage.Known
				if e.Provider != "" {
					result.Provider = e.Provider
				}
				if e.Model != "" {
					result.Model = e.Model
				}
			}
			continue
		}
		if exceeded {
			r.event(a, Event{Kind: EventNotice, Text: "Event queue exceeded 64 MiB."})
			result.State = "failed"
			result.ExitCode = 4
			result.FailureKind = FailInfra
		}
		break
	}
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
func (r *Runtime) follow(ctx context.Context, a *activeRun, box Sandbox, s Session, tools *monitoredTools, events *eventQueue) receipt {
	res := receipt{State: "failed", CLI: a.req.CLI, ExitCode: 1, FailureKind: FailAgent}
	wait := func() <-chan turnResult {
		ch := make(chan turnResult, 1)
		go func() { o, e := s.Wait(ctx); ch <- turnResult{o, e} }()
		return ch
	}
	turn := wait()
	silence := time.NewTimer(r.cfg.Silence)
	defer silence.Stop()
	calls := map[string]queuedEvent{}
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
		case notice, ok := <-notices:
			if !ok {
				notices = nil
			} else {
				r.event(a, Event{Kind: EventNotice, Text: notice})
			}
		case <-tools.fault:
			return stop("", FailInfra)
		case <-tools.changed:
			if !silence.Stop() {
				select {
				case <-silence.C:
				default:
				}
			}
			n, idleSince := tools.status()
			if n == 0 {
				delay := r.cfg.Silence - time.Since(idleSince)
				if delay < 0 {
					delay = 0
				}
				silence.Reset(delay)
			}
		case <-silence.C:
			n, idleSince := tools.status()
			if n > 0 {
				continue
			}
			delay := r.cfg.Silence - time.Since(idleSince)
			if delay > 0 {
				silence.Reset(delay)
			} else {
				return stop("silent", FailAgent)
			}
		case <-events.wake:
			queued, ok, exceeded := events.pop()
			if exceeded {
				r.event(a, Event{Kind: EventNotice, Text: "Event queue exceeded 64 MiB."})
				return stop("", FailInfra)
			}
			if !ok {
				continue
			}
			e := queued.event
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
				if e.Provider != "" {
					res.Provider = e.Provider
				}
				if e.Model != "" {
					res.Model = e.Model
				}
				if e.Usage.Input < 0 || e.Usage.Output < 0 || e.Usage.CachedInput < 0 || e.Usage.Input > 1e12 || e.Usage.Output > 1e12 || e.Usage.CachedInput > e.Usage.Input || res.Input > 1e12-e.Usage.Input || res.Output > 1e12-e.Usage.Output {
					return stop("", FailInfra)
				}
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
				calls[e.CallID] = queued

			case EventToolResult:
				if call, ok := calls[e.CallID]; ok {
					sig := call.event.Tool + "\x00" + call.inputHash + "\x00" + queued.outputHash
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
					if !e.Failure.RetryAt.IsZero() {
						res.RetryAt = e.Failure.RetryAt.Unix()
					}
					return stop("", FailQuota)
				}
			}
		case t := <-turn:
			select {
			case <-tools.fault:
				return stop("", FailInfra)
			default:
			}
			if events.pending() {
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
				failure := errorReceipt(a.req.CLI, t.err)
				res.State = failure.State
				res.ExitCode = failure.ExitCode
				res.FailureKind = failure.FailureKind
				res.RetryAt = failure.RetryAt
				return res
			}
			if t.outcome.Canceled {
				res.State = "stopped"
				res.ExitCode = 130
				res.FailureKind = FailCancelled
				return res
			}
			if t.outcome.Provider != "" {
				res.Provider = t.outcome.Provider
			}
			if t.outcome.Model != "" {
				res.Model = t.outcome.Model
			}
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
				res.Summary = obj
				return res
			}
			if retried {
				res.StopReason = "no_delivery"
				return res
			}
			retried = true
			if err := s.Prompt(ctx, "Return the requested JSON object now."); err != nil {
				failure := errorReceipt(a.req.CLI, err)
				res.State = failure.State
				res.ExitCode = failure.ExitCode
				res.FailureKind = failure.FailureKind
				res.RetryAt = failure.RetryAt
				return res
			}
			turn = wait()
		}
	}
}
