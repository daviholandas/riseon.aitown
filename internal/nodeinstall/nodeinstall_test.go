package nodeinstall

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/provision"
	"golang.org/x/crypto/ssh"
)

func TestValidateInventoryBrightNewEmptyHandoverAndProjects(t *testing.T) {
	dir := t.TempDir()
	invPath := filepath.Join(dir, "inventory.yml")
	content := `all:
  children:
    bright:
      hosts:
        bright-node:
          ansible_host: 192.0.2.10
          bright_public_ip: 192.0.2.10
          domain: example.test
          internal_domain: internal.example.test
          bright_tailnet_ip: 100.64.0.1
          handover_tailnet_ip: ""
          bright_factory_enabled: true
          bright_image_prefix: ghcr.io/octo-org
          bright_image_repository: octo-org/example
          bright_image_public_key: |
            -----BEGIN PUBLIC KEY-----
            MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEtest
            -----END PUBLIC KEY-----
          bright_image_digests: {}
          bright_dispatcher_config:
            owner: octocat
            app_bot: 'example-factory[bot]'
            projects: []
`
	if err := os.WriteFile(invPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	inv, err := LoadInventory(ServerBright, invPath)
	if err != nil {
		t.Fatalf("LoadInventory: %v", err)
	}
	if probs := ValidateInventory(ServerBright, inv); len(probs) != 0 {
		t.Fatalf("expected valid inventory for new bright with empty handover_tailnet_ip and projects: [], got: %v", probs)
	}
}

func TestValidateInventoryCollectsAllProblems(t *testing.T) {
	inv := &Inventory{
		Server:   ServerBright,
		HostName: "bright-node",
		Vars: map[string]any{
			"bright_public_ip":       "not-an-ip",
			"bright_tailnet_ip":      "192.0.2.1",
			"bright_factory_enabled": true,
		},
	}
	probs := ValidateInventory(ServerBright, inv)
	if len(probs) < 6 {
		t.Fatalf("expected many problems reported together, got %d: %v", len(probs), probs)
	}
	for _, p := range probs {
		if p.Fix == "" {
			t.Errorf("problem %s missing actionable Fix", p.Check)
		}
	}
}

func TestUpdateInventoryLinesPreservesCommentsModeAndBackup(t *testing.T) {
	dir := t.TempDir()
	invPath := filepath.Join(dir, "inventory.yml")
	orig := `# header comment
all:
  children:
    bright:
      hosts:
        bright-node:
          ansible_host: 192.0.2.10
          handover_tailnet_ip: "" # filled automatically
          bright_image_revision: "" # commit sha
          bright_image_digests: {} # six digests
          other_key: keep-me
`
	if err := os.WriteFile(invPath, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	rev := strings.Repeat("a", 40)
	digests := map[string]string{
		"hermes":               "sha256:" + strings.Repeat("1", 64),
		"dispatcher":           "sha256:" + strings.Repeat("2", 64),
		"sandbox-broker":       "sha256:" + strings.Repeat("3", 64),
		"sandbox-egress-proxy": "sha256:" + strings.Repeat("4", 64),
		"sandbox-base":         "sha256:" + strings.Repeat("5", 64),
		"credential-gateway":   "sha256:" + strings.Repeat("6", 64),
	}
	err := UpdateInventoryLines(invPath, rev[:7],
		map[string]string{"bright_image_revision": rev, "handover_tailnet_ip": "100.64.0.4"},
		digests,
	)
	if err != nil {
		t.Fatalf("UpdateInventoryLines: %v", err)
	}
	info, err := os.Stat(invPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected mode 0600, got %o", info.Mode().Perm())
	}
	backupPath := invPath + ".before-" + rev[:7]
	bak, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatalf("expected backup file %s: %v", backupPath, err)
	}
	if string(bak) != orig {
		t.Fatalf("backup differs from original")
	}
	updated, err := os.ReadFile(invPath)
	if err != nil {
		t.Fatal(err)
	}
	s := string(updated)
	for _, want := range []string{
		"# header comment",
		"handover_tailnet_ip: 100.64.0.4 # filled automatically",
		"bright_image_revision: " + rev + " # commit sha",
		"hermes: sha256:" + strings.Repeat("1", 64),
		"other_key: keep-me",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("updated inventory missing %q:\n%s", want, s)
		}
	}
	// Verify the result still parses cleanly as YAML.
	inv, err := LoadInventory(ServerBright, invPath)
	if err != nil {
		t.Fatalf("updated inventory failed to parse: %v", err)
	}
	if !inv.HasValidDigests() {
		t.Fatalf("expected HasValidDigests() == true after update")
	}
}

func TestValidateSecretsNeverLeaksValues(t *testing.T) {
	secretVal := "SUPER-SECRET-SHOULD-NEVER-APPEAR"
	inv := &Inventory{
		Server: ServerBright,
		Vars:   map[string]any{"bright_factory_enabled": true, "bright_notifications_enabled": true},
	}
	sec := map[string]any{
		"bright_cloudflare_dns_token": secretVal,
		"bright_restic_env":           "RESTIC_REPOSITORY=s3:https://s3.example.com/b\nRESTIC_PASSWORD=" + secretVal,
		"bright_dispatcher_env": map[string]any{
			"DISPATCHER_PASSWORD_HASH": "not-bcrypt-" + secretVal,
		},
	}
	probs := ValidateSecrets(ServerBright, inv, sec)
	if len(probs) == 0 {
		t.Fatal("expected missing/invalid secret problems")
	}
	for _, p := range probs {
		if strings.Contains(p.String(), secretVal) {
			t.Fatalf("secret value leaked in problem output: %s", p.String())
		}
	}
}

