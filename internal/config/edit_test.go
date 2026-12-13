package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestApplyDomainDerivesDependentFields(t *testing.T) {
	cfg := ExampleConfig()
	if err := cfg.ApplyDomain(" Town.Example.org "); err != nil {
		t.Fatalf("ApplyDomain: %v", err)
	}
	want := map[string]string{
		"domain":                "town.example.org",
		"internal_domain":       "internal.town.example.org",
		"headscale.url":         "https://headscale.town.example.org",
		"headscale.base_domain": "internal.town.example.org",
		"forge.url":             "https://forge.internal.town.example.org",
	}
	for key, value := range want {
		if got, err := cfg.Get(key); err != nil || got != value {
			t.Fatalf("%s = %q (err %v), want %q", key, got, err, value)
		}
	}
	for _, bad := range []string{"", "localhost", "has space.com", "a/b.com", "-x.com"} {
		if err := cfg.ApplyDomain(bad); err == nil {
			t.Fatalf("ApplyDomain(%q) should fail", bad)
		}
	}
}

func TestSetAndGetByDottedKey(t *testing.T) {
	cfg := ExampleConfig()
	for key, value := range map[string]string{
		"hub.host":            "hub.internal.town.example.org",
		"spoke.ssh_user":      "root",
		"ssh.port":            "2222",
		"dns.proxied":         "true",
		"provider.hub_vps_id": "vps-1",
		"ports.grafana":       "4001",
	} {
		if err := cfg.Set(key, " "+value+" "); err != nil {
			t.Fatalf("Set(%s): %v", key, err)
		}
		if got, err := cfg.Get(key); err != nil || got != value {
			t.Fatalf("Get(%s) = %q (err %v), want %q", key, got, err, value)
		}
	}
	if cfg.Set("ssh.port", "twenty") == nil || cfg.Set("dns.proxied", "maybe") == nil {
		t.Fatal("non-numeric port and non-boolean proxied must be rejected")
	}
}

func TestSetRejectsUnknownAndReadOnlyKeys(t *testing.T) {
	cfg := ExampleConfig()
	for _, key := range []string{"version", "hub", "hub.nope", "nope", "hub.host.extra", ""} {
		err := cfg.Set(key, "x")
		if err == nil {
			t.Fatalf("Set(%q) should fail", key)
		}
		if !strings.Contains(err.Error(), "hub.host") {
			t.Fatalf("error for %q should list the valid keys, got %v", key, err)
		}
	}
	if cfg.Version != SchemaVersion {
		t.Fatal("version must not change")
	}
}

func TestKeysCoverEveryLeafExceptVersion(t *testing.T) {
	keys := strings.Join(Keys(), " ")
	for _, want := range []string{"domain", "hub.host", "hub.ssh_user", "hub.tailscale_ip", "spoke.host", "ssh.key_path",
		"forge.org", "dns.zone_id", "provider.spoke_vps_id", "ports.komodo"} {
		if !strings.Contains(" "+keys+" ", " "+want+" ") {
			t.Fatalf("Keys() is missing %q: %s", want, keys)
		}
	}
	if strings.Contains(" "+keys+" ", " version ") {
		t.Fatal("version must not be a settable key")
	}
}

func TestSetThenSavePersistsAndValidates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aitown", "config.yaml")
	cfg := ExampleConfig()
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := loaded.Set("hub.tailscale_ip", "100.64.0.1"); err != nil {
		t.Fatal(err)
	}
	if err := Save(path, loaded); err != nil {
		t.Fatal(err)
	}
	again, err := Load(path)
	if err != nil || again.Hub.TailscaleIP != "100.64.0.1" {
		t.Fatalf("tailscale_ip not persisted: %+v err=%v", again.Hub, err)
	}

	// A value that breaks validation never reaches the file.
	if err := again.Set("spoke.host", again.Hub.Host); err != nil {
		t.Fatal(err)
	}
	if err := Save(path, again); err == nil {
		t.Fatal("Save must refuse hub and spoke with the same host")
	}
	kept, err := Load(path)
	if err != nil || kept.Spoke.Host == kept.Hub.Host {
		t.Fatalf("the invalid edit must not be written: %+v err=%v", kept.Spoke, err)
	}
}
