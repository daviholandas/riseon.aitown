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

const fakeTunnelDeployment = "kind: Deployment\nmetadata:\n  name: cloudflared\nspec:\n  replicas: 0\n  selector: {}\n"

// The source tree is Tailnet-only; `--cloudflared` scales the tunnel up in the private overlay, a later publish
// without the flag keeps that choice, and `--cloudflared=false` turns it off again.
func TestPublishSpokeGitOpsCloudflaredIsOptInAndSticky(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	ctx := context.Background()
	repo := setupFakeSpokeRepo(t)
	bareDir := filepath.Join(t.TempDir(), "remote.git")
	if out, err := exec.Command("git", "init", "--bare", "-b", "main", bareDir).CombinedOutput(); err != nil {
		t.Fatalf("git init --bare failed: %v (%s)", err, out)
	}
	opts := GitOpsPublishOptions{RepoDir: repo, Domain: "acme.test", RepoURL: "ssh://localhost" + filepath.ToSlash(bareDir)}
	opts.RunLocal = func(c context.Context, stdin io.Reader, name string, args ...string) (string, error) {
		rewritten := append([]string(nil), args...)
		for i, a := range rewritten {
			if a == opts.RepoURL {
				rewritten[i] = "file://" + bareDir
			}
		}
		return defaultLocalRunner(c, stdin, name, rewritten...)
	}

	// Fail closed when the flag cannot be honoured.
	on, off := true, false
	opts.Cloudflared = &on
	if _, err := PublishSpokeGitOps(ctx, opts); err == nil || !strings.Contains(err.Error(), "cloudflared") {
		t.Fatalf("expected an error without a tunnel manifest, got %v", err)
	}

	src := filepath.Join(repo, filepath.FromSlash(cloudflaredManifest))
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte(fakeTunnelDeployment), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, step := range []struct {
		name     string
		flag     *bool
		replicas string
		status   string
	}{
		{"default", nil, "replicas: 0\n", "published"},
		{"enable", &on, "replicas: 1 ", "published"},
		{"republish without the flag", nil, "replicas: 1 ", "unchanged"},
		{"disable", &off, "replicas: 0\n", "published"},
		{"republish after disable", nil, "replicas: 0\n", "unchanged"},
	} {
		opts.Cloudflared = step.flag
		rep, err := PublishSpokeGitOps(ctx, opts)
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		shown, err := exec.Command("git", "-C", bareDir, "show", "HEAD:"+cloudflaredManifest).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: git show: %v (%s)", step.name, err, shown)
		}
		if !strings.Contains(string(shown), step.replicas) || rep.Status != step.status || rep.Cloudflared != (step.replicas == "replicas: 1 ") {
			t.Fatalf("%s: report %+v, published manifest:\n%s", step.name, rep, shown)
		}
	}
	if raw, err := os.ReadFile(src); err != nil || string(raw) != fakeTunnelDeployment {
		t.Fatalf("source tree must stay untouched: %v\n%s", err, raw)
	}
}

// Renders the real repository: the tunnel toggle must match the real manifest, and the overlay must keep the
// root app's exclude of nested manifests.
func TestRenderRealSpokeTree(t *testing.T) {
	for _, tunnel := range []bool{false, true} {
		out := t.TempDir()
		if _, err := RenderSpokeGitOps(GitOpsRenderOptions{
			RepoDir: filepath.Join("..", ".."), OutDir: out, Domain: "acme.test", Cloudflared: tunnel,
			RepoURL: "https://git.acme.test/org/gitops.git",
		}); err != nil {
			t.Fatalf("render (cloudflared=%v): %v", tunnel, err)
		}
		dep, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(cloudflaredManifest)))
		if err != nil {
			t.Fatal(err)
		}
		want := "\n  replicas: 0\n"
		if tunnel {
			want = "\n  replicas: 1 "
		}
		if !strings.Contains(string(dep), want) {
			t.Errorf("cloudflared=%v: rendered Deployment lacks %q", tunnel, strings.TrimSpace(want))
		}
		root, err := os.ReadFile(filepath.Join(out, "spoke", "clusters", "main", "root-application.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(root), "exclude: '*/*/*'") || !strings.Contains(string(root), "https://git.acme.test/org/gitops.git") {
			t.Errorf("rendered root app must keep the nested-manifest exclude and use the overlay URL:\n%s", root)
		}
	}
}
