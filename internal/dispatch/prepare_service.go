package dispatch

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
	"github.com/daviholandas/riseon.aitown/internal/fsx"
	"github.com/daviholandas/riseon.aitown/internal/store"
)

const (
	preparePRTitle = "Preparar repositório para a fábrica AI Town v2"
)

var prepareContractPaths = []string{
	"factory.yaml",
	"mise.toml",
	"AGENTS.md",
	"specs/README.md",
	".github/CODEOWNERS",
	".github/workflows/project.yml",
}

func (s *Service) buildPrepareViewLocked(r *PrepareRecord) PrepareView {
	cp := r.cloneView()
	checks := defaultProjectChecks
	var activePhase string
	if r.Active != nil {
		activePhase = r.Active.Phase
	}
	v := PrepareView{
		PrepareRecord: cp,
		FactoryCIRepo: s.cfg.FactoryCIRepo,
		FactoryCISHA:  s.cfg.FactoryCISHA,
		OwnerHandle:   s.cfg.Owner,
		ActivePhase:   activePhase,
	}
	if r.State == PrepareStateMerged || r.State == PrepareStatePROpen {
		v.BranchRulesSteps = branchRulesGuideSteps(r.DefaultBranch, checks)
	}
	return v
}

// ListPreparations returns open and recent repository preparations plus factory defaults.
func (s *Service) ListPreparations(_ context.Context) PrepareListView {
	s.prepareStore.mu.Lock()
	defer s.prepareStore.mu.Unlock()
	recs := slices.Clone(s.prepareStore.data.Records)
	slices.SortFunc(recs, func(a, b *PrepareRecord) int {
		aOpen := isOpenPreparationState(a.State)
		bOpen := isOpenPreparationState(b.State)
		if aOpen != bOpen {
			if aOpen {
				return -1
			}
			return 1
		}
		return b.UpdatedAt.Compare(a.UpdatedAt)
	})
	views := make([]PrepareView, 0, len(recs))
	openCount := 0
	for _, r := range recs {
		if r == nil {
			continue
		}
		if isOpenPreparationState(r.State) {
			openCount++
		}
		views = append(views, s.buildPrepareViewLocked(r))
	}
	tcs := make([]ToolchainOption, len(brightSandboxToolchains))
	for i, tc := range brightSandboxToolchains {
		tcs[i] = ToolchainOption{Name: tc.Name, Versions: slices.Clone(tc.Versions)}
	}
	return PrepareListView{
		Preparations:  views,
		OpenCount:     openCount,
		OpenLimit:     maxOpenPreparations,
		FactoryCIRepo: s.cfg.FactoryCIRepo,
		FactoryCISHA:  s.cfg.FactoryCISHA,
		Toolchains:    tcs,
	}
}

// GetPreparation returns the latest preparation record for a repository.
func (s *Service) GetPreparation(_ context.Context, rawRepo string) (PrepareView, error) {
	repo, err := s.validateOwnerRepoForPrepare(rawRepo)
	if err != nil {
		return PrepareView{}, err
	}
	s.prepareStore.mu.Lock()
	defer s.prepareStore.mu.Unlock()
	r := s.prepareStore.latestByRepoLocked(repo)
	if r == nil {
		return PrepareView{}, newPrepareError(ErrPrepareNotFound, PrepareErrOther, "Nenhuma preparação encontrada para este repositório.")
	}
	return s.buildPrepareViewLocked(r), nil
}

func (s *Service) validateOwnerRepoForPrepare(raw string) (string, error) {
	repo, err := s.validateOwnerRepo(raw)
	if err != nil {
		var pe *projectError
		if errors.As(err, &pe) {
			if errors.Is(pe.Kind, ErrProjectForbidden) {
				return "", newPrepareError(ErrPrepareForbidden, PrepareErrOther, pe.Message)
			}
			return "", newPrepareError(ErrPrepareValidation, PrepareErrOther, pe.Message)
		}
		return "", newPrepareError(ErrPrepareValidation, PrepareErrOther, "Nome de repositório inválido.")
	}
	return repo, nil
}

