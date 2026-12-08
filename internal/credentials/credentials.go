// Package credentials manages workstation credential files with strict permissions and redaction.
package credentials

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Redact returns a deterministic non-reversible preview of a secret string.
func Redact(val string) string {
	val = strings.TrimSpace(val)
	if val == "" {
		return "(unset)"
	}
	sum := sha256.Sum256([]byte(val))
	return fmt.Sprintf("sha256:%s (len=%d)", hex.EncodeToString(sum[:])[:12], len(val))
}

// ParseEnv parses KEY=VALUE lines (ignoring comments and empty lines).
func ParseEnv(content string) map[string]string {
	out := make(map[string]string)
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		idx := strings.IndexByte(line, '=')
		if idx <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:idx])
		v := strings.TrimSpace(line[idx+1:])
		v = strings.Trim(v, `"'`)
		if k != "" {
			out[k] = v
		}
	}
	return out
}

// LoadEnvFile reads key-value pairs from a dotenv file if present.
func LoadEnvFile(path string) (map[string]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseEnv(string(raw)), nil
}

// WriteEnvFile atomically writes key-value pairs to path with 0700 dir and 0600 file permissions.
func WriteEnvFile(path string, values map[string]string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(values[k])
		b.WriteByte('\n')
	}
	tmp, err := os.CreateTemp(dir, ".env-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.WriteString(b.String()); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// Summarize returns redacted key metadata without ever returning raw secrets.
func Summarize(env map[string]string) map[string]string {
	summary := make(map[string]string, len(env))
	for k, v := range env {
		summary[k] = Redact(v)
	}
	return summary
}
