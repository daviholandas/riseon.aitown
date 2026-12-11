package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/credentials"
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
	oldConfig, oldJSON, oldIn := flagConfig, flagJSON, initIn
	oldForce, oldDisc, oldNoDisc, oldStdin := initForce, initDiscover, initNoDiscover, flagTokenStdin
	oldHub, oldSpk, oldDry, oldLister, oldSecret := flagProvHubID, flagProvSpkID, flagProvDryRun, newVPSLister, readSecret
	t.Cleanup(func() {
		flagConfig, flagJSON, initIn = oldConfig, oldJSON, oldIn
		initForce, initDiscover, initNoDiscover, flagTokenStdin = oldForce, oldDisc, oldNoDisc, oldStdin
		flagProvHubID, flagProvSpkID, flagProvDryRun, newVPSLister, readSecret = oldHub, oldSpk, oldDry, oldLister, oldSecret
	})
	flagConfig, flagJSON, initIn = path, false, initInput{}
	initForce, initDiscover, initNoDiscover, flagTokenStdin = false, false, false, false
	flagProvHubID, flagProvSpkID, flagProvDryRun = "", "", false
	newVPSLister = acct.lister
	t.Setenv("HOSTINGER_API_TOKEN", "")
	return path
}

func storeToken(t *testing.T, token string) {
	t.Helper()
	if err := credentials.Store(credentialsFile(), "HOSTINGER_API_TOKEN", token); err != nil {
		t.Fatal(err)
	}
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

func TestInitDiscoverFillsTheConfigFromTheAccountWithoutATerminal(t *testing.T) {
	path := withAccount(t, &fakeAccount{vps: twoVPS()})
	storeToken(t, goodToken)
	initIn = initInput{Domain: "town.example.org", SSHUser: "root", HubVPSID: "22", SpokeVPSID: "11", SpokeHost: "203.0.113.99"}
	initDiscover = true
	out := captureStdout(t, func() {
		if err := initCmd.RunE(initCmd, nil); err != nil {
			t.Fatalf("init --discover: %v", err)
		}
	})
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Provider.HubVPSID != "22" || cfg.Provider.SpokeVPSID != "11" || cfg.Hub.Host != "203.0.113.22" {
		t.Fatalf("ids/addresses not taken from the account: %+v %+v", cfg.Provider, cfg.Hub)
	}
	if cfg.Spoke.Host != "203.0.113.99" {
		t.Fatalf("an address given as a flag must win over discovery, got %q", cfg.Spoke.Host)
	}
	if strings.Contains(out, goodToken) {
		t.Fatalf("the token must never be printed:\n%s", out)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), goodToken) {
		t.Fatal("the token must never reach config.yaml")
	}
}

func TestInitDiscoverWithoutATokenSaysHowToRegisterOne(t *testing.T) {
	withAccount(t, &fakeAccount{vps: twoVPS()})
	initIn = initInput{Domain: "town.example.org"}
	initDiscover = true
	err := initCmd.RunE(initCmd, nil)
	if err == nil || !strings.Contains(err.Error(), "aitown provider login hostinger") {
		t.Fatalf("want an error that names `aitown provider login hostinger`, got %v", err)
	}
	initIn = initInput{Domain: "town.example.org", Provider: "generic"}
	if err := initCmd.RunE(initCmd, nil); err == nil || !strings.Contains(err.Error(), "needs provider hostinger") {
		t.Fatalf("discovery with the generic provider must be refused, got %v", err)
	}
}

