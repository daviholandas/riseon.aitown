package nodeinstall

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/provision"
)

// ImageRun describes a resolved Bright Images workflow run on GitHub Actions.
type ImageRun struct {
	Revision  string    `json:"revision"`
	CreatedAt time.Time `json:"created_at"`
	HTMLURL   string    `json:"html_url,omitempty"`
}

// ImageSyncResult reports the resolved, verified image revision and digests.
type ImageSyncResult struct {
	Revision         string            `json:"revision"`
	Date             string            `json:"date,omitempty"`
	Digests          map[string]string `json:"digests"`
	InventoryUpdated bool              `json:"inventory_updated"`
	CheckoutMismatch bool              `json:"checkout_mismatch"`
	CheckoutHEAD     string            `json:"checkout_head,omitempty"`
}

// ResolveLatestBrightImageRun queries GitHub Actions for the latest successful bright-images.yml build on main.
func ResolveLatestBrightImageRun(ctx context.Context, client *http.Client, repository string) (ImageRun, error) {
	if !repoRE.MatchString(repository) {
		return ImageRun{}, fmt.Errorf("invalid repository %q", repository)
	}
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	endpoint := fmt.Sprintf("https://api.github.com/repos/%s/actions/workflows/bright-images.yml/runs?branch=main&status=success&per_page=1", repository)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return ImageRun{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if tok := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := client.Do(req)
	if err != nil {
		return ImageRun{}, fmt.Errorf("query latest bright-images run: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return ImageRun{}, fmt.Errorf("query latest bright-images run: HTTP %d (%s)", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var payload struct {
		WorkflowRuns []struct {
			HeadSHA   string    `json:"head_sha"`
			CreatedAt time.Time `json:"created_at"`
			HTMLURL   string    `json:"html_url"`
		} `json:"workflow_runs"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return ImageRun{}, fmt.Errorf("decode workflow runs: %w", err)
	}
	if len(payload.WorkflowRuns) == 0 {
		return ImageRun{}, fmt.Errorf("no successful bright-images.yml run found on main for %s", repository)
	}
	run := payload.WorkflowRuns[0]
	if !commitSHARE.MatchString(run.HeadSHA) {
		return ImageRun{}, fmt.Errorf("workflow run returned invalid commit SHA %q", run.HeadSHA)
	}
	return ImageRun{
		Revision:  run.HeadSHA,
		CreatedAt: run.CreatedAt,
		HTMLURL:   run.HTMLURL,
	}, nil
}

// ResolveImagesOptions configures ResolveAndVerifyImages.
type ResolveImagesOptions struct {
	Inventory             *Inventory
	Mode                  string // ModeNew refuses checkout mismatch unless AllowCheckoutMismatch
	RevFlag               string // "", "latest", or 40-hex SHA
	AllowDowngrade        bool
	AllowCheckoutMismatch bool
	RepoDir               string
	Out                   io.Writer
	HTTPClient            *http.Client
	SyncFunc              func(ctx context.Context, opts provision.BrightImagesSyncOptions) (provision.BrightImagesSyncReport, error)
	Runner                CmdRunner
}

// ResolveAndVerifyImages resolves one revision of the 6 Bright factory images and, when bright_agents_enabled is true,
// the 5 agent images; verifies signature + SLSA provenance by reusing provision.SyncBrightImages (CheckOnly: true),
// refuses downgrades unless allowed, warns on checkout mismatch, and updates only the revision and digest lines of
// inventory.yml (mode 0600, atomic, backup saved).
func ResolveAndVerifyImages(ctx context.Context, opts ResolveImagesOptions) (ImageSyncResult, error) {
	inv := opts.Inventory
	if inv == nil {
		return ImageSyncResult{}, fmt.Errorf("bright inventory is required")
	}
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	if opts.SyncFunc == nil {
		opts.SyncFunc = provision.SyncBrightImages
	}
	if opts.Runner == nil {
		opts.Runner = defaultCmdRunner
	}
	repo := inv.String("bright_image_repository")
	prefix := inv.String("bright_image_prefix")
	pubKey := inv.String("bright_image_public_key")
	currentRev := inv.String("bright_image_revision")

	var targetRev string
	var runDate string

	switch {
	case opts.RevFlag == "latest" || (opts.RevFlag == "" && currentRev == ""):
		run, err := ResolveLatestBrightImageRun(ctx, opts.HTTPClient, repo)
		if err != nil {
			return ImageSyncResult{}, err
		}
		targetRev = run.Revision
		if !run.CreatedAt.IsZero() {
			runDate = run.CreatedAt.UTC().Format(time.RFC3339)
		}
	case opts.RevFlag == "" && currentRev != "":
		// Keep pinned revision on re-runs so a second run stays changed=0 even after main moves.
		targetRev = currentRev
	default:
		if !commitSHARE.MatchString(opts.RevFlag) {
			return ImageSyncResult{}, fmt.Errorf("--rev %q must be 'latest' or a full 40-hex lowercase commit SHA", opts.RevFlag)
		}
		targetRev = opts.RevFlag
	}

	// Refuse silent downgrades when git history is available and proves targetRev is strictly older than currentRev.
	if currentRev != "" && targetRev != currentRev && !opts.AllowDowngrade && opts.RepoDir != "" {
		if isStrictAncestor(ctx, opts.Runner, opts.RepoDir, targetRev, currentRev) {
			return ImageSyncResult{}, fmt.Errorf("refusing downgrade from %s to older revision %s (pass --allow-downgrade to override)", currentRev[:12], targetRev[:12])
		}
	}

	if runDate != "" {
		fmt.Fprintf(opts.Out, "Using Bright images revision %s (built %s)\n", targetRev, runDate)
	} else {
		fmt.Fprintf(opts.Out, "Using Bright images revision %s\n", targetRev)
	}

	// Refuse checkout mismatch on new/restore/migrate unless explicitly allowed; warn on updates.
	res := ImageSyncResult{Revision: targetRev, Date: runDate}
	if opts.RepoDir != "" {
		if head, _, err := opts.Runner(ctx, "git", []string{"-C", opts.RepoDir, "rev-parse", "HEAD"}, nil, nil); err == nil {
			head = strings.TrimSpace(head)
			res.CheckoutHEAD = head
			if commitSHARE.MatchString(head) && head != targetRev {
				res.CheckoutMismatch = true
				if opts.Mode != "" && opts.Mode != ModeUpdate && !opts.AllowCheckoutMismatch {
					return ImageSyncResult{}, fmt.Errorf("checkout HEAD (%s) does not match image revision (%s); check out %s or pass --allow-checkout-mismatch", head[:12], targetRev[:12], targetRev[:12])
				}
				fmt.Fprintf(opts.Out, "WARNING: checkout HEAD (%s) does not match image revision (%s); playbook and images should match.\n", head[:12], targetRev[:12])
			}
		}
	}

	// Write the non-secret Cosign public key to a temporary file for provision.SyncBrightImages.
	keyFile, err := os.CreateTemp("", "aitown-cosign-pub-*.pem")
	if err != nil {
		return ImageSyncResult{}, fmt.Errorf("create temp public key file: %w", err)
	}
	defer os.Remove(keyFile.Name())
	if _, err := keyFile.WriteString(pubKey + "\n"); err != nil {
		_ = keyFile.Close()
		return ImageSyncResult{}, err
	}
	if err := keyFile.Close(); err != nil {
		return ImageSyncResult{}, err
	}

	report, err := opts.SyncFunc(ctx, provision.BrightImagesSyncOptions{
		KeyPath:       keyFile.Name(),
		Repository:    repo,
		ImagePrefix:   prefix,
		TargetRev:     targetRev,
		RegistryToken: os.Getenv("AITOWN_REGISTRY_TOKEN"),
		IncludeAgents: inv.Bool("bright_agents_enabled"),
		IncludeAgy:    inv.Bool("bright_agy_enabled"),
		CheckOnly:     true,
		HTTPClient:    opts.HTTPClient,
	})
	if err != nil {
		return ImageSyncResult{}, fmt.Errorf("verify images at %s: %w", targetRev, err)
	}
	if report.Status == provision.BrightImagesStatusWaitingCI {
		return ImageSyncResult{}, fmt.Errorf("images for revision %s are not published yet (missing: %s)", targetRev, strings.Join(report.Missing, ", "))
	}

	images := inv.imageList()
	digests := make(map[string]string, len(images))
	for _, img := range images {
		d := report.Digests[provision.BrightImageDigestVar(img)]
		if !digestRE.MatchString(d) {
			return ImageSyncResult{}, fmt.Errorf("verified report missing valid digest for %s", img)
		}
		digests[img] = d
	}
	res.Digests = digests

	// Check if inventory.yml needs updating.
	needsUpdate := currentRev != targetRev
	curDigests := inv.StringMap("bright_image_digests")
	for _, img := range images {
		if curDigests[img] != digests[img] {
			needsUpdate = true
			break
		}
	}
	if needsUpdate && inv.Path != "" {
		backupTag := targetRev[:7]
		if err := UpdateInventoryLines(inv.Path, backupTag, map[string]string{"bright_image_revision": targetRev}, digests); err != nil {
			return ImageSyncResult{}, fmt.Errorf("update %s with verified digests: %w", inv.Path, err)
		}
		res.InventoryUpdated = true
		inv.Vars["bright_image_revision"] = targetRev
		anyDigests := map[string]any{}
		for k, v := range digests {
			anyDigests[k] = v
		}
		inv.Vars["bright_image_digests"] = anyDigests
	}
	return res, nil
}

func isStrictAncestor(ctx context.Context, runner CmdRunner, repoDir, older, newer string) bool {
	if older == newer {
		return false
	}
	_, _, err := runner(ctx, "git", []string{"-C", repoDir, "merge-base", "--is-ancestor", older, newer}, nil, nil)
	return err == nil
}