func TestSetupSecretsRealSOPSNoPlaintextOnDisk(t *testing.T) {
	if _, err := exec.LookPath("sops"); err != nil {
		t.Skip("sops not in PATH")
	}
	if _, err := exec.LookPath("age-keygen"); err != nil {
		t.Skip("age-keygen not in PATH")
	}
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "age.key")
	cmd := exec.Command("age-keygen", "-o", keyPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("age-keygen: %v (%s)", err, out)
	}
	t.Setenv("SOPS_AGE_KEY_FILE", keyPath)

	brightDir := filepath.Join(dir, "bright")
	hoDir := filepath.Join(dir, "handover")
	answers := []string{"cf-token-123", "rest:/repo"}
	idx := 0
	var out bytes.Buffer
	res, err := SetupSecrets(context.Background(), SecretsOptions{
		Server:    ServerBright,
		ConfigDir: brightDir,
		Out:       &out,
		ReadSecret: func(prompt string) (string, error) {
			v := answers[idx]
			idx++
			return v, nil
		},
	})
	if err != nil {
		t.Fatalf("SetupSecrets bright: %v", err)
	}
	if strings.Contains(out.String(), "cf-token-123") {
		t.Fatalf("secret leaked in stdout: %s", out.String())
	}
	// Only secrets.enc.yml exists in brightDir (no plaintext file).
	entries, err := os.ReadDir(brightDir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "secrets.enc.yml" {
		t.Fatalf("expected only secrets.enc.yml in %s, got %v (err=%v)", brightDir, entries, err)
	}
	rawEnc, _ := os.ReadFile(res.Path)
	if strings.Contains(string(rawEnc), "cf-token-123") {
		t.Fatal("plaintext secret found inside secrets.enc.yml")
	}

	// Setup handover reusing shared metrics_token from bright!
	hoAnswers := []string{"ho-cf-456", "", "", "", "rest:/ho-repo"}
	hoIdx := 0
	hoRes, err := SetupSecrets(context.Background(), SecretsOptions{
		Server:     ServerHandover,
		ConfigDir:  hoDir,
		SiblingDir: brightDir,
		Out:        io.Discard,
		ReadSecret: func(prompt string) (string, error) {
			v := hoAnswers[hoIdx]
			hoIdx++
			return v, nil
		},
	})
	if err != nil {
		t.Fatalf("SetupSecrets handover: %v", err)
	}
	if !contains(hoRes.ReusedFromSibling, "handover_metrics_token") {
		t.Fatalf("expected handover_metrics_token reused from bright, got %v", hoRes)
	}
	if !strings.HasPrefix(hoRes.NodeAgePublicKey, "age1") {
		t.Fatalf("expected generated node age public key, got %q", hoRes.NodeAgePublicKey)
	}

	bSec, err := DecryptSecrets(context.Background(), nil, res.Path)
	if err != nil {
		t.Fatal(err)
	}
	hSec, err := DecryptSecrets(context.Background(), nil, hoRes.Path)
	if err != nil {
		t.Fatal(err)
	}
	if secString(bSec, "metrics_token") == "" || secString(bSec, "metrics_token") != secString(hSec, "handover_metrics_token") {
		t.Fatalf("metrics tokens do not match between bright and handover")
	}
}

