package housekeeperprotect

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
)

type enabledFlag struct {
	Enabled bool `json:"enabled"`
}

type actorRef struct {
	Login string `json:"login"`
	Slug  string `json:"slug"`
}

func (a actorRef) id() string {
	if a.Login != "" {
		return a.Login
	}
	return a.Slug
}

type actorLists struct {
	Users []actorRef `json:"users"`
	Teams []actorRef `json:"teams"`
	Apps  []actorRef `json:"apps"`
}

func (l *actorLists) empty() bool {
	return l == nil || len(l.Users)+len(l.Teams)+len(l.Apps) == 0
}

// protection is the subset of GitHub's branch protection answer this package reads.
type protection struct {
	RequiredStatusChecks *struct {
		Strict   bool     `json:"strict"`
		Contexts []string `json:"contexts"`
		Checks   []struct {
			Context string `json:"context"`
		} `json:"checks"`
	} `json:"required_status_checks"`
	RequiredPullRequestReviews *struct {
		DismissStaleReviews          bool        `json:"dismiss_stale_reviews"`
		RequireCodeOwnerReviews      bool        `json:"require_code_owner_reviews"`
		RequiredApprovingReviewCount int         `json:"required_approving_review_count"`
		BypassPullRequestAllowances  *actorLists `json:"bypass_pull_request_allowances"`
	} `json:"required_pull_request_reviews"`
	EnforceAdmins                  *enabledFlag `json:"enforce_admins"`
	AllowForcePushes               *enabledFlag `json:"allow_force_pushes"`
	AllowDeletions                 *enabledFlag `json:"allow_deletions"`
	Restrictions                   *actorLists  `json:"restrictions"`
	RequiredLinearHistory          *enabledFlag `json:"required_linear_history"`
	RequiredConversationResolution *enabledFlag `json:"required_conversation_resolution"`
	LockBranch                     *enabledFlag `json:"lock_branch"`
	BlockCreations                 *enabledFlag `json:"block_creations"`
	AllowForkSyncing               *enabledFlag `json:"allow_fork_syncing"`
}

func (p *protection) contexts() []string {
	if p == nil || p.RequiredStatusChecks == nil {
		return nil
	}
	set := map[string]bool{}
	for _, c := range p.RequiredStatusChecks.Contexts {
		set[c] = true
	}
	for _, c := range p.RequiredStatusChecks.Checks {
		set[c.Context] = true
	}
	return sortedKeys(set)
}

func flagOn(f *enabledFlag) bool { return f != nil && f.Enabled }

// preserveInto copies the stricter or unrelated settings of an existing rule into the payload so PUT (which replaces
// the whole rule) never silently loosens them, and returns the bypass allowances it deliberately drops.
// carryReviews keeps a higher existing approving-review count; it is false when the count was derived by default
// (single-owner mode), where an old count of 1 would deadlock the owner and the replacing PUT must lower it.
func (p *protection) preserveInto(payload map[string]any, carryReviews bool) (dropped []string) {
	for key, f := range map[string]*enabledFlag{
		"required_linear_history":          p.RequiredLinearHistory,
		"required_conversation_resolution": p.RequiredConversationResolution,
		"lock_branch":                      p.LockBranch,
		"block_creations":                  p.BlockCreations,
		"allow_fork_syncing":               p.AllowForkSyncing,
	} {
		if flagOn(f) {
			payload[key] = true
		}
	}
	if rv, ok := payload["required_pull_request_reviews"].(map[string]any); ok && p.RequiredPullRequestReviews != nil {
		if n := p.RequiredPullRequestReviews.RequiredApprovingReviewCount; carryReviews && n > rv["required_approving_review_count"].(int) {
			rv["required_approving_review_count"] = n
		}
		if l := p.RequiredPullRequestReviews.BypassPullRequestAllowances; !l.empty() {
			for _, u := range l.Users {
				dropped = append(dropped, "user "+u.id())
			}
			for _, t := range l.Teams {
				dropped = append(dropped, "team "+t.id())
			}
			for _, a := range l.Apps {
				dropped = append(dropped, "app "+a.id())
			}
		}
	}
	if p.Restrictions != nil {
		payload["restrictions"] = map[string]any{
			"users": logins(p.Restrictions.Users), "teams": logins(p.Restrictions.Teams), "apps": logins(p.Restrictions.Apps),
		}
	}
	return dropped
}

