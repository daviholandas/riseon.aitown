package bright

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/daviholandas/riseon.aitown/internal/agenthost"
	"github.com/daviholandas/riseon.aitown/internal/provision"
)

var agentNames = []string{"claude", "codex", "omp", "agy"}

// The signed egress proxy image the per-CLI proxies reuse, and the credential gateway image the omp gateway reuses.
const (
	egressProxyImageVar = "AITOWN_SANDBOX_EGRESS_PROXY_DIGEST"
	gatewayImageVar     = "AITOWN_CREDENTIAL_GATEWAY_DIGEST"
)

func agentVolumeSource(mount string) string {
	return strings.Split(mount, ":")[0]
}

// agentMounts maps the container path of every mount to its volume or bind source.
func agentMounts(svc composeService) map[string]string {
	out := map[string]string{}
	for _, mount := range svc.Volumes {
		out[volumeTarget(mount)] = agentVolumeSource(mount)
	}
	return out
}

func readAgentEnvExample(t *testing.T) map[string]string {
	t.Helper()
	raw, err := os.ReadFile("../../nodes/bright/.env.example")
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for line := range strings.SplitSeq(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if ok {
			env[key] = value
		}
	}
	return env
}

var agentEnvRef = regexp.MustCompile(`^\$\{([A-Z0-9_]+)(?::[-?][^}]*)?\}(.*)$`)

// resolveAgentEnv resolves a Compose variable from .env.example. A required variable (${NAME:?}) must be set
// there; an optional one (${NAME:-default}) falls back to its default.
func resolveAgentEnv(t *testing.T, env map[string]string, raw string) string {
	t.Helper()
	m := agentEnvRef.FindStringSubmatch(raw)
	if m == nil {
		return raw
	}
	if value, ok := env[m[1]]; ok {
		return value + m[2]
	}
	if strings.Contains(raw, ":-") {
		return envDefault(raw) + m[2]
	}
	t.Fatalf("variable %s required by the agents Compose overlay is not in nodes/bright/.env.example", m[1])
	return ""
}

// resolveAgentMemoryMB resolves a mem_limit such as ${AITOWN_AGENT_CLAUDE_MEMORY_MB:?set ...}m to its MiB value.
func resolveAgentMemoryMB(t *testing.T, env map[string]string, raw string) int {
	t.Helper()
	value := strings.TrimSuffix(resolveAgentEnv(t, env, raw), "m")
	mib, err := strconv.Atoi(value)
	if err != nil || mib <= 0 {
		t.Fatalf("mem_limit %q does not resolve to a MiB value, got %q", raw, value)
	}
	return mib
}

