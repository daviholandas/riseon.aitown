package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/provider"
)

const goodToken = "tok-good-123"

// fakeAccount is a Hostinger account that accepts exactly one token.
type fakeAccount struct {
	vps   []provider.VPSInfo
	calls int
}

func (f *fakeAccount) lister(token string) provider.VPSLister {
	return listerFunc(func(context.Context) ([]provider.VPSInfo, error) {
		f.calls++
		if token != goodToken {
			return nil, errors.New("hostinger GET /api/vps/v1/virtual-machines: HTTP 401: Unauthenticated.")
		}
		return f.vps, nil
	})
}

type listerFunc func(context.Context) ([]provider.VPSInfo, error)

func (f listerFunc) List(ctx context.Context) ([]provider.VPSInfo, error) { return f(ctx) }

func twoVPS() []provider.VPSInfo {
	return []provider.VPSInfo{
		{ID: "11", Hostname: "srv11.example.net", State: "running", IPv4: "203.0.113.11"},
		{ID: "22", Hostname: "srv22.example.net", State: "running", IPv4: "203.0.113.22"},
	}
}

// withAccount points the CLI at a throwaway config directory and a fake account, and restores every global.
func withAccount(t *testing.T, acct *fakeAccount) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "aitown", "config.yaml")
	oldConfig, oldJSON := flagConfig, flagJSON
	oldHub, oldSpk, oldDry, oldLister := flagProvHubID, flagProvSpkID, flagProvDryRun, newVPSLister
	t.Cleanup(func() {
		flagConfig, flagJSON = oldConfig, oldJSON
		flagProvHubID, flagProvSpkID, flagProvDryRun, newVPSLister = oldHub, oldSpk, oldDry, oldLister
	})
	flagConfig, flagJSON = path, false
	flagProvHubID, flagProvSpkID, flagProvDryRun = "", "", false
	newVPSLister = acct.lister
	t.Setenv("HOSTINGER_API_TOKEN", "")
	return path
}

func storeToken(t *testing.T, token string) {
	t.Helper()
	t.Setenv("HOSTINGER_API_TOKEN", token)
}

// captureStdout runs fn and returns what it printed on os.Stdout.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() { os.Stdout = old }()
	done := make(chan string)
	go func() {
		var b bytes.Buffer
		_, _ = io.Copy(&b, r)
		done <- b.String()
	}()
	fn()
	_ = w.Close()
	return <-done
}

func TestDiscoverNodesAsksOnlyWhenTheChoiceIsAmbiguous(t *testing.T) {
	lister := (&fakeAccount{vps: twoVPS()}).lister(goodToken)
	if _, _, err := discoverNodes(context.Background(), lister, "", "", nil); err == nil {
		t.Fatal("without ids, hints or a way to ask, two look-alike VPS must not be guessed")
	}
	var asked []string
	hub, spoke, err := discoverNodes(context.Background(), lister, "", "", func(sel *provider.NodeSelectionError) (string, error) {
		asked = append(asked, sel.Role)
		return "22", nil
	})
	if err != nil || hub.ID != "22" || spoke.ID != "11" || len(asked) != 1 || asked[0] != "hub" {
		t.Fatalf("hub=%+v spoke=%+v asked=%v err=%v", hub, spoke, asked, err)
	}
}

func TestApplyNodesFillsIDsAndAddressesButLeavesTailnetNodesAlone(t *testing.T) {
	cfg := config.ExampleConfig()
	cfg.Spoke.TailscaleIP = "100.64.0.2"
	cfg.Spoke.Host = "spoke.internal.town.example.org"
	vps := twoVPS()
	changes, kept := applyNodes(&cfg, vps[0], vps[1])
	if cfg.Provider.HubVPSID != "11" || cfg.Provider.SpokeVPSID != "22" || cfg.Hub.Host != "203.0.113.11" {
		t.Fatalf("unexpected config %+v", cfg)
	}
	if cfg.Spoke.Host != "spoke.internal.town.example.org" || len(kept) != 1 || kept[0] != "spoke.host" {
		t.Fatalf("a node on the tailnet must keep its host: host=%q kept=%v", cfg.Spoke.Host, kept)
	}
	if len(changes) != 3 {
		t.Fatalf("want 3 changes (two ids and the hub host), got %v", changes)
	}
	if again, _ := applyNodes(&cfg, vps[0], vps[1]); len(again) != 0 {
		t.Fatalf("a second pass must change nothing, got %v", again)
	}
}

func TestProviderSyncRefreshesIDsAndAddressesAndHonoursDryRun(t *testing.T) {
	path := withAccount(t, &fakeAccount{vps: twoVPS()})
	storeToken(t, goodToken)
	cfg := config.ExampleConfig()
	cfg.Provider.HubVPSID, cfg.Provider.SpokeVPSID = "11", "22"
	if err := config.Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	flagProvDryRun = true
	captureStdout(t, func() {
		if err := providerSyncCmd.RunE(providerSyncCmd, nil); err != nil {
			t.Fatalf("sync --dry-run: %v", err)
		}
	})
	if loaded, _ := config.Load(path); loaded.Hub.Host == "203.0.113.11" {
		t.Fatal("--dry-run must not write the config")
	}
	flagProvDryRun = false
	captureStdout(t, func() {
		if err := providerSyncCmd.RunE(providerSyncCmd, nil); err != nil {
			t.Fatalf("sync: %v", err)
		}
	})
	loaded, _ := config.Load(path)
	if loaded.Hub.Host != "203.0.113.11" || loaded.Spoke.Host != "203.0.113.22" {
		t.Fatalf("addresses not synced: hub=%q spoke=%q", loaded.Hub.Host, loaded.Spoke.Host)
	}
	// Ids from the config pin the roles, so a swap in the account order cannot swap the nodes.
	if loaded.Provider.HubVPSID != "11" || loaded.Provider.SpokeVPSID != "22" {
		t.Fatalf("ids changed: %+v", loaded.Provider)
	}
}

func TestProviderVPSListsWithoutSecrets(t *testing.T) {
	withAccount(t, &fakeAccount{vps: twoVPS()})
	if err := providerVPSCmd.RunE(providerVPSCmd, nil); err == nil || !strings.Contains(err.Error(), "HOSTINGER_API_TOKEN") {
		t.Fatalf("without a token the listing must say how to register one, got %v", err)
	}
	storeToken(t, goodToken)
	out := captureStdout(t, func() {
		if err := providerVPSCmd.RunE(providerVPSCmd, nil); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "srv22.example.net") || !strings.Contains(out, "203.0.113.22") || strings.Contains(out, goodToken) {
		t.Fatalf("unexpected listing:\n%s", out)
	}
}
