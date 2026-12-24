// Package secrets manages SOPS+age local-first encryption and SSH streaming deployment.
package secrets

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

// Profile defines one encrypted secret artifact for either Hub or Spoke.
type Profile struct {
	Name        string `json:"name"`
	Target      string `json:"target"` // hub | spoke
	FilePath    string `json:"file_path"`
	RemoteDest  string `json:"remote_dest"`        // Hub env path or Spoke namespace/name
	Kind        string `json:"kind"`               // hub-env | k8s-manifest
	Optional    bool   `json:"optional,omitempty"` // opt-in feature: absent locally is normal, never prompted by setup wizards
	Description string `json:"description"`
}

// CommandRunner allows stubbing sops invocations in unit tests.
type CommandRunner func(ctx context.Context, name string, args []string, stdin io.Reader) (string, string, error)

func defaultRunner(ctx context.Context, name string, args []string, stdin io.Reader) (string, string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	if stdin != nil {
		cmd.Stdin = stdin
	}
	err := cmd.Run()
	return outBuf.String(), errBuf.String(), err
}

// Catalog returns the canonical SOPS+age secret profiles for Hub and Spoke.
func Catalog(repoDir string) []Profile {
	secDir := filepath.Join(repoDir, "secrets")
	return []Profile{
		{
			Name:        "hub-core",
			Target:      "hub",
			FilePath:    filepath.Join(secDir, "hub-core.sops.yaml"),
			RemoteDest:  config.HubStackDir + "/.env",
			Kind:        "hub-env",
			Description: "Headscale, Cloudflare DNS-01, Komodo, and Hermes core environment",
		},
		{
			Name:        "hub-hermes-env",
			Target:      "hub",
			FilePath:    filepath.Join(secDir, "hub-hermes.sops.yaml"),
			RemoteDest:  config.HubStackDir + "/hermes/.env",
			Kind:        "hub-env",
			Description: "Hermes Agent per-role forge tokens and dashboard password (no LLM/Telegram/Woodpecker/Firecrawl credential)",
		},
		{
			Name:        CredentialGatewayProfile,
			Target:      "hub",
			FilePath:    filepath.Join(secDir, "hub-credential-gateway.sops.yaml"),
			RemoteDest:  config.HubStackDir + "/credential-gateway/.env",
			Kind:        "hub-env",
			Description: "LLM API keys, Telegram bot, Woodpecker and Firecrawl tokens held only by the credential gateway",
		},
		{
			Name:        "spoke-cloudflare",
			Target:      "spoke",
			FilePath:    filepath.Join(secDir, "spoke-cloudflare.sops.yaml"),
			RemoteDest:  "cert-manager/cloudflare-api-token",
			Kind:        "k8s-manifest",
			Description: "Cloudflare DNS-01 token secret for cert-manager ClusterIssuers",
		},
		{
			Name:        "spoke-forgejo",
			Target:      "spoke",
			FilePath:    filepath.Join(secDir, "spoke-forgejo.sops.yaml"),
			RemoteDest:  "forge/forgejo-admin",
			Kind:        "k8s-manifest",
			Description: "Forgejo admin credentials and OAuth/webhook secret",
		},
		{
			Name:        "spoke-woodpecker",
			Target:      "spoke",
			FilePath:    filepath.Join(secDir, "spoke-woodpecker.sops.yaml"),
			RemoteDest:  "ci/woodpecker-secrets",
			Kind:        "k8s-manifest",
			Description: "Woodpecker agent RPC secret and Forgejo OAuth client secret",
		},
		{
			Name:        "spoke-grafana",
			Target:      "spoke",
			FilePath:    filepath.Join(secDir, "spoke-grafana.sops.yaml"),
			RemoteDest:  "monitoring/grafana-admin",
			Kind:        "k8s-manifest",
			Description: "Grafana initial admin credentials",
		},
		{
			Name:        "spoke-argocd-repo",
			Target:      "spoke",
			FilePath:    filepath.Join(secDir, "spoke-argocd-repo.sops.yaml"),
			RemoteDest:  "argocd/aitown-gitops-repo",
			Kind:        "k8s-manifest",
			Description: "Read-only HTTPS credential Argo CD uses to fetch the private GitOps overlay repository",
		},
		{
			Name:        "spoke-renovate",
			Target:      "spoke",
			FilePath:    filepath.Join(secDir, "spoke-renovate.sops.yaml"),
			RemoteDest:  "renovate/renovate-env",
			Kind:        "k8s-manifest",
			Description: "Renovate bot token for dependency updates",
		},
		{
			Name:        "spoke-cloudflared",
			Target:      "spoke",
			FilePath:    filepath.Join(secDir, "spoke-cloudflared.sops.yaml"),
			RemoteDest:  "gateway-system/cloudflared-tunnel-token",
			Kind:        "k8s-manifest",
			Description: "Cloudflare Tunnel (cloudflared) token for zero-port Spoke public apps ingress",
		},
		{
			Name:        "hub-monitoring",
			Target:      "hub",
			FilePath:    filepath.Join(secDir, "hub-monitoring.sops.yaml"),
			RemoteDest:  config.HubStackDir + "/monitoring/.env",
			Kind:        "hub-env",
			Description: "Bearer token the Hub vmagent uses to remote_write metrics to the Spoke",
		},
		{
			Name:        "hub-backup",
			Target:      "hub",
			FilePath:    filepath.Join(secDir, "hub-backup.sops.yaml"),
			RemoteDest:  config.HubStackDir + "/backup/.env",
			Kind:        "hub-env",
			Description: "restic repository, password and S3 credentials for Hub backups",
		},
		{
			Name:        "hub-housekeeper",
			Target:      "hub",
			FilePath:    filepath.Join(secDir, "hub-housekeeper.sops.yaml"),
			RemoteDest:  config.HubStackDir + "/housekeeper/.env",
			Kind:        "hub-env",
			Optional:    true,
			Description: "Optional Hub-hosted Housekeeper bot token, allowlist, repo URL, and PR-only GitHub token (ADR-0013)",
		},
		{
			Name:        HousekeeperSpokeOpsProfile,
			Target:      "hub",
			FilePath:    filepath.Join(secDir, "hub-housekeeper-spoke-ops.sops.yaml"),
			RemoteDest:  config.HubStackDir + "/housekeeper/spoke-ops.env",
			Kind:        "hub-env",
			Optional:    true,
			Description: "Optional root-only Spoke token and CA for the Housekeeper fixed actions (never read by aitown-hk, omp or Hermes)",
		},
		{
			Name:        "hub-gitops-publisher",
			Target:      "hub",
			FilePath:    filepath.Join(secDir, "hub-gitops-publisher.sops.yaml"),
			RemoteDest:  config.HubStackDir + "/housekeeper/gitops.env",
			Kind:        "hub-env",
			Optional:    true,
			Description: "Optional root-only GitOps overlay URL and write token for operator-run Tier D Spoke publishes (ADR-0013)",
		},
		{
			Name:        "hub-apply-approver",
			Target:      "hub",
			FilePath:    filepath.Join(secDir, "hub-apply-approver.sops.yaml"),
			RemoteDest:  config.HubStackDir + "/housekeeper/approver.env",
			Kind:        "hub-env",
			Optional:    true,
			Description: "Optional root-only approver bot (never the Housekeeper or Hermes bot) for phone approval of Tier D (ADR-0013)",
		},
		{
			Name:        "spoke-alertmanager",
			Target:      "spoke",
			FilePath:    filepath.Join(secDir, "spoke-alertmanager.sops.yaml"),
			RemoteDest:  "monitoring/alertmanager-config",
			Kind:        "k8s-manifest",
			Description: "Alertmanager configuration with the dedicated Telegram alerting bot",
		},
		{
			Name:        "spoke-vmauth",
			Target:      "spoke",
			FilePath:    filepath.Join(secDir, "spoke-vmauth.sops.yaml"),
			RemoteDest:  "monitoring/vmauth-ingest-config",
			Kind:        "k8s-manifest",
			Description: "vmauth bearer-token configuration for the Tailnet metrics ingest",
		},
		{
			Name:        "spoke-backup-forge",
			Target:      "spoke",
			FilePath:    filepath.Join(secDir, "spoke-backup-forge.sops.yaml"),
			RemoteDest:  "forge/backup-restic",
			Kind:        "k8s-manifest",
			Description: "restic credentials for Forgejo and K3s datastore backups",
		},
		{
			Name:        "spoke-backup-ci",
			Target:      "spoke",
			FilePath:    filepath.Join(secDir, "spoke-backup-ci.sops.yaml"),
			RemoteDest:  "ci/backup-restic",
			Kind:        "k8s-manifest",
			Description: "restic credentials for Woodpecker server state backups",
		},
	}
}

