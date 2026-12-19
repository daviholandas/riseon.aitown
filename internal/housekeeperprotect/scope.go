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
		st.assert("runner-not-owner", !isOwner, ifElse(!isOwner, "the runner account owns no path", "the runner account "+login+" is a code owner: it could approve its own pull requests"))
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

// deniedStatus is the answer an admin-only endpoint gives a token without administration rights: 403 (forbidden) or
// 404 (GitHub hides private resources).
func deniedStatus(s int) bool { return s == http.StatusForbidden || s == http.StatusNotFound }

// verifyRunner proves the runner (and the optional read-only) credential is a plain push (read) credential.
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
	if known && r.adminLogin != "" {
		same := strings.EqualFold(login, r.adminLogin)
		st.assert("distinct-from-admin", !same, ifElse(!same, "the runner account differs from the administrator account",
			"the runner token belongs to the administrator account "+login+": the runner would hold the operator's repository role; use a separate machine account"))
	}
	r.checkPlainToken(ctx, &st, "runner", r.opts.RunnerToken, true)

	if r.opts.ReadToken != "" {
		r.checkPlainToken(ctx, &st, "read-only", r.opts.ReadToken, false)
	} else if r.opts.ReadTokenNote != "" {
		st.Detail = "read-only token not checked: " + r.opts.ReadTokenNote
	}
	st.finish()
}

// checkPlainToken asserts the token sees the repository with the expected role and cannot call admin-only endpoints.
func (r *run) checkPlainToken(ctx context.Context, st *Step, label, token string, wantPush bool) {
	var info repoInfo
	res, err := r.c.getJSON(ctx, token, r.repo.path(""), &info)
	switch {
	case err != nil:
		st.assert(label+"-repository-access", false, err.Error())
	case !res.ok():
		st.assert(label+"-repository-access", false, res.errorf("read repository as the "+label+" token").Error())
	case info.Permissions == nil:
		st.assert(label+"-repository-access", false, "GitHub reported no permissions for the "+label+" token; its role cannot be determined")
	default:
		p := info.Permissions
		st.assert(label+"-push", p.Push == wantPush, fmt.Sprintf("push=%t, expected %t", p.Push, wantPush))
		st.assert(label+"-not-admin", !p.Admin && !p.Maintain,
			fmt.Sprintf("admin=%t maintain=%t: the %s token must not hold admin or maintain on %s (a token of the repository owner always does; use a separate machine account)", p.Admin, p.Maintain, label, r.repo))
	}
	for _, ep := range []struct{ name, path string }{
		{"branch-protection", r.repo.path("/branches/" + branchPath(r.branch) + "/protection")},
		{"hooks", r.repo.path("/hooks")},
	} {
		res, err := r.c.do(ctx, token, http.MethodGet, ep.path, nil, "")
		name := label + "-denied-" + ep.name
		switch {
		case err != nil:
			st.assert(name, false, err.Error())
		case res.ok():
			st.assert(name, false, fmt.Sprintf("the %s token can read the admin-only %s endpoint (HTTP %d): it holds administration rights", label, ep.name, res.Status))
		case deniedStatus(res.Status):
			st.assert(name, true, fmt.Sprintf("admin-only %s endpoint refused (HTTP %d)", ep.name, res.Status))
		default:
			st.assert(name, false, fmt.Sprintf("admin-only %s endpoint answered HTTP %d, which does not prove the token is denied", ep.name, res.Status))
		}
	}
}