// StartPreparation creates a durable preparation record and queues a read-only diagnosis run.
func (s *Service) StartPreparation(ctx context.Context, rawRepo string) (PrepareView, error) {
	repo, err := s.validateOwnerRepoForPrepare(rawRepo)
	if err != nil {
		return PrepareView{}, err
	}
	s.mu.Lock()
	fatal := s.fatal != nil
	alreadyConnected := s.projects[repo].Repo != ""
	s.mu.Unlock()
	if fatal {
		return PrepareView{}, newPrepareError(ErrPrepareUnavail, PrepareErrOther, "Despachante indisponível.")
	}
	if alreadyConnected {
		return PrepareView{}, newPrepareError(ErrPrepareConflict, PrepareErrOther, "Este repositório já está conectado ao quadro.")
	}

	if availRepo, found, availErr := s.findAvailableRepo(ctx, repo); availErr == nil && found {
		s.g.setRepoInstallation(repo, availRepo.InstallationID)
	}
	meta, metaErr := s.g.getRepoMetadata(ctx, repo)
	if metaErr != nil {
		var renamed repoRenamedError
		if errors.As(metaErr, &renamed) {
			return PrepareView{}, newPrepareError(ErrPrepareConflict, PrepareErrOther, formatRenamedRepoMsg(renamed))
		}
		if metaErr == statusError(http.StatusNotFound) {
			return PrepareView{}, newPrepareError(ErrPrepareNotFound, PrepareErrOther, "Repositório não encontrado ou inacessível ao GitHub App.")
		}
		return PrepareView{}, newPrepareError(ErrPrepareUpstream, PrepareErrOther, "Não foi possível consultar o repositório no GitHub.")
	}
	if meta.Owner.Login != "" && !strings.EqualFold(meta.Owner.Login, s.cfg.Owner) {
		return PrepareView{}, newPrepareError(ErrPrepareForbidden, PrepareErrOther, fmt.Sprintf("Apenas repositórios de %s podem ser preparados aqui.", s.cfg.Owner))
	}
	if meta.Archived || meta.Disabled {
		return PrepareView{}, newPrepareError(ErrPrepareConflict, PrepareErrOther, "Repositórios arquivados ou desabilitados não podem ser preparados.")
	}
	if !branchPattern.MatchString(meta.DefaultBranch) || strings.HasPrefix(meta.DefaultBranch, "factory/") {
		return PrepareView{}, newPrepareError(ErrPrepareValidation, PrepareErrOther, "A branch padrão do repositório é inválida ou reservada pela fábrica.")
	}

	// Refuse starting if an existing preparation is open for this repo or global cap reached.
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prepareStore.mu.Lock()
	defer s.prepareStore.mu.Unlock()

	if existing := s.prepareStore.openByRepoLocked(repo); existing != nil {
		return PrepareView{}, newPrepareError(ErrPrepareConflict, PrepareErrOther, "Já existe uma preparação em andamento para este repositório.")
	}
	if s.prepareStore.openCountLocked() >= maxOpenPreparations {
		return PrepareView{}, newPrepareError(ErrPrepareLimit, PrepareErrOther, fmt.Sprintf("Limite de %d preparações abertas atingido. Conclua ou cancele uma antes de iniciar outra.", maxOpenPreparations))
	}

	now := utcNow()
	rec := &PrepareRecord{
		ID:            strings.ToLower(rand.Text()),
		Repo:          repo,
		DefaultBranch: meta.DefaultBranch,
		State:         PrepareStateDiagnosing,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := s.startDiagnosisRunLocked(rec, "", nil); err != nil {
		return PrepareView{}, err
	}
	s.prepareStore.data.Records = append(s.prepareStore.data.Records, rec)
	ev := eventFromContext(ctx, store.Event{
		Kind:   "preparation_started",
		Detail: eventDetail(map[string]string{"repo": repo}),
	})
	if err := s.prepareStore.saveLocked(ev); err != nil {
		return PrepareView{}, newPrepareError(ErrPrepareUnavail, PrepareErrOther, "Não foi possível salvar a preparação no disco.")
	}
	slog.Info("preparation started", "repo", repo, "prep_id", rec.ID, "default_branch", meta.DefaultBranch)
	view := s.buildPrepareViewLocked(rec)
	s.signalWake()
	return view, nil
}

// startDiagnosisRunLocked creates a new diagnosis run execution on rec.
// Caller must hold both s.mu and s.prepareStore.mu.
func (s *Service) startDiagnosisRunLocked(rec *PrepareRecord, prevRaw string, problems []board.RunProblem) error {
	prepActive, prepPrev := s.prepareStore.activeRunStatsLocked()
	if !s.canStartWithPrep(prepActive, prepPrev) {
		return newPrepareError(ErrPrepareConflict, PrepareErrOther, "Sem vaga disponível ou limite diário atingido. Tente novamente em instantes.")
	}
	agent, models, err := s.diagnosisAgentLocked()
	if err != nil {
		return err
	}
	day := utcNow().Format(time.DateOnly)
	b := s.state.data.Days[day]
	runID := strings.ToLower(rand.Text())
	startedAt := utcNow()
	rec.Active = &prepareExecution{
		ID:     runID,
		Phase:  "prepare",
		Base:   rec.DefaultBranch,
		Models: models,
		Agent:  agent,
	}
	rec.CorrectionPrev = prevRaw
	rec.CorrectionProblems = problems
	rec.State = PrepareStateDiagnosing
	rec.ErrorKind = ""
	rec.Error = ""
	rec.ErrorActions = nil
	rec.FailedState = ""
	rec.UpdatedAt = startedAt
	rec.Runs = append(rec.Runs, board.Run{
		ID:        runID,
		Role:      "lead",
		State:     "queued",
		Attempt:   len(rec.Runs) + 1,
		StartedAt: startedAt,
	})
	if agent != nil {
		run := &rec.Runs[len(rec.Runs)-1]
		run.CLI, run.Provider, run.Model = agent.CLI, agent.Provider, agent.Model
		if isRuntimeCLI(agent.CLI) {
			s.routes.add(runID)
		}
	}
	b.Runs++
	b.Tokens += s.cfg.RunTokenReserve
	s.state.data.Days[day] = b
	if err := s.save(); err != nil {
		rec.Active = nil
		rec.Runs = rec.Runs[:len(rec.Runs)-1]
		b.Runs--
		b.Tokens -= s.cfg.RunTokenReserve
		s.state.data.Days[day] = b
		return newPrepareError(ErrPrepareUnavail, PrepareErrOther, "Não foi possível reservar cota no despachante.")
	}
	s.tracePhase(runID, "info", "Na fila para diagnóstico")
	return nil
}

// RetryPreparation restarts diagnosis for a failed preparation.
func (s *Service) RetryPreparation(_ context.Context, rawRepo string) (PrepareView, error) {
	repo, err := s.validateOwnerRepoForPrepare(rawRepo)
	if err != nil {
		return PrepareView{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prepareStore.mu.Lock()
	defer s.prepareStore.mu.Unlock()

	rec := s.prepareStore.latestByRepoLocked(repo)
	if rec == nil {
		return PrepareView{}, newPrepareError(ErrPrepareNotFound, PrepareErrOther, "Nenhuma preparação encontrada para este repositório.")
	}
	if rec.State != PrepareStateFailed {
		return PrepareView{}, newPrepareError(ErrPrepareConflict, PrepareErrOther, "Apenas preparações com falha podem ser retomadas aqui.")
	}
	if rec.ErrorKind == PrepareErrWorkflowsPermission || rec.ErrorKind == PrepareErrBranchConflict {
		// Return to choices so owner can retry opening the PR after fixing permission/conflict.
		rec.State = PrepareStateChoices
		rec.ErrorKind = ""
		rec.Error = ""
		rec.ErrorActions = nil
		rec.FailedState = ""
		rec.UpdatedAt = utcNow()
		if err := s.prepareStore.saveLocked(); err != nil {
			return PrepareView{}, newPrepareError(ErrPrepareUnavail, PrepareErrOther, "Não foi possível salvar a preparação.")
		}
		return s.buildPrepareViewLocked(rec), nil
	}
	if s.prepareStore.openCountLocked() >= maxOpenPreparations {
		return PrepareView{}, newPrepareError(ErrPrepareLimit, PrepareErrOther, fmt.Sprintf("Limite de %d preparações abertas atingido.", maxOpenPreparations))
	}
	rec.CorrectionUsed = false
	if err := s.startDiagnosisRunLocked(rec, "", nil); err != nil {
		return PrepareView{}, err
	}
	if err := s.prepareStore.saveLocked(); err != nil {
		return PrepareView{}, newPrepareError(ErrPrepareUnavail, PrepareErrOther, "Não foi possível salvar a preparação.")
	}
	view := s.buildPrepareViewLocked(rec)
	s.signalWake()
	return view, nil
}

// CancelPreparation stops any active diagnosis run (outside s.mu) and marks the preparation cancelled.
// The run stays in VanishedRuns (holding its concurrency slot and keeping its checkout) until the
// runner confirms stop, either immediately here or on a subsequent tick.
func (s *Service) CancelPreparation(ctx context.Context, rawRepo string) (PrepareView, error) {
	repo, err := s.validateOwnerRepoForPrepare(rawRepo)
	if err != nil {
		return PrepareView{}, err
	}
	s.prepareStore.mu.Lock()
	rec := s.prepareStore.openByRepoLocked(repo)
	if rec == nil {
		s.prepareStore.mu.Unlock()
		return PrepareView{}, newPrepareError(ErrPrepareNotFound, PrepareErrOther, "Nenhuma preparação em andamento para este repositório.")
	}
	var stopID string
	if rec.Active != nil {
		stopID = rec.Active.ID
		rec.Active.Stopped = true
		if !slices.Contains(rec.VanishedRuns, stopID) {
			rec.VanishedRuns = append(rec.VanishedRuns, stopID)
		}
		rec.Active = nil
	}
	rec.State = PrepareStateCancelled
	rec.PendingFiles = nil
	rec.CorrectionPrev = ""
	rec.UpdatedAt = utcNow()
	ev := eventFromContext(ctx, store.Event{
		Kind:   "preparation_cancelled",
		Detail: eventDetail(map[string]string{"repo": repo}),
	})
	if err := s.prepareStore.saveLocked(ev); err != nil {
		slog.Error("failed to save cancelled preparation", "repo", repo, "error", err)
		s.prepareStore.mu.Unlock()
		return PrepareView{}, newPrepareError(ErrPrepareUnavail, PrepareErrOther, "Não foi possível salvar o cancelamento.")
	}
	view := s.buildPrepareViewLocked(rec)
	s.prepareStore.mu.Unlock()

	if stopID != "" {
		s.tryCleanPrepVanishedRun(ctx, repo, stopID)
	}
	slog.Info("preparation cancelled", "repo", repo, "stop_run_id", stopID)
	return view, nil
}

// tryCleanPrepVanishedRun asks the runner to stop runID and cleans up its checkout,
// VanishedRuns entry, and daily token accounting ONLY once the runner confirms stop
// or reports the receipt missing. Returns true when cleanup completed.
func (s *Service) tryCleanPrepVanishedRun(ctx context.Context, repo, runID string) bool {
	receipt, err := s.runnerFor(runID).call(ctx, "DELETE", runID, nil)
	if err != nil && !errors.Is(err, errRunnerMissing) {
		slog.Warn("preparation runner stop not confirmed yet", "repo", repo, "run_id", runID, "error", err)
		return false
	}
	if err == nil && (receipt.State == "queued" || receipt.State == "running") {
		return false
	}
	s.removeCheckoutDirs(card{repo: repo}, runID)

	hasReceipt := err == nil
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prepareStore.mu.Lock()
	defer s.prepareStore.mu.Unlock()

	stateDirty := false
	prepDirty := false
	now := utcNow()
	for _, r := range s.prepareStore.data.Records {
		if r == nil || r.Repo != repo || !slices.Contains(r.VanishedRuns, runID) {
			continue
		}
		for i := range r.Runs {
			if r.Runs[i].ID == runID {
				run := &r.Runs[i]
				if hasReceipt {
					s.account(run, receipt)
					stateDirty = true
					if providerLabel(receipt.Provider) != "" {
						run.Provider = receipt.Provider
					}
					if receipt.State == "succeeded" && receipt.Model != "" && validProvider("lead", receipt.Provider, receipt.Model) {
						run.Model = receipt.Model
					}
					run.State = receipt.State
				} else {
					run.State = "stopped"
				}
				if run.FinishedAt == nil {
					run.FinishedAt = &now
				}
				break
			}
		}
		r.VanishedRuns = slices.DeleteFunc(r.VanishedRuns, func(id string) bool { return id == runID })
		r.UpdatedAt = now
		prepDirty = true
	}
	if stateDirty {
		if saveErr := s.save(); saveErr != nil {
			slog.Error("failed to save dispatcher budget after stopped preparation run", "repo", repo, "run_id", runID, "error", saveErr)
			return false
		}
	}
	if prepDirty {
		if saveErr := s.prepareStore.saveLocked(); saveErr != nil {
			slog.Error("failed to save preparations after vanished run cleanup", "repo", repo, "run_id", runID, "error", saveErr)
			return false
		}
	}
	return true
}

// readExistingContractFiles reads existing contract files on the default branch without modifying anything.
func (s *Service) readExistingContractFiles(ctx context.Context, repo, branch string) map[string]existingFileState {
	out := make(map[string]existingFileState, len(prepareContractPaths))
	for _, p := range prepareContractPaths {
		var limit int64 = maxContractFileBytes
		switch p {
		case "AGENTS.md":
			limit = maxAgentsFileBytes
		case ".github/CODEOWNERS":
			limit = maxCodeownersBytes
		}
		raw, _, err := s.g.getRepoFile(ctx, repo, branch, p, limit)
		switch {
		case err == nil:
			out[p] = existingFileState{
				Exists:   true,
				Regular:  true,
				Readable: true,
				Content:  string(raw),
			}
		case err == statusError(http.StatusNotFound):
			out[p] = existingFileState{Exists: false}
		case errors.Is(err, errNotRegularFile):
			out[p] = existingFileState{Exists: true, Regular: false, Reason: fmt.Sprintf("%s já existe e não é um arquivo comum (link simbólico, diretório ou submódulo).", p)}
		case errors.Is(err, errFileTooLarge):
			out[p] = existingFileState{Exists: true, Regular: true, Readable: false, Reason: fmt.Sprintf("%s ultrapassa o tamanho máximo permitido.", p)}
		default:
			out[p] = existingFileState{Exists: true, Regular: true, Readable: false, Reason: fmt.Sprintf("Não foi possível ler %s na branch padrão.", p)}
		}
	}
	return out
}

// PreviewPreparation validates owner choices, builds generated files, merges/detects conflicts,
// computes the full unified diff, and runs the readiness self-check.
func (s *Service) PreviewPreparation(ctx context.Context, rawRepo string, choices PrepareChoices) (PrepareView, error) {
	repo, err := s.validateOwnerRepoForPrepare(rawRepo)
	if err != nil {
		return PrepareView{}, err
	}
	if choices.FactoryCIRepo == "" {
		choices.FactoryCIRepo = s.cfg.FactoryCIRepo
	}
	if choices.FactoryCISHA == "" {
		choices.FactoryCISHA = s.cfg.FactoryCISHA
	}
	if err := validatePrepareChoices(&choices); err != nil {
		return PrepareView{}, newPrepareError(ErrPrepareValidation, PrepareErrOther, err.Error())
	}

	s.prepareStore.mu.Lock()
	rec := s.prepareStore.openByRepoLocked(repo)
	if rec == nil {
		s.prepareStore.mu.Unlock()
		return PrepareView{}, newPrepareError(ErrPrepareNotFound, PrepareErrOther, "Nenhuma preparação em andamento para este repositório.")
	}
	if rec.State != PrepareStateChoices && rec.State != PrepareStateFailed {
		s.prepareStore.mu.Unlock()
		return PrepareView{}, newPrepareError(ErrPrepareConflict, PrepareErrOther, "As escolhas só podem ser editadas antes de abrir o PR de adoção.")
	}
	if rec.State == PrepareStateFailed && rec.ErrorKind == PrepareErrUnsupported {
		s.prepareStore.mu.Unlock()
		return PrepareView{}, newPrepareError(ErrPrepareConflict, PrepareErrUnsupported, "Este repositório não é suportado para preparação automática.")
	}
	if len(rec.MissingToolchains) > 0 {
		s.prepareStore.mu.Unlock()
		return PrepareView{}, newPrepareError(ErrPrepareConflict, PrepareErrMissingToolchain, "Ainda há toolchains ausentes no inventário do sandbox.")
	}
	startID := rec.ID
	startState := rec.State
	defaultBranch := rec.DefaultBranch
	resolvedTools := slices.Clone(rec.ToolchainMatches)
	s.prepareStore.mu.Unlock()

	baseSHA, exists, err := s.g.getBranchRefSHA(ctx, repo, defaultBranch)
	if err != nil || !exists {
		return PrepareView{}, newPrepareError(ErrPrepareUpstream, PrepareErrOther, "Não foi possível consultar a branch padrão no GitHub.")
	}
	existing := s.readExistingContractFiles(ctx, repo, defaultBranch)
	preview, pending, err := buildPreparationPreview(defaultBranch, baseSHA, choices, resolvedTools, existing)
	if err != nil {
		return PrepareView{}, newPrepareError(ErrPrepareValidation, PrepareErrOther, err.Error())
	}

	s.prepareStore.mu.Lock()
	defer s.prepareStore.mu.Unlock()
	rec = s.prepareStore.latestByRepoLocked(repo)
	if rec == nil || rec.ID != startID || rec.State != startState ||
		(rec.State != PrepareStateChoices && !(rec.State == PrepareStateFailed && rec.ErrorKind != PrepareErrUnsupported)) ||
		len(rec.MissingToolchains) > 0 {
		return PrepareView{}, newPrepareError(ErrPrepareConflict, PrepareErrOther, "A preparação mudou de estado durante a prévia. Atualize a tela antes de continuar.")
	}
	rec.Choices = &choices
	rec.Preview = &preview
	rec.PendingFiles = pending
	rec.State = PrepareStateChoices
	rec.ErrorKind = ""
	rec.Error = ""
	rec.ErrorActions = nil
	rec.UpdatedAt = utcNow()
	if err := s.prepareStore.saveLocked(); err != nil {
		slog.Error("failed to save preparation preview", "repo", repo, "error", err)
		return PrepareView{}, newPrepareError(ErrPrepareUnavail, PrepareErrOther, "Não foi possível salvar a prévia.")
	}
	return s.buildPrepareViewLocked(rec), nil
}

// OpenPreparationPR opens the single idempotent adoption PR from factory/prepare after owner confirmation.
func (s *Service) OpenPreparationPR(ctx context.Context, rawRepo, diffHash string, confirm bool) (PrepareView, error) {
	if !confirm {
		return PrepareView{}, newPrepareError(ErrPrepareValidation, PrepareErrOther, "Confirme a revisão do diff antes de abrir o PR de adoção.")
	}
	repo, err := s.validateOwnerRepoForPrepare(rawRepo)
	if err != nil {
		return PrepareView{}, err
	}

	s.prepareStore.mu.Lock()
	if s.prepareStore.opening == nil {
		s.prepareStore.opening = map[string]bool{}
	}
	if s.prepareStore.opening[repo] {
		s.prepareStore.mu.Unlock()
		return PrepareView{}, newPrepareError(ErrPrepareConflict, PrepareErrOther, "Abertura de PR já está em andamento para este repositório.")
	}
	rec := s.prepareStore.openByRepoLocked(repo)
	if rec == nil {
		s.prepareStore.mu.Unlock()
		return PrepareView{}, newPrepareError(ErrPrepareNotFound, PrepareErrOther, "Nenhuma preparação em andamento para este repositório.")
	}
	if rec.State == PrepareStatePROpen && rec.PR != nil {
		view := s.buildPrepareViewLocked(rec)
		s.prepareStore.mu.Unlock()
		return view, nil
	}
	if rec.State != PrepareStateChoices || rec.Preview == nil {
		s.prepareStore.mu.Unlock()
		return PrepareView{}, newPrepareError(ErrPrepareConflict, PrepareErrOther, "Gere e revise a prévia antes de abrir o PR.")
	}
	if rec.Preview.HasConflicts {
		s.prepareStore.mu.Unlock()
		return PrepareView{}, newPrepareError(ErrPrepareConflict, PrepareErrOther, "Resolva todos os conflitos de arquivos existentes antes de abrir o PR.")
	}
	if !rec.Preview.SelfCheckOK {
		s.prepareStore.mu.Unlock()
		return PrepareView{}, newPrepareError(ErrPrepareValidation, PrepareErrOther, "Os arquivos gerados não passaram na verificação do contrato: "+strings.Join(rec.Preview.SelfCheckErrors, "; "))
	}
	if diffHash == "" || diffHash != rec.Preview.DiffHash {
		s.prepareStore.mu.Unlock()
		return PrepareView{}, newPrepareError(ErrPrepareConflict, PrepareErrOther, "O diff foi atualizado. Revise a prévia atual antes de confirmar.")
	}
	if len(rec.PendingFiles) == 0 {
		s.prepareStore.mu.Unlock()
		return PrepareView{}, newPrepareError(ErrPrepareValidation, PrepareErrOther, "Não há alterações pendentes para abrir um PR.")
	}
	s.prepareStore.opening[repo] = true
	defer func() {
		s.prepareStore.mu.Lock()
		delete(s.prepareStore.opening, repo)
		s.prepareStore.mu.Unlock()
	}()
	startID := rec.ID
	defaultBranch := rec.DefaultBranch
	baseSHA := rec.Preview.BaseSHA
	files := make(map[string]string, len(rec.PendingFiles))
	for k, v := range rec.PendingFiles {
		files[k] = v
	}
	var knownPR *PreparePR
	if rec.PR != nil {
		cp := *rec.PR
		knownPR = &cp
	}
	s.prepareStore.mu.Unlock()

	// Check current base SHA and branch/PR existence for idempotency and tamper detection.
	curBaseSHA, baseExists, err := s.g.getBranchRefSHA(ctx, repo, defaultBranch)
	if err != nil || !baseExists {
		return PrepareView{}, newPrepareError(ErrPrepareUpstream, PrepareErrOther, "Não foi possível verificar a branch padrão no GitHub.")
	}
	if curBaseSHA != baseSHA {
		return PrepareView{}, newPrepareError(ErrPrepareConflict, PrepareErrBranchConflict, "A branch padrão avançou depois da prévia. Gere a prévia novamente antes de abrir o PR.")
	}

	existingSHA, branchExists, err := s.g.getBranchRefSHA(ctx, repo, prepareBranchName)
	if err != nil {
		return PrepareView{}, newPrepareError(ErrPrepareUpstream, PrepareErrOther, "Não foi possível verificar a branch de adoção no GitHub.")
	}
	existingPulls, err := s.g.listPreparePulls(ctx, repo, prepareBranchName)
	if err != nil {
		return PrepareView{}, newPrepareError(ErrPrepareUpstream, PrepareErrOther, "Não foi possível consultar pull requests existentes no GitHub.")
	}

	// Look for an existing PR owned by our bot matching our known commit SHA.
	for _, p := range existingPulls {
		if !p.Head.matches(repo, prepareBranchName) {
			continue
		}
		if p.State == "open" && strings.EqualFold(p.User.Login, s.cfg.AppBot) && knownPR != nil && p.Head.SHA == knownPR.CommitSHA && knownPR.DiffHash == diffHash {
			s.prepareStore.mu.Lock()
			defer s.prepareStore.mu.Unlock()
			if cur := s.prepareStore.openByRepoLocked(repo); cur != nil && cur.ID == startID && (cur.State == PrepareStateChoices || cur.State == PrepareStatePROpen) {
				cur.State = PrepareStatePROpen
				cur.PR = &PreparePR{
					Number:    p.Number,
					URL:       "https://github.com/" + repo + "/pull/" + fmt.Sprintf("%d", p.Number),
					Branch:    prepareBranchName,
					Base:      defaultBranch,
					BaseSHA:   baseSHA,
					CommitSHA: p.Head.SHA,
					TreeSHA:   knownPR.TreeSHA,
					DiffHash:  diffHash,
					State:     "open",
					OpenedAt:  p.Created.UTC(),
				}
				cur.PendingFiles = nil
				cur.UpdatedAt = utcNow()
				if saveErr := s.prepareStore.saveLocked(); saveErr != nil {
					slog.Error("failed to save existing preparation PR", "repo", repo, "pr", p.Number, "error", saveErr)
					return PrepareView{}, newPrepareError(ErrPrepareUnavail, PrepareErrOther, "Não foi possível salvar o PR existente.")
				}
				return s.buildPrepareViewLocked(cur), nil
			}
			return PrepareView{}, newPrepareError(ErrPrepareConflict, PrepareErrOther, "A preparação mudou de estado durante a abertura do PR.")
		}
		// Any other open or externally altered PR on factory/prepare refuses overwrite.
		if p.State == "open" {
			msg := "Já existe um pull request aberto na branch factory/prepare alterado fora desta preparação. Feche ou renomeie-o antes de continuar."
			recView, saveErr := s.recordPrepareFailure(repo, startID, PrepareErrBranchConflict, msg,
				[]string{"Revise o PR existente em factory/prepare no GitHub.", "Feche o PR ou apague a branch caso não seja mais necessária, depois clique em Tentar novamente."},
				"")
			if saveErr != nil {
				return PrepareView{}, newPrepareError(ErrPrepareUnavail, PrepareErrOther, "Não foi possível salvar a falha da preparação.")
			}
			return recView, &prepareError{
				Sentinel:    ErrPrepareConflict,
				Kind:        PrepareErrBranchConflict,
				Message:     msg,
				Preparation: &recView,
			}
		}
	}

	var commitSHA, treeSHA string
	switch {
	case branchExists && knownPR != nil && knownPR.CommitSHA == existingSHA && knownPR.DiffHash == diffHash:
		// Same confirmed diff and same commit we created: resume PR creation idempotently.
		commitSHA = existingSHA
		treeSHA = knownPR.TreeSHA
	case branchExists && knownPR != nil && knownPR.CommitSHA == existingSHA:
		// Owner generated a new preview after the previous commit was pushed (no PR open yet).
		// Update the branch only while it still points at our known commit SHA.
		commitSHA, treeSHA, err = s.g.updateAdoptionCommit(ctx, repo, baseSHA, prepareBranchName, knownPR.CommitSHA, files, preparePRTitle)
		if errors.Is(err, errWorkflowsPermission) {
			return s.handleWorkflowsPermissionError(ctx, repo, startID)
		}
		if errors.Is(err, errPrepareBranchExists) {
			msg := "A branch factory/prepare foi alterada fora desta preparação antes de atualizar o commit. Nada foi sobrescrito."
			recView, saveErr := s.recordPrepareFailure(repo, startID, PrepareErrBranchConflict, msg,
				[]string{"Verifique a branch factory/prepare no GitHub e tente novamente."}, "")
			if saveErr != nil {
				return PrepareView{}, newPrepareError(ErrPrepareUnavail, PrepareErrOther, "Não foi possível salvar a falha da preparação.")
			}
			return recView, &prepareError{
				Sentinel:    ErrPrepareConflict,
				Kind:        PrepareErrBranchConflict,
				Message:     msg,
				Preparation: &recView,
			}
		}
		if err != nil {
			return PrepareView{}, newPrepareError(ErrPrepareUpstream, PrepareErrOther, "Não foi possível atualizar o commit de adoção no GitHub.")
		}
		if saveErr := s.saveOpeningCommit(repo, startID, defaultBranch, baseSHA, commitSHA, treeSHA, diffHash); saveErr != nil {
			return PrepareView{}, newPrepareError(ErrPrepareUnavail, PrepareErrOther, "Não foi possível salvar o commit de adoção atualizado.")
		}
	case branchExists:
		msg := "A branch factory/prepare já existe no repositório com outro commit. Nada foi sobrescrito."
		recView, saveErr := s.recordPrepareFailure(repo, startID, PrepareErrBranchConflict, msg,
			[]string{"Verifique a branch factory/prepare no GitHub.", "Renomeie ou remova a branch manualmente e tente novamente."},
			"")
		if saveErr != nil {
			return PrepareView{}, newPrepareError(ErrPrepareUnavail, PrepareErrOther, "Não foi possível salvar a falha da preparação.")
		}
		return recView, &prepareError{
			Sentinel:    ErrPrepareConflict,
			Kind:        PrepareErrBranchConflict,
			Message:     msg,
			Preparation: &recView,
		}
	default:
		commitSHA, treeSHA, err = s.g.createAdoptionCommit(ctx, repo, baseSHA, prepareBranchName, files, preparePRTitle)
		if errors.Is(err, errWorkflowsPermission) {
			return s.handleWorkflowsPermissionError(ctx, repo, startID)
		}
		if errors.Is(err, errPrepareBranchExists) {
			msg := "A branch factory/prepare foi criada simultaneamente por outra pessoa. Nada foi sobrescrito."
			recView, saveErr := s.recordPrepareFailure(repo, startID, PrepareErrBranchConflict, msg,
				[]string{"Verifique a branch factory/prepare no GitHub e tente novamente."},
				"")
			if saveErr != nil {
				return PrepareView{}, newPrepareError(ErrPrepareUnavail, PrepareErrOther, "Não foi possível salvar a falha da preparação.")
			}
			return recView, &prepareError{
				Sentinel:    ErrPrepareConflict,
				Kind:        PrepareErrBranchConflict,
				Message:     msg,
				Preparation: &recView,
			}
		}
		if err != nil {
			return PrepareView{}, newPrepareError(ErrPrepareUpstream, PrepareErrOther, "Não foi possível criar o commit de adoção no GitHub.")
		}
		// Persist the created commit SHA and confirmed DiffHash BEFORE opening the PR so a crash
		// between ref creation and PR creation recovers idempotently.
		if saveErr := s.saveOpeningCommit(repo, startID, defaultBranch, baseSHA, commitSHA, treeSHA, diffHash); saveErr != nil {
			return PrepareView{}, newPrepareError(ErrPrepareUnavail, PrepareErrOther, "Não foi possível salvar o commit de adoção.")
		}
	}

	prBody := buildAdoptionPRBody(defaultBranch, files)
	created, err := s.g.createPreparePull(ctx, repo, preparePRTitle, prepareBranchName, defaultBranch, prBody)
	if err != nil {
		return PrepareView{}, newPrepareError(ErrPrepareUpstream, PrepareErrOther, "O commit foi criado em factory/prepare, mas não foi possível abrir o PR. Clique novamente para retomar.")
	}

	s.prepareStore.mu.Lock()
	defer s.prepareStore.mu.Unlock()
	cur := s.prepareStore.openByRepoLocked(repo)
	if cur == nil || cur.ID != startID || (cur.State != PrepareStateChoices && cur.State != PrepareStatePROpen) {
		return PrepareView{}, newPrepareError(ErrPrepareConflict, PrepareErrOther, "A preparação mudou de estado enquanto o PR era aberto.")
	}
	cur.PR = &PreparePR{
		Number:    created.Number,
		URL:       "https://github.com/" + repo + "/pull/" + fmt.Sprintf("%d", created.Number),
		Branch:    prepareBranchName,
		Base:      defaultBranch,
		BaseSHA:   baseSHA,
		CommitSHA: commitSHA,
		TreeSHA:   treeSHA,
		DiffHash:  diffHash,
		State:     "open",
		OpenedAt:  utcNow(),
	}
	cur.State = PrepareStatePROpen
	cur.PendingFiles = nil
	cur.ErrorKind = ""
	cur.Error = ""
	cur.ErrorActions = nil
	cur.UpdatedAt = utcNow()
	if err := s.prepareStore.saveLocked(); err != nil {
		slog.Error("failed to save opened preparation PR", "repo", repo, "pr", created.Number, "error", err)
		return PrepareView{}, newPrepareError(ErrPrepareUnavail, PrepareErrOther, "Não foi possível salvar o PR aberto.")
	}
	slog.Info("preparation PR opened", "repo", repo, "pr", created.Number, "branch", prepareBranchName)
	return s.buildPrepareViewLocked(cur), nil
}

func (s *Service) saveOpeningCommit(repo, startID, defaultBranch, baseSHA, commitSHA, treeSHA, diffHash string) error {
	s.prepareStore.mu.Lock()
	defer s.prepareStore.mu.Unlock()
	cur := s.prepareStore.openByRepoLocked(repo)
	if cur == nil || cur.ID != startID || cur.State != PrepareStateChoices {
		return errors.New("preparation state changed before saving opening commit")
	}
	cur.PR = &PreparePR{
		Branch:    prepareBranchName,
		Base:      defaultBranch,
		BaseSHA:   baseSHA,
		CommitSHA: commitSHA,
		TreeSHA:   treeSHA,
		DiffHash:  diffHash,
		State:     "opening",
		OpenedAt:  utcNow(),
	}
	cur.UpdatedAt = utcNow()
	if err := s.prepareStore.saveLocked(); err != nil {
		slog.Error("failed to save opening commit SHA", "repo", repo, "error", err)
		return err
	}
	return nil
}

func (s *Service) handleWorkflowsPermissionError(ctx context.Context, repo, startID string) (PrepareView, error) {
	installURL := s.lookupInstallURL(ctx)
	msg := "O GitHub App não tem a permissão Workflows (Read and write) necessária para enviar .github/workflows/project.yml. Nenhum arquivo parcial foi enviado."
	actions := []string{
		"Abra as configurações do GitHub App no GitHub.",
		"Em Repository permissions → Workflows, conceda Read and write.",
		"Aceite a atualização de permissão na instalação do repositório.",
		"Volte aqui e clique em Tentar novamente.",
	}
	recView, saveErr := s.recordPrepareFailure(repo, startID, PrepareErrWorkflowsPermission, msg, actions, installURL)
	if saveErr != nil {
		return PrepareView{}, newPrepareError(ErrPrepareUnavail, PrepareErrOther, "Não foi possível salvar o erro de permissão.")
	}
	return recView, &prepareError{
		Sentinel:    ErrPrepareForbidden,
		Kind:        PrepareErrWorkflowsPermission,
		Message:     msg,
		URL:         installURL,
		Preparation: &recView,
	}
}

func (s *Service) recordPrepareFailure(repo, startID, kind, msg string, actions []string, installURL string) (PrepareView, error) {
	s.prepareStore.mu.Lock()
	defer s.prepareStore.mu.Unlock()
	rec := s.prepareStore.latestByRepoLocked(repo)
	if rec == nil || rec.ID != startID || rec.State != PrepareStateChoices {
		if rec != nil && rec.ID == startID {
			return s.buildPrepareViewLocked(rec), nil
		}
		return PrepareView{}, nil
	}
	rec.FailedState = rec.State
	rec.State = PrepareStateFailed
	rec.ErrorKind = kind
	rec.Error = msg
	rec.ErrorActions = actions
	rec.InstallURL = installURL
	rec.UpdatedAt = utcNow()
	if err := s.prepareStore.saveLocked(); err != nil {
		slog.Error("failed to persist preparation failure", "repo", repo, "kind", kind, "error", err)
		return PrepareView{}, err
	}
	return s.buildPrepareViewLocked(rec), nil
}

func (s *Service) lookupInstallURL(ctx context.Context) string {
	avail, err := s.ensureAvailableRepos(ctx, false)
	if err != nil {
		return ""
	}
	return safeGitHubSettingsURL(avail.InstallationURL)
}

func buildAdoptionPRBody(defaultBranch string, files map[string]string) string {
	var b strings.Builder
	b.WriteString("Este pull request prepara o repositório para a fábrica AI Town v2.\n\n")
	b.WriteString("Arquivos incluídos neste commit único:\n")
	for _, p := range prepareContractPaths {
		if _, ok := files[p]; ok {
			fmt.Fprintf(&b, "- `%s`\n", p)
		}
	}
	fmt.Fprintf(&b, "\nNada chega à branch padrão `%s` sem revisão e merge do dono.\n", defaultBranch)
	b.WriteString("Depois do merge, volte ao painel em Projetos para verificar regras da branch, criar as labels e conectar o projeto.\n")
	return b.String()
}

// RefreshPreparation checks PR merge status and updates readiness checks when merged.
func (s *Service) RefreshPreparation(ctx context.Context, rawRepo string) (PrepareView, error) {
	repo, err := s.validateOwnerRepoForPrepare(rawRepo)
	if err != nil {
		return PrepareView{}, err
	}
	s.prepareStore.mu.Lock()
	rec := s.prepareStore.latestByRepoLocked(repo)
	if rec == nil {
		s.prepareStore.mu.Unlock()
		return PrepareView{}, newPrepareError(ErrPrepareNotFound, PrepareErrOther, "Nenhuma preparação encontrada para este repositório.")
	}
	state := rec.State
	var prNum int
	if rec.PR != nil {
		prNum = rec.PR.Number
	}
	s.prepareStore.mu.Unlock()

	if state == PrepareStatePROpen && prNum > 0 {
		p, err := s.g.getPreparePull(ctx, repo, prNum)
		if err != nil {
			return PrepareView{}, newPrepareError(ErrPrepareUpstream, PrepareErrOther, "Não foi possível consultar o status do PR no GitHub.")
		}
		s.prepareStore.mu.Lock()
		rec = s.prepareStore.openByRepoLocked(repo)
		if rec != nil && rec.PR != nil && rec.PR.Number == prNum {
			if p.MergedAt != nil {
				rec.PR.State = "merged"
				mt := p.MergedAt.UTC()
				rec.PR.MergedAt = &mt
				rec.PR.MergeSHA = p.MergeSHA
				rec.State = PrepareStateMerged
				rec.UpdatedAt = utcNow()
				state = PrepareStateMerged
				if saveErr := s.prepareStore.saveLocked(); saveErr != nil {
					slog.Error("failed to save merged preparation PR", "repo", repo, "pr", prNum, "error", saveErr)
					s.prepareStore.mu.Unlock()
					return PrepareView{}, newPrepareError(ErrPrepareUnavail, PrepareErrOther, "Não foi possível salvar o status de merge.")
				}
				slog.Info("preparation PR merged", "repo", repo, "pr", prNum)
			} else if p.State == "closed" {
				rec.PR.State = "closed"
				rec.State = PrepareStateFailed
				rec.ErrorKind = PrepareErrBranchConflict
				rec.Error = "O pull request de adoção foi fechado sem merge."
				rec.ErrorActions = []string{"Inicie uma nova preparação ou reabra o PR no GitHub."}
				rec.UpdatedAt = utcNow()
				state = PrepareStateFailed
				if saveErr := s.prepareStore.saveLocked(); saveErr != nil {
					slog.Error("failed to save closed preparation PR", "repo", repo, "pr", prNum, "error", saveErr)
					s.prepareStore.mu.Unlock()
					return PrepareView{}, newPrepareError(ErrPrepareUnavail, PrepareErrOther, "Não foi possível salvar o status do PR.")
				}
			}
		}
		s.prepareStore.mu.Unlock()
	}

	if state == PrepareStateMerged {
		report, repErr := s.checkProjectReadiness(ctx, repo, nil)
		if repErr == nil {
			s.prepareStore.mu.Lock()
			if cur := s.prepareStore.openByRepoLocked(repo); cur != nil {
				cur.Readiness = &report
				cur.UpdatedAt = utcNow()
				if saveErr := s.prepareStore.saveLocked(); saveErr != nil {
					slog.Error("failed to save preparation readiness report", "repo", repo, "error", saveErr)
					s.prepareStore.mu.Unlock()
					return PrepareView{}, newPrepareError(ErrPrepareUnavail, PrepareErrOther, "Não foi possível salvar o relatório de prontidão.")
				}
			}
			s.prepareStore.mu.Unlock()
		}
	}

	s.prepareStore.mu.Lock()
	defer s.prepareStore.mu.Unlock()
	rec = s.prepareStore.latestByRepoLocked(repo)
	if rec == nil {
		return PrepareView{}, newPrepareError(ErrPrepareNotFound, PrepareErrOther, "Preparação não encontrada.")
	}
	return s.buildPrepareViewLocked(rec), nil
}

// ConnectPreparedProject runs the existing ConnectProject gate after the adoption PR is merged.
func (s *Service) ConnectPreparedProject(ctx context.Context, rawRepo string, req ConnectProjectRequest) (PrepareView, error) {
	repo, err := s.validateOwnerRepoForPrepare(rawRepo)
	if err != nil {
		return PrepareView{}, err
	}
	s.prepareStore.mu.Lock()
	rec := s.prepareStore.openByRepoLocked(repo)
	if rec == nil {
		s.prepareStore.mu.Unlock()
		return PrepareView{}, newPrepareError(ErrPrepareNotFound, PrepareErrOther, "Nenhuma preparação em andamento para este repositório.")
	}
	if rec.State != PrepareStateMerged {
		s.prepareStore.mu.Unlock()
		return PrepareView{}, newPrepareError(ErrPrepareConflict, PrepareErrOther, "O PR de adoção precisa ser mesclado antes de conectar o projeto.")
	}
	s.prepareStore.mu.Unlock()

	req.Repo = repo
	_, connectErr := s.ConnectProject(ctx, req)
	if connectErr != nil {
		var pe *projectError
		if errors.As(connectErr, &pe) {
			if pe.Report != nil {
				s.prepareStore.mu.Lock()
				if cur := s.prepareStore.openByRepoLocked(repo); cur != nil {
					cur.Readiness = pe.Report
					cur.UpdatedAt = utcNow()
					if saveErr := s.prepareStore.saveLocked(); saveErr != nil {
						slog.Error("failed to save preparation readiness report", "repo", repo, "error", saveErr)
					}
				}
				s.prepareStore.mu.Unlock()
			}
			sentinel := ErrPrepareUnavail
			if errors.Is(pe.Kind, ErrProjectNotReady) {
				sentinel = ErrPrepareNotReady
			} else if errors.Is(pe.Kind, ErrProjectValidation) {
				sentinel = ErrPrepareValidation
			} else if errors.Is(pe.Kind, ErrProjectConflict) {
				sentinel = ErrPrepareConflict
			} else if errors.Is(pe.Kind, ErrProjectForbidden) {
				sentinel = ErrPrepareForbidden
			}
			return PrepareView{}, &prepareError{
				Sentinel: sentinel,
				Kind:     PrepareErrOther,
				Message:  pe.Message,
				Report:   pe.Report,
			}
		}
		return PrepareView{}, newPrepareError(ErrPrepareUnavail, PrepareErrOther, "Não foi possível conectar o projeto.")
	}

	s.prepareStore.mu.Lock()
	defer s.prepareStore.mu.Unlock()
	cur := s.prepareStore.openByRepoLocked(repo)
	if cur != nil {
		cur.State = PrepareStateConnected
		cur.UpdatedAt = utcNow()
		if saveErr := s.prepareStore.saveLocked(); saveErr != nil {
			slog.Error("failed to save connected preparation state", "repo", repo, "error", saveErr)
			return PrepareView{}, newPrepareError(ErrPrepareUnavail, PrepareErrOther, "O projeto foi conectado, mas não foi possível salvar o status da preparação.")
		}
		return s.buildPrepareViewLocked(cur), nil
	}
	return PrepareView{}, newPrepareError(ErrPrepareNotFound, PrepareErrOther, "Preparação não encontrada.")
}

// tickPreparations advances active diagnosis runs, retries unconfirmed vanished run stops,
// and polls open adoption PRs. Called from Tick without holding s.mu.
func (s *Service) tickPreparations(ctx context.Context) {
	if s.prepareStore == nil {
		return
	}
	type prepSnap struct {
		repo         string
		state        string
		active       bool
		prNum        int
		vanishedRuns []string
	}
	s.prepareStore.mu.Lock()
	var snaps []prepSnap
	for _, r := range s.prepareStore.data.Records {
		if r == nil {
			continue
		}
		var vanished []string
		if len(r.VanishedRuns) > 0 {
			vanished = slices.Clone(r.VanishedRuns)
		}
		if r.State == PrepareStateDiagnosing && r.Active != nil {
			snaps = append(snaps, prepSnap{repo: r.Repo, state: r.State, active: true, vanishedRuns: vanished})
		} else if r.State == PrepareStatePROpen && r.PR != nil && r.PR.Number > 0 {
			snaps = append(snaps, prepSnap{repo: r.Repo, state: r.State, prNum: r.PR.Number, vanishedRuns: vanished})
		} else if len(vanished) > 0 {
			snaps = append(snaps, prepSnap{repo: r.Repo, state: r.State, vanishedRuns: vanished})
		}
	}
	s.prepareStore.mu.Unlock()

	for _, sn := range snaps {
		if ctx.Err() != nil {
			return
		}
		for _, id := range sn.vanishedRuns {
			s.tryCleanPrepVanishedRun(ctx, sn.repo, id)
		}
		if sn.active {
			if err := s.advancePreparationDiagnosis(ctx, sn.repo); err != nil {
				slog.Warn("preparation diagnosis step delayed", "repo", sn.repo, "error", err)
			}
		} else if sn.prNum > 0 {
			if _, err := s.RefreshPreparation(ctx, sn.repo); err != nil {
				slog.Warn("preparation PR refresh delayed", "repo", sn.repo, "error", err)
			}
		}
	}
}

func (s *Service) advancePreparationDiagnosis(ctx context.Context, repo string) error {
	s.prepareStore.mu.Lock()
	rec := s.prepareStore.openByRepoLocked(repo)
	if rec == nil || rec.State != PrepareStateDiagnosing || rec.Active == nil {
		s.prepareStore.mu.Unlock()
		return nil
	}
	x := *rec.Active
	prevRaw := rec.CorrectionPrev
	prevProblems := slices.Clone(rec.CorrectionProblems)
	s.prepareStore.mu.Unlock()

	ck := s.checkout(card{repo: repo}, x.ID)

	if x.Stopped {
		if x.Phase == "running" || x.Phase == "submit" {
			_, _ = s.runnerFor(x.ID).call(ctx, "DELETE", x.ID, nil)
		}
		s.removeCheckoutDirs(card{repo: repo}, x.ID)
		return nil
	}

	switch x.Phase {
	case "prepare":
		s.tracePhase(x.ID, "running", "Preparando checkout somente leitura para diagnóstico")
		if err := fsx.RemoveTree(ck.private); err != nil {
			return err
		}
		if err := fsx.RemoveTree(filepath.Dir(ck.shared)); err != nil {
			return err
		}
		token, err := s.g.token(ctx, repo)
		if err != nil {
			return err
		}
		parent, err := ck.prepareBase(ctx, token, x.Base)
		if errors.Is(err, errUnsafeTree) {
			return s.finishPreparationRun(repo, x.ID, "failed", PrepareErrDiagnosisFailed, "O repositório contém arquivos ou links inseguros para leitura automática.", nil)
		}
		if err != nil {
			return err
		}
		tree, truncated := collectSafeRepoTree(ck.shared)
		prompt, fits := buildDiagnosisPrompt(repo, x.Base, tree, truncated, prevRaw, prevProblems)
		if !fits {
			s.removeCheckoutDirs(card{repo: repo}, x.ID)
			return s.finishPreparationRun(repo, x.ID, "failed", PrepareErrDiagnosisFailed, "O contexto do diagnóstico excedeu o limite permitido.", nil)
		}

		s.prepareStore.mu.Lock()
		cur := s.prepareStore.openByRepoLocked(repo)
		var saveErr error
		if cur != nil && cur.Active != nil && cur.Active.ID == x.ID {
			cur.Active.Parent = parent
			cur.Active.Prompt = prompt
			cur.Active.Phase = "submit"
			cur.UpdatedAt = utcNow()
			saveErr = s.prepareStore.saveLocked()
		}
		s.prepareStore.mu.Unlock()
		if saveErr != nil {
			slog.Error("failed to save preparation submit phase", "repo", repo, "run_id", x.ID, "error", saveErr)
			return saveErr
		}
		s.signalWake()
		return nil

	case "submit", "running":
		receipt, err := s.runnerFor(x.ID).call(ctx, "GET", x.ID, nil)
		if errors.Is(err, errRunnerMissing) && x.Phase == "submit" {
			receipt, err = s.submitDiagnosis(ctx, x)
			if err == nil {
				s.tracePhase(x.ID, "running", "Diagnóstico enviado ao Lead")
			}
			if x.Agent != nil && errors.Is(err, errNoRoom) {
				return nil
			}
			if x.Agent != nil && errors.Is(err, errRunRejected) {
				receipt, err = result{State: "failed", FailureKind: "provider", Exit: 2}, nil
				if x.Agent.CLI == cliHermes {
					receipt.FailureKind = "unavailable"
				}
			}
		}
		if x.Agent != nil && err == nil && receipt.StopReason == "no_room" {
			return s.requeueDiagnosis(repo, x.ID)
		}
		if errors.Is(err, errRunnerMissing) {
			s.removeCheckoutDirs(card{repo: repo}, x.ID)
			return s.finishPreparationRun(repo, x.ID, "failed", PrepareErrRunnerError, "A execução de diagnóstico desapareceu do runner.", nil)
		}
		if err != nil {
			return err
		}

		s.prepareStore.mu.Lock()
		cur := s.prepareStore.openByRepoLocked(repo)
		if cur == nil || cur.Active == nil || cur.Active.ID != x.ID {
			s.prepareStore.mu.Unlock()
			return nil
		}
		run := &cur.Runs[len(cur.Runs)-1]
		if providerLabel(receipt.Provider) != "" {
			run.Provider = receipt.Provider
		}
		if receipt.State == "succeeded" && receipt.Model != "" && diagnosisAccepts(x.Agent, receipt) {
			run.Model = receipt.Model
		}
		if receipt.State == "queued" || receipt.State == "running" {
			run.State = receipt.State
			cur.Active.Phase = "running"
			cur.UpdatedAt = utcNow()
			saveErr := s.prepareStore.saveLocked()
			s.prepareStore.mu.Unlock()
			if saveErr != nil {
				slog.Error("failed to save preparation running phase", "repo", repo, "run_id", x.ID, "error", saveErr)
				return saveErr
			}
			return nil
		}
		cur.Active.Result = receipt
		cur.Active.Phase = "returned"
		cur.UpdatedAt = utcNow()
		saveErr := s.prepareStore.saveLocked()
		s.prepareStore.mu.Unlock()
		if saveErr != nil {
			slog.Error("failed to save preparation returned phase", "repo", repo, "run_id", x.ID, "error", saveErr)
			return saveErr
		}

		s.mu.Lock()
		s.prepareStore.mu.Lock()
		var acctErr, prepSaveErr error
		if cur := s.prepareStore.openByRepoLocked(repo); cur != nil && len(cur.Runs) > 0 {
			s.account(&cur.Runs[len(cur.Runs)-1], receipt)
			acctErr = s.save()
			prepSaveErr = s.prepareStore.saveLocked()
		}
		s.prepareStore.mu.Unlock()
		s.mu.Unlock()
		if acctErr != nil {
			slog.Error("failed to save dispatcher budget after diagnosis", "repo", repo, "run_id", x.ID, "error", acctErr)
			return acctErr
		}
		if prepSaveErr != nil {
			slog.Error("failed to save preparation token accounting", "repo", repo, "run_id", x.ID, "error", prepSaveErr)
			return prepSaveErr
		}

		s.tracePhase(x.ID, "ok", "Resposta de diagnóstico recebida")
		s.signalWake()
		return nil

	case "returned":
		return s.applyPreparationResult(repo, x.ID, x.Result)
	}
	return nil
}

func (s *Service) applyPreparationResult(repo, runID string, receipt result) error {
	s.removeCheckoutDirs(card{repo: repo}, runID)
	agent := s.diagnosisAgent(repo, runID)

	if receipt.StopReason == "token_limit" {
		return s.finishPreparationRun(repo, runID, "failed", PrepareErrRunnerError, tokenLimitReason(s.cfg.RunTokenLimit), nil)
	}
	usageMissing := !receipt.UsageKnown && (agent == nil || agent.CLI == cliHermes)
	if receipt.State != "succeeded" || usageMissing {
		if receipt.State == "stopped" {
			return s.finishPreparationRun(repo, runID, "stopped", PrepareErrRunnerError, "Diagnóstico interrompido.", nil)
		}
		return s.finishPreparationRun(repo, runID, "failed", PrepareErrRunnerError, s.diagnosisFailure(agent, receipt), nil)
	}
	if len(receipt.Summary) > 128<<10 || !diagnosisAccepts(agent, receipt) {
		return s.finishPreparationRun(repo, runID, "failed", PrepareErrDiagnosisFailed, "Resposta ou provedor de diagnóstico inválido.", nil)
	}

	diag, problems := parseDiagnosisOutput(receipt.Summary)
	if len(problems) > 0 {
		// One durable automatic format correction run.
		s.mu.Lock()
		s.prepareStore.mu.Lock()
		cur := s.prepareStore.openByRepoLocked(repo)
		canRetry := cur != nil && !cur.CorrectionUsed && cur.Active != nil && cur.Active.ID == runID
		if canRetry {
			prevActive := cur.Active
			cur.Active = nil
			cur.CorrectionUsed = true
			now := utcNow()
			if len(cur.Runs) > 0 {
				r := &cur.Runs[len(cur.Runs)-1]
				r.State = "failed"
				r.FinishedAt = &now
				r.Problems = problems
				msg := formatOutputRejection("lead", problems)
				r.Error = &msg
			}
			err := s.startDiagnosisRunLocked(cur, sanitizeBoundedData(receipt.Summary, maxCorrectionPreviousBytes), problems)
			if err == nil {
				saveErr := s.prepareStore.saveLocked()
				s.prepareStore.mu.Unlock()
				s.mu.Unlock()
				if saveErr != nil {
					slog.Error("failed to save preparation format correction run", "repo", repo, "error", saveErr)
					return saveErr
				}
				s.signalWake()
				return nil
			}
			cur.Active = prevActive
		}
		s.prepareStore.mu.Unlock()
		s.mu.Unlock()
		return s.finishPreparationRun(repo, runID, "failed", PrepareErrDiagnosisFailed, formatOutputRejection("lead", problems), problems)
	}

	matches, missing := matchToolchains(diag.Tools)

	s.prepareStore.mu.Lock()
	defer s.prepareStore.mu.Unlock()
	cur := s.prepareStore.openByRepoLocked(repo)
	if cur == nil || cur.Active == nil || cur.Active.ID != runID {
		return nil
	}
	now := utcNow()
	cleanSum := cleanOwnerText(diag.Summary, 1000)
	if len(cur.Runs) > 0 {
		run := &cur.Runs[len(cur.Runs)-1]
		run.State = "succeeded"
		run.FinishedAt = &now
		run.Summary = &cleanSum
	}
	cur.Active = nil
	cur.CorrectionPrev = ""
	cur.CorrectionProblems = nil
	cur.Diagnosis = diag
	cur.ToolchainMatches = matches
	cur.MissingToolchains = missing
	cur.UpdatedAt = now

	if !diag.Supported {
		cur.State = PrepareStateFailed
		cur.ErrorKind = PrepareErrUnsupported
		cur.Error = diag.UnsupportedReason
		if cur.Error == "" {
			cur.Error = "Esta stack ainda não é suportada pela fábrica."
		}
		var actions []string
		for _, m := range diag.Missing {
			actions = append(actions, m)
		}
		for _, mt := range missing {
			actions = append(actions, "Adicione em bright_sandbox_tools no inventário: "+mt.SuggestedOverride)
		}
		cur.ErrorActions = actions
	} else if len(missing) > 0 {
		cur.State = PrepareStateFailed
		cur.ErrorKind = PrepareErrMissingToolchain
		names := make([]string, len(missing))
		actions := make([]string, 0, len(missing)+1)
		for i, mt := range missing {
			names[i] = fmt.Sprintf("%s %s", mt.Name, mt.RequestedVersion)
			actions = append(actions, fmt.Sprintf("Adicione em bright_sandbox_tools no inventário: %s", mt.SuggestedOverride))
		}
		actions = append(actions, "Sincronize os toolchains no nó Bright e clique em Tentar novamente.")
		cur.Error = "Faltam toolchains no inventário do sandbox: " + strings.Join(names, ", ") + "."
		cur.ErrorActions = actions
	} else {
		cur.State = PrepareStateChoices
		choices := defaultChoicesFromDiagnosis(diag, matches, s.cfg.Owner, s.cfg.FactoryCIRepo, s.cfg.FactoryCISHA)
		cur.Choices = &choices
	}

	if err := s.prepareStore.saveLocked(); err != nil {
		slog.Error("failed to save finished preparation diagnosis", "repo", repo, "run_id", runID, "error", err)
		return err
	}
	s.traceFinishLocal(runID, "succeeded", "", "")
	slog.Info("preparation diagnosis finished", "repo", repo, "state", cur.State, "supported", diag.Supported, "missing_tools", len(missing))
	return nil
}

func (s *Service) finishPreparationRun(repo, runID, runState, errKind, reason string, problems []board.RunProblem) error {
	s.prepareStore.mu.Lock()
	defer s.prepareStore.mu.Unlock()
	cur := s.prepareStore.openByRepoLocked(repo)
	if cur == nil || cur.Active == nil || cur.Active.ID != runID {
		return nil
	}
	now := utcNow()
	if len(cur.Runs) > 0 {
		r := &cur.Runs[len(cur.Runs)-1]
		r.State = runState
		r.FinishedAt = &now
		if reason != "" {
			msg := reason
			r.Error = &msg
		}
		if len(problems) > 0 {
			r.Problems = problems
		}
	}
	cur.Active = nil
	cur.CorrectionPrev = ""
	cur.CorrectionProblems = nil
	cur.State = PrepareStateFailed
	cur.ErrorKind = errKind
	cur.Error = reason
	cur.UpdatedAt = now
	s.traceFinishLocal(runID, runState, reason, "")
	return s.prepareStore.saveLocked()
}

// --- HTTP handlers ---

func writePrepareError(w http.ResponseWriter, err error) {
	var pe *prepareError
	if !errors.As(err, &pe) {
		fail(w, http.StatusInternalServerError, "Erro interno ao preparar repositório.")
		return
	}
	status := http.StatusInternalServerError
	switch {
	case errors.Is(pe.Sentinel, ErrPrepareValidation):
		status = http.StatusBadRequest
	case errors.Is(pe.Sentinel, ErrPrepareForbidden):
		status = http.StatusForbidden
	case errors.Is(pe.Sentinel, ErrPrepareNotFound):
		status = http.StatusNotFound
	case errors.Is(pe.Sentinel, ErrPrepareConflict):
		status = http.StatusConflict
	case errors.Is(pe.Sentinel, ErrPrepareLimit):
		status = http.StatusTooManyRequests
	case errors.Is(pe.Sentinel, ErrPrepareNotReady):
		status = http.StatusUnprocessableEntity
	case errors.Is(pe.Sentinel, ErrPrepareUpstream):
		status = http.StatusBadGateway
	case errors.Is(pe.Sentinel, ErrPrepareUnavail):
		status = http.StatusServiceUnavailable
	}
	payload := map[string]any{"error": pe.Message}
	if pe.Kind != "" {
		payload["error_kind"] = pe.Kind
	}
	if pe.URL != "" {
		payload["installation_url"] = pe.URL
	}
	if pe.Report != nil {
		payload["readiness"] = pe.Report
	}
	if pe.Preparation != nil {
		payload["preparation"] = pe.Preparation
	}
	reply(w, status, payload)
}

func (s *Service) listPreparations(w http.ResponseWriter, r *http.Request) {
	reply(w, http.StatusOK, s.ListPreparations(r.Context()))
}

func (s *Service) getPreparation(w http.ResponseWriter, r *http.Request) {
	repo := r.PathValue("owner") + "/" + r.PathValue("repo")
	v, err := s.GetPreparation(r.Context(), repo)
	if err != nil {
		writePrepareError(w, err)
		return
	}
	reply(w, http.StatusOK, v)
}

func (s *Service) startPreparation(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Repo string `json:"repo"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	v, err := s.StartPreparation(r.Context(), req.Repo)
	if err != nil {
		writePrepareError(w, err)
		return
	}
	reply(w, http.StatusAccepted, v)
}

func (s *Service) retryPreparation(w http.ResponseWriter, r *http.Request) {
	repo := r.PathValue("owner") + "/" + r.PathValue("repo")
	var empty struct{}
	if !readOptionalJSON(w, r, &empty) {
		return
	}
	v, err := s.RetryPreparation(r.Context(), repo)
	if err != nil {
		writePrepareError(w, err)
		return
	}
	reply(w, http.StatusAccepted, v)
}

func (s *Service) previewPreparation(w http.ResponseWriter, r *http.Request) {
	repo := r.PathValue("owner") + "/" + r.PathValue("repo")
	var choices PrepareChoices
	if !readJSON(w, r, &choices) {
		return
	}
	v, err := s.PreviewPreparation(r.Context(), repo, choices)
	if err != nil {
		writePrepareError(w, err)
		return
	}
	reply(w, http.StatusOK, v)
}

func (s *Service) openPreparationPR(w http.ResponseWriter, r *http.Request) {
	repo := r.PathValue("owner") + "/" + r.PathValue("repo")
	var req struct {
		Confirm  bool   `json:"confirm"`
		DiffHash string `json:"diff_hash"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	v, err := s.OpenPreparationPR(r.Context(), repo, req.DiffHash, req.Confirm)
	if err != nil {
		writePrepareError(w, err)
		return
	}
	reply(w, http.StatusOK, v)
}

func (s *Service) refreshPreparation(w http.ResponseWriter, r *http.Request) {
	repo := r.PathValue("owner") + "/" + r.PathValue("repo")
	var empty struct{}
	if !readOptionalJSON(w, r, &empty) {
		return
	}
	v, err := s.RefreshPreparation(r.Context(), repo)
	if err != nil {
		writePrepareError(w, err)
		return
	}
	reply(w, http.StatusOK, v)
}

func (s *Service) connectPreparedProject(w http.ResponseWriter, r *http.Request) {
	repo := r.PathValue("owner") + "/" + r.PathValue("repo")
	var req ConnectProjectRequest
	if !readOptionalJSON(w, r, &req) {
		return
	}
	v, err := s.ConnectPreparedProject(r.Context(), repo, req)
	if err != nil {
		writePrepareError(w, err)
		return
	}
	reply(w, http.StatusOK, v)
}

func (s *Service) cancelPreparation(w http.ResponseWriter, r *http.Request) {
	repo := r.PathValue("owner") + "/" + r.PathValue("repo")
	var empty struct{}
	if !readOptionalJSON(w, r, &empty) {
		return
	}
	v, err := s.CancelPreparation(r.Context(), repo)
	if err != nil {
		writePrepareError(w, err)
		return
	}
	reply(w, http.StatusOK, v)
}
