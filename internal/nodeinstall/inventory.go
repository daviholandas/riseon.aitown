// Package nodeinstall implements one-command installation, update, secret setup,
// and verification for Bright and Handover servers (issue #149).
package nodeinstall

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	ServerBright   = "bright"
	ServerHandover = "handover"

	DefaultBrightCPUs      = 4
	DefaultBrightMemoryMB  = 15000
	DefaultHandoverCPUs    = 2
	DefaultHandoverMemory  = 7000
	DefaultBrightTailnetIP = "100.64.0.1"
	DefaultHeadscaleUser   = "aitown"
	DefaultSSHUser         = "ops"
)

var (
	domainRE      = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)
	commitSHARE   = regexp.MustCompile(`^[0-9a-f]{40}$`)
	digestRE      = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	repoRE        = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	prefixRE      = regexp.MustCompile(`^[a-z0-9.-]+(:[0-9]+)?(/[a-z0-9]+([._-]+[a-z0-9]+)*)+$`)
	ghLoginRE     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)
	ghBotRE       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}\[bot\]$`)
	watchdogURLRE = regexp.MustCompile(`^https://[a-zA-Z0-9.-]+/v1/heartbeat$`)
	tailnetRange  = netip.MustParsePrefix("100.64.0.0/10")

	BrightFactoryImages = []string{
		"hermes",
		"dispatcher",
		"sandbox-broker",
		"sandbox-egress-proxy",
		"sandbox-base",
		"credential-gateway",
	}
	// BrightAgentImages are the agent images of .github/workflows/bright-images.yml. They are resolved and required
	// only when bright_agents_enabled is true: an installation without agents needs none of their digests, and
	// agy only when bright_agy_enabled is true (CI builds it either way).
	BrightAgentImages = []string{
		"agent-runtime",
		"agent-claude",
		"agent-codex",
		"agent-omp",
		"agent-agy",
	}
)

// Problem describes one actionable preflight failure.
type Problem struct {
	Check   string `json:"check"`
	Message string `json:"message"`
	Fix     string `json:"fix"`
}

func (p Problem) String() string {
	return fmt.Sprintf("[%s] %s\n  How to fix: %s", p.Check, p.Message, p.Fix)
}

// ValidateServerName checks that server is "bright" or "handover".
func ValidateServerName(server string) error {
	switch server {
	case ServerBright, ServerHandover:
		return nil
	default:
		return fmt.Errorf("unknown server %q (expected %q or %q)", server, ServerBright, ServerHandover)
	}
}

// DefaultConfigDir returns ~/.config/aitown/<server>.
func DefaultConfigDir(server string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".config", "aitown", server), nil
}

// Paths returns the two private file paths for a server directory.
func Paths(configDir string) (inventoryPath, secretsPath string) {
	return filepath.Join(configDir, "inventory.yml"), filepath.Join(configDir, "secrets.enc.yml")
}

// Inventory holds the host variables extracted from a server's inventory.yml.
type Inventory struct {
	Server   string
	Path     string
	HostName string // Ansible inventory hostname (e.g. bright-node)
	Vars     map[string]any
}

func (i *Inventory) String(key string) string {
	if i == nil || i.Vars == nil {
		return ""
	}
	v, ok := i.Vars[key]
	if !ok || v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	default:
		return strings.TrimSpace(fmt.Sprint(t))
	}
}

func (i *Inventory) Bool(key string) bool {
	if i == nil || i.Vars == nil {
		return false
	}
	v, ok := i.Vars[key]
	if !ok || v == nil {
		return false
	}
	switch t := v.(type) {
	case bool:
		return t
	case string:
		s := strings.ToLower(strings.TrimSpace(t))
		return s == "true" || s == "yes" || s == "1"
	default:
		return false
	}
}

func (i *Inventory) Int(key string, fallback int) int {
	if i == nil || i.Vars == nil {
		return fallback
	}
	v, ok := i.Vars[key]
	if !ok || v == nil {
		return fallback
	}
	switch t := v.(type) {
	case int:
		return t
	case int64:
		return int(t)
	case float64:
		return int(t)
	case string:
		var n int
		if _, err := fmt.Sscanf(strings.TrimSpace(t), "%d", &n); err == nil {
			return n
		}
		return fallback
	default:
		return fallback
	}
}

