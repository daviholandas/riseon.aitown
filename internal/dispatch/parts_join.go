package dispatch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/daviholandas/riseon.aitown/internal/board"
	"github.com/daviholandas/riseon.aitown/internal/store"
)

// The task branch: accepted parts are joined into it one at a time by a merge the factory makes, and when every
// part is joined the item goes on with one pull request. Each step that changes GitHub records what it is about
// to do first, or finds what it did before, so it can be repeated after a crash. The branch is never forced.

// pushTaskBranch creates the task branch at the commit the plan starts from.
func (s *Service) pushTaskBranch(ctx context.Context, c card, r *record) error {
	ck, remove, err := s.tempCheckout(ctx, c.repo)
	defer remove()
	if err != nil {
		return err
	}
	token, err := s.g.token(ctx, c.repo)
	if err != nil {
		return err
	}
	name := branch(c.issue.Number)
	remote, err := ck.remote(ctx, token, name)
	if err != nil {
		return err
	}
	switch remote {
	case r.Plan.Head:
	case "":
		base, err := s.g.defaultBranch(ctx, c.repo)
		if err != nil {
			return err
		}
		if _, err := git(ctx, ck.private, token, nil, "fetch", "--no-tags", joinDepth, ck.url, "refs/heads/"+base); err != nil {
			return err
		}
		if err := ck.push(ctx, token, name, "", r.Plan.Head, ""); errors.Is(err, errBranchChanged) {
			return s.block(ctx, c, r, reasonBranch)
		} else if err != nil {
			return err
		}
		crashPoint("task-branch")
	default:
		return s.block(ctx, c, r, reasonBranch)
	}
	r.Plan.Pushed = true
	s.phaseWake = true
	return s.save()
}

// joinNext joins the first accepted part. A part whose join has a conflict holds the others until it is solved.
func (s *Service) joinNext(ctx context.Context, c card, r *record) error {
	var next *planPart
	if intent := r.Plan.Join; intent != nil {
		next = r.part(intent.Part)
	} else if !slices.ContainsFunc(r.Plan.Parts, func(p *planPart) bool { return p.State == board.PartJoining }) {
		if n := slices.IndexFunc(r.Plan.Parts, func(p *planPart) bool { return p.State == board.PartAccepted }); n >= 0 {
			next = r.Plan.Parts[n]
		}
	}
	// The run that solves a conflict publishes its own merge.
	if next == nil || next.Work.Active != nil {
		return nil
	}
	fresh, err := s.readCard(ctx, c.repo, c.issue.Number)
	if err != nil {
		return err
	}
	if unitHold(fresh, r) != "" {
		return nil
	}
	name, part := branch(c.issue.Number), partBranchName(c.issue.Number, next.ID)
	ck, remove, err := s.tempCheckout(ctx, c.repo)
	defer remove()
	if err != nil {
		return err
	}
	token, err := s.g.token(ctx, c.repo)
	if err != nil {
		return err
	}
	remote, err := ck.remote(ctx, token, name)
	if err != nil {
		return err
	}
	if intent := r.Plan.Join; intent != nil {
		if remote == intent.Commit {
			return s.joined(r, next, intent.Commit)
		}
		// The merge was not published: make it again.
		r.Plan.Join = nil
	}
	if remote != r.Plan.Head {
		return s.block(ctx, c, r, reasonBranch)
	}
	head := next.Work.branchHead()
	if err := ck.prepareMerge(ctx, token, name, part, r.Plan.Head, head); errors.Is(err, errBranchChanged) {
		return s.block(ctx, c, r, reasonBranch)
	} else if err != nil {
		return err
	}
	tree, clean, err := ck.mergeTree(ctx, r.Plan.Head, head)
	if err != nil {
		return err
	}
	if !clean {
		next.set(board.PartJoining)
		s.phaseWake = true
		return s.save()
	}
	commit, err := ck.commitTree(ctx, tree, fmt.Sprintf("Factory join of part %s for issue #%d", next.ID, c.issue.Number), r.Plan.Head, head)
	if err != nil {
		return err
	}
	r.Plan.Join = &joinIntent{Part: next.ID, Parent: r.Plan.Head, Commit: commit}
	if err := s.save(); err != nil {
		return err
	}
	if err := ck.push(ctx, token, name, r.Plan.Head, commit, ""); errors.Is(err, errBranchChanged) {
		r.Plan.Join = nil
		return s.block(ctx, c, r, reasonBranch)
	} else if err != nil {
		return err
	}
	crashPoint("joined")
	return s.joined(r, next, commit)
}

