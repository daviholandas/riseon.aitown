package setup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

const (
	groupHubCore    = "Hub Core & Signed Image Digests (hub-core)"
	groupGateway    = "Hub Credential Gateway (AI, Telegram & Web Search)"
	groupSpokeBase  = "Spoke TLS & Forgejo Admin"
	groupArgoGitOps = "Argo CD Private GitOps Repository"
	groupAlerts     = "Alertmanager Infrastructure Alerts"
	groupBackupProv = "Offsite Backups — Storage Provider"
	groupBackupR2   = "Cloudflare R2 Backup Bucket"
	groupBackupS3   = "S3-Compatible Backup Bucket"
	groupTunnelOpt  = "Public Apps Ingress (Optional)"
	groupTunnelTok  = "Cloudflare Tunnel Token"
)

func wave1Inputs(repoRoot string, cfg config.Config, st State) []Input {
	hubCoreMissing := false
	if prof, err := secrets.FindProfile(repoRoot, "hub-core"); err == nil {
		if _, statErr := os.Lstat(prof.FilePath); os.IsNotExist(statErr) {
			hubCoreMissing = true
		}
	}

	missingSet := map[string]bool{}
	if items, err := secrets.MissingProfiles(secrets.PrepareOptions{
		Repo:        repoRoot,
		Bootstrap:   true,
		Cloudflared: true,
	}); err == nil {
		for _, it := range items {
			missingSet[it.Profile] = true
		}
	} else {
		// Fall back to showing all wave-1 profiles if secrets/ is not initialized in a fixture.
		for _, p := range secrets.Catalog(repoRoot) {
			if p.Name != "hub-core" && !p.Optional && !deferredProfile(p.Name) {
				missingSet[p.Name] = true
			}
		}
	}

	var out []Input

	if hubCoreMissing {
		out = append(out,
			Input{
				Key:          "cloudflare_dns_token",
				Label:        "Cloudflare DNS API token (Zone:DNS:Edit)",
				Help:         "Used by Headscale and Caddy for wildcard internal TLS (DNS-01). Obtain in Cloudflare Dashboard -> My Profile -> API Tokens -> Create Token -> 'Edit zone DNS' template.",
				Secret:       true,
				Required:     true,
				Group:        groupHubCore,
				GroupSummary: "Encrypts Hub core settings, Cloudflare DNS token, Komodo secrets, and signed GHCR image digests. Digests are fetched automatically from the latest main Hub Images CI run via gh; Komodo JWT and DB passwords are auto-generated.",
			},
			Input{
				Key:          "komodo_admin_password",
				Label:        "Komodo initial admin password (leave blank to auto-generate)",
				Help:         "Password for the private Komodo container manager UI. Leave empty to generate a strong random password (readable later with: sops -d secrets/hub-core.sops.yaml).",
				Secret:       true,
				Group:        groupHubCore,
				GroupSummary: "Encrypts Hub core settings, Cloudflare DNS token, Komodo secrets, and signed GHCR image digests. Digests are fetched automatically from the latest main Hub Images CI run via gh; Komodo JWT and DB passwords are auto-generated.",
			},
		)
	}

	if missingSet[secrets.CredentialGatewayProfile] {
		gwSummary := "Stores API keys outside Hermes (ADR-0010). For OpenAI Codex, Claude Pro/Max, Google AI Ultra, and Nous subscriptions you sign in inside Hermes after deploy—leave LLM API keys empty! Provide at least 1 credential below (e.g. Hermes Telegram bot and/or Firecrawl key)."
		out = append(out,
			Input{
				Key:          "gw_telegram_bot_token",
				Label:        "Hermes Factory Telegram bot token (optional)",
				Help:         "Bot you message to talk to Architect Lead & receive Kanban updates. Create via @BotFather -> /newbot in Telegram (must differ from the Alertmanager bot).",
				Secret:       true,
				Validate:     "telegram-bot",
				Placeholder:  "123456789:AAH...",
				Group:        groupGateway,
				GroupSummary: gwSummary,
			},
			Input{
				Key:          "gw_firecrawl_api_key",
				Label:        "Firecrawl API key (web search & docs, optional)",
				Help:         "Enables safe web_search and web_extract for all factory agents (keyless fallback is disabled, ADR-0011). Get a key at https://firecrawl.dev -> Dashboard -> API Keys.",
				Secret:       true,
				Placeholder:  "fc-...",
				Group:        groupGateway,
				GroupSummary: gwSummary,
			},
			Input{
				Key:          "gw_anthropic_api_key",
				Label:        "Anthropic API key (ONLY if NOT using Claude subscription)",
				Help:         "Pay-per-token Anthropic API key from https://console.anthropic.com. LEAVE EMPTY if using your Claude Pro/Max subscription (setting an API key overrides ANTHROPIC_BASE_URL).",
				Secret:       true,
				Placeholder:  "sk-ant-api...",
				Group:        groupGateway,
				GroupSummary: gwSummary,
			},
			Input{
				Key:          "gw_google_api_key",
				Label:        "Google Gemini API key (ONLY if NOT using Google AI Ultra)",
				Help:         "Pay-per-token key from https://aistudio.google.com/apikey. LEAVE EMPTY if using your Google AI Ultra subscription.",
				Secret:       true,
				Placeholder:  "AIza...",
				Group:        groupGateway,
				GroupSummary: gwSummary,
			},
			Input{
				Key:          "gw_openai_api_key",
				Label:        "OpenAI API key (ONLY if NOT using ChatGPT/Codex subscription)",
				Help:         "Pay-per-token API key from https://platform.openai.com/api-keys. Leave empty when using ChatGPT Plus/Pro (openai-codex OAuth).",
				Secret:       true,
				Placeholder:  "sk-proj-...",
				Group:        groupGateway,
				GroupSummary: gwSummary,
			},
			Input{
				Key:          "gw_kilocode_api_key",
				Label:        "Kilo Code gateway API key (optional auxiliary fallback)",
				Help:         "Optional fallback gateway key from https://kilo.ai for auxiliary triage models. Leave empty to skip.",
				Secret:       true,
				Group:        groupGateway,
				GroupSummary: gwSummary,
			},
			Input{
				Key:          "gw_minimax_api_key",
				Label:        "MiniMax API key (optional agent fallback)",
				Help:         "Optional pay-per-token key from https://platform.minimax.io for the MiniMax fallback models. Leave empty to skip.",
				Secret:       true,
				Group:        groupGateway,
				GroupSummary: gwSummary,
			},
			Input{
				Key:          "gw_zai_api_key",
				Label:        "Z.AI (GLM) API key (optional agent fallback)",
				Help:         "Optional pay-per-token key from https://z.ai for the GLM fallback models. Leave empty to skip.",
				Secret:       true,
				Group:        groupGateway,
				GroupSummary: gwSummary,
			},
		)
	}

	if missingSet["spoke-cloudflare"] || missingSet["spoke-forgejo"] {
		spokeSummary := "Configures Spoke cert-manager DNS-01 TLS and the initial Forgejo Git/OCI admin account. Forgejo admin password, Grafana admin password, and Tailnet metrics tokens are generated automatically."
		if missingSet["spoke-cloudflare"] {
			cfLabel := "Spoke cert-manager Cloudflare token (Zone:DNS:Edit)"
			cfHelp := "Used by cert-manager on the Spoke cluster to issue internal TLS certificates via DNS-01. Create or reuse a Zone:DNS:Edit token from Cloudflare Dashboard -> My Profile -> API Tokens."
			if hubCoreMissing {
				cfLabel = "Spoke cert-manager Cloudflare token (blank reuses Hub token)"
				cfHelp = "Leave blank to reuse the Cloudflare DNS token entered on the first page, or paste a separate Zone:DNS:Edit token from Cloudflare Dashboard -> My Profile -> API Tokens."
			}
			out = append(out, Input{
				Key:          "spoke_cloudflare_token",
				Label:        cfLabel,
				Help:         cfHelp,
				Secret:       true,
				Required:     !hubCoreMissing,
				Group:        groupSpokeBase,
				GroupSummary: spokeSummary,
			})
		}
		if missingSet["spoke-forgejo"] {
			defEmail := ""
			if cfg.Domain != "" && cfg.Domain != "example.com" {
				defEmail = "admin@" + cfg.Domain
			}
			out = append(out, Input{
				Key:          "forgejo_admin_email",
				Label:        "Forgejo initial admin email",
				Help:         "Email address for the initial Forgejo administrator account on the Spoke (its random password is auto-generated and saved encrypted in secrets/spoke-forgejo.sops.yaml).",
				Required:     true,
				Default:      defEmail,
				Validate:     "email",
				Placeholder:  "admin@yourdomain.com",
				Group:        groupSpokeBase,
				GroupSummary: spokeSummary,
			})
		}
	}

	if missingSet["spoke-argocd-repo"] {
		argoSummary := "Grants Argo CD read-only HTTPS (port 443) access to your private GitOps overlay repository so it can continuously reconcile the Spoke K3s cluster."
		out = append(out,
			Input{
				Key:          "gitops_repo_url",
				Label:        "Private GitOps HTTPS repository URL (credential-free)",
				Help:         "HTTPS clone URL of your private GitOps overlay repo (no embedded tokens), e.g. https://github.com/<owner>/<private-gitops-repo>.git.",
				Required:     true,
				Default:      strings.TrimSpace(st.GitOpsRepo),
				Validate:     "https-repo-url",
				Group:        groupArgoGitOps,
				GroupSummary: argoSummary,
			},
			Input{
				Key:          "gitops_username",
				Label:        "GitOps read-only username",
				Help:         "Username sent alongside the token (any non-empty string such as 'gitops-reader' works for GitHub Fine-grained PATs; Forgejo uses the bot username).",
				Required:     true,
				Default:      "gitops-reader",
				Group:        groupArgoGitOps,
				GroupSummary: argoSummary,
			},
			Input{
				Key:          "gitops_pat",
				Label:        "GitOps read-only Personal Access Token (PAT)",
				Help:         "Create in GitHub -> Settings -> Developer settings -> Personal access tokens -> Fine-grained tokens -> Only select repositories (your GitOps repo) -> Repository permissions -> Contents: Read-only.",
				Secret:       true,
				Required:     true,
				Placeholder:  "github_pat_...",
				Group:        groupArgoGitOps,
				GroupSummary: argoSummary,
			},
		)
	}

	if missingSet["spoke-alertmanager"] {
		alertSummary := "Sends cluster, backup, and disk alerts from VictoriaMetrics/Alertmanager to Telegram. Must use a dedicated bot distinct from the Hermes Factory bot."
		out = append(out,
			Input{
				Key:          "alert_bot_token",
				Label:        "Dedicated Alertmanager Telegram bot token",
				Help:         "Create a second dedicated alerting bot in Telegram via @BotFather -> /newbot. Must differ from the Hermes TELEGRAM_BOT_TOKEN.",
				Secret:       true,
				Required:     true,
				Validate:     "telegram-bot",
				Placeholder:  "987654321:BBF...",
				Group:        groupAlerts,
				GroupSummary: alertSummary,
			},
			Input{
				Key:          "alert_chat_id",
				Label:        "Alertmanager numeric Telegram chat_id",
				Help:         "Numeric user or group ID (negative for groups/channels, e.g. -100...). Obtain by messaging your bot and opening https://api.telegram.org/bot<TOKEN>/getUpdates (or via @userinfobot).",
				Required:     true,
				Validate:     "nonzero-int",
				Placeholder:  "-1001234567890",
				Group:        groupAlerts,
				GroupSummary: alertSummary,
			},
		)
	}

	if missingSet["hub-backup"] || missingSet["spoke-backup-forge"] || missingSet["spoke-backup-ci"] {
		out = append(out,
			Input{
				Key:          "backup_provider",
				Label:        "Offsite S3-compatible backup storage provider",
				Help:         "Cloudflare R2 is recommended (10 GB/month free, S3-compatible over HTTPS). Both choices derive 4 isolated Restic paths (/hub, /spoke-forgejo, /spoke-k3s, /spoke-woodpecker) and auto-generate Restic encryption passwords.",
				Required:     true,
				Default:      secrets.BackupProviderCloudflareR2,
				Group:        groupBackupProv,
				GroupSummary: "AI Town encrypts daily SQLite, Git/OCI, and Lead memory backups with Restic into one dedicated S3-compatible bucket. Enable Versioning or Object Lock on the bucket so a compromised host cannot silently purge history.",
				Options: []InputOption{
					{Label: "Cloudflare R2 (Recommended — derives R2 endpoint & region=auto)", Value: secrets.BackupProviderCloudflareR2},
					{Label: "Other S3-compatible (AWS S3, Backblaze B2, Hetzner, Wasabi)", Value: secrets.BackupProviderS3Compatible},
				},
			},
			Input{
				Key:          "r2_account_id",
				Label:        "Cloudflare Account ID (32-hex)",
				Help:         "Find in Cloudflare Dashboard -> R2 Object Storage -> Overview -> right sidebar 'Account ID' (or the 32-character hex ID in the dashboard URL).",
				Required:     true,
				Validate:     "r2-account",
				Placeholder:  "0123456789abcdef0123456789abcdef",
				WhenKey:      "backup_provider",
				WhenValue:    secrets.BackupProviderCloudflareR2,
				Group:        groupBackupR2,
				GroupSummary: "Restic's S3 backend still uses AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY variable names even with Cloudflare R2—we derive your R2 endpoint URL and set region='auto' automatically.",
			},
			Input{
				Key:          "r2_bucket",
				Label:        "Cloudflare R2 bucket name",
				Help:         "Name of the dedicated bucket created in Cloudflare Dashboard -> R2 Object Storage -> Create bucket (lowercase letters, digits, hyphens).",
				Required:     true,
				Validate:     "r2-bucket",
				Placeholder:  "aitown-backups",
				WhenKey:      "backup_provider",
				WhenValue:    secrets.BackupProviderCloudflareR2,
				Group:        groupBackupR2,
				GroupSummary: "Restic's S3 backend still uses AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY variable names even with Cloudflare R2—we derive your R2 endpoint URL and set region='auto' automatically.",
			},
			Input{
				Key:          "r2_access_key_id",
				Label:        "Cloudflare R2 Access Key ID (for Restic AWS_ACCESS_KEY_ID)",
				Help:         "Create at Cloudflare Dashboard -> R2 Object Storage -> Manage R2 API Tokens -> Create API Token (Object Read & Write, scoped to this bucket) -> copy 'Access Key ID'.",
				Secret:       true,
				Required:     true,
				WhenKey:      "backup_provider",
				WhenValue:    secrets.BackupProviderCloudflareR2,
				Group:        groupBackupR2,
				GroupSummary: "Restic's S3 backend still uses AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY variable names even with Cloudflare R2—we derive your R2 endpoint URL and set region='auto' automatically.",
			},
			Input{
				Key:          "r2_secret_access_key",
				Label:        "Cloudflare R2 Secret Access Key (for Restic AWS_SECRET_ACCESS_KEY)",
				Help:         "Shown once right below Access Key ID when you create the R2 API Token (mapped automatically to Restic's AWS_SECRET_ACCESS_KEY).",
				Secret:       true,
				Required:     true,
				WhenKey:      "backup_provider",
				WhenValue:    secrets.BackupProviderCloudflareR2,
				Group:        groupBackupR2,
				GroupSummary: "Restic's S3 backend still uses AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY variable names even with Cloudflare R2—we derive your R2 endpoint URL and set region='auto' automatically.",
			},
			Input{
				Key:          "s3_base_url",
				Label:        "S3 Restic bucket base URL",
				Help:         "Must start with s3:https:// followed by your provider's S3 endpoint and bucket name (e.g. s3:https://s3.us-west-004.backblazeb2.com/aitown-backups).",
				Required:     true,
				Validate:     "s3-url",
				Placeholder:  "s3:https://s3.example.com/aitown-backups",
				WhenKey:      "backup_provider",
				WhenValue:    secrets.BackupProviderS3Compatible,
				Group:        groupBackupS3,
				GroupSummary: "Configure a generic HTTPS S3-compatible bucket (AWS S3, Backblaze B2, Hetzner Object Storage, Wasabi, etc.) for encrypted Restic backups.",
			},
			Input{
				Key:          "s3_access_key_id",
				Label:        "S3 Access Key ID (AWS_ACCESS_KEY_ID)",
				Help:         "IAM or Application Key ID with read/write/list permission on the dedicated backup bucket.",
				Secret:       true,
				Required:     true,
				WhenKey:      "backup_provider",
				WhenValue:    secrets.BackupProviderS3Compatible,
				Group:        groupBackupS3,
				GroupSummary: "Configure a generic HTTPS S3-compatible bucket (AWS S3, Backblaze B2, Hetzner Object Storage, Wasabi, etc.) for encrypted Restic backups.",
			},
			Input{
				Key:          "s3_secret_access_key",
				Label:        "S3 Secret Access Key (AWS_SECRET_ACCESS_KEY)",
				Help:         "Secret access key paired with your S3 Access Key ID.",
				Secret:       true,
				Required:     true,
				WhenKey:      "backup_provider",
				WhenValue:    secrets.BackupProviderS3Compatible,
				Group:        groupBackupS3,
				GroupSummary: "Configure a generic HTTPS S3-compatible bucket (AWS S3, Backblaze B2, Hetzner Object Storage, Wasabi, etc.) for encrypted Restic backups.",
			},
			Input{
				Key:          "s3_region",
				Label:        "S3 Region (AWS_DEFAULT_REGION)",
				Help:         "Region code expected by your S3-compatible provider (e.g. us-east-1, eu-central-1).",
				Required:     true,
				Default:      "us-east-1",
				WhenKey:      "backup_provider",
				WhenValue:    secrets.BackupProviderS3Compatible,
				Group:        groupBackupS3,
				GroupSummary: "Configure a generic HTTPS S3-compatible bucket (AWS S3, Backblaze B2, Hetzner Object Storage, Wasabi, etc.) for encrypted Restic backups.",
			},
		)
	}

	if missingSet["spoke-cloudflared"] {
		out = append(out,
			Input{
				Key:          "enable_cloudflared",
				Label:        "Enable Cloudflare Tunnel for public product apps?",
				Help:         "Tailnet-only keeps all dashboards and workloads private (default). Choose Yes only if you want zero-port public ingress via cloudflared.",
				Required:     true,
				Default:      "no",
				Group:        groupTunnelOpt,
				GroupSummary: "Optional zero-port public ingress for <app>.<domain>. Leave disabled for pure Tailnet operation.",
				Options: []InputOption{
					{Label: "No — Tailnet-only private mode (Recommended)", Value: "no"},
					{Label: "Yes — Enable Cloudflare Tunnel now", Value: "yes"},
				},
			},
			Input{
				Key:          "cloudflared_token",
				Label:        "Cloudflare Tunnel connector token",
				Help:         "Obtain in Cloudflare Zero Trust Dashboard -> Networks -> Tunnels -> Create a tunnel (Cloudflared) -> copy the token shown after '--token'.",
				Secret:       true,
				Required:     true,
				WhenKey:      "enable_cloudflared",
				WhenValue:    "yes",
				Group:        groupTunnelTok,
				GroupSummary: "Also publish your GitOps overlay with `--cloudflared` so the cloudflared Deployment scales above 0 replicas.",
			},
		)
	}

	return out
}

