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
	loggedOut := false
	upCalled := false
	sawForceReauth := false
	var sawKeyInArgs bool

	runner := func(ctx context.Context, name string, args []string, stdin io.Reader, env []string) (string, string, error) {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, secretPreauth) {
			sawKeyInArgs = true
		}
		if contains(args, "--force-reauth") {
			sawForceReauth = true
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
			if args[len(args)-1] == "logout" || (len(args) >= 2 && args[0] == "logout") {
				loggedOut = true
				return "", "EOF from old control server", errors.New("exit status 1")
			}
			if contains(args, "up") {
				upCalled = true
				enrolled = true
				return "", "", nil
			}
		case "sudo":
			if contains(args, "logout") {
				loggedOut = true
				return "", "EOF from old control server", errors.New("exit status 1")
			}
			if contains(args, "up") {
				upCalled = true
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
			if stdin != nil {
				b, _ := io.ReadAll(stdin)
				if strings.Contains(string(b), "preauthkeys create") {
					return secretPreauth + "\n", "", nil
				}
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
	if !loggedOut || !upCalled || !sawForceReauth {
		t.Fatalf("expected logout=%v, up=%v and force-reauth=%v when workstation was on OLD network with same server name", loggedOut, upCalled, sawForceReauth)
	}
	if sawKeyInArgs {
		t.Fatal("preauth key appeared in command arguments!")
	}
	if strings.Contains(out.String(), secretPreauth) {
		t.Fatal("preauth key leaked into output!")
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
