package dispatch

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

const (
	preparationsFileName    = "preparations.json"
	preparationsFileVersion = 1
	maxPreparationsFileSize = 8 << 20
	maxOpenPreparations     = 8
	maxStoredPreparations   = 50
	prepareBranchName       = "factory/prepare"
)

// Preparation state machine values.
const (
	PrepareStateDiagnosing = "diagnosing"
	PrepareStateChoices    = "choices"
	PrepareStatePROpen     = "pr_open"
	PrepareStateMerged     = "merged"
	PrepareStateConnected  = "connected"
	PrepareStateFailed     = "failed"
	PrepareStateCancelled  = "cancelled"
)

// Preparation error kinds for actionable UI guidance.
const (
	PrepareErrUnsupported         = "unsupported"
	PrepareErrMissingToolchain    = "missing_toolchain"
	PrepareErrWorkflowsPermission = "workflows_permission"
	PrepareErrBranchConflict      = "branch_conflict"
	PrepareErrDiagnosisFailed     = "diagnosis_failed"
	PrepareErrRunnerError         = "runner_error"
	PrepareErrOther               = "other"
)

// Conflict resolution actions for existing files.
const (
	ConflictMerge     = "merge"
	ConflictOverwrite = "overwrite"
	ConflictKeep      = "keep"
)

var (
	ErrPrepareValidation = errors.New("invalid preparation request")
	ErrPrepareForbidden  = errors.New("repository is not allowed for preparation")
	ErrPrepareNotFound   = errors.New("preparation not found")
	ErrPrepareConflict   = errors.New("preparation conflict")
	ErrPrepareLimit      = errors.New("open preparation limit reached")
	ErrPrepareUpstream   = errors.New("GitHub API error")
	ErrPrepareUnavail    = errors.New("dispatcher unavailable")
	ErrPrepareNotReady   = errors.New("prepared repository is not ready to connect")
)

type prepareError struct {
	Kind        string
	Sentinel    error
	Message     string
	Report      *ReadinessReport
	URL         string
	Conflicts   []PrepareFilePlan
	Preparation *PrepareView
}

func (e *prepareError) Error() string { return e.Message }
func (e *prepareError) Unwrap() error { return e.Sentinel }

func newPrepareError(sentinel error, kind, msg string) error {
	return &prepareError{Sentinel: sentinel, Kind: kind, Message: msg}
}

func isOpenPreparationState(state string) bool {
	switch state {
	case PrepareStateDiagnosing, PrepareStateChoices, PrepareStatePROpen, PrepareStateMerged:
		return true
	default:
		return false
	}
}

// PrepareTool represents a detected runtime or build tool.
type PrepareTool struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Source  string `json:"source"`
}

// PrepareToolchainMatch reports whether a diagnosed tool is satisfied by the sandbox inventory.
type PrepareToolchainMatch struct {
	Name              string `json:"name"`
	RequestedVersion  string `json:"requested_version"`
	ResolvedVersion   string `json:"resolved_version,omitempty"`
	Available         bool   `json:"available"`
	Note              string `json:"note,omitempty"`
	SuggestedOverride string `json:"suggested_override,omitempty"`
}

// PrepareCommands holds exact single-line commands for verification and bundling.
type PrepareCommands struct {
	Restore     string `json:"restore"`
	Build       string `json:"build"`
	Lint        string `json:"lint"`
	Test        string `json:"test"`
	Integration string `json:"integration"`
	Bundle      string `json:"bundle,omitempty"`
}

// PrepareImage describes a Dockerfile image entry for compose delivery.
type PrepareImage struct {
	Name       string `json:"name"`
	Dockerfile string `json:"dockerfile"`
	Context    string `json:"context"`
}

// PrepareSensitiveCandidate is a sensitive path suggested by diagnosis.
type PrepareSensitiveCandidate struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// PrepareDiagnosis is the validated, bounded, sanitized output of the read-only diagnosis run.
type PrepareDiagnosis struct {
	Summary           string                      `json:"summary"`
	Supported         bool                        `json:"supported"`
	UnsupportedReason string                      `json:"unsupported_reason,omitempty"`
	Kind              string                      `json:"kind"`
	Delivery          string                      `json:"delivery"`
	Languages         []string                    `json:"languages"`
	Tools             []PrepareTool               `json:"tools"`
	Commands          PrepareCommands             `json:"commands"`
	TestsNeedDocker   bool                        `json:"tests_need_docker"`
	Dockerfiles       []PrepareImage              `json:"dockerfiles"`
	SensitivePaths    []PrepareSensitiveCandidate `json:"sensitive_paths"`
	Risks             []string                    `json:"risks"`
	Missing           []string                    `json:"missing"`
}

