package secrets

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

var (
	hkAgentTok  = strings.Repeat("a1", 32)
	hkPollerTok = strings.Repeat("b2", 32)
	hkWriterTok = strings.Repeat("c3", 32)
)

// hkValid returns valid plaintext values for each housekeeper profile, tokens and digests consistent.
func hkValid() map[string]map[string]string {
	agent, poller, writer := hkAgentTok, hkPollerTok, hkWriterTok
	return map[string]map[string]string{
		HousekeeperAPIProfile: {
			"HOUSEKEEPER_AGENT_TOKEN_SHA256":  HousekeeperTokenDigest(agent),
			"HOUSEKEEPER_POLLER_TOKEN_SHA256": HousekeeperTokenDigest(poller),
			"HOUSEKEEPER_WRITER_TOKEN_SHA256": HousekeeperTokenDigest(writer),
			"HOUSEKEEPER_OPERATOR_USER_IDS":   "1001,1002",
		},
		HousekeeperWriterProfile: {"HOUSEKEEPER_WRITER_TOKEN": writer},
		HousekeeperPollerProfile: {
			"TELEGRAM_BOT_TOKEN":         "777:housekeeper-bot-token",
			"TELEGRAM_OPERATOR_CHAT_ID":  "1001",
			"TELEGRAM_OPERATOR_USER_IDS": "1001",
			"HOUSEKEEPER_POLLER_TOKEN":   poller,
		},
		HousekeeperAgentProfile: {
			"HOUSEKEEPER_AGENT_TOKEN": agent,
			"HOUSEKEEPER_FORGE_TOKEN": "forge-push-token-value",
		},
		HousekeeperGatewayProfile: {HousekeeperMinimaxKey: "fixture-minimax-credential", HousekeeperZaiKey: "fixture-zai-credential"},
	}
}

func hkManifest(name string, v map[string]string) string {
	b, _ := yaml.Marshal(map[string]any{
		"apiVersion": "v1", "kind": "Secret",
		"metadata":   map[string]string{"name": name},
		"type":       "Opaque",
		"stringData": v,
	})
	return string(b)
}

func clone(v map[string]string) map[string]string {
	out := make(map[string]string, len(v))
	for k, val := range v {
		out[k] = val
	}
	return out
}

func TestHousekeeperCatalogDestinations(t *testing.T) {
	want := map[string]string{
		HousekeeperAPIProfile:     config.HubStackDir + "/housekeeper/api.env",
		HousekeeperWriterProfile:  config.HubStackDir + "/hermes/housekeeper-writer.env",
		HousekeeperPollerProfile:  config.HubStackDir + "/housekeeper/poller.env",
		HousekeeperAgentProfile:   config.HubStackDir + "/housekeeper/agent.env",
		HousekeeperGatewayProfile: config.HubStackDir + "/housekeeper/gateway.env",
	}
	seen := map[string]bool{}
	for _, p := range Catalog("/repo") {
		dest, ok := want[p.Name]
		if !ok {
			if p.Optional {
				t.Errorf("unexpected optional profile %s", p.Name)
			}
			continue
		}
		seen[p.Name] = true
		if p.RemoteDest != dest || p.Target != "hub" || p.Kind != "hub-env" || !p.Optional {
			t.Errorf("%s = %+v, want dest %s, hub hub-env optional", p.Name, p, dest)
		}
		if base := filepath.Base(p.FilePath); base != p.Name+".sops.yaml" {
			t.Errorf("%s file %s", p.Name, base)
		}
	}
	if len(seen) != len(want) {
		t.Fatalf("catalog is missing housekeeper profiles: %v", seen)
	}
	// No other profile (and not Hermes' placeholder file) may share a destination with a housekeeper profile.
	for _, p := range Catalog("/repo") {
		if _, hk := want[p.Name]; hk {
			continue
		}
		for name, dest := range want {
			if p.RemoteDest == dest {
				t.Errorf("%s shares the destination of %s", p.Name, name)
			}
		}
	}
	if HermesGatewayEnvDest == HousekeeperWriterEnvDest {
		t.Fatal("Hermes placeholder file and writer token file must differ")
	}
}

