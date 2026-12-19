// Package housekeeperprotect applies and verifies the default-branch protection the Factory Housekeeper depends on
// (ADR-0013 section 1, "Protected merge"): required pull-request review with CODEOWNERS review, required status
// checks, no force pushes or deletions, enforcement for administrators and no bypass for the runner credential.
//
// Apply uses the operator's own administrator token. Verification is the automated ADR S1 demonstration: it reads the
// effective protection and rulesets, checks CODEOWNERS, proves the runner token is a plain push credential, and (with
// Live) demonstrates on a throwaway probe branch that the runner can neither push nor merge. The package talks to
// api.github.com only. Tokens are held in memory, travel only in the Authorization header and are never written to
// reports or errors.
package housekeeperprotect

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/repoharden"
)

// Step and assertion states.
const (
	StatusPassed    = "passed"
	StatusFailed    = "failed"
	StatusSkipped   = "skipped"
	StatusApplied   = "applied"
	StatusUnchanged = "unchanged"

	ReportSuccess = "success"
	ReportFailed  = "failed"
)

// Step IDs, stable for scripts reading the JSON report.
const (
	StepRepository = "repository"
	StepApply      = "apply"
	StepProtection = "protection"
	StepCodeowners = "codeowners"
	StepRunner     = "runner-scope"
	StepLive       = "live-probe"
)

// Options configures one run.
type Options struct {
	Owner, Repo string
	// Branch is the protected branch. Empty means the repository's default branch; any other value must equal it,
	// because the gate this command proves is the default branch's.
	Branch string

	// AdminToken is the operator's own administrator credential (apply, protection read, probe setup and cleanup).
	AdminToken string
	// RunnerToken is the housekeeper runner's push credential (HOUSEKEEPER_FORGE_TOKEN). Empty skips the runner
	// steps and reports them as remaining work.
	RunnerToken string
	// ReadToken is the optional read-only credential (HOUSEKEEPER_FORGE_READ_TOKEN). ReadTokenNote explains why it
	// is absent when it could not be loaded.
	ReadToken     string
	ReadTokenNote string

	// RequireReviews is the number of approving reviews to require. Nil means the default: 1, or 0 in single-owner
	// mode (the runner token belongs to the administrator account), where GitHub forbids the PR author from approving
	// and a required review would deadlock the operator. An explicit value always wins.
	RequireReviews *int

	// RequiredChecks overrides the status contexts to require. Empty: the stable jobs of the default branch's
	// workflows plus the contexts the existing protection already requires.
	RequiredChecks []string

	VerifyOnly bool // skip Apply; verification always runs
	Live       bool // run the probe-branch demonstration (writes temporary branches, never the default branch)

	// BaseURL replaces https://api.github.com and exists for tests only; it must be a loopback address.
	BaseURL    string
	HTTPClient *http.Client

	randHex func() string // tests
}

// Assertion is one verified property.
type Assertion struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail,omitempty"`
}

// Step is one stage of the run.
type Step struct {
	ID         string      `json:"id"`
	Title      string      `json:"title"`
	Status     string      `json:"status"`
	Detail     string      `json:"detail,omitempty"`
	Assertions []Assertion `json:"assertions,omitempty"`
}

// Report is the machine-readable result. Status is "failed" when any step failed; skipped steps never fail it but are
// listed in Remaining so the operator knows what was not demonstrated.
type Report struct {
	Status        string   `json:"status"`
	Repo          string   `json:"repo"`
	Branch        string   `json:"branch,omitempty"`
	DefaultBranch string   `json:"default_branch,omitempty"`
	Mode          string   `json:"mode"`
	Steps         []Step   `json:"steps"`
	Remaining     []string `json:"remaining,omitempty"`
}

// Failed reports whether any step failed.
func (r *Report) Failed() bool { return r.Status == ReportFailed }

func (r *Report) step(id string) *Step {
	for i := range r.Steps {
		if r.Steps[i].ID == id {
			return &r.Steps[i]
		}
	}
	return nil
}

func (s *Step) assert(name string, ok bool, detail string) {
	s.Assertions = append(s.Assertions, Assertion{Name: name, Passed: ok, Detail: detail})
}

// finish derives the step status from its assertions.
func (s *Step) finish() {
	s.Status = StatusPassed
	for _, a := range s.Assertions {
		if !a.Passed {
			s.Status = StatusFailed
			return
		}
	}
}

