package bright

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type composeService struct {
	Image       string
	Build       any
	Environment map[string]any
	Volumes     []string
	EnvFile     []struct {
		Path string `yaml:"path"`
	} `yaml:"env_file"`
	Networks      yaml.Node
	NetworkMode   string `yaml:"network_mode"`
	Ports         []any
	MemLimit      string  `yaml:"mem_limit"`
	MemSwapLimit  string  `yaml:"memswap_limit"`
	CPUs          float64 `yaml:"cpus"`
	PidsLimit     int     `yaml:"pids_limit"`
	Privileged    bool
	ReadOnly      bool     `yaml:"read_only"`
	CapDrop       []string `yaml:"cap_drop"`
	SecurityOpt   []string `yaml:"security_opt"`
	Tmpfs         []string
	Healthcheck   map[string]any
	DependsOn     yaml.Node `yaml:"depends_on"`
	ContainerName string    `yaml:"container_name"`
}

type composeFile struct {
	Networks map[string]struct{ Internal bool }
	Services map[string]composeService
}

// appendOnlyFields are the Compose keys an overlay adds to instead of replacing.
var appendOnlyFields = []string{"volumes", "ports", "env_file", "cap_drop", "security_opt", "tmpfs", "depends_on"}

func sequence(v any) []any {
	if items, ok := v.([]any); ok {
		return items
	}
	if v == nil {
		return nil
	}
	return []any{v}
}

// envDefault reads a Compose default written as ${NAME:-default}; a plain value is returned unchanged. The test
// reads the YAML without Compose interpolation, so the defaults the node falls back to are what it checks.
func envDefault(v any) string {
	value := fmt.Sprint(v)
	if strings.HasPrefix(value, "${") && strings.HasSuffix(value, "}") {
		if _, def, ok := strings.Cut(value[2:len(value)-1], ":-"); ok {
			return def
		}
	}
	return value
}

// volumeTarget is the container path a mount lands on: two mounts with the same target are the same mount.
func volumeTarget(v any) string {
	parts := strings.Split(fmt.Sprint(v), ":")
	if len(parts) >= 2 {
		return parts[1]
	}
	return parts[0]
}

func environmentMap(v any) map[string]any {
	out := map[string]any{}
	switch typed := v.(type) {
	case map[string]any:
		for key, value := range typed {
			out[key] = value
		}
	case []any:
		for _, item := range typed {
			key, value, _ := strings.Cut(fmt.Sprint(item), "=")
			out[key] = value
		}
	}
	return out
}

// mergeServices merges Compose files the way Compose does for the fields that decide the security boundaries: an
// overlay that omits volumes, ports, capabilities or the privileged flag must not erase what the base file declared.
func mergeServices(base, overlay map[string]any) map[string]any {
	merged := map[string]any{}
	for key, value := range base {
		merged[key] = value
	}
	for key, value := range overlay {
		if !slices.Contains(appendOnlyFields, key) {
			merged[key] = value
			continue
		}
		kept := []any{}
		for _, item := range sequence(merged[key]) {
			replaced := false
			for _, added := range sequence(value) {
				if key == "volumes" && volumeTarget(item) == volumeTarget(added) {
					replaced = true
				}
				if key != "volumes" && fmt.Sprint(item) == fmt.Sprint(added) {
					replaced = true
				}
			}
			if !replaced {
				kept = append(kept, item)
			}
		}
		merged[key] = append(kept, sequence(value)...)
	}
	if _, ok := overlay["environment"]; ok {
		merged["environment"] = environmentMap(environmentMap(base["environment"]))
		for key, value := range environmentMap(overlay["environment"]) {
			merged["environment"].(map[string]any)[key] = value
		}
	}
	return merged
}