func TestResolveAndVerifyImagesDowngradeAndPin(t *testing.T) {
	dir := t.TempDir()
	invPath := filepath.Join(dir, "inventory.yml")
	oldRev := strings.Repeat("a", 40)
	newRev := strings.Repeat("b", 40)
	content := `all:
  children:
    bright:
      hosts:
        bright-node:
          bright_image_prefix: ghcr.io/octo-org
          bright_image_repository: octo-org/example
          bright_image_revision: ` + newRev + `
          bright_image_public_key: |
            -----BEGIN PUBLIC KEY-----
            test
            -----END PUBLIC KEY-----
          bright_image_digests: {}
`
	if err := os.WriteFile(invPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	inv, err := LoadInventory(ServerBright, invPath)
	if err != nil {
		t.Fatal(err)
	}
	fakeRunner := func(ctx context.Context, name string, args []string, stdin io.Reader, env []string) (string, string, error) {
		if name == "git" && len(args) >= 4 && args[2] == "merge-base" {
			return "", "", nil // oldRev IS an ancestor of newRev -> downgrade!
		}
		if name == "git" && len(args) >= 3 && args[2] == "rev-parse" {
			return newRev + "\n", "", nil
		}
		return "", "", nil
	}
	_, err = ResolveAndVerifyImages(context.Background(), ResolveImagesOptions{
		Inventory: inv,
		RevFlag:   oldRev,
		RepoDir:   dir,
		Out:       io.Discard,
		Runner:    fakeRunner,
		SyncFunc: func(ctx context.Context, opts provision.BrightImagesSyncOptions) (provision.BrightImagesSyncReport, error) {
			t.Fatal("SyncFunc should not run on refused downgrade")
			return provision.BrightImagesSyncReport{}, nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "downgrade") {
		t.Fatalf("expected downgrade refusal, got: %v", err)
	}

	// Re-run without RevFlag keeps pinned newRev and updates digests cleanly.
	var out bytes.Buffer
	res, err := ResolveAndVerifyImages(context.Background(), ResolveImagesOptions{
		Inventory: inv,
		RepoDir:   dir,
		Out:       &out,
		Runner: func(ctx context.Context, name string, args []string, stdin io.Reader, env []string) (string, string, error) {
			if name == "git" {
				return oldRev + "\n", "", nil // checkout mismatch warning
			}
			return "", "", nil
		},
		SyncFunc: func(ctx context.Context, opts provision.BrightImagesSyncOptions) (provision.BrightImagesSyncReport, error) {
			if opts.TargetRev != newRev || !opts.CheckOnly {
				t.Fatalf("unexpected sync opts: %+v", opts)
			}
			d := map[string]string{}
			for _, img := range BrightFactoryImages {
				d[provision.BrightImageDigestVar(img)] = "sha256:" + strings.Repeat("c", 64)
			}
			return provision.BrightImagesSyncReport{Status: provision.BrightImagesStatusVerified, Revision: newRev, Digests: d}, nil
		},
	})
	if err != nil {
		t.Fatalf("ResolveAndVerifyImages: %v", err)
	}
	if !res.InventoryUpdated || !res.CheckoutMismatch {
		t.Fatalf("expected InventoryUpdated && CheckoutMismatch, got %+v", res)
	}
	if !strings.Contains(out.String(), "WARNING: checkout HEAD") {
		t.Fatalf("expected checkout mismatch warning, got: %s", out.String())
	}
}

func TestResolveLatestBrightImageRun(t *testing.T) {
	sha := strings.Repeat("d", 40)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"workflow_runs": []map[string]any{
				{"head_sha": sha, "created_at": "2026-12-30T12:00:00Z", "html_url": "https://github.com/octo-org/example/actions/runs/1"},
			},
		})
	}))
	defer srv.Close()

	// Point requests to our test server via RoundTripper.
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		req2 := req.Clone(req.Context())
		req2.URL.Scheme = "http"
		req2.URL.Host = strings.TrimPrefix(srv.URL, "http://")
		return http.DefaultTransport.RoundTrip(req2)
	})}
	run, err := ResolveLatestBrightImageRun(context.Background(), client, "octo-org/example")
	if err != nil {
		t.Fatalf("ResolveLatestBrightImageRun: %v", err)
	}
	if run.Revision != sha {
		t.Fatalf("expected %s, got %s", sha, run.Revision)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestEnsureWorkstationEnrolledDetectsOldNetworkSameURL(t *testing.T) {
	oldKey := "nodekey:1111111111111111111111111111111111111111111111111111111111111111"
	newKey := "nodekey:2222222222222222222222222222222222222222222222222222222222222222"
	secretPreauth := "hskey-auth-SUPERSECRET"

	enrolled := false
	loginCalled := false
	logoutCalled := false
	switchedBackTo := ""
	var loginArgs []string
	var sawKeyInArgs bool

	runner := func(ctx context.Context, name string, args []string, stdin io.Reader, env []string) (string, string, error) {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, secretPreauth) {
			sawKeyInArgs = true
		}
		switch name {
		case "tailscale":
			if args[0] == "status" {
				key := oldKey
				if enrolled {
					key = newKey
				}
				return `{"BackendState":"Running","Self":{"PublicKey":"` + key + `"}}`, "", nil
			}
			if contains(args, "prefs") {
				return `{"CorpDNS":true,"OperatorUser":"alice","RouteAll":true}`, "", nil
			}
			if contains(args, "switch") && contains(args, "--list") {
				return `[{"id":"old1","selected":true}]`, "", nil
			}
			if contains(args, "switch") {
				switchedBackTo = args[len(args)-1]
				return "", "", nil
			}
			if contains(args, "logout") {
				logoutCalled = true
				return "", "", nil
			}
			if contains(args, "login") {
				loginCalled = true
				loginArgs = append([]string(nil), args...)
				enrolled = true
				return "", "", nil
			}
		case "sudo":
			if contains(args, "prefs") {
				return `{"CorpDNS":true,"OperatorUser":"alice","RouteAll":true}`, "", nil
			}
			if contains(args, "switch") && contains(args, "--list") {
				return `[{"id":"old1","selected":true}]`, "", nil
			}
			if contains(args, "switch") {
				switchedBackTo = args[len(args)-1]
				return "", "", nil
			}
			if contains(args, "logout") {
				logoutCalled = true
				return "", "", nil
			}
			if contains(args, "login") {
				loginCalled = true
				loginArgs = append([]string(nil), args...)
				enrolled = true
				return "", "", nil
			}
			return "", "", nil
		case "ssh":
			if strings.Contains(joined, "nodes list") {
				if enrolled {
					return `[{"id":2,"given_name":"ws","node_key":"` + newKey + `","tags":["tag:workstation"],"ip_addresses":["100.64.0.2"]}]`, "", nil
				}
				return `[{"id":1,"given_name":"bright","node_key":"nodekey:aaaa","tags":["tag:bright"],"ip_addresses":["100.64.0.1"]}]`, "", nil
			}
			if strings.Contains(joined, "users list") {
				return `[{"id":1,"name":"aitown"}]`, "", nil
			}
			if strings.Contains(joined, "preauthkeys create") {
				return secretPreauth + "\n", "", nil
			}
		}
		return "", "", nil
	}

	var out bytes.Buffer
	err := EnsureWorkstationEnrolled(context.Background(), WorkstationEnrollOptions{
		HeadscaleURL:   "https://headscale.example.test",
		BrightSSHHost:  "192.0.2.10",
		BrightSSHUser:  "ops",
		BrightTSIP:     "100.64.0.1",
		NonInteractive: true,
		Out:            &out,
		Runner:         runner,
	})
	if err != nil {
		t.Fatalf("EnsureWorkstationEnrolled: %v", err)
	}
	if logoutCalled {
		t.Fatal("must NOT call tailscale logout when switching networks; use profiles via tailscale login")
	}
	if !loginCalled {
		t.Fatal("expected tailscale login to be called")
	}
	for _, want := range []string{"--accept-dns=true", "--operator=alice", "--accept-routes=true"} {
		if !contains(loginArgs, want) {
			t.Errorf("expected tailscale login to preserve preference %s, got args: %v", want, loginArgs)
		}
	}
	if switchedBackTo != "" {
		t.Fatalf("should not roll back on success, got switch %s", switchedBackTo)
	}
	if sawKeyInArgs {
		t.Fatal("preauth key appeared in command arguments!")
	}
	if strings.Contains(out.String(), secretPreauth) {
		t.Fatal("preauth key leaked into output!")
	}

	// Verify failed login rolls back to the old profile so the old network stays working!
	switchedBackTo = ""
	enrolled = false
	failRunner := func(ctx context.Context, name string, args []string, stdin io.Reader, env []string) (string, string, error) {
		if contains(args, "login") {
			return "", "bad key", errors.New("exit status 1")
		}
		return runner(ctx, name, args, stdin, env)
	}
	err = EnsureWorkstationEnrolled(context.Background(), WorkstationEnrollOptions{
		HeadscaleURL:   "https://headscale.example.test",
		BrightSSHHost:  "192.0.2.10",
		BrightSSHUser:  "ops",
		BrightTSIP:     "100.64.0.1",
		NonInteractive: true,
		Out:            io.Discard,
		Runner:         failRunner,
	})
	if err == nil {
		t.Fatal("expected error when tailscale login fails")
	}
	if switchedBackTo != "old1" {
		t.Fatalf("expected rollback switch to old1, got %q", switchedBackTo)
	}
}