type run struct {
	opts          Options
	c             *client
	repo          repoRef
	admin         string
	branch        string
	defaultBranch string
	adminLogin    string

	runnerLogin      string
	runnerLoginKnown bool
	runnerLoginTried bool

	rules      []effRule
	rulesFetch bool

	rep *Report
}

// Run applies (unless VerifyOnly) and verifies the protection. It returns an error only for unusable options;
// every runtime failure is recorded in the report, which drives the CLI exit status.
func Run(ctx context.Context, opts Options) (*Report, error) {
	if !validName(opts.Owner) || !validName(opts.Repo) {
		return nil, errors.New("a valid owner and repository are required")
	}
	if strings.TrimSpace(opts.AdminToken) == "" {
		return nil, errors.New("an administrator token is required (applying and reading branch protection need repository administration)")
	}
	if opts.AdminToken == opts.RunnerToken || (opts.ReadToken != "" && opts.AdminToken == opts.ReadToken) || (opts.RunnerToken != "" && opts.RunnerToken == opts.ReadToken) {
		return nil, errors.New("the administrator, runner and read-only tokens must be three different credentials")
	}
	if n := opts.RequireReviews; n != nil && (*n < 0 || *n > 6) {
		return nil, errors.New("required approving reviews must be between 0 and 6")
	}
	c, err := newClient(opts.BaseURL, opts.HTTPClient)
	if err != nil {
		return nil, err
	}
	if opts.randHex == nil {
		opts.randHex = func() string {
			b := make([]byte, 4)
			_, _ = rand.Read(b)
			return hex.EncodeToString(b)
		}
	}
	mode := "apply"
	if opts.VerifyOnly {
		mode = "verify-only"
	}
	r := &run{
		opts: opts, c: c, repo: repoRef{opts.Owner, opts.Repo}, admin: opts.AdminToken,
		rep: &Report{Repo: opts.Owner + "/" + opts.Repo, Mode: mode},
	}
	defer r.finalize()

	if !r.repository(ctx) {
		for _, s := range []struct{ id, title string }{
			{StepApply, "Apply branch protection"}, {StepProtection, "Verify effective protection"},
			{StepCodeowners, "Verify CODEOWNERS"}, {StepRunner, "Verify runner token scope"},
		} {
			r.rep.Steps = append(r.rep.Steps, Step{ID: s.id, Title: s.title, Status: StatusSkipped, Detail: "repository check failed"})
		}
		return r.rep, nil
	}
	if opts.VerifyOnly {
		r.rep.Steps = append(r.rep.Steps, Step{ID: StepApply, Title: "Apply branch protection", Status: StatusSkipped, Detail: "--verify-only"})
	} else {
		r.apply(ctx)
	}
	r.verifyProtection(ctx)
	r.verifyCodeowners(ctx)
	r.verifyRunner(ctx)
	if opts.Live {
		r.liveProbe(ctx)
	} else {
		r.rep.Steps = append(r.rep.Steps, Step{ID: StepLive, Title: "Live protection probe on a throwaway branch", Status: StatusSkipped, Detail: "--live not set"})
		r.rep.Remaining = append(r.rep.Remaining, "The live push/merge demonstration was not run; rerun with --live once the runner token exists.")
	}
	return r.rep, nil
}

func (r *run) finalize() {
	r.rep.Status = ReportSuccess
	for _, s := range r.rep.Steps {
		if s.Status == StatusFailed {
			r.rep.Status = ReportFailed
		}
	}
}

func (r *run) add(s Step) *Step {
	r.rep.Steps = append(r.rep.Steps, s)
	return &r.rep.Steps[len(r.rep.Steps)-1]
}

type repoInfo struct {
	FullName      string `json:"full_name"`
	DefaultBranch string `json:"default_branch"`
	Archived      bool   `json:"archived"`
	Owner         struct {
		Type  string `json:"type"`
		Login string `json:"login"`
	} `json:"owner"`
	Permissions *struct {
		Admin    bool `json:"admin"`
		Maintain bool `json:"maintain"`
		Push     bool `json:"push"`
		Pull     bool `json:"pull"`
	} `json:"permissions"`
}

