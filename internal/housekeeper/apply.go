package housekeeper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

const (
	// DefaultApplySockPath is the systemd socket-activated fixed-action post-merge applier on the Hub.
	DefaultApplySockPath = "/run/aitown-hk-apply/apply.sock"
	// EnvApplySockPath optionally overrides the Unix socket path used by `aitown housekeeper apply --local` and the bot.
	// `omp` children inherit it: the applier socket itself only accepts `plan` and `apply` and fails closed on Tier D.
	EnvApplySockPath = "AITOWN_HOUSEKEEPER_APPLY_SOCK"
	// RemoteApplyCmd invokes the root-owned fixed-action applier over SSH.
	RemoteApplyCmd = "sudo /usr/local/sbin/aitown-hk-apply"
	maxApplyBytes  = 2 * 1024 * 1024
	applyDialTime  = 5 * time.Second
	applyIOTimeout = 5 * time.Minute
	// applyOperatorTimeout covers a Tier D rollout run by the operator (image pulls, toolchains, ansible).
	applyOperatorTimeout = 30 * time.Minute

	reasonTierESecrets = "Secrets, auth, ACL, routes or access-control change: apply from the workstation only."
	reasonTierEHost    = "Host OS, firewall, network or cluster bootstrap change (lockout risk): apply from the workstation only."
	reasonTierEHub     = "Unallowlisted hub/ file: review and apply manually from the workstation."
	reasonTierEUnk     = "Unrecognized repository path requires manual review and workstation deployment."
)

// ApplyPlan captures the structured JSON response from `aitown-hk-apply` (`plan` or `apply`).
type ApplyPlan struct {
	Status              string   `json:"status"`
	CurrentRevision     string   `json:"current_revision"`
	TargetRevision      string   `json:"target_revision"`
	ChangedFiles        []string `json:"changed_files"`
	FactoryChanged      bool     `json:"factory_changed"`
	HubConfigServices   []string `json:"hub_config_services"`
	HubOpsChanged       bool     `json:"hub_ops_changed"`
	SyncOnlyFiles       []string `json:"sync_only_files"`
	BlockedFiles        []string `json:"blocked_files"`
	BlockedReasons      []string `json:"blocked_reasons"`
	ActionsPlanned      []string `json:"actions_planned"`
	ActionsExecuted     []string `json:"actions_executed"`
	BotRestartScheduled bool     `json:"bot_restart_scheduled"`
	HealthOK            bool     `json:"health_ok"`
	Detail              string   `json:"detail"`

	HubImagesChanged         bool     `json:"hub_images_changed"`
	ToolchainsChanged        bool     `json:"toolchains_changed"`
	ComposeOrLocksChanged    bool     `json:"compose_or_locks_changed"`
	SpokeGitOpsChanged       bool     `json:"spoke_gitops_changed"`
	TierDFiles               []string `json:"tier_d_files"`
	MissingImages            []string `json:"missing_images"`
	RequiresOperatorApproval bool     `json:"requires_operator_approval"`
}

// ApplyClassification mirrors classify_file in `aitown-hk-apply`: Tiers 0/A/B/C (sockets and operator),
// Tier D (operator only; includes Spoke GitOps and secrets code) and Tier E (BlockedFiles, workstation only:
// secret material, Headscale config/ACL, gateway routes, host lockout and unknown paths).
type ApplyClassification struct {
	FactoryChanged    bool
	HubConfigServices []string
	HubOpsChanged     bool
	SyncOnlyFiles     []string
	BlockedFiles      []string
	BlockedReasons    []string

	HubImagesChanged         bool
	ToolchainsChanged        bool
	ComposeOrLocksChanged    bool
	ArtifactsLockChanged     bool
	SpokeGitOpsChanged       bool
	TierDFiles               []string
	RequiresOperatorApproval bool
}

var hubBindConfigService = map[string]string{
	"hub/sandbox/egress-allowlist.yaml": "sandbox-egress-proxy",
	"hub/hermes/egress-allowlist.yaml":  "hermes-egress-proxy",
	"hub/caddy/Caddyfile":               "caddy",
	"hub/monitoring/vmagent-scrape.yml": "vmagent",
	"hub/komodo/resources.toml":         "komodo-core",
}

