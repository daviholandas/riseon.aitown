package provision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// GitOpsPublishOptions configures rendering and pushing the private Spoke GitOps overlay outside the source repo.
type GitOpsPublishOptions struct {
	RepoDir        string
	Domain         string
	InternalDomain string
	RepoURL        string
	Branch         string
	CreatePrivate  bool
	DryRun         bool
	Cloudflared    *bool // nil keeps what the published overlay has (disabled for a new overlay)
	RunLocal       LocalRunner
}

// GitOpsPublishReport summarizes a `gitops publish` run without exposing credentials.
type GitOpsPublishReport struct {
	RepoURL        string `json:"repo_url"`
	Branch         string `json:"branch"`
	Domain         string `json:"domain"`
	InternalDomain string `json:"internal_domain"`
	CreatedRepo    bool   `json:"created_repo,omitempty"`
	Cloudflared    bool   `json:"cloudflared"`
	FilesCount     int    `json:"files_count"`
	Commit         string `json:"commit,omitempty"`
	Status         string `json:"status"` // dry-run | published | unchanged
}

func githubSlugFromURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Hostname(), "github.com") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("--create-private requires an https://github.com/<owner>/<repo> URL")
	}
	trimmed := strings.Trim(u.Path, "/")
	parts := strings.Split(trimmed, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", errors.New("--create-private requires an https://github.com/<owner>/<repo> URL")
	}
	repo := strings.TrimSuffix(parts[1], ".git")
	if repo == "" || strings.ContainsAny(parts[0]+repo, " \t\r\n;") {
		return "", errors.New("invalid GitHub repository slug")
	}
	return parts[0] + "/" + repo, nil
}

func verifyPublishedTree(workDir string, files []string) error {
	for _, rel := range files {
		full := filepath.Join(workDir, filepath.FromSlash(rel))
		raw, err := os.ReadFile(full)
		if err != nil {
			return fmt.Errorf("verify rendered file %s: %w", rel, err)
		}
		text := string(raw)
		if strings.Contains(text, "AGE-SECRET-KEY-") || strings.Contains(text, "-----BEGIN ") || strings.Contains(text, "ENC[AES256_GCM,") {
			return fmt.Errorf("refusing to publish encrypted or private key material in %s", rel)
		}
		ext := strings.ToLower(filepath.Ext(rel))
		if ext == ".yaml" || ext == ".yml" {
			if strings.Contains(strings.ToLower(text), "example.com") {
				return fmt.Errorf("placeholder domain example.com left in rendered manifest %s", rel)
			}
		}
	}
	return nil
}

func preservePrivateProducts(workDir, preserveDir string) ([]string, error) {
	productsDir := filepath.Join(workDir, "spoke", "clusters", "main", "products")
	entries, err := os.ReadDir(productsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read existing products directory: %w", err)
	}
	var preserved []string
	for _, entry := range entries {
		name := entry.Name()
		if name == "_template" || name == "applicationsets.yaml" {
			continue
		}
		src := filepath.Join(productsDir, name)
		dst := filepath.Join(preserveDir, name)
		if err := copyPathVerifyClean(src, dst, filepath.ToSlash(filepath.Join("spoke", "clusters", "main", "products", name))); err != nil {
			return nil, err
		}
		preserved = append(preserved, name)
	}
	return preserved, nil
}

func restorePrivateProducts(preserveDir, workDir string, preserved []string) error {
	if len(preserved) == 0 {
		return nil
	}
	productsDir := filepath.Join(workDir, "spoke", "clusters", "main", "products")
	if err := os.MkdirAll(productsDir, 0o755); err != nil {
		return fmt.Errorf("ensure products directory: %w", err)
	}
	for _, name := range preserved {
		src := filepath.Join(preserveDir, name)
		dst := filepath.Join(productsDir, name)
		if err := copyPathVerifyClean(src, dst, filepath.ToSlash(filepath.Join("spoke", "clusters", "main", "products", name))); err != nil {
			return err
		}
	}
	return nil
}