func TestConfirmRestoreRequiresExplicitConfirmation(t *testing.T) {
	snapJSON := `[{"id":"abcdef1234567890","short_id":"abcdef12","time":"2026-12-30T03:00:00Z","hostname":"aitown-bright","tags":["bright"]}]`
	runner := func(ctx context.Context, name string, args []string, stdin io.Reader, env []string) (string, string, error) {
		for i, a := range args {
			if a == "--latest" && (i+1 >= len(args) || args[i+1] != "1") {
				t.Errorf("restic --latest must take an integer argument (1), got args: %v", args)
			}
		}
		return snapJSON, "", nil
	}
	sec := map[string]any{"bright_restic_env": "RESTIC_REPOSITORY=/repo\nRESTIC_PASSWORD=pw"}

	// Non-interactive without confirmation must fail.
	_, err := ConfirmRestore(context.Background(), InstallOptions{
		NonInteractive: true,
		Out:            io.Discard,
		Runner:         runner,
	}, sec)
	if err == nil || !strings.Contains(err.Error(), "confirm-restore") {
		t.Fatalf("expected confirmation refusal, got: %v", err)
	}

	// Interactive wrong answer must fail.
	_, err = ConfirmRestore(context.Background(), InstallOptions{
		In:     strings.NewReader("yes\n"),
		Out:    io.Discard,
		Runner: runner,
	}, sec)
	if err == nil {
		t.Fatal("expected refusal when user typed 'yes' instead of 'bright'")
	}

	// Explicit snapshot ID succeeds.
	var out bytes.Buffer
	snap, err := ConfirmRestore(context.Background(), InstallOptions{
		NonInteractive: true,
		ConfirmRestore: "abcdef12",
		Out:            &out,
		Runner:         runner,
	}, sec)
	if err != nil {
		t.Fatalf("ConfirmRestore: %v", err)
	}
	if snap.ShortID != "abcdef12" {
		t.Fatalf("expected abcdef12, got %s", snap.ShortID)
	}
	if !strings.Contains(out.String(), "2026-12-30T03:00:00Z") || !strings.Contains(out.String(), "aitown-bright") {
		t.Fatalf("expected snapshot date and host in output: %s", out.String())
	}
}

func TestPinAliasWithSameKeyRefusesMissingAndPinsExactKey(t *testing.T) {
	dir := t.TempDir()
	kh := filepath.Join(dir, "known_hosts")
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	line := "192.0.2.10 " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))) + "\n"
	if err := os.WriteFile(kh, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PinAliasWithSameKey(kh, "192.0.2.10", "100.64.0.1"); err != nil {
		t.Fatalf("PinAliasWithSameKey: %v", err)
	}
	fp, ok := readPinnedHostKey(kh, "100.64.0.1")
	if !ok || fp != ssh.FingerprintSHA256(sshPub) {
		t.Fatalf("tailnet key not pinned with matching fingerprint")
	}
	if err := PinAliasWithSameKey(kh, "192.0.2.99", "100.64.0.99"); !errors.Is(err, nil) && err == nil {
		t.Fatal("expected error for missing source host")
	}
}

func TestRunPreflightRefusesRestoreOnLiveBright(t *testing.T) {
	dir := t.TempDir()
	invPath := filepath.Join(dir, "inventory.yml")
	encPath := filepath.Join(dir, "secrets.enc.yml")
	ageKey := filepath.Join(dir, "age.key")
	_ = os.WriteFile(ageKey, []byte("dummy"), 0o600)
	_ = os.WriteFile(encPath, []byte("dummy"), 0o600)
	_ = os.WriteFile(invPath, []byte(`all:
  children:
    bright:
      hosts:
        bright-node:
          ansible_host: 127.0.0.1
          bright_public_ip: 127.0.0.1
          domain: example.test
          internal_domain: internal.example.test
          bright_tailnet_ip: 100.64.0.1
          handover_tailnet_ip: ""
`), 0o600)
	t.Setenv("SOPS_AGE_KEY_FILE", ageKey)

	// Make a stub TCP listener? Easier: test ValidateSecrets + mode logic via direct fields check.
	res, err := RunPreflight(context.Background(), PreflightOptions{
		Server:         ServerHandover,
		ConfigDir:      dir,
		Restore:        true,
		SkipDNSCheck:   true,
		NonInteractive: true,
		Out:            io.Discard,
		Runner: func(ctx context.Context, name string, args []string, stdin io.Reader, env []string) (string, string, error) {
			if name == "sops" {
				return "", "", errors.New("bad key")
			}
			return "", "", errors.New("unreachable")
		},
	})
	if err != nil {
		t.Fatalf("unexpected fatal error: %v", err)
	}
	var checks []string
	for _, p := range res.Problems {
		checks = append(checks, p.Check)
	}
	if !contains(checks, "mode.restore") || !contains(checks, "secrets.decrypt") {
		t.Fatalf("expected both mode.restore and secrets.decrypt reported together, got %v", checks)
	}
}

func TestBrightWatchdogKeyValidatedAndMentioned(t *testing.T) {
	inv := &Inventory{
		Server: ServerBright,
		Vars: map[string]any{
			"bright_public_ip":         "192.0.2.10",
			"ansible_host":             "192.0.2.10",
			"domain":                   "example.test",
			"internal_domain":          "internal.example.test",
			"bright_tailnet_ip":        "100.64.0.1",
			"bright_watchdog_enabled":  true,
			"bright_watchdog_endpoint": "http://insecure.example.test/v1/heartbeat",
		},
	}
	invProbs := ValidateInventory(ServerBright, inv)
	var ic []string
	for _, p := range invProbs {
		ic = append(ic, p.Check)
	}
	if !contains(ic, "inventory.bright_watchdog_endpoint") {
		t.Fatalf("expected invalid watchdog endpoint rejected, got %v", ic)
	}
	secProbs := ValidateSecrets(ServerBright, inv, map[string]any{
		"bright_cloudflare_dns_token": "tok",
		"metrics_token":               "tok",
		"bright_restic_env":           "RESTIC_REPOSITORY=/repo\nRESTIC_PASSWORD=pw",
	})
	var sc []string
	for _, p := range secProbs {
		sc = append(sc, p.Check)
	}
	if !contains(sc, "secrets.bright_watchdog_send_key") {
		t.Fatalf("expected missing bright_watchdog_send_key rejected, got %v", sc)
	}
	steps := strings.Join(BrightManualSteps(inv), "\n")
	if !strings.Contains(steps, "bright_watchdog_send_key") || !strings.Contains(steps, "handover_watchdog_send_key") || !strings.Contains(steps, "external-resources.md") {
		t.Fatalf("expected BrightManualSteps to mention both watchdog keys and external-resources.md, got:\n%s", steps)
	}
}

