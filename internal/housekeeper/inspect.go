package housekeeper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/readiness"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

const (
	// DefaultInspectSockPath is the systemd socket-activated read-only inspector path on the Hub.
	DefaultInspectSockPath = "/run/aitown-hk-inspect/inspect.sock"
	// EnvInspectSockPath optionally overrides the Unix socket path used in `--local` mode.
	EnvInspectSockPath = "AITOWN_HOUSEKEEPER_INSPECT_SOCK"
	// RemoteInspectCmd invokes the root-owned read-only inspector over SSH.
	RemoteInspectCmd   = "sudo /usr/local/sbin/aitown-hk-inspect"
	maxInspectResponse = 2 * 1024 * 1024
	inspectDialTimeout = 5 * time.Second
	inspectIOTimeout   = 30 * time.Second
)

var containerNameRE = regexp.MustCompile(`^aitown-[a-z0-9-]+$`)

// ValidateContainerName accepts only managed `aitown-*` container names.
func ValidateContainerName(name string) error {
	trimmed := strings.TrimSpace(name)
	if !containerNameRE.MatchString(trimmed) {
		return fmt.Errorf("invalid container name %q (expected ^aitown-[a-z0-9-]+$)", name)
	}
	return nil
}

// ValidateLogLines clamps/validates log tail counts to 1..200 (0 defaults to 80).
func ValidateLogLines(tail int) (int, error) {
	if tail == 0 {
		return 80, nil
	}
	if tail < 1 || tail > 200 {
		return 0, fmt.Errorf("tail lines must be between 1 and 200, got %d", tail)
	}
	return tail, nil
}

// ResolveInspectSockPath returns AITOWN_HOUSEKEEPER_INSPECT_SOCK or DefaultInspectSockPath.
func ResolveInspectSockPath(getenv func(string) string) string {
	if getenv != nil {
		if v := strings.TrimSpace(getenv(EnvInspectSockPath)); v != "" {
			return v
		}
	}
	return DefaultInspectSockPath
}

var (
	forgeRepoRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}/[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

	spokeNamespaces = map[string]bool{
		"argocd": true, "forge": true, "ci": true, "monitoring": true, "renovate": true, "products": true,
	}
)

// ValidateInspectArgs mirrors the `aitown-hk-inspect` command allowlist. args is the command and its arguments.
func ValidateInspectArgs(args []string) error {
	if len(args) == 0 {
		return errors.New("inspect command is required")
	}
	cmd, rest := args[0], args[1:]
	bad := func(usage string) error { return fmt.Errorf("usage: inspect %s", usage) }
	switch cmd {
	case "ps", "health", "spoke-health", "boards", "hermes-status", "spoke-ci":
		if len(rest) != 0 {
			return bad(cmd)
		}
	case "defects":
		if len(rest) > 1 || (len(rest) == 1 && rest[0] != "all") {
			return bad("defects [all]")
		}
	case "defect":
		if len(rest) != 1 {
			return bad("defect <id>")
		}
		return ValidateDefectID(rest[0])
	case "logs":
		if len(rest) < 1 || len(rest) > 2 {
			return bad("logs <container> [lines]")
		}
		if err := ValidateContainerName(rest[0]); err != nil {
			return err
		}
		if len(rest) == 2 {
			n, err := strconv.Atoi(rest[1])
			if err != nil || n < 1 || n > 200 {
				return bad("logs <container> [1-200]")
			}
		}
	case "cards":
		if len(rest) < 1 || len(rest) > 2 || (len(rest) == 2 && rest[1] != "all") {
			return bad("cards <board> [all]")
		}
		return ValidateBoardSlug(rest[0])
	case "card":
		if len(rest) != 2 {
			return bad("card <board> <id>")
		}
		if err := ValidateBoardSlug(rest[0]); err != nil {
			return err
		}
		return ValidateDefectID(rest[1])
	case "spoke-k8s":
		switch {
		case len(rest) == 1 && (rest[0] == "apps" || rest[0] == "renovate"):
		case len(rest) == 2 && (rest[0] == "pods" || rest[0] == "events") && spokeNamespaces[rest[1]]:
		default:
			return bad("spoke-k8s apps|renovate | pods|events <argocd|forge|ci|monitoring|renovate|products>")
		}
	case "spoke-forge":
		switch {
		case len(rest) == 1 && (rest[0] == "repos" || rest[0] == "pulls"):
		case len(rest) == 2 && rest[0] == "pulls" && forgeRepoRE.MatchString(rest[1]) && !strings.Contains(rest[1], ".."):
		default:
			return bad("spoke-forge repos | pulls [owner/repo]")
		}
	default:
		return fmt.Errorf("unsupported inspect command %q", cmd)
	}
	return nil
}

// FetchLocalInspect runs one allowlisted inspector command over the Unix socket.
func FetchLocalInspect(ctx context.Context, sockPath string, args []string) (string, error) {
	if err := ValidateInspectArgs(args); err != nil {
		return "", err
	}
	out, err := InspectQuery(ctx, sockPath, strings.Join(args, " "))
	if err != nil {
		return "", err
	}
	return Redact(out), nil
}

