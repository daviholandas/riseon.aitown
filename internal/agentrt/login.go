package agentrt

import (
	"context"
	"time"
)

func (r *Runtime) startLogins() {
	ctx, cancel := context.WithCancel(context.Background())
	r.loginStop = cancel
	for cli := range r.cfg.Hosts {
		cli := cli
		go func() {
			r.refreshLogin(ctx, cli)
			ticker := time.NewTicker(time.Minute)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					r.refreshLogin(ctx, cli)
				}
			}
		}()
	}
}
func (r *Runtime) refreshLogin(parent context.Context, cli CLI) {
	h := r.cfg.Hosts[cli]
	if h == nil || r.cfg.Connectors[cli] == nil {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	login, err := h.Login(ctx)
	if parent.Err() != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.loginAvailable[cli] = err == nil
	if err == nil {
		r.logins[cli] = login
	}
}