func (r *run) repository(ctx context.Context) bool {
	st := Step{ID: StepRepository, Title: "Resolve repository and default branch"}
	var info repoInfo
	res, err := r.c.getJSON(ctx, r.admin, r.repo.path(""), &info)
	switch {
	case err != nil:
		st.Status, st.Detail = StatusFailed, err.Error()
	case res.Status == http.StatusNotFound:
		st.Status, st.Detail = StatusFailed, fmt.Sprintf("%s was not found or the administrator token cannot see it", r.repo)
	case !res.ok():
		st.Status, st.Detail = StatusFailed, res.errorf("read repository").Error()
	default:
		r.defaultBranch = info.DefaultBranch
		r.branch = strings.TrimSpace(r.opts.Branch)
		if r.branch == "" {
			r.branch = info.DefaultBranch
		}
		r.rep.DefaultBranch, r.rep.Branch = r.defaultBranch, r.branch
		st.assert("default-branch", r.branch == info.DefaultBranch,
			fmt.Sprintf("protected branch %q, repository default branch %q: the gate must be the default branch", r.branch, info.DefaultBranch))
		st.assert("not-archived", !info.Archived, "an archived repository cannot be protected or changed")
		admin := info.Permissions != nil && info.Permissions.Admin
		st.assert("admin-token-has-admin", admin, "the administrator token must have admin permission on the repository (fine-grained token: Administration read and write)")
		if login, ok := r.userLogin(ctx, r.admin); ok {
			r.adminLogin = login
		}
		st.finish()
	}
	r.add(st)
	return st.Status != StatusFailed
}

// userLogin returns the authenticated account of token.
func (r *run) userLogin(ctx context.Context, token string) (string, bool) {
	var u struct {
		Login string `json:"login"`
	}
	res, err := r.c.getJSON(ctx, token, "/user", &u)
	if err != nil || !res.ok() || u.Login == "" {
		return "", false
	}
	return u.Login, true
}

// singleOwner reports whether the runner token belongs to the administrator account (the repository is single-owner).
// Whether that is acceptable is decided by verifyRunner; this only selects the defaults that cannot deadlock the owner.
func (r *run) singleOwner(ctx context.Context) bool {
	login, known := r.runnerIdentity(ctx)
	return known && r.adminLogin != "" && strings.EqualFold(login, r.adminLogin)
}

// reviewPolicy returns the approving reviews to require, whether CODEOWNERS review is required, and whether an
// existing rule's higher review count must be carried over. In single-owner mode the default is no required approval
// (the owner is both PR author and sole code owner, and GitHub never lets an author approve their own pull request),
// so neither a review count nor CODEOWNERS review can be demanded without blocking the owner's own manual merge.
func (r *run) reviewPolicy(ctx context.Context) (reviews int, codeOwners, carry bool) {
	if n := r.opts.RequireReviews; n != nil {
		return *n, true, true
	}
	if r.singleOwner(ctx) {
		return 0, false, false
	}
	return 1, true, true
}

func (r *run) runnerIdentity(ctx context.Context) (string, bool) {
	if !r.runnerLoginTried {
		r.runnerLoginTried = true
		if r.opts.RunnerToken != "" {
			r.runnerLogin, r.runnerLoginKnown = r.userLogin(ctx, r.opts.RunnerToken)
		}
	}
	return r.runnerLogin, r.runnerLoginKnown
}

// resolveChecks returns the contexts to require, and where they came from.
func (r *run) resolveChecks(ctx context.Context, current *protection) ([]string, string, error) {
	if len(r.opts.RequiredChecks) > 0 {
		set := map[string]bool{}
		for _, c := range r.opts.RequiredChecks {
			if c = strings.TrimSpace(c); c != "" {
				set[c] = true
			}
		}
		return sortedKeys(set), "explicit", nil
	}
	set := map[string]bool{}
	discovered, err := r.discoverStableChecks(ctx)
	if err != nil {
		return nil, "", err
	}
	for _, c := range discovered {
		set[c] = true
	}
	if current != nil {
		for _, c := range current.contexts() {
			set[c] = true
		}
	}
	if len(set) == 0 {
		return nil, "", fmt.Errorf("no stable required check found in the %s workflows and none is configured yet; pass --check <context> "+
			"(the default %q of `aitown repo harden` belongs to the pipeline templates and would never report here)",
			r.defaultBranch, strings.Join(repoharden.DefaultRequiredChecks("github"), ","))
	}
	return sortedKeys(set), "workflows+existing", nil
}

