package secrets

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/config"
)

type stubPromptIO struct {
	tty     bool
	lines   []string
	secrets []string
	out     []string
}

func (s *stubPromptIO) IsTTY() bool { return s.tty }
func (s *stubPromptIO) Printf(format string, args ...any) {
	s.out = append(s.out, format)
}
func (s *stubPromptIO) ReadLine(_, def string) (string, error) {
	if len(s.lines) == 0 {
		return def, nil
	}
	v := s.lines[0]
	s.lines = s.lines[1:]
	if v == "" {
		return def, nil
	}
	return v, nil
}
func (s *stubPromptIO) ReadSecret(_ string) (string, error) {
	if len(s.secrets) == 0 {
		return "", nil
	}
	v := s.secrets[0]
	s.secrets = s.secrets[1:]
	return v, nil
}

func TestFetchHubImageDigestsParsingAndValidation(t *testing.T) {
	ctx := context.Background()
	h := strings.Repeat("1", 64)
	sb := strings.Repeat("2", 64)
	ep := strings.Repeat("3", 64)
	base := strings.Repeat("4", 64)
	gw := strings.Repeat("5", 64)
	hk := strings.Repeat("6", 64)
	hkHub := strings.Repeat("7", 64)
	att := strings.Repeat("f", 64) // attestation digest must NOT override image digest

	fakeGH := func(_ context.Context, name string, args []string, _ io.Reader) (string, string, error) {
		if name != "gh" {
			return "", "", os.ErrInvalid
		}
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "run list"):
			return `[{"databaseId":12345,"url":"https://github.com/acme/aitown/actions/runs/12345"}]`, "", nil
		case strings.Contains(joined, "--json url,jobs"):
			return `{
				"url":"https://github.com/acme/aitown/actions/runs/12345",
				"jobs":[
					{"databaseId":1,"name":"publish + sign (hermes)","conclusion":"success"},
					{"databaseId":2,"name":"publish + sign (sandbox-broker)","conclusion":"success"},
					{"databaseId":3,"name":"publish + sign (sandbox-egress-proxy)","conclusion":"success"},
					{"databaseId":4,"name":"publish + sign (sandbox-base)","conclusion":"success"},
					{"databaseId":5,"name":"publish + sign (credential-gateway)","conclusion":"success"},
					{"databaseId":6,"name":"publish + sign (housekeeper)","conclusion":"success"},
					{"databaseId":7,"name":"publish + sign (housekeeper-hub)","conclusion":"success"}
				]
			}`, "", nil
		case strings.Contains(joined, "--job 1 --log"):
			return "Sign image REF: ghcr.io/acme/aitown-hermes@sha256:" + h + "\nAttest SBOM ghcr.io/acme/aitown-hermes@sha256:" + att + "\n  IMAGE: hermes\n  DIGEST: sha256:" + h, "", nil
		case strings.Contains(joined, "--job 2 --log"):
			return "  IMAGE: sandbox-broker\n  DIGEST: sha256:" + sb, "", nil
		case strings.Contains(joined, "--job 3 --log"):
			return "  IMAGE: sandbox-egress-proxy\n  DIGEST: sha256:" + ep, "", nil
		case strings.Contains(joined, "--job 4 --log"):
			return "  IMAGE: sandbox-base\n  DIGEST: sha256:" + base, "", nil
		case strings.Contains(joined, "--job 5 --log"):
			return "  IMAGE: credential-gateway\n  DIGEST: sha256:" + gw, "", nil
		case strings.Contains(joined, "--job 6 --log"):
			return "  IMAGE: housekeeper\n  DIGEST: sha256:" + hk, "", nil
		case strings.Contains(joined, "--job 7 --log"):
			return "  IMAGE: housekeeper-hub\n  DIGEST: sha256:" + hkHub, "", nil
		}
		return "", "", nil
	}

	got, err := FetchHubImageDigests(ctx, fakeGH, "")
	if err != nil {
		t.Fatalf("FetchHubImageDigests failed: %v", err)
	}
	if got.ImagePrefix != "ghcr.io/acme" || got.Repository != "acme/aitown" || got.Hermes != "sha256:"+h || got.CredentialGateway != "sha256:"+gw {
		t.Fatalf("unexpected digests: %+v", got)
	}
	if got.Housekeeper != "sha256:"+hk || got.HousekeeperHub != "sha256:"+hkHub {
		t.Fatalf("housekeeper digests must not be mistaken for each other: %+v", got)
	}

	// Zeroed digest must be rejected.
	zeroGH := func(c context.Context, name string, args []string, r io.Reader) (string, string, error) {
		if strings.Contains(strings.Join(args, " "), "--job 5 --log") {
			return "  IMAGE: credential-gateway\n  DIGEST: sha256:" + strings.Repeat("0", 64), "", nil
		}
		return fakeGH(c, name, args, r)
	}
	if _, err := FetchHubImageDigests(ctx, zeroGH, "12345"); err == nil {
		t.Fatal("expected zero digest to fail")
	}
}