func TestHousekeeperExamplesParseAndMatchContract(t *testing.T) {
	root := filepath.Join("..", "..")
	for name, spec := range housekeeperSpecs {
		raw, err := os.ReadFile(filepath.Join(root, "secrets", "examples", name+".example.yaml"))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var doc struct {
			API      string `yaml:"apiVersion"`
			Kind     string
			Type     string
			Metadata struct{ Name string }
			Data     map[string]string `yaml:"stringData"`
		}
		if err := yaml.Unmarshal(raw, &doc); err != nil || doc.API != "v1" || doc.Kind != "Secret" || doc.Type != "Opaque" || doc.Metadata.Name != name {
			t.Fatalf("%s: example is not the expected Secret (%v, %+v)", name, err, doc)
		}
		for _, k := range spec.required {
			if _, ok := doc.Data[k]; !ok {
				t.Errorf("%s: example lacks required %s", name, k)
			}
		}
		allowed := map[string]bool{}
		for _, k := range append(append([]string{}, spec.required...), spec.optional...) {
			allowed[k] = true
		}
		for k := range doc.Data {
			if !allowed[k] {
				t.Errorf("%s: example key %s is outside the contract", name, k)
			}
		}
		if _, err := formatHubEnv(string(raw)); err != nil {
			t.Errorf("%s: example does not format as an env file: %v", name, err)
		}
		// An unedited template must be refused: nothing may ship placeholders to the Hub.
		if _, err := ValidateHousekeeperProfile(name, string(raw)); err == nil || !strings.Contains(err.Error(), "placeholder") {
			t.Errorf("%s: unedited example was accepted or failed for another reason: %v", name, err)
		}
		// Filled with valid values (and the optional keys the example documents), it validates.
		if _, err := ValidateHousekeeperProfile(name, hkManifest(name, hkValid()[name])); err != nil {
			t.Errorf("%s: valid profile rejected: %v", name, err)
		}
	}
}

func TestHousekeeperAPIOptionalKeysAccepted(t *testing.T) {
	v := clone(hkValid()[HousekeeperAPIProfile])
	v["HOUSEKEEPER_MAX_LEASES_PER_FINGERPRINT"] = "3"
	v["HOUSEKEEPER_MAX_LEASES_PER_DAY"] = "10"
	v["HOUSEKEEPER_MAX_CONCURRENT"] = "1"
	v["HOUSEKEEPER_COMMENT_MAX_CHARS"] = "4000"
	v["HOUSEKEEPER_LEASE_TTL_MAX_S"] = "3600"
	v["HOUSEKEEPER_FORGE_REPO"] = "owner/repo"
	v["HOUSEKEEPER_FORGE_READ_TOKEN"] = "read-only-token-value"
	if _, err := ValidateHousekeeperProfile(HousekeeperAPIProfile, hkManifest(HousekeeperAPIProfile, v)); err != nil {
		t.Fatalf("full API profile rejected: %v", err)
	}
}