// FindProfile locates a named profile from Catalog.
func FindProfile(repoDir, name string) (Profile, error) {
	for _, p := range Catalog(repoDir) {
		if p.Name == name {
			return p, nil
		}
	}
	return Profile{}, fmt.Errorf("unknown secret profile %q", name)
}

var safeEnvKeyRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func formatDotenvValue(v string) string {
	if v == "" || strings.ContainsAny(v, " \t#$\"'\\") {
		if !strings.Contains(v, "'") {
			return "'" + v + "'"
		}
		repl := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`)
		return `"` + repl.Replace(v) + `"`
	}
	return v
}

// hubEnvMap returns the key/values of a Kubernetes-style Secret manifest (data is base64-decoded, stringData wins),
// or nil when plaintext is not such a manifest (already KEY=VALUE).
func hubEnvMap(plaintext string) (map[string]string, error) {
	var doc struct {
		Data       map[string]string `yaml:"data"`
		StringData map[string]string `yaml:"stringData"`
	}
	if err := yaml.Unmarshal([]byte(plaintext), &doc); err != nil || (len(doc.Data) == 0 && len(doc.StringData) == 0) {
		return nil, nil
	}
	merged := make(map[string]string, len(doc.Data)+len(doc.StringData))
	for k, v := range doc.Data {
		if decoded, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(v)); decErr == nil {
			merged[k] = string(decoded)
		} else {
			merged[k] = v
		}
	}
	for k, v := range doc.StringData {
		merged[k] = v
	}
	for k, v := range merged {
		if !safeEnvKeyRE.MatchString(k) {
			return nil, fmt.Errorf("invalid env key %q in hub secret", k)
		}
		if strings.ContainsAny(v, "\r\n") {
			return nil, fmt.Errorf("env value for %s contains newline", k)
		}
	}
	return merged, nil
}

func formatHubEnv(plaintext string) (string, error) {
	merged, err := hubEnvMap(plaintext)
	if err != nil {
		return "", err
	}
	if merged == nil {
		return plaintext, nil
	}
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(formatDotenvValue(merged[k]))
		b.WriteByte('\n')
	}
	return b.String(), nil
}

// Decrypt locally decrypts a SOPS-encrypted file via `sops -d` on stdout.
// Never writes plaintext to disk and fails closed if encrypted file is missing.
func Decrypt(ctx context.Context, runner CommandRunner, sopsPath string) (string, error) {
	if _, err := os.Stat(sopsPath); err != nil {
		return "", fmt.Errorf("encrypted file %s missing: %w", sopsPath, err)
	}
	if runner == nil {
		runner = defaultRunner
	}
	stdout, stderr, err := runner(ctx, "sops", []string{"-d", sopsPath}, nil)
	if err != nil {
		return "", fmt.Errorf("sops decrypt %s: %w (%s)", sopsPath, err, strings.TrimSpace(stderr))
	}
	return stdout, nil
}

// EncryptFile encrypts raw YAML/dotenv content into a `.sops.yaml` profile using age recipient.
func EncryptFile(ctx context.Context, runner CommandRunner, prof Profile, sourcePath, ageRecipient string) error {
	raw, err := os.ReadFile(sourcePath)
	if err != nil {
		return fmt.Errorf("read source %s: %w", sourcePath, err)
	}
	if runner == nil {
		runner = defaultRunner
	}
	args := []string{"--encrypt"}
	if fp := strings.TrimSpace(prof.FilePath); fp != "" {
		args = append(args, "--filename-override", fp)
	}
	args = append(args, "--encrypted-regex", "^(data|stringData)$")
	if rec := strings.TrimSpace(ageRecipient); rec != "" {
		args = append(args, "--age", rec)
	}
	args = append(args, sourcePath)
	stdout, stderr, err := runner(ctx, "sops", args, bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("sops encrypt %s: %w (%s)", prof.Name, err, strings.TrimSpace(stderr))
	}
	if err := os.MkdirAll(filepath.Dir(prof.FilePath), 0o750); err != nil {
		return err
	}
	return os.WriteFile(prof.FilePath, []byte(stdout), 0o600)
}

// ApplyResult records one applied or skipped secret profile.
type derivedEnv struct{ dest, content string }

type ApplyResult struct {
	Profile string `json:"profile"`
	Target  string `json:"target"`
	Status  string `json:"status"` // applied | dry-run | skipped
	Detail  string `json:"detail"`
}

func joinYAMLDocuments(docs []string) string {
	var cleaned []string
	for _, doc := range docs {
		normalized := strings.ReplaceAll(doc, "\r\n", "\n")
		lines := strings.Split(normalized, "\n")
		start, end := 0, len(lines)
		for start < end && (strings.TrimSpace(lines[start]) == "" || strings.TrimSpace(lines[start]) == "---") {
			start++
		}
		for end > start && (strings.TrimSpace(lines[end-1]) == "" || strings.TrimSpace(lines[end-1]) == "---" || strings.TrimSpace(lines[end-1]) == "...") {
			end--
		}
		if start < end {
			cleaned = append(cleaned, strings.Join(lines[start:end], "\n"))
		}
	}
	if len(cleaned) == 0 {
		return ""
	}
	return strings.Join(cleaned, "\n---\n") + "\n"
}

// Apply streams decrypted secrets over SSH to Hub (0600 env files) or Spoke (`kubectl apply -f -`).
// Spoke manifests are batched into a single `kubectl apply -f -` SSH invocation so bootstrap rate limits are not exhausted.
// The age private key never leaves the operator workstation.
func Apply(
	ctx context.Context,
	runner CommandRunner,
	sshClient *sshx.Client,
	target string,
	repoDir string,
	dryRun bool,
) ([]ApplyResult, error) {
	if target == "" {
		target = "all"
	}
	if target != "hub" && target != "spoke" && target != "all" {
		return nil, fmt.Errorf("invalid target %q (allowed: hub, spoke, all)", target)
	}
	type spokeEntry struct {
		prof     Profile
		manifest string
	}
	var results []ApplyResult
	var spokePending []spokeEntry
	for _, prof := range Catalog(repoDir) {
		if target != "all" && prof.Target != target {
			continue
		}
		if _, err := os.Stat(prof.FilePath); errors.Is(err, os.ErrNotExist) {
			if prof.Optional {
				continue
			}
			results = append(results, ApplyResult{
				Profile: prof.Name,
				Target:  prof.Target,
				Status:  "skipped",
				Detail:  "encrypted profile not present locally: " + filepath.Base(prof.FilePath),
			})
			continue
		}
		plaintext, err := Decrypt(ctx, runner, prof.FilePath)
		if err != nil {
			return results, err
		}
		// The gateway profile also yields the Hermes placeholder file; derive it before anything is streamed so a
		// bad profile fails closed without touching either host file.
		var derived []derivedEnv
		if prof.Name == CredentialGatewayProfile {
			hermesEnv, derr := HermesGatewayEnv(plaintext)
			if derr != nil {
				return results, derr
			}
			derived = append(derived, derivedEnv{dest: HermesGatewayEnvDest, content: hermesEnv})
		}
		if prof.Kind == "hub-env" {
			plaintext, err = formatHubEnv(plaintext)
			if err != nil {
				return results, fmt.Errorf("format %s: %w", prof.Name, err)
			}
		}
		if dryRun {
			results = append(results, ApplyResult{
				Profile: prof.Name,
				Target:  prof.Target,
				Status:  "dry-run",
				Detail:  fmt.Sprintf("decrypted %d bytes for %s (%s)", len(plaintext), prof.RemoteDest, prof.Kind),
			})
			for _, d := range derived {
				results = append(results, ApplyResult{
					Profile: prof.Name, Target: prof.Target, Status: "dry-run",
					Detail: fmt.Sprintf("derived %d bytes of placeholders for %s", len(d.content), d.dest),
				})
			}
			continue
		}
		if sshClient == nil {
			return results, errors.New("ssh client is required to stream secrets")
		}
		switch prof.Target {
		case "hub":
			var remoteCmd string
			if prof.Name == "hub-core" {
				// Preserve host-derived DOCKER_GID / BROKER_SOCKET_GID across hub/.env re-applies.
				remoteCmd = fmt.Sprintf(
					"sudo install -d -m 0700 %q && sudo sh -c 'set -eu; umask 077; f=%q; broker=\"\"; if [ -f \"$f\" ]; then broker=\"$(grep -E \"^BROKER_SOCKET_GID=\" \"$f\" | tail -n1 | cut -d= -f2- || true)\"; fi; cat > \"$f\"; chmod 0600 \"$f\"; gid=\"$(getent group docker 2>/dev/null | cut -d: -f3 || true)\"; if [ -n \"$gid\" ]; then broker=\"${broker:-10001}\"; if [ \"$broker\" != \"$gid\" ]; then grep -q \"^DOCKER_GID=\" \"$f\" || printf \"DOCKER_GID=%%s\\n\" \"$gid\" >> \"$f\"; grep -q \"^BROKER_SOCKET_GID=\" \"$f\" || printf \"BROKER_SOCKET_GID=%%s\\n\" \"$broker\" >> \"$f\"; fi; fi'",
					filepath.Dir(prof.RemoteDest),
					prof.RemoteDest,
				)
			} else {
				remoteCmd = fmt.Sprintf(
					"sudo install -d -m 0700 %q && sudo sh -c 'umask 077 && cat > %q'",
					filepath.Dir(prof.RemoteDest),
					prof.RemoteDest,
				)
			}
			if _, err := sshClient.RunWithInput(ctx, sshx.TargetHub, strings.NewReader(plaintext), remoteCmd); err != nil {
				return results, fmt.Errorf("stream %s to hub: %w", prof.Name, err)
			}
			for _, d := range derived {
				derivedCmd := fmt.Sprintf(
					"sudo install -d -m 0700 %q && sudo sh -c 'umask 077 && cat > %q'",
					filepath.Dir(d.dest),
					d.dest,
				)
				if _, err := sshClient.RunWithInput(ctx, sshx.TargetHub, strings.NewReader(d.content), derivedCmd); err != nil {
					return results, fmt.Errorf("stream %s placeholders to hub: %w", prof.Name, err)
				}
			}
			results = append(results, ApplyResult{
				Profile: prof.Name,
				Target:  prof.Target,
				Status:  "applied",
				Detail:  "streamed over SSH (age key kept on workstation)",
			})
		case "spoke":
			spokePending = append(spokePending, spokeEntry{prof: prof, manifest: plaintext})
		}
	}
	if len(spokePending) > 0 {
		docs := make([]string, len(spokePending))
		names := make([]string, len(spokePending))
		for i, entry := range spokePending {
			docs[i] = entry.manifest
			names[i] = entry.prof.Name
		}
		remoteCmd := "sudo k3s kubectl apply -f -"
		if _, err := sshClient.RunWithInput(ctx, sshx.TargetSpoke, strings.NewReader(joinYAMLDocuments(docs)), remoteCmd); err != nil {
			return results, fmt.Errorf("stream %s to spoke: %w", strings.Join(names, ", "), err)
		}
		for _, entry := range spokePending {
			results = append(results, ApplyResult{
				Profile: entry.prof.Name,
				Target:  entry.prof.Target,
				Status:  "applied",
				Detail:  "streamed over SSH (age key kept on workstation)",
			})
		}
	}
	return results, nil
}