func wave2Inputs() []Input {
	summary := "Run after Hub & Spoke infrastructure reaches awaiting-forge-credentials. Creates least-privilege Forgejo bots and the private riseon import organization, registers Woodpecker OAuth2, generates HERMES_DASHBOARD_PASSWORD & WOODPECKER_AGENT_SECRET, and encrypts hub-hermes-env, spoke-woodpecker, and spoke-renovate."
	return []Input{
		{
			Key:          "renovate_github_token",
			Label:        "GitHub read-only PAT for Renovate release notes",
			Help:         "Used by Renovate ONLY to read public GitHub release notes/changelogs without rate limits. Create in GitHub -> Settings -> Developer settings -> Personal access tokens -> Fine-grained tokens -> Public Repositories (read-only), zero private permissions.",
			Secret:       true,
			Required:     true,
			Placeholder:  "github_pat_...",
			Group:        "Wave-2 Forgejo Bots & Renovate Secrets",
			GroupSummary: summary,
		},
		{
			Key:          "via_ssh_port_forward",
			Label:        "How should aitown reach the Forgejo API?",
			Help:         "Use Direct Tailnet HTTPS once your workstation joined the Tailnet and Headscale MagicDNS resolves forge.<internal_domain>, or use SSH port-forward through Spoke as a fallback.",
			Required:     true,
			Default:      "no",
			Group:        "Wave-2 Forgejo Bots & Renovate Secrets",
			GroupSummary: summary,
			Options: []InputOption{
				{Label: "Direct Tailnet HTTPS (Recommended once on Tailnet)", Value: "no"},
				{Label: "SSH kubectl port-forward through Spoke (fallback)", Value: "yes"},
			},
		},
	}
}

