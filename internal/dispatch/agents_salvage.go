package dispatch

import (
	"context"
	"errors"
	"os"
	"slices"
)

// What happened to the work of a run that did not deliver, as the next agent reads it.
const (
	savedNew      = "its changes are committed on this branch"
	savedNone     = "it left no new changes"
	savedRejected = "its changes were not kept because they did not pass the delivery checks"
)

// saveFailedWork commits the tree of a failed Engineer run to its branch, after the checks of a delivery. Work
// that does not pass is dropped, and the run says why. It reports false when the run is already ending for
// another cause, such as a control applied meanwhile.
func (s *Service) saveFailedWork(ctx context.Context, c card, r *record, ck checkout) (bool, error) {
	x := r.Active
	run := &r.Runs[len(r.Runs)-1]
	notKept := func(note, saved string) {
		kept := false
		run.WorkSaved, run.WorkNote, x.Work.Saved = &kept, note, saved
	}
	reject := func(why string) {
		notKept("O trabalho não foi guardado: "+why+".", savedRejected)
		// There is nothing on the branch to correct an answer about.
		x.Failure.Correction = nil
	}
	outside := func() (bool, error) {
		reject("a branch ou o PR mudou fora da Factory")
		x.Failure.Block = reasonBranch
		return true, nil
	}
	if _, err := os.Lstat(ck.private); errors.Is(err, os.ErrNotExist) {
		reject("a cópia de trabalho não existe mais")
		return true, nil
	}
	base, err := s.g.defaultBranch(ctx, c.repo)
	if err != nil {
		return false, err
	}
	if base != x.Base {
		return outside()
	}
	p, err := s.g.findPull(ctx, c.repo, r.branchName(c.issue.Number), base, s.cfg.AppBot)
	if errors.Is(err, errUnsafePull) {
		return outside()
	}
	if err != nil {
		return false, err
	}
	known := []string{r.Head, x.Commit, r.UnpublishedHead}
	if (p == nil && r.Pull != 0) || (p != nil && (p.State != "open" || !slices.Contains(known, p.Head.SHA) || (r.Pull != 0 && r.Pull != p.Number))) {
		return outside()
	}
	token, err := s.g.token(ctx, c.repo)
	if err != nil {
		return false, err
	}
	if x.Commit == "" {
		commit, err := ck.importChange(ctx, x.Parent, c.issue.Number)
		var secret secretChangeError
		switch {
		case errors.Is(err, errUnsafeTree):
			reject("há arquivos protegidos, links, submódulos ou tamanho acima do limite")
			return true, nil
		case errors.As(err, &secret):
			reject("há uma possível credencial em " + cleanOwnerText(secret.path, 300))
			return true, nil
		case errors.Is(err, errSecretChange):
			reject("há uma possível credencial")
			return true, nil
		case errors.Is(err, errEmptyChange):
			notKept("O agente não deixou mudanças novas.", savedNone)
			return true, nil
		case err != nil:
			return false, err
		}
		x.Commit = commit
		if err := s.save(); err != nil {
			return false, err
		}
	}
	sensitive, err := ck.sensitive(ctx, token, base, x.Commit, x.Parent)
	if err != nil {
		reject("a política de caminhos sensíveis da branch padrão está indisponível ou inválida")
		return true, nil
	}
	fresh, err := s.controlHold(ctx, c, r)
	if err != nil || r.Active == nil || (r.Active.Stopped && !r.Active.Stopping) {
		return false, err
	}
	c = fresh
	if sensitive && !c.item.Sensitive {
		if err := s.labels(ctx, c, "", []string{"sensitive"}, nil); err != nil {
			return false, err
		}
		r.task().ReadyDigest = ""
		reject("o diff toca caminhos sensíveis")
		x.Failure.Block = reasonSensitive
		return true, nil
	}
	digest, err := s.authorizedReady(ctx, c, r.task())
	if errors.Is(err, errUntrusted) || (err == nil && (digest != x.Digest || c.item.Stage != "in-progress")) {
		reject("a issue ou a aprovação mudou depois que a execução começou")
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if p != nil && !p.Draft {
		// Unfinished work never sits on a pull request that looks ready.
		if err := s.ensureDraft(ctx, c.repo, p, r); err != nil {
			return false, err
		}
		if r.DraftUnsupported {
			reject("o PR não pode voltar a rascunho")
			return true, nil
		}
		fresh, err = s.controlHold(ctx, c, r)
		if err != nil || r.Active == nil || (r.Active.Stopped && !r.Active.Stopping) {
			return false, err
		}
	}
	if p != nil && (r.ReviewedHead != "" || r.Review != "" || r.PullChecks != "pending") {
		r.ReviewedHead, r.Review, r.PullChecks = "", "", "pending"
		if err := s.save(); err != nil {
			return false, err
		}
	}
	err = ck.push(ctx, token, r.branchName(c.issue.Number), r.Head, x.Commit, r.UnpublishedHead)
	if errors.Is(err, errBranchChanged) {
		return outside()
	}
	if err != nil {
		return false, err
	}
	r.UnpublishedHead = x.Commit
	provider, model := x.Result.Provider, x.Result.Model
	r.task().addAuthor(x.Work.Agent.Provider, x.Work.Agent.Model)
	if provider != "" {
		r.task().addAuthor(provider, model)
	}
	kept := true
	run.WorkSaved, run.WorkNote, x.Work.Saved = &kept, "O trabalho desta execução está guardado na branch.", savedNew
	if fc := x.Failure.Correction; fc != nil && r.Head != "" {
		fc.Parent = x.Commit
	}
	return true, s.save()
}
