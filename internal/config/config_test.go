package config

import (
	"os"
	"path/filepath"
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

func TestLoadRejectsUnknownFieldsAndDuplicateHubProductsHosts(t *testing.T) {
	tmp := t.TempDir()
	unknownPath := filepath.Join(tmp, "unknown.yaml")
	if err := os.WriteFile(unknownPath, []byte("version: 3\ndomain: example.com\nextra_field: bad\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(unknownPath); err == nil {
		t.Fatal("expected unknown field error, got nil")
	}

	dupCfg := ExampleConfig()
	dupCfg.Products.Host = dupCfg.Hub.Host
	if err := dupCfg.Validate(); err == nil {
		t.Fatal("expected error when hub.host == products.host")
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
	host := c.Hub.Host
	c.Hub.UseTailnet = true
	for _, addr := range []string{"", "100.63.0.1", "100.128.0.1"} {
		c.Hub.TailscaleIP = addr
		if c.Validate() == nil {
			t.Errorf("accepted invalid Tailnet address %q", addr)
		}
	}
	c.Hub.TailscaleIP = "100.64.0.1"
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if c.Hub.EffectiveHost() != c.Hub.TailscaleIP || c.Hub.Host != host || c.Products.EffectiveHost() != c.Products.Host {
		t.Fatalf("unexpected SSH route %+v", c.Hub)
	}
}

func TestLoadAcceptsFormerSpokeKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	raw := "version: 3\ndomain: example.com\nprovider:\n  name: generic\n  spoke_vps_id: \"7\"\nhub:\n  host: hub.example.com\nspoke:\n  host: node.example.com\n"
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Products.Host != "node.example.com" || cfg.Provider.ProductsVPSID != "7" {
		t.Fatalf("legacy keys ignored: %+v %+v", cfg.Products, cfg.Provider)
	}
}