func TestValidateHousekeeperProfileRejects(t *testing.T) {
	mut := func(profile string, f func(map[string]string)) string {
		v := clone(hkValid()[profile])
		f(v)
		return hkManifest(profile, v)
	}
	cases := []struct {
		name, profile, plain, want string
	}{
		{"api digest not hex", HousekeeperAPIProfile, mut(HousekeeperAPIProfile, func(v map[string]string) { v["HOUSEKEEPER_AGENT_TOKEN_SHA256"] = "abc" }), "HOUSEKEEPER_AGENT_TOKEN_SHA256"},
		{"api digest uppercase", HousekeeperAPIProfile, mut(HousekeeperAPIProfile, func(v map[string]string) {
			v["HOUSEKEEPER_AGENT_TOKEN_SHA256"] = strings.ToUpper(v["HOUSEKEEPER_AGENT_TOKEN_SHA256"])
		}), "lowercase"},
		{"api shared digest", HousekeeperAPIProfile, mut(HousekeeperAPIProfile, func(v map[string]string) {
			v["HOUSEKEEPER_POLLER_TOKEN_SHA256"] = v["HOUSEKEEPER_AGENT_TOKEN_SHA256"]
		}), "must differ"},
		{"api missing operators", HousekeeperAPIProfile, mut(HousekeeperAPIProfile, func(v map[string]string) { delete(v, "HOUSEKEEPER_OPERATOR_USER_IDS") }), "missing"},
		{"api bad operator id", HousekeeperAPIProfile, mut(HousekeeperAPIProfile, func(v map[string]string) { v["HOUSEKEEPER_OPERATOR_USER_IDS"] = "1001,@me" }), "numeric Telegram user ids"},
		{"api duplicate operator", HousekeeperAPIProfile, mut(HousekeeperAPIProfile, func(v map[string]string) { v["HOUSEKEEPER_OPERATOR_USER_IDS"] = "1001,1001" }), "twice"},
		{"api bad cap", HousekeeperAPIProfile, mut(HousekeeperAPIProfile, func(v map[string]string) { v["HOUSEKEEPER_MAX_LEASES_PER_DAY"] = "0" }), "positive integer"},
		{"api forge repo without token", HousekeeperAPIProfile, mut(HousekeeperAPIProfile, func(v map[string]string) { v["HOUSEKEEPER_FORGE_REPO"] = "o/r" }), "both or neither"},
		{"api forge token without repo", HousekeeperAPIProfile, mut(HousekeeperAPIProfile, func(v map[string]string) { v["HOUSEKEEPER_FORGE_READ_TOKEN"] = "tok-value-1234" }), "both or neither"},
		{"api bad forge repo", HousekeeperAPIProfile, mut(HousekeeperAPIProfile, func(v map[string]string) {
			v["HOUSEKEEPER_FORGE_REPO"], v["HOUSEKEEPER_FORGE_READ_TOKEN"] = "https://x/y", "tok-value-1234"
		}), "<owner>/<repo>"},
		{"api holds telegram token", HousekeeperAPIProfile, mut(HousekeeperAPIProfile, func(v map[string]string) { v["TELEGRAM_BOT_TOKEN"] = "1:x" }), "outside its contract"},
		{"api holds llm key", HousekeeperAPIProfile, mut(HousekeeperAPIProfile, func(v map[string]string) { v["ANTHROPIC_API_KEY"] = "k" }), "outside its contract"},
		{"api empty optional", HousekeeperAPIProfile, mut(HousekeeperAPIProfile, func(v map[string]string) { v["HOUSEKEEPER_MAX_CONCURRENT"] = "" }), "empty"},
		{"writer short token", HousekeeperWriterProfile, mut(HousekeeperWriterProfile, func(v map[string]string) { v["HOUSEKEEPER_WRITER_TOKEN"] = "short-token" }), "64 hex"},
		{"writer extra key", HousekeeperWriterProfile, mut(HousekeeperWriterProfile, func(v map[string]string) { v["HOUSEKEEPER_AGENT_TOKEN"] = hkAgentTok }), "outside its contract"},
		{"poller bad bot", HousekeeperPollerProfile, mut(HousekeeperPollerProfile, func(v map[string]string) { v["TELEGRAM_BOT_TOKEN"] = "not-a-bot-token" }), "BotFather"},
		{"poller bad chat", HousekeeperPollerProfile, mut(HousekeeperPollerProfile, func(v map[string]string) { v["TELEGRAM_OPERATOR_CHAT_ID"] = "chat" }), "chat id"},
		{"poller zero user", HousekeeperPollerProfile, mut(HousekeeperPollerProfile, func(v map[string]string) { v["TELEGRAM_OPERATOR_USER_IDS"] = "0" }), "user ids"},
		{"poller missing token", HousekeeperPollerProfile, mut(HousekeeperPollerProfile, func(v map[string]string) { delete(v, "HOUSEKEEPER_POLLER_TOKEN") }), "missing"},
		{"poller api url is config not secret", HousekeeperPollerProfile, mut(HousekeeperPollerProfile, func(v map[string]string) { v["HOUSEKEEPER_API_URL"] = "http://x" }), "outside its contract"},
		{"agent missing forge", HousekeeperAgentProfile, mut(HousekeeperAgentProfile, func(v map[string]string) { delete(v, "HOUSEKEEPER_FORGE_TOKEN") }), "missing"},
		{"agent llm key", HousekeeperAgentProfile, mut(HousekeeperAgentProfile, func(v map[string]string) { v["OPENAI_API_KEY"] = "sk-12345678901234567" }), "outside its contract"},
		{"agent telegram", HousekeeperAgentProfile, mut(HousekeeperAgentProfile, func(v map[string]string) { v["TELEGRAM_BOT_TOKEN"] = "1:x" }), "outside its contract"},
		{"agent age key", HousekeeperAgentProfile, mut(HousekeeperAgentProfile, func(v map[string]string) { v["SOPS_AGE_KEY"] = "AGE-SECRET-KEY-1" }), "outside its contract"},
		{"gateway short key", HousekeeperGatewayProfile, mut(HousekeeperGatewayProfile, func(v map[string]string) { v[HousekeeperMinimaxKey] = "short" }), "at least"},
		{"gateway short zai key", HousekeeperGatewayProfile, mut(HousekeeperGatewayProfile, func(v map[string]string) { v[HousekeeperZaiKey] = "short" }), "at least"},
		{"gateway same key twice", HousekeeperGatewayProfile, mut(HousekeeperGatewayProfile, func(v map[string]string) { v[HousekeeperZaiKey] = v[HousekeeperMinimaxKey] }), "different keys"},
		{"gateway legacy llm key", HousekeeperGatewayProfile, mut(HousekeeperGatewayProfile, func(v map[string]string) { v["HOUSEKEEPER_LLM_API_KEY"] = "fixture-legacy-credential" }), "no longer accepts HOUSEKEEPER_LLM_API_KEY"},
		{"gateway only legacy llm key", HousekeeperGatewayProfile, hkManifest(HousekeeperGatewayProfile, map[string]string{"HOUSEKEEPER_LLM_API_KEY": "fixture-legacy-credential"}), "HOUSEKEEPER_MINIMAX_API_KEY"},
		{"gateway without any key", HousekeeperGatewayProfile, hkManifest(HousekeeperGatewayProfile, map[string]string{}), "Secret manifest"},
		{"gateway second key", HousekeeperGatewayProfile, mut(HousekeeperGatewayProfile, func(v map[string]string) { v["ANTHROPIC_API_KEY"] = "sk-ant-1234567890123456" }), "outside its contract"},
		{"gateway telegram route", HousekeeperGatewayProfile, mut(HousekeeperGatewayProfile, func(v map[string]string) { v["TELEGRAM_BOT_TOKEN"] = "1:xxxxxxxx" }), "outside its contract"},
		{"not a manifest", HousekeeperGatewayProfile, "HOUSEKEEPER_MINIMAX_API_KEY=fixture-minimax-credential\n", "Secret manifest"},
	}
	for _, tc := range cases {
		_, err := ValidateHousekeeperProfile(tc.profile, tc.plain)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: want error containing %q, got %v", tc.name, tc.want, err)
			continue
		}
		// Errors name keys, never values.
		for _, secret := range []string{hkAgentTok, hkPollerTok, hkWriterTok, "fixture-minimax-credential", "fixture-zai-credential", "fixture-legacy-credential", "777:housekeeper-bot-token", "forge-push-token-value"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s: error leaks a secret value: %v", tc.name, err)
			}
		}
	}
	if _, err := ValidateHousekeeperProfile("hub-core", "x"); err == nil {
		t.Error("a non-housekeeper profile must not validate as one")
	}
}

