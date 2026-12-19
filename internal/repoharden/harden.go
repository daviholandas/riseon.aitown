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

	// Separation of duties (Forgejo). When set, only these users/teams' approvals count toward
	// required_approvals (`enable_approvals_whitelist`), and only these users/teams may merge
	// (`enable_merge_whitelist`). Leave the agent bot accounts out of both lists.
	ApprovalsWhitelistUsers []string
	ApprovalsWhitelistTeams []string
	MergeWhitelistUsers     []string
	MergeWhitelistTeams     []string
	// AgentBots are the factory bot accounts (lead/engineer/reviewer). Harden refuses to put any of them in
	// an approvals or merge whitelist, so a typo cannot hand the engineer bot the merge button.
	AgentBots []string

	// Opt-in controls (omitted from the request when false, so a re-run never silently disables them).
	RequireSignedCommits    bool // Forgejo require_signed_commits; GitHub required_signatures endpoint
	RequireCodeOwnerReviews bool // GitHub only
	RequireLinearHistory    bool // GitHub only
}

// HardenResult reports what branch protection rule was created or updated.
type HardenResult struct {
	Provider string `json:"provider"`
	Repo     string `json:"repo"`
	Branch   string `json:"branch"`
	RuleID   string `json:"rule"`
	Status   string `json:"status"`
	// Applied lists the optional controls that were enforced; Warnings lists weaker-than-intended settings.
	Applied  []string `json:"applied,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

// DefaultRequiredChecks returns the status contexts every protected branch must require when the caller names none:
// the mandatory security workflow of the pipeline templates. Woodpecker 3.x publishes `ci/woodpecker/<event>/<workflow>`
// (event `pr` for pull requests) for the file `.woodpecker/security.yaml`; the GitHub template's job is named `security`.
func DefaultRequiredChecks(provider string) []string {
	if strings.EqualFold(strings.TrimSpace(provider), "github") {
		return []string{"security"}
	}
	return []string{"ci/woodpecker/pr/security"}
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
	if len(opts.RequiredChecks) == 0 {
		opts.RequiredChecks = DefaultRequiredChecks(opts.Provider)
	}
	if err := validateWhitelists(opts); err != nil {
		return HardenResult{}, err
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
		applied, warnings := applyForgejoOptions(payload, opts)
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
			Applied:  applied,
			Warnings: warnings,
		}, nil

	case "github":
		base := strings.TrimRight(opts.BaseURL, "/")
		if base == "" {
			base = "https://api.github.com"
		}
		endpoint := fmt.Sprintf("%s/repos/%s/%s/branches/%s/protection",
			base, url.PathEscape(opts.Owner), url.PathEscape(opts.Repo), url.PathEscape(opts.Branch))
		payload, applied := GitHubProtectionPayload(opts)
		if err := doRequest(ctx, hc, http.MethodPut, endpoint, "Bearer "+opts.Token, payload); err != nil {
			return HardenResult{}, err
		}
		if opts.RequireSignedCommits {
			// Signed commits use a separate endpoint on GitHub (not part of the protection PUT body).
			if err := doRequest(ctx, hc, http.MethodPost, endpoint+"/required_signatures", "Bearer "+opts.Token, map[string]any{}); err != nil {
				return HardenResult{}, fmt.Errorf("github required_signatures: %w", err)
			}
			applied = append(applied, "required_signatures")
		}
		return HardenResult{
			Provider: "github",
			Repo:     opts.Owner + "/" + opts.Repo,
			Branch:   opts.Branch,
			RuleID:   opts.Branch,
			Status:   "protected",
			Applied:  applied,
		}, nil

	default:
		return HardenResult{}, fmt.Errorf("unsupported forge provider %q", opts.Provider)
	}
}

// GitHubProtectionPayload builds the body of GitHub's "update branch protection" request for opts (RequiredChecks,
// RequireReviews and the opt-in controls must already be normalized by the caller). It requires pull-request review
// and the listed status checks, enforces both for administrators, dismisses stale approvals and explicitly blocks
// force pushes and branch deletion, so a rule created earlier by hand cannot keep them open. It sets no push
// restriction and no bypass allowance: PUT replaces the whole rule, which is how a stale bypass entry is removed.
// applied names the opt-in controls included.
func GitHubProtectionPayload(opts Options) (payload map[string]any, applied []string) {
	reviews := map[string]any{
		"dismiss_stale_reviews":           true,
		"required_approving_review_count": opts.RequireReviews,
	}
	payload = map[string]any{
		"required_status_checks": map[string]any{
			"strict":   true,
			"contexts": opts.RequiredChecks,
		},
		"enforce_admins":                true,
		"required_pull_request_reviews": reviews,
		"restrictions":                  nil,
		"allow_force_pushes":            false,
		"allow_deletions":               false,
	}
	if opts.RequireCodeOwnerReviews {
		reviews["require_code_owner_reviews"] = true
		applied = append(applied, "require_code_owner_reviews")
	}
	if opts.RequireLinearHistory {
		payload["required_linear_history"] = true
		applied = append(applied, "required_linear_history")
	}
	return payload, applied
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

// applyForgejoOptions adds the separation-of-duties and opt-in fields to a Forgejo branch protection payload.
// Field names follow the Forgejo/Gitea API: the approvals list is `approvals_whitelist_username` (singular),
// the merge list is `merge_whitelist_usernames` (plural).
func applyForgejoOptions(payload map[string]any, opts Options) (applied, warnings []string) {
	if len(opts.ApprovalsWhitelistUsers)+len(opts.ApprovalsWhitelistTeams) > 0 {
		payload["enable_approvals_whitelist"] = true
		payload["approvals_whitelist_username"] = nonNil(opts.ApprovalsWhitelistUsers)
		payload["approvals_whitelist_teams"] = nonNil(opts.ApprovalsWhitelistTeams)
		applied = append(applied, "approvals_whitelist")
	} else {
		warnings = append(warnings, "approvals are not restricted: any collaborator with write access (including agent bots) can supply the required approval; set an approvals whitelist")
	}
	if len(opts.MergeWhitelistUsers)+len(opts.MergeWhitelistTeams) > 0 {
		payload["enable_merge_whitelist"] = true
		payload["merge_whitelist_usernames"] = nonNil(opts.MergeWhitelistUsers)
		payload["merge_whitelist_teams"] = nonNil(opts.MergeWhitelistTeams)
		applied = append(applied, "merge_whitelist")
	} else {
		warnings = append(warnings, "merging is not restricted: any collaborator with write access (including agent bots) can merge once checks pass; set a merge whitelist")
	}
	if opts.RequireSignedCommits {
		payload["require_signed_commits"] = true
		applied = append(applied, "require_signed_commits")
	}
	if opts.RequireCodeOwnerReviews || opts.RequireLinearHistory {
		warnings = append(warnings, "require_code_owner_reviews and required_linear_history are GitHub-only and were ignored on Forgejo")
	}
	return applied, warnings
}

func nonNil(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

// validateWhitelists rejects settings that would hand merge or approval power to an agent bot, and
// whitelist requests that would make the rule unsatisfiable on the wrong provider.
func validateWhitelists(opts Options) error {
	bots := map[string]bool{}
	for _, b := range opts.AgentBots {
		if b = strings.ToLower(strings.TrimSpace(b)); b != "" {
			bots[b] = true
		}
	}
	for label, list := range map[string][]string{
		"approvals whitelist": opts.ApprovalsWhitelistUsers,
		"merge whitelist":     opts.MergeWhitelistUsers,
	} {
		for _, u := range list {
			name := strings.ToLower(strings.TrimSpace(u))
			if name == "" {
				return fmt.Errorf("%s contains an empty user name", label)
			}
			if bots[name] {
				return fmt.Errorf("%s must not contain agent bot %q: agents never approve or merge", label, u)
			}
		}
	}
	provider := strings.ToLower(strings.TrimSpace(opts.Provider))
	if provider == "github" && len(opts.ApprovalsWhitelistUsers)+len(opts.ApprovalsWhitelistTeams)+len(opts.MergeWhitelistUsers)+len(opts.MergeWhitelistTeams) > 0 {
		return errors.New("approvals/merge whitelists are Forgejo-only; on GitHub use require_code_owner_reviews with a CODEOWNERS file")
	}
	return nil
}