// PrepareChoices are the owner-confirmed settings used to generate adoption files.
type PrepareChoices struct {
	Kind                string            `json:"kind"`
	Delivery            string            `json:"delivery"`
	Commands            PrepareCommands   `json:"commands"`
	Images              []PrepareImage    `json:"images,omitempty"`
	SensitivePaths      []string          `json:"sensitive_paths"`
	Codeowner           string            `json:"codeowner"`
	FactoryCIRepo       string            `json:"factory_ci_repo"`
	FactoryCISHA        string            `json:"factory_ci_sha"`
	ConflictResolutions map[string]string `json:"conflict_resolutions,omitempty"`
}

// PrepareFilePlan describes the planned action and diff for one generated contract file.
type PrepareFilePlan struct {
	Path               string   `json:"path"`
	Action             string   `json:"action"` // create | merge | unchanged | conflict | keep | overwrite
	NeedsChoice        bool     `json:"needs_choice"`
	AllowedResolutions []string `json:"allowed_resolutions,omitempty"`
	SelectedResolution string   `json:"selected_resolution,omitempty"`
	ConflictReason     string   `json:"conflict_reason,omitempty"`
	Diff               string   `json:"diff"`
	Content            string   `json:"-"` // Never returned over JSON unless explicitly needed via diff.
}

// PreparePreview is returned by PreviewPreparation and persisted so opening the PR matches what the owner saw.
type PreparePreview struct {
	BaseBranch      string            `json:"base_branch"`
	BaseSHA         string            `json:"base_sha"`
	DiffHash        string            `json:"diff_hash"`
	GeneratedAt     time.Time         `json:"generated_at"`
	Files           []PrepareFilePlan `json:"files"`
	HasConflicts    bool              `json:"has_conflicts"`
	SelfCheckOK     bool              `json:"self_check_ok"`
	SelfCheckErrors []string          `json:"self_check_errors,omitempty"`
	Warnings        []string          `json:"warnings,omitempty"`
	CommandNotice   string            `json:"command_notice"`
}

// PreparePR records the single adoption pull request opened on factory/prepare.
type PreparePR struct {
	Number    int        `json:"number"`
	URL       string     `json:"url"`
	Branch    string     `json:"branch"`
	Base      string     `json:"base"`
	BaseSHA   string     `json:"base_sha"`
	CommitSHA string     `json:"commit_sha"`
	TreeSHA   string     `json:"tree_sha,omitempty"`
	DiffHash  string     `json:"diff_hash,omitempty"`
	State     string     `json:"state"` // open | merged | closed
	OpenedAt  time.Time  `json:"opened_at"`
	MergedAt  *time.Time `json:"merged_at,omitempty"`
	MergeSHA  string     `json:"merge_sha,omitempty"`
}

type prepareExecution struct {
	ID      string       `json:"id"`
	Phase   string       `json:"phase"` // prepare | submit | running | returned
	Base    string       `json:"base"`
	Parent  string       `json:"parent,omitempty"`
	Prompt  string       `json:"prompt"`
	Result  result       `json:"result,omitempty"`
	Stopped bool         `json:"stopped,omitempty"`
	Models  []ModelEntry `json:"models,omitempty"`
	// Agent is set when the agent runtime is configured: the Lead's choice for this diagnosis.
	Agent *AgentEntry `json:"agent,omitempty"`
}

// PrepareRecord is the durable state record for one repository preparation flow.
type PrepareRecord struct {
	ID                string                  `json:"id"`
	Repo              string                  `json:"repo"`
	DefaultBranch     string                  `json:"default_branch"`
	State             string                  `json:"state"`
	CreatedAt         time.Time               `json:"created_at"`
	UpdatedAt         time.Time               `json:"updated_at"`
	Active            *prepareExecution       `json:"active,omitempty"`
	Runs              []board.Run             `json:"runs,omitempty"`
	Diagnosis         *PrepareDiagnosis       `json:"diagnosis,omitempty"`
	ToolchainMatches  []PrepareToolchainMatch `json:"toolchain_matches,omitempty"`
	MissingToolchains []PrepareToolchainMatch `json:"missing_toolchains,omitempty"`
	Choices           *PrepareChoices         `json:"choices,omitempty"`
	Preview           *PreparePreview         `json:"preview,omitempty"`
	PR                *PreparePR              `json:"pr,omitempty"`
	Readiness         *ReadinessReport        `json:"readiness,omitempty"`
	ErrorKind         string                  `json:"error_kind,omitempty"`
	Error             string                  `json:"error,omitempty"`
	ErrorActions      []string                `json:"error_actions,omitempty"`
	InstallURL        string                  `json:"install_url,omitempty"`
	FailedState       string                  `json:"failed_state,omitempty"`
	// Internal file contents for the last previewed adoption commit (matched by DiffHash).
	PendingFiles map[string]string `json:"pending_files,omitempty"`
	// Kept run IDs awaiting runner stop confirmation after cancel.
	VanishedRuns []string `json:"vanished_runs,omitempty"`
	// Retry counter for automatic JSON format correction.
	CorrectionUsed bool `json:"correction_used,omitempty"`
	// Transient previous answer for one format correction.
	CorrectionPrev     string             `json:"correction_prev,omitempty"`
	CorrectionProblems []board.RunProblem `json:"correction_problems,omitempty"`
}

