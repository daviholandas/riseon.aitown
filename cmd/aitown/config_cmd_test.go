package main

import (
	"path/filepath"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/config"
)

// withConfigPath points the CLI at a throwaway config and restores every global the commands read.
func withConfigPath(t *testing.T, cfg *config.Config) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "aitown", "config.yaml")
	oldConfig, oldJSON := flagConfig, flagJSON
	t.Cleanup(func() { flagConfig, flagJSON = oldConfig, oldJSON })
	flagConfig, flagJSON = path, false
	if cfg != nil {
		if err := config.Save(path, *cfg); err != nil {
			t.Fatal(err)
		}
	}
	return path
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

	if err := configSetCmd.RunE(configSetCmd, []string{"bright.host=203.0.113.9", "provider.bright_vps_id=77"}); err != nil {
		t.Fatalf("config set: %v", err)
	}
	cfg, _ := config.Load(path)
	if cfg.Bright.Host != "203.0.113.9" || cfg.Provider.BrightVPSID != "77" || cfg.Handover.Host != example.Handover.Host {
		t.Fatalf("unexpected config after set: %+v", cfg)
	}

	before, _ := config.Load(path)
	for name, args := range map[string][]string{
		"unknown key":      {"bright.nope=1"},
		"no equals":        {"bright.host"},
		"read-only":        {"version=9"},
		"breaks the rules": {"handover.host=203.0.113.9"}, // same node as the bright
		"half applied":     {"handover.ssh_user=root", "ssh.port=abc"},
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
		node, name := nodeConfig(c, "handover")
		node.TailscaleIP = "100.64.0.2"
		return []string{name + ".tailscale_ip"}
	})
	if err != nil || len(keys) != 1 || keys[0] != "handover.tailscale_ip" {
		t.Fatalf("recordConfig: keys=%v err=%v", keys, err)
	}
	if cfg, _ := config.Load(path); cfg.Handover.TailscaleIP != "100.64.0.2" || cfg.Bright.TailscaleIP != "" {
		t.Fatalf("the handover address must be recorded and the bright left alone: %+v", cfg)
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
	if c, _, err := rootCmd.Find([]string{"provision", "config"}); err != nil || c != configCmd {
		t.Fatal("aitown provision lacks the config command")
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

func TestConfigSetCreatesTheFileAndDerivesFromTheDomain(t *testing.T) {
	path := withConfigPath(t, nil)
	flagConfigDerive = true
	t.Cleanup(func() { flagConfigDerive = false })
	if err := configSetCmd.RunE(configSetCmd, []string{"domain=Town.Example.org", "bright.host=203.0.113.10", "handover.host=203.0.113.20"}); err != nil {
		t.Fatalf("set on a missing file: %v", err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Domain != "town.example.org" || cfg.InternalDomain != "internal.town.example.org" || cfg.Headscale.URL != "https://headscale.town.example.org" || cfg.Bright.Host != "203.0.113.10" {
		t.Fatalf("unexpected config %+v", cfg)
	}
	if err := configSetCmd.RunE(configSetCmd, []string{"domain=not a domain"}); err == nil {
		t.Fatal("an invalid domain must be refused")
	}
}
