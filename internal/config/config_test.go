package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveLoadAndStrictValidation(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "aitown", "config.yaml")

	cfg := ExampleConfig()
	if err := Save(path, cfg); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat failed: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("expected config file mode 0600, got %o", mode)
	}
	dirInfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatalf("Stat dir failed: %v", err)
	}
	if mode := dirInfo.Mode().Perm(); mode != 0o700 {
		t.Fatalf("expected dir mode 0700, got %o", mode)
	}

	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if loaded.Domain != "example.com" {
		t.Fatalf("unexpected loaded config: %+v", loaded)
	}

}

func TestLoadRejectsUnknownFieldsAndDuplicateBrightHandoverHosts(t *testing.T) {
	tmp := t.TempDir()
	unknownPath := filepath.Join(tmp, "unknown.yaml")
	if err := os.WriteFile(unknownPath, []byte("version: 3\ndomain: example.com\nextra_field: bad\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(unknownPath); err == nil {
		t.Fatal("expected unknown field error, got nil")
	}

	dupCfg := ExampleConfig()
	dupCfg.Handover.Host = dupCfg.Bright.Host
	if err := dupCfg.Validate(); err == nil {
		t.Fatal("expected error when bright.host == handover.host")
	}

}

func TestResolvePathUsesEnvOverride(t *testing.T) {
	custom := filepath.Join(t.TempDir(), "custom.yaml")
	t.Setenv("AITOWN_CONFIG", custom)
	if got := ResolvePath(""); got != custom {
		t.Fatalf("expected %q, got %q", custom, got)
	}
}

func TestPrivateSSHRoutePreservesDNSHost(t *testing.T) {
	c := ExampleConfig()
	host := c.Bright.Host
	c.Bright.UseTailnet = true
	for _, addr := range []string{"", "100.63.0.1", "100.128.0.1"} {
		c.Bright.TailscaleIP = addr
		if c.Validate() == nil {
			t.Errorf("accepted invalid Tailnet address %q", addr)
		}
	}
	c.Bright.TailscaleIP = "100.64.0.1"
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if c.Bright.EffectiveHost() != c.Bright.TailscaleIP || c.Bright.Host != host || c.Handover.EffectiveHost() != c.Handover.Host {
		t.Fatalf("unexpected SSH route %+v", c.Bright)
	}
}

func TestLoadAcceptsFormerNodeNames(t *testing.T) {
	for name, raw := range map[string]string{
		"hub and products": "provider:\n  name: generic\n  hub_vps_id: \"6\"\n  products_vps_id: \"7\"\n" +
			"hub:\n  host: hub.example.com\nproducts:\n  host: node.example.com\n",
		"hub and spoke": "provider:\n  name: generic\n  hub_vps_id: \"6\"\n  spoke_vps_id: \"7\"\n" +
			"hub:\n  host: hub.example.com\nspoke:\n  host: node.example.com\n",
		"current names win": "provider:\n  name: generic\n  hub_vps_id: \"1\"\n  bright_vps_id: \"6\"\n  handover_vps_id: \"7\"\n" +
			"hub:\n  host: old.example.com\nbright:\n  host: hub.example.com\nhandover:\n  host: node.example.com\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte("version: 3\ndomain: example.com\n"+raw), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Bright.Host != "hub.example.com" || cfg.Handover.Host != "node.example.com" ||
				cfg.Provider.BrightVPSID != "6" || cfg.Provider.HandoverVPSID != "7" {
				t.Fatalf("former names ignored: %+v %+v %+v", cfg.Bright, cfg.Handover, cfg.Provider)
			}
			// Saving writes only the current names.
			if err := Save(path, cfg); err != nil {
				t.Fatal(err)
			}
			saved, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, old := range []string{"\nhub:", "\nproducts:", "\nspoke:", "hub_vps_id", "products_vps_id", "spoke_vps_id"} {
				if strings.Contains("\n"+string(saved), old) {
					t.Fatalf("saved file keeps %q:\n%s", old, saved)
				}
			}
		})
	}
}