func (r *PrepareRecord) cloneView() PrepareRecord {
	cp := *r
	cp.PendingFiles = nil
	cp.CorrectionPrev = ""
	cp.Active = nil
	cp.VanishedRuns = nil
	if r.Runs != nil {
		cp.Runs = slices.Clone(r.Runs)
	}
	if r.ToolchainMatches != nil {
		cp.ToolchainMatches = slices.Clone(r.ToolchainMatches)
	}
	if r.MissingToolchains != nil {
		cp.MissingToolchains = slices.Clone(r.MissingToolchains)
	}
	if r.ErrorActions != nil {
		cp.ErrorActions = slices.Clone(r.ErrorActions)
	}
	if r.CorrectionProblems != nil {
		cp.CorrectionProblems = slices.Clone(r.CorrectionProblems)
	}
	if r.Preview != nil {
		pv := *r.Preview
		pv.Files = make([]PrepareFilePlan, len(r.Preview.Files))
		copy(pv.Files, r.Preview.Files)
		for i := range pv.Files {
			pv.Files[i].Content = ""
		}
		cp.Preview = &pv
	}
	return cp
}

// PrepareView is the API representation returned to the dashboard.
type PrepareView struct {
	PrepareRecord
	BranchRulesSteps []string `json:"branch_rules_steps,omitempty"`
	FactoryCIRepo    string   `json:"factory_ci_repo,omitempty"`
	FactoryCISHA     string   `json:"factory_ci_sha,omitempty"`
	OwnerHandle      string   `json:"owner_handle,omitempty"`
	ActivePhase      string   `json:"active_phase,omitempty"`
}

// PrepareListView summarizes all preparations and factory defaults.
type PrepareListView struct {
	Preparations  []PrepareView     `json:"preparations"`
	OpenCount     int               `json:"open_count"`
	OpenLimit     int               `json:"open_limit"`
	FactoryCIRepo string            `json:"factory_ci_repo,omitempty"`
	FactoryCISHA  string            `json:"factory_ci_sha,omitempty"`
	Toolchains    []ToolchainOption `json:"toolchains"`
}

// ToolchainOption describes one preinstalled sandbox toolchain and its versions.
type ToolchainOption struct {
	Name     string   `json:"name"`
	Versions []string `json:"versions"`
}

type preparationsDisk struct {
	Version   int              `json:"version"`
	Records   []*PrepareRecord `json:"records"`
	UpdatedAt time.Time        `json:"updated_at"`
}

type prepareStore struct {
	dir     string
	mu      sync.Mutex
	opening map[string]bool // in-flight OpenPreparationPR per repo
	data    preparationsDisk
}

func openPrepareStore(dir string) (*prepareStore, error) {
	ps := &prepareStore{
		dir:     dir,
		opening: map[string]bool{},
		data: preparationsDisk{
			Version: preparationsFileVersion,
			Records: []*PrepareRecord{},
		},
	}
	path := filepath.Join(dir, preparationsFileName)
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ps, nil
	}
	if err != nil {
		return nil, fmt.Errorf("could not read %s: %w", preparationsFileName, err)
	}
	if len(raw) > maxPreparationsFileSize {
		return nil, fmt.Errorf("invalid %s: file exceeds size limit", preparationsFileName)
	}
	var loaded preparationsDisk
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&loaded); err != nil {
		return nil, fmt.Errorf("corrupt %s: %w", preparationsFileName, err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("corrupt %s: trailing data", preparationsFileName)
	}
	if loaded.Version != preparationsFileVersion || loaded.Records == nil {
		return nil, fmt.Errorf("invalid %s: unexpected format or version", preparationsFileName)
	}
	seenID := map[string]bool{}
	seenOpenRepo := map[string]bool{}
	for _, r := range loaded.Records {
		if r == nil || r.ID == "" || !validRepo(r.Repo) {
			return nil, fmt.Errorf("invalid %s: malformed record", preparationsFileName)
		}
		if seenID[r.ID] {
			return nil, fmt.Errorf("invalid %s: duplicate id %s", preparationsFileName, r.ID)
		}
		seenID[r.ID] = true
		if isOpenPreparationState(r.State) {
			if seenOpenRepo[r.Repo] {
				return nil, fmt.Errorf("invalid %s: multiple open preparations for %s", preparationsFileName, r.Repo)
			}
			seenOpenRepo[r.Repo] = true
		}
	}
	ps.data = loaded
	return ps, nil
}

