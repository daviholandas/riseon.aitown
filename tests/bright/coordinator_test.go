package bright

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestCoordinatorPlugin(t *testing.T) {
	cmd := exec.Command("python3", "../../factory/coordinator/test_plugin.py")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("coordinator plugin tests: %v\n%s", err, out)
	}
}

func TestCoordinatorComposeIsolation(t *testing.T) {
	c := loadCompose(t, "compose.yaml", "compose.factory.yaml", "compose.telegram.yaml", "compose.agents.yaml", "compose.coordinator.yaml")
	for name, svc := range c.Services {
		mounts := agentMounts(svc)
		source, has := mounts["/run/aitown-coordinator"]
		switch name {
		case "dispatcher", "hermes":
			if !has || source != "./coordinator" {
				t.Errorf("%s missing coordinator socket: %v", name, mounts)
			}
		default:
			if has {
				t.Errorf("%s can reach coordinator", name)
			}
		}
		for key := range svc.Environment {
			if strings.Contains(key, "COORDINATOR_KEY") {
				t.Errorf("%s receives a coordinator key in env", name)
			}
		}
	}
	hermes := c.Services["hermes"]
	found := false
	for _, mount := range hermes.Volumes {
		if mount == "./coordinator:/run/aitown-coordinator:ro" {
			found = true
		}
	}
	if !found || hermes.Environment["AITOWN_COORDINATOR_ENABLED"] != "1" {
		t.Fatal("interactive gateway must mount the socket read-only and enable the plugin")
	}
	if c.Services["dispatcher"].Environment["DISPATCHER_COORDINATOR_SOCKET"] != "/run/aitown-coordinator/coordinator.sock" {
		t.Fatal("dispatcher socket not configured")
	}
}

func TestCoordinatorInstallerContracts(t *testing.T) {
	files := map[string][]string{
		"../../nodes/bright/ansible/playbook.yml":                   {"bright_coordinator_enabled requires bright_factory_enabled, bright_agents_enabled and bright_telegram_commands_enabled", "compose.coordinator.yaml"},
		"../../nodes/bright/ansible/tasks/factory.yml":              {"coordinator/caller-key", "openssl rand -hex 32", "Remove the coordinator socket and key"},
		"../../nodes/bright/ansible/tasks/factory-disable.yml":      {"compose.coordinator.yaml, telegram, coordinator"},
		"../../nodes/bright/tests/vm/factory.sh":                    {"check_factory_coordinator", "coordinator second run", "coordinator/caller-key"},
		"../../ansible/roles/bright_ops/files/aitown-bright-backup": {"hermes-home dispatcher-state"},
		"../../nodes/bright/images/hermes/Dockerfile":               {"chmod 0755 /opt/hermes-agent/plugins/aitown-telegram /opt/hermes-agent/plugins/aitown-coordinator /opt/aitown/factory/coordinator"},
	}
	for path, needles := range files {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, needle := range needles {
			if !strings.Contains(string(raw), needle) {
				t.Errorf("%s lacks %q", path, needle)
			}
		}
	}
}
