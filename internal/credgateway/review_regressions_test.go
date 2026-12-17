package credgateway

import (
	"context"
	"net/http"
	"testing"
)

func TestCancelledCallerDoesNotPoisonOtherImportsOrCatalog(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := h.app.token(ctx, "acme", "widget"); err == nil {
		t.Fatal("cancelled authorization succeeded")
	}
	if err := h.app.backoffError(); err != nil {
		t.Fatal("caller cancellation caused a global outage backoff")
	}
	h.app.integration(ctx, true)
	if h.app.snap != nil {
		t.Fatal("caller cancellation was cached as an integration outage")
	}
	if rec := h.importRepo("acme", "widget"); rec.Code != http.StatusOK {
		t.Fatalf("independent caller was blocked: %d", rec.Code)
	}
}

func TestBusyRetiredSlotIsRevokedByItsLockHolder(t *testing.T) {
	h := newImportHarness(t, noopUpstream, migrationEnv(), "203.0.113.7", nil)
	if rec := h.importRepo("acme", "widget"); rec.Code != http.StatusOK {
		t.Fatalf("initial import: %d", rec.Code)
	}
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
