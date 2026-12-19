package housekeeperprotect

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// verifyCodeowners proves CODEOWNERS exists on the protected branch, that every owner is a real account with write
// access, and that every protected path of ADR-0013 section 1 is owned.
func (r *run) verifyCodeowners(ctx context.Context) {
	st := Step{ID: StepCodeowners, Title: "Verify CODEOWNERS on " + r.branch}
	defer func() { r.add(st) }()

	var text, where string
	for _, loc := range codeownersLocations {
		res, err := r.c.do(ctx, r.admin, http.MethodGet, r.repo.path("/contents/"+refPath(loc)+"?ref="+branchPath(r.branch)), nil, "application/vnd.github.raw+json")
		if err != nil {
			st.Status, st.Detail = StatusFailed, err.Error()
			return
		}
		if res.Status == http.StatusNotFound {
			continue
		}
		if !res.ok() {
			st.Status, st.Detail = StatusFailed, res.errorf("read "+loc).Error()
			return
		}
		text, where = string(res.Body), loc
		break
	}
	st.assert("file-exists", where != "", ifElse(where != "", where+" exists on "+r.branch, "no CODEOWNERS file on "+r.branch+" (looked in "+strings.Join(codeownersLocations, ", ")+")"))
	if where == "" {
		st.finish()
		return
	}
	rules := parseCodeowners(text)
	st.assert("has-rules", len(rules) > 0, fmt.Sprintf("%d rule(s)", len(rules)))

	owners := map[string]bool{}
	var ownerless []string
	for _, ru := range rules {
		if len(ru.Owners) == 0 {
			ownerless = append(ownerless, fmt.Sprintf("line %d (%s)", ru.Line, ru.Pattern))
		}
		for _, o := range ru.Owners {
			owners[o] = true
		}
	}
	st.assert("no-rule-without-owner", len(ownerless) == 0, ifElse(len(ownerless) == 0, "every rule names an owner", "rules without an owner: "+strings.Join(ownerless, ", ")))

	var placeholders []string
	for _, o := range sortedKeys(owners) {
		if isPlaceholderOwner(o) {
			placeholders = append(placeholders, o)
		}
	}
	st.assert("no-placeholder-owner", len(placeholders) == 0, ifElse(len(placeholders) == 0, "no template placeholder owner", "placeholder owner(s) still present: "+strings.Join(placeholders, ", ")))

	var unresolved []string
	for _, o := range sortedKeys(owners) {
		if isPlaceholderOwner(o) {
			continue // already reported; do not spend API calls on it
		}
		if why := r.resolveOwner(ctx, o); why != "" {
			unresolved = append(unresolved, o+" ("+why+")")
		}
	}
	st.assert("owners-resolve", len(unresolved) == 0 && len(placeholders) == 0,
		ifElse(len(unresolved) == 0 && len(placeholders) == 0, "every owner is an account or team with write access to the repository", "unresolved owner(s): "+strings.Join(append(placeholders, unresolved...), ", ")))

	if login, ok := r.runnerIdentity(ctx); ok {
		isOwner := false
		for o := range owners {
			if strings.EqualFold(o, "@"+login) {
				isOwner = true
			}
		}
		if isOwner && r.singleOwner(ctx) {
			st.assert("runner-not-owner", true, "single-owner mode: the runner account "+login+" is the repository owner and a code owner; GitHub never lets an author "+
				"approve their own pull request, so the owner merges manually (see the runner-scope step)")
		} else {
			st.assert("runner-not-owner", !isOwner, ifElse(!isOwner, "the runner account owns no path", "the runner account "+login+" is a code owner: it could approve its own pull requests"))
		}
	}

	var uncovered []string
	for _, p := range ProtectedPaths {
		ru, ok := ownersOf(rules, p)
		if !ok || len(ru.Owners) == 0 {
			uncovered = append(uncovered, p)
		}
	}
	st.assert("protected-paths-covered", len(uncovered) == 0,
		ifElse(len(uncovered) == 0, fmt.Sprintf("all %d protected paths have an owner", len(ProtectedPaths)), "no owner for: "+strings.Join(uncovered, ", ")))

	var ce struct {
		Errors []struct {
			Line    int    `json:"line"`
			Message string `json:"message"`
			Kind    string `json:"kind"`
		} `json:"errors"`
	}
	res, err := r.c.getJSON(ctx, r.admin, r.repo.path("/codeowners/errors?ref="+branchPath(r.branch)), &ce)
	switch {
	case err != nil:
		st.assert("github-reports-no-errors", false, err.Error())
	case res.Status == http.StatusNotFound:
		st.assert("github-reports-no-errors", true, "GitHub's CODEOWNERS validation endpoint is not available for this repository; the owner checks above stand alone")
	case !res.ok():
		st.assert("github-reports-no-errors", false, res.errorf("read CODEOWNERS errors").Error())
	default:
		var msgs []string
		for _, e := range ce.Errors {
			msgs = append(msgs, fmt.Sprintf("line %d: %s %s", e.Line, e.Kind, e.Message))
		}
		st.assert("github-reports-no-errors", len(msgs) == 0, ifElse(len(msgs) == 0, "GitHub reports no CODEOWNERS error", strings.Join(msgs, "; ")))
	}
	st.finish()
}