// The isolation rules of ADR-0016 and docs/v2/agent-runtime.md, proved on the merged Compose stack.
func TestAgentsComposeIsolation(t *testing.T) {
	compose := loadCompose(t, "compose.yaml", "compose.factory.yaml", "compose.agents.yaml")

	// Every agent service: read-only root, all capabilities dropped, no privilege gain, bounds and a healthcheck.
	agentServices := []string{"agent-runtime", "agent-claude", "agent-claude-egress", "agent-codex", "agent-codex-egress", "agent-agy", "agent-agy-egress", "agent-omp", "agent-omp-gateway"}
	pins := regexp.MustCompile(`@(?:sha256:[a-f0-9]{64}|\$\{AITOWN_[A-Z_]+_DIGEST:\?[^}]+\})$`)
	for _, name := range agentServices {
		svc, ok := compose.Services[name]
		if !ok {
			t.Fatalf("missing agent service %s", name)
		}
		if !svc.ReadOnly || !slices.Contains(svc.CapDrop, "ALL") || !slices.Contains(svc.SecurityOpt, "no-new-privileges:true") {
			t.Errorf("%s must be read-only, drop ALL capabilities and set no-new-privileges", name)
		}
		if svc.PidsLimit <= 0 || svc.CPUs <= 0 || svc.MemLimit == "" || svc.MemSwapLimit == "" {
			t.Errorf("%s needs pids, CPU, memory and swap limits (pids=%d cpus=%v mem=%q swap=%q)", name, svc.PidsLimit, svc.CPUs, svc.MemLimit, svc.MemSwapLimit)
		}
		if len(svc.Healthcheck) == 0 {
			t.Errorf("%s needs a healthcheck", name)
		}
		if !pins.MatchString(svc.Image) || svc.Build != nil || svc.Privileged {
			t.Errorf("%s must use a digest-pinned prebuilt image and never privileged: %q", name, svc.Image)
		}
		if len(svc.Ports) != 0 {
			t.Errorf("%s must not publish a port: %v", name, svc.Ports)
		}
	}

	// The Docker socket (and every other host path) is a mount only the sandbox broker may have.
	for name, svc := range compose.Services {
		for _, mount := range svc.Volumes {
			if strings.Contains(mount, "docker.sock") && name != "sandbox-broker" {
				t.Errorf("%s can reach the Docker socket", name)
			}
		}
	}

	// agent-runtime: no network at all, the broker socket, its API socket, its state and one host socket per CLI.
	runtime := compose.Services["agent-runtime"]
	if runtime.NetworkMode != "none" {
		t.Errorf("agent-runtime must have network_mode none, got %q", runtime.NetworkMode)
	}
	runtimeMounts := agentMounts(runtime)
	for target, want := range map[string]string{
		"/run/sandbox-broker":           "broker-sock",
		"/run/agent-runtime":            "agent-runtime-api",
		"/var/lib/aitown/agent-runtime": "agent-runtime-state",
		"/run/agents/claude":            "agent-claude-sock",
		"/run/agents/codex":             "agent-codex-sock",
		"/run/agents/omp":               "agent-omp-sock",
		"/run/agents/agy":               "agent-agy-sock",
	} {
		if runtimeMounts[target] != want {
			t.Errorf("agent-runtime must mount %s at %s, got %q", want, target, runtimeMounts[target])
		}
	}
	for target, source := range runtimeMounts {
		if strings.HasSuffix(source, "-home") {
			t.Errorf("agent-runtime must have no login volume, but mounts %s at %s", source, target)
		}
	}
	// The runtime API socket is shared with the dispatcher and no other service.
	for name, svc := range compose.Services {
		_, hasMount := agentMounts(svc)["/run/agent-runtime"]
		usesVolume := false
		for _, mount := range svc.Volumes {
			if agentVolumeSource(mount) == "agent-runtime-api" {
				usesVolume = true
			}
		}
		if name == "agent-runtime" {
			continue
		}
		want := name == "dispatcher"
		if hasMount != want || usesVolume != want {
			t.Errorf("%s: agent-runtime-api mount=%v volume=%v, want %v (shared only with the dispatcher)", name, hasMount, usesVolume, want)
		}
	}

	// No agent container may reach another agent, the factory networks or the host.
	factoryNetworks := []string{"edge-net", "internal-net", "hermes-net", "sandbox-net", "dispatcher-web", "dispatcher-egress", "dispatcher-notify"}
	netMembers := map[string][]string{}
	for name, svc := range compose.Services {
		for _, net := range decodeNetworks(t, svc) {
			netMembers[net] = append(netMembers[net], name)
		}
	}
	for _, net := range factoryNetworks {
		for _, member := range netMembers[net] {
			if strings.HasPrefix(member, "agent-") || member == "omp-gateway" {
				t.Errorf("%s must not join the factory network %s", member, net)
			}
		}
	}

	// Each CLI: one internal network of its own, one egress proxy (or the omp gateway), one login volume (none for
	// omp), a work tmpfs of user 1000, and nothing else mounted.
	for _, cli := range agentNames {
		name := "agent-" + cli
		svc := compose.Services[name]
		net := "agent-" + cli + "-net"
		if got := decodeNetworks(t, svc); !slices.Equal(got, []string{net}) {
			t.Errorf("%s must join only %s, got %v", name, net, got)
		}
		if !compose.Networks[net].Internal {
			t.Errorf("%s must be internal: %v", net, compose.Networks[net])
		}
		if svc.NetworkMode != "" {
			t.Errorf("%s must not use network_mode %q", name, svc.NetworkMode)
		}
		// Exactly the socket volume, plus the login volume when the CLI has a login.
		mounts := agentMounts(svc)
		wantMounts := map[string]string{"/run/agent": "agent-" + cli + "-sock"}
		if cli != "omp" {
			wantMounts["/home/agent"] = "agent-" + cli + "-home"
		}
		if len(mounts) != len(wantMounts) {
			t.Errorf("%s mounts %v, want %v", name, mounts, wantMounts)
		}
		for target, source := range wantMounts {
			if mounts[target] != source {
				t.Errorf("%s must mount %s at %s, got %q", name, source, target, mounts[target])
			}
		}
		workTmpfs := false
		for _, tmp := range svc.Tmpfs {
			if strings.HasPrefix(tmp, "/run/agent/work:") && strings.Contains(tmp, "uid=1000") && strings.Contains(tmp, "gid=1000") {
				workTmpfs = true
			}
		}
		if !workTmpfs {
			t.Errorf("%s needs a tmpfs work root of user 1000 at /run/agent/work: %v", name, svc.Tmpfs)
		}

		// The login volume of a CLI is mounted by that CLI alone.
		if cli != "omp" {
			volume := "agent-" + cli + "-home"
			for other, otherSvc := range compose.Services {
				for _, mount := range otherSvc.Volumes {
					if agentVolumeSource(mount) == volume && other != name {
						t.Errorf("%s shares the login volume %s with %s", name, volume, other)
					}
				}
			}
		}

		// The only other member of the CLI network is its egress proxy (or the omp gateway), and each service of
		// that network has its own uplink shared with nobody.
		var peer string
		if cli == "omp" {
			peer = "agent-omp-gateway"
		} else {
			peer = "agent-" + cli + "-egress"
		}
		if members := netMembers[net]; !slices.Equal(members, []string{name, peer}) && !slices.Equal(members, []string{peer, name}) {
			t.Errorf("%s members = %v, want only %s and %s", net, members, name, peer)
		}
		peerSvc := compose.Services[peer]
		uplink := "agent-" + cli + "-uplink"
		if got := decodeNetworks(t, peerSvc); !slices.Equal(got, []string{net, uplink}) {
			t.Errorf("%s must join %s and %s, got %v", peer, net, uplink, got)
		}
		if members := netMembers[uplink]; !slices.Equal(members, []string{peer}) {
			t.Errorf("%s must be shared with nobody, members = %v", uplink, members)
		}
	}

	// Egress proxies reuse the signed egress proxy image with the allowlist of their own CLI only; the omp gateway
	// reuses the signed credential gateway image with the omp routes only.
	for _, cli := range []string{"claude", "codex", "agy"} {
		proxy := compose.Services["agent-"+cli+"-egress"]
		if !strings.Contains(proxy.Image, "/aitown-sandbox-egress-proxy@${"+egressProxyImageVar+":?") {
			t.Errorf("agent-%s-egress must reuse the signed egress proxy image: %s", cli, proxy.Image)
		}
		mounts := agentMounts(proxy)
		if len(mounts) != 1 || mounts["/etc/aitown/egress-allowlist.yaml"] != "./agents/egress-allowlists/"+cli+".yaml" {
			t.Errorf("agent-%s-egress must mount only its own allowlist, got %v", cli, mounts)
		}
	}
	gateway := compose.Services["agent-omp-gateway"]
	if !strings.Contains(gateway.Image, "/aitown-credential-gateway@${"+gatewayImageVar+":?") {
		t.Errorf("agent-omp-gateway must reuse the signed credential gateway image: %s", gateway.Image)
	}
	if got := agentMounts(gateway); len(got) != 1 || got["/etc/aitown/credential-gateway/omp-routes.yaml"] != "./agents/gateway/omp-routes.yaml" {
		t.Errorf("agent-omp-gateway must mount only the omp routes, got %v", got)
	}
	// Only the omp gateway receives the model keys; omp itself holds a placeholder in its image configuration.
	for _, name := range agentServices {
		svc := compose.Services[name]
		for key := range svc.Environment {
			if strings.HasSuffix(key, "_API_KEY") || strings.HasSuffix(key, "_TOKEN") {
				t.Errorf("%s must not carry credential variable %s in Compose", name, key)
			}
		}
		for _, file := range svc.EnvFile {
			if file.Path != "./agents/omp-gateway/.env" || name != "agent-omp-gateway" {
				t.Errorf("%s has unexpected env file %s", name, file.Path)
			}
		}
	}
	for _, cli := range []string{"claude", "codex", "agy"} {
		if len(compose.Services["agent-"+cli+"-egress"].EnvFile) != 0 {
			t.Errorf("agent-%s-egress must have no env file", cli)
		}
	}
	// The main credential gateway keeps its own networks; no agent shares one with it.
	for _, net := range decodeNetworks(t, compose.Services["credential-gateway"]) {
		for _, member := range netMembers[net] {
			if strings.HasPrefix(member, "agent-") {
				t.Errorf("%s shares network %s with the main credential gateway", member, net)
			}
		}
	}
}

