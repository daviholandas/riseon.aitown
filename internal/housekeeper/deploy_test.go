package housekeeper

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/daviholandas/riseon.aitown/internal/credgateway"
	"github.com/daviholandas/riseon.aitown/internal/egressproxy"
)

// These tests pin the deployment contract of the housekeeper stack in hub/: who may hold docker.sock, which networks
// the runner side can reach, and that the shipped config files load with the real loaders.

type composeDoc struct {
	Networks map[string]struct {
		Internal bool `yaml:"internal"`
	} `yaml:"networks"`
	Services map[string]map[string]any `yaml:"services"`
}

func repoFile(t *testing.T, rel string) string {
	t.Helper()
	return filepath.Join("..", "..", filepath.FromSlash(rel))
}

func loadCompose(t *testing.T) composeDoc {
	t.Helper()
	raw, err := os.ReadFile(repoFile(t, "hub/compose.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var doc composeDoc
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func strList(v any) []string {
	var out []string
	switch x := v.(type) {
	case []any:
		for _, it := range x {
			switch y := it.(type) {
			case string:
				out = append(out, y)
			case map[string]any:
				for _, k := range []string{"path", "source"} {
					if s, ok := y[k].(string); ok {
						out = append(out, s)
					}
				}
			}
		}
	case map[string]any:
		for k := range x {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func hasSub(items []string, sub string) bool {
	for _, it := range items {
		if strings.Contains(it, sub) {
			return true
		}
	}
	return false
}

func mountsVolume(items []string, name string) bool {
	for _, it := range items {
		if src, _, _ := strings.Cut(it, ":"); src == name {
			return true
		}
	}
	return false
}

func TestDockerSocketIsHeldOnlyByTheBrokerAndKomodo(t *testing.T) {
	doc := loadCompose(t)
	var holders []string
	for name, svc := range doc.Services {
		vols := strList(svc["volumes"])
		if hasSub(vols, "docker.sock") || hasSub(vols, "containerd.sock") || svc["privileged"] == true || svc["pid"] == "host" {
			holders = append(holders, name)
		}
		if env, ok := svc["environment"].(map[string]any); ok {
			if _, has := env["DOCKER_HOST"]; has {
				holders = append(holders, name+"(DOCKER_HOST)")
			}
		}
	}
	sort.Strings(holders)
	if got := strings.Join(holders, ","); got != "komodo-periphery,sandbox-broker" {
		t.Fatalf("docker socket holders = %s, want only komodo-periphery and sandbox-broker", got)
	}
}

func TestHousekeeperServicesAreHardenedAndIsolated(t *testing.T) {
	doc := loadCompose(t)
	hk := map[string]map[string]any{}
	for name, svc := range doc.Services {
		if strings.HasPrefix(name, "housekeeper-") {
			hk[name] = svc
		}
	}
	for _, want := range []string{"housekeeper-api", "housekeeper-poller", "housekeeper-gateway", "housekeeper-egress-proxy", "housekeeper-scheduler"} {
		if hk[want] == nil {
			t.Fatalf("service %s missing", want)
		}
	}
	for name, svc := range hk {
		if !hasSub(strList(svc["profiles"]), "housekeeper") {
			t.Errorf("%s must be in the opt-in `housekeeper` profile", name)
		}
		if svc["read_only"] != true {
			t.Errorf("%s must be read_only", name)
		}
		if !hasSub(strList(svc["cap_drop"]), "ALL") || len(strList(svc["cap_add"])) != 0 {
			t.Errorf("%s must drop ALL capabilities and add none", name)
		}
		if !hasSub(strList(svc["security_opt"]), "no-new-privileges:true") {
			t.Errorf("%s must set no-new-privileges", name)
		}
		if svc["mem_limit"] == nil {
			t.Errorf("%s has no memory limit", name)
		}
		if len(strList(svc["ports"])) != 0 {
			t.Errorf("%s must not publish ports (nothing on Caddy, the Tailnet or a public listener)", name)
		}
		if svc["network_mode"] == "host" || svc["privileged"] == true {
			t.Errorf("%s must not use host networking or privileges", name)
		}
		vols := strList(svc["volumes"])
		for _, forbidden := range []string{"docker.sock", "hermes-home", "hermes-workspaces", "age", "komodo-keys", "sandbox-toolchains"} {
			if hasSub(vols, forbidden) {
				t.Errorf("%s mounts %s", name, forbidden)
			}
		}
		if mountsVolume(vols, "broker-sock") {
			t.Errorf("%s mounts the PRODUCT broker socket", name)
		}
		// Images shared with the product stack keep their mandatory `:?` digest. Compose interpolates inactive-profile
		// services too, so the two housekeeper-only images default theirs to the all-zero placeholder (never pullable,
		// refused by `make hub-images-verify`) instead.
		img, _ := svc["image"].(string)
		mandatory := strings.Contains(img, "@${AITOWN_") && strings.Contains(img, "_DIGEST:?")
		placeholder := strings.Contains(img, "/aitown-housekeeper") && strings.Contains(img, "_DIGEST:-sha256:"+strings.Repeat("0", 64)+"}")
		if !mandatory && !placeholder {
			t.Errorf("%s image %q must be pinned by a mandatory digest variable (or the placeholder default for housekeeper-only images)", name, img)
		}
		if strings.Contains(img, "/aitown-housekeeper") && !placeholder {
			t.Errorf("%s housekeeper-only image %q must default its digest to the placeholder so compose works without the profile", name, img)
		}
		for _, n := range strList(svc["networks"]) {
			if !doc.Networks[n].Internal && n != "edge-net" {
				t.Errorf("%s is attached to non-internal network %s", name, n)
			}
		}
	}

	nets := func(name string) string { return strings.Join(strList(hk[name]["networks"]), ",") }
	want := map[string]string{
		"housekeeper-api":          "housekeeper-net,housekeeper-ops-net,internal-net",
		"housekeeper-poller":       "edge-net,housekeeper-ops-net",
		"housekeeper-gateway":      "edge-net,housekeeper-net",
		"housekeeper-egress-proxy": "edge-net,housekeeper-net",
		"housekeeper-scheduler":    "housekeeper-ops-net",
	}
	for name, w := range want {
		if got := nets(name); got != w {
			t.Errorf("%s networks = %s, want %s", name, got, w)
		}
	}
	for _, n := range []string{"housekeeper-net", "housekeeper-ops-net"} {
		if !doc.Networks[n].Internal {
			t.Errorf("network %s must be internal: true", n)
		}
	}
	// The runner network carries exactly the defect API, the gateway and the egress proxy, and never an operator
	// channel: neither the poller (Telegram token) nor the scheduler (agent/forge secrets) is on it.
	var onRunnerNet []string
	for name, svc := range doc.Services {
		if mountsAnyNet(svc, "housekeeper-net") {
			onRunnerNet = append(onRunnerNet, name)
		}
	}
	sort.Strings(onRunnerNet)
	if got := strings.Join(onRunnerNet, ","); got != "housekeeper-api,housekeeper-egress-proxy,housekeeper-gateway" {
		t.Errorf("housekeeper-net members = %s", got)
	}

	// Secrets: one env file per component, never shared.
	envFiles := func(name string) string { return strings.Join(strList(hk[name]["env_file"]), ",") }
	for name, w := range map[string]string{
		"housekeeper-api":       "./housekeeper/api.env",
		"housekeeper-poller":    "./housekeeper/poller.env",
		"housekeeper-gateway":   "./housekeeper/gateway.env",
		"housekeeper-scheduler": "./housekeeper/agent.env",
	} {
		if got := envFiles(name); got != w {
			t.Errorf("%s env_file = %q, want %q", name, got, w)
		}
	}

	// Only the broker and the scheduler share the housekeeper socket; Hermes never does and keeps its networks.
	for name, svc := range doc.Services {
		holds := mountsVolume(strList(svc["volumes"]), "housekeeper-broker-sock")
		if holds != (name == "sandbox-broker" || name == "housekeeper-scheduler") {
			t.Errorf("%s housekeeper-broker-sock mount = %v", name, holds)
		}
	}
	hermes := doc.Services["hermes"]
	if got := strings.Join(strList(hermes["networks"]), ","); got != "hermes-net,internal-net" {
		t.Errorf("hermes networks = %s: reaching the defect API must not widen them", got)
	}
	if env, _ := hermes["environment"].(map[string]any); env["AITOWN_HOUSEKEEPER_API_URL"] != "http://aitown-housekeeper-api:8080" ||
		!strings.Contains(env["NO_PROXY"].(string), "aitown-housekeeper-api") {
		t.Errorf("hermes must reach the defect API directly (URL + NO_PROXY): %v", env)
	}
	if !hasSub(strList(hermes["env_file"]), "./hermes/housekeeper-writer.env") {
		t.Error("hermes must load the optional writer token file")
	}
	for _, f := range strList(hermes["env_file"]) {
		if strings.Contains(f, "housekeeper/") {
			t.Errorf("hermes loads %s, which belongs to a housekeeper component", f)
		}
	}
}

func mountsAnyNet(svc map[string]any, name string) bool {
	for _, n := range strList(svc["networks"]) {
		if n == name {
			return true
		}
	}
	return false
}

func TestBrokerHousekeeperLimitsFitTheProductCeilings(t *testing.T) {
	doc := loadCompose(t)
	env, _ := doc.Services["sandbox-broker"]["environment"].(map[string]any)
	get := func(k string) string { s, _ := env[k].(string); return s }
	// Empty when the digest is unset, which leaves the broker's housekeeper profile disabled.
	if img := get("BROKER_HOUSEKEEPER_IMAGE"); !strings.HasPrefix(img, "${AITOWN_HOUSEKEEPER_DIGEST:+") || !strings.Contains(img, "/aitown-housekeeper@${AITOWN_HOUSEKEEPER_DIGEST}}") {
		t.Errorf("BROKER_HOUSEKEEPER_IMAGE must be the digest-pinned runner image, empty when the digest is unset: %q", img)
	}
	for k, v := range map[string]string{
		"BROKER_HOUSEKEEPER_NETWORK":        "aitown-housekeeper-net",
		"BROKER_HOUSEKEEPER_MAX_CONCURRENT": "1",
	} {
		if get(k) != v {
			t.Errorf("%s = %q, want %q", k, get(k), v)
		}
	}
	atoi := func(k string) int {
		var n int
		for _, c := range get(k) {
			if c >= '0' && c <= '9' {
				n = n*10 + int(c-'0')
			}
		}
		return n
	}
	if atoi("BROKER_HOUSEKEEPER_MEMORY_MB") > atoi("BROKER_MAX_MEMORY_MB") || atoi("BROKER_HOUSEKEEPER_PIDS") > atoi("BROKER_MAX_PIDS") {
		t.Error("a housekeeper run must not exceed a product worker's memory or PID ceiling")
	}
	if atoi("BROKER_HOUSEKEEPER_TTL_SECONDS") <= atoi("BROKER_HOUSEKEEPER_MAX_TIME_SECONDS") {
		t.Error("the container TTL must exceed the omp wall-clock budget")
	}
	// Every pinned host is a housekeeper-net service.
	for _, h := range strings.Split(get("BROKER_HOUSEKEEPER_PIN_HOSTS"), ",") {
		found := false
		for name, svc := range doc.Services {
			if svc["container_name"] == h && strings.HasPrefix(name, "housekeeper-") && mountsAnyNet(svc, "housekeeper-net") {
				found = true
			}
		}
		if !found {
			t.Errorf("pinned host %q is not a service on housekeeper-net", h)
		}
	}
}

func TestShippedHousekeeperConfigLoads(t *testing.T) {
	cfg, err := LoadConfig(repoFile(t, "hub/housekeeper/scheduler.yaml"), envLookup(map[string]string{"HOUSEKEEPER_AGENT_TOKEN": "t"}))
	if err != nil {
		t.Fatalf("scheduler.yaml: %v", err)
	}
	def := DefaultConfig()
	if cfg.IntervalSeconds != def.IntervalSeconds || cfg.MaxStartsPerDay != 12 || cfg.MaxStartsPerFingerprint != 3 || cfg.MaxConcurrent != 1 {
		t.Errorf("scheduler.yaml drifted from the ADR defaults: %+v", cfg)
	}

	gw, err := credgateway.LoadConfig(repoFile(t, "hub/housekeeper/gateway-routes.yaml"), envLookup(map[string]string{
		"HOUSEKEEPER_MINIMAX_API_KEY": "dedicated-minimax-key", "HOUSEKEEPER_ZAI_API_KEY": "dedicated-zai-key",
	}))
	if err != nil {
		t.Fatalf("gateway-routes.yaml: %v", err)
	}
	wantRoutes := map[string]struct{ env, upstream string }{
		"minimax": {"HOUSEKEEPER_MINIMAX_API_KEY", "https://api.minimax.io/anthropic"},
		"zai":     {"HOUSEKEEPER_ZAI_API_KEY", "https://api.z.ai/api/anthropic"},
	}
	if len(gw.Routes) != len(wantRoutes) {
		t.Fatalf("the housekeeper gateway must have exactly the minimax and zai routes: %+v", gw.Routes)
	}
	for _, rt := range gw.Routes {
		want, ok := wantRoutes[rt.Name]
		if !ok || rt.CredentialEnv != want.env || rt.Upstream != want.upstream || rt.Inject != credgateway.InjectBearer ||
			strings.Join(rt.Methods, ",") != "POST" || strings.Join(rt.Paths, ",") != "/v1/messages" || len(rt.Hosts) != 0 {
			t.Errorf("route %q drifted from its exact shape (POST /v1/messages, bearer, fixed upstream): %+v", rt.Name, rt)
		}
	}

	al, err := egressproxy.LoadConfig(repoFile(t, "hub/housekeeper/egress-allowlist.yaml"))
	if err != nil {
		t.Fatalf("egress-allowlist.yaml: %v", err)
	}
	if len(al.AllowedTailnetHosts) != 0 {
		t.Error("the runner must not reach Tailnet hosts")
	}
	for _, d := range al.AllowedDomains {
		if strings.Contains(d, "*") {
			t.Errorf("wildcard %q in the runner allowlist", d)
		}
	}
	for _, other := range []string{"hub/hermes/egress-allowlist.yaml", "hub/sandbox/egress-allowlist.yaml"} {
		raw, err := os.ReadFile(repoFile(t, other))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(raw), "\n") {
			// The forge hosts belong to the housekeeper allowlist only.
			if entry := strings.TrimSpace(line); strings.HasPrefix(entry, "- github.com") || strings.HasPrefix(entry, "- api.github.com") {
				t.Errorf("%s allows the forge host %q", other, entry)
			}
		}
	}
}
