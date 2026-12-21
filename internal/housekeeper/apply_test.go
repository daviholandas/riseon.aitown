package housekeeper

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func startFakeApplySocket(t *testing.T, handler func(cmd string) string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "hk-apply-sock-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "apply.sock")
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
				_, _ = io.WriteString(c, handler(strings.TrimSpace(line)))
			}(conn)
		}
	}()
	return sock
}

func TestClassifyApplyFiles(t *testing.T) {
	t.Run("tier A factory runtime", func(t *testing.T) {
		c := ClassifyApplyFiles([]string{"factory/sandbox/__init__.py", "factory/plugin/boards.py"})
		if !c.FactoryChanged || c.HubOpsChanged || len(c.BlockedFiles) != 0 || len(c.HubConfigServices) != 0 {
			t.Fatalf("unexpected classification: %+v", c)
		}
	})

	t.Run("tier 0 tests evals omp overlay and docs do not trigger restarts", func(t *testing.T) {
		c := ClassifyApplyFiles([]string{
			"factory/tests/test_docker_gvisor_sandbox.py",
			"factory/evals/live.py",
			"factory/config/housekeeper-omp.yaml",
			"docs/en/runbooks/housekeeper.md",
			"README.md",
		})
		if c.FactoryChanged || c.HubOpsChanged || len(c.BlockedFiles) != 0 || len(c.SyncOnlyFiles) != 5 {
			t.Fatalf("unexpected tier 0 classification: %+v", c)
		}
	})

	t.Run("tier B bind-mounted hub configs", func(t *testing.T) {
		c := ClassifyApplyFiles([]string{
			"hub/sandbox/egress-allowlist.yaml",
			"hub/credential-gateway/routes.yaml",
			"hub/caddy/Caddyfile",
		})
		want := []string{"caddy", "credential-gateway", "sandbox-egress-proxy"}
		if !slices.Equal(c.HubConfigServices, want) || len(c.BlockedFiles) != 0 || c.FactoryChanged || c.HubOpsChanged {
			t.Fatalf("unexpected tier B classification: got=%+v want=%v", c, want)
		}
	})

	t.Run("tier C hub ops cli and skills", func(t *testing.T) {
		c := ClassifyApplyFiles([]string{
			"cmd/aitown/housekeeper_ops.go",
			"internal/housekeeper/apply.go",
			"skills/housekeeper/factory-triage/SKILL.md",
			"ansible/roles/hub_ops/files/aitown-hk-apply",
		})
		if !c.HubOpsChanged || c.FactoryChanged || len(c.BlockedFiles) != 0 {
			t.Fatalf("unexpected tier C classification: %+v", c)
		}
	})

	t.Run("tier D mixed with tier A fails closed", func(t *testing.T) {
		c := ClassifyApplyFiles([]string{
			"factory/sandbox/__init__.py",
			"internal/sandboxbroker/policy.go",
			"hub/compose.yaml",
			"spoke/clusters/main/root-application.yaml",
			"hub/unknown/file.yaml",
			"mystery/path.txt",
		})
		if !c.FactoryChanged || len(c.BlockedFiles) != 5 || len(c.BlockedReasons) < 4 {
			t.Fatalf("expected fail-closed Tier D classification, got %+v", c)
		}
	})
}

func TestApplyQuerySocketRoundTrip(t *testing.T) {
	sock := startFakeApplySocket(t, func(cmd string) string {
		switch cmd {
		case "plan":
			b, _ := json.Marshal(ApplyPlan{
				Status:          "planned",
				CurrentRevision: "479f285983cc56ebbf6e0658f7703e3afe04951d",
				TargetRevision:  "32559fce4227c4f78f3c79ad98c6ee625bb3c8b6",
				ChangedFiles:    []string{"factory/sandbox/__init__.py"},
				FactoryChanged:  true,
				ActionsPlanned:  []string{"sync /opt/aitown", "recreate hermes-bootstrap and hermes"},
				Detail:          "Ready to apply",
			})
			return string(b)
		case "apply":
			b, _ := json.Marshal(ApplyPlan{
				Status:          "applied",
				CurrentRevision: "479f285983cc56ebbf6e0658f7703e3afe04951d",
				TargetRevision:  "32559fce4227c4f78f3c79ad98c6ee625bb3c8b6",
				HealthOK:        true,
				ActionsExecuted: []string{"synced", "recreated hermes"},
				Detail:          "Applied",
			})
			return string(b)
		default:
			return "error: unsupported apply command\n"
		}
	})

	ctx := context.Background()
	if _, err := ApplyQuery(ctx, sock, "apply --force"); err == nil {
		t.Fatal("expected arbitrary args rejected client-side")
	}
	if _, err := ApplyQuery(ctx, sock, "delete"); err == nil {
		t.Fatal("expected invalid action rejected client-side")
	}
	plan, err := ApplyQuery(ctx, sock, "plan")
	if err != nil || plan.Status != "planned" || !plan.FactoryChanged {
		t.Fatalf("unexpected plan: %+v err=%v", plan, err)
	}
	applied, err := ApplyQuery(ctx, sock, "apply")
	if err != nil || applied.Status != "applied" || !applied.HealthOK {
		t.Fatalf("unexpected applied: %+v err=%v", applied, err)
	}
	text := FormatApplyReportText(applied)
	if !strings.Contains(text, "status: applied") || !strings.Contains(text, "Health OK: true") {
		t.Fatalf("unexpected formatted report:\n%s", text)
	}
}
