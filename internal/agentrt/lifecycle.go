package agentrt

import (
	"context"
	"time"
)

func (r *Runtime) event(a *activeRun, e Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e.Kind == EventDelivery {
		for i := range a.record.Messages {
			m := &a.record.Messages[i]
			if m.ID == e.MessageID && (e.Delivery == Delivered || (e.Delivery == NotDelivered && m.State != Delivered)) {
				m.State = e.Delivery
				_ = r.store.save(a.req.ID, a.record)
				break
			}
		}
	}
	r.addTrace(a, e)
	_ = r.saveTrace(a.req.ID, a.trace)
}
func (r *Runtime) finish(a *activeRun, result receipt, remove bool) {
	if remove {
		r.mu.Lock()
		r.cleanup++
		r.mu.Unlock()
		backoff := time.Second
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			err := r.cfg.Sandboxes.Remove(ctx, a.req.ID)
			cancel()
			if err == nil {
				break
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
	r.mu.Lock()
	defer r.mu.Unlock()
	if remove {
		r.cleanup--
	}
	for i := range a.record.Messages {
		if a.record.Messages[i].State != Delivered {
			a.record.Messages[i].State = NotDelivered
		}
	}
	a.record.Result = result
	a.trace.Live = false
	for {
		if err := r.store.save(a.req.ID, a.record); err == nil {
			break
		}
		r.cleanup++
		r.mu.Unlock()
		time.Sleep(time.Second)
		r.mu.Lock()
		r.cleanup--
	}
	_ = r.saveTrace(a.req.ID, a.trace)
	delete(r.active, a.req.ID)
	r.busy[a.req.CLI]--
}
func (r *Runtime) recoverRuns(ids []string) {
	defer r.wg.Done()
	for _, id := range ids {
		backoff := time.Second
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			err := r.cfg.Sandboxes.Remove(ctx, id)
			cancel()
			if err == nil {
				r.mu.Lock()
				rec, e := r.store.load(id)
				if e == nil {
					rec.Result.State = "failed"
					rec.Result.ExitCode = 4
					rec.Result.FailureKind = FailInfra
					for i := range rec.Messages {
						if rec.Messages[i].State != Delivered {
							rec.Messages[i].State = NotDelivered
						}
					}
					e = r.store.save(id, rec)
				}
				r.mu.Unlock()
				if e == nil {
					break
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
	r.mu.Lock()
	r.recovering = false
	r.mu.Unlock()
}
func (r *Runtime) Drain(ctx context.Context) error {
	r.mu.Lock()
	r.draining = true
	if r.loginStop != nil {
		r.loginStop()
	}
	if r.checkCancel != nil {
		r.checkCancel()
	}
	for _, a := range r.active {
		a.cancel()
	}
	r.mu.Unlock()
	done := make(chan struct{})
	go func() { r.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