func (ps *prepareStore) saveLocked() error {
	ps.pruneLocked()
	ps.data.UpdatedAt = utcNow()
	f, err := os.CreateTemp(ps.dir, ".preparations-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err = json.NewEncoder(f).Encode(ps.data); err != nil {
		return err
	}
	if err = f.Chmod(0600); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(ps.dir, preparationsFileName)); err != nil {
		return err
	}
	d, err := os.Open(ps.dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (ps *prepareStore) pruneLocked() {
	if len(ps.data.Records) <= maxStoredPreparations {
		return
	}
	// Keep all open records and the most recent closed records up to maxStoredPreparations.
	var open, closed []*PrepareRecord
	for _, r := range ps.data.Records {
		if isOpenPreparationState(r.State) {
			open = append(open, r)
		} else {
			closed = append(closed, r)
		}
	}
	budget := maxStoredPreparations - len(open)
	if budget < 0 {
		budget = 0
	}
	if len(closed) > budget {
		// Sort oldest-first so we drop the oldest closed records.
		slices.SortFunc(closed, func(a, b *PrepareRecord) int {
			return a.UpdatedAt.Compare(b.UpdatedAt)
		})
		closed = closed[len(closed)-budget:]
	}
	ps.data.Records = append(open, closed...)
}

func (ps *prepareStore) activeCheckoutIDs() map[string]bool {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	keep := map[string]bool{}
	for _, r := range ps.data.Records {
		if r == nil {
			continue
		}
		if r.Active != nil && r.Active.ID != "" {
			keep[r.Active.ID] = true
		}
		for _, id := range r.VanishedRuns {
			if id != "" {
				keep[id] = true
			}
		}
	}
	return keep
}

func (ps *prepareStore) activeRunStatsLocked() (count int, prevDayCount int) {
	day := utcNow().Format(time.DateOnly)
	seen := map[string]bool{}
	for _, r := range ps.data.Records {
		if r == nil {
			continue
		}
		if r.Active != nil && !seen[r.Active.ID] {
			seen[r.Active.ID] = true
			count++
			if len(r.Runs) > 0 && r.Runs[len(r.Runs)-1].StartedAt.Format(time.DateOnly) != day {
				prevDayCount++
			}
		}
		for _, id := range r.VanishedRuns {
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			count++
			for i := len(r.Runs) - 1; i >= 0; i-- {
				if r.Runs[i].ID == id {
					if r.Runs[i].StartedAt.Format(time.DateOnly) != day {
						prevDayCount++
					}
					break
				}
			}
		}
	}
	return count, prevDayCount
}

func (ps *prepareStore) activeRunStats() (count int, prevDayCount int) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.activeRunStatsLocked()
}

func (ps *prepareStore) activeRunCount() int {
	c, _ := ps.activeRunStats()
	return c
}

func (ps *prepareStore) openCountLocked() int {
	n := 0
	for _, r := range ps.data.Records {
		if r != nil && isOpenPreparationState(r.State) {
			n++
		}
	}
	return n
}

func (ps *prepareStore) latestByRepoLocked(repo string) *PrepareRecord {
	repo = strings.ToLower(repo)
	var latest *PrepareRecord
	for _, r := range ps.data.Records {
		if r == nil || r.Repo != repo {
			continue
		}
		if isOpenPreparationState(r.State) {
			return r
		}
		if latest == nil || r.UpdatedAt.After(latest.UpdatedAt) {
			latest = r
		}
	}
	return latest
}

func (ps *prepareStore) openByRepoLocked(repo string) *PrepareRecord {
	repo = strings.ToLower(repo)
	for _, r := range ps.data.Records {
		if r != nil && r.Repo == repo && isOpenPreparationState(r.State) {
			return r
		}
	}
	return nil
}

func branchRulesGuideSteps(defaultBranch string, requiredChecks []string) []string {
	if defaultBranch == "" {
		defaultBranch = "main"
	}
	checks := requiredChecks
	if len(checks) == 0 {
		checks = defaultProjectChecks
	}
	return []string{
		"Abra Settings → Rules → Rulesets no GitHub e clique em New branch ruleset.",
		fmt.Sprintf("Ative o ruleset (Enforcement: Active) e aponte para a branch padrão %s.", defaultBranch),
		"Marque Require a pull request before merging.",
		fmt.Sprintf("Marque Require status checks to pass e adicione: %s.", strings.Join(checks, ", ")),
		"Mantenha a lista de bypass vazia para que nada chegue à branch padrão sem revisão e checks.",
		"Salve o ruleset e clique em Verificar novamente abaixo.",
	}
}