// The host contract files (internal/agenthost) and the per-CLI settings agree: a login command is present
// exactly for the CLIs that keep a login, omp has none, and the proxy environment points at the CLI's own proxy.
func TestAgentSettingsMatchTheHostContract(t *testing.T) {
	compose := loadCompose(t, "compose.yaml", "compose.factory.yaml", "compose.agents.yaml")
	status := map[string][]string{
		"claude": {"auth", "status"},
		"codex":  {"login", "status"},
		"agy":    {"login", "--status"},
	}
	programs := map[string]string{
		"claude": "/usr/local/bin/claude",
		"codex":  "/usr/local/bin/codex",
		"agy":    "/usr/local/bin/agy",
	}
	for _, cli := range agentNames {
		path := filepath.Join("..", "..", "nodes", "bright", "agents", "clis", cli, "agent.json")
		cfg, err := agenthost.LoadConfig(path)
		if err != nil {
			t.Fatalf("%s is not a valid agent.json for the agent host: %v", cli, err)
		}
		if !filepath.IsAbs(cfg.Program) {
			t.Errorf("%s program %q is not absolute", cli, cfg.Program)
		}
		if cfg.Env["HOME"] == "" || cfg.Env["PATH"] == "" {
			t.Errorf("%s env must set HOME and PATH: %v", cli, cfg.Env)
		}
		if cfg.Env["DO_NOT_TRACK"] != "1" {
			t.Errorf("%s must carry the telemetry opt-out DO_NOT_TRACK=1 in its env", cli)
		}
		if cfg.MaxProcesses < 8 {
			t.Errorf("%s max_processes = %d is too small for several runs", cli, cfg.MaxProcesses)
		}
		if cli == "omp" {
			if !cfg.NoLogin || len(cfg.Login) != 0 {
				t.Errorf("omp has no login: no_login must be true and login empty (%+v)", cfg)
			}
			if cfg.Env["HOME"] != "{{work_dir}}" {
				t.Errorf("omp must run with its own private home per run, HOME=%q", cfg.Env["HOME"])
			}
			continue
		}
		if cfg.NoLogin || len(cfg.Login) == 0 {
			t.Errorf("%s needs a login command: the host refuses the file without one", cli)
		}
		if want := append([]string{programs[cli]}, status[cli]...); !slices.Equal(cfg.Login, want) {
			t.Errorf("%s login command = %v, want %v (%v)", cli, cfg.Login, want, status[cli])
		}
		if got := cfg.Env["HTTPS_PROXY"]; got != "http://agent-"+cli+"-egress:3128" {
			t.Errorf("%s HTTPS_PROXY = %q, want its own egress proxy", cli, got)
		}
		if _, ok := compose.Services["agent-"+cli+"-egress"]; !ok {
			t.Errorf("no egress proxy service for %s", cli)
		}
	}
	// The verified switches of Claude Code: no automatic update and no telemetry traffic.
	raw, err := os.ReadFile("../../nodes/bright/agents/clis/claude/agent.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"DISABLE_AUTOUPDATER": "1"`, `"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("claude agent.json lacks %s", want)
		}
	}
}