func TestHousekeeperTokenDigest(t *testing.T) {
	// printf %s abc | sha256sum
	if got := HousekeeperTokenDigest("abc"); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("digest = %s", got)
	}
}

func TestHermesGatewayEnvNeverDerivesFromHousekeeperGateway(t *testing.T) {
	for k, pairs := range gatewayBindings {
		if strings.HasPrefix(k, "HOUSEKEEPER_") {
			t.Errorf("gatewayBindings routes %s to Hermes", k)
		}
		for _, p := range pairs {
			if strings.HasPrefix(p.key, "HOUSEKEEPER_") {
				t.Errorf("Hermes would receive %s", p.key)
			}
		}
	}
	for _, names := range GatewayCredentialNames() {
		if strings.HasPrefix(names, "HOUSEKEEPER_") {
			t.Errorf("setup wizard would prompt for %s", names)
		}
	}
	// The shared gateway profile refuses the housekeeper keys outright: they cannot be smuggled into the Hermes path.
	for _, key := range []string{HousekeeperMinimaxKey, HousekeeperZaiKey, "HOUSEKEEPER_LLM_API_KEY"} {
		if _, err := HermesGatewayEnv(hkManifest(CredentialGatewayProfile, map[string]string{key: "fixture-housekeeper-credential"})); err == nil || !strings.Contains(err.Error(), key) {
			t.Fatalf("hub-credential-gateway accepted %s: %v", key, err)
		}
	}
}

type hkHarness struct {
	repo    string
	plains  map[string]string // sops file base name -> plaintext
	streams map[string]string // destination path -> content
	ssh     int
	runner  CommandRunner
	client  *sshx.Client
}