func (i *Inventory) Map(key string) map[string]any {
	if i == nil || i.Vars == nil {
		return nil
	}
	v, ok := i.Vars[key]
	if !ok || v == nil {
		return nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	return m
}

func (i *Inventory) StringMap(key string) map[string]string {
	m := i.Map(key)
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if v == nil {
			continue
		}
		out[k] = strings.TrimSpace(fmt.Sprint(v))
	}
	return out
}

func (i *Inventory) ExpectedCPUs() int {
	def := DefaultBrightCPUs
	if i.Server == ServerHandover {
		def = DefaultHandoverCPUs
	}
	return i.Int("expected_cpus", def)
}

func (i *Inventory) ExpectedMemoryMB() int {
	def := DefaultBrightMemoryMB
	if i.Server == ServerHandover {
		def = DefaultHandoverMemory
	}
	return i.Int("expected_memory_mb", def)
}

func (i *Inventory) PublicIP() string {
	if i == nil {
		return ""
	}
	if i.Server == ServerBright {
		return i.String("bright_public_ip")
	}
	if p := i.String("handover_public_ip"); p != "" {
		return p
	}
	h := i.String("ansible_host")
	if addr, err := netip.ParseAddr(h); err == nil && !tailnetRange.Contains(addr) {
		return h
	}
	return ""
}

func (i *Inventory) HeadscaleURL() string {
	if i.Server == ServerBright {
		d := i.String("domain")
		if d == "" {
			return ""
		}
		return "https://headscale." + d
	}
	return i.String("headscale_url")
}

func (i *Inventory) HeadscaleHost() string {
	if i.Server == ServerBright {
		d := i.String("domain")
		if d == "" {
			return ""
		}
		return "headscale." + d
	}
	u := i.String("headscale_url")
	u = strings.TrimPrefix(u, "https://")
	u = strings.TrimPrefix(u, "http://")
	host, _, _ := strings.Cut(u, "/")
	host, _, _ = strings.Cut(host, ":")
	return strings.TrimSpace(host)
}

// LoadInventory reads inventory.yml and extracts the host variables for server.
func LoadInventory(server, path string) (*Inventory, error) {
	if err := ValidateServerName(server); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var root struct {
		All struct {
			Children map[string]struct {
				Hosts map[string]map[string]any `yaml:"hosts"`
			} `yaml:"children"`
		} `yaml:"all"`
	}
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	group, ok := root.All.Children[server]
	if !ok || len(group.Hosts) == 0 {
		return nil, fmt.Errorf("%s has no host under all.children.%s.hosts", path, server)
	}
	if len(group.Hosts) > 1 {
		return nil, fmt.Errorf("%s has %d hosts under all.children.%s.hosts; expected exactly 1", path, len(group.Hosts), server)
	}
	for hostName, vars := range group.Hosts {
		if vars == nil {
			vars = map[string]any{}
		}
		return &Inventory{
			Server:   server,
			Path:     path,
			HostName: hostName,
			Vars:     vars,
		}, nil
	}
	return nil, fmt.Errorf("%s has no host entry", path)
}