// The omp credential gateway instance serves the model routes only (zai, minimax, kilocode), one per provider of
// the connector, and nothing of the main gateway (Telegram, Firecrawl, metrics, image digest).
func TestOmpGatewayRoutesAreModelRoutesOnly(t *testing.T) {
	raw, err := os.ReadFile("../../nodes/bright/agents/gateway/omp-routes.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var routes struct {
		Routes []struct {
			Name          string `yaml:"name"`
			Upstream      string `yaml:"upstream"`
			CredentialEnv string `yaml:"credential_env"`
			Inject        string `yaml:"inject"`
			Hosts         []string
			Provenance    any
			Methods       []string
		}
	}
	if err := yaml.Unmarshal(raw, &routes); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"zai": "ZAI_API_KEY", "minimax": "MINIMAX_API_KEY", "kilocode": "KILOCODE_API_KEY"}
	if len(routes.Routes) != len(want) {
		t.Fatalf("omp gateway must serve exactly %d model routes, got %d", len(want), len(routes.Routes))
	}
	for _, route := range routes.Routes {
		credential, ok := want[route.Name]
		if !ok {
			t.Errorf("route %q is not a model route of omp", route.Name)
		}
		if route.CredentialEnv != credential {
			t.Errorf("route %s must inject %s, got %q", route.Name, credential, route.CredentialEnv)
		}
		if !strings.HasPrefix(route.Upstream, "https://") || route.Inject != "bearer" {
			t.Errorf("route %s must forward to an https upstream with a bearer secret: %+v", route.Name, route)
		}
		if len(route.Hosts) != 0 || route.Provenance != nil || len(route.Methods) != 0 {
			t.Errorf("route %s must not restrict hosts, methods or provenance like the main gateway: %+v", route.Name, route)
		}
	}
}