// apply enforces the protection with the administrator token.
func (r *run) apply(ctx context.Context) {
	st := Step{ID: StepApply, Title: "Apply branch protection"}
	defer func() { r.add(st) }()

	rules, err := r.effectiveRules(ctx)
	if err != nil {
		st.Status, st.Detail = StatusFailed, err.Error()
		return
	}
	if names := rulesetNames(rules); len(names) > 0 {
		// Classic protection and rulesets stack and the stricter wins, so adding a classic rule next to a ruleset the
		// operator manages would create two sources of truth. Leave the ruleset in charge and let verification judge
		// the effective rules.
		st.Status = StatusSkipped
		st.Detail = fmt.Sprintf("the branch is governed by active ruleset(s) %s; classic branch protection is not layered on top. "+
			"Verification evaluates the effective rules; adjust the ruleset on GitHub if it fails", strings.Join(names, ", "))
		return
	}

	payload, info, err := r.protectionPayload(ctx)
	if err != nil {
		st.Status, st.Detail = StatusFailed, err.Error()
		return
	}
	checks, source, dropped := info.checks, info.source, info.dropped
	if info.current != nil && info.current.matches(payload) {
		st.Status = StatusUnchanged
		st.Detail = fmt.Sprintf("already enforced on %s; required checks: %s", r.branch, strings.Join(checks, ", "))
		return
	}
	put, err := r.c.do(ctx, r.admin, http.MethodPut, r.repo.path("/branches/"+branchPath(r.branch)+"/protection"), payload, "")
	if err != nil {
		st.Status, st.Detail = StatusFailed, err.Error()
		return
	}
	if !put.ok() {
		st.Status, st.Detail = StatusFailed, put.errorf("apply branch protection").Error()
		return
	}
	st.Status = StatusApplied
	st.Detail = fmt.Sprintf("enforced on %s: %s, stale approvals dismissed, required checks (%s: %s), "+
		"no force pushes, no deletions, enforced for administrators", r.branch, info.reviewText, source, strings.Join(checks, ", "))
	if len(dropped) > 0 {
		st.Detail += "; removed bypass allowances: " + strings.Join(dropped, ", ")
	}
}

type payloadInfo struct {
	checks  []string
	source  string
	dropped []string
	current *protection
	// reviewText describes the review requirement for the report.
	reviewText string
}

// protectionPayload builds the exact payload Apply sends (and the live probe reuses): the repoharden GitHub payload
// with the housekeeper's settings, plus the stricter or unrelated settings of any existing rule carried over so the
// replacing PUT never loosens them.
func (r *run) protectionPayload(ctx context.Context) (map[string]any, payloadInfo, error) {
	cur, res, err := r.classicProtection(ctx)
	if err != nil {
		return nil, payloadInfo{}, err
	}
	if res.Status != http.StatusOK && res.Status != http.StatusNotFound {
		return nil, payloadInfo{}, res.errorf("read current protection")
	}
	checks, source, err := r.resolveChecks(ctx, cur)
	if err != nil {
		return nil, payloadInfo{}, err
	}
	reviews, codeOwners, carry := r.reviewPolicy(ctx)
	payload, _ := repoharden.GitHubProtectionPayload(repoharden.Options{
		RequiredChecks: checks, RequireReviews: reviews, RequireCodeOwnerReviews: codeOwners,
	})
	info := payloadInfo{checks: checks, source: source, current: cur, reviewText: reviewText(reviews, codeOwners)}
	if cur != nil {
		info.dropped = cur.preserveInto(payload, carry)
	}
	return payload, info, nil
}

func reviewText(reviews int, codeOwners bool) string {
	if reviews == 0 {
		return "a pull request with no required approval (single-owner mode: GitHub forbids authors approving their own pull request; you merge manually)"
	}
	t := fmt.Sprintf("%d approving review(s)", reviews)
	if codeOwners {
		t += " with CODEOWNERS review"
	}
	return t
}

func rulesetNames(rules []effRule) []string {
	set := map[string]bool{}
	for _, ru := range rules {
		set[ru.rulesetLabel()] = true
	}
	out := sortedKeys(set)
	sort.Strings(out)
	return out
}