// joined records a part as part of the task branch.
func (s *Service) joined(r *record, p *planPart, commit string) error {
	r.Plan.Head, r.Plan.Join = commit, nil
	if r.Pull != 0 {
		// The head of the pull request changed: what was checked and reviewed was another.
		r.Head, r.PullChecks = commit, "pending"
		r.clearReviews()
	} else {
		r.UnpublishedHead = commit
	}
	p.set(board.PartJoined)
	s.phaseWake = true
	return s.save()
}

// deliverJoin takes the answer of the run that solved the conflicts of a join.
func (s *Service) deliverJoin(ctx context.Context, c card, r *record, ck checkout, output roleOutput) error {
	x, item, p := r.Active, r.parent, r.own
	run := &r.Runs[len(r.Runs)-1]
	reportAnswer(run, output)
	if output.blocked {
		run.BlockedReason = cleanOwnerText(output.blockedReason, 2000)
		return s.partAsked(ctx, c, r)
	}
	ours, theirs := x.Join.Parent, x.Join.Commit
	name := branch(c.issue.Number)
	token, err := s.g.token(ctx, c.repo)
	if err != nil {
		return err
	}
	if x.Phase == "returned" {
		commit, err := ck.importChange(ctx, x.Parent, c.issue.Number)
		var secret secretChangeError
		switch {
		case errors.Is(err, errUnsafeTree):
			return s.finish(ctx, c, r, "failed", reasonUnsafe)
		case errors.As(err, &secret), errors.Is(err, errSecretChange):
			return s.finish(ctx, c, r, "failed", reasonSecretChange)
		case errors.Is(err, errEmptyChange):
			// A conflict without markers, such as a file one side removed, may need no change.
			commit = x.Parent
		case err != nil:
			return err
		}
		left, err := ck.hasMarkers(ctx, commit, ours, theirs)
		if err != nil {
			return err
		}
		if left {
			return s.failRun(ctx, c, r, deliveryFailure(*x.Work.Agent, "deixou marcas de conflito no resultado"))
		}
		tree, err := git(ctx, ck.private, "", nil, "rev-parse", commit+"^{tree}")
		if err != nil {
			return err
		}
		x.Commit, err = ck.commitTree(ctx, string(tree[:len(tree)-1]), fmt.Sprintf("Factory join of part %s for issue #%d", p.ID, c.issue.Number), ours, theirs)
		if err != nil {
			return err
		}
		x.Phase = "publish"
		if err := s.save(); err != nil {
			return err
		}
		s.phaseWake = true
		return nil
	}
	sensitive, err := ck.sensitive(ctx, token, x.Base, x.Commit, ours)
	if err != nil {
		return s.finish(ctx, c, r, "failed", reasonSensitivePolicy)
	}
	c, ok, err := s.stillTrusted(ctx, c, r, sensitive)
	if err != nil || !ok {
		return err
	}
	// The intent lets the branch check of the item accept the new head before it is recorded.
	item.Plan.Join = &joinIntent{Part: p.ID, Parent: ours, Commit: x.Commit}
	if err := s.save(); err != nil {
		return err
	}
	if err := ck.push(ctx, token, name, ours, x.Commit, ""); errors.Is(err, errBranchChanged) {
		item.Plan.Join = nil
		return s.finish(ctx, c, r, "failed", reasonBranch)
	} else if err != nil {
		return err
	}
	crashPoint("conflict-joined")
	item.addAuthor(x.Work.Agent.Provider, x.Work.Agent.Model)
	item.addAuthor(resultProvider(x), x.Result.Model)
	if err := s.joined(item, p, x.Commit); err != nil {
		return err
	}
	s.tracePhase(x.ID, "ok", "Publicado no GitHub")
	return s.finish(ctx, c, r, "succeeded", "")
}

// openPull opens the pull request of the task branch, as a draft where the repository allows it.
func (s *Service) openPull(ctx context.Context, c card, r *record, base string) error {
	title := "Factory: " + c.issue.Title
	body := "Refs #" + strconv.Itoa(c.issue.Number) + "\n\nThis pull request requires human merge."
	err := s.g.createPull(ctx, c.repo, title, branch(c.issue.Number), base, body, !r.DraftUnsupported)
	if errors.Is(err, errDraftUnsupported) {
		r.DraftUnsupported = true
		if err := s.save(); err != nil {
			return err
		}
		err = s.g.createPull(ctx, c.repo, title, branch(c.issue.Number), base, body, false)
	}
	return err
}