// ValidateInventory checks every required inventory field and returns all problems at once.
func ValidateInventory(server string, inv *Inventory) []Problem {
	var probs []Problem
	add := func(check, msg, fix string) {
		probs = append(probs, Problem{Check: check, Message: msg, Fix: fix})
	}
	if inv == nil {
		add("inventory", "inventory is missing", fmt.Sprintf("copy nodes/%s/ansible/inventory.example.yml to ~/.config/aitown/%s/inventory.yml and fill it in", server, server))
		return probs
	}

	host := inv.String("ansible_host")
	if host == "" {
		add("inventory.ansible_host", "ansible_host is empty", "set ansible_host to the server's public IPv4 address")
	}

	switch server {
	case ServerBright:
		if pub := inv.String("bright_public_ip"); pub == "" {
			add("inventory.bright_public_ip", "bright_public_ip is empty", "set bright_public_ip to the server's public IPv4 address")
		} else if addr, err := netip.ParseAddr(pub); err != nil || !addr.Is4() {
			add("inventory.bright_public_ip", fmt.Sprintf("bright_public_ip %q is not a valid IPv4 address", pub), "set bright_public_ip to a valid IPv4 address")
		}
		dom := inv.String("domain")
		if !domainRE.MatchString(strings.ToLower(dom)) {
			add("inventory.domain", fmt.Sprintf("domain %q is missing or invalid", dom), "set domain to your base domain (Headscale answers on headscale.<domain>)")
		}
		idom := inv.String("internal_domain")
		if !domainRE.MatchString(strings.ToLower(idom)) {
			add("inventory.internal_domain", fmt.Sprintf("internal_domain %q is missing or invalid", idom), "set internal_domain (for example internal.yourdomain.com)")
		}
		btip := inv.String("bright_tailnet_ip")
		if btip == "" {
			add("inventory.bright_tailnet_ip", "bright_tailnet_ip is empty", "set bright_tailnet_ip to 100.64.0.1")
		} else if addr, err := netip.ParseAddr(btip); err != nil || !tailnetRange.Contains(addr) {
			add("inventory.bright_tailnet_ip", fmt.Sprintf("bright_tailnet_ip %q is not inside 100.64.0.0/10", btip), "set bright_tailnet_ip to 100.64.0.1")
		}
		// handover_tailnet_ip may be empty on a NEW bright; validate only when set.
		if htip := inv.String("handover_tailnet_ip"); htip != "" {
			if addr, err := netip.ParseAddr(htip); err != nil || !tailnetRange.Contains(addr) {
				add("inventory.handover_tailnet_ip", fmt.Sprintf("handover_tailnet_ip %q is not inside 100.64.0.0/10", htip), "leave handover_tailnet_ip empty for a new bright, or set it to a valid tailnet IPv4 address")
			}
		}
		if inv.Bool("bright_agy_approved") && !inv.Bool("bright_agy_enabled") {
			add("inventory.bright_agy_approved", "bright_agy_approved is true without bright_agy_enabled", "set bright_agy_enabled: true too, or clear bright_agy_approved")
		}
		if inv.Bool("bright_agy_enabled") && !inv.Bool("bright_agents_enabled") {
			add("inventory.bright_agy_enabled", "bright_agy_enabled is true without bright_agents_enabled", "set bright_agents_enabled: true too, or clear bright_agy_enabled")
		}
		if inv.Bool("bright_factory_enabled") {
			if p := inv.String("bright_image_prefix"); !prefixRE.MatchString(p) {
				add("inventory.bright_image_prefix", fmt.Sprintf("bright_image_prefix %q is missing or invalid", p), "set bright_image_prefix (for example ghcr.io/your-org)")
			}
			if r := inv.String("bright_image_repository"); !repoRE.MatchString(r) {
				add("inventory.bright_image_repository", fmt.Sprintf("bright_image_repository %q is missing or invalid", r), "set bright_image_repository to <owner>/<repo>")
			}
			if k := inv.String("bright_image_public_key"); !strings.Contains(k, "-----BEGIN PUBLIC KEY-----") {
				add("inventory.bright_image_public_key", "bright_image_public_key is missing or not a PEM public key", "paste the trusted Cosign public key PEM as a YAML block scalar")
			}
			if rev := inv.String("bright_image_revision"); rev != "" && !commitSHARE.MatchString(rev) {
				add("inventory.bright_image_revision", fmt.Sprintf("bright_image_revision %q is not a full 40-hex commit SHA", rev), "leave bright_image_revision empty to resolve the latest main build, or set a 40-hex commit SHA")
			}
			dc := inv.Map("bright_dispatcher_config")
			owner := ""
			appBot := ""
			if dc != nil {
				if v, ok := dc["owner"]; ok && v != nil {
					owner = strings.TrimSpace(fmt.Sprint(v))
				}
				if v, ok := dc["app_bot"]; ok && v != nil {
					appBot = strings.TrimSpace(fmt.Sprint(v))
				}
			}
			if !ghLoginRE.MatchString(owner) {
				add("inventory.bright_dispatcher_config.owner", "bright_dispatcher_config.owner is missing or invalid", "set bright_dispatcher_config.owner to your GitHub login")
			}
			if !ghBotRE.MatchString(appBot) {
				add("inventory.bright_dispatcher_config.app_bot", "bright_dispatcher_config.app_bot is missing or invalid", "set bright_dispatcher_config.app_bot to '<app-slug>[bot]'")
			}
			// Note: bright_dispatcher_config.projects may be empty ([]).
		}
		if arch := inv.String("headscale_state_archive"); arch != "" {
			if sha := inv.String("headscale_state_sha256"); len(sha) != 64 {
				add("inventory.headscale_state_sha256", "headscale_state_archive is set without a 64-hex headscale_state_sha256", "set headscale_state_sha256 to the SHA256 checksum of the archive, or clear headscale_state_archive for a new tailnet")
			}
		}

		if inv.Bool("bright_watchdog_enabled") {
			if ep := inv.String("bright_watchdog_endpoint"); !watchdogURLRE.MatchString(ep) {
				add("inventory.bright_watchdog_endpoint", fmt.Sprintf("bright_watchdog_endpoint %q is missing or invalid", ep), "set bright_watchdog_endpoint to https://<worker-host>/v1/heartbeat (see docs/v2/external-resources.md)")
			}
		}

	case ServerHandover:
		if pub := inv.String("handover_public_ip"); pub == "" {
			add("inventory.handover_public_ip", "handover_public_ip is empty", "set handover_public_ip to the server's public IPv4 address")
		} else if addr, err := netip.ParseAddr(pub); err != nil || !addr.Is4() {
			add("inventory.handover_public_ip", fmt.Sprintf("handover_public_ip %q is not a valid IPv4 address", pub), "set handover_public_ip to a valid IPv4 address")
		}
		btip := inv.String("bright_tailnet_ip")
		if btip == "" {
			add("inventory.bright_tailnet_ip", "bright_tailnet_ip is empty", "set bright_tailnet_ip to the bright node's tailnet IPv4 (100.64.0.1)")
		} else if addr, err := netip.ParseAddr(btip); err != nil || !tailnetRange.Contains(addr) {
			add("inventory.bright_tailnet_ip", fmt.Sprintf("bright_tailnet_ip %q is not inside 100.64.0.0/10", btip), "set bright_tailnet_ip to 100.64.0.1")
		}
		hsURL := inv.String("headscale_url")
		if !strings.HasPrefix(hsURL, "https://") && !strings.HasPrefix(hsURL, "http://") {
			add("inventory.headscale_url", fmt.Sprintf("headscale_url %q is missing or invalid", hsURL), "set headscale_url to https://headscale.<domain>")
		}
		if repo := inv.String("deploy_repo_url"); repo == "" {
			add("inventory.deploy_repo_url", "deploy_repo_url is empty", "set deploy_repo_url to the Git URL of the deploy repository")
		}
		if inv.Bool("handover_watchdog_enabled") {
			if ep := inv.String("handover_watchdog_endpoint"); !watchdogURLRE.MatchString(ep) {
				add("inventory.handover_watchdog_endpoint", fmt.Sprintf("handover_watchdog_endpoint %q is missing or invalid", ep), "set handover_watchdog_endpoint to https://<worker-host>/v1/heartbeat (see docs/v2/external-resources.md)")
			}
		}
	}
	return probs
}