// resolveOwner returns "" when the owner is a real account/team with write access, otherwise the reason it is not.
func (r *run) resolveOwner(ctx context.Context, owner string) string {
	switch classifyOwner(owner) {
	case ownerUser:
		login := strings.TrimPrefix(owner, "@")
		var perm struct {
			Permission string `json:"permission"`
		}
		res, err := r.c.getJSON(ctx, r.admin, r.repo.path("/collaborators/"+url.PathEscape(login)+"/permission"), &perm)
		switch {
		case err != nil:
			return err.Error()
		case res.Status == http.StatusNotFound:
			return "not a collaborator with access to this repository"
		case !res.ok():
			return res.errorf("check collaborator").Error()
		case perm.Permission != "admin" && perm.Permission != "write" && perm.Permission != "maintain":
			return "permission " + perm.Permission + " cannot review as a code owner"
		}
	case ownerTeam:
		m := teamOwnerRE.FindStringSubmatch(owner)
		var repo struct {
			Permissions struct {
				Push     bool `json:"push"`
				Maintain bool `json:"maintain"`
				Admin    bool `json:"admin"`
			} `json:"permissions"`
		}
		res, err := r.c.getJSON(ctx, r.admin, "/orgs/"+url.PathEscape(m[1])+"/teams/"+url.PathEscape(m[2])+"/repos/"+url.PathEscape(r.repo.Owner)+"/"+url.PathEscape(r.repo.Name), &repo)
		switch {
		case err != nil:
			return err.Error()
		case res.Status == http.StatusNotFound:
			return "team not found or without access to this repository"
		case !res.ok():
			return res.errorf("check team").Error()
		case !repo.Permissions.Push && !repo.Permissions.Maintain && !repo.Permissions.Admin:
			return "team has no write access"
		}
	case ownerEmail:
		return "an email owner cannot be resolved through the API; use @login or @org/team"
	default:
		return "not a valid owner (use @login or @org/team)"
	}
	return ""
}