func TestRunInitWizardRequiresTTY(t *testing.T) {
	_, err := RunInitWizard(context.Background(), &stubPromptIO{tty: false}, InitWizardOptions{
		Repo:         t.TempDir(),
		AgeRecipient: "age1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq",
	})
	if err == nil || !strings.Contains(err.Error(), "TTY") {
		t.Fatalf("expected TTY error, got %v", err)
	}
}

func TestRunInitWizardRealSopsEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("sops"); err != nil {
		t.Skip("sops unavailable")
	}
	if _, err := exec.LookPath("age-keygen"); err != nil {
		t.Skip("age-keygen unavailable")
	}
	keyFile := filepath.Join(t.TempDir(), "keys.txt")
	outKey, err := exec.Command("age-keygen", "-o", keyFile).CombinedOutput()
	if err != nil {
		t.Fatalf("age-keygen failed: %v (%s)", err, string(outKey))
	}
	t.Setenv("SOPS_AGE_KEY_FILE", keyFile)
	keyBytes, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	recipient := ""
	for _, line := range strings.Split(string(keyBytes), "\n") {
		if strings.HasPrefix(line, "# public key: ") {
			recipient = strings.TrimSpace(strings.TrimPrefix(line, "# public key: "))
		}
	}

	repo := setupPrepareRepo(t)
	cfg := config.ExampleConfig()
	cfg.Domain = "acme.test"
	cfg.InternalDomain = "internal.acme.test"
	cfg.Hub.Host = "198.51.100.10"
	cfg.Forge.URL = "https://forge.internal.acme.test"

	d := strings.Repeat("a", 64)
	fakeGH := func(_ context.Context, name string, args []string, stdin io.Reader) (string, string, error) {
		if name != "gh" {
			return defaultRunner(context.Background(), name, args, stdin)
		}
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "run list"):
			return `[{"databaseId":77,"url":"https://github.com/acme/aitown/actions/runs/77"}]`, "", nil
		case strings.Contains(joined, "--json url,jobs"):
			return `{"url":"https://github.com/acme/aitown/actions/runs/77","jobs":[{"databaseId":1,"name":"publish + sign (hermes)","conclusion":"success"}]}`, "", nil
		case strings.Contains(joined, "--log"):
			return strings.Join([]string{
				"  IMAGE: hermes", "  DIGEST: sha256:" + d,
				"  IMAGE: sandbox-broker", "  DIGEST: sha256:" + d,
				"  IMAGE: sandbox-egress-proxy", "  DIGEST: sha256:" + d,
				"  IMAGE: sandbox-base", "  DIGEST: sha256:" + d,
				"  IMAGE: credential-gateway", "  DIGEST: sha256:" + d,
			}, "\n"), "", nil
		}
		return "", "", nil
	}

	// Prompts match GatewayCredentialNames() sorted order:
	// AITOWN_WOODPECKER_TOKEN, ANTHROPIC_API_KEY, FIRECRAWL_API_KEY, GOOGLE_API_KEY, MINIMAX_API_KEY, OPENAI_API_KEY, TELEGRAM_BOT_TOKEN, ZAI_API_KEY
	prompts := &stubPromptIO{
		tty: true,
		secrets: []string{
			"cf-token-init",   // hub-core CLOUDFLARE_DNS_API_TOKEN
			"",                // KOMODO_INIT_ADMIN_PASSWORD (auto)
			"",                // AITOWN_WOODPECKER_TOKEN
			"sk-ant-init",     // ANTHROPIC_API_KEY
			"",                // FIRECRAWL_API_KEY
			"",                // GOOGLE_API_KEY
			"",                // MINIMAX_API_KEY
			"",                // OPENAI_API_KEY
			"111:hermes-bot",  // TELEGRAM_BOT_TOKEN
			"",                // ZAI_API_KEY
			"",                // spoke-cloudflare (reuse hub-core cf-token-init)
			"ro-pat-secret",   // spoke-argocd-repo password
			"R2ACCESSKEY",     // Cloudflare R2 Access Key ID (AWS_ACCESS_KEY_ID)
			"R2SECRETVALUE",   // Cloudflare R2 Secret Access Key (AWS_SECRET_ACCESS_KEY)
			"111:hermes-bot",  // intentionally duplicate bot_token (must be rejected & re-prompted)
			"222:alert-bot",   // dedicated Alertmanager bot_token
		},
		lines: []string{
			"",                                 // spoke-forgejo email default (admin@acme.test)
			"",                                 // spoke-argocd-repo url default (GitOpsRepo)
			"",                                 // spoke-argocd-repo username default (gitops-reader)
			"",                                 // backup storage provider default (cloudflare-r2)
			"0123456789abcdef0123456789abcdef", // Cloudflare Account ID
			"aitown-backups",                   // Cloudflare R2 bucket name
			"-100777888999",                    // Alertmanager chat_id
		},
	}

	rep, err := RunInitWizard(context.Background(), prompts, InitWizardOptions{
		Repo:         repo,
		Config:       cfg,
		AgeRecipient: recipient,
		GitOpsRepo:   "https://github.com/acme/gitops-private.git",
		Bootstrap:    true,
		RunDigests:   fakeGH,
	})
	if err != nil {
		t.Fatalf("RunInitWizard failed: %v", err)
	}
	if rep.Status != "encrypted" || len(rep.Created) != 12 {
		t.Fatalf("unexpected wizard report: %+v", rep)
	}

	// Verify derived Cloudflare R2 bucket paths on spoke-backup-forge and reused Cloudflare token.
	plainForgeBackup, err := Decrypt(context.Background(), nil, filepath.Join(repo, "secrets", "spoke-backup-forge.sops.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	wantForge := "s3:https://0123456789abcdef0123456789abcdef.r2.cloudflarestorage.com/aitown-backups/spoke-forgejo"
	wantK3s := "s3:https://0123456789abcdef0123456789abcdef.r2.cloudflarestorage.com/aitown-backups/spoke-k3s"
	if !strings.Contains(plainForgeBackup, wantForge) || !strings.Contains(plainForgeBackup, wantK3s) || !strings.Contains(plainForgeBackup, "AWS_DEFAULT_REGION: auto") {
		t.Fatalf("expected derived Restic R2 paths and auto region, got:\n%s", plainForgeBackup)
	}
	plainHubCore, err := Decrypt(context.Background(), nil, filepath.Join(repo, "secrets", "hub-core.sops.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plainHubCore, "cf-token-init") || !strings.Contains(plainHubCore, "sha256:"+d) {
		t.Fatalf("expected hub-core values encrypted cleanly, got:\n%s", plainHubCore)
	}

	// Verify generic S3-compatible provider also works cleanly.
	s3Repo := setupPrepareRepo(t)
	s3Prompts := &stubPromptIO{
		tty: true,
		secrets: []string{
			"cf-token-init",
			"",
			"", "", "", "", "", "", "111:hermes-bot",
			"", // ZAI_API_KEY
			"",
			"ro-pat-secret",
			"AKIATESTKEY",
			"S3SECRETVALUE",
			"222:alert-bot",
		},
		lines: []string{
			"", "", "",
			"s3",
			"s3:https://s3.acme.test/backups",
			"eu-central-1",
			"-100777888999",
		},
	}
	s3Rep, err := RunInitWizard(context.Background(), s3Prompts, InitWizardOptions{
		Repo:         s3Repo,
		Config:       cfg,
		AgeRecipient: recipient,
		GitOpsRepo:   "https://github.com/acme/gitops-private.git",
		Bootstrap:    true,
		RunDigests:   fakeGH,
	})
	if err != nil || s3Rep.Status != "encrypted" {
		t.Fatalf("RunInitWizard S3 failed: %v (%+v)", err, s3Rep)
	}
	plainHubBackup, err := Decrypt(context.Background(), nil, filepath.Join(s3Repo, "secrets", "hub-backup.sops.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plainHubBackup, "s3:https://s3.acme.test/backups/hub") || !strings.Contains(plainHubBackup, "AWS_DEFAULT_REGION: eu-central-1") {
		t.Fatalf("expected S3 hub path and region, got:\n%s", plainHubBackup)
	}
}

func TestBuildHubCoreYAMLHousekeeperDigestsAreOptional(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Domain: "acme.test"}
	cfg.Hub.Host = "198.51.100.10"
	dg := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	base := HubImageDigests{
		ImagePrefix: "ghcr.io/acme", Repository: "acme/aitown",
		Hermes: dg("1"), SandboxBroker: dg("2"), SandboxEgressProxy: dg("3"), SandboxBase: dg("4"), CredentialGateway: dg("5"),
	}

	out, err := BuildHubCoreYAML(repo, cfg, base, "cf-token", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "HOUSEKEEPER") {
		t.Fatalf("housekeeper digests must be absent when CI did not produce them:\n%s", out)
	}

	base.Housekeeper, base.HousekeeperHub = dg("6"), dg("7")
	out, err = BuildHubCoreYAML(repo, cfg, base, "cf-token", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"AITOWN_HOUSEKEEPER_DIGEST: " + dg("6"), "AITOWN_HOUSEKEEPER_HUB_DIGEST: " + dg("7")} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
}