// HasValidDigests returns true when bright_image_revision is a 40-hex SHA and all 6 digests are valid sha256 values
// (plus the agent digests of the enabled CLIs when bright_agents_enabled is true).
func (i *Inventory) HasValidDigests() bool {
	if !commitSHARE.MatchString(i.String("bright_image_revision")) {
		return false
	}
	digests := i.StringMap("bright_image_digests")
	for _, img := range i.imageList() {
		d := digests[img]
		if !digestRE.MatchString(d) || d == "sha256:"+strings.Repeat("0", 64) {
			return false
		}
	}
	return true
}

// imageList is the images an installation of this inventory needs: the factory images, plus the agent images
// when bright_agents_enabled is true. CI builds all five agent images, but agy is installed only when
// bright_agy_enabled is true: without it its digest is not required.
func (i *Inventory) imageList() []string {
	if !i.Bool("bright_agents_enabled") {
		return BrightFactoryImages
	}
	images := append(append([]string{}, BrightFactoryImages...), BrightAgentImages...)
	if !i.Bool("bright_agy_enabled") {
		images = slices.DeleteFunc(images, func(image string) bool { return image == "agent-agy" })
	}
	return images
}

// UpdateInventoryLines updates only the specified scalar values in inventory.yml while preserving all comments,
// blank lines and formatting. It writes atomically with mode 0600 and saves the previous file to backupPath (if non-empty).
//
// Each entry in topUpdates replaces a single `key: <value>` line (matching its indentation).
// Each entry in digestUpdates replaces or inserts `<imgName>: <sha256:...>` inside `bright_image_digests:`.
func UpdateInventoryLines(path, backupTag string, topUpdates map[string]string, digestUpdates map[string]string) error {
	orig, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	lines := strings.Split(string(orig), "\n")
	updated := make(map[string]bool, len(topUpdates))
	updatedDigests := make(map[string]bool, len(digestUpdates))

	digestLineIdx := -1
	digestIndent := -1
	digestChildIndent := ""
	inDigests := false
	digestEndIdx := -1

	leadingSpaces := func(s string) int {
		return len(s) - len(strings.TrimLeft(s, " "))
	}

	for idx, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := leadingSpaces(line)

		if inDigests {
			if indent <= digestIndent {
				inDigests = false
				digestEndIdx = idx
			} else {
				if digestChildIndent == "" {
					digestChildIndent = strings.Repeat(" ", indent)
				}
				for img, newVal := range digestUpdates {
					prefix := img + ":"
					if strings.HasPrefix(trimmed, prefix) {
						comment := inlineComment(line)
						lines[idx] = fmt.Sprintf("%s%s: %s%s", strings.Repeat(" ", indent), img, newVal, comment)
						updatedDigests[img] = true
						break
					}
				}
				continue
			}
		}

		for key, newVal := range topUpdates {
			prefix := key + ":"
			if strings.HasPrefix(trimmed, prefix) {
				comment := inlineComment(line)
				formatted := formatYAMLScalar(newVal)
				lines[idx] = fmt.Sprintf("%s%s: %s%s", strings.Repeat(" ", indent), key, formatted, comment)
				updated[key] = true
			}
		}

		if len(digestUpdates) > 0 && strings.HasPrefix(trimmed, "bright_image_digests:") {
			digestLineIdx = idx
			digestIndent = indent
			inDigests = true
			// If it was `bright_image_digests: {}`, clear the inline `{}` so children can follow.
			rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "bright_image_digests:"))
			if rest == "{}" {
				lines[idx] = strings.Repeat(" ", indent) + "bright_image_digests:"
			} else if commentIdx := strings.Index(rest, "#"); commentIdx >= 0 && strings.TrimSpace(rest[:commentIdx]) == "{}" {
				lines[idx] = strings.Repeat(" ", indent) + "bright_image_digests: " + rest[commentIdx:]
			}
		}
	}
	if inDigests {
		digestEndIdx = len(lines)
	}

	// Verify every requested top-level key was found.
	for key := range topUpdates {
		if !updated[key] {
			return fmt.Errorf("key %q not found in %s; refusing to rewrite file structure", key, path)
		}
	}

	// Insert any missing digest entries inside bright_image_digests:
	if len(digestUpdates) > 0 {
		if digestLineIdx < 0 {
			return fmt.Errorf("key %q not found in %s; refusing to rewrite file structure", "bright_image_digests", path)
		}
		if digestChildIndent == "" {
			digestChildIndent = strings.Repeat(" ", digestIndent+2)
		}
		var insert []string
		// Factory images first, then the agent images: the same order as before, plus the agent entries when the
		// installation enables them.
		for _, img := range append(append([]string{}, BrightFactoryImages...), BrightAgentImages...) {
			if val, ok := digestUpdates[img]; ok && !updatedDigests[img] {
				insert = append(insert, fmt.Sprintf("%s%s: %s", digestChildIndent, img, val))
			}
		}
		if len(insert) > 0 {
			before := append([]string(nil), lines[:digestEndIdx]...)
			after := append([]string(nil), lines[digestEndIdx:]...)
			lines = append(append(before, insert...), after...)
		}
	}

	newData := []byte(strings.Join(lines, "\n"))
	if string(newData) == string(orig) {
		return nil
	}

	// Save backup of previous file before atomic replacement.
	if backupTag != "" {
		backupPath := fmt.Sprintf("%s.before-%s", path, backupTag)
		if err := atomicWrite0600(backupPath, orig); err != nil {
			return fmt.Errorf("write backup %s: %w", backupPath, err)
		}
	}
	return atomicWrite0600(path, newData)
}

func inlineComment(line string) string {
	inSingle, inDouble := false, false
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '\'':
			if !inDouble {
				inSingle = !inSingle
			}
		case '"':
			if !inSingle {
				inDouble = !inDouble
			}
		case '#':
			if !inSingle && !inDouble && i > 0 && (line[i-1] == ' ' || line[i-1] == '\t') {
				// Preserve the whitespace immediately before '#'.
				start := i
				for start > 0 && (line[start-1] == ' ' || line[start-1] == '\t') {
					start--
				}
				return line[start:]
			}
		}
	}
	return ""
}

func formatYAMLScalar(val string) string {
	if val == "" {
		return `""`
	}
	return val
}

func atomicWrite0600(dest string, data []byte) error {
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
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
