// Package sandboxbroker implements a restricted container lifecycle broker for AI Town Hub.
// It is the only component besides Komodo that accesses the Docker socket, enforcing gVisor (runsc),
// pinned allowlisted images, capability drops, read-only rootfs, and isolated networking.
package sandboxbroker

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
)

var (
	taskIDRegexp  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	envNameRegexp = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// Policy defines immutable security bounds enforced on all sandbox container requests.
type Policy struct {
	AllowedImages    []string
	Runtime          string
	SandboxNetwork   string
	WorkspacesVolume string
	ToolchainsVolume string
	EgressProxyURL   string
	NoProxy          string
	MaxConcurrent    int
	MaxMemoryBytes   int64
	MaxNanoCPUs      int64
	MaxPids          int64
	MaxTTLSeconds    int
}

// DefaultPolicy returns safe production defaults for an 8 GB Hub VPS.
func DefaultPolicy() Policy {
	return Policy{
		AllowedImages:    []string{"aitown/sandbox-base:1.0.0"},
		Runtime:          "runsc",
		SandboxNetwork:   "aitown-sandbox-net",
		WorkspacesVolume: "aitown-hub_hermes-workspaces",
		ToolchainsVolume: "aitown-hub_sandbox-toolchains",
		EgressProxyURL:   "http://aitown-sandbox-egress-proxy:3128",
		NoProxy:          "localhost,127.0.0.1",
		MaxConcurrent:    2,
		MaxMemoryBytes:   2048 * 1024 * 1024, // 2 GiB
		MaxNanoCPUs:      1_500_000_000,      // 1.5 vCPU
		MaxPids:          512,
		MaxTTLSeconds:    3600,
	}
}

// CreateRequest describes a sandbox creation request from Hermes.
type CreateRequest struct {
	TaskID     string            `json:"task_id"`
	Image      string            `json:"image,omitempty"`
	MemoryMB   int64             `json:"memory_mb,omitempty"`
	CPUs       float64           `json:"cpus,omitempty"`
	TTLSeconds int               `json:"ttl_seconds,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	Workdir    string            `json:"workdir,omitempty"`
}

// ExecRequest describes a command execution inside an existing sandbox.
type ExecRequest struct {
	Command        []string          `json:"command"`
	Workdir        string            `json:"workdir,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	TimeoutSeconds int               `json:"timeout_seconds,omitempty"`
}

// ValidatedSpec is the resolved, policy-hardened container specification.
type ValidatedSpec struct {
	TaskID      string
	Name        string
	Image       string
	Runtime     string
	Network     string
	MemoryBytes int64
	NanoCPUs    int64
	PidsLimit   int64
	TTLSeconds  int
	Workdir     string
	Env         []string
	Binds       []string
}

// ValidateAndBuild validates a CreateRequest against Policy and rejects unsafe parameters.
func (p Policy) ValidateAndBuild(req CreateRequest) (ValidatedSpec, error) {
	taskID := strings.TrimSpace(req.TaskID)
	if !taskIDRegexp.MatchString(taskID) {
		return ValidatedSpec{}, fmt.Errorf("invalid task_id %q: must match ^[a-z0-9][a-z0-9_-]{0,63}$", req.TaskID)
	}

	if len(p.AllowedImages) == 0 {
		return ValidatedSpec{}, errors.New("broker policy has no allowlisted images")
	}

	image := strings.TrimSpace(req.Image)
	if image == "" {
		image = p.AllowedImages[0]
	}
	if !p.isImageAllowed(image) {
		return ValidatedSpec{}, fmt.Errorf("image %q is not in broker allowlist", image)
	}

	runtime := strings.TrimSpace(p.Runtime)
	if runtime != "runsc" {
		return ValidatedSpec{}, fmt.Errorf("unsupported or insecure runtime %q: only runsc (gVisor) is allowed", runtime)
	}

	memBytes := p.MaxMemoryBytes
	if req.MemoryMB > 0 {
		requested := req.MemoryMB * 1024 * 1024
		if requested > p.MaxMemoryBytes {
			return ValidatedSpec{}, fmt.Errorf("requested memory %d MiB exceeds policy maximum %d MiB", req.MemoryMB, p.MaxMemoryBytes/(1024*1024))
		}
		memBytes = requested
	}

	nanoCPUs := p.MaxNanoCPUs
	if req.CPUs > 0 {
		requested := int64(req.CPUs * 1_000_000_000)
		if requested > p.MaxNanoCPUs {
			return ValidatedSpec{}, fmt.Errorf("requested cpus %.2f exceeds policy maximum %.2f", req.CPUs, float64(p.MaxNanoCPUs)/1_000_000_000)
		}
		nanoCPUs = requested
	}

	ttl := p.MaxTTLSeconds
	if req.TTLSeconds > 0 {
		if req.TTLSeconds > p.MaxTTLSeconds {
			return ValidatedSpec{}, fmt.Errorf("requested ttl %ds exceeds policy maximum %ds", req.TTLSeconds, p.MaxTTLSeconds)
		}
		ttl = req.TTLSeconds
	}

	workdir, err := sanitizeWorkspaceSubpath(taskID, req.Workdir)
	if err != nil {
		return ValidatedSpec{}, err
	}

	envList, err := validateEnv(req.Env)
	if err != nil {
		return ValidatedSpec{}, err
	}
	if proxyURL := strings.TrimSpace(p.EgressProxyURL); proxyURL != "" {
		envList = append(envList,
			"HTTP_PROXY="+proxyURL,
			"HTTPS_PROXY="+proxyURL,
			"http_proxy="+proxyURL,
			"https_proxy="+proxyURL,
		)
	}
	if noProxy := strings.TrimSpace(p.NoProxy); noProxy != "" {
		envList = append(envList,
			"NO_PROXY="+noProxy,
			"no_proxy="+noProxy,
		)
	}

	binds := []string{
		fmt.Sprintf("%s:/workspaces", p.WorkspacesVolume),
	}
	if p.ToolchainsVolume != "" {
		binds = append(binds, fmt.Sprintf("%s:/toolchains", p.ToolchainsVolume))
	}

	return ValidatedSpec{
		TaskID:      taskID,
		Name:        "aitown-sbx-" + taskID,
		Image:       image,
		Runtime:     runtime,
		Network:     p.SandboxNetwork,
		MemoryBytes: memBytes,
		NanoCPUs:    nanoCPUs,
		PidsLimit:   p.MaxPids,
		TTLSeconds:  ttl,
		Workdir:     workdir,
		Env:         envList,
		Binds:       binds,
	}, nil
}

func (p Policy) isImageAllowed(image string) bool {
	for _, allowed := range p.AllowedImages {
		if image == allowed {
			return true
		}
	}
	return false
}

// sanitizeWorkspaceSubpath guarantees workdir resolves strictly under /workspaces/<taskID>.
func sanitizeWorkspaceSubpath(taskID, raw string) (string, error) {
	base := "/workspaces/" + taskID
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "." {
		return base, nil
	}
	if strings.Contains(trimmed, "\x00") || strings.Contains(trimmed, "..") {
		return "", fmt.Errorf("unsafe workdir %q: path traversal is forbidden", raw)
	}
	var candidate string
	if strings.HasPrefix(trimmed, "/") {
		candidate = path.Clean(trimmed)
	} else {
		candidate = path.Clean(path.Join(base, trimmed))
	}
	if candidate != base && !strings.HasPrefix(candidate, base+"/") {
		return "", fmt.Errorf("unsafe workdir %q: must remain inside %s", raw, base)
	}
	return candidate, nil
}

func validateEnv(env map[string]string) ([]string, error) {
	if len(env) == 0 {
		return nil, nil
	}
	blocked := map[string]bool{
		"DOCKER_HOST":              true,
		"LD_PRELOAD":               true,
		"LD_LIBRARY_PATH":          true,
		"CLOUDFLARE_DNS_API_TOKEN": true,
		"KOMODO_PASSKEY":           true,
		"KOMODO_JWT_SECRET":        true,
		"HTTP_PROXY":               true,
		"HTTPS_PROXY":              true,
		"NO_PROXY":                 true,
		"ALL_PROXY":                true,
	}
	out := make([]string, 0, len(env))
	for k, v := range env {
		if !envNameRegexp.MatchString(k) {
			return nil, fmt.Errorf("invalid env var name %q", k)
		}
		if blocked[strings.ToUpper(k)] {
			return nil, fmt.Errorf("forbidden env var %q", k)
		}
		out = append(out, k+"="+v)
	}
	return out, nil
}
