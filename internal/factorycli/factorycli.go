// Package factorycli bridges the aitown CLI to the absorbed Software Factory under factory/.
package factorycli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// ExecutionConfig mirrors factory/config/execution.yaml.
type ExecutionConfig struct {
	SandboxMode         string            `yaml:"sandbox_mode" json:"sandbox_mode"`
	FallbackSandboxMode string            `yaml:"fallback_sandbox_mode,omitempty" json:"fallback_sandbox_mode,omitempty"`
	RiskRouting         map[string]string `yaml:"risk_routing,omitempty" json:"risk_routing,omitempty"`
	DockerGVisor        map[string]any    `yaml:"docker_gvisor,omitempty" json:"docker_gvisor,omitempty"`
	K8s                 map[string]any    `yaml:"k8s,omitempty" json:"k8s,omitempty"`
}

// FactoryStatus summarizes the absorbed Software Factory state on disk.
type FactoryStatus struct {
	RepoDir          string          `json:"repo_dir"`
	ForgeProviderEnv string          `json:"forge_provider_env"`
	Execution        ExecutionConfig `json:"execution"`
	Profiles         []string        `json:"profiles"`
}

// ExecutionPath returns <repoDir>/factory/config/execution.yaml.
func ExecutionPath(repoDir string) string {
	return filepath.Join(repoDir, "factory", "config", "execution.yaml")
}

// LoadExecution reads and parses factory/config/execution.yaml.
func LoadExecution(repoDir string) (ExecutionConfig, error) {
	raw, err := os.ReadFile(ExecutionPath(repoDir))
	if err != nil {
		return ExecutionConfig{}, fmt.Errorf("read execution.yaml: %w", err)
	}
	var cfg ExecutionConfig
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return ExecutionConfig{}, fmt.Errorf("parse execution.yaml: %w", err)
	}
	return cfg, nil
}

// SetSandboxMode validates and updates sandbox_mode in factory/config/execution.yaml.
func SetSandboxMode(repoDir, mode string) (ExecutionConfig, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode != "docker-gvisor" && mode != "k8s" && mode != "risk" {
		return ExecutionConfig{}, fmt.Errorf("invalid sandbox_mode %q (allowed: docker-gvisor, k8s, risk)", mode)
	}
	cfg, err := LoadExecution(repoDir)
	if err != nil {
		return ExecutionConfig{}, err
	}
	cfg.SandboxMode = mode
	out, err := yaml.Marshal(&cfg)
	if err != nil {
		return ExecutionConfig{}, err
	}
	if err := os.WriteFile(ExecutionPath(repoDir), out, 0o600); err != nil {
		return ExecutionConfig{}, err
	}
	return cfg, nil
}

// Inspect returns Factory configuration and discovered profiles under factory/profiles/.
func Inspect(repoDir string) (FactoryStatus, error) {
	cfg, err := LoadExecution(repoDir)
	if err != nil {
		return FactoryStatus{}, err
	}
	profRoot := filepath.Join(repoDir, "factory", "profiles")
	entries, err := os.ReadDir(profRoot)
	if err != nil {
		return FactoryStatus{}, fmt.Errorf("read factory profiles: %w", err)
	}
	var profiles []string
	for _, e := range entries {
		if e.IsDir() {
			profiles = append(profiles, e.Name())
		}
	}
	prov := strings.TrimSpace(os.Getenv("AITOWN_FORGE_PROVIDER"))
	if prov == "" {
		prov = "forgejo (default)"
	}
	return FactoryStatus{
		RepoDir:          repoDir,
		ForgeProviderEnv: prov,
		Execution:        cfg,
		Profiles:         profiles,
	}, nil
}

// RunInstaller executes factory/scripts/install_profiles.py (sync/check/apply) using factory/.venv if available.
func RunInstaller(ctx context.Context, repoDir string, action string, extraArgs ...string) (string, error) {
	if action != "check" && action != "paths" && action != "apply" && action != "desktop-install" {
		return "", fmt.Errorf("unsupported factory installer action %q", action)
	}
	script := filepath.Join(repoDir, "factory", "scripts", "install_profiles.py")
	if _, err := os.Stat(script); err != nil {
		return "", fmt.Errorf("missing %s: %w", script, err)
	}
	py := filepath.Join(repoDir, "factory", ".venv", "bin", "python")
	if _, err := os.Stat(py); errors.Is(err, os.ErrNotExist) {
		py = "python3"
	}
	args := append([]string{script, action}, extraArgs...)
	cmd := exec.CommandContext(ctx, py, args...)
	cmd.Dir = repoDir
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		return outBuf.String(), fmt.Errorf("install_profiles %s failed: %w (%s)", action, err, strings.TrimSpace(errBuf.String()))
	}
	return outBuf.String(), nil
}
