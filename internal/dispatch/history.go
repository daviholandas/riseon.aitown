package dispatch

import (
	"context"

	"github.com/daviholandas/riseon.aitown/internal/store"
)

// Who changes something and from where, as the history keeps it (store.Event).
const (
	actorOwner   = "owner"
	actorFactory = "factory"

	sourceDashboard = "dashboard"
	sourceTelegram  = "telegram"
	sourceGitHub    = "github"
	sourceFactory   = "factory"
)

type origin struct{ actor, source string }

type originKey struct{}

// withOrigin marks what a request does as done by someone. Without it the factory did it.
func withOrigin(ctx context.Context, actor, source string) context.Context {
	return context.WithValue(ctx, originKey{}, origin{actor, source})
}

func originOf(ctx context.Context) origin {
	if o, ok := ctx.Value(originKey{}).(origin); ok {
		return o
	}
	return origin{actorFactory, sourceFactory}
}

// tellLocked adds an event to the history with the next save, which writes it together with the change it tells. The
// actor and the source come from the context when the event does not name them. Callers hold s.mu and save after it.
func (s *Service) tellLocked(ctx context.Context, e store.Event) {
	o := originOf(ctx)
	if e.Actor == "" {
		e.Actor = o.actor
	}
	if e.Source == "" {
		e.Source = o.source
	}
	if e.At.IsZero() {
		e.At = utcNow()
	}
	e.Reason = sanitizeTraceText(e.Reason, 4000)
	s.state.events = append(s.state.events, e)
}
