package housekeeper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"path"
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
	RemoteApplyCmd  = "sudo /usr/local/sbin/aitown-hk-apply"
	maxApplyBytes   = 2 * 1024 * 1024
	applyDialTime   = 5 * time.Second
	applyIOTimeout  = 5 * time.Minute
	reasonTierDImg  = "Hub image/supply-chain change: wait for hub-images.yml signed digest, update hub-core via SOPS on workstation, and run aitown setup --role hub."
	reasonTierDTopo = "Compose topology or lockfile change: review and apply from workstation with aitown setup --role hub."
	reasonTierDOps  = "Spoke GitOps, host OS/firewall, or secrets change: apply from workstation (aitown gitops publish / setup / secrets apply)."
	reasonTierDHub  = "Unallowlisted hub/ file: review and apply manually from workstation with aitown setup --role hub."
	reasonTierDUnk  = "Unrecognized repository path requires manual review and workstation deployment."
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
}

// ApplyClassification mirrors the Tier A/B/C/0/D rules enforced by `aitown-hk-apply`.
type ApplyClassification struct {
	FactoryChanged    bool
	HubConfigServices []string
	HubOpsChanged     bool
	SyncOnlyFiles     []string
	BlockedFiles      []string
	BlockedReasons    []string
}

var hubBindConfigService = map[string]string{
	"hub/sandbox/egress-allowlist.yaml": "sandbox-egress-proxy",
	"hub/hermes/egress-allowlist.yaml":  "hermes-egress-proxy",
	"hub/credential-gateway/routes.yaml": "credential-gateway",
	"hub/caddy/Caddyfile":               "caddy",
	"hub/headscale/acl.hujson":          "headscale",
	"hub/monitoring/vmagent-scrape.yml": "vmagent",
	"hub/komodo/resources.toml":         "komodo-core",
}

var tier0ExactFiles = map[string]bool{
	"README.md":          true,
	"README.pt-BR.md":    true,
	"AGENTS.md":          true,
	"CONTRIBUTING.md":    true,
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

// ClassifyApplyFiles classifies repository-relative paths into Tier A (Factory), Tier B (Hub bind configs),
// Tier C (Hub ops / CLI), Tier 0 (sync-only), and Tier D (blocked — fails closed).
func ClassifyApplyFiles(files []string) ApplyClassification {
	var out ApplyClassification
	for _, raw := range files {
		f := strings.TrimSpace(raw)
		if f == "" {
			continue
		}
		f = path.Clean(strings.TrimPrefix(f, "./"))
		switch {
		case hasAnyPrefix(f,
			"hub/images/",
			"cmd/sandbox-broker/",
			"cmd/sandbox-egress-proxy/",
			"cmd/credential-gateway/",
			"internal/sandboxbroker/",
			"internal/egressproxy/",
			"internal/credgateway/",
		) || f == "hub/sandbox/mise.toml" || f == "go.mod" || f == "go.sum":
			out.BlockedFiles = append(out.BlockedFiles, f)
			out.BlockedReasons = appendUniqueSorted(out.BlockedReasons, reasonTierDImg)

		case f == "hub/compose.yaml" || f == "hub/.env.example" ||
			f == "security/images.lock.yaml" || f == "security/artifacts.lock.yaml":
			out.BlockedFiles = append(out.BlockedFiles, f)
			out.BlockedReasons = appendUniqueSorted(out.BlockedReasons, reasonTierDTopo)

		case hasAnyPrefix(f,
			"spoke/",
			"terraform/",
			"secrets/",
			"ansible/roles/k3s/",
			"ansible/roles/spoke_ops/",
			"ansible/roles/nftables/",
			"ansible/roles/tailscale/",
			"ansible/roles/docker_gvisor/",
			"ansible/roles/base/",
			"ansible/group_vars/",
			"bootstrap/",
		) || f == "ansible/spoke.yml" || f == "ansible/hub.yml":
			out.BlockedFiles = append(out.BlockedFiles, f)
			out.BlockedReasons = appendUniqueSorted(out.BlockedReasons, reasonTierDOps)

		case hubBindConfigService[f] != "":
			out.HubConfigServices = appendUniqueSorted(out.HubConfigServices, hubBindConfigService[f])

		case strings.HasPrefix(f, "hub/"):
			out.BlockedFiles = append(out.BlockedFiles, f)
			out.BlockedReasons = appendUniqueSorted(out.BlockedReasons, reasonTierDHub)

		case hasAnyPrefix(f,
			"docs/",
			"factory/tests/",
			"factory/evals/",
			"tests/",
			".github/",
			"scripts/",
			"templates/",
		) || f == "factory/config/housekeeper-omp.yaml" || tier0ExactFiles[f]:
			out.SyncOnlyFiles = append(out.SyncOnlyFiles, f)

		case strings.HasPrefix(f, "factory/"):
			out.FactoryChanged = true

		case hasAnyPrefix(f, "cmd/aitown/", "skills/", "ansible/roles/hub_ops/", "internal/"):
			out.HubOpsChanged = true

		default:
			out.BlockedFiles = append(out.BlockedFiles, f)
			out.BlockedReasons = appendUniqueSorted(out.BlockedReasons, reasonTierDUnk)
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

// ApplyQuery sends a single fixed action ("plan" or "apply") to the Hub apply Unix socket.
func ApplyQuery(ctx context.Context, sockPath, action string) (ApplyPlan, error) {
	act, err := ValidateApplyAction(action)
	if err != nil {
		return ApplyPlan{}, err
	}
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

	deadline := time.Now().Add(applyIOTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	_ = conn.SetDeadline(deadline)

	if _, err := io.WriteString(conn, act+"\n"); err != nil {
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
	rctx, cancel := context.WithTimeout(ctx, applyIOTimeout)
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
	if len(p.BlockedFiles) > 0 {
		fmt.Fprintf(&b, "  [Tier D] BLOCKED files (%d):\n", len(p.BlockedFiles))
		for _, f := range p.BlockedFiles {
			fmt.Fprintf(&b, "    - %s\n", f)
		}
		for _, r := range p.BlockedReasons {
			fmt.Fprintf(&b, "    * %s\n", r)
		}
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
