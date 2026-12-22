package housekeeper

import (
	"context"
	"strings"
	"testing"
)

func TestValidateOpsArgs(t *testing.T) {
	for _, ok := range [][]string{
		{"restart-hermes"}, {"restart-service", "caddy"}, {"sandbox-prune"}, {"apply-plan"}, {"apply"},
		{"kanban-switch", "factory"}, {"kanban-action", "factory", "t_1", "unblock"},
		{"kanban-action", "factory", "t_1", "approve_gate", "b2s="},
	} {
		if err := ValidateOpsArgs(ok); err != nil {
			t.Errorf("expected %q valid, got %v", ok, err)
		}
	}
	for _, bad := range [][]string{
		nil, {"docker"}, {"apply", "--force"}, {"restart-service", "headscale"}, {"restart-service", "caddy;id"},
		{"kanban-switch", "../x"}, {"kanban-action", "factory", "t_1", "delete"},
		{"kanban-action", "factory", "t 1", "unblock"}, {"kanban-action", "factory", "t_1", "unblock", "$(id)"},
		{"kanban-action", "factory", "t_1", "unblock", strings.Repeat("A", 2900)},
	} {
		if err := ValidateOpsArgs(bad); err == nil {
			t.Errorf("expected %q rejected", bad)
		}
	}
}

func TestOpsQueryRoundTrip(t *testing.T) {
	sock := startFakeInspectSocket(t, func(cmd string) string {
		switch cmd {
		case "restart-service caddy":
			return `{"status":"ok","action":"restart-service"}`
		case "sandbox-prune":
			return `{"status":"error","detail":"boom"}`
		case "apply":
			return "error: another apply is already running\n"
		default:
			return ""
		}
	})
	ctx := context.Background()
	out, err := OpsQuery(ctx, sock, []string{"restart-service", "caddy"})
	if err != nil || !strings.Contains(out, `"status":"ok"`) {
		t.Fatalf("unexpected ops result %q err=%v", out, err)
	}
	for _, args := range [][]string{{"sandbox-prune"}, {"apply"}, {"restart-hermes"}} {
		if _, err := OpsQuery(ctx, sock, args); err == nil {
			t.Errorf("expected %q to fail", args)
		}
	}
	if got := ResolveOpsSockPath(func(string) string { return "" }); got != DefaultOpsSockPath {
		t.Fatalf("unexpected default ops socket %q", got)
	}
}