// The memory plan: for a 4 vCPU / 16 GiB node (15000 MiB) the defaults give every CLI at least two runs, the
// container limits match nodes/bright/.env.example, and the caps of every service plus the sandbox pool fit the
// node memory and its 2 GiB swap. A server that does not fit is refused saying by how much.
func TestAgentMemoryPlanFitsTheNode(t *testing.T) {
	raw, err := os.ReadFile("../../nodes/bright/ansible/vars/agents.yml")
	if err != nil {
		t.Fatal(err)
	}
	var vars struct {
		Clis             []string       `yaml:"bright_agent_clis"`
		RunMemoryDefault map[string]int `yaml:"bright_agent_run_memory_mb_default"`
		SandboxDefault   int            `yaml:"bright_sandbox_memory_mb_default"`
		Overhead         int            `yaml:"bright_agent_host_overhead_mb"`
		FixedAgentCaps   int            `yaml:"bright_agent_fixed_memory_mb"`
		Reserve          int            `yaml:"bright_agent_reserve_mb"`
		ServiceMemory    int            `yaml:"bright_service_memory_mb"`
		TmpPerRun        int            `yaml:"bright_agent_runtime_tmp_mb_per_run"`
		Images           []string       `yaml:"bright_agent_images"`
	}
	if err := yaml.Unmarshal(raw, &vars); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(vars.Clis, agentNames) {
		t.Fatalf("bright_agent_clis = %v, want %v", vars.Clis, agentNames)
	}

	// The same arithmetic as tasks/agents-plan.yml.
	plan := func(memTotal, sandbox int, runMemory map[string]int) (runs, memory map[string]int, total, tmp int, short int, err error) {
		available := memTotal - vars.Reserve - vars.ServiceMemory - sandbox - vars.FixedAgentCaps
		required := 0
		for _, cli := range vars.Clis {
			required += runMemory[cli] + vars.Overhead
		}
		if available < required {
			return nil, nil, 0, 0, required - available, fmt.Errorf("plan short by %d MiB", required-available)
		}
		share := available / len(vars.Clis)
		runs, memory = map[string]int{}, map[string]int{}
		for _, cli := range vars.Clis {
			if share < runMemory[cli]+vars.Overhead {
				return nil, nil, 0, 0, runMemory[cli] + vars.Overhead - share, fmt.Errorf("%s share short", cli)
			}
			n := max(1, (share-vars.Overhead)/runMemory[cli])
			runs[cli] = n
			memory[cli] = n*runMemory[cli] + vars.Overhead
			total += n
		}
		return runs, memory, total, total * vars.TmpPerRun, 0, nil
	}
	runs, memory, total, tmp, _, err := plan(15000, vars.SandboxDefault, vars.RunMemoryDefault)
	if err != nil {
		t.Fatalf("the defaults must fit a 4 vCPU / 16 GiB node: %v", err)
	}

	env := readAgentEnvExample(t)
	if got := resolveAgentEnv(t, env, "${AITOWN_AGENT_MAX_RUNS:?set}"); got != strconv.Itoa(total) {
		t.Errorf("AITOWN_AGENT_MAX_RUNS in .env.example = %s, the plan gives %d", got, total)
	}
	if got := resolveAgentEnv(t, env, "${AITOWN_AGENT_RUNTIME_TMP_MB:?set}"); got != strconv.Itoa(tmp) {
		t.Errorf("AITOWN_AGENT_RUNTIME_TMP_MB in .env.example = %s, the plan gives %d", got, tmp)
	}
	for _, cli := range vars.Clis {
		upper := strings.ToUpper(cli)
		if got := resolveAgentEnv(t, env, "${AITOWN_AGENT_"+upper+"_MAX_RUNS:?set}"); got != strconv.Itoa(runs[cli]) {
			t.Errorf("AITOWN_AGENT_%s_MAX_RUNS in .env.example = %s, the plan gives %d", upper, got, runs[cli])
		}
		if got := resolveAgentEnv(t, env, "${AITOWN_AGENT_"+upper+"_MEMORY_MB:?set}"); got != strconv.Itoa(memory[cli]) {
			t.Errorf("AITOWN_AGENT_%s_MEMORY_MB in .env.example = %s, the plan gives %d", upper, got, memory[cli])
		}
		if runs[cli] < 2 {
			t.Errorf("the defaults must give %s more than one run, got %d (use as much as fits)", cli, runs[cli])
		}
	}

	// The plan constants agree with the Compose files, and every cap plus the sandbox pool fits the node.
	compose := loadCompose(t, "compose.yaml", "compose.factory.yaml", "compose.agents.yaml")
	services := 0
	serviceCaps := 0
	idleCaps := 0
	for name, svc := range compose.Services {
		profiled := slices.Contains([]string{"backup", "sandbox-toolchains-init"}, name)
		if !profiled && !strings.HasPrefix(name, "agent-") {
			serviceCaps += resolveAgentMemoryMB(t, env, svc.MemLimit)
		}
		if strings.HasPrefix(name, "agent-") {
			services++
			if name == "agent-runtime" || strings.HasSuffix(name, "-egress") || name == "agent-omp-gateway" {
				idleCaps += resolveAgentMemoryMB(t, env, svc.MemLimit)
				continue
			}
			cli := strings.TrimPrefix(name, "agent-")
			if got := resolveAgentMemoryMB(t, env, svc.MemLimit); got != memory[cli] {
				t.Errorf("%s mem_limit = %d MiB, the plan gives %d", name, got, memory[cli])
			}
			idleCaps += resolveAgentMemoryMB(t, env, svc.MemLimit)
		}
	}
	if services != 9 {
		t.Errorf("expected 9 agent services, got %d", services)
	}
	if serviceCaps != vars.ServiceMemory {
		t.Errorf("bright_service_memory_mb = %d, the caps of the other services in Compose sum to %d", vars.ServiceMemory, serviceCaps)
	}
	agentFixed := 0
	for _, name := range []string{"agent-runtime", "agent-claude-egress", "agent-codex-egress", "agent-agy-egress", "agent-omp-gateway"} {
		agentFixed += resolveAgentMemoryMB(t, env, compose.Services[name].MemLimit)
	}
	if agentFixed != vars.FixedAgentCaps {
		t.Errorf("bright_agent_fixed_memory_mb = %d, the fixed agent caps in Compose sum to %d", vars.FixedAgentCaps, agentFixed)
	}
	const nodeMiB, reserveMiB, swapMiB = 16384, 768, 2048
	sandboxSwap, _ := strconv.Atoi(envDefault(compose.Services["sandbox-broker"].Environment["BROKER_MAX_SWAP_MB"]))
	sandboxPool, _ := strconv.Atoi(envDefault(compose.Services["sandbox-broker"].Environment["BROKER_MAX_TOTAL_MEMORY_MB"]))
	if sandboxPool != vars.SandboxDefault {
		t.Errorf("BROKER_MAX_TOTAL_MEMORY_MB default = %d, bright_sandbox_memory_mb_default = %d", sandboxPool, vars.SandboxDefault)
	}
	allCaps := 0
	for _, svc := range compose.Services {
		allCaps += resolveAgentMemoryMB(t, env, svc.MemLimit)
	}
	// The swap covers only the overlap of caps; the pool and the caps must still fit the memory plus the swap.
	if allCaps+sandboxPool > nodeMiB+swapMiB-sandboxSwap-reserveMiB {
		t.Errorf("service caps %d + sandbox pool %d exceeds the node budget %d MiB", allCaps, sandboxPool, nodeMiB+swapMiB-sandboxSwap-reserveMiB)
	}

	// A pool too large for the server is refused with the amount missing.
	_, _, _, _, short, err := plan(15000, 10000, vars.RunMemoryDefault)
	if err == nil || short <= 0 {
		t.Fatalf("a sandbox pool that does not fit must be refused and say by how much: err=%v short=%d", err, short)
	}
}

