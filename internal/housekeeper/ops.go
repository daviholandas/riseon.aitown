package housekeeper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

const (
	// DefaultOpsSockPath is the systemd socket-activated fixed-action Factory operations socket on the Hub.
	DefaultOpsSockPath = "/run/aitown-hk-ops/ops.sock"
	// EnvOpsSockPath optionally overrides the Unix socket path used by `aitown housekeeper ops --local`.
	EnvOpsSockPath = "AITOWN_HOUSEKEEPER_OPS_SOCK"
	// RemoteOpsCmd invokes the root-owned fixed-action operations script over SSH.
	RemoteOpsCmd = "sudo /usr/local/sbin/aitown-hk-ops"
	maxOpsBytes  = 2 * 1024 * 1024
	// MaxOpsNoteBytes bounds the free-text note of `kanban-action` (before base64).
	MaxOpsNoteBytes = 2000
	opsDialTime     = 5 * time.Second
	opsIOTimeout    = 5 * time.Minute
)

var (
	boardSlugRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	opsNoteB64RE = regexp.MustCompile(`^[A-Za-z0-9+/]{2,}={0,2}$`)

	opsServices = map[string]bool{
		"hermes": true, "sandbox-broker": true, "sandbox-egress-proxy": true, "hermes-egress-proxy": true,
		"credential-gateway": true, "caddy": true, "vmagent": true, "komodo-core": true, "komodo-periphery": true,
	}
	k8sNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

	opsPruneNamespaces   = map[string]bool{"forge": true, "ci": true, "ci-build": true, "renovate": true, "products": true}
	opsRestartNamespaces = map[string]bool{"forge": true, "ci": true, "monitoring": true, "products": true}
	opsRestartKinds      = map[string]bool{"deployments": true, "statefulsets": true}

	opsKanbanActions = map[string]bool{
		"unblock": true, "archive": true, "approve_gate": true, "promote": true, "reopen": true, "conclude": true,
	}
)

// ValidateBoardSlug accepts Kanban board slugs as the Hub scripts do.
func ValidateBoardSlug(slug string) error {
	if !boardSlugRE.MatchString(slug) {
		return fmt.Errorf("invalid board slug %q (expected ^[a-z0-9][a-z0-9_-]{0,63}$)", slug)
	}
	return nil
}

// ValidateOpsArgs mirrors the `aitown-hk-ops` allowlist. args is the action followed by its arguments, with
// the `kanban-action` note already base64-encoded.
func ValidateOpsArgs(args []string) error {
	if len(args) == 0 {
		return errors.New("ops action is required")
	}
	action, rest := args[0], args[1:]
	want := func(n int, usage string) error {
		if len(rest) != n {
			return fmt.Errorf("usage: ops %s", usage)
		}
		return nil
	}
	switch action {
	case "restart-hermes", "sandbox-prune", "apply-plan", "apply",
		"toolchains-sync", "reprobe-capabilities", "spoke-trigger-renovate":
		return want(0, action)
	case "spoke-prune-failed-pods":
		if err := want(1, "spoke-prune-failed-pods <namespace>"); err != nil {
			return err
		}
		if !opsPruneNamespaces[rest[0]] {
			return fmt.Errorf("namespace %q is not allowed", rest[0])
		}
	case "spoke-rollout-restart":
		if err := want(3, "spoke-rollout-restart <namespace> <deployments|statefulsets> <name>"); err != nil {
			return err
		}
		if !opsRestartNamespaces[rest[0]] {
			return fmt.Errorf("namespace %q is not allowed", rest[0])
		}
		if !opsRestartKinds[rest[1]] {
			return fmt.Errorf("workload kind %q is not allowed", rest[1])
		}
		if !k8sNameRE.MatchString(rest[2]) {
			return fmt.Errorf("invalid workload name %q", rest[2])
		}
	case "spoke-argocd-refresh":
		if err := want(1, "spoke-argocd-refresh <application>"); err != nil {
			return err
		}
		if !k8sNameRE.MatchString(rest[0]) {
			return fmt.Errorf("invalid application name %q", rest[0])
		}
	case "restart-service":
		if err := want(1, "restart-service <service>"); err != nil {
			return err
		}
		if !opsServices[rest[0]] {
			return fmt.Errorf("service %q is not allowed", rest[0])
		}
	case "kanban-switch":
		if err := want(1, "kanban-switch <board>"); err != nil {
			return err
		}
		return ValidateBoardSlug(rest[0])
	case "kanban-action":
		if len(rest) != 3 && len(rest) != 4 {
			return errors.New("usage: ops kanban-action <board> <task-id> <action> [note]")
		}
		if err := ValidateBoardSlug(rest[0]); err != nil {
			return err
		}
		if err := ValidateDefectID(rest[1]); err != nil {
			return err
		}
		if !opsKanbanActions[rest[2]] {
			return fmt.Errorf("kanban action %q is not allowed", rest[2])
		}
		if len(rest) == 4 && (len(rest[3]) > 2802 || !opsNoteB64RE.MatchString(rest[3])) {
			return fmt.Errorf("note must be 1-%d bytes, base64-encoded", MaxOpsNoteBytes)
		}
	default:
		return fmt.Errorf("unsupported ops action %q", action)
	}
	return nil
}