// verifyRunner proves the runner (and the optional read-only) credential is limited to what the Housekeeper needs.
//
// Role assertions come first. The role GitHub reports is the ACCOUNT's, so a fine-grained token of the repository
// owner reads as admin: for such a token (and only for a fine-grained one) the admin and write assertions pass on
// capability proofs instead (single-owner mode). A classic token cannot be limited and must come from an account
// without admin or maintain.
func (r *run) verifyRunner(ctx context.Context) {
	st := Step{ID: StepRunner, Title: "Verify runner token scope"}
	defer func() { r.add(st) }()
	if r.opts.RunnerToken == "" {
		st.Status = StatusSkipped
		st.Detail = "no runner token supplied (--runner-token-stdin, or the encrypted hub-housekeeper-agent profile)"
		r.rep.Remaining = append(r.rep.Remaining,
			"The runner token scope was not verified: create the fine-grained token (see the housekeeper runbook), store it with `aitown configure housekeeper init`, then rerun protect.")
		return
	}

	login, known := r.runnerIdentity(ctx)
	st.assert("identity-resolved", known, ifElse(known, "runner account "+login, "the runner token could not authenticate (GET /user failed)"))
	runner := r.inspectToken(ctx, "runner", r.opts.RunnerToken, true)
	if known && r.adminLogin != "" {
		same := strings.EqualFold(login, r.adminLogin)
		single := same && FineGrained(r.opts.RunnerToken) && runner.adminDenied
		switch {
		case !same:
			st.assert("distinct-from-admin", true, "the runner account differs from the administrator account")
		case single:
			st.assert("distinct-from-admin", true, "single-owner mode: the runner token belongs to the administrator account "+login+
				" and is a fine-grained token proven limited by capability probes (administration endpoints refused)")
		default:
			st.assert("distinct-from-admin", false, "the runner token belongs to the administrator account "+login+": the runner would hold the operator's repository role, "+
				"and only a fine-grained token proven without administration (single-owner mode) may do that; otherwise use a separate machine account")
		}
		if same {
			r.rep.Remaining = append(r.rep.Remaining,
				"Single-owner mode: the runner token can merge its own PR once required checks pass; the merge gate is you merging manually and the runner code never calls merge.")
		}
	}
	st.Assertions = append(st.Assertions, runner.role...)
	st.Assertions = append(st.Assertions, runner.denied...)

	if r.opts.ReadToken != "" {
		read := r.inspectToken(ctx, "read-only", r.opts.ReadToken, false)
		st.Assertions = append(st.Assertions, read.role...)
		st.Assertions = append(st.Assertions, read.denied...)
	} else if r.opts.ReadTokenNote != "" {
		st.Detail = "read-only token not checked: " + r.opts.ReadTokenNote
	}
	st.finish()
}

// tokenFacts is what inspecting one token established.
type tokenFacts struct {
	role        []Assertion // repository role (and, for fine-grained owner tokens, the capability proofs replacing it)
	denied      []Assertion // admin-only endpoints refused
	adminDenied bool
}

const ownerRoleNote = "account role is owner; token scope proven limited by capability probes"

// inspectToken reads the repository with token and probes what the token can really do. wantPush is true for the
// runner (must push) and false for the read-only token (must not write).
func (r *run) inspectToken(ctx context.Context, label, token string, wantPush bool) tokenFacts {
	var f tokenFacts
	f.denied, f.adminDenied = r.c.adminDenied(ctx, r.repo, r.defaultBranch, token, label)
	fine := FineGrained(token)
	add := func(name string, ok bool, detail string) {
		f.role = append(f.role, Assertion{Name: name, Passed: ok, Detail: detail})
	}

	var info repoInfo
	res, err := r.c.getJSON(ctx, token, r.repo.path(""), &info)
	switch {
	case err != nil:
		add(label+"-repository-access", false, err.Error())
	case !res.ok():
		add(label+"-repository-access", false, res.errorf("read repository as the "+label+" token").Error())
	case info.Permissions == nil:
		add(label+"-repository-access", false, "GitHub reported no permissions for the "+label+" token; its role cannot be determined")
	default:
		p := info.Permissions
		switch {
		case p.Push == wantPush:
			add(label+"-push", true, fmt.Sprintf("push=%t, expected %t", p.Push, wantPush))
		case !wantPush && fine:
			// The role says push (the owner's account); the capability proof decides what the token can do.
			a, denied := r.c.writeDenied(ctx, r.repo, token, label)
			add(label+"-push", denied, fmt.Sprintf("role push=%t (%s); %s", p.Push, ownerRoleNote, a.Detail))
		default:
			add(label+"-push", false, fmt.Sprintf("push=%t, expected %t", p.Push, wantPush))
		}
		switch {
		case !p.Admin && !p.Maintain:
			add(label+"-not-admin", true, "admin=false maintain=false")
		case fine && f.adminDenied:
			add(label+"-not-admin", true, fmt.Sprintf("admin=%t maintain=%t: %s", p.Admin, p.Maintain, ownerRoleNote))
		case fine:
			add(label+"-not-admin", false, fmt.Sprintf("admin=%t maintain=%t and the token can read admin-only endpoints: remove its Administration permission", p.Admin, p.Maintain))
		default:
			add(label+"-not-admin", false, fmt.Sprintf("admin=%t maintain=%t: a classic token cannot be limited, so the %s token must come from an account without admin or maintain on %s (or be a fine-grained token)", p.Admin, p.Maintain, label, r.repo))
		}
	}
	return f
}