func (r *actionRunner) runWave1Secrets(ctx context.Context, cfg config.Config, vals map[string]string, emit func(Event)) (Result, error) {
	recipient, err := AgeRecipient(ageKeysFile(r.deps))
	if err != nil {
		return Result{}, errors.New("read the age public recipient: " + err.Error())
	}

	var created []string
	var changedPaths []string
	cfHubToken := strings.TrimSpace(vals["cloudflare_dns_token"])

	hubCoreProf, err := secrets.FindProfile(r.env.RepoRoot, "hub-core")
	if err != nil {
		return Result{}, err
	}
	if _, statErr := os.Lstat(hubCoreProf.FilePath); os.IsNotExist(statErr) {
		emit(Event{Step: "Fetch Hub digests", Line: "Fetching signed Hub image digests from Hub Images CI…"})
		ghRunner := func(c context.Context, name string, args []string, _ io.Reader) (string, string, error) {
			if r.deps.Exec == nil {
				return "", "", errors.New("the setup executor is unavailable")
			}
			out, execErr := r.deps.Exec(c, nil, name, args...)
			if execErr != nil {
				return out, execErr.Error(), execErr
			}
			return out, "", nil
		}
		digests, dErr := secrets.FetchHubImageDigests(ctx, ghRunner, "")
		if dErr != nil {
			return Result{}, fmt.Errorf("fetch signed Hub image digests: %w", dErr)
		}
		emit(Event{Step: "Encrypt hub-core", Line: "Encrypting secrets/hub-core.sops.yaml…"})
		plain, bErr := secrets.BuildHubCoreYAML(r.env.RepoRoot, cfg, digests, cfHubToken, vals["komodo_admin_password"])
		if bErr != nil {
			return Result{}, bErr
		}
		if eErr := secrets.EncryptYAMLProfile(ctx, r.deps.SecretsRunner, hubCoreProf, recipient, plain); eErr != nil {
			return Result{}, eErr
		}
		created = append(created, "hub-core")
		changedPaths = append(changedPaths, "secrets/hub-core.sops.yaml")
	}

	enableCloudflared := strings.EqualFold(strings.TrimSpace(vals["enable_cloudflared"]), "yes")
	items, err := secrets.MissingProfiles(secrets.PrepareOptions{
		Repo:        r.env.RepoRoot,
		Bootstrap:   true,
		Cloudflared: enableCloudflared,
	})
	if err != nil {
		return Result{}, err
	}

	if len(items) > 0 {
		values := secrets.ProfileValues{}
		var resolvedBackup *secrets.BackupStorageResolved
		resolveBackupOnce := func() (secrets.BackupStorageResolved, error) {
			if resolvedBackup != nil {
				return *resolvedBackup, nil
			}
			prov := strings.TrimSpace(vals["backup_provider"])
			var in secrets.BackupStorageInput
			if prov == secrets.BackupProviderS3Compatible {
				in = secrets.BackupStorageInput{
					Provider:        secrets.BackupProviderS3Compatible,
					S3BaseURL:       vals["s3_base_url"],
					AccessKeyID:     vals["s3_access_key_id"],
					SecretAccessKey: vals["s3_secret_access_key"],
					Region:          vals["s3_region"],
				}
			} else {
				in = secrets.BackupStorageInput{
					Provider:        secrets.BackupProviderCloudflareR2,
					R2AccountID:     vals["r2_account_id"],
					R2Bucket:        vals["r2_bucket"],
					AccessKeyID:     vals["r2_access_key_id"],
					SecretAccessKey: vals["r2_secret_access_key"],
				}
			}
			res, rErr := secrets.ResolveBackupStorage(in)
			if rErr != nil {
				return secrets.BackupStorageResolved{}, rErr
			}
			resolvedBackup = &res
			return res, nil
		}

		for _, item := range items {
			switch item.Profile {
			case secrets.CredentialGatewayProfile:
				gw := map[string]string{}
				mapping := map[string]string{
					"gw_telegram_bot_token": "TELEGRAM_BOT_TOKEN",
					"gw_firecrawl_api_key":  "FIRECRAWL_API_KEY",
					"gw_anthropic_api_key":  "ANTHROPIC_API_KEY",
					"gw_google_api_key":     "GOOGLE_API_KEY",
					"gw_openai_api_key":     "OPENAI_API_KEY",
					"gw_kilocode_api_key":   "KILOCODE_API_KEY",
					"gw_minimax_api_key":    "MINIMAX_API_KEY",
					"gw_zai_api_key":        "ZAI_API_KEY",
				}
				for inputKey, envKey := range mapping {
					if v := strings.TrimSpace(vals[inputKey]); v != "" {
						gw[envKey] = v
					}
				}
				if len(gw) == 0 {
					return Result{}, errors.New("supply at least one credential for hub-credential-gateway (e.g. TELEGRAM_BOT_TOKEN or FIRECRAWL_API_KEY)")
				}
				values[item.Profile] = gw

			case "spoke-cloudflare":
				tok := strings.TrimSpace(vals["spoke_cloudflare_token"])
				if tok == "" {
					tok = cfHubToken
				}
				if tok == "" {
					return Result{}, errors.New("Spoke cert-manager Cloudflare token is required")
				}
				values[item.Profile] = map[string]string{"api-token": tok}

			case "spoke-forgejo":
				values[item.Profile] = map[string]string{"email": strings.TrimSpace(vals["forgejo_admin_email"])}

			case "spoke-argocd-repo":
				values[item.Profile] = map[string]string{
					"url":      strings.TrimSpace(vals["gitops_repo_url"]),
					"username": defaultStr(vals["gitops_username"], "gitops-reader"),
					"password": strings.TrimSpace(vals["gitops_pat"]),
				}

			case "spoke-alertmanager":
				botTok := strings.TrimSpace(vals["alert_bot_token"])
				if gw, ok := values[secrets.CredentialGatewayProfile]; ok && gw["TELEGRAM_BOT_TOKEN"] != "" && botTok == gw["TELEGRAM_BOT_TOKEN"] {
					return Result{}, errors.New("Alertmanager bot token must differ from Hermes TELEGRAM_BOT_TOKEN")
				}
				values[item.Profile] = map[string]string{
					"bot_token": botTok,
					"chat_id":   strings.TrimSpace(vals["alert_chat_id"]),
				}

			case "hub-backup":
				bk, bErr := resolveBackupOnce()
				if bErr != nil {
					return Result{}, bErr
				}
				values[item.Profile] = map[string]string{
					"RESTIC_REPOSITORY":     bk.BaseURL + "/hub",
					"AWS_ACCESS_KEY_ID":     bk.AccessKeyID,
					"AWS_SECRET_ACCESS_KEY": bk.SecretAccessKey,
					"AWS_DEFAULT_REGION":    bk.Region,
				}

			case "spoke-backup-forge":
				bk, bErr := resolveBackupOnce()
				if bErr != nil {
					return Result{}, bErr
				}
				values[item.Profile] = map[string]string{
					"RESTIC_REPOSITORY":     bk.BaseURL + "/spoke-forgejo",
					"RESTIC_REPOSITORY_K3S": bk.BaseURL + "/spoke-k3s",
					"AWS_ACCESS_KEY_ID":     bk.AccessKeyID,
					"AWS_SECRET_ACCESS_KEY": bk.SecretAccessKey,
					"AWS_DEFAULT_REGION":    bk.Region,
				}

			case "spoke-backup-ci":
				bk, bErr := resolveBackupOnce()
				if bErr != nil {
					return Result{}, bErr
				}
				values[item.Profile] = map[string]string{
					"RESTIC_REPOSITORY":     bk.BaseURL + "/spoke-woodpecker",
					"AWS_ACCESS_KEY_ID":     bk.AccessKeyID,
					"AWS_SECRET_ACCESS_KEY": bk.SecretAccessKey,
					"AWS_DEFAULT_REGION":    bk.Region,
				}

			case "spoke-cloudflared":
				values[item.Profile] = map[string]string{"token": strings.TrimSpace(vals["cloudflared_token"])}
			}
		}

		emit(Event{Step: "Encrypt profiles", Line: fmt.Sprintf("Encrypting %d wave-1 SOPS+age profile(s)…", len(items))})
		prepCreated, pErr := secrets.PrepareProfiles(ctx, r.deps.SecretsRunner, secrets.PrepareOptions{
			Repo:        r.env.RepoRoot,
			Bootstrap:   true,
			Cloudflared: enableCloudflared,
		}, recipient, values)
		if pErr != nil {
			return Result{}, pErr
		}
		created = append(created, prepCreated...)
		for _, name := range prepCreated {
			if p, fErr := secrets.FindProfile(r.env.RepoRoot, name); fErr == nil {
				changedPaths = append(changedPaths, "secrets/"+strings.TrimPrefix(p.FilePath, r.env.RepoRoot+"/secrets/"))
			}
		}
	}

	emit(Event{Step: "Verify encrypted profiles", Line: "Running dry-run decryption checks on all profiles…"})
	dryRes, err := secrets.Apply(ctx, r.deps.SecretsRunner, nil, "all", r.env.RepoRoot, true)
	if err != nil {
		return Result{}, fmt.Errorf("dry-run verification after encryption failed: %w", err)
	}
	if repoURL := strings.TrimSpace(vals["gitops_repo_url"]); repoURL != "" && strings.TrimSpace(r.load().GitOpsRepo) == "" {
		_ = RecordGitOpsRepo(r.env.ConfigPath, repoURL)
	}
	return Result{
		Message:  fmt.Sprintf("Encrypted %d wave-1 secret profile(s) (%d dry-run checks)", len(created), len(dryRes)),
		Changed:  changedPaths,
		NextHint: "Back up ~/.config/sops/age/keys.txt offline, then deploy both servers.",
	}, nil
}