var tier0ExactFiles = map[string]bool{
	"README.md":          true,
	"README.pt-BR.md":    true,
	"AGENTS.md":          true,
	"CONTRIBUTING.md":    true,
	"CHANGELOG.md":       true,
	"Makefile":           true,
	".gitignore":         true,
	".yamllint.yml":      true,
	".trivyignore.yaml":  true,
	".mise.toml":         true,
	".sops.yaml.example": true,
	"LICENSE":            true,
}

func hasAnyPrefix(p string, prefixes ...string) bool {
	for _, pref := range prefixes {
		if strings.HasPrefix(p, pref) {
			return true
		}
	}
	return false
}

func appendUniqueSorted(slice []string, val string) []string {
	for _, s := range slice {
		if s == val {
			return slice
		}
	}
	slice = append(slice, val)
	sort.Strings(slice)
	return slice
}

func isTierESecrets(f string) bool {
	if strings.HasPrefix(f, "secrets/examples/") {
		return false
	}
	switch f {
	case ".sops.yaml", "hub/headscale/config.yaml.tmpl", "hub/headscale/acl.hujson",
		"hub/credential-gateway/routes.yaml":
		return true
	}
	return strings.HasPrefix(f, "secrets/")
}

// isSecretsCode matches the secrets-handling Go code: Tier D, and it ships in the Hub CLI.
func isSecretsCode(f string) bool {
	if strings.HasPrefix(f, "cmd/aitown/secrets_") && strings.HasSuffix(f, ".go") {
		return true
	}
	return strings.HasPrefix(f, "internal/secrets/")
}

func isTierEHost(f string) bool {
	return f == "ansible/spoke.yml" || f == "ansible/hub.yml" || hasAnyPrefix(f,
		"terraform/", "bootstrap/", "ansible/roles/base/", "ansible/roles/nftables/", "ansible/roles/tailscale/",
		"ansible/roles/docker_gvisor/", "ansible/roles/k3s/", "ansible/roles/spoke_ops/", "ansible/group_vars/")
}

// ClassifyApplyFiles classifies repository-relative paths, in the same order as the applier: Tier E first
// (fail closed), Tier 0, Tier D, Tier B, Tier A, Tier C, and anything else is blocked.
func ClassifyApplyFiles(files []string) ApplyClassification {
	var out ApplyClassification
	block := func(f, reason string) {
		out.BlockedFiles = append(out.BlockedFiles, f)
		out.BlockedReasons = appendUniqueSorted(out.BlockedReasons, reason)
	}
	tierD := func(f string) {
		out.TierDFiles = append(out.TierDFiles, f)
		out.RequiresOperatorApproval = true
	}
	for _, raw := range files {
		f := strings.TrimSpace(raw)
		if f == "" {
			continue
		}
		f = path.Clean(strings.TrimPrefix(f, "./"))
		switch {
		case isTierESecrets(f):
			block(f, reasonTierESecrets)
		case isTierEHost(f):
			block(f, reasonTierEHost)

		case hasAnyPrefix(f, "docs/", "factory/tests/", "factory/evals/", "tests/", ".github/", "scripts/",
			"templates/", "secrets/examples/", "spoke/tests/") ||
			f == "factory/config/housekeeper-omp.yaml" || tier0ExactFiles[f]:
			out.SyncOnlyFiles = append(out.SyncOnlyFiles, f)

		case hasAnyPrefix(f, "hub/images/", "cmd/sandbox-broker/", "cmd/sandbox-egress-proxy/",
			"cmd/credential-gateway/", "internal/sandboxbroker/", "internal/egressproxy/", "internal/credgateway/") ||
			f == "hub/sandbox/mise.toml" || f == "go.mod" || f == "go.sum":
			tierD(f)
			out.HubImagesChanged = true
			if f == "hub/sandbox/mise.toml" || strings.HasPrefix(f, "hub/images/sandbox-base/") {
				out.ToolchainsChanged = true
			}
		case f == "hub/compose.yaml" || f == "hub/.env.example" ||
			f == "security/images.lock.yaml" || f == "security/artifacts.lock.yaml":
			tierD(f)
			out.ComposeOrLocksChanged = true
			if f == "security/artifacts.lock.yaml" {
				out.ArtifactsLockChanged = true
				out.HubOpsChanged = true
			}
		case isSecretsCode(f):
			tierD(f)
			out.HubOpsChanged = true
		case strings.HasPrefix(f, "spoke/"):
			tierD(f)
			out.SpokeGitOpsChanged = true

		case hubBindConfigService[f] != "":
			out.HubConfigServices = appendUniqueSorted(out.HubConfigServices, hubBindConfigService[f])
		case strings.HasPrefix(f, "hub/"):
			block(f, reasonTierEHub)
		case strings.HasPrefix(f, "factory/"):
			out.FactoryChanged = true
		case hasAnyPrefix(f, "cmd/aitown/", "skills/", "ansible/roles/hub_ops/", "internal/"):
			out.HubOpsChanged = true
		default:
			block(f, reasonTierEUnk)
		}
	}
	return out
}