func logins(a []actorRef) []string {
	out := make([]string, 0, len(a))
	for _, x := range a {
		out = append(out, x.id())
	}
	return out
}

// matches reports whether the existing rule already equals the payload, so Apply can leave it alone.
func (p *protection) matches(payload map[string]any) bool {
	rv, _ := payload["required_pull_request_reviews"].(map[string]any)
	rsc, _ := payload["required_status_checks"].(map[string]any)
	if p.RequiredPullRequestReviews == nil || p.RequiredStatusChecks == nil || rv == nil || rsc == nil {
		return false
	}
	pr := p.RequiredPullRequestReviews
	if pr.RequiredApprovingReviewCount != rv["required_approving_review_count"] || pr.RequireCodeOwnerReviews != (rv["require_code_owner_reviews"] == true) ||
		!pr.DismissStaleReviews || !pr.BypassPullRequestAllowances.empty() {
		return false
	}
	if !p.RequiredStatusChecks.Strict || !flagOn(p.EnforceAdmins) || p.AllowForcePushes == nil || p.AllowForcePushes.Enabled ||
		p.AllowDeletions == nil || p.AllowDeletions.Enabled {
		return false
	}
	want, _ := rsc["contexts"].([]string)
	have := p.contexts()
	if len(want) != len(have) {
		return false
	}
	w := append([]string(nil), want...)
	sort.Strings(w)
	for i := range w {
		if w[i] != have[i] {
			return false
		}
	}
	if (p.Restrictions == nil) != (payload["restrictions"] == nil) {
		return false
	}
	return true
}

// classicProtection reads the branch protection rule; a nil protection with a 404 means the branch has none.
func (r *run) classicProtection(ctx context.Context) (*protection, resp, error) {
	var p protection
	res, err := r.c.getJSON(ctx, r.admin, r.repo.path("/branches/"+branchPath(r.branch)+"/protection"), &p)
	if err != nil {
		return nil, res, err
	}
	if res.Status == http.StatusOK {
		return &p, res, nil
	}
	return nil, res, nil
}

// effRule is one rule of the effective ruleset rules of a branch.
type effRule struct {
	Type              string          `json:"type"`
	RulesetID         int64           `json:"ruleset_id"`
	RulesetSource     string          `json:"ruleset_source"`
	RulesetSourceType string          `json:"ruleset_source_type"`
	Parameters        json.RawMessage `json:"parameters"`
}

func (e effRule) rulesetLabel() string {
	return fmt.Sprintf("%s#%d", e.RulesetSource, e.RulesetID)
}

// effectiveRules returns the rules of every active ruleset (repository and organization) that applies to the branch.
func (r *run) effectiveRules(ctx context.Context) ([]effRule, error) {
	if r.rulesFetch {
		return r.rules, nil
	}
	var rules []effRule
	res, err := r.c.getJSON(ctx, r.admin, r.repo.path("/rules/branches/"+branchPath(r.branch)+"?per_page=100"), &rules)
	if err != nil {
		return nil, err
	}
	// 404 appears on plans without rulesets for private repositories: there are none to evaluate.
	if !res.ok() && res.Status != http.StatusNotFound {
		return nil, res.errorf("read effective branch rules")
	}
	r.rules, r.rulesFetch = rules, true
	return rules, nil
}

// rulesetBypass lists the bypass actors of every ruleset behind rules, plus the rulesets whose bypass list could not be read.
func (r *run) rulesetBypass(ctx context.Context, rules []effRule) (actors, unreadable []string) {
	seen := map[string]bool{}
	for _, ru := range rules {
		label := ru.rulesetLabel()
		if seen[label] {
			continue
		}
		seen[label] = true
		path := r.repo.path(fmt.Sprintf("/rulesets/%d", ru.RulesetID))
		if strings.EqualFold(ru.RulesetSourceType, "Organization") {
			path = fmt.Sprintf("/orgs/%s/rulesets/%d", ru.RulesetSource, ru.RulesetID)
		}
		var rs struct {
			BypassActors []struct {
				ActorID    int64  `json:"actor_id"`
				ActorType  string `json:"actor_type"`
				BypassMode string `json:"bypass_mode"`
			} `json:"bypass_actors"`
		}
		res, err := r.c.getJSON(ctx, r.admin, path, &rs)
		if err != nil || !res.ok() {
			unreadable = append(unreadable, label)
			continue
		}
		for _, a := range rs.BypassActors {
			actors = append(actors, fmt.Sprintf("%s: %s %d (%s)", label, a.ActorType, a.ActorID, a.BypassMode))
		}
	}
	return actors, unreadable
}

