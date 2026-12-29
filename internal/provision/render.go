package provision

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	safeAdminUserRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]*$`)
	dnsHostnameRE   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)
)

// ValidateAdminUser checks that an administrative Unix username contains only safe identifier characters.
func ValidateAdminUser(u string) error {
	if !safeAdminUserRE.MatchString(u) {
		return fmt.Errorf("invalid admin user %q (allowed: lowercase [a-z_][a-z0-9_-]*)", u)
	}
	return nil
}

func validateSafeArg(label, val string) error {
	if strings.ContainsAny(val, " \t\r\n;&|`$<>'\"") {
		return fmt.Errorf("invalid %s %q: disallowed whitespace or shell characters", label, val)
	}
	return nil
}

func parseDotenvFile(path string) (map[string]string, error) {
	vals := make(map[string]string)
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return vals, nil
		}
		return nil, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		trimmed = strings.TrimPrefix(trimmed, "export ")
		k, v, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		if key == "" {
			continue
		}
		val := strings.TrimSpace(v)
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		vals[key] = val
	}
	return vals, nil
}

func validateTemplateValue(name, val string) error {
	if val == "" {
		return fmt.Errorf("%s cannot be empty", name)
	}
	if strings.Contains(val, "${") {
		return fmt.Errorf("%s cannot contain unexpanded placeholder ${", name)
	}
	for _, r := range val {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%s contains invalid control character", name)
		}
	}
	return nil
}

func atomicWriteFile(dest string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp %s: %w", dest, err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dest); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// RenderHubHeadscaleConfig materializes hub/headscale/config.yaml from config.yaml.tmpl and hub/.env.
func RenderHubHeadscaleConfig(repoDir string) (string, error) {
	tmplPath := filepath.Join(repoDir, "hub", "headscale", "config.yaml.tmpl")
	rawTmpl, err := os.ReadFile(tmplPath)
	if err != nil {
		return "", fmt.Errorf("read headscale template %s: %w", tmplPath, err)
	}

	envFileVals, err := parseDotenvFile(filepath.Join(repoDir, "hub", ".env"))
	if err != nil {
		return "", fmt.Errorf("read hub/.env: %w", err)
	}
	lookup := func(key, fallback string) string {
		if v := strings.TrimSpace(envFileVals[key]); v != "" {
			return v
		}
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
		return fallback
	}

	domain := lookup("DOMAIN", "example.com")
	internalDomain := lookup("INTERNAL_DOMAIN", "internal."+domain)
	hubTailnetIP := lookup("HUB_TAILNET_IP", "127.0.0.1")
	productsTailnetIP := lookup("PRODUCTS_TAILNET_IP", lookup("SPOKE_TAILNET_IP", "127.0.0.1")) // former name

	for name, val := range map[string]string{
		"DOMAIN":              domain,
		"INTERNAL_DOMAIN":     internalDomain,
		"HUB_TAILNET_IP":      hubTailnetIP,
		"PRODUCTS_TAILNET_IP": productsTailnetIP,
	} {
		if err := validateTemplateValue(name, val); err != nil {
			return "", err
		}
	}

	repl := strings.NewReplacer(
		"${DOMAIN}", domain,
		"${INTERNAL_DOMAIN}", internalDomain,
		"${HUB_TAILNET_IP}", hubTailnetIP,
		"${PRODUCTS_TAILNET_IP}", productsTailnetIP,
	)
	rendered := repl.Replace(string(rawTmpl))
	if strings.Contains(rendered, "${") {
		return "", fmt.Errorf("unexpanded variable placeholder left in rendered %s", tmplPath)
	}

	dest := filepath.Join(repoDir, "hub", "headscale", "config.yaml")
	if err := atomicWriteFile(dest, []byte(rendered), 0o644); err != nil {
		return "", fmt.Errorf("write %s: %w", dest, err)
	}
	return dest, nil
}
