package credgateway

import (
	"context"
	"testing"
)

func TestCancelledCallerDoesNotPoisonOtherRepositoryRequests(t *testing.T) {
	h := newGitHubAppHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := h.app.token(ctx, "acme", "widget"); err == nil {
		t.Fatal("cancelled authorization succeeded")
	}
	if err := h.app.backoffError(); err != nil {
		t.Fatal("caller cancellation caused a global outage backoff")
	}
	h.mustToken(t, "acme", "widget")
}

func TestBusyRetiredSlotIsRevokedByItsLockHolder(t *testing.T) {
	h := newGitHubAppHarness(t)
	h.mustToken(t, "acme", "widget")
	slot := h.app.slots["acme/widget"]
	slot.mu.Lock()
	token := slot.token
	h.app.dropToken(context.Background(), "acme/widget")
	if !slot.dead.Load() || !h.app.finishTokenSlot(context.Background(), slot) {
		t.Fatal("busy retired slot was not finalized")
	}
	for _, revoked := range h.github.revokes() {
		if revoked == token {
			return
		}
	}
	t.Fatal("cached token survived retirement after its lock holder finished")
}
