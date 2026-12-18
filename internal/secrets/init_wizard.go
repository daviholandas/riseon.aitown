package secrets

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"gopkg.in/yaml.v3"
)

// PromptIO abstracts interactive TTY prompts for unit-testable workstation wizards.
type PromptIO interface {
	IsTTY() bool
	Printf(format string, args ...any)
	ReadLine(prompt, defaultVal string) (string, error)
	ReadSecret(prompt string) (string, error)
}

// HubImageDigests holds the signed GHCR image digests produced by Hub Images CI. The five Hub images are required;
// the two opt-in Factory Housekeeper digests are optional and written to hub-core only when CI produced them.
type HubImageDigests struct {
	ImagePrefix        string `json:"image_prefix"`
	Repository         string `json:"repository"`
	Hermes             string `json:"hermes"`
	SandboxBroker      string `json:"sandbox_broker"`
	SandboxEgressProxy string `json:"sandbox_egress_proxy"`
	SandboxBase        string `json:"sandbox_base"`
	CredentialGateway  string `json:"credential_gateway"`
	Housekeeper        string `json:"housekeeper,omitempty"`
	HousekeeperHub     string `json:"housekeeper_hub,omitempty"`
}

var (
	digestValueRE   = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	summaryDigestRE = regexp.MustCompile(`AITOWN_(HERMES|SANDBOX_BROKER|SANDBOX_EGRESS_PROXY|SANDBOX_BASE|CREDENTIAL_GATEWAY|HOUSEKEEPER_HUB|HOUSEKEEPER)_DIGEST=(sha256:[0-9a-f]{64})`)
	signRefRE       = regexp.MustCompile(`REF:\s*(ghcr\.io/[^\s/@]+/aitown-(hermes|sandbox-broker|sandbox-egress-proxy|sandbox-base|credential-gateway|housekeeper-hub|housekeeper))@(sha256:[0-9a-f]{64})`)
	jobEnvImageRE   = regexp.MustCompile(`\bIMAGE:\s*(hermes|sandbox-broker|sandbox-egress-proxy|sandbox-base|credential-gateway|housekeeper-hub|housekeeper)\b`)
	jobEnvDigestRE  = regexp.MustCompile(`\bDIGEST:\s*(sha256:[0-9a-f]{64})\b`)
	ghRunSlugRE     = regexp.MustCompile(`https://github\.com/([^/]+/[^/]+)/actions/runs/`)
)

func validNonZeroDigest(d string) bool {
	if !digestValueRE.MatchString(d) {
		return false
	}
	return strings.Trim(strings.TrimPrefix(d, "sha256:"), "0") != ""
}

func (d *HubImageDigests) setImage(img, digest string) {
	if !validNonZeroDigest(digest) {
		return
	}
	switch img {
	case "hermes":
		d.Hermes = digest
	case "sandbox-broker":
		d.SandboxBroker = digest
	case "sandbox-egress-proxy":
		d.SandboxEgressProxy = digest
	case "sandbox-base":
		d.SandboxBase = digest
	case "credential-gateway":
		d.CredentialGateway = digest
	case "housekeeper":
		d.Housekeeper = digest
	case "housekeeper-hub":
		d.HousekeeperHub = digest
	}
}

func (d HubImageDigests) complete() bool {
	return strings.TrimSpace(d.ImagePrefix) != "" &&
		strings.TrimSpace(d.Repository) != "" &&
		validNonZeroDigest(d.Hermes) &&
		validNonZeroDigest(d.SandboxBroker) &&
		validNonZeroDigest(d.SandboxEgressProxy) &&
		validNonZeroDigest(d.SandboxBase) &&
		validNonZeroDigest(d.CredentialGateway)
}