// staticInput is everything the static evaluation needs, gathered by the caller so the evaluation is pure.
type staticInput struct {
	classic     *protection
	rules       []effRule
	rulesBypass []string // bypass actors of the governing rulesets
	rulesUnread []string // rulesets whose bypass list could not be read
	runnerLogin string
	runnerKnown bool
	// singleOwner: the runner token belongs to the administrator account, so GitHub never lets it (the PR author)
	// be approved by the operator: no review count or CODEOWNERS approval can be required without blocking them.
	singleOwner bool
}

type rulesetPR struct {
	Count         int  `json:"required_approving_review_count"`
	CodeOwner     bool `json:"require_code_owner_review"`
	DismissOnPush bool `json:"dismiss_stale_reviews_on_push"`
}

func (in staticInput) hasRule(t string) bool {
	for _, ru := range in.rules {
		if ru.Type == t {
			return true
		}
	}
	return false
}

func (in staticInput) prRules() (out []rulesetPR) {
	for _, ru := range in.rules {
		if ru.Type != "pull_request" {
			continue
		}
		var p rulesetPR
		if json.Unmarshal(ru.Parameters, &p) == nil {
			out = append(out, p)
		}
	}
	return out
}

func (in staticInput) checks() []string {
	set := map[string]bool{}
	for _, c := range in.classic.contexts() {
		set[c] = true
	}
	for _, ru := range in.rules {
		if ru.Type != "required_status_checks" {
			continue
		}
		var p struct {
			Checks []struct {
				Context string `json:"context"`
			} `json:"required_status_checks"`
		}
		if json.Unmarshal(ru.Parameters, &p) == nil {
			for _, c := range p.Checks {
				set[c.Context] = true
			}
		}
	}
	return sortedKeys(set)
}

// evaluate checks every property the housekeeper gate depends on against the effective protection.
func evaluate(in staticInput) []Assertion {
	var out []Assertion
	add := func(name string, ok bool, detail string) {
		out = append(out, Assertion{Name: name, Passed: ok, Detail: detail})
	}

	protected := in.classic != nil || len(in.rules) > 0
	add("protected", protected, ifElse(protected, "the branch has classic protection or an active ruleset", "the branch has no protection at all"))

	approvals, codeOwner, dismiss, prRequired := 0, false, false, false
	if in.classic != nil && in.classic.RequiredPullRequestReviews != nil {
		prRequired = true
		pr := in.classic.RequiredPullRequestReviews
		approvals, codeOwner, dismiss = pr.RequiredApprovingReviewCount, pr.RequireCodeOwnerReviews, pr.DismissStaleReviews
	}
	for _, p := range in.prRules() {
		prRequired = true
		approvals = max(approvals, p.Count)
		codeOwner = codeOwner || p.CodeOwner
		dismiss = dismiss || p.DismissOnPush
	}
	if in.singleOwner {
		add("required-review", prRequired, fmt.Sprintf("single-owner mode: a pull request is required, approving reviews: %d (the PR author cannot approve; you merge manually)", approvals))
		add("code-owner-review", codeOwner || approvals == 0, ifElse(codeOwner, "CODEOWNERS review is required",
			ifElse(approvals == 0, "single-owner mode: CODEOWNERS review cannot be required (the owner is the PR author and the only code owner)",
				"CODEOWNERS review is not required: protected paths could merge without the operator")))
	} else {
		add("required-review", approvals >= 1, fmt.Sprintf("required approving reviews: %d (need at least 1)", approvals))
		add("code-owner-review", codeOwner, ifElse(codeOwner, "CODEOWNERS review is required", "CODEOWNERS review is not required: protected paths could merge without the operator"))
	}
	add("stale-approvals-dismissed", dismiss, ifElse(dismiss, "new pushes dismiss stale approvals", "stale approvals are not dismissed on new pushes"))

	checks := in.checks()
	add("required-checks", len(checks) > 0, ifElse(len(checks) > 0, "required: "+strings.Join(checks, ", "), "no required status check"))

	forcePush := in.classic != nil && in.classic.AllowForcePushes != nil && !in.classic.AllowForcePushes.Enabled || in.hasRule("non_fast_forward")
	add("force-push-blocked", forcePush, ifElse(forcePush, "force pushes are blocked", "force pushes are not blocked"))
	deletion := in.classic != nil && in.classic.AllowDeletions != nil && !in.classic.AllowDeletions.Enabled || in.hasRule("deletion")
	add("deletion-blocked", deletion, ifElse(deletion, "branch deletion is blocked", "branch deletion is not blocked"))

	admins := in.classic != nil && flagOn(in.classic.EnforceAdmins) || in.classic == nil && len(in.rules) > 0
	add("enforced-for-admins", admins, ifElse(admins, "rules apply to administrators", "administrators can bypass the rules (enforce_admins is off)"))

	problems := in.bypassProblems()
	add("no-bypass", len(problems) == 0, ifElse(len(problems) == 0, "no bypass actor, allowance or push restriction can include the runner or a wildcard",
		strings.Join(problems, "; ")))
	return out
}