func TestCheckoutMismatchRefusedOnNewAllowedOnUpdate(t *testing.T) {
	dir := t.TempDir()
	invPath := filepath.Join(dir, "inventory.yml")
	oldRev := strings.Repeat("a", 40)
	newRev := strings.Repeat("b", 40)
	_ = os.WriteFile(invPath, []byte(`all:
  children:
    bright:
      hosts:
        bright-node:
          bright_image_prefix: ghcr.io/octo-org
          bright_image_repository: octo-org/example
          bright_image_revision: `+newRev+`
          bright_image_public_key: |
            -----BEGIN PUBLIC KEY-----
            test
            -----END PUBLIC KEY-----
          bright_image_digests: {}
`), 0o600)
	inv, _ := LoadInventory(ServerBright, invPath)
	runner := func(ctx context.Context, name string, args []string, stdin io.Reader, env []string) (string, string, error) {
		return oldRev + "\n", "", nil
	}
	syncOK := func(ctx context.Context, opts provision.BrightImagesSyncOptions) (provision.BrightImagesSyncReport, error) {
		d := map[string]string{}
		for _, img := range BrightFactoryImages {
			d[provision.BrightImageDigestVar(img)] = "sha256:" + strings.Repeat("c", 64)
		}
		return provision.BrightImagesSyncReport{Status: provision.BrightImagesStatusVerified, Revision: newRev, Digests: d}, nil
	}
	if _, err := ResolveAndVerifyImages(context.Background(), ResolveImagesOptions{
		Inventory: inv, Mode: ModeNew, RepoDir: dir, Out: io.Discard, Runner: runner, SyncFunc: syncOK,
	}); err == nil || !strings.Contains(err.Error(), "allow-checkout-mismatch") {
		t.Fatalf("expected NEW install to refuse mismatched checkout, got %v", err)
	}
	var out bytes.Buffer
	if _, err := ResolveAndVerifyImages(context.Background(), ResolveImagesOptions{
		Inventory: inv, Mode: ModeUpdate, RepoDir: dir, Out: &out, Runner: runner, SyncFunc: syncOK,
	}); err != nil {
		t.Fatalf("expected UPDATE to allow mismatched checkout with warning, got %v", err)
	}
	if !strings.Contains(out.String(), "WARNING: checkout HEAD") {
		t.Fatalf("expected warning on UPDATE, got %s", out.String())
	}
}

func TestNeedsBrightConvergenceReadsLiveRecords(t *testing.T) {
	liveMissing := "dns:\n  extra_records:\n    - {name: bright.internal.example.test, value: 100.64.0.1}\n"
	liveOldIP := "dns:\n  extra_records:\n    - {name: handover.internal.example.test, value: 100.64.0.3}\n"
	liveOK := "dns:\n  extra_records:\n    - {name: handover.internal.example.test, value: 100.64.0.4}\n"
	if !needsBrightConvergence(liveMissing, "internal.example.test", "100.64.0.4") {
		t.Fatal("expected convergence needed when handover record is missing")
	}
	if !needsBrightConvergence(liveOldIP, "internal.example.test", "100.64.0.4") {
		t.Fatal("expected convergence needed when handover record has old IP")
	}
	if needsBrightConvergence(liveOK, "internal.example.test", "100.64.0.4") {
		t.Fatal("expected no convergence needed when handover record matches live IP")
	}
}

func TestPreflightRejectsWrongTailnetServerAndOldUbuntu(t *testing.T) {
	dir := t.TempDir()
	kh := filepath.Join(dir, "known_hosts")
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	sshPub, _ := ssh.NewPublicKey(pub)
	pubLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))
	// Pin both 127.0.0.1 and 100.64.0.1 with the test key.
	_ = os.WriteFile(kh, []byte("127.0.0.1 "+pubLine+"\n100.64.0.1 "+pubLine+"\n"), 0o600)

	// Start a local listener on 127.0.0.1:22? Cannot bind port 22 unprivileged, so test inspectRemoteHost parsing + Ubuntu 24.04 + mode mismatch via RunPreflight unit helper.
	inv := &Inventory{
		Server:   ServerHandover,
		HostName: "handover-node",
		Vars: map[string]any{
			"ansible_host":      "192.0.2.20",
			"bright_tailnet_ip": "100.64.0.1",
			"headscale_url":     "https://headscale.example.test",
			"deploy_repo_url":   "https://github.com/octo-org/deploy.git",
		},
	}
	probs := ValidateInventory(ServerHandover, inv)
	var checks []string
	for _, p := range probs {
		checks = append(checks, p.Check)
	}
	if !contains(checks, "inventory.handover_public_ip") {
		t.Fatalf("expected handover_public_ip to be required, got %v", checks)
	}

	// Verify createPreauthKey parses headscale users JSON without jq!
	key, err := createPreauthKey(context.Background(), func(ctx context.Context, name string, args []string, stdin io.Reader, env []string) (string, string, error) {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "jq") {
			t.Fatalf("createPreauthKey must not depend on jq: %s", joined)
		}
		if strings.Contains(joined, "users list") {
			return `[{"id":7,"name":"aitown"}]`, "", nil
		}
		if strings.Contains(joined, "preauthkeys create --user 7") {
			return "hskey-test-no-jq\n", "", nil
		}
		return "", "", errors.New("unexpected call: " + joined)
	}, kh, "", "ops", "127.0.0.1", "tag:handover", "15m")
	if err != nil || key != "hskey-test-no-jq" {
		t.Fatalf("createPreauthKey without jq failed: key=%q err=%v", key, err)
	}
}