func newHKHarness(t *testing.T) *hkHarness {
	t.Helper()
	h := &hkHarness{repo: t.TempDir(), plains: map[string]string{}, streams: map[string]string{}}
	if err := os.MkdirAll(filepath.Join(h.repo, "secrets"), 0o750); err != nil {
		t.Fatal(err)
	}
	h.runner = func(_ context.Context, name string, args []string, _ io.Reader) (string, string, error) {
		if name != "sops" || len(args) < 2 || args[0] != "-d" {
			t.Fatalf("unexpected call %s %v", name, args)
		}
		plain, ok := h.plains[filepath.Base(args[1])]
		if !ok {
			t.Fatalf("no plaintext for %s", args[1])
		}
		return plain, "", nil
	}
	h.client = sshx.NewClient(config.ExampleConfig())
	h.client.RunCmd = func(_ context.Context, _ string, args []string, stdin io.Reader) (string, string, error) {
		raw, _ := io.ReadAll(stdin)
		h.ssh++
		cmd := args[len(args)-1]
		for _, p := range Catalog(h.repo) {
			if strings.Contains(cmd, `"`+p.RemoteDest+`"`) || strings.Contains(cmd, p.RemoteDest) {
				h.streams[p.RemoteDest] = string(raw)
			}
		}
		if strings.Contains(cmd, HermesGatewayEnvDest) {
			h.streams[HermesGatewayEnvDest] = string(raw)
		}
		return "", "", nil
	}
	return h
}

