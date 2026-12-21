package housekeeper

import (
	"bufio"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func startFakeInspectSocket(t *testing.T, handler func(cmd string) string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "hk-sock-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "inspect.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				line, _ := bufio.NewReader(c).ReadString('\n')
				resp := handler(strings.TrimSpace(line))
				_, _ = io.WriteString(c, resp)
			}(conn)
		}
	}()
	return sock
}

func TestInspectValidators(t *testing.T) {
	for _, ok := range []string{"aitown-hermes", "aitown-caddy", "aitown-sandbox-broker"} {
		if err := ValidateContainerName(ok); err != nil {
			t.Errorf("expected %q valid, got %v", ok, err)
		}
	}
	for _, bad := range []string{"", "hermes", "aitown-Hermes", "aitown-a;id", "../x", "nginx"} {
		if err := ValidateContainerName(bad); err == nil {
			t.Errorf("expected %q rejected", bad)
		}
	}
	if n, err := ValidateLogLines(0); err != nil || n != 80 {
		t.Fatalf("expected default 80, got %d err=%v", n, err)
	}
	if _, err := ValidateLogLines(201); err == nil {
		t.Fatal("expected 201 rejected")
	}
	if _, err := ValidateLogLines(-1); err == nil {
		t.Fatal("expected -1 rejected")
	}
}

func TestInspectLocalClientRoundTrip(t *testing.T) {
	fakeTok := "111222333:" + strings.Repeat("x", 24)
	sock := startFakeInspectSocket(t, func(cmd string) string {
		switch cmd {
		case "ps":
			return "aitown-caddy\trunning\tUp 1h\naitown-hermes\texited\tExited (1)\n"
		case "health":
			return "docker-engine=true\ngvisor-runsc=true\ntailscale=true\nhub-compose=false\n"
		case "spoke-health":
			return "spoke-tailscale=true\nspoke-forgejo=true\nspoke-argocd=true\nspoke-grafana=false\n"
		case "defects":
			return `[{"id":"t_1","status":"triage","priority":1,"title":"DF — x","created_at":10}]`
		case "defects all":
			return `[{"id":"t_1","status":"done","priority":1,"title":"DF — x","created_at":10}]`
		case "defect t_1":
			return `[{"id":"t_1","status":"triage","priority":1,"title":"DF — x","created_at":10}]` + "\n---COMMENTS---\n" + `[{"author":"eng","body":"boom","created_at":11}]`
		case "logs aitown-hermes 50":
			return "line1\ntoken=" + fakeTok + "\n"
		default:
			return "error: unsupported inspect command\n"
		}
	})

	ctx := context.Background()
	if _, err := InspectQuery(ctx, sock, "ps\nrm -rf /"); err == nil {
		t.Fatal("expected newline injection rejected")
	}
	if _, err := InspectQuery(ctx, sock, "exec aitown-hermes sh"); err == nil {
		t.Fatal("expected error response propagated")
	}

	cts, err := FetchLocalContainers(ctx, sock)
	if err != nil || len(cts) != 2 || cts[1].Name != "aitown-hermes" || cts[1].State != "exited" {
		t.Fatalf("unexpected containers: %+v err=%v", cts, err)
	}

	rep, err := FetchLocalStatus(ctx, sock, "all")
	if err != nil || rep.Healthy || len(rep.Probes) != 8 {
		t.Fatalf("expected degraded 8-probe report, got %+v err=%v", rep, err)
	}
	spokeRep, err := FetchLocalStatus(ctx, sock, "spoke")
	if err != nil || spokeRep.Healthy || len(spokeRep.Probes) != 4 {
		t.Fatalf("expected degraded 4-probe spoke report, got %+v err=%v", spokeRep, err)
	}

	defs, err := FetchLocalDefects(ctx, sock, false)
	if err != nil || len(defs) != 1 || defs[0].Status != "triage" {
		t.Fatalf("unexpected defects: %+v err=%v", defs, err)
	}
	allDefs, err := FetchLocalDefects(ctx, sock, true)
	if err != nil || len(allDefs) != 1 || allDefs[0].Status != "done" {
		t.Fatalf("unexpected all defects: %+v err=%v", allDefs, err)
	}
	d, err := FetchLocalDefect(ctx, sock, "t_1")
	if err != nil || d.ID != "t_1" || len(d.Comments) != 1 {
		t.Fatalf("unexpected single defect: %+v err=%v", d, err)
	}
	logs, err := FetchLocalLogs(ctx, sock, "aitown-hermes", 50)
	if err != nil || !strings.Contains(logs, "line1") || strings.Contains(logs, fakeTok) {
		t.Fatalf("expected redacted logs, got %q err=%v", logs, err)
	}
	if _, err := FetchLocalLogs(ctx, sock, "bad-name", 10); err == nil {
		t.Fatal("expected invalid container name rejected")
	}
}