func copyPathVerifyClean(src, dst, rel string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if info.IsDir() {
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := copyPathVerifyClean(filepath.Join(src, entry.Name()), filepath.Join(dst, entry.Name()), rel+"/"+entry.Name()); err != nil {
				return err
			}
		}
		return nil
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("refusing to preserve non-regular entry %s", rel)
	}
	raw, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	text := string(raw)
	if strings.Contains(text, "AGE-SECRET-KEY-") || strings.Contains(text, "-----BEGIN ") || strings.Contains(text, "ENC[AES256_GCM,") {
		return fmt.Errorf("refusing to preserve encrypted or private key material in %s", rel)
	}
	return atomicWriteFile(dst, raw, info.Mode().Perm())
}

// PublishSpokeGitOps renders spoke policies/admission/clusters into an isolated temporary checkout and pushes
// the result to the private GitOps repository without modifying the local riseon.aitown tree.
func PublishSpokeGitOps(ctx context.Context, opts GitOpsPublishOptions) (GitOpsPublishReport, error) {
	if err := ctx.Err(); err != nil {
		return GitOpsPublishReport{}, err
	}
	repoURL := strings.TrimSpace(opts.RepoURL)
	if err := validateRepoURL(repoURL); err != nil {
		return GitOpsPublishReport{}, err
	}
	if strings.HasPrefix(repoURL, "https://") {
		if u, err := url.Parse(repoURL); err != nil || u.RawQuery != "" || u.Fragment != "" {
			return GitOpsPublishReport{}, errors.New("GitOps repository URL must not include query strings or fragments")
		}
	}
	domain := strings.ToLower(strings.TrimSpace(opts.Domain))
	if domain == "" || domain == "example.com" || strings.HasSuffix(domain, ".example.com") {
		return GitOpsPublishReport{}, fmt.Errorf("set a real public domain in config.yaml or --domain (got %q)", opts.Domain)
	}
	internalDomain := strings.ToLower(strings.TrimSpace(opts.InternalDomain))
	if internalDomain == "" {
		internalDomain = "internal." + domain
	}
	branch := strings.TrimSpace(opts.Branch)
	if branch == "" {
		branch = "main"
	}
	if err := validateSafeArg("branch", branch); err != nil {
		return GitOpsPublishReport{}, err
	}

	runLocal := opts.RunLocal
	if runLocal == nil {
		runLocal = defaultLocalRunner
	}

	var githubSlug string
	if opts.CreatePrivate {
		var sErr error
		githubSlug, sErr = githubSlugFromURL(repoURL)
		if sErr != nil {
			return GitOpsPublishReport{}, sErr
		}
	}

	tmpDir, err := os.MkdirTemp("", "aitown-gitops-publish-*")
	if err != nil {
		return GitOpsPublishReport{}, fmt.Errorf("create temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	workDir := filepath.Join(tmpDir, "overlay")
	createdRepo := false
	if !opts.DryRun {
		if opts.CreatePrivate {
			viewOut, vErr := runLocal(ctx, nil, "gh", "repo", "view", githubSlug, "--json", "isPrivate")
			if vErr == nil {
				var meta struct {
					IsPrivate bool `json:"isPrivate"`
				}
				if json.Unmarshal([]byte(viewOut), &meta) != nil || !meta.IsPrivate {
					return GitOpsPublishReport{}, fmt.Errorf("refusing to publish private GitOps overlay to non-private repository %s", githubSlug)
				}
			} else {
				if _, cErr := runLocal(ctx, nil, "gh", "repo", "create", githubSlug, "--private"); cErr != nil {
					return GitOpsPublishReport{}, fmt.Errorf("create private GitOps repository %s: %w", githubSlug, cErr)
				}
				createdRepo = true
			}
		}

		if _, cloneErr := runLocal(ctx, nil, "git", "clone", "--depth=1", "--branch", branch, repoURL, workDir); cloneErr != nil {
			// Verify remote connectivity before initializing an unborn branch so auth/network errors fail closed.
			lsOut, lsErr := runLocal(ctx, nil, "git", "ls-remote", "--heads", repoURL, branch)
			if lsErr != nil {
				return GitOpsPublishReport{}, fmt.Errorf("cannot access GitOps repository %s: %w", repoURL, lsErr)
			}
			if strings.TrimSpace(lsOut) != "" {
				return GitOpsPublishReport{}, fmt.Errorf("clone GitOps branch %s failed: %w", branch, cloneErr)
			}
			_ = os.RemoveAll(workDir)
			if _, initErr := runLocal(ctx, nil, "git", "init", "-b", branch, workDir); initErr != nil {
				return GitOpsPublishReport{}, fmt.Errorf("init GitOps working tree: %w", initErr)
			}
			if _, remErr := runLocal(ctx, nil, "git", "-C", workDir, "remote", "add", "origin", repoURL); remErr != nil {
				return GitOpsPublishReport{}, fmt.Errorf("configure GitOps remote: %w", remErr)
			}
		}
	}

	// Read the previous choice before the rendered trees are replaced.
	cloudflared := false
	if opts.Cloudflared != nil {
		cloudflared = *opts.Cloudflared
	} else if prev, err := os.ReadFile(filepath.Join(workDir, filepath.FromSlash(cloudflaredManifest))); err == nil {
		cloudflared = strings.Contains(string(prev), cloudflaredOn)
	}

	// Preserve private product manifests (everything under products/ except platform-owned _template and applicationsets.yaml)
	// before replacing the rendered platform trees.
	preserveDir := filepath.Join(tmpDir, "preserved-products")
	preservedProducts, err := preservePrivateProducts(workDir, preserveDir)
	if err != nil {
		return GitOpsPublishReport{}, err
	}

	for _, sub := range []string{
		filepath.Join(workDir, "spoke", "policies"),
		filepath.Join(workDir, "spoke", "admission"),
		filepath.Join(workDir, "spoke", "clusters", "main"),
	} {
		_ = os.RemoveAll(sub)
	}

	renderRep, err := RenderSpokeGitOps(GitOpsRenderOptions{
		RepoDir:        opts.RepoDir,
		OutDir:         workDir,
		Domain:         domain,
		InternalDomain: internalDomain,
		RepoURL:        repoURL,
		TargetRevision: branch,
		Cloudflared:    cloudflared,
	})
	if err != nil {
		return GitOpsPublishReport{}, err
	}
	if err := restorePrivateProducts(preserveDir, workDir, preservedProducts); err != nil {
		return GitOpsPublishReport{}, err
	}
	if err := verifyPublishedTree(workDir, renderRep.FilesWritten); err != nil {
		return GitOpsPublishReport{}, err
	}

	rep := GitOpsPublishReport{
		RepoURL:        repoURL,
		Branch:         branch,
		Domain:         renderRep.Domain,
		InternalDomain: renderRep.InternalDomain,
		CreatedRepo:    createdRepo,
		Cloudflared:    renderRep.Cloudflared,
		FilesCount:     len(renderRep.FilesWritten),
	}
	if opts.DryRun {
		rep.Status = "dry-run"
		return rep, nil
	}

	if _, err := runLocal(ctx, nil, "git", "-C", workDir, "add", "-A"); err != nil {
		return GitOpsPublishReport{}, fmt.Errorf("stage rendered manifests: %w", err)
	}
	statusOut, err := runLocal(ctx, nil, "git", "-C", workDir, "status", "--porcelain")
	if err != nil {
		return GitOpsPublishReport{}, fmt.Errorf("inspect rendered git status: %w", err)
	}
	if strings.TrimSpace(statusOut) == "" {
		revOut, _ := runLocal(ctx, nil, "git", "-C", workDir, "rev-parse", "--verify", "HEAD")
		rep.Commit = strings.TrimSpace(revOut)
		rep.Status = "unchanged"
		return rep, nil
	}

	commitArgs := []string{"-C", workDir}
	if nameOut, nErr := runLocal(ctx, nil, "git", "-C", workDir, "config", "user.name"); nErr != nil || strings.TrimSpace(nameOut) == "" {
		commitArgs = append(commitArgs, "-c", "user.name=aitown", "-c", "user.email=aitown@localhost")
	}
	commitArgs = append(commitArgs, "commit", "-m", "chore(gitops): sync rendered spoke overlay")
	if _, err := runLocal(ctx, nil, "git", commitArgs...); err != nil {
		return GitOpsPublishReport{}, fmt.Errorf("commit rendered manifests: %w", err)
	}
	if _, err := runLocal(ctx, nil, "git", "-C", workDir, "push", "-u", "origin", branch); err != nil {
		return GitOpsPublishReport{}, fmt.Errorf("push rendered manifests: %w", err)
	}
	revOut, err := runLocal(ctx, nil, "git", "-C", workDir, "rev-parse", "--verify", "HEAD")
	if err == nil {
		rep.Commit = strings.TrimSpace(revOut)
	}
	rep.Status = "published"
	return rep, nil
}
