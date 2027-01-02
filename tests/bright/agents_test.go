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

var agentNames = []string{"claude", "codex", "pi", "agy"}

// The signed egress proxy image the per-CLI proxies reuse, and the credential gateway image the pi gateway reuses.
const (
	egressProxyImageVar = "AITOWN_SANDBOX_EGRESS_PROXY_DIGEST"
	gatewayImageVar     = "AITOWN_CREDENTIAL_GATEWAY_DIGEST"
	digestSocketPath    = "/run/aitown-digest/digest.sock"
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

// The isolation rules of ADR-0016 and docs/v2/agent-runtime.md, proved on the merged Compose stack without agy
// (compose.agents.yaml): the runtime, three CLIs and their egress paths. agy has its own overlay (next test).
func TestAgentsComposeIsolation(t *testing.T) {
	compose := loadCompose(t, "compose.yaml", "compose.factory.yaml", "compose.agents.yaml")

	// Every agent service: read-only root, all capabilities dropped, no privilege gain, bounds and a healthcheck.
	agentServices := []string{"agent-runtime", "agent-claude", "agent-claude-egress", "agent-codex", "agent-codex-egress", "agent-pi", "agent-pi-gateway"}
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
	if _, ok := compose.Services["agent-agy"]; ok {
		t.Error("compose.agents.yaml must not define agent-agy: it belongs to compose.agy.yaml (bright_agy_enabled)")
	}
	if _, ok := compose.Services["agent-agy-egress"]; ok {
		t.Error("compose.agents.yaml must not define agent-agy-egress: it belongs to compose.agy.yaml (bright_agy_enabled)")
	}

	// The Docker socket (and every other host path) is a mount only the sandbox broker may have.
	for name, svc := range compose.Services {
		for _, mount := range svc.Volumes {
			if strings.Contains(mount, "docker.sock") && name != "sandbox-broker" {
				t.Errorf("%s can reach the Docker socket", name)
			}
		}
	}

	// agent-runtime: no network at all, the broker socket, its API socket, its state, the digest lookup socket and
	// one host socket per CLI of this overlay.
	runtime := compose.Services["agent-runtime"]
	// A spool in a tmpfs would count in mem_limit: much output of a few runs would end the runtime and all runs.
	if envDefault(runtime.Environment["TMPDIR"]) != "/var/lib/aitown/agent-runtime" {
		t.Errorf("the spool of agent-runtime must be in its state volume, got TMPDIR=%v", runtime.Environment["TMPDIR"])
	}
	if runtime.NetworkMode != "none" {
		t.Errorf("agent-runtime must have network_mode none, got %q", runtime.NetworkMode)
	}
	runtimeMounts := agentMounts(runtime)
	for target, want := range map[string]string{
		"/run/sandbox-broker":           "broker-sock",
		"/run/agent-runtime":            "agent-runtime-api",
		"/var/lib/aitown/agent-runtime": "agent-runtime-state",
		"/run/aitown-digest":            "agent-digest-sock",
		"/run/aitown-github":            "dispatcher-github-sock",
		"/run/agents/claude":            "agent-claude-sock",
		"/run/agents/codex":             "agent-codex-sock",
		"/run/agents/pi":                "agent-pi-sock",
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
	if _, hasAgyMount := runtimeMounts["/run/agents/agy"]; hasAgyMount {
		t.Error("agent-runtime must not mount the agy host socket without compose.agy.yaml")
	}

	// Without the address the dispatcher would keep every role on Hermes, with the agents installed and idle.
	if got := envDefault(compose.Services["dispatcher"].Environment["DISPATCHER_AGENTS_SOCKET"]); got != envDefault(runtime.Environment["AITOWN_AGENT_RUNTIME_SOCKET"]) || got == "" {
		t.Errorf("the dispatcher must use the socket of the runtime, got %q", got)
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

	// github_read: the dispatcher has the token and the socket, and only the two runners may ask. No container of a CLI
	// and no gateway sees it.
	for name, svc := range compose.Services {
		_, mounted := agentMounts(svc)["/run/aitown-github"]
		if want := name == "dispatcher" || name == "agent-runtime" || name == "hermes"; mounted != want {
			t.Errorf("%s: GitHub socket mounted=%v, want %v", name, mounted, want)
		}
	}
	// With Telegram the roles run in hermes-runner, which extends the base file, and the Hermes of the chat loses the
	// socket.
	telegram := loadCompose(t, "compose.yaml", "compose.factory.yaml", "compose.telegram.yaml", "compose.agents.yaml")
	for name, want := range map[string]string{"dispatcher": "dispatcher-github-sock", "agent-runtime": "dispatcher-github-sock", "hermes": "tmpfs"} {
		if got := agentMounts(telegram.Services[name])["/run/aitown-github"]; got != want {
			t.Errorf("with Telegram %s: GitHub socket volume=%q, want %q", name, got, want)
		}
	}
	if got := environmentMap(runtime.Environment)["AITOWN_AGENT_GITHUB_SOCKET"]; got != environmentMap(compose.Services["dispatcher"].Environment)["DISPATCHER_GITHUB_SOCKET"] || got == nil {
		t.Errorf("the runtime must use the GitHub socket of the dispatcher, got %v", got)
	}

	// The read-only image digest lookup: the gateway creates the socket, the runtime connects, nothing else
	// mounts the volume or carries the variables. The pi gateway does not get it.
	gateway := compose.Services["credential-gateway"]
	runtimeEnv := environmentMap(runtime.Environment)
	gatewayEnv := environmentMap(gateway.Environment)
	if got := runtimeEnv["AITOWN_AGENT_IMAGE_DIGEST_SOCKET"]; got != digestSocketPath {
		t.Errorf("agent-runtime AITOWN_AGENT_IMAGE_DIGEST_SOCKET = %v, want %s", got, digestSocketPath)
	}
	// The runtime defaults (silence 10m, loop count 6) apply unless the inventory sets them: Compose passes each
	// variable empty otherwise, so no fixed default here can override the runtime.
	for key, want := range map[string]string{
		"AITOWN_AGENT_SILENCE":    "${AITOWN_AGENT_SILENCE:-}",
		"AITOWN_AGENT_LOOP_COUNT": "${AITOWN_AGENT_LOOP_COUNT:-}",
	} {
		if got := fmt.Sprint(runtimeEnv[key]); got != want {
			t.Errorf("agent-runtime %s = %q, want %q (passed only when the inventory sets it)", key, got, want)
		}
	}
	if got := gatewayEnv["CREDENTIAL_GATEWAY_DIGEST_SOCKET"]; got != digestSocketPath {
		t.Errorf("credential-gateway CREDENTIAL_GATEWAY_DIGEST_SOCKET = %v, want %s", got, digestSocketPath)
	}
	for name, svc := range compose.Services {
		users := 0
		for _, mount := range svc.Volumes {
			if agentVolumeSource(mount) == "agent-digest-sock" {
				users++
				if volumeTarget(mount) != "/run/aitown-digest" {
					t.Errorf("%s mounts the digest socket at %s, want /run/aitown-digest", name, volumeTarget(mount))
				}
			}
		}
		want := name == "credential-gateway" || name == "agent-runtime"
		if want != (users == 1) || users > 1 {
			t.Errorf("%s: digest socket mounts=%d, want %v and one mount (credential-gateway and agent-runtime only)", name, users, want)
		}
		for key := range environmentMap(svc.Environment) {
			if (key == "CREDENTIAL_GATEWAY_DIGEST_SOCKET" || key == "AITOWN_AGENT_IMAGE_DIGEST_SOCKET") && !want {
				t.Errorf("%s must not receive %s", name, key)
			}
		}
	}
	if got := environmentMap(compose.Services["agent-pi-gateway"].Environment)["CREDENTIAL_GATEWAY_DIGEST_SOCKET"]; got != nil {
		t.Errorf("the pi gateway must not get the digest lookup socket: %v", got)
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
			if strings.HasPrefix(member, "agent-") || member == "pi-gateway" {
				t.Errorf("%s must not join the factory network %s", member, net)
			}
		}
	}

	// Each CLI: one internal network of its own, one egress proxy (or the pi gateway), one login volume (none for
	// pi), a work tmpfs of user 1000, and nothing else mounted.
	for _, cli := range []string{"claude", "codex", "pi"} {
		checkAgentCLIBoundaries(t, compose, netMembers, cli)
	}

	// Egress proxies reuse the signed egress proxy image with the allowlist of their own CLI only; the pi gateway
	// reuses the signed credential gateway image with the pi routes only.
	for _, cli := range []string{"claude", "codex"} {
		proxy := compose.Services["agent-"+cli+"-egress"]
		if !strings.Contains(proxy.Image, "/aitown-sandbox-egress-proxy@${"+egressProxyImageVar+":?") {
			t.Errorf("agent-%s-egress must reuse the signed egress proxy image: %s", cli, proxy.Image)
		}
		mounts := agentMounts(proxy)
		if len(mounts) != 1 || mounts["/etc/aitown/egress-allowlist.yaml"] != "./agents/egress-allowlists/"+cli+".yaml" {
			t.Errorf("agent-%s-egress must mount only its own allowlist, got %v", cli, mounts)
		}
	}
	piGateway := compose.Services["agent-pi-gateway"]
	if !strings.Contains(piGateway.Image, "/aitown-credential-gateway@${"+gatewayImageVar+":?") {
		t.Errorf("agent-pi-gateway must reuse the signed credential gateway image: %s", piGateway.Image)
	}
	if got := agentMounts(piGateway); len(got) != 1 || got["/etc/aitown/credential-gateway/pi-routes.yaml"] != "./agents/gateway/pi-routes.yaml" {
		t.Errorf("agent-pi-gateway must mount only the pi routes, got %v", got)
	}
	// Only the pi gateway receives the model keys; pi itself holds a placeholder in its image configuration.
	for _, name := range agentServices {
		svc := compose.Services[name]
		for key := range svc.Environment {
			if strings.HasSuffix(key, "_API_KEY") || strings.HasSuffix(key, "_TOKEN") {
				t.Errorf("%s must not carry credential variable %s in Compose", name, key)
			}
		}
		for _, file := range svc.EnvFile {
			if file.Path != "./agents/pi-gateway/.env" || name != "agent-pi-gateway" {
				t.Errorf("%s has unexpected env file %s", name, file.Path)
			}
		}
	}
	for _, cli := range []string{"claude", "codex"} {
		if len(compose.Services["agent-"+cli+"-egress"].EnvFile) != 0 {
			t.Errorf("agent-%s-egress must have no env file", cli)
		}
	}
	// The main credential gateway keeps its own networks; no agent shares one with it.
	for _, net := range decodeNetworks(t, gateway) {
		for _, member := range netMembers[net] {
			if strings.HasPrefix(member, "agent-") {
				t.Errorf("%s shares network %s with the main credential gateway", member, net)
			}
		}
	}
}

// checkAgentCLIBoundaries proves the isolation of one CLI container: one internal network of its own, one egress
// proxy (or the pi gateway) whose uplink nobody else joins, one login volume mounted by that CLI alone, a work
// tmpfs of user 1000 and nothing else mounted.
func checkAgentCLIBoundaries(t *testing.T, compose composeFile, netMembers map[string][]string, cli string) {
	t.Helper()
	name := "agent-" + cli
	svc, ok := compose.Services[name]
	if !ok {
		t.Fatalf("missing agent service %s", name)
	}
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
	if cli != "pi" {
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
	if cli != "pi" {
		volume := "agent-" + cli + "-home"
		for other, otherSvc := range compose.Services {
			for _, mount := range otherSvc.Volumes {
				if agentVolumeSource(mount) == volume && other != name {
					t.Errorf("%s shares the login volume %s with %s", name, volume, other)
				}
			}
		}
	}

	// The only other member of the CLI network is its egress proxy (or the pi gateway), and each service of
	// that network has its own uplink shared with nobody.
	var peer string
	if cli == "pi" {
		peer = "agent-pi-gateway"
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

// agy is not approved yet (ADR-0016): its own overlay exists only with bright_agents_enabled and
// bright_agy_enabled. With it the agy container, its proxy and its share exist; without it they do not.
func TestAgyIsItsOwnOverlay(t *testing.T) {
	raw, err := os.ReadFile("../../nodes/bright/compose.agy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	compose := loadCompose(t, "compose.yaml", "compose.factory.yaml", "compose.agents.yaml", "compose.agy.yaml")

	// The same isolation rules as the other CLIs.
	for _, name := range []string{"agent-agy", "agent-agy-egress"} {
		svc, ok := compose.Services[name]
		if !ok {
			t.Fatalf("missing %s in compose.agy.yaml", name)
		}
		if !svc.ReadOnly || !slices.Contains(svc.CapDrop, "ALL") || !slices.Contains(svc.SecurityOpt, "no-new-privileges:true") {
			t.Errorf("%s must be read-only, drop ALL capabilities and set no-new-privileges", name)
		}
		if len(svc.Healthcheck) == 0 || svc.PidsLimit <= 0 || svc.CPUs <= 0 || svc.MemLimit == "" || svc.MemSwapLimit == "" {
			t.Errorf("%s needs a healthcheck and resource limits", name)
		}
		if !strings.Contains(svc.Image, "/aitown-") || svc.Build != nil || svc.Privileged || len(svc.Ports) != 0 {
			t.Errorf("%s must use a digest-pinned prebuilt image, never privileged and publish no port: %q", name, svc.Image)
		}
	}
	proxy := compose.Services["agent-agy-egress"]
	if !strings.Contains(proxy.Image, "/aitown-sandbox-egress-proxy@${"+egressProxyImageVar+":?") {
		t.Errorf("agent-agy-egress must reuse the signed egress proxy image: %s", proxy.Image)
	}
	if mounts := agentMounts(proxy); len(mounts) != 1 || mounts["/etc/aitown/egress-allowlist.yaml"] != "./agents/egress-allowlists/agy.yaml" {
		t.Errorf("agent-agy-egress must mount only its own allowlist, got %v", mounts)
	}
	netMembers := map[string][]string{}
	for name, svc := range compose.Services {
		for _, net := range decodeNetworks(t, svc) {
			netMembers[net] = append(netMembers[net], name)
		}
	}
	checkAgentCLIBoundaries(t, compose, netMembers, "agy")
	// No other agent joins the agy networks.
	for _, net := range []string{"agent-agy-net", "agent-agy-uplink"} {
		for _, member := range netMembers[net] {
			if member != "agent-agy" && member != "agent-agy-egress" {
				t.Errorf("%s must not join %s", member, net)
			}
		}
	}

	// The runtime mounts the agy host socket only with this overlay and gets the agy limits from it.
	runtime := compose.Services["agent-runtime"]
	if got := agentMounts(runtime)["/run/agents/agy"]; got != "agent-agy-sock" {
		t.Errorf("agent-runtime must mount agent-agy-sock with compose.agy.yaml, got %q", got)
	}
	runtimeEnv := environmentMap(runtime.Environment)
	for _, key := range []string{"AITOWN_AGENT_AGY_SOCKET", "AITOWN_AGENT_AGY_MAX_RUNS", "AITOWN_AGENT_AGY_APPROVED"} {
		if _, ok := runtimeEnv[key]; !ok {
			t.Errorf("compose.agy.yaml must set %s on agent-runtime", key)
		}
	}
	// The approval is passed as 1 only when the owner approved it: the default here is empty.
	if got := fmt.Sprint(runtimeEnv["AITOWN_AGENT_AGY_APPROVED"]); got != "${AITOWN_AGENT_AGY_APPROVED:-}" {
		t.Errorf("AITOWN_AGENT_AGY_APPROVED must default to empty (agy gets no work unapproved), got %q", got)
	}
	env := readAgentEnvExample(t)
	if _, ok := env["AITOWN_AGENT_AGY_APPROVED"]; ok {
		t.Error("nodes/bright/.env.example must not set AITOWN_AGENT_AGY_APPROVED: agy is not approved")
	}

	// The agy digest and limits are only in its own overlay, never demanded by the base agents overlay or the
	// factory stack.
	baseRaw, err := os.ReadFile("../../nodes/bright/compose.agents.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, variable := range []string{"AITOWN_AGENT_AGY_DIGEST", "AITOWN_AGENT_AGY_MAX_RUNS", "AITOWN_AGENT_AGY_MEMORY_MB", "agent-agy"} {
		if strings.Contains(string(baseRaw), variable) {
			t.Errorf("compose.agents.yaml references %q: agy belongs to compose.agy.yaml only", variable)
		}
	}
	if !strings.Contains(string(raw), "/aitown-agent-agy@${AITOWN_AGENT_AGY_DIGEST:?set digest}") {
		t.Error("compose.agy.yaml must pin aitown-agent-agy through its digest variable")
	}
}

// The host contract files (internal/agenthost) and the per-CLI settings agree: a login command is present
// exactly for the CLIs that keep a login, pi has none, and the proxy environment points at the CLI's own proxy.
func TestAgentSettingsMatchTheHostContract(t *testing.T) {
	compose := loadCompose(t, "compose.yaml", "compose.factory.yaml", "compose.agents.yaml", "compose.agy.yaml")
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
		if cli == "pi" {
			if !cfg.NoLogin || len(cfg.Login) != 0 {
				t.Errorf("pi has no login: no_login must be true and login empty (%+v)", cfg)
			}
			if cfg.Env["HOME"] != "{{work_dir}}" {
				t.Errorf("pi must run with its own private home per run, HOME=%q", cfg.Env["HOME"])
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

// The pi credential gateway instance serves the model routes only (zai, minimax, kilocode), one per provider of
// the connector, and nothing of the main gateway (Telegram, Firecrawl, metrics, image digest).
func TestPiGatewayRoutesAreModelRoutesOnly(t *testing.T) {
	raw, err := os.ReadFile("../../nodes/bright/agents/gateway/pi-routes.yaml")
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
			Paths         []string
		}
	}
	if err := yaml.Unmarshal(raw, &routes); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"zai": "ZAI_API_KEY", "minimax": "MINIMAX_API_KEY", "kilocode": "KILOCODE_API_KEY"}
	// The one path of each provider that the pi connector calls.
	paths := map[string]string{"zai": "/api/coding/paas/v4/chat/completions", "minimax": "/anthropic/v1/messages",
		"kilocode": "/chat/completions"}
	if len(routes.Routes) != len(want) {
		t.Fatalf("pi gateway must serve exactly %d model routes, got %d", len(want), len(routes.Routes))
	}
	for _, route := range routes.Routes {
		credential, ok := want[route.Name]
		if !ok {
			t.Errorf("route %q is not a model route of pi", route.Name)
		}
		if route.CredentialEnv != credential {
			t.Errorf("route %s must inject %s, got %q", route.Name, credential, route.CredentialEnv)
		}
		if !slices.Equal(route.Paths, []string{paths[route.Name]}) {
			t.Errorf("route %s must allow only %s, got %v", route.Name, paths[route.Name], route.Paths)
		}
		if !strings.HasPrefix(route.Upstream, "https://") || route.Inject != "bearer" {
			t.Errorf("route %s must forward to an https upstream with a bearer secret: %+v", route.Name, route)
		}
		if len(route.Hosts) != 0 || route.Provenance != nil || len(route.Methods) != 0 {
			t.Errorf("route %s must not restrict hosts, methods or provenance like the main gateway: %+v", route.Name, route)
		}
	}
}

// The memory plan: for a 4 vCPU / 16 GiB node (15000 MiB) the defaults give every CLI at least one run, with and
// without agy and Telegram; the constants agree with the Compose files, the service caps of the services that
// really run (hermes 1536 MiB, or 1024 MiB plus hermes-runner 2048 MiB with Telegram), the CLI limits match
// nodes/bright/.env.example and every cap plus the sandbox pool fits the node memory and its 2 GiB swap. A server
// without agents keeps the single-sandbox limits of compose.factory.yaml and is never refused for agent memory.
func TestAgentMemoryPlanFitsTheNode(t *testing.T) {
	raw, err := os.ReadFile("../../nodes/bright/ansible/vars/agents.yml")
	if err != nil {
		t.Fatal(err)
	}
	var vars struct {
		Clis             []string       `yaml:"bright_agent_clis"`
		OptionalClis     []string       `yaml:"bright_agent_optional_clis"`
		RunMemoryDefault map[string]int `yaml:"bright_agent_run_memory_mb_default"`
		SandboxDefault   int            `yaml:"bright_sandbox_memory_mb_default"`
		Overhead         int            `yaml:"bright_agent_host_overhead_mb"`
		FixedAgentCaps   int            `yaml:"bright_agent_fixed_memory_mb"`
		AgyExtraFixed    int            `yaml:"bright_agy_extra_fixed_mb"`
		Reserve          int            `yaml:"bright_agent_reserve_mb"`
		ServiceMemory    int            `yaml:"bright_service_memory_mb"`
		TelegramExtra    int            `yaml:"bright_telegram_extra_memory_mb"`
		HermesRoles      int            `yaml:"bright_hermes_role_sandboxes"`
		Images           []string       `yaml:"bright_agent_images"`
	}
	if err := yaml.Unmarshal(raw, &vars); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(vars.Clis, []string{"claude", "codex", "pi"}) || !slices.Equal(vars.OptionalClis, []string{"agy"}) {
		t.Fatalf("plan CLIs = %v + %v, want [claude codex pi] + [agy]", vars.Clis, vars.OptionalClis)
	}
	clisWith := func(agy bool) []string {
		if agy {
			return append(append([]string{}, vars.Clis...), vars.OptionalClis...)
		}
		return vars.Clis
	}

	// The same arithmetic as tasks/agents-plan.yml.
	type result struct {
		runs, memory map[string]int
		total        int
		concurrent   int
	}
	plan := func(memTotal, sandbox int, runMemory map[string]int, agy, telegram bool) (result, int, error) {
		clis := clisWith(agy)
		service := vars.ServiceMemory
		fixed := vars.FixedAgentCaps
		if telegram {
			service += vars.TelegramExtra
		}
		if agy {
			fixed += vars.AgyExtraFixed
		}
		available := memTotal - vars.Reserve - service - sandbox - fixed
		required := 0
		for _, cli := range clis {
			required += runMemory[cli] + vars.Overhead
		}
		if available < required {
			return result{}, required - available, fmt.Errorf("plan short by %d MiB", required-available)
		}
		share := available / len(clis)
		out := result{runs: map[string]int{}, memory: map[string]int{}}
		for _, cli := range clis {
			if share < runMemory[cli]+vars.Overhead {
				return result{}, runMemory[cli] + vars.Overhead - share, fmt.Errorf("%s share short", cli)
			}
			n := max(1, (share-vars.Overhead)/runMemory[cli])
			out.runs[cli] = n
			out.memory[cli] = n*runMemory[cli] + vars.Overhead
			out.total += n
			available -= out.memory[cli]
		}
		for _, cli := range clis {
			if available >= runMemory[cli] {
				out.runs[cli]++
				out.memory[cli] += runMemory[cli]
				out.total++
				available -= runMemory[cli]
			}
		}
		out.concurrent = out.total + vars.HermesRoles
		return out, required - available, nil
	}

	env := readAgentEnvExample(t)
	const nodeMiB = 16384

	for _, tc := range []struct {
		name          string
		agy, telegram bool
		wantRuns      map[string]int
		wantMemory    map[string]int
		wantTotal     int
	}{
		{name: "agents", agy: false, telegram: false,
			wantRuns:   map[string]int{"claude": 3, "codex": 7, "pi": 4},
			wantMemory: map[string]int{"claude": 1600, "codex": 1856, "pi": 1600}, wantTotal: 14},
		{name: "agents+agy", agy: true, telegram: false,
			wantRuns:   map[string]int{"claude": 3, "codex": 4, "pi": 3, "agy": 2},
			wantMemory: map[string]int{"claude": 1600, "codex": 1088, "pi": 1216, "agy": 1088}, wantTotal: 12},
		{name: "agents+telegram", agy: false, telegram: true,
			wantRuns:   map[string]int{"claude": 3, "codex": 4, "pi": 2},
			wantMemory: map[string]int{"claude": 1600, "codex": 1088, "pi": 832}, wantTotal: 9},
		{name: "agents+telegram+agy", agy: true, telegram: true,
			wantRuns:   map[string]int{"claude": 2, "codex": 3, "pi": 2, "agy": 1},
			wantMemory: map[string]int{"claude": 1088, "codex": 832, "pi": 832, "agy": 576}, wantTotal: 8},
	} {
		res, _, err := plan(15000, vars.SandboxDefault, vars.RunMemoryDefault, tc.agy, tc.telegram)
		if err != nil {
			t.Fatalf("%s: the defaults must fit a 4 vCPU / 16 GiB node: %v", tc.name, err)
		}
		if res.total != tc.wantTotal {
			t.Errorf("%s: total runs = %d, want %d (%v)", tc.name, res.total, tc.wantTotal, res.runs)
		}
		for cli, want := range tc.wantRuns {
			if res.runs[cli] != want {
				t.Errorf("%s: %s runs = %d, want %d", tc.name, cli, res.runs[cli], want)
			}
			if res.memory[cli] != tc.wantMemory[cli] {
				t.Errorf("%s: %s memory = %d, want %d", tc.name, cli, res.memory[cli], tc.wantMemory[cli])
			}
		}
	}

	// .env.example renders the plan of a 15000 MiB node with all four CLIs and without Telegram.
	all, _, err := plan(15000, vars.SandboxDefault, vars.RunMemoryDefault, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := resolveAgentEnv(t, env, "${AITOWN_AGENT_MAX_RUNS:?set}"); got != strconv.Itoa(all.total) {
		t.Errorf("AITOWN_AGENT_MAX_RUNS in .env.example = %s, the plan gives %d", got, all.total)
	}
	if got := resolveAgentEnv(t, env, "${BROKER_MAX_CONCURRENT:?set}"); got != strconv.Itoa(all.concurrent) {
		t.Errorf("BROKER_MAX_CONCURRENT in .env.example = %s, the plan gives %d (runs + %d Hermes role)", got, all.concurrent, vars.HermesRoles)
	}
	if got := resolveAgentEnv(t, env, "${BROKER_MAX_TOTAL_MEMORY_MB:?set}"); got != strconv.Itoa(vars.SandboxDefault) {
		t.Errorf("BROKER_MAX_TOTAL_MEMORY_MB in .env.example = %s, the plan gives %d", got, vars.SandboxDefault)
	}
	for _, cli := range agentNames {
		upper := strings.ToUpper(cli)
		if got := resolveAgentEnv(t, env, "${AITOWN_AGENT_"+upper+"_MAX_RUNS:?set}"); got != strconv.Itoa(all.runs[cli]) {
			t.Errorf("AITOWN_AGENT_%s_MAX_RUNS in .env.example = %s, the plan gives %d", upper, got, all.runs[cli])
		}
		if got := resolveAgentEnv(t, env, "${AITOWN_AGENT_"+upper+"_MEMORY_MB:?set}"); got != strconv.Itoa(all.memory[cli]) {
			t.Errorf("AITOWN_AGENT_%s_MEMORY_MB in .env.example = %s, the plan gives %d", upper, got, all.memory[cli])
		}
		if all.runs[cli] < 2 {
			t.Errorf("the defaults must give %s more than one run, got %d (use as much as fits)", cli, all.runs[cli])
		}
	}

	// Without agents the broker keeps the single-sandbox limits of compose.factory.yaml: nothing of the plan
	// applies and the memory plan never runs (tasks/factory.yml).
	factoryStack := loadCompose(t, "compose.yaml", "compose.factory.yaml")
	broker := environmentMap(factoryStack.Services["sandbox-broker"].Environment)
	if got := fmt.Sprint(broker["BROKER_MAX_CONCURRENT"]); got != "1" {
		t.Errorf("factory-only BROKER_MAX_CONCURRENT = %s, want 1", got)
	}
	if got := fmt.Sprint(broker["BROKER_MAX_MEMORY_MB"]); got != "8192" {
		t.Errorf("factory-only BROKER_MAX_MEMORY_MB = %s, want 8192", got)
	}
	if _, ok := broker["BROKER_MAX_TOTAL_MEMORY_MB"]; ok {
		t.Errorf("factory-only stack must not set a total sandbox limit: %v", broker["BROKER_MAX_TOTAL_MEMORY_MB"])
	}
	agentsStack := loadCompose(t, "compose.yaml", "compose.factory.yaml", "compose.agents.yaml")
	agentBroker := environmentMap(agentsStack.Services["sandbox-broker"].Environment)
	for _, key := range []string{"BROKER_MAX_CONCURRENT", "BROKER_MAX_MEMORY_MB", "BROKER_MAX_TOTAL_MEMORY_MB"} {
		if !strings.Contains(fmt.Sprint(agentBroker[key]), "${"+key+":?") {
			t.Errorf("compose.agents.yaml must set %s from the plan, got %v", key, agentBroker[key])
		}
	}
	if got := resolveAgentEnv(t, env, fmt.Sprint(agentBroker["BROKER_MAX_MEMORY_MB"])); got != strconv.Itoa(vars.SandboxDefault) {
		t.Errorf("BROKER_MAX_MEMORY_MB resolves to %s, want the sandbox pool %d", got, vars.SandboxDefault)
	}

	// The plan constants agree with the Compose files: the caps of the services that really run are the sum of
	// their mem_limit, with hermes 1536 MiB or, with Telegram, hermes 1024 MiB plus hermes-runner 2048 MiB.
	memLimitMiB := func(t *testing.T, compose composeFile, name string) int {
		t.Helper()
		svc, ok := compose.Services[name]
		if !ok {
			t.Fatalf("missing service %s", name)
		}
		return resolveAgentMemoryMB(t, env, svc.MemLimit)
	}
	// serviceCaps sums the services that are not part of the agents (phase 1, factory, Telegram); the agent
	// containers carry the plan values and are compared through the plan instead.
	serviceCaps := func(t *testing.T, compose composeFile) int {
		t.Helper()
		sum := 0
		for name, svc := range compose.Services {
			if slices.Contains([]string{"backup", "sandbox-toolchains-init"}, name) || strings.HasPrefix(name, "agent-") {
				continue
			}
			if svc.MemLimit == "" {
				t.Fatalf("%s has no mem_limit", name)
			}
			sum += resolveAgentMemoryMB(t, env, svc.MemLimit)
		}
		return sum
	}
	// fixedAgentCaps sums the agent services that are not CLI containers: the runtime, the egress proxies in use
	// and the pi gateway.
	fixedAgentCaps := func(t *testing.T, compose composeFile) int {
		t.Helper()
		sum := 0
		for name, svc := range compose.Services {
			if !strings.HasPrefix(name, "agent-") || slices.Contains(agentServiceNames, name) {
				continue
			}
			sum += resolveAgentMemoryMB(t, env, svc.MemLimit)
		}
		return sum
	}
	withoutTelegram := loadCompose(t, "compose.yaml", "compose.factory.yaml", "compose.agents.yaml")
	withTelegram := loadCompose(t, "compose.yaml", "compose.factory.yaml", "compose.telegram.yaml", "compose.agents.yaml")
	if got := serviceCaps(t, withoutTelegram); got != vars.ServiceMemory {
		t.Errorf("bright_service_memory_mb = %d, the caps of the other services in Compose sum to %d", vars.ServiceMemory, got)
	}
	if got := memLimitMiB(t, withoutTelegram, "hermes"); got != 1536 {
		t.Errorf("hermes mem_limit = %d MiB, want 1536", got)
	}
	if got := serviceCaps(t, withTelegram); got != vars.ServiceMemory+vars.TelegramExtra {
		t.Errorf("with Telegram the caps of the other services sum to %d, want %d + %d = %d", got, vars.ServiceMemory, vars.TelegramExtra, vars.ServiceMemory+vars.TelegramExtra)
	}
	if got := memLimitMiB(t, withTelegram, "hermes"); got != 1024 {
		t.Errorf("hermes mem_limit with Telegram = %d MiB, want 1024", got)
	}
	if got := memLimitMiB(t, withTelegram, "hermes-runner"); got != 2048 {
		t.Errorf("hermes-runner mem_limit = %d MiB, want 2048", got)
	}
	// With Telegram hermes drops from 1536 to 1024 MiB and hermes-runner adds 2048 MiB: (1536 - 1024) + 2048.
	if added := memLimitMiB(t, withTelegram, "hermes-runner") - (memLimitMiB(t, withoutTelegram, "hermes") - memLimitMiB(t, withTelegram, "hermes")); added != vars.TelegramExtra {
		t.Errorf("bright_telegram_extra_memory_mb = %d, the Telegram overlay adds %d MiB", vars.TelegramExtra, added)
	}

	// Fixed agent caps: the runtime, each egress proxy in use and the pi gateway; the agy proxy adds its own.
	fixed := fixedAgentCaps(t, withoutTelegram)
	if fixed != vars.FixedAgentCaps {
		t.Errorf("bright_agent_fixed_memory_mb = %d, the fixed agent caps in Compose sum to %d", vars.FixedAgentCaps, fixed)
	}
	withAgy := loadCompose(t, "compose.yaml", "compose.factory.yaml", "compose.agents.yaml", "compose.agy.yaml")
	if got := fixedAgentCaps(t, withAgy); got != vars.FixedAgentCaps+vars.AgyExtraFixed {
		t.Errorf("with agy the fixed agent caps sum to %d, want %d + %d", got, vars.FixedAgentCaps, vars.AgyExtraFixed)
	}

	// Every cap that can be running plus the sandbox pool fits the node memory and its 2 GiB swap in each
	// combination of the optional overlays.
	for _, tc := range []struct {
		name          string
		compose       composeFile
		agy, telegram bool
	}{
		{"agents", withoutTelegram, false, false},
		{"agents+agy", withAgy, true, false},
		{"agents+telegram", withTelegram, false, true},
		{"agents+telegram+agy", loadCompose(t, "compose.yaml", "compose.factory.yaml", "compose.telegram.yaml", "compose.agents.yaml", "compose.agy.yaml"), true, true},
	} {
		res, _, err := plan(15000, vars.SandboxDefault, vars.RunMemoryDefault, tc.agy, tc.telegram)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		allCaps := serviceCaps(t, tc.compose) + fixedAgentCaps(t, tc.compose)
		for _, cli := range clisWith(tc.agy) {
			allCaps += res.memory[cli]
		}
		sandboxSwap, _ := strconv.Atoi(envDefault(tc.compose.Services["sandbox-broker"].Environment["BROKER_MAX_SWAP_MB"]))
		// The swap covers only the overlap of caps; the pool and the caps must still fit the memory plus the swap.
		if budget := nodeMiB + 2048 - sandboxSwap - vars.Reserve; allCaps+vars.SandboxDefault > budget {
			t.Errorf("%s: service caps %d + sandbox pool %d exceeds the node budget %d MiB", tc.name, allCaps, vars.SandboxDefault, budget)
		}
	}

	// A pool too large for the server is refused with the amount missing.
	if _, short, err := plan(15000, 10000, vars.RunMemoryDefault, true, false); err == nil || short <= 0 {
		t.Fatalf("a sandbox pool that does not fit must be refused and say by how much: err=%v short=%d", err, short)
	}
}

// The agent services that carry their own memory plan values (the CLI containers); the others are fixed caps.
var agentServiceNames = []string{"agent-claude", "agent-codex", "agent-pi", "agent-agy"}

// The five agent images are one list everywhere: provision, the Makefile, the CI matrix, the Ansible vars and the
// digest-pinned Compose overlays. An installation without agents never references their digests, and agy is
// pinned only by its own overlay.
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
		// A new volume takes the owner of this directory: without it the host cannot create its socket.
		if name != "agent-runtime" && !strings.Contains(string(raw), "mkdir -p /run/agent/work /etc/aitown && chown 1000:1000 /run/agent /run/agent/work") {
			t.Errorf("%s/Dockerfile must give /run/agent to user 1000", name)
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

	// Compose pins every agent image through its own digest variable: the runtime and three CLIs in
	// compose.agents.yaml, agy in compose.agy.yaml. The factory-only stack needs none of them.
	agentsCompose, err := os.ReadFile("../../nodes/bright/compose.agents.yaml")
	if err != nil {
		t.Fatal(err)
	}
	agyCompose, err := os.ReadFile("../../nodes/bright/compose.agy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		variable := provision.BrightImageDigestVar(name)
		pin := "/aitown-" + name + "@${" + variable + ":?set digest}"
		file := agentsCompose
		if name == "agent-agy" {
			file = agyCompose
			if strings.Contains(string(agentsCompose), "AITOWN_AGENT_AGY_DIGEST") {
				t.Error("compose.agents.yaml must not reference the agy digest: agy is only in compose.agy.yaml")
			}
		}
		if !strings.Contains(string(file), pin) {
			t.Errorf("the agents overlays must pin aitown-%s through ${%s}", name, variable)
		}
	}
	for _, file := range []string{"compose.yaml", "compose.factory.yaml", "compose.telegram.yaml"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "nodes", "bright", file))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "AITOWN_AGENT_") {
			t.Errorf("%s references an agent variable: an installation without agents must not need it", file)
		}
	}
}
