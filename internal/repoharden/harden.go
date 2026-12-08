// Package repoharden applies branch protection and required check rulesets on Forgejo and GitHub repositories.
package repoharden

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Options parameterizes branch protection enforcement on a target repository.
type Options struct {
	Provider       string // forgejo | github
	BaseURL        string // Forgejo base URL or GitHub API URL
	Token          string
	Owner          string
	Repo           string
	Branch         string
	RequiredChecks []string
	RequireReviews int
	HTTPClient     *http.Client
}

// HardenResult reports what branch protection rule was created or updated.
type HardenResult struct {
	Provider string `json:"provider"`
	Repo     string `json:"repo"`
	Branch   string `json:"branch"`
	RuleID   string `json:"rule"`
	Status   string `json:"status"`
}

// Harden configures branch protection on Forgejo (default) or GitHub.
func Harden(ctx context.Context, opts Options) (HardenResult, error) {
	opts.Provider = strings.ToLower(strings.TrimSpace(opts.Provider))
	if opts.Provider == "" {
		opts.Provider = "forgejo"
	}
	if opts.Branch == "" {
		opts.Branch = "main"
	}
	if strings.TrimSpace(opts.Owner) == "" || strings.TrimSpace(opts.Repo) == "" {
		return HardenResult{}, errors.New("owner and repo are required")
	}
	if strings.TrimSpace(opts.Token) == "" {
		return HardenResult{}, errors.New("API token is required")
	}
	if opts.RequireReviews <= 0 {
		opts.RequireReviews = 1
	}

	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}

	switch opts.Provider {
	case "forgejo":
		base := strings.TrimRight(opts.BaseURL, "/")
		if base == "" {
			return HardenResult{}, errors.New("Forgejo base_url is required")
		}
		endpoint := fmt.Sprintf("%s/api/v1/repos/%s/%s/branch_protections",
			base, url.PathEscape(opts.Owner), url.PathEscape(opts.Repo))
		payload := map[string]any{
			"rule_name":                 opts.Branch,
			"enable_push":               false,
			"enable_status_check":       len(opts.RequiredChecks) > 0,
			"status_check_contexts":     opts.RequiredChecks,
			"required_approvals":        opts.RequireReviews,
			"block_on_rejected_reviews": true,
			"dismiss_stale_approvals":   true,
			"block_on_outdated_branch":  true,
		}
		if err := doRequest(ctx, hc, http.MethodPost, endpoint, "token "+opts.Token, payload); err != nil {
			// If branch rule already exists, update with PATCH on /branch_protections/{branch}.
			patchURL := endpoint + "/" + url.PathEscape(opts.Branch)
			if pErr := doRequest(ctx, hc, http.MethodPatch, patchURL, "token "+opts.Token, payload); pErr != nil {
				return HardenResult{}, fmt.Errorf("forgejo branch protection (%v; %v)", err, pErr)
			}
		}
		return HardenResult{
			Provider: "forgejo",
			Repo:     opts.Owner + "/" + opts.Repo,
			Branch:   opts.Branch,
			RuleID:   opts.Branch,
			Status:   "protected",
		}, nil

	case "github":
		base := strings.TrimRight(opts.BaseURL, "/")
		if base == "" {
			base = "https://api.github.com"
		}
		endpoint := fmt.Sprintf("%s/repos/%s/%s/branches/%s/protection",
			base, url.PathEscape(opts.Owner), url.PathEscape(opts.Repo), url.PathEscape(opts.Branch))
		payload := map[string]any{
			"required_status_checks": map[string]any{
				"strict":   true,
				"contexts": opts.RequiredChecks,
			},
			"enforce_admins": true,
			"required_pull_request_reviews": map[string]any{
				"dismiss_stale_reviews":           true,
				"required_approving_review_count": opts.RequireReviews,
			},
			"restrictions": nil,
		}
		if err := doRequest(ctx, hc, http.MethodPut, endpoint, "Bearer "+opts.Token, payload); err != nil {
			return HardenResult{}, err
		}
		return HardenResult{
			Provider: "github",
			Repo:     opts.Owner + "/" + opts.Repo,
			Branch:   opts.Branch,
			RuleID:   opts.Branch,
			Status:   "protected",
		}, nil

	default:
		return HardenResult{}, fmt.Errorf("unsupported forge provider %q", opts.Provider)
	}
}

func doRequest(ctx context.Context, hc *http.Client, method, endpoint, authHeader string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: HTTP %d: %s", method, endpoint, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}
