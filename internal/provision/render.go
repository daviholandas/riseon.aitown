package provision

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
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

func validateRepoURL(repoURL string) error {
	if err := validateSafeArg("gitops-repo", repoURL); err != nil {
		return err
	}
	switch {
	case strings.HasPrefix(repoURL, "https://"), strings.HasPrefix(repoURL, "ssh://"):
		u, err := url.Parse(repoURL)
		if err != nil || u.Hostname() == "" || u.User != nil {
			return fmt.Errorf("invalid gitops-repo %q (must be credential-free https:// or ssh:// URL)", repoURL)
		}
		return nil
	case strings.HasPrefix(repoURL, "git@"):
		rest := strings.TrimPrefix(repoURL, "git@")
		host, path, ok := strings.Cut(rest, ":")
		if !ok || host == "" || path == "" || strings.Contains(rest, "@") || strings.Contains(host, "/") {
			return fmt.Errorf("invalid gitops-repo %q (expected git@host:path)", repoURL)
		}
		return nil
	default:
		return fmt.Errorf("invalid gitops-repo %q (must start with https://, ssh://, or git@)", repoURL)
	}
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
	spokeTailnetIP := lookup("SPOKE_TAILNET_IP", "127.0.0.1")

	for name, val := range map[string]string{
		"DOMAIN":           domain,
		"INTERNAL_DOMAIN":  internalDomain,
		"HUB_TAILNET_IP":   hubTailnetIP,
		"SPOKE_TAILNET_IP": spokeTailnetIP,
	} {
		if err := validateTemplateValue(name, val); err != nil {
			return "", err
		}
	}

	repl := strings.NewReplacer(
		"${DOMAIN}", domain,
		"${INTERNAL_DOMAIN}", internalDomain,
		"${HUB_TAILNET_IP}", hubTailnetIP,
		"${SPOKE_TAILNET_IP}", spokeTailnetIP,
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

// GitOpsRenderOptions configures non-personal Spoke GitOps manifest rendering for private overlays.
type GitOpsRenderOptions struct {
	RepoDir        string
	OutDir         string
	Domain         string
	InternalDomain string
	RepoURL        string
	TargetRevision string
	Cloudflared    bool // run the Cloudflare Tunnel (the source tree keeps it at zero replicas)
}

// The only manifest the Cloudflare Tunnel opt-in rewrites. The marker on the enabled line lets a later publish
// recognise the choice made before.
const (
	cloudflaredManifest = "spoke/clusters/main/platform/cloudflare-tunnel/deployment.yaml"
	cloudflaredOff      = "\n  replicas: 0\n"
	cloudflaredOn       = "\n  replicas: 1 # aitown gitops publish --cloudflared\n"
)

// GitOpsRenderReport summarizes rendered Spoke GitOps manifests written to OutDir.
type GitOpsRenderReport struct {
	OutDir         string   `json:"out_dir"`
	Domain         string   `json:"domain"`
	InternalDomain string   `json:"internal_domain"`
	RepoURL        string   `json:"repo_url,omitempty"`
	TargetRevision string   `json:"target_revision"`
	Cloudflared    bool     `json:"cloudflared"`
	FilesWritten   []string `json:"files_written"`
}

// repoPinnedManifests embed this GitOps repository's URL and branch and must follow a private overlay: the root
// Application and `bootstrap` project, the AppProjects (exact `sourceRepos`), the Git-sourced platform Applications
// (policies, platform-config, admission policy) and the product ApplicationSets (git directory generators).
var repoPinnedManifests = map[string]bool{
	"root-application.yaml": true, "applicationsets.yaml": true, "projects.yaml": true,
	"policies.yaml": true, "platform-config.yaml": true, "kyverno.yaml": true,
}

func isRepoPinnedManifest(base string) bool { return repoPinnedManifests[base] }

// defaultGitOpsRepoURL is the public GitOps repository the manifests in git point at.
const defaultGitOpsRepoURL = "https://github.com/daviholandas/riseon.aitown.git"

func rewriteRootApplicationYAML(raw []byte, repoURL, branch string) []byte {
	out := string(raw)
	if repoURL != "" {
		// Covers `repoURL:` fields and AppProject `sourceRepos` list entries alike.
		out = strings.ReplaceAll(out, defaultGitOpsRepoURL, repoURL)
	}
	if branch != "" {
		out = strings.ReplaceAll(out, "targetRevision: main", "targetRevision: "+branch)
		// ApplicationSet git generators pin the same branch with `revision:`.
		out = strings.ReplaceAll(out, "revision: main", "revision: "+branch)
	}
	return []byte(out)
}

// RenderRootApplicationYAML returns spoke/clusters/main/root-application.yaml with optional repoURL/branch overrides.
func RenderRootApplicationYAML(repoDir, repoURL, branch string) ([]byte, error) {
	urlTrim := strings.TrimSpace(repoURL)
	if urlTrim != "" {
		if err := validateRepoURL(urlTrim); err != nil {
			return nil, err
		}
	}
	revTrim := strings.TrimSpace(branch)
	if revTrim != "" {
		if err := validateSafeArg("gitops-branch", revTrim); err != nil {
			return nil, err
		}
	}
	rootApp := filepath.Join(repoDir, "spoke", "clusters", "main", "root-application.yaml")
	raw, err := os.ReadFile(rootApp)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", rootApp, err)
	}
	return rewriteRootApplicationYAML(raw, urlTrim, revTrim), nil
}

// RenderSpokeGitOps renders spoke/policies, spoke/admission and spoke/clusters/main into an isolated OutDir with custom domains.
func RenderSpokeGitOps(opts GitOpsRenderOptions) (GitOpsRenderReport, error) {
	domain := strings.ToLower(strings.TrimSpace(opts.Domain))
	if !dnsHostnameRE.MatchString(domain) {
		return GitOpsRenderReport{}, fmt.Errorf("invalid domain %q", opts.Domain)
	}
	internalDomain := strings.ToLower(strings.TrimSpace(opts.InternalDomain))
	if internalDomain == "" {
		internalDomain = "internal." + domain
	}
	if !dnsHostnameRE.MatchString(internalDomain) {
		return GitOpsRenderReport{}, fmt.Errorf("invalid internal-domain %q", opts.InternalDomain)
	}

	outDir := strings.TrimSpace(opts.OutDir)
	if outDir == "" {
		return GitOpsRenderReport{}, fmt.Errorf("--out directory is required")
	}
	repoAbs, err := filepath.Abs(opts.RepoDir)
	if err != nil {
		return GitOpsRenderReport{}, fmt.Errorf("resolve repo dir: %w", err)
	}
	outAbs, err := filepath.Abs(outDir)
	if err != nil {
		return GitOpsRenderReport{}, fmt.Errorf("resolve out dir: %w", err)
	}
	if filepath.Clean(repoAbs) == filepath.Clean(outAbs) {
		return GitOpsRenderReport{}, fmt.Errorf("refusing to render GitOps manifests in-place over %s", repoAbs)
	}

	repoURL := strings.TrimSpace(opts.RepoURL)
	if repoURL != "" {
		if err := validateRepoURL(repoURL); err != nil {
			return GitOpsRenderReport{}, err
		}
	}
	rev := strings.TrimSpace(opts.TargetRevision)
	if rev == "" {
		rev = "main"
	}
	if err := validateSafeArg("target-revision", rev); err != nil {
		return GitOpsRenderReport{}, err
	}

	repl := strings.NewReplacer(
		"internal.example.com", internalDomain,
		"example.com", domain,
	)

	var written []string
	tunnelEnabled := false
	copyTree := func(relRoot string, rewriteYAML bool) error {
		srcRoot := filepath.Join(repoAbs, relRoot)
		return filepath.WalkDir(srcRoot, func(srcPath string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			relFromSrc, err := filepath.Rel(srcRoot, srcPath)
			if err != nil {
				return err
			}
			relFromRepo := filepath.ToSlash(filepath.Join(relRoot, relFromSrc))
			destPath := filepath.Join(outAbs, relFromRepo)
			if d.IsDir() {
				return os.MkdirAll(destPath, 0o755)
			}
			raw, err := os.ReadFile(srcPath)
			if err != nil {
				return err
			}
			ext := strings.ToLower(filepath.Ext(srcPath))
			if rewriteYAML && (ext == ".yaml" || ext == ".yml") {
				raw = []byte(repl.Replace(string(raw)))
				if isRepoPinnedManifest(filepath.Base(srcPath)) {
					raw = rewriteRootApplicationYAML(raw, repoURL, rev)
				}
				if opts.Cloudflared && relFromRepo == cloudflaredManifest && strings.Contains(string(raw), cloudflaredOff) {
					raw = []byte(strings.Replace(string(raw), cloudflaredOff, cloudflaredOn, 1))
					tunnelEnabled = true
				}
			}
			if err := atomicWriteFile(destPath, raw, 0o644); err != nil {
				return err
			}
			written = append(written, relFromRepo)
			return nil
		})
	}

	if err := copyTree(filepath.Join("spoke", "policies"), false); err != nil {
		return GitOpsRenderReport{}, fmt.Errorf("render spoke/policies: %w", err)
	}
	// Admission policy: carries the in-cluster registry host, so it follows the domain rewrite too.
	if _, statErr := os.Stat(filepath.Join(repoAbs, "spoke", "admission")); statErr == nil {
		if err := copyTree(filepath.Join("spoke", "admission"), true); err != nil {
			return GitOpsRenderReport{}, fmt.Errorf("render spoke/admission: %w", err)
		}
	}
	if err := copyTree(filepath.Join("spoke", "clusters", "main"), true); err != nil {
		return GitOpsRenderReport{}, fmt.Errorf("render spoke/clusters/main: %w", err)
	}

	if opts.Cloudflared && !tunnelEnabled {
		return GitOpsRenderReport{}, fmt.Errorf("cannot enable cloudflared: %s with `replicas: 0` not found", cloudflaredManifest)
	}

	sort.Strings(written)
	return GitOpsRenderReport{
		OutDir:         outAbs,
		Domain:         domain,
		InternalDomain: internalDomain,
		RepoURL:        repoURL,
		TargetRevision: rev,
		Cloudflared:    tunnelEnabled,
		FilesWritten:   written,
	}, nil
}
