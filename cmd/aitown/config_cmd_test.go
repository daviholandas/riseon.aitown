package main

import (
	"bufio"
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/config"
)

func TestBuildInitConfigDerivesEverythingFromTheDomain(t *testing.T) {
	cfg, err := buildInitConfig(initInput{
		Domain: "Town.Example.org", HubHost: "203.0.113.10", SpokeHost: "203.0.113.20",
		SSHUser: "root", SSHKey: "~/.ssh/town_ed25519", ForgeOrg: "town", HubVPSID: "11", SpokeVPSID: "22", ZoneID: "zone",
	})
	if err != nil {
		t.Fatalf("buildInitConfig: %v", err)
	}
	for key, want := range map[string]string{
		"domain": "town.example.org", "internal_domain": "internal.town.example.org",
		"headscale.url": "https://headscale.town.example.org", "headscale.base_domain": "internal.town.example.org",
		"forge.url": "https://forge.internal.town.example.org", "forge.org": "town",
		"hub.host": "203.0.113.10", "spoke.host": "203.0.113.20", "hub.ssh_user": "root", "spoke.ssh_user": "root",
		"provider.hub_vps_id": "11", "provider.spoke_vps_id": "22", "dns.zone_id": "zone",
	} {
		if got, _ := cfg.Get(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

func TestBuildInitConfigWithoutAnswersKeepsTheDocumentedPlaceholders(t *testing.T) {
	cfg, err := buildInitConfig(initInput{})
	if err != nil {
		t.Fatal(err)
	}
	if want := config.ExampleConfig(); cfg != want {
		t.Fatalf("no flags must give the example config\n got %+v\nwant %+v", cfg, want)
	}
}

func TestBuildInitConfigWithADomainNamesTheNodesByTheirTailnetNames(t *testing.T) {
	cfg, err := buildInitConfig(initInput{Domain: "town.example.org"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Hub.Host != "hub.internal.town.example.org" || cfg.Spoke.Host != "spoke.internal.town.example.org" {
		t.Fatalf("unexpected default hosts %q / %q", cfg.Hub.Host, cfg.Spoke.Host)
	}
}

func TestBuildInitConfigGithubForgeDropsTheForgejoPlaceholderURL(t *testing.T) {
	cfg, err := buildInitConfig(initInput{Domain: "town.example.org", ForgeProvider: "github"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Forge.Provider != "github" || cfg.Forge.URL != "" {
		t.Fatalf("github forge must not keep a Forgejo URL: %+v", cfg.Forge)
	}
}

func TestBuildInitConfigRejectsBadInput(t *testing.T) {
	for name, in := range map[string]initInput{
		"bad domain":         {Domain: "not a domain"},
		"same node twice":    {HubHost: "203.0.113.10", SpokeHost: "203.0.113.10"},
		"unknown provider":   {Provider: "aws"},
		"unknown dns":        {DNSProvider: "route53"},
		"unknown forge":      {ForgeProvider: "gitlab"},
		"hub without a host": {HubHost: "has space"},
	} {
		if name == "hub without a host" {
			// A space is not rejected by Validate; the prompt and the flags rely on validHost for it.
			if validHost(in.HubHost) == nil {
				t.Errorf("%s: validHost must reject %q", name, in.HubHost)
			}
			continue
		}
		if _, err := buildInitConfig(in); err == nil {
			t.Errorf("%s: buildInitConfig should fail", name)
		}
	}
}

func TestPromptInitAsksOnlyForWhatIsMissingAndRepeatsInvalidAnswers(t *testing.T) {
	in := initInput{HubHost: "203.0.113.10"} // given as a flag: never asked
	input := strings.Join([]string{"not a domain", "town.example.org", "203.0.113.20", "", ""}, "\n") + "\n"
	var out bytes.Buffer
	if err := promptInit(&in, bufio.NewReader(strings.NewReader(input)), &out, nil); err != nil {
		t.Fatalf("promptInit: %v", err)
	}
	if in.Domain != "town.example.org" || in.HubHost != "203.0.113.10" || in.SpokeHost != "203.0.113.20" {
		t.Fatalf("unexpected answers: %+v", in)
	}
	if in.SSHUser != promptDefaultSSHUser || in.SSHKey != promptDefaultSSHKey {
		t.Fatalf("empty answers must take the defaults: %+v", in)
	}
	if strings.Contains(out.String(), "Hub address") {
		t.Fatal("the Hub address was given as a flag and must not be asked")
	}
	if !strings.Contains(out.String(), `"not a domain" is not a domain`) {
		t.Fatalf("an invalid answer must be explained, got:\n%s", out.String())
	}
}

func TestPromptInitStopsWhenInputCloses(t *testing.T) {
	in := initInput{}
	err := promptInit(&in, bufio.NewReader(strings.NewReader("town.example.org\n")), &bytes.Buffer{}, nil)
	if err != errPromptAborted {
		t.Fatalf("want errPromptAborted, got %v", err)
	}
}

// withConfigPath points the CLI at a throwaway config and restores every global the commands read.
func withConfigPath(t *testing.T, cfg *config.Config) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "aitown", "config.yaml")
	oldConfig, oldJSON, oldIn, oldForce := flagConfig, flagJSON, initIn, initForce
	t.Cleanup(func() { flagConfig, flagJSON, initIn, initForce = oldConfig, oldJSON, oldIn, oldForce })
	flagConfig, flagJSON, initIn, initForce = path, false, initInput{}, false
	if cfg != nil {
		if err := config.Save(path, *cfg); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func TestInitNeverOverwritesWithoutForce(t *testing.T) {
	example := config.ExampleConfig()
	path := withConfigPath(t, &example)
	if err := config.Save(path, mustApplyDomain(t, "kept.example.org")); err != nil {
		t.Fatal(err)
	}
	initIn = initInput{Domain: "other.example.org"}
	if err := initCmd.RunE(initCmd, nil); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("init must refuse to replace an existing file, got %v", err)
	}
	if kept, _ := config.Load(path); kept.Domain != "kept.example.org" {
		t.Fatalf("the existing config was changed: %q", kept.Domain)
	}
	initForce = true
	if err := initCmd.RunE(initCmd, nil); err != nil {
		t.Fatalf("init --force: %v", err)
	}
	if replaced, _ := config.Load(path); replaced.Domain != "other.example.org" {
		t.Fatalf("--force must replace the file, got %q", replaced.Domain)
	}
}

func TestInitWritesAFreshFileFromFlags(t *testing.T) {
	path := withConfigPath(t, nil)
	initIn = initInput{Domain: "town.example.org", HubHost: "203.0.113.10", SpokeHost: "203.0.113.20", SSHUser: "root"}
	if err := initCmd.RunE(initCmd, nil); err != nil {
		t.Fatalf("init: %v", err)
	}
	cfg, err := config.Load(path)
	if err != nil || cfg.Hub.Host != "203.0.113.10" || cfg.Hub.SSHUser != "root" || cfg.InternalDomain != "internal.town.example.org" {
		t.Fatalf("unexpected config %+v err=%v", cfg, err)
	}
}

func mustApplyDomain(t *testing.T, domain string) config.Config {
	t.Helper()
	cfg := config.ExampleConfig()
	if err := cfg.ApplyDomain(domain); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestConfigSetChangesOnlyTheNamedKeysAndOnlyWhenTheResultIsValid(t *testing.T) {
	example := config.ExampleConfig()
	path := withConfigPath(t, &example)

	if err := configSetCmd.RunE(configSetCmd, []string{"hub.host=203.0.113.9", "provider.hub_vps_id=77"}); err != nil {
		t.Fatalf("config set: %v", err)
	}
	cfg, _ := config.Load(path)
	if cfg.Hub.Host != "203.0.113.9" || cfg.Provider.HubVPSID != "77" || cfg.Spoke.Host != example.Spoke.Host {
		t.Fatalf("unexpected config after set: %+v", cfg)
	}

	before, _ := config.Load(path)
	for name, args := range map[string][]string{
		"unknown key":      {"hub.nope=1"},
		"no equals":        {"hub.host"},
		"read-only":        {"version=9"},
		"breaks the rules": {"spoke.host=203.0.113.9"}, // same node as the hub
		"half applied":     {"spoke.ssh_user=root", "ssh.port=abc"},
	} {
		if err := configSetCmd.RunE(configSetCmd, args); err == nil {
			t.Errorf("%s: config set should fail", name)
		}
		if after, _ := config.Load(path); after != before {
			t.Errorf("%s: a failed set must not change the file\n before %+v\n after  %+v", name, before, after)
		}
	}
}

func TestRecordConfigWritesOnlyRealChanges(t *testing.T) {
	example := config.ExampleConfig()
	path := withConfigPath(t, &example)

	keys, err := recordConfig(func(c *config.Config) []string {
		node, name := nodeConfig(c, "spoke")
		node.TailscaleIP = "100.64.0.2"
		return []string{name + ".tailscale_ip"}
	})
	if err != nil || len(keys) != 1 || keys[0] != "spoke.tailscale_ip" {
		t.Fatalf("recordConfig: keys=%v err=%v", keys, err)
	}
	if cfg, _ := config.Load(path); cfg.Spoke.TailscaleIP != "100.64.0.2" || cfg.Hub.TailscaleIP != "" {
		t.Fatalf("the spoke address must be recorded and the hub left alone: %+v", cfg)
	}
	if keys, err := recordConfig(func(*config.Config) []string { return nil }); err != nil || keys != nil {
		t.Fatalf("an unchanged config must not be rewritten: keys=%v err=%v", keys, err)
	}

	flagConfig = filepath.Join(t.TempDir(), "missing.yaml")
	if _, err := recordConfig(func(*config.Config) []string { return []string{"x"} }); err == nil {
		t.Fatal("a missing config must be reported so the caller can warn")
	}
}

func TestConfigCommandsAreRegistered(t *testing.T) {
	names := map[string]bool{}
	for _, c := range rootCmd.Commands() {
		names[c.Name()] = true
	}
	if !names["config"] {
		t.Fatal("rootCmd lacks the config command")
	}
	sub := map[string]bool{}
	for _, c := range configCmd.Commands() {
		sub[c.Name()] = true
	}
	for _, want := range []string{"show", "get", "set"} {
		if !sub[want] {
			t.Errorf("config lacks %q", want)
		}
	}
	found := false
	for _, c := range tailnetCmd.Commands() {
		found = found || c.Name() == "switch"
	}
	if !found {
		t.Error("tailnet lacks the switch command")
	}
}