// The five agent images are one list everywhere: provision, the Makefile, the CI matrix, the Ansible vars and the
// digest-pinned Compose overlay. An installation without agents never references their digests.
func TestAgentImagesAreInTheBuildList(t *testing.T) {
	names := provision.BrightAgentImageNames
	if len(names) != 5 {
		t.Fatalf("expected five agent images, got %v", names)
	}
	for _, name := range names {
		if !strings.HasPrefix(name, "agent-") {
			t.Errorf("%q is not an agent image", name)
		}
	}
	wantList := strings.Join(names, " ")

	makefile, err := os.ReadFile("../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(makefile), "AITOWN_AGENT_IMAGES := "+wantList+"\n") {
		t.Errorf("Makefile must list the agent images as AITOWN_AGENT_IMAGES := %s", wantList)
	}

	workflow, err := os.ReadFile("../../.github/workflows/bright-images.yml")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		// Both matrices (build-scan and publish) must list every agent image.
		if got := strings.Count(string(workflow), "\n          - "+name+"\n"); got != 2 {
			t.Errorf("bright-images.yml lists %s %d times in the matrices, want 2", name, got)
		}
	}

	varsRaw, err := os.ReadFile("../../nodes/bright/ansible/vars/agents.yml")
	if err != nil {
		t.Fatal(err)
	}
	var vars struct {
		Images []string `yaml:"bright_agent_images"`
	}
	if err := yaml.Unmarshal(varsRaw, &vars); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(vars.Images, names) {
		t.Errorf("bright_agent_images = %v, provision gives %v", vars.Images, names)
	}

	// Every Dockerfile FROM is digest-pinned and every base image is in the lockfile with that digest.
	lockRaw, err := os.ReadFile("../../security/images.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var lock struct {
		Images []struct{ Image, Digest string }
	}
	if err := yaml.Unmarshal(lockRaw, &lock); err != nil {
		t.Fatal(err)
	}
	locked := map[string]string{}
	for _, entry := range lock.Images {
		locked[strings.TrimPrefix(entry.Image, "docker.io/library/")] = entry.Digest
	}
	fromLine := regexp.MustCompile(`(?m)^FROM\s+(\S+?)@(sha256:[a-f0-9]{64})(?:\s+AS\s+\S+)?\s*$`)
	baseOf := map[string]bool{}
	for _, name := range names {
		raw, err := os.ReadFile(filepath.Join("..", "..", "nodes", "bright", "images", name, "Dockerfile"))
		if err != nil {
			t.Fatal(err)
		}
		matches := fromLine.FindAllStringSubmatch(string(raw), -1)
		if len(matches) == 0 {
			t.Errorf("%s/Dockerfile has no digest-pinned FROM line", name)
		}
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "FROM ") && !fromLine.MatchString(line) {
				t.Errorf("%s/Dockerfile has an unpinned FROM line: %q", name, line)
			}
		}
		for _, m := range matches {
			base := strings.TrimPrefix(m[1], "docker.io/library/")
			baseOf[base] = true
			if locked[base] != m[2] {
				t.Errorf("%s/Dockerfile uses %s@%s, security/images.lock.yaml has %q", name, base, m[2], locked[base])
			}
		}
	}
	for base := range baseOf {
		if _, ok := locked[base]; !ok {
			t.Errorf("base image %s is not in security/images.lock.yaml", base)
		}
	}

	// Compose pins every agent image through its own digest variable, and the factory-only stack needs none.
	agentsCompose, err := os.ReadFile("../../nodes/bright/compose.agents.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		variable := provision.BrightImageDigestVar(name)
		if !strings.Contains(string(agentsCompose), "/aitown-"+name+"@${"+variable+":?set digest}") {
			t.Errorf("compose.agents.yaml must pin aitown-%s through ${%s}", name, variable)
		}
	}
	for _, file := range []string{"compose.yaml", "compose.factory.yaml"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "nodes", "bright", file))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "AITOWN_AGENT_") {
			t.Errorf("%s references an agent variable: an installation without agents must not need it", file)
		}
	}
}