func loadCompose(t *testing.T, files ...string) composeFile {
	t.Helper()
	services := map[string]any{}
	networks := map[string]any{}
	for _, file := range files {
		raw, err := os.ReadFile("../../nodes/bright/" + file)
		if err != nil {
			t.Fatal(err)
		}
		var layer struct {
			Networks map[string]any
			Services map[string]map[string]any
		}
		if err := yaml.Unmarshal(raw, &layer); err != nil {
			t.Fatal(err)
		}
		for name, service := range layer.Services {
			base, _ := services[name].(map[string]any)
			for i, volume := range sequence(service["volumes"]) {
				if long, ok := volume.(map[string]any); ok { // the long form, as "source:target"
					source := long["source"]
					if source == nil {
						source = long["type"]
					}
					sequence(service["volumes"])[i] = fmt.Sprintf("%v:%v", source, long["target"])
				}
			}
			services[name] = mergeServices(base, service)
		}
		for name, network := range layer.Networks {
			networks[name] = network
		}
	}
	raw, err := yaml.Marshal(map[string]any{"services": services, "networks": networks})
	if err != nil {
		t.Fatal(err)
	}
	var compose composeFile
	if err := yaml.Unmarshal(raw, &compose); err != nil {
		t.Fatal(err)
	}
	return compose
}

func decodeNetworks(t *testing.T, service composeService) []string {
	t.Helper()
	var networks []string
	if err := service.Networks.Decode(&networks); err != nil {
		var mapped map[string]any
		if mapErr := service.Networks.Decode(&mapped); mapErr != nil {
			t.Fatalf("networks of %s: %v", service.Image, err)
		}
		for name := range mapped {
			networks = append(networks, name)
		}
		slices.Sort(networks)
	}
	return networks
}

