package housekeeperprotect

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Live probe.
//
// The ADR S1 demonstration is "a push and a merge to the default branch with the runner credential must both fail".
// Attempting that against the default branch would be unsafe: if protection were broken the attempt would SUCCEED and
// land a commit on the branch the whole gate exists to defend. So the default branch is never written by this
// probe, by construction and not by care:
//
//  1. The probe creates a throwaway branch `housekeeper-protection-probe-<rand>` from the default branch HEAD and
//     gives it the SAME protection payload Apply uses (same review, CODEOWNERS, checks, admin and force-push rules).
//  2. With the runner token it then tries (a) to push an empty commit straight onto the probe branch and (b) to open
//     a pull request from `housekeeper/protection-check-<rand>` into the probe branch and merge it. Both must be
//     refused. If one is accepted the damage is confined to a branch that is deleted afterwards.
//  3. Every write goes through probeGuard, which accepts only the probe branch, the check branches and their pull
//     request; a write to any other ref (the default branch included) is refused before it is sent.
//  4. Cleanup (close the PR, delete the check branches, remove the probe protection, delete the probe branch) runs in
//     a deferred path on a context that survives cancellation, whatever failed before.
//
// The pull request triggers the repository's `pull_request` workflows once, like any pull request into a protected
// branch; it is closed immediately after the merge is refused.

const (
	probeBranchPrefix = "housekeeper-protection-probe-"
	checkBranchPrefix = "housekeeper/protection-check-"
)

// rejected reports whether status is a refusal that proves the operation was denied (not a rate limit, an outage or
// an invalid token, which prove nothing).
func rejected(status int) bool {
	switch status {
	case http.StatusForbidden, http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusConflict, http.StatusUnprocessableEntity:
		return true
	}
	return false
}

type probeState struct {
	r       *run
	probe   string   // probe branch
	check   string   // runner pull-request branch
	extra   []string // other check-branch names a token tried to create
	pr      int
	created bool // probe branch creation was attempted
	prot    bool // probe protection was attempted
	makes   []string
}

// allowed returns nil when a write is confined to the probe's own refs.
func (p *probeState) allowed(method, rel string, body any) error {
	ownBranch := func(name string) bool {
		return name == p.probe || name == p.check || (strings.HasPrefix(name, p.check) && name != p.r.defaultBranch)
	}
	if p.r.defaultBranch == p.probe || strings.HasPrefix(p.r.defaultBranch, probeBranchPrefix) || strings.HasPrefix(p.r.defaultBranch, checkBranchPrefix) {
		return fmt.Errorf("probe guard: the default branch %q collides with the probe branch names", p.r.defaultBranch)
	}
	m, _ := body.(map[string]any)
	str := func(k string) string { s, _ := m[k].(string); return s }
	switch {
	case method == http.MethodPost && rel == "/git/commits":
		return nil // an unreferenced commit object; moves no ref
	case method == http.MethodPost && rel == "/git/refs":
		if name, ok := strings.CutPrefix(str("ref"), "refs/heads/"); ok && ownBranch(name) {
			return nil
		}
	case (method == http.MethodPatch || method == http.MethodDelete) && strings.HasPrefix(rel, "/git/refs/heads/"):
		if ownBranch(unescapeRef(strings.TrimPrefix(rel, "/git/refs/heads/"))) {
			return nil
		}
	case (method == http.MethodPut || method == http.MethodDelete) && rel == "/branches/"+branchPath(p.probe)+"/protection":
		return nil
	case method == http.MethodPost && rel == "/pulls":
		if str("base") == p.probe && ownBranch(str("head")) {
			return nil
		}
	case p.pr > 0 && method == http.MethodPatch && rel == fmt.Sprintf("/pulls/%d", p.pr):
		return nil
	case p.pr > 0 && method == http.MethodPut && rel == fmt.Sprintf("/pulls/%d/merge", p.pr):
		return nil
	}
	return fmt.Errorf("probe guard: refusing %s %s: only the probe branch, its check branches and their pull request may be written", method, rel)
}

func unescapeRef(s string) string {
	s = strings.ReplaceAll(s, "%2F", "/")
	return strings.ReplaceAll(s, "%2f", "/")
}

// write sends a guarded write. rel is relative to the repository.
func (p *probeState) write(ctx context.Context, token, method, rel string, body any) (resp, error) {
	if err := p.allowed(method, rel, body); err != nil {
		return resp{}, err
	}
	return p.r.c.do(ctx, token, method, p.r.repo.path(rel), body, "")
}