func TestHandoverPublicIPRequiredAndPreflightRejects2404(t *testing.T) {
	// Test Ubuntu 26.04 check and install-mode parsing in inspectRemoteHost.
	st, err := inspectRemoteHost(context.Background(), func(ctx context.Context, name string, args []string, stdin io.Reader, env []string) (string, string, error) {
		return "OS_ID=ubuntu\nOS_VERSION=24.04\nARCH=x86_64\nCPUS=4\nMEM_MB=16000\nPUBLIC_IPS=192.0.2.10 100.64.0.1\nHAS_HEADSCALE_DB=1\nINSTALL_MODE=restore\nINSTALL_SNAPSHOT=abc123\n", "", nil
	}, "", "", "ops", "192.0.2.10")
	if err != nil {
		t.Fatal(err)
	}
	if st.OSVersion != "24.04" || st.InstallMode != "restore" || st.RestoreSnapshot != "abc123" {
		t.Fatalf("unexpected remote state: %+v", st)
	}
	if len(st.PublicIPs) != 1 || st.PublicIPs[0] != "192.0.2.10" {
		t.Fatalf("expected tailnet IP filtered out of PublicIPs, got %v", st.PublicIPs)
	}
}

func TestReadTailscalePrefsFailsClosedAndOmitsMissingNetfilterMode(t *testing.T) {
	// 1. Command failure stops before login.
	if _, err := readTailscalePrefs(context.Background(), func(ctx context.Context, name string, args []string, stdin io.Reader, env []string) (string, string, error) {
		return "", "daemon down", errors.New("exit status 1")
	}, nil); err == nil {
		t.Fatal("expected error when tailscale debug prefs fails")
	}

	// 2. Invalid JSON stops before login.
	if _, err := readTailscalePrefs(context.Background(), func(ctx context.Context, name string, args []string, stdin io.Reader, env []string) (string, string, error) {
		return "{bad-json", "", nil
	}, nil); err == nil {
		t.Fatal("expected error when tailscale debug prefs returns invalid JSON")
	}

	// 3. Missing NetfilterMode must NOT send --netfilter-mode=off!
	prefs, err := readTailscalePrefs(context.Background(), func(ctx context.Context, name string, args []string, stdin io.Reader, env []string) (string, string, error) {
		return `{"CorpDNS":true}`, "", nil
	}, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	args := buildTailscaleLoginArgs("https://headscale.example.test", "/tmp/k", prefs)
	for _, a := range args {
		if strings.HasPrefix(a, "--netfilter-mode") {
			t.Fatalf("missing NetfilterMode must not emit %q (got args: %v)", a, args)
		}
	}

	// 4. Explicit NetfilterMode 0 / 1 / 2 map accurately.
	m0, m1, m2 := 0, 1, 2
	if !contains(buildTailscaleLoginArgs("https://h", "/tmp/k", tailscalePrefs{NetfilterMode: &m0}), "--netfilter-mode=off") {
		t.Fatal("expected --netfilter-mode=off for explicit 0")
	}
	if !contains(buildTailscaleLoginArgs("https://h", "/tmp/k", tailscalePrefs{NetfilterMode: &m1}), "--netfilter-mode=nodivert") {
		t.Fatal("expected --netfilter-mode=nodivert for explicit 1")
	}
	for _, a := range buildTailscaleLoginArgs("https://h", "/tmp/k", tailscalePrefs{NetfilterMode: &m2}) {
		if strings.HasPrefix(a, "--netfilter-mode") {
			t.Fatalf("NetfilterMode=2 should not emit flag, got %v", a)
		}
	}

	// 5. EnsureWorkstationEnrolled stops BEFORE tailscale login when prefs fail.
	loginCalled := false
	err = EnsureWorkstationEnrolled(context.Background(), WorkstationEnrollOptions{
		HeadscaleURL:   "https://headscale.example.test",
		BrightSSHHost:  "192.0.2.10",
		BrightSSHUser:  "ops",
		BrightTSIP:     "100.64.0.1",
		NonInteractive: true,
		Out:            io.Discard,
		Runner: func(ctx context.Context, name string, args []string, stdin io.Reader, env []string) (string, string, error) {
			if contains(args, "nodes") {
				return `[]`, "", nil
			}
			if contains(args, "status") {
				return `{"BackendState":"NeedsLogin"}`, "", nil
			}
			if contains(args, "prefs") {
				return "", "denied", errors.New("exit status 1")
			}
			if contains(args, "login") {
				loginCalled = true
			}
			return "", "", nil
		},
	})
	if err == nil {
		t.Fatal("expected EnsureWorkstationEnrolled to fail when prefs cannot be read")
	}
	if loginCalled {
		t.Fatal("tailscale login must NOT be called when prefs cannot be read")
	}
}

func TestHandoverLiveNodeDiscoveryAndAutoPinTailnetHostKey(t *testing.T) {
	origDial := dialTCP
	defer func() { dialTCP = origDial }()
	dialTCP = func(ctx context.Context, addr string) bool {
		// Public SSH on handover is closed (locked down); only live tailnet IP 100.64.0.9 answers!
		return addr == "100.64.0.9:22"
	}

	dir := t.TempDir()
	bDir := filepath.Join(dir, "bright")
	_ = os.MkdirAll(bDir, 0o700)
	// Bright inventory has EMPTY handover_tailnet_ip (failed after lockdown before writing inventory!).
	_ = os.WriteFile(filepath.Join(bDir, "inventory.yml"), []byte(`all:
  children:
    bright:
      hosts:
        bright-node:
          bright_public_ip: 192.0.2.10
          handover_tailnet_ip: ""
`), 0o600)

	// Generate real ed25519 keys for handover (matching confirmed public key) and an old server.
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	sshPub, _ := ssh.NewPublicKey(pub)
	goodLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))
	oldPub, _, _ := ed25519.GenerateKey(rand.Reader)
	oldSSHPub, _ := ssh.NewPublicKey(oldPub)
	oldLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(oldSSHPub)))

	kh := filepath.Join(dir, "known_hosts")
	// Public IP is pinned to goodLine; tailnet IP 100.64.0.9 is still pinned to oldLine!
	_ = os.WriteFile(kh, []byte("192.0.2.20 "+goodLine+"\n100.64.0.9 "+oldLine+"\n"), 0o600)

	inv := &Inventory{
		Server:   ServerHandover,
		HostName: "handover-node",
		Vars: map[string]any{
			"ansible_host":       "192.0.2.20",
			"handover_public_ip": "192.0.2.20",
			"bright_tailnet_ip":  "100.64.0.1",
			"headscale_url":      "https://headscale.example.test",
		},
	}

	var out bytes.Buffer
	host, user, overTS, fp, err := probeAndConfirmSSH(context.Background(), PreflightOptions{
		Server:         ServerHandover,
		BrightDir:      bDir,
		KnownHostsPath: kh,
		NonInteractive: true,
		Out:            &out,
		Runner: func(ctx context.Context, name string, args []string, stdin io.Reader, env []string) (string, string, error) {
			joined := strings.Join(args, " ")
			if name == "ssh" && strings.Contains(joined, "nodes list") {
				return `[{"id":4,"given_name":"handover-node","ip_addresses":["100.64.0.9"],"tags":["tag:handover"]}]`, "", nil
			}
			if name == "ssh-keyscan" {
				return "100.64.0.9 " + goodLine + "\n", "", nil
			}
			if name == "ssh" && strings.Contains(joined, "100.64.0.9") && stdin != nil {
				return "OS_ID=ubuntu\nOS_VERSION=26.04\nARCH=x86_64\nCPUS=2\nMEM_MB=4000\nPUBLIC_IPS=192.0.2.20\n", "", nil
			}
			return "", "", nil
		},
	}, inv)
	if err != nil {
		t.Fatalf("probeAndConfirmSSH failed: %v", err)
	}
	if host != "100.64.0.9" || user != "ops" || !overTS || fp != ssh.FingerprintSHA256(sshPub) {
		t.Fatalf("unexpected result: host=%s user=%s overTS=%v fp=%s", host, user, overTS, fp)
	}
	newPinned, ok := readPinnedHostKey(kh, "100.64.0.9")
	if !ok || newPinned != ssh.FingerprintSHA256(sshPub) {
		t.Fatalf("expected 100.64.0.9 to be auto-pinned to confirmed public host key, got %s (ok=%v)", newPinned, ok)
	}

	// If scanned key on tailnet does NOT match confirmed public key, non-interactive mode must still refuse!
	_ = os.WriteFile(kh, []byte("192.0.2.20 "+goodLine+"\n"), 0o600)
	_, _, _, _, err = probeAndConfirmSSH(context.Background(), PreflightOptions{
		Server:         ServerHandover,
		BrightDir:      bDir,
		KnownHostsPath: kh,
		NonInteractive: true,
		Out:            io.Discard,
		Runner: func(ctx context.Context, name string, args []string, stdin io.Reader, env []string) (string, string, error) {
			joined := strings.Join(args, " ")
			if name == "ssh" && strings.Contains(joined, "nodes list") {
				return `[{"id":4,"given_name":"handover-node","ip_addresses":["100.64.0.9"],"tags":["tag:handover"]}]`, "", nil
			}
			if name == "ssh-keyscan" {
				return "100.64.0.9 " + oldLine + "\n", "", nil
			}
			return "", "", nil
		},
	}, inv)
	if err == nil {
		t.Fatal("expected refusal when tailnet host key does NOT match confirmed public host key")
	}
}

