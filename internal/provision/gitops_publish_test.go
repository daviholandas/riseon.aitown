package provision

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func setupFakeSpokeRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	files := map[string]string{
		"spoke/policies/namespaces.yaml":                   "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: forge\n",
		"spoke/admission/image-policy.yaml":                "host: registry.internal.example.com/*\n",
		"spoke/clusters/main/root-application.yaml":        "repoURL: " + defaultGitOpsRepoURL + "\ntargetRevision: main\nhost: argocd.internal.example.com\n",
		"spoke/clusters/main/products/_template/README.md": "Docs mention `example.com` as placeholder.\n",
	}
	for rel, body := range files {
		full := filepath.Join(repo, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return repo
}

func TestPublishSpokeGitOpsValidationAndDryRun(t *testing.T) {
	ctx := context.Background()
	repo := setupFakeSpokeRepo(t)

	if _, err := PublishSpokeGitOps(ctx, GitOpsPublishOptions{
		RepoDir: repo,
		Domain:  "acme.test",
		RepoURL: "https://token@git.acme.test/org/gitops.git",
		DryRun:  true,
	}); err == nil {
		t.Fatal("expected credentialed URL to be rejected")
	}

	if _, err := PublishSpokeGitOps(ctx, GitOpsPublishOptions{
		RepoDir: repo,
		Domain:  "example.com",
		RepoURL: "https://git.acme.test/org/gitops.git",
		DryRun:  true,
	}); err == nil {
		t.Fatal("expected example.com domain to be rejected")
	}

	if _, err := PublishSpokeGitOps(ctx, GitOpsPublishOptions{
		RepoDir:       repo,
		Domain:        "acme.test",
		RepoURL:       "https://git.acme.test/org/gitops.git",
		CreatePrivate: true,
		DryRun:        true,
	}); err == nil || !strings.Contains(err.Error(), "https://github.com/") {
		t.Fatalf("expected non-github --create-private error even in dry-run, got %v", err)
	}

	rep, err := PublishSpokeGitOps(ctx, GitOpsPublishOptions{
		RepoDir: repo,
		Domain:  "acme.test",
		RepoURL: "https://git.acme.test/org/gitops.git",
		DryRun:  true,
	})
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if rep.Status != "dry-run" || rep.FilesCount != 4 || rep.InternalDomain != "internal.acme.test" {
		t.Fatalf("unexpected dry-run report: %+v", rep)
	}
}

func TestPublishSpokeGitOpsBareRemoteRoundTrip(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	ctx := context.Background()
	repo := setupFakeSpokeRepo(t)
	bareDir := filepath.Join(t.TempDir(), "remote.git")
	if out, err := exec.Command("git", "init", "--bare", "-b", "main", bareDir).CombinedOutput(); err != nil {
		t.Fatalf("git init --bare failed: %v (%s)", err, out)
	}

	opts := GitOpsPublishOptions{
		RepoDir: repo,
		Domain:  "acme.test",
		RepoURL: "ssh://localhost" + filepath.ToSlash(bareDir),
		Branch:  "main",
	}
	// Use a local runner rewriting only the file:// bare transport URL for offline bare-repo testing,
	// while keeping PublishSpokeGitOps's credential-free https:// / ssh:// URL validation exercised.
	bareURL := "file://" + bareDir
	opts.RunLocal = func(c context.Context, stdin io.Reader, name string, args ...string) (string, error) {
		rewritten := make([]string, len(args))
		for i, a := range args {
			if a == opts.RepoURL {
				rewritten[i] = bareURL
			} else {
				rewritten[i] = a
			}
		}
		return defaultLocalRunner(c, stdin, name, rewritten...)
	}

	rep1, err := PublishSpokeGitOps(ctx, opts)
	if err != nil {
		t.Fatalf("first publish failed: %v", err)
	}
	if rep1.Status != "published" || rep1.Commit == "" || rep1.FilesCount != 4 {
		t.Fatalf("unexpected first publish report: %+v", rep1)
	}

	// Second run on unchanged inputs must be idempotent ("unchanged").
	rep2, err := PublishSpokeGitOps(ctx, opts)
	if err != nil {
		t.Fatalf("second publish failed: %v", err)
	}
	if rep2.Status != "unchanged" || rep2.Commit != rep1.Commit {
		t.Fatalf("expected idempotent unchanged publish, got %+v (first=%+v)", rep2, rep1)
	}

	// Verify rendered root-application.yaml inside bare repo points to opts.RepoURL and acme.test.
	showOut, err := exec.Command("git", "-C", bareDir, "show", "HEAD:spoke/clusters/main/root-application.yaml").CombinedOutput()
	if err != nil {
		t.Fatalf("git show failed: %v (%s)", err, showOut)
	}
	text := string(showOut)
	if !strings.Contains(text, opts.RepoURL) || !strings.Contains(text, "argocd.internal.acme.test") || strings.Contains(text, "example.com") {
		t.Fatalf("unexpected published root-application.yaml:\n%s", text)
	}
}