// finalizePlan opens the pull request of the joined parts. From here the item goes on as after one Engineer.
func (s *Service) finalizePlan(ctx context.Context, c card, r *record) error {
	if !slices.ContainsFunc(r.Plan.Parts, func(p *planPart) bool { return p.State == board.PartJoined }) {
		return s.block(ctx, c, r, reasonPartsFailed+": todas foram canceladas.")
	}
	fresh, err := s.readCard(ctx, c.repo, c.issue.Number)
	if err != nil {
		return err
	}
	if unitHold(fresh, r) != "" || fresh.item.Stage != "in-progress" {
		return nil
	}
	c = fresh
	if _, err := s.authorizedReady(ctx, c, r); errors.Is(err, errUntrusted) {
		return s.block(ctx, c, r, untrustedReason(err))
	} else if err != nil {
		return err
	}
	base, err := s.g.defaultBranch(ctx, c.repo)
	if err != nil {
		return err
	}
	name := branch(c.issue.Number)
	p, err := s.findPull(ctx, c.repo, name, base, r)
	if err == nil && p == nil {
		if err := s.openPull(ctx, c, r, base); err != nil {
			return err
		}
		crashPoint("pull-opened")
		p, err = s.findPull(ctx, c.repo, name, base, r)
	}
	if errors.Is(err, errUnsafePull) {
		return s.block(ctx, c, r, reasonBranch)
	}
	if err != nil {
		return err
	}
	if p == nil {
		return errors.New("waiting for the published pull request head")
	}
	if p.State != "open" || p.Head.SHA != r.Plan.Head {
		return s.block(ctx, c, r, reasonBranch)
	}
	r.Head, r.UnpublishedHead = r.Plan.Head, ""
	r.Provider = r.writer()
	if r.Pull != p.Number {
		s.tellLocked(ctx, store.Event{Task: key(c.repo, c.issue.Number), Kind: "pull_opened", Detail: eventDetail(map[string]int{"pull": p.Number})})
	}
	r.Pull, r.PullOpenedAt, r.PullChecks = p.Number, p.Created.UTC(), "pending"
	r.setCurrentRoundPR(p.Number)
	r.clearReviews()
	if r.InitialBase == "" {
		r.InitialBase = r.Plan.Base
	}
	if err := s.save(); err != nil {
		return err
	}
	if err := s.labels(ctx, c, "review", nil, nil); err != nil {
		return err
	}
	crashPoint("pull-labelled")
	r.Plan.Done = true
	s.phaseWake = true
	return s.save()
}

// writer is the provider of the latest agent that wrote a part of the change.
func (r *record) writer() string {
	var latest board.Run
	for _, run := range r.allRuns() {
		if run.Role == "engineer" && run.State == "succeeded" && run.Provider != "" && run.StartedAt.After(latest.StartedAt) {
			latest = run
		}
	}
	return latest.Provider
}

// retireBranches queues the branches of the parts of issue n for deletion.
func (r *record) retireBranches(n int) {
	for _, p := range r.Plan.Parts {
		if head := p.Work.branchHead(); head != "" {
			r.DeleteBranches = append(r.DeleteBranches, partBranch{partBranchName(n, p.ID), head})
			p.Work.Head, p.Work.UnpublishedHead = "", ""
		}
	}
}

// retirePlan puts a plan away when another replaces it. Its runs still count and its branches are deleted.
func (r *record) retirePlan(n int) {
	r.retireBranches(n)
	for _, p := range r.Plan.Parts {
		r.PastRuns = append(r.PastRuns, p.Work.Runs...)
	}
	r.Plan, r.Question = nil, ""
}

// deleteBranches removes the branches of parts that are not needed any more.
func (s *Service) deleteBranches(ctx context.Context, c card, r *record) error {
	ck, remove, err := s.tempCheckout(ctx, c.repo)
	defer remove()
	if err != nil {
		return err
	}
	token, err := s.g.token(ctx, c.repo)
	if err != nil {
		return err
	}
	for len(r.DeleteBranches) > 0 {
		b := r.DeleteBranches[0]
		if err := ck.deleteBranch(ctx, token, b.Name, b.Head); err != nil {
			return err
		}
		crashPoint("branch-deleted")
		r.DeleteBranches = r.DeleteBranches[1:]
		if err := s.save(); err != nil {
			return err
		}
	}
	return nil
}