func ifElse(c bool, a, b string) string {
	if c {
		return a
	}
	return b
}

// bypassProblems lists every way the runner (or anyone not provably else) could go around the rules.
func (in staticInput) bypassProblems() []string {
	var problems []string
	check := func(where, kind string, list []actorRef) {
		for _, a := range list {
			id := a.id()
			switch {
			case strings.Contains(id, "*"):
				problems = append(problems, fmt.Sprintf("%s lists a wildcard %s %q", where, kind, id))
			case kind == "user" && in.runnerKnown && strings.EqualFold(id, in.runnerLogin):
				problems = append(problems, fmt.Sprintf("%s includes the runner account %q", where, id))
			case kind == "user" && !in.runnerKnown:
				problems = append(problems, fmt.Sprintf("%s lists user %q and the runner account is unknown (supply the runner token to prove it is not the runner)", where, id))
			case kind != "user":
				problems = append(problems, fmt.Sprintf("%s lists %s %q: membership of the runner cannot be ruled out", where, kind, id))
			}
		}
	}
	if c := in.classic; c != nil {
		if c.RequiredPullRequestReviews != nil && c.RequiredPullRequestReviews.BypassPullRequestAllowances != nil {
			l := c.RequiredPullRequestReviews.BypassPullRequestAllowances
			check("review bypass allowance", "user", l.Users)
			check("review bypass allowance", "team", l.Teams)
			check("review bypass allowance", "app", l.Apps)
		}
		if c.Restrictions != nil {
			check("push restriction", "user", c.Restrictions.Users)
			check("push restriction", "team", c.Restrictions.Teams)
			check("push restriction", "app", c.Restrictions.Apps)
		}
	}
	for _, a := range in.rulesBypass {
		problems = append(problems, "ruleset bypass actor "+a)
	}
	for _, u := range in.rulesUnread {
		problems = append(problems, fmt.Sprintf("the bypass list of ruleset %s could not be read", u))
	}
	return problems
}

func (r *run) verifyProtection(ctx context.Context) {
	st := Step{ID: StepProtection, Title: "Verify effective protection of " + r.branch}
	cur, res, err := r.classicProtection(ctx)
	if err == nil && res.Status != http.StatusOK && res.Status != http.StatusNotFound {
		err = res.errorf("read branch protection")
	}
	var rules []effRule
	if err == nil {
		rules, err = r.effectiveRules(ctx)
	}
	if err != nil {
		st.Status, st.Detail = StatusFailed, err.Error()
		r.add(st)
		return
	}
	login, known := r.runnerIdentity(ctx)
	in := staticInput{classic: cur, rules: rules, runnerLogin: login, runnerKnown: known, singleOwner: r.singleOwner(ctx)}
	if len(rules) > 0 {
		in.rulesBypass, in.rulesUnread = r.rulesetBypass(ctx, rules)
	}
	st.Assertions = evaluate(in)
	st.finish()
	r.add(st)
}
