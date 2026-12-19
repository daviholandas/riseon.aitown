package housekeeperprotect

import (
	"context"
	"fmt"
	"net/http"
	"strings"
)

// Capability proofs.
//
// A repository role cannot describe a fine-grained token: GET /repos/{r} reports the ACCOUNT role, so the personal
// token of a repository owner always reads as admin whatever permissions the token was given. What a token can really
// do is proven with requests whose outcome depends on the token's scope and that never change anything:
//
//   - administration is denied when GET /hooks and GET /branches/{default}/protection both answer 403/404;
//   - Contents write is denied when POST /git/refs with the all-zero SHA answers 403/404. A token that can write gets
//     422 (the object does not exist), so no ref is ever created.

const (
	// fineGrainedPrefix is the prefix of fine-grained personal access tokens; classic tokens (ghp_, gho_, ...) cannot be
	// limited to the permissions the Housekeeper needs.
	fineGrainedPrefix = "github_pat_"

	noWriteProbeRef = "aitown-probe-nowrite"
	zeroSHA         = "0000000000000000000000000000000000000000"
)

// FineGrained reports whether token has the shape of a fine-grained personal access token.
func FineGrained(token string) bool { return strings.HasPrefix(token, fineGrainedPrefix) }

// deniedStatus is the answer an admin-only endpoint gives a token without administration rights: 403 (forbidden) or
// 404 (GitHub hides private resources).
func deniedStatus(s int) bool { return s == http.StatusForbidden || s == http.StatusNotFound }

// adminDenied probes the two admin-only endpoints with token. One assertion per endpoint, named label-denied-<endpoint>;
// denied is true only when both were refused.
func (c *client) adminDenied(ctx context.Context, repo repoRef, branch, token, label string) (as []Assertion, denied bool) {
	denied = true
	for _, ep := range []struct{ name, path string }{
		{"branch-protection", repo.path("/branches/" + branchPath(branch) + "/protection")},
		{"hooks", repo.path("/hooks")},
	} {
		res, err := c.do(ctx, token, http.MethodGet, ep.path, nil, "")
		a := Assertion{Name: label + "-denied-" + ep.name}
		switch {
		case err != nil:
			a.Detail = err.Error()
		case res.ok():
			a.Detail = fmt.Sprintf("the %s token can read the admin-only %s endpoint (HTTP %d): it holds administration rights", label, ep.name, res.Status)
		case deniedStatus(res.Status):
			a.Passed, a.Detail = true, fmt.Sprintf("admin-only %s endpoint refused (HTTP %d)", ep.name, res.Status)
		default:
			a.Detail = fmt.Sprintf("admin-only %s endpoint answered HTTP %d, which does not prove the token is denied", ep.name, res.Status)
		}
		denied = denied && a.Passed
		as = append(as, a)
	}
	return as, denied
}

// writeDenied sends the bogus-SHA ref creation. A refusal (403/404) proves the token has no Contents write; 422 or 201
// prove it can write (201 cannot happen with the zero SHA but is treated as write defensively). Any other answer
// proves nothing and is reported as not denied.
func (c *client) writeDenied(ctx context.Context, repo repoRef, token, label string) (Assertion, bool) {
	a := Assertion{Name: label + "-write-denied"}
	res, err := c.do(ctx, token, http.MethodPost, repo.path("/git/refs"), map[string]any{"ref": "refs/heads/" + noWriteProbeRef, "sha": zeroSHA}, "")
	switch {
	case err != nil:
		a.Detail = err.Error()
	case deniedStatus(res.Status):
		a.Passed, a.Detail = true, fmt.Sprintf("a bogus-SHA ref creation was refused (HTTP %d): the token has no Contents write", res.Status)
	case res.Status == http.StatusUnprocessableEntity || res.Status == http.StatusCreated:
		a.Detail = fmt.Sprintf("a bogus-SHA ref creation reached validation (HTTP %d): the %s token holds Contents write (nothing was created)", res.Status, label)
	default:
		a.Detail = fmt.Sprintf("a bogus-SHA ref creation answered HTTP %d, which does not prove the token cannot write", res.Status)
	}
	return a, a.Passed
}

// ProbeAdminDenied proves, with token, that the repository's hooks and the default branch's protection are not
// readable (no Administration permission). It returns nil when both are refused and otherwise the reason. base is the
// GitHub API base ("" = api.github.com; a loopback address is accepted for tests). repo is owner/repo.
func ProbeAdminDenied(ctx context.Context, base string, repo, branch, token string) error {
	c, ref, err := probeClient(base, repo)
	if err != nil {
		return err
	}
	as, denied := c.adminDenied(ctx, ref, branch, token, "token")
	if denied {
		return nil
	}
	return firstFailure(as)
}

// ProbeWriteDenied proves, with token, that it cannot write repository contents, using a bogus-SHA ref creation that
// never creates anything. It returns nil when the token is refused and otherwise the reason. See ProbeAdminDenied.
func ProbeWriteDenied(ctx context.Context, base string, repo, token string) error {
	c, ref, err := probeClient(base, repo)
	if err != nil {
		return err
	}
	a, denied := c.writeDenied(ctx, ref, token, "token")
	if denied {
		return nil
	}
	return fmt.Errorf("%s", a.Detail)
}

func probeClient(base, repo string) (*client, repoRef, error) {
	owner, name, err := ParseRepo(repo)
	if err != nil {
		return nil, repoRef{}, err
	}
	c, err := newClient(base, nil)
	if err != nil {
		return nil, repoRef{}, err
	}
	return c, repoRef{owner, name}, nil
}

func firstFailure(as []Assertion) error {
	for _, a := range as {
		if !a.Passed {
			return fmt.Errorf("%s", a.Detail)
		}
	}
	return nil
}