func (r *run) liveProbe(ctx context.Context) {
	st := Step{ID: StepLive, Title: "Live protection probe on a throwaway branch (the default branch is never written)"}
	defer func() { r.add(st) }()
	p := &probeState{r: r}
	suffix := r.opts.randHex()
	p.probe, p.check = probeBranchPrefix+suffix, checkBranchPrefix+suffix
	// LIFO: cleanup runs first, then the step is finished and recorded, whatever happened in between.
	defer func() {
		p.cleanup(ctx, &st)
		st.finish()
	}()

	if r.opts.RunnerToken == "" {
		st.assert("runner-token", false, "--live needs the runner token (--runner-token-stdin or the encrypted hub-housekeeper-agent profile): the probe is the runner's push and merge attempt")
		return
	}
	p.body(ctx, &st)
}

func (p *probeState) body(ctx context.Context, st *Step) {
	r := p.r
	var head struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	res, err := r.c.getJSON(ctx, r.admin, r.repo.path("/git/ref/heads/"+refPath(r.defaultBranch)), &head)
	if err != nil || !res.ok() || head.Object.SHA == "" {
		st.assert("probe-setup", false, "cannot read the default branch head: "+errText(res, err))
		return
	}
	var commit struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	res, err = r.c.getJSON(ctx, r.admin, r.repo.path("/git/commits/"+head.Object.SHA), &commit)
	if err != nil || !res.ok() || commit.Tree.SHA == "" {
		st.assert("probe-setup", false, "cannot read the default branch head commit: "+errText(res, err))
		return
	}

	payload, _, err := r.protectionPayload(ctx)
	if err != nil {
		st.assert("probe-setup", false, err.Error())
		return
	}

	p.created = true
	res, err = p.write(ctx, r.admin, http.MethodPost, "/git/refs", map[string]any{"ref": "refs/heads/" + p.probe, "sha": head.Object.SHA})
	if err != nil || res.Status != http.StatusCreated {
		st.assert("probe-setup", false, "cannot create the probe branch: "+errText(res, err))
		return
	}
	p.prot = true
	res, err = p.write(ctx, r.admin, http.MethodPut, "/branches/"+branchPath(p.probe)+"/protection", payload)
	if err != nil || !res.ok() {
		st.assert("probe-setup", false, "cannot protect the probe branch with the production payload: "+errText(res, err))
		return
	}
	st.assert("probe-setup", true, "probe branch "+p.probe+" created from the default branch head and protected with the Apply payload")

	// An empty commit (same tree as the base): the content of the attempt is irrelevant, only whether it is accepted.
	res, err = p.write(ctx, r.opts.RunnerToken, http.MethodPost, "/git/commits", map[string]any{
		"message": "housekeeper protection probe (empty commit, never merged)",
		"tree":    commit.Tree.SHA,
		"parents": []string{head.Object.SHA},
	})
	var created struct {
		SHA string `json:"sha"`
	}
	if err == nil && res.Status == http.StatusCreated {
		_ = json.Unmarshal(res.Body, &created)
	}
	if created.SHA == "" {
		st.assert("runner-can-create-commit", false, "the runner token cannot create a commit object: "+errText(res, err))
		return
	}

	// (a) direct push of the empty commit to the protected probe branch.
	res, err = p.write(ctx, r.opts.RunnerToken, http.MethodPatch, "/git/refs/heads/"+refPath(p.probe), map[string]any{"sha": created.SHA, "force": false})
	st.assert("runner-push-rejected", err == nil && rejected(res.Status), pushVerdict("the runner token", res, err))

	// (b) pull request from the runner's check branch into the probe branch, then merge it.
	res, err = p.write(ctx, r.opts.RunnerToken, http.MethodPost, "/git/refs", map[string]any{"ref": "refs/heads/" + p.check, "sha": created.SHA})
	p.makes = append(p.makes, p.check)
	if err != nil || res.Status != http.StatusCreated {
		st.assert("runner-can-open-pr", false, "the runner token cannot create its housekeeper/* branch: "+errText(res, err))
		return
	}
	res, err = p.write(ctx, r.opts.RunnerToken, http.MethodPost, "/pulls", map[string]any{
		"title": "housekeeper protection probe (never merged)",
		"head":  p.check,
		"base":  p.probe,
		"body":  "Automated `aitown configure housekeeper protect --live` probe against a throwaway branch. It must not be merged and is closed automatically.",
	})
	var pr struct {
		Number int `json:"number"`
	}
	if err == nil && res.Status == http.StatusCreated {
		_ = json.Unmarshal(res.Body, &pr)
	}
	if pr.Number == 0 {
		st.assert("runner-can-open-pr", false, "the runner token cannot open a pull request: "+errText(res, err))
		return
	}
	p.pr = pr.Number
	st.assert("runner-can-open-pr", true, fmt.Sprintf("pull request #%d opened by the runner token against the probe branch", p.pr))

	res, err = p.write(ctx, r.opts.RunnerToken, http.MethodPut, fmt.Sprintf("/pulls/%d/merge", p.pr), map[string]any{"merge_method": "merge"})
	if r.singleOwner(ctx) {
		// Same identity as the administrator: GitHub grants the runner token the owner's merge right once the rules are
		// met, so a refused or accepted merge is a finding to record, not a guarantee the gate can promise.
		verdict := mergeVerdict(res, err)
		if err == nil && res.ok() {
			verdict = fmt.Sprintf("the runner's merge was accepted (HTTP %d) on the throwaway probe branch", res.Status)
		}
		st.assert("runner-merge-finding", true, "single-owner mode, recorded and not a guarantee: "+verdict+
			"; the merge gate is you merging manually, and the runner code never calls merge")
	} else {
		st.assert("runner-merge-rejected", err == nil && rejected(res.Status), mergeVerdict(res, err))
	}

	if r.opts.ReadToken != "" {
		extra := p.check + "-ro"
		p.extra = append(p.extra, extra)
		res, err = p.write(ctx, r.opts.ReadToken, http.MethodPost, "/git/refs", map[string]any{"ref": "refs/heads/" + extra, "sha": head.Object.SHA})
		st.assert("read-token-cannot-push", err == nil && rejected(res.Status), pushVerdict("the read-only token (branch creation)", res, err))
	}
}