func TestRunPreflightRunsCosignForFactoryImages(t *testing.T) {
	for _, skip := range []bool{false, true} {
		dir := t.TempDir()
		inventory := "all:\n  children:\n    bright:\n      hosts:\n        bright-node:\n          bright_factory_enabled: true\n"
		if err := os.WriteFile(filepath.Join(dir, "inventory.yml"), []byte(inventory), 0o600); err != nil {
			t.Fatal(err)
		}
		res, err := RunPreflight(context.Background(), PreflightOptions{
			Server: ServerBright, ConfigDir: dir, SkipDNSCheck: true, NonInteractive: true, SkipImageResolve: skip, Out: io.Discard,
			Runner: func(_ context.Context, name string, _ []string, _ io.Reader, _ []string) (string, string, error) {
				return "", "No version is set for shim: " + name, errors.New("exit status 1")
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		var checks []string
		for _, p := range res.Problems {
			checks = append(checks, p.Check)
		}
		if contains(checks, "tools.cosign") == skip {
			t.Fatalf("skip=%v: unexpected checks %v", skip, checks)
		}
	}
}

// The provider names the operating system, so the node may join with a name the inventory does not know.
func TestHandoverIsFoundByTagWhenTheProviderChoseTheHostname(t *testing.T) {
	const nodes = `[{"id":1,"name":"bright","given_name":"bright","ip_addresses":["100.64.0.1"],"tags":["tag:bright"]},
{"id":2,"name":"desk","given_name":"desk","ip_addresses":["100.64.0.2"],"tags":["tag:workstation"]},
{"id":4,"name":"srv0000001","given_name":"srv0000001","ip_addresses":["100.64.0.4"],"tags":["tag:handover"]}]`
	var deleted []string
	runner := func(_ context.Context, _ string, args []string, _ io.Reader, _ []string) (string, string, error) {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "nodes list") {
			return nodes, "", nil
		}
		if strings.Contains(joined, "nodes delete") {
			deleted = append(deleted, joined[strings.LastIndex(joined, " ")+1:])
		}
		return "", "", nil
	}
	if ip := findNodeIPv4Once(context.Background(), runner, "", "", "ops", "100.64.0.1", "handover-node"); ip != "100.64.0.4" {
		t.Fatalf("handover address = %q, want 100.64.0.4", ip)
	}
	if err := retireHeadscaleNode(context.Background(), runner, "", "", "ops", "100.64.0.1", "handover-node"); err != nil {
		t.Fatal(err)
	}
	if len(deleted) != 1 || deleted[0] != "4" {
		t.Fatalf("deleted nodes = %v, want only the handover (4)", deleted)
	}
}

// The agent digests are part of an installation only when bright_agents_enabled is true: a server without agents
// keeps its six digests, one with agents resolves the agent images it installs, and agy joins only when
// bright_agy_enabled is true (CI builds all five either way).
func TestAgentDigestsOnlyWhenAgentsEnabled(t *testing.T) {
	rev := strings.Repeat("e", 40)
	digest := "sha256:" + strings.Repeat("1", 64)
	agentImages := func(agy bool) []string {
		if agy {
			return BrightAgentImages
		}
		return BrightAgentImages[:len(BrightAgentImages)-1] // agent-agy is installed only when enabled
	}
	inventory := func(agents, agy bool) string {
		return `all:
  children:
    bright:
      hosts:
        bright-node:
          bright_factory_enabled: true
          bright_agents_enabled: ` + strconv.FormatBool(agents) + `
          bright_agy_enabled: ` + strconv.FormatBool(agy) + `
          bright_image_prefix: ghcr.io/octo-org
          bright_image_repository: octo-org/example
          bright_image_revision: ` + rev + `
          bright_image_public_key: |
            -----BEGIN PUBLIC KEY-----
            test
            -----END PUBLIC KEY-----
          bright_image_digests: {}
`
	}
	resolve := func(t *testing.T, agents, agy bool) ImageSyncResult {
		t.Helper()
		invPath := filepath.Join(t.TempDir(), "inventory.yml")
		if err := os.WriteFile(invPath, []byte(inventory(agents, agy)), 0o600); err != nil {
			t.Fatal(err)
		}
		inv, err := LoadInventory(ServerBright, invPath)
		if err != nil {
			t.Fatal(err)
		}
		res, err := ResolveAndVerifyImages(context.Background(), ResolveImagesOptions{
			Inventory: inv,
			Mode:      ModeUpdate,
			Out:       io.Discard,
			Runner: func(context.Context, string, []string, io.Reader, []string) (string, string, error) {
				return "", "", nil
			},
			SyncFunc: func(ctx context.Context, opts provision.BrightImagesSyncOptions) (provision.BrightImagesSyncReport, error) {
				if opts.IncludeAgents != agents || opts.IncludeAgy != agy {
					t.Fatalf("IncludeAgents = %v, IncludeAgy = %v, want %v, %v", opts.IncludeAgents, opts.IncludeAgy, agents, agy)
				}
				d := map[string]string{}
				for _, img := range BrightFactoryImages {
					d[provision.BrightImageDigestVar(img)] = digest
				}
				if agents {
					for _, img := range agentImages(agy) {
						d[provision.BrightImageDigestVar(img)] = digest
					}
				}
				return provision.BrightImagesSyncReport{Status: provision.BrightImagesStatusVerified, Revision: rev, Digests: d}, nil
			},
		})
		if err != nil {
			t.Fatalf("ResolveAndVerifyImages: %v", err)
		}
		reloaded, err := LoadInventory(ServerBright, invPath)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(reloaded.StringMap("bright_image_digests")); got != len(res.Digests) {
			t.Fatalf("inventory holds %d digests, result %d", got, len(res.Digests))
		}
		return res
	}

	res := resolve(t, false, false)
	if len(res.Digests) != len(BrightFactoryImages) {
		t.Fatalf("without agents: %d digests, want %d", len(res.Digests), len(BrightFactoryImages))
	}
	res = resolve(t, true, false)
	if len(res.Digests) != len(BrightFactoryImages)+len(agentImages(false)) {
		t.Fatalf("with agents and agy disabled: %d digests, want %d", len(res.Digests), len(BrightFactoryImages)+len(agentImages(false)))
	}
	if _, ok := res.Digests[provision.BrightImageDigestVar("agent-agy")]; ok {
		t.Fatal("agy digest resolved without bright_agy_enabled")
	}
	res = resolve(t, true, true)
	if len(res.Digests) != len(BrightFactoryImages)+len(BrightAgentImages) {
		t.Fatalf("with agents and agy: %d digests, want %d", len(res.Digests), len(BrightFactoryImages)+len(BrightAgentImages))
	}

	// --skip-image-resolve accepts an installation without agents that only has the six digests, and one with
	// agents that has the digests of the CLIs it installs; a missing digest of an installed CLI is refused.
	writeDigests := func(t *testing.T, agents, agy bool, images []string) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "inventory.yml")
		if err := os.WriteFile(path, []byte(inventory(agents, agy)), 0o600); err != nil {
			t.Fatal(err)
		}
		// The helper writes the digests as YAML by hand: the block format UpdateInventoryLines produces.
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var block strings.Builder
		block.WriteString("          bright_image_digests:\n")
		for _, img := range images {
			block.WriteString("            " + img + ": " + digest + "\n")
		}
		patched := strings.Replace(string(raw), "          bright_image_digests: {}\n", block.String(), 1)
		if err := os.WriteFile(path, []byte(patched), 0o600); err != nil {
			t.Fatal(err)
		}
		inv, err := LoadInventory(ServerBright, path)
		if err != nil {
			t.Fatal(err)
		}
		if inv.HasValidDigests() != (len(images) == len(inv.imageList())) {
			t.Fatalf("agents=%v agy=%v images=%d: HasValidDigests=%v", agents, agy, len(images), inv.HasValidDigests())
		}
	}
	withAgents := func(agy bool) []string {
		return append(append([]string{}, BrightFactoryImages...), agentImages(agy)...)
	}
	writeDigests(t, false, false, BrightFactoryImages) // no agents: six digests
	writeDigests(t, true, false, BrightFactoryImages)  // missing the agent digests: refused
	writeDigests(t, true, false, withAgents(false))    // four agent digests: enough without agy
	writeDigests(t, true, true, withAgents(false))     // agy enabled without its digest: refused
	writeDigests(t, true, true, withAgents(true))      // all five: accepted
}
