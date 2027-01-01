package main

import (
	"context"
	"net"
	"path/filepath"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

func TestHostWiring(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	t.Setenv("AITOWN_AGENT_CLAUDE_SOCKET", path)
	t.Setenv("AITOWN_AGENT_CODEX_SOCKET", filepath.Join(t.TempDir(), "missing"))
	sandboxes, _, hosts := dependencies()
	if sandboxes == nil {
		t.Fatal("no sandboxes: the runtime would refuse every run")
	}
	if hosts[agentrt.Claude] == nil || hosts[agentrt.Codex] == nil {
		t.Fatalf("hosts: %v", hosts)
	}
	if _, err := hosts[agentrt.Codex].Login(context.Background()); err == nil {
		t.Fatal("missing socket reported available")
	}
}