func (r *actionRunner) runWave2Secrets(ctx context.Context, cfg config.Config, vals map[string]string, emit func(Event)) (Result, error) {
	recipient, err := AgeRecipient(ageKeysFile(r.deps))
	if err != nil {
		return Result{}, errors.New("read the age public recipient: " + err.Error())
	}
	internalDom := strings.TrimSpace(cfg.InternalDomain)
	if internalDom == "" && cfg.Domain != "" && cfg.Domain != "example.com" {
		internalDom = "internal." + cfg.Domain
	}
	fURL := strings.TrimSpace(cfg.Forge.URL)
	if fURL == "" && internalDom != "" {
		fURL = "https://forge." + internalDom
	}
	wpURL := ""
	if internalDom != "" {
		wpURL = "https://ci." + internalDom
	}

	if strings.EqualFold(strings.TrimSpace(vals["via_ssh_port_forward"]), "yes") {
		emit(Event{Step: "Open SSH tunnel", Line: "Starting pinned SSH port-forward to Spoke Forgejo…"})
		tunURL, cleanup, tErr := sshx.StartSpokeK3sTunnel(ctx, sshx.NewClient(cfg), "forge", "svc/forgejo-http", 3000)
		if tErr != nil {
			return Result{}, tErr
		}
		defer cleanup()
		fURL = tunURL
	}

	emit(Event{Step: "Bootstrap Forgejo", Line: "Waiting for Forgejo API and provisioning bots, the riseon import organization and Woodpecker OAuth2…"})
	rep, err := secrets.BootstrapForgejo(ctx, secrets.BootstrapForgejoOptions{
		Repo:                r.env.RepoRoot,
		AgeRecipient:        recipient,
		ForgeURL:            fURL,
		WoodpeckerURL:       wpURL,
		RenovateGitHubToken: vals["renovate_github_token"],
		RunSops:             r.deps.SecretsRunner,
	})
	if err != nil {
		return Result{}, err
	}
	return Result{
		Message:  fmt.Sprintf("Forgejo bootstrap %s (%d bots, %d wave-2 profiles)", rep.Status, len(rep.BotsProvisioned), len(rep.CreatedProfiles)),
		Changed:  rep.CreatedProfiles,
		NextHint: "Run 'Deploy both existing servers' (or 'configure resume') to finish Spoke convergence.",
	}, nil
}