func TestComposeSecurityBoundaries(t *testing.T) {
	compose := loadCompose(t, "compose.yaml", "compose.factory.yaml")
	var lock struct {
		Images []struct{ Image, Digest string }
	}
	raw, err := os.ReadFile("../../security/images.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(raw, &lock); err != nil {
		t.Fatal(err)
	}
	locked := make(map[string]string, len(lock.Images))
	for _, entry := range lock.Images {
		locked[entry.Image] = entry.Digest
	}

	pins := regexp.MustCompile(`@(?:sha256:[a-f0-9]{64}|\$\{AITOWN_[A-Z_]+_DIGEST:\?[^}]+\})$`)
	// The playbook refuses to sync the toolchains while a sandbox runs and stops the broker during the sync, so the
	// node holds one or the other. That only stands while the playbook is the single caller of the sync.
	const syncService = "sandbox-toolchains-init"
	makefile, err := os.ReadFile("../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(makefile), "run --rm "+syncService) {
		t.Errorf("the Makefile runs %s without the playbook's check for running sandboxes", syncService)
	}
	totalMiB, syncMiB := 0, 0
	for name, svc := range compose.Services {
		limit, err := strconv.Atoi(strings.TrimSuffix(svc.MemLimit, "m"))
		if err != nil || limit <= 0 {
			t.Errorf("%s needs a memory limit in MiB", name)
		}
		if name == syncService {
			syncMiB = limit
		} else {
			totalMiB += limit
		}
		if !pins.MatchString(svc.Image) || svc.Build != nil {
			t.Errorf("%s must use a digest-pinned prebuilt image", name)
		}
		if image, digest, ok := strings.Cut(svc.Image, "@sha256:"); ok && locked[image] != "sha256:"+digest {
			t.Errorf("%s digest differs from security/images.lock.yaml", name)
		}
		if svc.Privileged {
			t.Errorf("%s must not use privileged mode", name)
		}
		for _, mount := range svc.Volumes {
			if strings.Contains(mount, "docker.sock") && name != "sandbox-broker" {
				t.Errorf("%s can reach the Docker socket", name)
			}
		}
	}

	// A 16 GiB node with 2 GiB of swap (ansible/roles/bright_ops) keeps 768 MiB free. The toolchain sync never
	// runs beside a sandbox and must fit in RAM on its own. A sandbox at its whole limit may overlap containers
	// at their caps (measured: about 1,400 MiB in use against 3,600 MiB of caps): the node's swap covers the
	// overlap, minus what the sandbox itself may take and the reserve.
	const nodeMiB, reserveMiB, swapMiB = 16384, 768, 2048
	brokerEnv := compose.Services["sandbox-broker"].Environment
	maxSandboxMemory, _ := strconv.Atoi(envDefault(brokerEnv["BROKER_MAX_MEMORY_MB"]))
	maxSandboxPool, _ := strconv.Atoi(envDefault(brokerEnv["BROKER_MAX_TOTAL_MEMORY_MB"]))
	maxSandboxSwap, _ := strconv.Atoi(envDefault(brokerEnv["BROKER_MAX_SWAP_MB"]))
	maxSandboxes, _ := strconv.Atoi(envDefault(brokerEnv["BROKER_MAX_CONCURRENT"]))
	if maxSandboxMemory <= 0 || maxSandboxes <= 0 || syncMiB > nodeMiB-reserveMiB {
		t.Errorf("Bright needs %d MiB free for the toolchain sync=%d MiB", reserveMiB, syncMiB)
	}
	// The factory stack runs one sandbox at a time with no pool. Only the agents overlay (compose.agents.yaml, the
	// plan of tasks/agents-plan.yml) sets a pool; there a single sandbox may take the whole pool, never more, and
	// tests/bright/agents_test.go checks the pool against the node memory.
	if maxSandboxes != 1 && maxSandboxPool == 0 {
		t.Errorf("BROKER_MAX_CONCURRENT=%d without a sandbox pool: the factory stack runs one sandbox at a time", maxSandboxes)
	}
	if maxSandboxPool > 0 && maxSandboxMemory > maxSandboxPool {
		t.Errorf("BROKER_MAX_MEMORY_MB=%d exceeds the pool BROKER_MAX_TOTAL_MEMORY_MB=%d", maxSandboxMemory, maxSandboxPool)
	}
	// The sandbox swap is explicit and never more than half of the node's swap, so one sandbox cannot fill it.
	if maxSandboxSwap <= 0 || maxSandboxSwap > swapMiB/2 {
		t.Errorf("BROKER_MAX_SWAP_MB=%d: the sandbox swap must be explicit and at most half of the node swap (%d MiB)", maxSandboxSwap, swapMiB/2)
	}
	if totalMiB+max(maxSandboxPool, syncMiB) > nodeMiB+swapMiB-maxSandboxSwap-reserveMiB {
		t.Errorf("Bright needs %d MiB free beyond the swap: service caps=%d MiB, plus the sandbox pool=%d MiB (+%d MiB swap) or the toolchain sync=%d MiB",
			reserveMiB, totalMiB, maxSandboxPool, maxSandboxSwap, syncMiB)
	}
	// A long run must end at the runner's deadline with its clear message, never because the sandbox TTL expired.
	runnerSrc, err := os.ReadFile("../../nodes/bright/images/hermes/dispatcher-runner.py")
	if err != nil {
		t.Fatal(err)
	}
	graceMatch := regexp.MustCompile(`(?m)^STOP_GRACE\s*=\s*(\d+)\s*$`).FindSubmatch(runnerSrc)
	if len(graceMatch) != 2 {
		t.Fatal("could not read STOP_GRACE from dispatcher-runner.py")
	}
	stopGrace, _ := strconv.Atoi(string(graceMatch[1]))
	runnerTimeoutValue, _ := compose.Services["hermes"].Environment["AITOWN_RUNNER_TIMEOUT"].(string)
	runnerTimeout, err := strconv.Atoi(runnerTimeoutValue)
	if err != nil || runnerTimeout <= 0 {
		t.Errorf("hermes must set AITOWN_RUNNER_TIMEOUT explicitly, got %q", runnerTimeoutValue)
	}
	ttlValue, _ := brokerEnv["BROKER_MAX_TTL_SECONDS"].(string)
	brokerTTL, err := strconv.Atoi(ttlValue)
	if err != nil || brokerTTL < runnerTimeout+stopGrace {
		t.Errorf("effective sandbox TTL (%q) must be at least AITOWN_RUNNER_TIMEOUT (%d) + STOP_GRACE (%d) = %d",
			ttlValue, runnerTimeout, stopGrace, runnerTimeout+stopGrace)
	}

	// The dispatcher: Caddy, its own egress proxy, and the dedicated notify gateway link only.
	dispatcher := compose.Services["dispatcher"]
	if dispatcherNetworks := decodeNetworks(t, dispatcher); !slices.Equal(dispatcherNetworks, []string{"dispatcher-web", "dispatcher-egress", "dispatcher-notify"}) {
		t.Errorf("dispatcher must be on its Caddy, egress proxy and notify links only: %v", dispatcherNetworks)
	} else {
		for _, name := range dispatcherNetworks {
			if !compose.Networks[name].Internal {
				t.Errorf("dispatcher network %s allows direct egress", name)
			}
		}
	}
	notifyGW, hasNotify := compose.Services["notify-gateway"]
	if !hasNotify {
		t.Fatal("missing notify-gateway service")
	}
	notifyNetworks := decodeNetworks(t, notifyGW)
	if !slices.Equal(notifyNetworks, []string{"dispatcher-notify", "dispatcher-uplink"}) {
		t.Errorf("notify-gateway must be on dispatcher-notify and dispatcher-uplink only: %v", notifyNetworks)
	}
	if !compose.Networks["dispatcher-notify"].Internal {
		t.Error("dispatcher-notify must be internal: true")
	}
	if notifyGW.MemLimit != "64m" {
		t.Errorf("notify-gateway mem_limit = %q, want 64m", notifyGW.MemLimit)
	}
	if !strings.Contains(notifyGW.Image, "/aitown-credential-gateway@") {
		t.Errorf("notify-gateway must reuse the signed credential-gateway image, got %q", notifyGW.Image)
	}
	for _, file := range notifyGW.EnvFile {
		if file.Path != "./notify-gateway/.env" {
			t.Errorf("unexpected notify-gateway env file %s", file.Path)
		}
	}
	// dispatcher and notify-gateway must share no network with the main credential gateway or Hermes.
	gatewayNetworks := decodeNetworks(t, compose.Services["credential-gateway"])
	hermesNetworks := decodeNetworks(t, compose.Services["hermes"])
	for _, isolated := range []struct {
		name string
		nets []string
	}{
		{"dispatcher", decodeNetworks(t, dispatcher)},
		{"notify-gateway", notifyNetworks},
	} {
		for _, net := range isolated.nets {
			if slices.Contains(gatewayNetworks, net) {
				t.Errorf("%s shares network %s with credential-gateway", isolated.name, net)
			}
			if slices.Contains(hermesNetworks, net) {
				t.Errorf("%s shares network %s with hermes", isolated.name, net)
			}
		}
	}
	for svcName, svc := range compose.Services {
		if svcName == "dispatcher" || svcName == "notify-gateway" || svc.NetworkMode != "" {
			continue
		}
		if slices.Contains(decodeNetworks(t, svc), "dispatcher-notify") {
			t.Errorf("%s must not join dispatcher-notify", svcName)
		}
	}
	for _, mount := range dispatcher.Volumes {
		if volumeTarget(mount) == "/srv/dashboard" {
			t.Error("the dashboard front-end must come from the dispatcher image, not from a mount")
		}
	}
	for _, file := range dispatcher.EnvFile {
		if file.Path != "./dispatcher/.env" {
			t.Errorf("unexpected dispatcher env file %s", file.Path)
		}
	}

	// Hermes: gateway and allowlisted proxy only. No Caddy link (there is no Hermes site), no dashboard password,
	// and the dispatcher runner enabled.
	hermes := compose.Services["hermes"]
	networks := decodeNetworks(t, hermes)
	if hermes.NetworkMode != "" || !slices.Equal(networks, []string{"hermes-net"}) {
		t.Fatalf("Hermes must be on hermes-net only, got %v (network_mode %q)", networks, hermes.NetworkMode)
	}
	for _, name := range networks {
		if !compose.Networks[name].Internal {
			t.Errorf("Hermes network %s allows direct egress", name)
		}
	}
	for _, file := range hermes.EnvFile {
		if file.Path != "./hermes/credential-gateway.env" {
			t.Errorf("unexpected Hermes env file %s", file.Path)
		}
	}
	for key := range hermes.Environment {
		if strings.HasSuffix(key, "_API_KEY") || strings.HasSuffix(key, "_TOKEN") || strings.HasPrefix(key, "HERMES_DASHBOARD") {
			t.Errorf("credential or dashboard setting %s in Hermes Compose environment", key)
		}
	}
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY"} {
		if hermes.Environment[key] != "http://aitown-hermes-egress-proxy:3128" {
			t.Errorf("%s must point to the allowlisted Hermes proxy", key)
		}
	}
	if hermes.Environment["AITOWN_DISPATCH_RUNNER"] != "1" {
		t.Error("Hermes must start the dispatcher runner (AITOWN_DISPATCH_RUNNER=1)")
	}

	if !compose.Networks["sandbox-net"].Internal || compose.Services["sandbox-broker"].Environment["BROKER_RUNTIME"] != "runsc" {
		t.Fatal("workers must use the isolated runsc sandbox")
	}
	for _, name := range []string{"credential-gateway", "notify-gateway", "hermes-egress-proxy", "sandbox-egress-proxy", "dispatcher", "dispatcher-egress-proxy", "metrics-query"} {
		svc, exists := compose.Services[name]
		if !exists || len(svc.Ports) != 0 || !svc.ReadOnly || !slices.Contains(svc.CapDrop, "ALL") {
			t.Errorf("%s must have a read-only root and no published ports or capabilities", name)
		}
	}
	for _, name := range []string{"hermes", "sandbox-broker"} {
		if !slices.Contains(compose.Services[name].CapDrop, "ALL") {
			t.Errorf("%s must drop every capability", name)
		}
	}

	// The read-only metrics route lives in the host network (VictoriaMetrics is on the host loopback); the firewall,
	// not Compose, keeps it away from the Tailnet and the public address.
	if mode := compose.Services["metrics-query"].NetworkMode; mode != "host" {
		t.Errorf("metrics-query must reach the host loopback VictoriaMetrics, got network_mode %q", mode)
	}

	// Caddy is the only service with a published port, and only on the Tailnet address of the node.
	caddy := compose.Services["caddy"]
	if len(caddy.Ports) != 1 || !strings.HasPrefix(fmt.Sprint(caddy.Ports[0]), "${BRIGHT_TAILNET_IP") {
		t.Errorf("caddy must publish 443 on the Tailnet address only: %v", caddy.Ports)
	}
	if !slices.Contains(caddy.CapDrop, "ALL") {
		t.Error("caddy must drop every capability")
	}
}

// Phase 1 (the private network, metrics and backup) starts without any image of ours or any LLM or Telegram credential.
func TestPhaseOneNeedsNoFactoryVariable(t *testing.T) {
	raw, err := os.ReadFile("../../nodes/bright/compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	allowed := []string{"BRIGHT_PUBLIC_IP", "BRIGHT_TAILNET_IP", "INTERNAL_DOMAIN", "CLOUDFLARE_DNS_API_TOKEN", "METRICS_INGEST_TOKEN"}
	for _, m := range regexp.MustCompile(`\$\{([A-Z_][A-Z0-9_]*)`).FindAllStringSubmatch(string(raw), -1) {
		if !slices.Contains(allowed, m[1]) {
			t.Errorf("phase 1 compose file requires ${%s}", m[1])
		}
	}
}