func (h *hkHarness) put(t *testing.T, name, plain string) {
	t.Helper()
	p, err := FindProfile(h.repo, name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.FilePath, []byte("enc"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.plains[filepath.Base(p.FilePath)] = plain
}

func (h *hkHarness) putAll(t *testing.T, vals map[string]map[string]string) {
	t.Helper()
	for name, v := range vals {
		h.put(t, name, hkManifest(name, v))
	}
}

func TestApplyStreamsEachHousekeeperProfileToItsOwnFileOnly(t *testing.T) {
	h := newHKHarness(t)
	vals := hkValid()
	h.putAll(t, vals)
	h.put(t, CredentialGatewayProfile, hkManifest(CredentialGatewayProfile, map[string]string{"TELEGRAM_BOT_TOKEN": "123456:hermes-bot-token"}))

	results, err := Apply(context.Background(), h.runner, h.client, "hub", h.repo, false)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	applied := map[string]bool{}
	for _, r := range results {
		if r.Status == "applied" {
			applied[r.Profile] = true
		}
		if r.Status == "skipped" && IsHousekeeperProfile(r.Profile) {
			t.Errorf("absent optional profile reported as skipped noise: %+v", r)
		}
	}
	for name := range vals {
		if !applied[name] {
			t.Errorf("%s was not applied", name)
		}
	}
	dests := map[string]string{
		HousekeeperAPIProfile:     HousekeeperEnvDir + "/api.env",
		HousekeeperWriterProfile:  HousekeeperWriterEnvDest,
		HousekeeperPollerProfile:  HousekeeperEnvDir + "/poller.env",
		HousekeeperAgentProfile:   HousekeeperEnvDir + "/agent.env",
		HousekeeperGatewayProfile: HousekeeperEnvDir + "/gateway.env",
	}
	for name, dest := range dests {
		body := h.streams[dest]
		if body == "" {
			t.Fatalf("%s: nothing streamed to %s", name, dest)
		}
		for k, v := range vals[name] {
			if !strings.Contains(body, k+"="+v+"\n") {
				t.Errorf("%s: %s missing %s", name, dest, k)
			}
		}
		// Every other housekeeper secret stays out of this file.
		for other, ov := range vals {
			if other == name {
				continue
			}
			for k, v := range ov {
				if len(v) >= 20 && strings.Contains(body, v) {
					t.Errorf("%s leaked %s.%s", dest, other, k)
				}
			}
		}
	}
	// Hermes' placeholder file is derived from the credential gateway profile alone: no housekeeper value reaches it.
	hermes := h.streams[HermesGatewayEnvDest]
	if !strings.Contains(hermes, "TELEGRAM_BOT_TOKEN=0:"+CredentialPlaceholder) {
		t.Fatalf("Hermes placeholder file not derived: %q", hermes)
	}
	if strings.Contains(hermes, "HOUSEKEEPER") || strings.Contains(hermes, "fixture-minimax-credential") || strings.Contains(hermes, "fixture-zai-credential") {
		t.Fatalf("Hermes placeholder file mentions the housekeeper: %q", hermes)
	}
	// Only the writer token may land in Hermes' directory.
	for dest, body := range h.streams {
		if strings.HasPrefix(dest, config.HubStackDir+"/hermes/") && dest != HermesGatewayEnvDest && dest != HousekeeperWriterEnvDest && strings.Contains(body, "HOUSEKEEPER") {
			t.Errorf("housekeeper values written to Hermes file %s", dest)
		}
	}
}

func TestApplyHousekeeperGatewayProfileDerivesNothingForHermes(t *testing.T) {
	h := newHKHarness(t)
	h.put(t, HousekeeperGatewayProfile, hkManifest(HousekeeperGatewayProfile, hkValid()[HousekeeperGatewayProfile]))
	if _, err := Apply(context.Background(), h.runner, h.client, "hub", h.repo, false); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if h.ssh != 1 || h.streams[HousekeeperEnvDir+"/gateway.env"] == "" {
		t.Fatalf("expected exactly one stream to gateway.env, got %d: %v", h.ssh, h.streams)
	}
	if _, ok := h.streams[HermesGatewayEnvDest]; ok {
		t.Fatal("Hermes placeholder file was derived from the housekeeper gateway profile")
	}
}

func TestApplyHousekeeperFailsClosedBeforeStreaming(t *testing.T) {
	mutate := func(t *testing.T, f func(map[string]map[string]string)) *hkHarness {
		h := newHKHarness(t)
		vals := hkValid()
		f(vals)
		h.putAll(t, vals)
		h.put(t, "hub-core", "HEADSCALE=1\n")
		return h
	}
	cases := []struct {
		name, want string
		f          func(map[string]map[string]string)
	}{
		{"agent token differs from digest", "does not match HOUSEKEEPER_AGENT_TOKEN_SHA256", func(v map[string]map[string]string) {
			v[HousekeeperAgentProfile]["HOUSEKEEPER_AGENT_TOKEN"] = strings.Repeat("d", 64)
		}},
		{"poller token differs from digest", "does not match HOUSEKEEPER_POLLER_TOKEN_SHA256", func(v map[string]map[string]string) {
			v[HousekeeperPollerProfile]["HOUSEKEEPER_POLLER_TOKEN"] = strings.Repeat("d", 64)
		}},
		{"writer token differs from digest", "does not match HOUSEKEEPER_WRITER_TOKEN_SHA256", func(v map[string]map[string]string) {
			v[HousekeeperWriterProfile]["HOUSEKEEPER_WRITER_TOKEN"] = strings.Repeat("d", 64)
		}},
		{"push token equals read token", "must be different credentials", func(v map[string]map[string]string) {
			v[HousekeeperAPIProfile]["HOUSEKEEPER_FORGE_REPO"] = "owner/repo"
			v[HousekeeperAPIProfile]["HOUSEKEEPER_FORGE_READ_TOKEN"] = v[HousekeeperAgentProfile]["HOUSEKEEPER_FORGE_TOKEN"]
		}},
		{"stray key in agent profile", "outside its contract", func(v map[string]map[string]string) {
			v[HousekeeperAgentProfile]["ANTHROPIC_API_KEY"] = "sk-ant-1234567890123456"
		}},
		{"gateway keeps the removed single key", "no longer accepts HOUSEKEEPER_LLM_API_KEY", func(v map[string]map[string]string) {
			v[HousekeeperGatewayProfile] = map[string]string{"HOUSEKEEPER_LLM_API_KEY": "fixture-legacy-credential"}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := mutate(t, tc.f)
			_, err := Apply(context.Background(), h.runner, h.client, "hub", h.repo, false)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
			if h.ssh != 0 {
				t.Fatalf("%d streams happened before validation failed", h.ssh)
			}
		})
	}
}

func TestApplyRejectsHousekeeperKeyThatHermesAlsoHolds(t *testing.T) {
	for _, key := range []string{HousekeeperMinimaxKey, HousekeeperZaiKey} {
		h := newHKHarness(t)
		h.put(t, HousekeeperGatewayProfile, hkManifest(HousekeeperGatewayProfile, hkValid()[HousekeeperGatewayProfile]))
		h.put(t, CredentialGatewayProfile, hkManifest(CredentialGatewayProfile, map[string]string{"OPENAI_API_KEY": hkValid()[HousekeeperGatewayProfile][key]}))
		_, err := Apply(context.Background(), h.runner, h.client, "hub", h.repo, true)
		if err == nil || !strings.Contains(err.Error(), key) || !strings.Contains(err.Error(), "dedicated") {
			t.Fatalf("%s shared with the Hermes gateway was accepted: %v", key, err)
		}
		if strings.Contains(err.Error(), hkValid()[HousekeeperGatewayProfile][key]) {
			t.Fatalf("error leaks the key value: %v", err)
		}
	}
}

func TestApplyRejectsPollerReusingTheHermesBot(t *testing.T) {
	h := newHKHarness(t)
	h.putAll(t, map[string]map[string]string{HousekeeperPollerProfile: hkValid()[HousekeeperPollerProfile]})
	h.put(t, CredentialGatewayProfile, hkManifest(CredentialGatewayProfile, map[string]string{"TELEGRAM_BOT_TOKEN": "777:housekeeper-bot-token"}))
	_, err := Apply(context.Background(), h.runner, h.client, "hub", h.repo, true)
	if err == nil || !strings.Contains(err.Error(), "distinct from the Hermes bot") {
		t.Fatalf("poller sharing the Hermes bot token was accepted: %v", err)
	}
}

func TestApplyHousekeeperDryRunNeedsNoSSH(t *testing.T) {
	h := newHKHarness(t)
	h.putAll(t, hkValid())
	results, err := Apply(context.Background(), h.runner, nil, "hub", h.repo, true)
	if err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	dry := 0
	for _, r := range results {
		if r.Status == "dry-run" && IsHousekeeperProfile(r.Profile) {
			dry++
		}
		if r.Status == "applied" {
			t.Errorf("dry-run applied %+v", r)
		}
	}
	if dry != 5 {
		t.Fatalf("expected 5 housekeeper dry-run results, got %+v", results)
	}
}

func TestApplyRejectsHousekeeperKeysInHermesEnvProfile(t *testing.T) {
	h := newHKHarness(t)
	h.put(t, "hub-hermes-env", hkManifest("hermes-runtime", map[string]string{
		"AITOWN_FORGEJO_LEAD_TOKEN": "lead",
		"HOUSEKEEPER_WRITER_TOKEN":  hkWriterTok,
	}))
	_, err := Apply(context.Background(), h.runner, h.client, "hub", h.repo, false)
	if err == nil || !strings.Contains(err.Error(), "HOUSEKEEPER_WRITER_TOKEN") {
		t.Fatalf("hub-hermes-env accepted a housekeeper key: %v", err)
	}
	if h.ssh != 0 {
		t.Fatal("hub-hermes-env was streamed despite the housekeeper key")
	}
}

func TestEncryptFileValidatesHousekeeperProfilesBeforeSops(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "plain.yaml")
	if err := os.WriteFile(src, []byte(hkManifest(HousekeeperAgentProfile, map[string]string{"HOUSEKEEPER_AGENT_TOKEN": "short"})), 0o600); err != nil {
		t.Fatal(err)
	}
	prof, _ := FindProfile(dir, HousekeeperAgentProfile)
	called := false
	runner := func(context.Context, string, []string, io.Reader) (string, string, error) {
		called = true
		return "", "", nil
	}
	if err := EncryptFile(context.Background(), runner, prof, src, "age1xyz"); err == nil {
		t.Fatal("invalid housekeeper source was encrypted")
	}
	if called {
		t.Fatal("sops ran on an invalid housekeeper profile")
	}
}

func TestHousekeeperProfilesAreNeverPrepared(t *testing.T) {
	repo := setupPrepareRepo(t)
	for _, opts := range []PrepareOptions{{Repo: repo}, {Repo: repo, Bootstrap: true}, {Repo: repo, Cloudflared: true}} {
		items, err := MissingProfiles(opts)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			if IsHousekeeperProfile(it.Profile) {
				t.Fatalf("setup wizards must not prompt for %s", it.Profile)
			}
		}
	}
}

func TestHousekeeperGatewayProfileAcceptsEitherProviderKeyAlone(t *testing.T) {
	for _, key := range []string{HousekeeperMinimaxKey, HousekeeperZaiKey} {
		v, err := ValidateHousekeeperProfile(HousekeeperGatewayProfile, hkManifest(HousekeeperGatewayProfile, map[string]string{key: "fixture-single-credential"}))
		if err != nil || len(v) != 1 {
			t.Errorf("%s alone: %v %v", key, v, err)
		}
	}
}