func TestDiscoverForInitTypedTokenIsVerifiedThenStored(t *testing.T) {
	acct := &fakeAccount{vps: twoVPS()}
	withAccount(t, acct)
	secrets := []string{"wrong-token", goodToken}
	readSecret := func() (string, error) { s := secrets[0]; secrets = secrets[1:]; return s, nil }
	var out bytes.Buffer
	ui := &initUI{r: bufio.NewReader(strings.NewReader("2\n")), w: &out, interactive: true, secret: readSecret}
	in := initInput{}
	if err := discoverForInit(context.Background(), &in, ui); err != nil {
		t.Fatalf("discoverForInit: %v", err)
	}
	if in.HubVPSID != "22" || in.SpokeVPSID != "11" || in.HubHost != "203.0.113.22" || in.SpokeHost != "203.0.113.11" {
		t.Fatalf("unexpected answers %+v", in)
	}
	if !strings.Contains(out.String(), "did not accept the token") {
		t.Fatalf("a rejected token must be explained and asked again:\n%s", out.String())
	}
	if strings.Contains(out.String(), goodToken) || strings.Contains(out.String(), "wrong-token") {
		t.Fatalf("a token must never be echoed:\n%s", out.String())
	}
	stored, _ := credentials.LoadEnvFile(credentialsFile())
	if stored["HOSTINGER_API_TOKEN"] != goodToken {
		t.Fatalf("only the verified token may be stored, got %v", stored)
	}
}

func TestDiscoverForInitEmptyAnswerSkipsDiscovery(t *testing.T) {
	acct := &fakeAccount{vps: twoVPS()}
	withAccount(t, acct)
	ui := &initUI{r: bufio.NewReader(strings.NewReader("")), w: &bytes.Buffer{}, interactive: true, secret: func() (string, error) { return "  ", nil }}
	in := initInput{}
	if err := discoverForInit(context.Background(), &in, ui); err != nil || in.HubHost != "" || acct.calls != 0 {
		t.Fatalf("Enter must skip discovery without calling the API: in=%+v calls=%d err=%v", in, acct.calls, err)
	}
	if _, err := os.Stat(credentialsFile()); err == nil {
		t.Fatal("nothing may be stored when no token was entered")
	}
}

func TestDiscoverForInitOffersAStoredTokenAndHonoursNo(t *testing.T) {
	acct := &fakeAccount{vps: twoVPS()}
	withAccount(t, acct)
	storeToken(t, goodToken)
	ui := &initUI{r: bufio.NewReader(strings.NewReader("n\n")), w: &bytes.Buffer{}, interactive: true, secret: func() (string, error) { return "", errors.New("must not ask") }}
	in := initInput{}
	if err := discoverForInit(context.Background(), &in, ui); err != nil || acct.calls != 0 || in.HubHost != "" {
		t.Fatalf("answering no must skip discovery: calls=%d in=%+v err=%v", acct.calls, in, err)
	}
}

func TestProviderLoginVerifiesBeforeStoringAndNeverPrintsTheToken(t *testing.T) {
	acct := &fakeAccount{vps: twoVPS()}
	withAccount(t, acct)
	flagTokenStdin = true
	feed := func(s string) {
		r, w, _ := os.Pipe()
		_, _ = w.WriteString(s)
		_ = w.Close()
		old := os.Stdin
		os.Stdin = r
		t.Cleanup(func() { os.Stdin = old })
	}

	feed("wrong-token\n")
	if err := providerLoginCmd.RunE(providerLoginCmd, []string{"hostinger"}); err == nil || !strings.Contains(err.Error(), "nothing was stored") {
		t.Fatalf("a rejected token must fail, got %v", err)
	}
	if _, err := os.Stat(credentialsFile()); err == nil {
		t.Fatal("a rejected token must not be stored")
	}

	feed("a b\n")
	if err := providerLoginCmd.RunE(providerLoginCmd, nil); err == nil {
		t.Fatal("a token with whitespace inside must be refused before any request")
	}

	feed(goodToken + "\n")
	out := captureStdout(t, func() {
		if err := providerLoginCmd.RunE(providerLoginCmd, nil); err != nil {
			t.Fatalf("login: %v", err)
		}
	})
	if strings.Contains(out, goodToken) || !strings.Contains(out, "2 VPS") {
		t.Fatalf("login output must report the VPS count and never the token:\n%s", out)
	}
	info, err := os.Stat(credentialsFile())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("credentials file: %v mode=%v", err, info)
	}
	if err := providerLoginCmd.RunE(providerLoginCmd, []string{"aws"}); err == nil {
		t.Fatal("only hostinger has an API here")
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
	if err := providerVPSCmd.RunE(providerVPSCmd, nil); err == nil || !strings.Contains(err.Error(), "provider login") {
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