// ResolveApplySockPath returns AITOWN_HOUSEKEEPER_APPLY_SOCK or DefaultApplySockPath.
func ResolveApplySockPath(getenv func(string) string) string {
	if getenv != nil {
		if v := strings.TrimSpace(getenv(EnvApplySockPath)); v != "" {
			return v
		}
	}
	return DefaultApplySockPath
}

// ValidateApplyAction permits strictly "plan" or "apply".
func ValidateApplyAction(action string) (string, error) {
	a := strings.TrimSpace(action)
	if a != "plan" && a != "apply" {
		return "", fmt.Errorf("unsupported apply action %q (allowed: plan, apply)", action)
	}
	return a, nil
}

func parseApplyPlanJSON(raw string) (ApplyPlan, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ApplyPlan{}, errors.New("empty response from aitown-hk-apply")
	}
	if strings.HasPrefix(trimmed, "error:") {
		return ApplyPlan{}, errors.New(trimmed)
	}
	var p ApplyPlan
	if err := json.Unmarshal([]byte(trimmed), &p); err != nil {
		return ApplyPlan{}, fmt.Errorf("parse apply response JSON: %w", err)
	}
	if p.Status == "" {
		return ApplyPlan{}, errors.New("apply response missing status")
	}
	return p, nil
}

var applyRevRE = regexp.MustCompile(`^[0-9a-f]{40}$`)

// ApplyWithApproval asks the applier to get the operator's tap through the dedicated approver bot and then
// apply targetRev. Root sends and reads the approval itself; it never passes through this process.
func ApplyWithApproval(ctx context.Context, sockPath, targetRev string) (ApplyPlan, error) {
	if !applyRevRE.MatchString(targetRev) {
		return ApplyPlan{}, fmt.Errorf("target revision %q must be a full 40-hex commit SHA", targetRev)
	}
	// The human wait plus a Tier D rollout needs far more than a plain socket query.
	return applyExchange(ctx, sockPath, "apply-with-approval "+targetRev, applyOperatorTimeout)
}

// ApplyQuery sends a single fixed action ("plan" or "apply") to the Hub apply Unix socket.
func ApplyQuery(ctx context.Context, sockPath, action string) (ApplyPlan, error) {
	act, err := ValidateApplyAction(action)
	if err != nil {
		return ApplyPlan{}, err
	}
	return applyExchange(ctx, sockPath, act, applyIOTimeout)
}

func applyExchange(ctx context.Context, sockPath, request string, timeout time.Duration) (ApplyPlan, error) {
	sock := strings.TrimSpace(sockPath)
	if sock == "" {
		sock = DefaultApplySockPath
	}

	dialer := &net.Dialer{Timeout: applyDialTime}
	conn, err := dialer.DialContext(ctx, "unix", sock)
	if err != nil {
		return ApplyPlan{}, fmt.Errorf("connect apply socket %s: %w", sock, err)
	}
	defer conn.Close()

	deadline := time.Now().Add(timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	_ = conn.SetDeadline(deadline)

	if _, err := io.WriteString(conn, request+"\n"); err != nil {
		return ApplyPlan{}, fmt.Errorf("write apply request: %w", err)
	}
	if cw, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}

	data, err := io.ReadAll(io.LimitReader(conn, maxApplyBytes+1))
	if err != nil {
		return ApplyPlan{}, fmt.Errorf("read apply response: %w", err)
	}
	if len(data) > maxApplyBytes {
		return ApplyPlan{}, errors.New("apply response exceeded 2 MiB limit")
	}
	return parseApplyPlanJSON(string(data))
}