// FetchRemoteInspect runs one allowlisted inspector command on the Hub over SSH. Every validated argument is
// made of shell-inert characters, so the command needs no quoting.
func FetchRemoteInspect(ctx context.Context, client *sshx.Client, args []string) (string, error) {
	if client == nil {
		return "", errors.New("SSH client is required")
	}
	if err := ValidateInspectArgs(args); err != nil {
		return "", err
	}
	out, err := client.Run(ctx, sshx.TargetHub, RemoteInspectCmd+" "+strings.Join(args, " "))
	if err != nil {
		if msg := strings.TrimSpace(out); strings.HasPrefix(msg, "error:") {
			return "", errors.New(Redact(msg))
		}
		return "", fmt.Errorf("remote inspect %s failed: %w", args[0], err)
	}
	return Redact(out), nil
}

func fetchLocalInspectJSON(ctx context.Context, sockPath string, args ...string) (json.RawMessage, error) {
	out, err := FetchLocalInspect(ctx, sockPath, args)
	if err != nil {
		return nil, fmt.Errorf("inspect %s: %w", args[0], err)
	}
	if !json.Valid([]byte(out)) {
		return nil, fmt.Errorf("inspect %s: response is not JSON", args[0])
	}
	return json.RawMessage(strings.TrimSpace(out)), nil
}

// BoardSummary is one Kanban board as reported by `inspect boards`; Counts is nil when the board is unreadable.
type BoardSummary struct {
	Slug   string         `json:"slug"`
	Active bool           `json:"active"`
	Counts map[string]int `json:"counts"`
}

// FetchLocalBoards lists all Kanban boards.
func FetchLocalBoards(ctx context.Context, sockPath string) ([]BoardSummary, error) {
	raw, err := fetchLocalInspectJSON(ctx, sockPath, "boards")
	if err != nil {
		return nil, err
	}
	var boards []BoardSummary
	if err := json.Unmarshal(raw, &boards); err != nil {
		return nil, fmt.Errorf("parse boards: %w", err)
	}
	return boards, nil
}

// FetchLocalCards lists the cards of one board.
func FetchLocalCards(ctx context.Context, sockPath, board string, all bool) (json.RawMessage, error) {
	args := []string{"cards", board}
	if all {
		args = append(args, "all")
	}
	return fetchLocalInspectJSON(ctx, sockPath, args...)
}

// FetchLocalCard reads one card with its comments, runs and events.
func FetchLocalCard(ctx context.Context, sockPath, board, id string) (json.RawMessage, error) {
	return fetchLocalInspectJSON(ctx, sockPath, "card", board, id)
}

// FetchLocalHermesStatus reads revision, profiles, active board and workspaces.
func FetchLocalHermesStatus(ctx context.Context, sockPath string) (json.RawMessage, error) {
	return fetchLocalInspectJSON(ctx, sockPath, "hermes-status")
}

// FetchLocalSpokeK8s reads an allowlisted Spoke Kubernetes summary; ns is empty for apps and renovate.
func FetchLocalSpokeK8s(ctx context.Context, sockPath, resource, ns string) (json.RawMessage, error) {
	args := []string{"spoke-k8s", resource}
	if ns != "" {
		args = append(args, ns)
	}
	return fetchLocalInspectJSON(ctx, sockPath, args...)
}

// FetchLocalSpokeForge reads Forgejo repositories or open pull requests; repo is optional for pulls.
func FetchLocalSpokeForge(ctx context.Context, sockPath, what, repo string) (json.RawMessage, error) {
	args := []string{"spoke-forge", what}
	if repo != "" {
		args = append(args, repo)
	}
	return fetchLocalInspectJSON(ctx, sockPath, args...)
}

// FetchLocalSpokeCI reads the Woodpecker repository list.
func FetchLocalSpokeCI(ctx context.Context, sockPath string) (json.RawMessage, error) {
	return fetchLocalInspectJSON(ctx, sockPath, "spoke-ci")
}

// InspectQuery sends a single allowlisted command line to the read-only Hub inspector Unix socket.
func InspectQuery(ctx context.Context, sockPath, line string) (string, error) {
	sock := strings.TrimSpace(sockPath)
	if sock == "" {
		sock = DefaultInspectSockPath
	}
	req := strings.TrimSpace(line)
	if req == "" {
		return "", errors.New("inspect request cannot be empty")
	}
	if strings.ContainsAny(req, "\r\n\x00") || len(req) > 250 {
		return "", errors.New("inspect request contains control characters or exceeds length limit")
	}

	dialer := &net.Dialer{Timeout: inspectDialTimeout}
	conn, err := dialer.DialContext(ctx, "unix", sock)
	if err != nil {
		return "", fmt.Errorf("connect inspect socket %s: %w", sock, err)
	}
	defer conn.Close()

	deadline := time.Now().Add(inspectIOTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	_ = conn.SetDeadline(deadline)

	if _, err := io.WriteString(conn, req+"\n"); err != nil {
		return "", fmt.Errorf("write inspect request: %w", err)
	}
	if cw, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}

	data, err := io.ReadAll(io.LimitReader(conn, maxInspectResponse+1))
	if err != nil {
		return "", fmt.Errorf("read inspect response: %w", err)
	}
	if len(data) > maxInspectResponse {
		return "", errors.New("inspect response exceeded 2 MiB limit")
	}
	out := string(data)
	if strings.HasPrefix(strings.TrimSpace(out), "error:") {
		return "", errors.New(strings.TrimSpace(out))
	}
	return out, nil
}

