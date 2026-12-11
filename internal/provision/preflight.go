package provision

import (
	"context"
	"os"
	"os/exec"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/credentials"
)

// LookPathFunc resolves binaries on PATH; injectable for testing.
type LookPathFunc func(file string) (string, error)

// Preflight verifies workstation tooling, SSH key availability, and strict Hub/Spoke configuration.
func Preflight(_ context.Context, cfgPath string, lookPath LookPathFunc) PreflightReport {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	requiredTools := []string{"ssh", "git", "sops", "age"}
	optionalTools := []string{"terraform", "ansible-playbook", "kubectl", "docker", "helm"}

	var checks []CheckResult
	ready := true

	for _, tool := range requiredTools {
		p, err := lookPath(tool)
		ok := err == nil && p != ""
		detail := p
		if !ok {
			detail = "missing required binary on PATH"
			ready = false
		}
		checks = append(checks, CheckResult{Name: "bin:" + tool, Required: true, OK: ok, Detail: detail})
	}
	for _, tool := range optionalTools {
		p, err := lookPath(tool)
		ok := err == nil && p != ""
		detail := p
		if !ok {
			detail = "optional binary not installed locally"
		}
		checks = append(checks, CheckResult{Name: "bin:" + tool, Required: false, OK: ok, Detail: detail})
	}

	cfg, err := config.Load(cfgPath)
	if err != nil {
		ready = false
		checks = append(checks, CheckResult{Name: "config", Required: true, OK: false, Detail: err.Error()})
		return PreflightReport{Ready: false, Checks: checks}
	}
	checks = append(checks, CheckResult{Name: "config", Required: true, OK: true, Detail: "valid schema v3 config"})

	if cfg.SSH.KeyPath != "" {
		info, stErr := os.Stat(cfg.SSH.KeyPath)
		switch {
		case stErr != nil:
			ready = false
			checks = append(checks, CheckResult{Name: "ssh_key", Required: true, OK: false, Detail: stErr.Error()})
		case info.Mode().Perm()&0o077 != 0:
			ready = false
			checks = append(checks, CheckResult{Name: "ssh_key", Required: true, OK: false, Detail: "SSH private key permissions too open; run chmod 600"})
		default:
			checks = append(checks, CheckResult{Name: "ssh_key", Required: true, OK: true, Detail: cfg.SSH.KeyPath})
		}
	}
	checks = append(checks, providerTokenCheck(cfg, cfgPath))
	return PreflightReport{Ready: ready, Checks: checks}
}

// providerTokenCheck reports whether the VPS provider token is registered. It is advisory (Required false): the
// token only enables discovery (`aitown init --discover`, `aitown provider sync`) and Terraform, never the SSH bring-up.
// The token itself is never read into the report, only where it was found.
func providerTokenCheck(cfg config.Config, cfgPath string) CheckResult {
	if cfg.Provider.Name != "hostinger" {
		return CheckResult{Name: "provider_token", Required: false, OK: true, Detail: "not needed for provider " + cfg.Provider.Name}
	}
	envName := cfg.Provider.TokenEnv
	if envName == "" {
		envName = "HOSTINGER_API_TOKEN"
	}
	file := credentials.FilePath(config.ResolvePath(cfgPath))
	if _, source := credentials.Lookup(envName, file); source != "" {
		where := "credentials file " + file
		if source == "env" {
			where = "environment variable " + envName
		}
		return CheckResult{Name: "provider_token", Required: false, OK: true, Detail: "Hostinger token found in " + where}
	}
	return CheckResult{Name: "provider_token", Required: false, OK: false, Detail: "no Hostinger token; run `aitown provider login hostinger` to enable VPS discovery"}
}
