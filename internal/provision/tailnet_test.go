package provision

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/config"
)

func fakeLookup(addrs map[string][]string) LookupFunc {
	return func(_ context.Context, host string) ([]string, error) {
		if a, ok := addrs[host]; ok {
			return a, nil
		}
		return nil, errors.New("no such host")
	}
}

func switchConfig() config.Config {
	cfg := config.ExampleConfig()
	_ = cfg.ApplyDomain("town.example.org")
	cfg.Bright.Host, cfg.Handover.Host = "203.0.113.10", "203.0.113.20"
	cfg.Bright.TailscaleIP, cfg.Handover.TailscaleIP = "100.64.0.1", "100.64.0.2"
	return cfg
}

func TestTailnetSwitchMovesBothHostsOnceTheyResolveToTheTailnetIPs(t *testing.T) {
	cfg := switchConfig()
	lookup := fakeLookup(map[string][]string{
		"bright.internal.town.example.org":   {"100.64.0.1"},
		"handover.internal.town.example.org": {"100.64.0.2"},
	})
	changed, err := TailnetSwitch(context.Background(), &cfg, lookup)
	if err != nil {
		t.Fatalf("TailnetSwitch: %v", err)
	}
	if cfg.Bright.Host != "bright.internal.town.example.org" || cfg.Handover.Host != "handover.internal.town.example.org" {
		t.Fatalf("hosts not switched: bright=%q handover=%q", cfg.Bright.Host, cfg.Handover.Host)
	}
	if strings.Join(changed, ",") != "bright.host,handover.host" {
		t.Fatalf("unexpected changed keys %v", changed)
	}
	if again, err := TailnetSwitch(context.Background(), &cfg, lookup); err != nil || len(again) != 0 {
		t.Fatalf("a second switch must be a no-op, got %v err=%v", again, err)
	}
}

func TestTailnetSwitchRefusesAndLeavesConfigUntouched(t *testing.T) {
	good := map[string][]string{
		"bright.internal.town.example.org":   {"100.64.0.1"},
		"handover.internal.town.example.org": {"100.64.0.2"},
	}
	cases := map[string]struct {
		mutate func(*config.Config)
		lookup LookupFunc
		want   string
	}{
		"bright never joined":         {func(c *config.Config) { c.Bright.TailscaleIP = "" }, fakeLookup(good), "bright.tailscale_ip"},
		"handover never joined":       {func(c *config.Config) { c.Handover.TailscaleIP = "" }, fakeLookup(good), "handover.tailscale_ip"},
		"placeholder domain":          {func(c *config.Config) { _ = c.ApplyDomain("example.com") }, fakeLookup(good), "set a real domain"},
		"workstation off the tailnet": {func(*config.Config) {}, fakeLookup(nil), "join this workstation"},
		"name points elsewhere": {func(*config.Config) {}, fakeLookup(map[string][]string{
			"bright.internal.town.example.org":   {"100.64.0.9"},
			"handover.internal.town.example.org": {"100.64.0.2"},
		}), "check `tailscale status`"},
	}
	for name, tc := range cases {
		cfg := switchConfig()
		tc.mutate(&cfg)
		bright, handover := cfg.Bright.Host, cfg.Handover.Host
		_, err := TailnetSwitch(context.Background(), &cfg, tc.lookup)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: want an error containing %q, got %v", name, tc.want, err)
		}
		if cfg.Bright.Host != bright || cfg.Handover.Host != handover {
			t.Fatalf("%s: config changed on a refused switch: bright=%q handover=%q", name, cfg.Bright.Host, cfg.Handover.Host)
		}
	}
}

func TestTailnetSwitchWithoutDNSCheckOnlyNeedsTheRecordedIPs(t *testing.T) {
	cfg := switchConfig()
	if _, err := TailnetSwitch(context.Background(), &cfg, nil); err != nil {
		t.Fatalf("nil lookup must skip the DNS check: %v", err)
	}
	if cfg.Bright.Host != "bright.internal.town.example.org" {
		t.Fatalf("bright not switched: %q", cfg.Bright.Host)
	}
}
