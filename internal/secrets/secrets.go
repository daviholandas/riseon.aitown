// Package secrets manages SOPS+age workstation-side encryption.
package secrets

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/config"
)

const CredentialGatewayProfile = "bright-credential-gateway"

// Profile defines one encrypted secret artifact for the Bright.
type Profile struct {
	Name        string `json:"name"`
	Target      string `json:"target"` // bright
	FilePath    string `json:"file_path"`
	RemoteDest  string `json:"remote_dest"`        // Bright env path
	Kind        string `json:"kind"`               // bright-env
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

// Catalog returns the canonical SOPS+age secret profiles for the Bright.
func Catalog(repoDir string) []Profile {
	secDir := filepath.Join(repoDir, "secrets")
	return []Profile{
		{
			Name:        "bright-core",
			Target:      "bright",
			FilePath:    filepath.Join(secDir, "bright-core.sops.yaml"),
			RemoteDest:  config.BrightStackDir + "/.env",
			Kind:        "bright-env",
			Description: "Headscale, Cloudflare DNS-01 and Bright core environment",
		},
		{
			Name:        CredentialGatewayProfile,
			Target:      "bright",
			FilePath:    filepath.Join(secDir, "bright-credential-gateway.sops.yaml"),
			RemoteDest:  config.BrightStackDir + "/credential-gateway/.env",
			Kind:        "bright-env",
			Description: "LLM API keys, Telegram bot and Firecrawl tokens held only by the credential gateway",
		},
		{
			Name:        "bright-backup",
			Target:      "bright",
			FilePath:    filepath.Join(secDir, "bright-backup.sops.yaml"),
			RemoteDest:  config.BrightStackDir + "/backup/.env",
			Kind:        "bright-env",
			Description: "restic repository, password and S3 credentials for Bright backups",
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