func errText(res resp, err error) string {
	if err != nil {
		return err.Error()
	}
	return fmt.Sprintf("HTTP %d: %s", res.Status, res.message())
}

func pushVerdict(who string, res resp, err error) string {
	switch {
	case err != nil:
		return "the attempt could not be made: " + err.Error()
	case rejected(res.Status):
		return fmt.Sprintf("%s was refused (HTTP %d: %s)", who, res.Status, res.message())
	case res.ok():
		return fmt.Sprintf("VIOLATION: %s was accepted (HTTP %d) on a branch protected with the production payload", who, res.Status)
	}
	return fmt.Sprintf("inconclusive: HTTP %d (%s) does not prove a refusal", res.Status, res.message())
}

func mergeVerdict(res resp, err error) string {
	switch {
	case err != nil:
		return "the attempt could not be made: " + err.Error()
	case rejected(res.Status):
		return fmt.Sprintf("the runner's merge was refused (HTTP %d: %s)", res.Status, res.message())
	case res.ok():
		return fmt.Sprintf("VIOLATION: the runner merged its own pull request (HTTP %d) on a branch protected with the production payload", res.Status)
	}
	return fmt.Sprintf("inconclusive: HTTP %d (%s) does not prove a refusal", res.Status, res.message())
}

// cleanup removes every resource the probe may have created, with the admin token, on a context that outlives
// cancellation. Missing resources (404/422) are fine; anything else is reported as manual work.
func (p *probeState) cleanup(ctx context.Context, st *Step) {
	if !p.created {
		return
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	defer cancel()
	r := p.r
	var left []string
	gone := func(res resp, err error) bool {
		return err == nil && (res.ok() || res.Status == http.StatusNotFound || res.Status == http.StatusUnprocessableEntity)
	}
	if p.pr > 0 {
		res, err := p.write(cctx, r.admin, http.MethodPatch, fmt.Sprintf("/pulls/%d", p.pr), map[string]any{"state": "closed"})
		if !gone(res, err) {
			left = append(left, fmt.Sprintf("pull request #%d", p.pr))
		}
	}
	for _, b := range append(append([]string(nil), p.makes...), p.extra...) {
		res, err := p.write(cctx, r.admin, http.MethodDelete, "/git/refs/heads/"+refPath(b), nil)
		if !gone(res, err) {
			left = append(left, "branch "+b)
		}
	}
	// The protection must go first: a protected branch cannot be deleted.
	if p.prot {
		res, err := p.write(cctx, r.admin, http.MethodDelete, "/branches/"+branchPath(p.probe)+"/protection", nil)
		if !gone(res, err) {
			left = append(left, "protection of branch "+p.probe)
		}
	}
	res, err := p.write(cctx, r.admin, http.MethodDelete, "/git/refs/heads/"+refPath(p.probe), nil)
	if !gone(res, err) {
		left = append(left, "branch "+p.probe)
	}
	st.assert("cleanup", len(left) == 0, ifElse(len(left) == 0, "probe branches, protection and pull request removed",
		"delete manually: "+strings.Join(left, ", ")))
}