func parseDigestsFromLog(logText string, out *HubImageDigests) {
	if out == nil {
		return
	}
	// 1. Explicit AITOWN_*_DIGEST=... lines (e.g., if printed verbatim)
	for _, m := range summaryDigestRE.FindAllStringSubmatch(logText, -1) {
		img := strings.ToLower(strings.ReplaceAll(m[1], "_", "-"))
		out.setImage(img, m[2])
	}
	// 2. Cosign sign step REF line: REF: ghcr.io/<owner>/aitown-<imgName>@sha256:...
	for _, m := range signRefRE.FindAllStringSubmatch(logText, -1) {
		refParts := strings.SplitN(m[1], "/", 3)
		if len(refParts) >= 2 && out.ImagePrefix == "" {
			out.ImagePrefix = refParts[0] + "/" + strings.ToLower(refParts[1])
		}
		out.setImage(m[2], m[3])
	}
	// 3. Publish digest step env lines: IMAGE: <imgName> followed shortly by DIGEST: sha256:...
	lines := strings.Split(logText, "\n")
	curImg := ""
	for _, line := range lines {
		if m := jobEnvImageRE.FindStringSubmatch(line); len(m) == 2 {
			curImg = m[1]
			continue
		}
		if curImg != "" {
			if m := jobEnvDigestRE.FindStringSubmatch(line); len(m) == 2 {
				out.setImage(curImg, m[1])
				curImg = ""
			}
		}
	}
}