// FetchLocalContainers reads Hub container statuses via the read-only Unix socket inspector.
func FetchLocalContainers(ctx context.Context, sockPath string) ([]ContainerStatus, error) {
	out, err := InspectQuery(ctx, sockPath, "ps")
	if err != nil {
		return nil, fmt.Errorf("inspect local hub containers: %w", err)
	}
	return parseContainersTSV(out), nil
}

// FetchLocalDefects reads factory Kanban defect cards via the read-only Unix socket inspector.
func FetchLocalDefects(ctx context.Context, sockPath string, includeClosed bool) ([]Defect, error) {
	cmd := "defects"
	if includeClosed {
		cmd = "defects all"
	}
	out, err := InspectQuery(ctx, sockPath, cmd)
	if err != nil {
		return nil, fmt.Errorf("query local factory defects: %w", err)
	}
	return parseDefectsJSON(out)
}

// FetchLocalDefect reads one factory defect card and its latest comments via the Unix socket inspector.
func FetchLocalDefect(ctx context.Context, sockPath, defectID string) (Defect, error) {
	id := strings.TrimSpace(defectID)
	if err := ValidateDefectID(id); err != nil {
		return Defect{}, err
	}
	out, err := InspectQuery(ctx, sockPath, "defect "+id)
	if err != nil {
		return Defect{}, fmt.Errorf("query local defect %s: %w", id, err)
	}
	return parseSingleDefectOutput(id, out)
}

// FetchLocalLogs returns redacted trailing container logs via the read-only Unix socket inspector.
func FetchLocalLogs(ctx context.Context, sockPath, container string, tail int) (string, error) {
	name := strings.TrimSpace(container)
	if err := ValidateContainerName(name); err != nil {
		return "", err
	}
	lines, err := ValidateLogLines(tail)
	if err != nil {
		return "", err
	}
	out, err := InspectQuery(ctx, sockPath, fmt.Sprintf("logs %s %d", name, lines))
	if err != nil {
		return "", fmt.Errorf("fetch local logs for %s: %w", name, err)
	}
	return Redact(out), nil
}

// FetchLocalStatus reads Hub and/or Spoke readiness probes via the Unix socket inspector (zero SSH/sudo).
func FetchLocalStatus(ctx context.Context, sockPath, target string) (readiness.Report, error) {
	t := strings.ToLower(strings.TrimSpace(target))
	if t == "" {
		t = "all"
	}
	if t != "all" && t != "hub" && t != "spoke" {
		return readiness.Report{}, fmt.Errorf("invalid target %q (allowed: hub, spoke, all)", target)
	}

	var probes []readiness.Probe
	runGroup := func(groupTarget, cmd string, expected []string) {
		out, err := InspectQuery(ctx, sockPath, cmd)
		vals := parseBoolKV(out)
		if err != nil {
			for _, name := range expected {
				probes = append(probes, readiness.Probe{
					Target:   groupTarget,
					Name:     name,
					Critical: true,
					OK:       false,
					Detail:   "Local inspector check failed",
				})
			}
			return
		}
		for _, name := range expected {
			ok := vals[name]
			detail := "Verified"
			if !ok {
				detail = "Missing or degraded"
			}
			probes = append(probes, readiness.Probe{
				Target:   groupTarget,
				Name:     name,
				Critical: true,
				OK:       ok,
				Detail:   detail,
			})
		}
	}

	if t == "all" || t == "hub" {
		runGroup("hub", "health", []string{"docker-engine", "gvisor-runsc", "tailscale", "hub-compose"})
	}
	if t == "all" || t == "spoke" {
		runGroup("spoke", "spoke-health", []string{"spoke-tailscale", "spoke-forgejo", "spoke-argocd", "spoke-grafana"})
	}

	healthy := len(probes) > 0
	for _, p := range probes {
		if p.Critical && !p.OK {
			healthy = false
			break
		}
	}
	return readiness.Report{
		Mode:      "doctor",
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Healthy:   healthy,
		Probes:    probes,
	}, nil
}

func parseBoolKV(raw string) map[string]bool {
	out := make(map[string]bool)
	keys := make([]string, 0)
	for _, line := range strings.Split(raw, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k == "" {
			continue
		}
		if _, exists := out[k]; !exists {
			keys = append(keys, k)
		}
		out[k] = v == "true"
	}
	sort.Strings(keys)
	return out
}
