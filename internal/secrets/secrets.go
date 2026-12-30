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
			Name:        "bright-hermes-env",
			Target:      "bright",
			FilePath:    filepath.Join(secDir, "bright-hermes.sops.yaml"),
			RemoteDest:  config.BrightStackDir + "/hermes/.env",
			Kind:        "bright-env",
			Description: "Hermes dashboard settings",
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

// brightEnvMap returns the key/values of a Kubernetes-style Secret manifest (data is base64-decoded, stringData wins),
// or nil when plaintext is not such a manifest (already KEY=VALUE).
func brightEnvMap(plaintext string) (map[string]string, error) {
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
			return nil, fmt.Errorf("invalid env key %q in bright secret", k)
		}
		if strings.ContainsAny(v, "\r\n") {
			return nil, fmt.Errorf("env value for %s contains newline", k)
		}
	}
	return merged, nil
}

func formatBrightEnv(plaintext string) (string, error) {
	merged, err := brightEnvMap(plaintext)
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

// Apply streams decrypted Bright secrets over SSH as restricted env files.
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
		target = "bright"
	}
	if target != "bright" {
		return nil, fmt.Errorf("invalid target %q (allowed: bright)", target)
	}
	var results []ApplyResult
	for _, prof := range Catalog(repoDir) {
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
		if prof.Kind == "bright-env" {
			plaintext, err = formatBrightEnv(plaintext)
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
		var remoteCmd string
		if prof.Name == "bright-core" {
			// Preserve host-derived DOCKER_GID / BROKER_SOCKET_GID across nodes/bright/.env re-applies.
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
		if _, err := sshClient.RunWithInput(ctx, sshx.TargetBright, strings.NewReader(plaintext), remoteCmd); err != nil {
			return results, fmt.Errorf("stream %s to bright: %w", prof.Name, err)
		}
		for _, d := range derived {
			derivedCmd := fmt.Sprintf(
				"sudo install -d -m 0700 %q && sudo sh -c 'umask 077 && cat > %q'",
				filepath.Dir(d.dest),
				d.dest,
			)
			if _, err := sshClient.RunWithInput(ctx, sshx.TargetBright, strings.NewReader(d.content), derivedCmd); err != nil {
				return results, fmt.Errorf("stream %s placeholders to bright: %w", prof.Name, err)
			}
		}
		results = append(results, ApplyResult{
			Profile: prof.Name,
			Target:  prof.Target,
			Status:  "applied",
			Detail:  "streamed over SSH (age key kept on workstation)",
		})
	}
	return results, nil
}