// FetchHubImageDigests resolves the five signed Hub image digests from the latest successful Hub Images run on main.
func FetchHubImageDigests(ctx context.Context, run CommandRunner, runID string) (HubImageDigests, error) {
	if run == nil {
		run = defaultRunner
	}
	var out HubImageDigests
	if strings.TrimSpace(runID) == "" {
		listOut, stderr, err := run(ctx, "gh", []string{"run", "list", "--branch", "main", "--workflow", "Hub Images", "--status", "success", "--limit", "1", "--json", "databaseId,url"}, nil)
		if err != nil {
			return out, fmt.Errorf("list Hub Images workflow runs: %w (%s)", err, strings.TrimSpace(stderr))
		}
		var runs []struct {
			DatabaseID int64  `json:"databaseId"`
			URL        string `json:"url"`
		}
		if err := json.Unmarshal([]byte(listOut), &runs); err != nil || len(runs) == 0 || runs[0].DatabaseID <= 0 {
			return out, errors.New("no successful Hub Images workflow run found on main")
		}
		runID = strconv.FormatInt(runs[0].DatabaseID, 10)
		if m := ghRunSlugRE.FindStringSubmatch(runs[0].URL); len(m) == 2 {
			out.Repository = m[1]
			owner, _, _ := strings.Cut(m[1], "/")
			out.ImagePrefix = "ghcr.io/" + strings.ToLower(owner)
		}
	}

	viewOut, stderr, err := run(ctx, "gh", []string{"run", "view", strings.TrimSpace(runID), "--json", "url,jobs"}, nil)
	if err != nil {
		return out, fmt.Errorf("inspect Hub Images run %s: %w (%s)", runID, err, strings.TrimSpace(stderr))
	}
	var runMeta struct {
		URL  string `json:"url"`
		Jobs []struct {
			DatabaseID int64  `json:"databaseId"`
			Name       string `json:"name"`
			Conclusion string `json:"conclusion"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal([]byte(viewOut), &runMeta); err != nil {
		return out, fmt.Errorf("parse Hub Images run metadata: %w", err)
	}
	if out.Repository == "" {
		if m := ghRunSlugRE.FindStringSubmatch(runMeta.URL); len(m) == 2 {
			out.Repository = m[1]
			owner, _, _ := strings.Cut(m[1], "/")
			out.ImagePrefix = "ghcr.io/" + strings.ToLower(owner)
		}
	}
	if out.Repository == "" {
		repoOut, _, rErr := run(ctx, "gh", []string{"repo", "view", "--json", "nameWithOwner"}, nil)
		if rErr == nil {
			var repoMeta struct {
				NameWithOwner string `json:"nameWithOwner"`
			}
			if json.Unmarshal([]byte(repoOut), &repoMeta) == nil && repoMeta.NameWithOwner != "" {
				out.Repository = repoMeta.NameWithOwner
				owner, _, _ := strings.Cut(repoMeta.NameWithOwner, "/")
				out.ImagePrefix = "ghcr.io/" + strings.ToLower(owner)
			}
		}
	}

	for _, job := range runMeta.Jobs {
		if !strings.HasPrefix(job.Name, "publish + sign") || job.Conclusion != "success" || job.DatabaseID <= 0 {
			continue
		}
		logOut, _, logErr := run(ctx, "gh", []string{"run", "view", strings.TrimSpace(runID), "--job", strconv.FormatInt(job.DatabaseID, 10), "--log"}, nil)
		if logErr != nil {
			continue
		}
		parseDigestsFromLog(logOut, &out)
	}
	if !out.complete() {
		return out, errors.New("could not resolve all five non-zero signed Hub image digests from Hub Images run")
	}
	return out, nil
}

func randomSecretHex(nbytes int) (string, error) {
	b := make([]byte, nbytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// BuildHubCoreYAML renders secrets/hub-core plaintext YAML in memory from config, signed image digests,
// operator Cloudflare DNS token, and generated Komodo secrets. Plaintext never touches disk.
func BuildHubCoreYAML(repoDir string, cfg config.Config, digests HubImageDigests, cloudflareToken, komodoAdminPass string) ([]byte, error) {
	if strings.TrimSpace(cfg.Domain) == "" || cfg.Domain == "example.com" {
		return nil, errors.New("set a real domain in config.yaml before creating hub-core")
	}
	if ip := net.ParseIP(cfg.Hub.Host); ip == nil || ip.To4() == nil {
		return nil, errors.New("hub.host must be an IPv4 address to build hub-core")
	}
	if strings.TrimSpace(cloudflareToken) == "" || strings.ContainsAny(cloudflareToken, "\r\n\x00") || strings.Contains(cloudflareToken, "replace-") {
		return nil, errors.New("invalid CLOUDFLARE_DNS_API_TOKEN")
	}
	if !digests.complete() {
		return nil, errors.New("all five signed Hub image digests and repository metadata are required")
	}
	raw, err := os.ReadFile(filepath.Join(repoDir, "secrets", "examples", "hub-core.example.yaml"))
	if err != nil {
		return nil, fmt.Errorf("read hub-core template: %w", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse hub-core template: %w", err)
	}
	entries, ok := doc["stringData"].(map[string]any)
	if !ok {
		return nil, errors.New("hub-core template missing stringData")
	}
	jwtSecret, err := randomSecretHex(24)
	if err != nil {
		return nil, err
	}
	dbPass, err := randomSecretHex(24)
	if err != nil {
		return nil, err
	}
	adminPass := strings.TrimSpace(komodoAdminPass)
	if adminPass == "" {
		adminPass, err = randomSecretHex(16)
		if err != nil {
			return nil, err
		}
	} else if strings.ContainsAny(adminPass, "\r\n\x00") {
		return nil, errors.New("invalid Komodo admin password")
	}

	internalDomain := cfg.InternalDomain
	if internalDomain == "" {
		internalDomain = "internal." + cfg.Domain
	}
	forgeURL := cfg.Forge.URL
	if forgeURL == "" {
		forgeURL = "https://forge." + internalDomain
	}

	set := map[string]string{
		"DOMAIN":                             cfg.Domain,
		"INTERNAL_DOMAIN":                    internalDomain,
		"HUB_PUBLIC_IP":                      cfg.Hub.Host,
		"AITOWN_FORGEJO_URL":                 forgeURL,
		"AITOWN_WOODPECKER_URL":              "https://ci." + internalDomain,
		"CLOUDFLARE_DNS_API_TOKEN":           cloudflareToken,
		"KOMODO_JWT_SECRET":                  jwtSecret,
		"KOMODO_DATABASE_PASSWORD":           dbPass,
		"KOMODO_INIT_ADMIN_PASSWORD":         adminPass,
		"AITOWN_IMAGE_PREFIX":                digests.ImagePrefix,
		"AITOWN_REPOSITORY":                  digests.Repository,
		"AITOWN_HERMES_DIGEST":               digests.Hermes,
		"AITOWN_SANDBOX_BROKER_DIGEST":       digests.SandboxBroker,
		"AITOWN_SANDBOX_EGRESS_PROXY_DIGEST": digests.SandboxEgressProxy,
		"AITOWN_SANDBOX_BASE_DIGEST":         digests.SandboxBase,
		"AITOWN_CREDENTIAL_GATEWAY_DIGEST":   digests.CredentialGateway,
	}
	for k, v := range set {
		entries[k] = v
	}
	// Optional keys: the Housekeeper images are opt-in. Absent keys leave compose on its placeholder default and the
	// broker's housekeeper profile disabled.
	for k, v := range map[string]string{
		"AITOWN_HOUSEKEEPER_DIGEST":     digests.Housekeeper,
		"AITOWN_HOUSEKEEPER_HUB_DIGEST": digests.HousekeeperHub,
	} {
		if validNonZeroDigest(v) {
			entries[k] = v
		} else {
			delete(entries, k)
		}
	}
	for k, rawVal := range entries {
		s := fmt.Sprint(rawVal)
		if s == "" || strings.Contains(s, "replace-") || strings.Contains(s, "example.com") {
			return nil, fmt.Errorf("hub-core field %s contains invalid or placeholder value", k)
		}
	}
	return yaml.Marshal(doc)
}

// EncryptYAMLProfile encrypts raw Kubernetes-style Secret YAML from stdin via SOPS and atomically links it
// to prof.FilePath without touching existing files or writing plaintext to disk.
func EncryptYAMLProfile(ctx context.Context, run CommandRunner, prof Profile, recipient string, plain []byte) error {
	if !strings.HasPrefix(recipient, "age1") || strings.ContainsAny(recipient, ", \t\n\r") {
		return errors.New("invalid age recipient")
	}
	if run == nil {
		run = defaultRunner
	}
	if err := os.MkdirAll(filepath.Dir(prof.FilePath), 0o750); err != nil {
		return err
	}
	out, _, err := run(ctx, "sops", []string{
		"encrypt",
		"--filename-override", prof.FilePath,
		"--input-type", "yaml",
		"--output-type", "yaml",
		"--encrypted-regex", "^(data|stringData)$",
		"--age", recipient,
	}, strings.NewReader(string(plain)))
	var enc struct {
		Data map[string]string `yaml:"stringData"`
		Sops struct{ Age []struct{ Recipient string } }
	}
	if err != nil || yaml.Unmarshal([]byte(out), &enc) != nil || len(enc.Sops.Age) != 1 || enc.Sops.Age[0].Recipient != recipient || len(enc.Data) == 0 {
		return fmt.Errorf("cannot encrypt %s", prof.Name)
	}
	for _, value := range enc.Data {
		if !strings.HasPrefix(value, "ENC[AES256_GCM,") {
			return fmt.Errorf("unencrypted output for %s", prof.Name)
		}
	}
	return publishEncrypted(prof.FilePath, out)
}

// InitWizardOptions configures interactive local collection and encryption of initial SOPS profiles.
type InitWizardOptions struct {
	Repo         string
	Config       config.Config
	AgeRecipient string
	GitOpsRepo   string
	DigestsRunID string
	Bootstrap    bool
	Cloudflared  bool
	RunDigests   CommandRunner
	RunSops      CommandRunner
}

// InitWizardReport summarizes encrypted profiles without returning secret material.
type InitWizardReport struct {
	Created     []string `json:"created"`
	DryRunCount int      `json:"dry_run_count"`
	Status      string   `json:"status"`
}

func isValidCredentialFreeHTTPSURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && u.Path != ""
}

func promptDigestsManually(io PromptIO, initial HubImageDigests) (HubImageDigests, error) {
	d := initial
	var err error
	if d.ImagePrefix, err = io.ReadLine("Hub image registry prefix (e.g. ghcr.io/<owner>)", d.ImagePrefix); err != nil {
		return d, err
	}
	if d.Repository, err = io.ReadLine("Source repository (<owner>/<repo>)", d.Repository); err != nil {
		return d, err
	}
	fields := []struct {
		label string
		dst   *string
	}{
		{"AITOWN_HERMES_DIGEST (sha256:...)", &d.Hermes},
		{"AITOWN_SANDBOX_BROKER_DIGEST (sha256:...)", &d.SandboxBroker},
		{"AITOWN_SANDBOX_EGRESS_PROXY_DIGEST (sha256:...)", &d.SandboxEgressProxy},
		{"AITOWN_SANDBOX_BASE_DIGEST (sha256:...)", &d.SandboxBase},
		{"AITOWN_CREDENTIAL_GATEWAY_DIGEST (sha256:...)", &d.CredentialGateway},
	}
	for _, f := range fields {
		for !validNonZeroDigest(*f.dst) {
			v, rErr := io.ReadLine(f.label, "")
			if rErr != nil {
				return d, rErr
			}
			v = strings.TrimSpace(v)
			if validNonZeroDigest(v) {
				*f.dst = v
				break
			}
			io.Printf("Invalid digest: expected non-zero sha256:<64-hex>.\n")
		}
	}
	return d, nil
}

// RunInitWizard collects minimal external secrets on an interactive TTY and encrypts all missing wave-1 profiles.
func RunInitWizard(ctx context.Context, io PromptIO, opts InitWizardOptions) (InitWizardReport, error) {
	if io == nil || !io.IsTTY() {
		return InitWizardReport{}, errors.New("configure secrets init requires an interactive terminal (TTY); AI agents must ask the operator to run this command directly")
	}
	if !strings.HasPrefix(opts.AgeRecipient, "age1") {
		return InitWizardReport{}, errors.New("valid age public recipient is required")
	}
	created := []string{}
	var cfToken string

	hubCoreProf, err := FindProfile(opts.Repo, "hub-core")
	if err != nil {
		return InitWizardReport{}, err
	}
	if _, statErr := os.Lstat(hubCoreProf.FilePath); os.IsNotExist(statErr) {
		io.Printf("==> Preparing hub-core (fetching signed digests from Hub Images CI)...\n")
		digests, dErr := FetchHubImageDigests(ctx, opts.RunDigests, opts.DigestsRunID)
		if dErr != nil {
			io.Printf("Could not auto-fetch digests (%v); enter them manually:\n", dErr)
			digests, err = promptDigestsManually(io, digests)
			if err != nil {
				return InitWizardReport{}, err
			}
		} else {
			io.Printf("Resolved 5 signed Hub image digests for %s (%s).\n", digests.Repository, digests.ImagePrefix)
		}
		for cfToken == "" {
			v, rErr := io.ReadSecret("Cloudflare DNS API token (Zone:DNS:Edit)")
			if rErr != nil {
				return InitWizardReport{}, rErr
			}
			cfToken = strings.TrimSpace(v)
		}
		komodoPass, err := io.ReadSecret("Komodo initial admin password (Enter to auto-generate)")
		if err != nil {
			return InitWizardReport{}, err
		}
		plain, err := BuildHubCoreYAML(opts.Repo, opts.Config, digests, cfToken, komodoPass)
		if err != nil {
			return InitWizardReport{}, err
		}
		if err := EncryptYAMLProfile(ctx, opts.RunSops, hubCoreProf, opts.AgeRecipient, plain); err != nil {
			return InitWizardReport{}, err
		}
		created = append(created, "hub-core")
		io.Printf("Encrypted secrets/hub-core.sops.yaml.\n")
	}

	items, err := MissingProfiles(PrepareOptions{
		Repo:        opts.Repo,
		Bootstrap:   opts.Bootstrap,
		Cloudflared: opts.Cloudflared,
	})
	if err != nil {
		return InitWizardReport{}, err
	}

	if len(items) > 0 {
		values := ProfileValues{}
		var s3Base, s3Key, s3Secret, s3Region string
		backupPrompted := false

		ensureBackup := func() error {
			if backupPrompted {
				return nil
			}
			io.Printf("\n==> Offsite Backups (S3/Restic — derives /hub, /spoke-forgejo, /spoke-k3s, /spoke-woodpecker):\n")
			io.Printf("Note: Restic's S3 backend stores credentials in AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY even for Cloudflare R2.\n")
			var resolved BackupStorageResolved
			for {
				provRaw, rErr := io.ReadLine("Backup storage provider (cloudflare-r2 or s3)", BackupProviderCloudflareR2)
				if rErr != nil {
					return rErr
				}
				in := BackupStorageInput{Provider: provRaw}
				switch strings.ToLower(strings.TrimSpace(provRaw)) {
				case "", BackupProviderCloudflareR2, "r2":
					in.Provider = BackupProviderCloudflareR2
					for !IsValidR2AccountID(in.R2AccountID) {
						v, err := io.ReadLine("Cloudflare Account ID (from Cloudflare Dashboard -> R2 -> Overview)", "")
						if err != nil {
							return err
						}
						if IsValidR2AccountID(v) {
							in.R2AccountID = strings.TrimSpace(v)
							break
						}
						io.Printf("Expected 16-64 hexadecimal characters for Cloudflare Account ID.\n")
					}
					for !IsValidR2Bucket(in.R2Bucket) {
						v, err := io.ReadLine("Cloudflare R2 bucket name (dedicated bucket with versioning/object-lock enabled)", "")
						if err != nil {
							return err
						}
						if IsValidR2Bucket(v) {
							in.R2Bucket = strings.TrimSpace(v)
							break
						}
						io.Printf("Expected 3-63 lowercase letters, digits, or hyphens.\n")
					}
					for in.AccessKeyID == "" {
						v, err := io.ReadSecret("Cloudflare R2 Access Key ID (stored as AWS_ACCESS_KEY_ID for Restic)")
						if err != nil {
							return err
						}
						in.AccessKeyID = strings.TrimSpace(v)
					}
					for in.SecretAccessKey == "" {
						v, err := io.ReadSecret("Cloudflare R2 Secret Access Key (stored as AWS_SECRET_ACCESS_KEY for Restic)")
						if err != nil {
							return err
						}
						in.SecretAccessKey = strings.TrimSpace(v)
					}
				case BackupProviderS3Compatible, "s3":
					in.Provider = BackupProviderS3Compatible
					for !IsValidS3BaseURL(in.S3BaseURL) {
						v, err := io.ReadLine("S3 Restic bucket base URL (e.g. s3:https://s3.example.com/aitown-backups)", "")
						if err != nil {
							return err
						}
						if IsValidS3BaseURL(v) {
							in.S3BaseURL = strings.TrimRight(strings.TrimSpace(v), "/")
							break
						}
						io.Printf("Expected URL starting with s3:https:// and a bucket path.\n")
					}
					for in.AccessKeyID == "" {
						v, err := io.ReadSecret("S3 AWS_ACCESS_KEY_ID")
						if err != nil {
							return err
						}
						in.AccessKeyID = strings.TrimSpace(v)
					}
					for in.SecretAccessKey == "" {
						v, err := io.ReadSecret("S3 AWS_SECRET_ACCESS_KEY")
						if err != nil {
							return err
						}
						in.SecretAccessKey = strings.TrimSpace(v)
					}
					reg, err := io.ReadLine("S3 AWS_DEFAULT_REGION", "us-east-1")
					if err != nil {
						return err
					}
					in.Region = reg
				default:
					io.Printf("Choose 'cloudflare-r2' or 's3'.\n")
					continue
				}
				var resErr error
				resolved, resErr = ResolveBackupStorage(in)
				if resErr == nil {
					break
				}
				io.Printf("Invalid backup configuration: %v\n", resErr)
			}
			s3Base = resolved.BaseURL
			s3Key = resolved.AccessKeyID
			s3Secret = resolved.SecretAccessKey
			s3Region = resolved.Region
			backupPrompted = true
			return nil
		}

		for _, item := range items {
			switch item.Profile {
			case CredentialGatewayProfile:
				io.Printf("\n==> Hub credential-gateway (supply at least one API key/token; press Enter to skip unused):\n")
				io.Printf("Note: OpenAI Codex, Claude Pro/Max, Google AI Ultra, and Nous subscriptions sign in inside Hermes after deploy—leave LLM API keys empty when using subscriptions (provide TELEGRAM_BOT_TOKEN and/or FIRECRAWL_API_KEY).\n")
				gw := map[string]string{}
				for len(gw) == 0 {
					for _, k := range item.OneOrMore {
						v, rErr := io.ReadSecret(k + " (optional)")
						if rErr != nil {
							return InitWizardReport{}, rErr
						}
						if trimmed := strings.TrimSpace(v); trimmed != "" {
							gw[k] = trimmed
						}
					}
					if len(gw) == 0 {
						io.Printf("At least one credential is required for %s.\n", CredentialGatewayProfile)
					}
				}
				values[item.Profile] = gw

			case "spoke-cloudflare":
				tok := ""
				if cfToken != "" {
					ans, rErr := io.ReadSecret("Spoke cert-manager Cloudflare token (Enter to reuse hub-core token)")
					if rErr != nil {
						return InitWizardReport{}, rErr
					}
					tok = strings.TrimSpace(ans)
					if tok == "" {
						tok = cfToken
					}
				}
				for tok == "" {
					v, rErr := io.ReadSecret("Spoke cert-manager Cloudflare token (Zone:DNS:Edit)")
					if rErr != nil {
						return InitWizardReport{}, rErr
					}
					tok = strings.TrimSpace(v)
				}
				values[item.Profile] = map[string]string{"api-token": tok}

			case "spoke-forgejo":
				defEmail := ""
				if opts.Config.Domain != "" && opts.Config.Domain != "example.com" {
					defEmail = "admin@" + opts.Config.Domain
				}
				email := ""
				for email == "" {
					v, rErr := io.ReadLine("Forgejo initial admin email", defEmail)
					if rErr != nil {
						return InitWizardReport{}, rErr
					}
					email = strings.TrimSpace(v)
				}
				values[item.Profile] = map[string]string{"email": email}

			case "spoke-argocd-repo":
				io.Printf("\n==> Argo CD private GitOps repository read-only credential:\n")
				repoURL := ""
				for !isValidCredentialFreeHTTPSURL(repoURL) {
					v, rErr := io.ReadLine("Private GitOps HTTPS URL (credential-free)", strings.TrimSpace(opts.GitOpsRepo))
					if rErr != nil {
						return InitWizardReport{}, rErr
					}
					if isValidCredentialFreeHTTPSURL(v) {
						repoURL = strings.TrimSpace(v)
						break
					}
					io.Printf("Invalid URL: supply a credential-free https:// URL.\n")
				}
				user, rErr := io.ReadLine("GitOps read-only username", "gitops-reader")
				if rErr != nil {
					return InitWizardReport{}, rErr
				}
				pass := ""
				for pass == "" {
					v, sErr := io.ReadSecret("GitOps read-only PAT / password")
					if sErr != nil {
						return InitWizardReport{}, sErr
					}
					pass = strings.TrimSpace(v)
				}
				values[item.Profile] = map[string]string{
					"url":      repoURL,
					"username": strings.TrimSpace(user),
					"password": pass,
				}

			case "spoke-alertmanager":
				io.Printf("\n==> Alertmanager dedicated Telegram alerting bot (must differ from Hermes TELEGRAM_BOT_TOKEN):\n")
				botTok := ""
				gwTelegram := ""
				if gw, ok := values[CredentialGatewayProfile]; ok {
					gwTelegram = gw["TELEGRAM_BOT_TOKEN"]
				}
				for {
					v, rErr := io.ReadSecret("Alertmanager bot_token (<digits>:<secret>)")
					if rErr != nil {
						return InitWizardReport{}, rErr
					}
					v = strings.TrimSpace(v)
					if !telegramBot.MatchString(v) {
						io.Printf("Invalid Telegram bot token format (<digits>:<secret>).\n")
						continue
					}
					if gwTelegram != "" && v == gwTelegram {
						io.Printf("Alertmanager must use a dedicated bot token distinct from hub-credential-gateway.\n")
						continue
					}
					botTok = v
					break
				}
				chatID := ""
				for {
					v, rErr := io.ReadLine("Alertmanager numeric chat_id (negative for groups/channels)", "")
					if rErr != nil {
						return InitWizardReport{}, rErr
					}
					v = strings.TrimSpace(v)
					if n, pErr := strconv.ParseInt(v, 10, 64); pErr == nil && n != 0 {
						chatID = strconv.FormatInt(n, 10)
						break
					}
					io.Printf("chat_id must be a non-zero integer.\n")
				}
				values[item.Profile] = map[string]string{"bot_token": botTok, "chat_id": chatID}

			case "hub-backup":
				if err := ensureBackup(); err != nil {
					return InitWizardReport{}, err
				}
				values[item.Profile] = map[string]string{
					"RESTIC_REPOSITORY":     s3Base + "/hub",
					"AWS_ACCESS_KEY_ID":     s3Key,
					"AWS_SECRET_ACCESS_KEY": s3Secret,
					"AWS_DEFAULT_REGION":    s3Region,
				}

			case "spoke-backup-forge":
				if err := ensureBackup(); err != nil {
					return InitWizardReport{}, err
				}
				values[item.Profile] = map[string]string{
					"RESTIC_REPOSITORY":     s3Base + "/spoke-forgejo",
					"RESTIC_REPOSITORY_K3S": s3Base + "/spoke-k3s",
					"AWS_ACCESS_KEY_ID":     s3Key,
					"AWS_SECRET_ACCESS_KEY": s3Secret,
					"AWS_DEFAULT_REGION":    s3Region,
				}

			case "spoke-backup-ci":
				if err := ensureBackup(); err != nil {
					return InitWizardReport{}, err
				}
				values[item.Profile] = map[string]string{
					"RESTIC_REPOSITORY":     s3Base + "/spoke-woodpecker",
					"AWS_ACCESS_KEY_ID":     s3Key,
					"AWS_SECRET_ACCESS_KEY": s3Secret,
					"AWS_DEFAULT_REGION":    s3Region,
				}

			default:
				if len(item.Required) == 0 {
					continue
				}
				m := map[string]string{}
				for _, k := range item.Required {
					for m[k] == "" {
						v, rErr := io.ReadSecret(item.Profile + "." + k)
						if rErr != nil {
							return InitWizardReport{}, rErr
						}
						m[k] = strings.TrimSpace(v)
					}
				}
				values[item.Profile] = m
			}
		}

		prepCreated, err := PrepareProfiles(ctx, opts.RunSops, PrepareOptions{
			Repo:        opts.Repo,
			Bootstrap:   opts.Bootstrap,
			Cloudflared: opts.Cloudflared,
		}, opts.AgeRecipient, values)
		if err != nil {
			return InitWizardReport{}, err
		}
		created = append(created, prepCreated...)
	}

	dryRes, err := Apply(ctx, opts.RunSops, nil, "all", opts.Repo, true)
	if err != nil {
		return InitWizardReport{}, fmt.Errorf("dry-run verification after encryption failed: %w", err)
	}
	io.Printf("\nAll encrypted profiles verified (%d dry-run checks). Back up ~/.config/sops/age/keys.txt and RESTIC_PASSWORD values offline.\n", len(dryRes))
	return InitWizardReport{
		Created:     created,
		DryRunCount: len(dryRes),
		Status:      "encrypted",
	}, nil
}