// ResolveOpsSockPath returns AITOWN_HOUSEKEEPER_OPS_SOCK or DefaultOpsSockPath.
func ResolveOpsSockPath(getenv func(string) string) string {
	if getenv != nil {
		if v := strings.TrimSpace(getenv(EnvOpsSockPath)); v != "" {
			return v
		}
	}
	return DefaultOpsSockPath
}

// opsResult turns the script output into an error when it reports one (the socket carries no exit status).
func opsResult(raw string) (string, error) {
	out := strings.TrimSpace(raw)
	if out == "" {
		return "", errors.New("empty response from aitown-hk-ops")
	}
	if strings.HasPrefix(out, "error:") {
		return "", errors.New(Redact(out))
	}
	var head struct {
		Status string `json:"status"`
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal([]byte(out), &head); err != nil {
		return "", fmt.Errorf("parse ops response JSON: %w", err)
	}
	if head.Status == "error" {
		return "", fmt.Errorf("ops failed: %s", Redact(head.Detail))
	}
	return Redact(out), nil
}

// OpsQuery sends one allowlisted action to the Hub operations Unix socket and returns its JSON.
func OpsQuery(ctx context.Context, sockPath string, args []string) (string, error) {
	if err := ValidateOpsArgs(args); err != nil {
		return "", err
	}
	sock := strings.TrimSpace(sockPath)
	if sock == "" {
		sock = DefaultOpsSockPath
	}
	dialer := &net.Dialer{Timeout: opsDialTime}
	conn, err := dialer.DialContext(ctx, "unix", sock)
	if err != nil {
		return "", fmt.Errorf("connect ops socket %s: %w", sock, err)
	}
	defer conn.Close()

	deadline := time.Now().Add(opsIOTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	_ = conn.SetDeadline(deadline)

	if _, err := io.WriteString(conn, strings.Join(args, " ")+"\n"); err != nil {
		return "", fmt.Errorf("write ops request: %w", err)
	}
	if cw, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
	data, err := io.ReadAll(io.LimitReader(conn, maxOpsBytes+1))
	if err != nil {
		return "", fmt.Errorf("read ops response: %w", err)
	}
	if len(data) > maxOpsBytes {
		return "", errors.New("ops response exceeded 2 MiB limit")
	}
	return opsResult(string(data))
}

// FetchRemoteOps runs one allowlisted action on the Hub over SSH. Every validated argument is made of
// shell-inert characters, so the command needs no quoting.
func FetchRemoteOps(ctx context.Context, client *sshx.Client, args []string) (string, error) {
	if client == nil {
		return "", errors.New("SSH client is required")
	}
	if err := ValidateOpsArgs(args); err != nil {
		return "", err
	}
	rctx, cancel := context.WithTimeout(ctx, opsIOTimeout)
	defer cancel()
	out, err := client.Run(rctx, sshx.TargetHub, RemoteOpsCmd+" "+strings.Join(args, " "))
	if err != nil {
		if _, oerr := opsResult(out); oerr != nil && strings.TrimSpace(out) != "" {
			return "", oerr
		}
		return "", fmt.Errorf("remote ops %s failed: %w", args[0], err)
	}
	return opsResult(out)
}