// FetchRemoteApply invokes `sudo /usr/local/sbin/aitown-hk-apply plan|apply` on the Hub over SSH.
func FetchRemoteApply(ctx context.Context, client *sshx.Client, execute bool) (ApplyPlan, error) {
	if client == nil {
		return ApplyPlan{}, errors.New("SSH client is required")
	}
	act := "plan"
	if execute {
		act = "apply"
	}
	timeout := applyIOTimeout
	if execute {
		timeout = applyOperatorTimeout
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := client.Run(rctx, sshx.TargetHub, RemoteApplyCmd+" "+act)
	if err != nil {
		trimmed := strings.TrimSpace(out)
		if strings.HasPrefix(trimmed, "error:") {
			return ApplyPlan{}, errors.New(trimmed)
		}
		return ApplyPlan{}, fmt.Errorf("remote apply %s failed: %w", act, err)
	}
	return parseApplyPlanJSON(out)
}

func shortSHA(rev string) string {
	r := strings.TrimSpace(rev)
	if len(r) > 7 {
		return r[:7]
	}
	return r
}

// FormatApplyReportText formats an ApplyPlan for human-readable CLI output.
func FormatApplyReportText(p ApplyPlan) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Housekeeper Apply — status: %s\n", p.Status)
	if p.CurrentRevision != "" || p.TargetRevision != "" {
		fmt.Fprintf(&b, "Revision: %s -> %s (%d changed file(s))\n", shortSHA(p.CurrentRevision), shortSHA(p.TargetRevision), len(p.ChangedFiles))
	}
	if p.FactoryChanged {
		b.WriteString("  [Tier A] Factory runtime changed (hermes-bootstrap + hermes)\n")
	}
	if len(p.HubConfigServices) > 0 {
		fmt.Fprintf(&b, "  [Tier B] Hub bind configs: %s\n", strings.Join(p.HubConfigServices, ", "))
	}
	if p.HubOpsChanged {
		b.WriteString("  [Tier C] Hub ops / CLI / Housekeeper units changed (ansible hub_ops + bot restart)\n")
	}
	if len(p.SyncOnlyFiles) > 0 {
		fmt.Fprintf(&b, "  [Tier 0] Sync-only files: %d\n", len(p.SyncOnlyFiles))
	}
	if len(p.TierDFiles) > 0 {
		fmt.Fprintf(&b, "  [Tier D] Infra / supply chain, operator only (%d):\n", len(p.TierDFiles))
		for _, f := range p.TierDFiles {
			fmt.Fprintf(&b, "    - %s\n", f)
		}
	}
	if len(p.BlockedFiles) > 0 {
		fmt.Fprintf(&b, "  [Tier E] BLOCKED, workstation only (%d):\n", len(p.BlockedFiles))
		for _, f := range p.BlockedFiles {
			fmt.Fprintf(&b, "    - %s\n", f)
		}
		for _, r := range p.BlockedReasons {
			fmt.Fprintf(&b, "    * %s\n", r)
		}
	}
	switch p.Status {
	case "waiting_ci":
		fmt.Fprintf(&b, "Waiting for CI (hub-images.yml); missing images: %s\n", strings.Join(p.MissingImages, ", "))
	case "denied":
		b.WriteString("Denied by the operator in the approver bot. Nothing was modified.\n")
	case "approval_expired":
		b.WriteString("Approval window expired. Nothing was modified.\n")
	case "approval_required":
		b.WriteString("Operator required: run `aitown housekeeper apply` from the workstation.\n")
	}
	if len(p.ActionsPlanned) > 0 && p.Status != "applied" {
		b.WriteString("Planned actions:\n")
		for _, a := range p.ActionsPlanned {
			fmt.Fprintf(&b, "  - %s\n", a)
		}
	}
	if len(p.ActionsExecuted) > 0 {
		b.WriteString("Executed actions:\n")
		for _, a := range p.ActionsExecuted {
			fmt.Fprintf(&b, "  - %s\n", a)
		}
	}
	if p.Status == "applied" || p.Status == "up-to-date" {
		fmt.Fprintf(&b, "Health OK: %t\n", p.HealthOK)
	}
	if p.BotRestartScheduled {
		b.WriteString("Bot restart scheduled in ~3s.\n")
	}
	if strings.TrimSpace(p.Detail) != "" {
		fmt.Fprintf(&b, "%s\n", p.Detail)
	}
	return b.String()
}
