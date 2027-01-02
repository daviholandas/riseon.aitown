package dispatch

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// findPull returns the pull request of the current round, ignoring previously merged pull requests recorded in
// earlier rounds of r.
func (s *Service) findPull(ctx context.Context, repo, branchName, base string, r *record) (*pull, error) {
	return s.g.findPullSkipping(ctx, repo, branchName, base, s.cfg.AppBot, r.priorMergedPRs())
}

// resetBranchToBase builds and fast-forward pushes a commit whose tree equals the default branch and whose
// parents are [remote, baseHead]. Nothing is deleted and no force push is used. It returns ("", baseHead, nil)
// when the task branch does not exist on the remote.
func (s *Service) resetBranchToBase(ctx context.Context, repo string, number int, base string, nextRound int, ri *returnIntent) (newHead, baseHead string, err error) {
	ck, remove, err := s.tempCheckout(ctx, repo)
	if err != nil {
		return "", "", err
	}
	defer remove()
	token, err := s.g.token(ctx, repo)
	if err != nil {
		return "", "", err
	}
	branchName := branch(number)
	remote, err := ck.remote(ctx, token, branchName)
	if err != nil {
		return "", "", err
	}
	if ri.NewHead != "" && remote == ri.NewHead {
		return ri.NewHead, ri.BaseHead, nil
	}
	baseHead, err = ck.remote(ctx, token, base)
	if err != nil {
		return "", "", err
	}
	if baseHead == "" {
		return "", "", errors.New("default branch head unavailable")
	}
	if remote == "" {
		return "", baseHead, nil
	}
	if _, err := git(ctx, ck.private, token, nil, "fetch", "--no-tags", "--depth=1", ck.url, "refs/heads/"+base); err != nil {
		return "", "", err
	}
	treeOut, err := git(ctx, ck.private, "", nil, "rev-parse", "FETCH_HEAD^{tree}")
	if err != nil {
		return "", "", err
	}
	baseTree := strings.TrimSpace(string(treeOut))
	if !shaPattern.MatchString(baseTree) {
		return "", "", errors.New("invalid default branch tree")
	}
	if _, err := git(ctx, ck.private, token, nil, "fetch", "--no-tags", "--depth=1", ck.url, "refs/heads/"+branchName); err != nil {
		return "", "", err
	}
	msg := fmt.Sprintf("Reset branch for issue #%d round %d", number, nextRound)
	commit, err := ck.commitTree(ctx, baseTree, msg, remote, baseHead)
	if err != nil {
		return "", "", err
	}
	if !shaPattern.MatchString(commit) {
		return "", "", errors.New("invalid reset commit")
	}
	// Save the exact commit SHA before pushing so a crash after push is recognized as already done.
	ri.NewHead = commit
	ri.BaseHead = baseHead
	if err := s.save(); err != nil {
		return "", "", err
	}
	ref := "refs/heads/" + branchName
	// Normal push without force: guaranteed fast-forward because remote is parent 1.
	if _, err := git(ctx, ck.private, token, nil, "push", "--porcelain", "--no-verify", ck.url, commit+":"+ref); err != nil {
		return "", "", err
	}
	return commit, baseHead, nil
}
