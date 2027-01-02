package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
	"github.com/daviholandas/riseon.aitown/internal/store"
)

const (
	projectsFileName    = "projects.json"
	projectsFileVersion = 1
	maxProjectsFileSize = 4 << 20
	availableCacheTTL   = 60 * time.Second
)

var (
	defaultProjectChecks = []string{"verify / verify", "security / security"}
	defaultCheckApp      = "github-actions"

	ErrProjectValidation  = errors.New("invalid project request")
	ErrProjectForbidden   = errors.New("repository is not allowed for the configured owner")
	ErrProjectNotFound    = errors.New("project not found")
	ErrProjectConflict    = errors.New("project conflict")
	ErrProjectRateLimited = errors.New("too many requests")
	ErrProjectUpstream    = errors.New("GitHub API error")
	ErrProjectUnavailable = errors.New("dispatcher unavailable")
	ErrProjectNotReady    = errors.New("repository is not ready to connect")
)

type projectError struct {
	Kind    error
	Message string
	Report  *ReadinessReport
}

func (e *projectError) Error() string { return e.Message }
func (e *projectError) Unwrap() error { return e.Kind }

func newProjectError(kind error, msg string) error {
	return &projectError{Kind: kind, Message: msg}
}

type boardLabelSpec struct {
	Name        string
	Color       string
	Description string
}

// boardLabels is the single source of truth for the labels required on every
// connected repository, matching stages, types, priorities, and control labels.
var boardLabels = []boardLabelSpec{
	{Name: "stage:backlog", Color: "6e7781", Description: "Issue awaiting triage or refinement"},
	{Name: "stage:refining", Color: "0969da", Description: "Specification in progress"},
	{Name: "stage:ready", Color: "1a7f37", Description: "Approved and ready for development"},
	{Name: "stage:in-progress", Color: "9a6700", Description: "Implementation in progress"},
	{Name: "stage:review", Color: "8250df", Description: "Automated checks and independent review"},
	{Name: "stage:pull-request", Color: "0550ae", Description: "Ready for human merge"},
	{Name: "stage:staging", Color: "bf8700", Description: "Merged and awaiting production deployment"},
	{Name: "stage:done", Color: "116329", Description: "Deployed to production and completed"},
	{Name: "type:feature", Color: "0e8a16", Description: "New user-facing capability"},
	{Name: "type:bug", Color: "d73a4a", Description: "Defect fix"},
	{Name: "type:improvement", Color: "1d76db", Description: "Enhancement to existing behavior"},
	{Name: "type:tech-debt", Color: "5319e7", Description: "Refactoring or maintenance"},
	{Name: "type:security", Color: "b60205", Description: "Security hardening or fix"},
	{Name: "priority:high", Color: "d93f0b", Description: "High priority"},
	{Name: "priority:medium", Color: "fbca04", Description: "Medium priority"},
	{Name: "priority:low", Color: "c2e0c6", Description: "Low priority"},
	{Name: "blocked", Color: "b60205", Description: "Blocked awaiting owner or resolution"},
	{Name: "sensitive", Color: "e99695", Description: "Touches sensitive paths and requires approval"},
}

func boardLabelSpecByName(name string) (boardLabelSpec, bool) {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, spec := range boardLabels {
		if strings.ToLower(spec.Name) == lower {
			return spec, true
		}
	}
	return boardLabelSpec{}, false
}

// StoredProject is the durable state record for one connected project.
type StoredProject struct {
	Repo           string     `json:"repo"`
	RepoID         int64      `json:"repo_id,omitempty"`
	Checks         []string   `json:"checks,omitempty"`
	CheckApp       string     `json:"check_app,omitempty"`
	DeployRepo     string     `json:"deploy_repo,omitempty"`
	DeployActor    string     `json:"deploy_actor,omitempty"`
	ProductionURL  string     `json:"production_url,omitempty"`
	Paused         bool       `json:"paused,omitempty"`
	PausedAt       *time.Time `json:"paused_at,omitempty"`
	ConnectedAt    time.Time  `json:"connected_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	Source         string     `json:"source"`
	DefaultBranch  string     `json:"default_branch,omitempty"`
	InstallationID string     `json:"installation_id,omitempty"`
}

func (sp StoredProject) toProject() Project {
	checks := slices.Clone(sp.Checks)
	if len(checks) == 0 {
		checks = slices.Clone(defaultProjectChecks)
	}
	checkApp := sp.CheckApp
	if checkApp == "" {
		checkApp = defaultCheckApp
	}
	return Project{
		Repo:          sp.Repo,
		Checks:        checks,
		CheckApp:      checkApp,
		DeployRepo:    sp.DeployRepo,
		DeployActor:   sp.DeployActor,
		ProductionURL: sp.ProductionURL,
	}
}

type projectsDisk struct {
	Version   int             `json:"version"`
	Imported  bool            `json:"imported"`
	Projects  []StoredProject `json:"projects"`
	UpdatedAt time.Time       `json:"updated_at"`
}

type installationView struct {
	ID                  int64  `json:"id"`
	Account             string `json:"account"`
	AccountType         string `json:"account_type,omitempty"`
	HTMLURL             string `json:"html_url,omitempty"`
	RepositorySelection string `json:"repository_selection,omitempty"`
}

type availableRepoView struct {
	ID             int64      `json:"id"`
	Repo           string     `json:"repo"`
	Owner          string     `json:"owner"`
	Name           string     `json:"name"`
	Private        bool       `json:"private"`
	Archived       bool       `json:"archived"`
	Disabled       bool       `json:"disabled"`
	DefaultBranch  string     `json:"default_branch"`
	HTMLURL        string     `json:"html_url,omitempty"`
	Description    string     `json:"description,omitempty"`
	PushedAt       *time.Time `json:"pushed_at,omitempty"`
	Connected      bool       `json:"connected"`
	Paused         bool       `json:"paused,omitempty"`
	InstallationID string     `json:"installation_id"`
}

type AvailableReposView struct {
	Owner           string              `json:"owner"`
	FetchedAt       time.Time           `json:"fetched_at"`
	Cached          bool                `json:"cached"`
	InstallationURL string              `json:"installation_url,omitempty"`
	Installations   []installationView  `json:"installations"`
	Repositories    []availableRepoView `json:"repositories"`
	Warning         string              `json:"warning,omitempty"`
}

type ProjectView struct {
	Repo             string     `json:"repo"`
	Open             int        `json:"open"`
	InProgress       int        `json:"in_progress"`
	ActiveRuns       int        `json:"active_runs"`
	ProductionURL    *string    `json:"production_url"`
	DeployConfigured bool       `json:"deploy_configured"`
	DeployRepo       string     `json:"deploy_repo,omitempty"`
	DeployActor      string     `json:"deploy_actor,omitempty"`
	Checks           []string   `json:"checks"`
	CheckApp         string     `json:"check_app"`
	Paused           bool       `json:"paused"`
	PausedAt         *time.Time `json:"paused_at,omitempty"`
	ConnectedAt      *time.Time `json:"connected_at,omitempty"`
	DefaultBranch    string     `json:"default_branch,omitempty"`
	Source           string     `json:"source,omitempty"`
}

type ProjectListView struct {
	Owner           string        `json:"owner"`
	Projects        []ProjectView `json:"projects"`
	InstallationURL string        `json:"installation_url,omitempty"`
	Warning         string        `json:"warning,omitempty"`
}

type ConnectProjectRequest struct {
	Repo          string   `json:"repo"`
	Checks        []string `json:"checks,omitempty"`
	CheckApp      string   `json:"check_app,omitempty"`
	DeployRepo    string   `json:"deploy_repo,omitempty"`
	DeployActor   string   `json:"deploy_actor,omitempty"`
	ProductionURL string   `json:"production_url,omitempty"`
}

type CreateLabelsResult struct {
	Repo           string          `json:"repo"`
	Created        []string        `json:"created"`
	AlreadyExisted []string        `json:"already_existed"`
	Failed         []string        `json:"failed"`
	Readiness      ReadinessReport `json:"readiness"`
}

type cachedAvailableRepos struct {
	fetchedAt       time.Time
	installations   []installationView
	installationURL string
	repos           []availableRepoView
}

type projectStore struct {
	db          *store.DB
	mu          sync.Mutex
	data        projectsDisk
	byRepo      map[string]StoredProject
	cache       *cachedAvailableRepos
	refreshGate rateGate
	checkGate   rateGate
}

func validateStoredProject(sp *StoredProject) error {
	sp.Repo = strings.ToLower(strings.TrimSpace(sp.Repo))
	sp.DeployRepo = strings.ToLower(strings.TrimSpace(sp.DeployRepo))
	sp.DeployActor = strings.TrimSpace(sp.DeployActor)
	sp.ProductionURL = strings.TrimSpace(sp.ProductionURL)
	sp.CheckApp = strings.TrimSpace(sp.CheckApp)
	sp.DefaultBranch = strings.TrimSpace(sp.DefaultBranch)
	sp.InstallationID = strings.TrimSpace(sp.InstallationID)
	if !validRepo(sp.Repo) {
		return fmt.Errorf("invalid repo %q", sp.Repo)
	}
	if sp.DeployRepo != "" && !validRepo(sp.DeployRepo) {
		return fmt.Errorf("invalid deploy_repo %q for %s", sp.DeployRepo, sp.Repo)
	}
	if sp.DeployActor != "" && !loginPattern.MatchString(sp.DeployActor) && !botPattern.MatchString(sp.DeployActor) {
		return fmt.Errorf("invalid deploy_actor %q for %s", sp.DeployActor, sp.Repo)
	}
	if sp.ProductionURL != "" {
		u, err := url.Parse(sp.ProductionURL)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return fmt.Errorf("invalid production_url for %s", sp.Repo)
		}
	}
	if sp.DefaultBranch != "" && (!branchPattern.MatchString(sp.DefaultBranch) || strings.HasPrefix(sp.DefaultBranch, "factory/")) {
		return fmt.Errorf("invalid default_branch %q for %s", sp.DefaultBranch, sp.Repo)
	}
	if sp.InstallationID != "" {
		if n, err := strconv.ParseUint(sp.InstallationID, 10, 64); err != nil || n == 0 {
			return fmt.Errorf("invalid installation_id %q for %s", sp.InstallationID, sp.Repo)
		}
	}
	if len(sp.Checks) == 0 {
		sp.Checks = slices.Clone(defaultProjectChecks)
	} else {
		cleanChecks := make([]string, 0, len(sp.Checks))
		seenCheck := map[string]bool{}
		for _, c := range sp.Checks {
			c = strings.TrimSpace(c)
			if c == "" || len(c) > 128 || strings.ContainsAny(c, "\r\n\x00") {
				return fmt.Errorf("invalid check name for %s", sp.Repo)
			}
			if !seenCheck[c] {
				cleanChecks = append(cleanChecks, c)
				seenCheck[c] = true
			}
		}
		sp.Checks = cleanChecks
	}
	if sp.CheckApp == "" {
		sp.CheckApp = defaultCheckApp
	} else if !loginPattern.MatchString(sp.CheckApp) {
		return fmt.Errorf("invalid check_app %q for %s", sp.CheckApp, sp.Repo)
	}
	return nil
}

func openProjectStore(db *store.DB, cfgProjects []Project) (*projectStore, error) {
	ps := &projectStore{
		db:          db,
		byRepo:      map[string]StoredProject{},
		refreshGate: rateGate{minGap: 5 * time.Second, max: 6, window: time.Minute},
		checkGate:   rateGate{minGap: 500 * time.Millisecond, max: 30, window: time.Minute},
	}
	raw, found, err := db.Document(projectsDocument)
	if err != nil {
		return nil, fmt.Errorf("could not read the projects: %w", err)
	}
	if !found {
		now := utcNow()
		imported := make([]StoredProject, 0, len(cfgProjects))
		seen := map[string]bool{}
		for _, p := range cfgProjects {
			sp := StoredProject{
				Repo:          strings.ToLower(p.Repo),
				Checks:        slices.Clone(p.Checks),
				CheckApp:      p.CheckApp,
				DeployRepo:    strings.ToLower(p.DeployRepo),
				DeployActor:   p.DeployActor,
				ProductionURL: p.ProductionURL,
				ConnectedAt:   now,
				UpdatedAt:     now,
				Source:        "yaml",
			}
			if err := validateStoredProject(&sp); err != nil {
				return nil, fmt.Errorf("invalid initial project configuration: %w", err)
			}
			if seen[sp.Repo] {
				return nil, fmt.Errorf("duplicate initial project %s", sp.Repo)
			}
			seen[sp.Repo] = true
			imported = append(imported, sp)
		}
		ps.data = projectsDisk{
			Version:   projectsFileVersion,
			Imported:  true,
			Projects:  imported,
			UpdatedAt: now,
		}
		ps.rebuildIndexLocked()
		if err := ps.saveLocked(); err != nil {
			return nil, fmt.Errorf("could not write the initial projects: %w", err)
		}
		return ps, nil
	}
	if ps.data, err = parseProjects(raw); err != nil {
		return nil, err
	}
	ps.rebuildIndexLocked()
	return ps, nil
}

func parseProjects(raw []byte) (projectsDisk, error) {
	if len(raw) > maxProjectsFileSize {
		return projectsDisk{}, fmt.Errorf("invalid %s: file exceeds size limit", projectsFileName)
	}
	var loaded projectsDisk
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&loaded); err != nil {
		return projectsDisk{}, fmt.Errorf("corrupt %s: %w", projectsFileName, err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return projectsDisk{}, fmt.Errorf("corrupt %s: trailing data", projectsFileName)
	}
	if loaded.Version != projectsFileVersion || !loaded.Imported || loaded.Projects == nil {
		return projectsDisk{}, fmt.Errorf("invalid %s: unexpected format or version", projectsFileName)
	}
	seen := map[string]bool{}
	for i := range loaded.Projects {
		if err := validateStoredProject(&loaded.Projects[i]); err != nil {
			return projectsDisk{}, fmt.Errorf("invalid %s entry %d: %w", projectsFileName, i, err)
		}
		repo := loaded.Projects[i].Repo
		if seen[repo] {
			return projectsDisk{}, fmt.Errorf("invalid %s: duplicate repo %s", projectsFileName, repo)
		}
		seen[repo] = true
	}
	return loaded, nil
}

func (ps *projectStore) rebuildIndexLocked() {
	idx := make(map[string]StoredProject, len(ps.data.Projects))
	for _, p := range ps.data.Projects {
		idx[p.Repo] = p
	}
	ps.byRepo = idx
}

func (ps *projectStore) saveLocked(events ...store.Event) error {
	return saveDocument(ps.db, projectsDocument, ps.data, events...)
}

func (ps *projectStore) list() []StoredProject {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	out := make([]StoredProject, len(ps.data.Projects))
	copy(out, ps.data.Projects)
	return out
}

func (ps *projectStore) get(repo string) (StoredProject, bool) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	sp, ok := ps.byRepo[strings.ToLower(repo)]
	return sp, ok
}

func (ps *projectStore) isPaused(repo string) bool {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.byRepo[strings.ToLower(repo)].Paused
}

func (ps *projectStore) add(sp StoredProject, events ...store.Event) error {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if _, exists := ps.byRepo[sp.Repo]; exists {
		return ErrProjectConflict
	}
	prev := slices.Clone(ps.data.Projects)
	prevTime := ps.data.UpdatedAt
	now := utcNow()
	ps.data.Projects = append(ps.data.Projects, sp)
	ps.data.UpdatedAt = now
	if err := ps.saveLocked(events...); err != nil {
		ps.data.Projects = prev
		ps.data.UpdatedAt = prevTime
		return err
	}
	ps.rebuildIndexLocked()
	return nil
}

func (ps *projectStore) setPaused(repo string, paused bool, events ...store.Event) (StoredProject, bool, error) {
	repo = strings.ToLower(repo)
	ps.mu.Lock()
	defer ps.mu.Unlock()
	idx := slices.IndexFunc(ps.data.Projects, func(p StoredProject) bool { return p.Repo == repo })
	if idx < 0 {
		return StoredProject{}, false, ErrProjectNotFound
	}
	cur := ps.data.Projects[idx]
	if cur.Paused == paused {
		return cur, false, nil
	}
	prev := cur
	prevTime := ps.data.UpdatedAt
	now := utcNow()
	cur.Paused = paused
	if paused {
		cur.PausedAt = &now
	} else {
		cur.PausedAt = nil
	}
	cur.UpdatedAt = now
	ps.data.Projects[idx] = cur
	ps.data.UpdatedAt = now
	if err := ps.saveLocked(events...); err != nil {
		ps.data.Projects[idx] = prev
		ps.data.UpdatedAt = prevTime
		return StoredProject{}, false, err
	}
	ps.rebuildIndexLocked()
	return cur, true, nil
}

func (ps *projectStore) remove(repo string, events ...store.Event) (StoredProject, error) {
	repo = strings.ToLower(repo)
	ps.mu.Lock()
	defer ps.mu.Unlock()
	idx := slices.IndexFunc(ps.data.Projects, func(p StoredProject) bool { return p.Repo == repo })
	if idx < 0 {
		return StoredProject{}, ErrProjectNotFound
	}
	removed := ps.data.Projects[idx]
	prev := slices.Clone(ps.data.Projects)
	prevTime := ps.data.UpdatedAt
	ps.data.Projects = slices.Delete(slices.Clone(ps.data.Projects), idx, idx+1)
	ps.data.UpdatedAt = utcNow()
	if err := ps.saveLocked(events...); err != nil {
		ps.data.Projects = prev
		ps.data.UpdatedAt = prevTime
		return StoredProject{}, err
	}
	ps.rebuildIndexLocked()
	return removed, nil
}

func (s *Service) syncProjectsFromStoreLocked() {
	stored := s.projectStore.list()
	cfgProjects := make([]Project, 0, len(stored))
	projMap := make(map[string]Project, len(stored))
	for _, sp := range stored {
		p := sp.toProject()
		cfgProjects = append(cfgProjects, p)
		projMap[p.Repo] = p
		if sp.InstallationID != "" {
			s.g.setRepoInstallation(sp.Repo, sp.InstallationID)
		}
	}
	s.cfg.Projects = cfgProjects
	s.projects = projMap
}

func (s *Service) projectSnapshot() []Project {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.cfg.Projects)
}

func (s *Service) hasProject(repo string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.projects[strings.ToLower(repo)].Repo != ""
}

func (s *Service) isProjectPausedLocked(repo string) bool {
	if s.projectStore == nil {
		return false
	}
	return s.projectStore.isPaused(repo)
}

func (s *Service) validateOwnerRepo(raw string) (string, error) {
	repo := strings.ToLower(strings.TrimSpace(raw))
	if !validRepo(repo) {
		return "", newProjectError(ErrProjectValidation, "Nome de repositório inválido. Use o formato dono/repositorio.")
	}
	owner, _, _ := strings.Cut(repo, "/")
	if !strings.EqualFold(owner, s.cfg.Owner) {
		return "", newProjectError(ErrProjectForbidden, fmt.Sprintf("Apenas repositórios de %s podem ser gerenciados aqui.", s.cfg.Owner))
	}
	if repo == s.cfg.FactoryRepo {
		return "", newProjectError(ErrProjectForbidden, "Este é o repositório da própria factory e não pode ser um projeto.")
	}
	return repo, nil
}

func (s *Service) validateConnectOptions(req ConnectProjectRequest) (StoredProject, error) {
	repo, err := s.validateOwnerRepo(req.Repo)
	if err != nil {
		return StoredProject{}, err
	}
	sp := StoredProject{
		Repo:          repo,
		Checks:        req.Checks,
		CheckApp:      req.CheckApp,
		DeployRepo:    req.DeployRepo,
		DeployActor:   req.DeployActor,
		ProductionURL: req.ProductionURL,
		Source:        "dashboard",
	}
	if err := validateStoredProject(&sp); err != nil {
		return StoredProject{}, newProjectError(ErrProjectValidation, "Configuração do projeto inválida.")
	}
	return sp, nil
}

func (s *Service) ensureAvailableRepos(ctx context.Context, refresh bool) (AvailableReposView, error) {
	now := utcNow()
	s.projectStore.mu.Lock()
	cached := s.projectStore.cache
	if !refresh && cached != nil && now.Sub(cached.fetchedAt) < availableCacheTTL {
		view := s.buildAvailableReposView(cached, true)
		s.projectStore.mu.Unlock()
		return view, nil
	}
	if refresh && !s.projectStore.refreshGate.allow(now) {
		s.projectStore.mu.Unlock()
		return AvailableReposView{}, newProjectError(ErrProjectRateLimited, "Aguarde alguns segundos antes de atualizar a lista novamente.")
	}
	s.projectStore.mu.Unlock()

	installations, err := s.g.listAppInstallations(ctx, s.cfg.Owner)
	if err != nil {
		return AvailableReposView{}, newProjectError(ErrProjectUpstream, "Não foi possível consultar as instalações do GitHub App.")
	}
	instViews := make([]installationView, 0, len(installations))
	repoViews := make([]availableRepoView, 0)
	seenRepo := map[string]bool{}
	primaryURL := ""
	var warnings []string

	for _, inst := range installations {
		instID := strconv.FormatInt(inst.ID, 10)
		safeURL := safeGitHubSettingsURL(inst.HTMLURL)
		if primaryURL == "" && safeURL != "" {
			primaryURL = safeURL
		}
		instViews = append(instViews, installationView{
			ID:                  inst.ID,
			Account:             inst.Account.Login,
			AccountType:         inst.Account.Type,
			HTMLURL:             safeURL,
			RepositorySelection: inst.RepositorySelection,
		})
		repos, listErr := s.g.listInstallationRepos(ctx, instID, s.cfg.Owner)
		if listErr != nil {
			if errors.Is(listErr, errTooManyRepos) {
				warnings = append(warnings, "A instalação retornou mais repositórios do que o limite permitido; a lista pode estar parcial.")
			} else {
				warnings = append(warnings, "Não foi possível listar todos os repositórios de uma instalação do GitHub App.")
			}
			continue
		}
		for _, r := range repos {
			if seenRepo[r.FullName] {
				continue
			}
			seenRepo[r.FullName] = true
			s.g.setRepoInstallation(r.FullName, instID)
			if r.FullName == s.cfg.FactoryRepo {
				continue
			}
			owner, name, _ := strings.Cut(r.FullName, "/")
			repoViews = append(repoViews, availableRepoView{
				ID:             r.ID,
				Repo:           r.FullName,
				Owner:          owner,
				Name:           name,
				Private:        r.Private,
				Archived:       r.Archived,
				Disabled:       r.Disabled,
				DefaultBranch:  r.DefaultBranch,
				HTMLURL:        safeGitHubRepoURL(r.HTMLURL, r.FullName),
				Description:    sanitizeTraceText(r.Description, 240),
				PushedAt:       r.PushedAt,
				InstallationID: instID,
			})
		}
	}
	slices.SortFunc(repoViews, func(a, b availableRepoView) int {
		return strings.Compare(a.Repo, b.Repo)
	})
	fresh := &cachedAvailableRepos{
		fetchedAt:       utcNow(),
		installations:   instViews,
		installationURL: primaryURL,
		repos:           repoViews,
	}
	s.projectStore.mu.Lock()
	s.projectStore.cache = fresh
	view := s.buildAvailableReposView(fresh, false)
	s.projectStore.mu.Unlock()
	if len(warnings) > 0 {
		view.Warning = strings.Join(warnings, " ")
	}
	return view, nil
}

func (s *Service) buildAvailableReposView(cached *cachedAvailableRepos, isCached bool) AvailableReposView {
	connected := make(map[string]StoredProject, len(s.projectStore.byRepo))
	for k, v := range s.projectStore.byRepo {
		connected[k] = v
	}
	repos := make([]availableRepoView, len(cached.repos))
	for i, r := range cached.repos {
		copyRepo := r
		if sp, ok := connected[r.Repo]; ok {
			copyRepo.Connected = true
			copyRepo.Paused = sp.Paused
		}
		repos[i] = copyRepo
	}
	insts := make([]installationView, len(cached.installations))
	copy(insts, cached.installations)
	return AvailableReposView{
		Owner:           s.cfg.Owner,
		FetchedAt:       cached.fetchedAt,
		Cached:          isCached,
		InstallationURL: cached.installationURL,
		Installations:   insts,
		Repositories:    repos,
	}
}

// ListProjects returns the currently connected projects with board counts.
func (s *Service) ListProjects(_ context.Context) ProjectListView {
	s.mu.Lock()
	cfgProjects := slices.Clone(s.cfg.Projects)
	storedByRepo := make(map[string]StoredProject)
	if s.projectStore != nil {
		for _, sp := range s.projectStore.list() {
			storedByRepo[sp.Repo] = sp
		}
	}
	activeRunsByRepo := map[string]int{}
	for k, rec := range s.state.data.Items {
		if rec == nil {
			continue
		}
		repo, _ := splitKey(k)
		for _, unit := range rec.units() {
			if unit.Active != nil {
				activeRunsByRepo[repo]++
			}
		}
	}
	instURL := ""
	if s.projectStore != nil {
		s.projectStore.mu.Lock()
		if s.projectStore.cache != nil {
			instURL = s.projectStore.cache.installationURL
		}
		s.projectStore.mu.Unlock()
	}
	s.mu.Unlock()

	s.viewMu.RLock()
	items := slices.Clone(s.view.Items)
	s.viewMu.RUnlock()

	out := make([]ProjectView, 0, len(cfgProjects))
	for _, p := range cfgProjects {
		sp := storedByRepo[p.Repo]
		checks := slices.Clone(p.Checks)
		if len(checks) == 0 {
			checks = slices.Clone(defaultProjectChecks)
		}
		checkApp := p.CheckApp
		if checkApp == "" {
			checkApp = defaultCheckApp
		}
		entry := ProjectView{
			Repo:             p.Repo,
			ActiveRuns:       activeRunsByRepo[p.Repo],
			DeployConfigured: p.DeployActor != "",
			DeployRepo:       p.DeployRepo,
			DeployActor:      p.DeployActor,
			Checks:           checks,
			CheckApp:         checkApp,
			Paused:           sp.Paused,
			PausedAt:         sp.PausedAt,
			DefaultBranch:    sp.DefaultBranch,
			Source:           sp.Source,
		}
		if !sp.ConnectedAt.IsZero() {
			t := sp.ConnectedAt
			entry.ConnectedAt = &t
		}
		if u, e := url.Parse(p.ProductionURL); e == nil && u.Scheme == "https" && u.Host != "" && u.User == nil {
			prodURL := p.ProductionURL
			entry.ProductionURL = &prodURL
		}
		for _, it := range items {
			if it.Repo != p.Repo {
				continue
			}
			if it.Stage != "done" {
				entry.Open++
			}
			if it.Stage == "in-progress" {
				entry.InProgress++
			}
		}
		out = append(out, entry)
	}
	return ProjectListView{
		Owner:           s.cfg.Owner,
		Projects:        out,
		InstallationURL: instURL,
	}
}

// ListAvailableRepositories lists repositories accessible to the App installation(s)
// belonging to the configured owner.
func (s *Service) ListAvailableRepositories(ctx context.Context, refresh bool) (AvailableReposView, error) {
	return s.ensureAvailableRepos(ctx, refresh)
}

func (s *Service) findAvailableRepo(ctx context.Context, repo string) (availableRepoView, bool, error) {
	avail, err := s.ensureAvailableRepos(ctx, false)
	if err != nil {
		return availableRepoView{}, false, err
	}
	for _, r := range avail.Repositories {
		if r.Repo == repo {
			return r, true, nil
		}
	}
	return availableRepoView{}, false, nil
}

// CreateMissingProjectLabels creates only explicitly confirmed missing canonical board labels.
func (s *Service) CreateMissingProjectLabels(ctx context.Context, repo string, requested []string, confirm bool) (CreateLabelsResult, error) {
	if !confirm {
		return CreateLabelsResult{}, newProjectError(ErrProjectValidation, "Confirme a lista de labels antes de criá-las.")
	}
	repo, err := s.validateOwnerRepo(repo)
	if err != nil {
		return CreateLabelsResult{}, err
	}
	if len(requested) == 0 || len(requested) > len(boardLabels) {
		return CreateLabelsResult{}, newProjectError(ErrProjectValidation, "Informe quais labels faltantes devem ser criadas.")
	}
	specs := make([]boardLabelSpec, 0, len(requested))
	seenReq := map[string]bool{}
	for _, raw := range requested {
		spec, ok := boardLabelSpecByName(raw)
		if !ok {
			return CreateLabelsResult{}, newProjectError(ErrProjectValidation, "A lista contém uma label fora do contrato da fábrica.")
		}
		lower := strings.ToLower(spec.Name)
		if !seenReq[lower] {
			specs = append(specs, spec)
			seenReq[lower] = true
		}
	}
	meta, metaErr := s.g.getRepoMetadata(ctx, repo)
	if metaErr != nil {
		var renamed repoRenamedError
		if errors.As(metaErr, &renamed) {
			return CreateLabelsResult{}, newProjectError(ErrProjectConflict, formatRenamedRepoMsg(renamed))
		}
		if metaErr == statusError(http.StatusNotFound) {
			return CreateLabelsResult{}, newProjectError(ErrProjectNotFound, "Repositório não encontrado ou sem acesso do GitHub App.")
		}
		return CreateLabelsResult{}, newProjectError(ErrProjectUpstream, "Não foi possível confirmar o repositório no GitHub.")
	}
	if meta.Archived || meta.Disabled {
		return CreateLabelsResult{}, newProjectError(ErrProjectConflict, "Não é possível criar labels em um repositório arquivado ou desabilitado.")
	}
	existing, err := s.g.listRepoLabels(ctx, repo)
	if err != nil {
		if err == statusError(http.StatusForbidden) || err == statusError(http.StatusUnauthorized) {
			return CreateLabelsResult{}, newProjectError(ErrProjectForbidden, "O GitHub App não tem permissão de Issues (write) para gerenciar labels.")
		}
		return CreateLabelsResult{}, newProjectError(ErrProjectUpstream, "Não foi possível consultar as labels existentes no GitHub.")
	}
	existingSet := make(map[string]bool, len(existing))
	for _, l := range existing {
		existingSet[strings.ToLower(l.Name)] = true
	}
	res := CreateLabelsResult{
		Repo:           repo,
		Created:        []string{},
		AlreadyExisted: []string{},
		Failed:         []string{},
	}
	for _, spec := range specs {
		if existingSet[strings.ToLower(spec.Name)] {
			res.AlreadyExisted = append(res.AlreadyExisted, spec.Name)
			continue
		}
		created, createErr := s.g.createRepoLabel(ctx, repo, spec)
		if createErr != nil {
			slog.Warn("failed to create project label", "repo", repo, "label", spec.Name, "error", createErr)
			res.Failed = append(res.Failed, spec.Name)
			continue
		}
		if created {
			res.Created = append(res.Created, spec.Name)
		} else {
			res.AlreadyExisted = append(res.AlreadyExisted, spec.Name)
		}
		existingSet[strings.ToLower(spec.Name)] = true
	}
	slog.Info("project labels ensured", "repo", repo, "created", len(res.Created), "existing", len(res.AlreadyExisted), "failed", len(res.Failed))
	report, _ := s.checkProjectReadiness(ctx, repo, nil)
	res.Readiness = report
	return res, nil
}

// ConnectProject validates readiness deterministically and connects a project without restart.
func (s *Service) ConnectProject(ctx context.Context, req ConnectProjectRequest) (ProjectView, error) {
	sp, err := s.validateConnectOptions(req)
	if err != nil {
		return ProjectView{}, err
	}
	s.mu.Lock()
	if s.fatal != nil {
		s.mu.Unlock()
		return ProjectView{}, newProjectError(ErrProjectUnavailable, "Despachante indisponível.")
	}
	if s.projects[sp.Repo].Repo != "" {
		s.mu.Unlock()
		return ProjectView{}, newProjectError(ErrProjectConflict, "Este repositório já está conectado.")
	}
	s.mu.Unlock()

	if availRepo, found, availErr := s.findAvailableRepo(ctx, sp.Repo); availErr == nil && found {
		sp.InstallationID = availRepo.InstallationID
		sp.RepoID = availRepo.ID
		s.g.setRepoInstallation(sp.Repo, availRepo.InstallationID)
	}

	report, err := s.checkProjectReadiness(ctx, sp.Repo, sp.Checks)
	if err != nil {
		return ProjectView{}, err
	}
	if !report.Ready {
		return ProjectView{}, &projectError{
			Kind:    ErrProjectNotReady,
			Message: "O repositório ainda tem pendências obrigatórias antes de conectar.",
			Report:  &report,
		}
	}
	if report.RepoID != 0 {
		sp.RepoID = report.RepoID
	}
	sp.DefaultBranch = report.DefaultBranch
	now := utcNow()
	sp.ConnectedAt = now
	sp.UpdatedAt = now

	s.mu.Lock()
	if s.fatal != nil {
		s.mu.Unlock()
		return ProjectView{}, newProjectError(ErrProjectUnavailable, "Despachante indisponível.")
	}
	if s.projects[sp.Repo].Repo != "" {
		s.mu.Unlock()
		return ProjectView{}, newProjectError(ErrProjectConflict, "Este repositório já está conectado.")
	}
	// Reset notification baseline first so the state and the projects never drift on save failure.
	if s.state.data.Notify != nil && s.state.data.Notify.BaselineRepos != nil && s.state.data.Notify.BaselineRepos[sp.Repo] {
		delete(s.state.data.Notify.BaselineRepos, sp.Repo)
		if err := s.save(); err != nil {
			s.state.data.Notify.BaselineRepos[sp.Repo] = true
			s.mu.Unlock()
			return ProjectView{}, newProjectError(ErrProjectUnavailable, "Não foi possível atualizar o estado do despachante.")
		}
	}
	ev := eventFromContext(ctx, store.Event{
		Kind:   "project_connected",
		Detail: eventDetail(map[string]string{"repo": sp.Repo}),
	})
	if err := s.projectStore.add(sp, ev); err != nil {
		s.mu.Unlock()
		if errors.Is(err, ErrProjectConflict) {
			return ProjectView{}, newProjectError(ErrProjectConflict, "Este repositório já está conectado.")
		}
		return ProjectView{}, newProjectError(ErrProjectUnavailable, "Não foi possível salvar a lista de projetos no disco.")
	}
	s.syncProjectsFromStoreLocked()
	s.mu.Unlock()
	s.signalWake()
	slog.Info("project connected", "repo", sp.Repo, "default_branch", sp.DefaultBranch)

	for _, pv := range s.ListProjects(ctx).Projects {
		if pv.Repo == sp.Repo {
			return pv, nil
		}
	}
	return ProjectView{Repo: sp.Repo, Checks: sp.Checks, CheckApp: sp.CheckApp, DefaultBranch: sp.DefaultBranch, Source: sp.Source, ConnectedAt: &sp.ConnectedAt}, nil
}

// PauseProject stops new runs for a connected project. When activeRunAction is "stop",
// it also requests stops for active executions outside s.mu; "finish" lets them finish.
func (s *Service) PauseProject(ctx context.Context, repo, activeRunAction string) (ProjectView, error) {
	repo = strings.ToLower(strings.TrimSpace(repo))
	if !validRepo(repo) {
		return ProjectView{}, newProjectError(ErrProjectValidation, "Nome de repositório inválido.")
	}
	if activeRunAction == "" {
		activeRunAction = "finish"
	}
	if activeRunAction != "finish" && activeRunAction != "stop" {
		return ProjectView{}, newProjectError(ErrProjectValidation, "Escolha entre deixar a execução terminar (finish) ou parar agora (stop).")
	}

	s.mu.Lock()
	if s.fatal != nil {
		s.mu.Unlock()
		return ProjectView{}, newProjectError(ErrProjectUnavailable, "Despachante indisponível.")
	}
	if s.projects[repo].Repo == "" {
		s.mu.Unlock()
		return ProjectView{}, newProjectError(ErrProjectNotFound, "Projeto não encontrado.")
	}
	ev := eventFromContext(ctx, store.Event{
		Kind:   "project_paused",
		Detail: eventDetail(map[string]string{"repo": repo, "active_run_action": activeRunAction}),
	})
	sp, changed, err := s.projectStore.setPaused(repo, true, ev)
	if err != nil {
		s.mu.Unlock()
		if errors.Is(err, ErrProjectNotFound) {
			return ProjectView{}, newProjectError(ErrProjectNotFound, "Projeto não encontrado.")
		}
		return ProjectView{}, newProjectError(ErrProjectUnavailable, "Não foi possível salvar o estado do projeto.")
	}
	var stopIDs []string
	if activeRunAction == "stop" {
		for k, rec := range s.state.data.Items {
			itemRepo, _ := splitKey(k)
			if itemRepo != repo || rec == nil {
				continue
			}
			if ids := s.stopTaskLocked(rec); len(ids) > 0 {
				stopIDs = append(stopIDs, ids...)
				s.bumpItemEpochLocked(k)
			}
		}
	}
	s.mu.Unlock()

	for _, id := range stopIDs {
		if stopErr := s.requestRunnerStop(ctx, id); stopErr != nil {
			slog.Warn("failed to stop active run while pausing project", "repo", repo, "run_id", id, "error", stopErr)
		}
	}
	if changed || len(stopIDs) > 0 {
		s.signalWake()
		slog.Info("project paused", "repo", repo, "active_run_action", activeRunAction, "stopped_runs", len(stopIDs))
	}
	for _, pv := range s.ListProjects(ctx).Projects {
		if pv.Repo == repo {
			return pv, nil
		}
	}
	return ProjectView{Repo: sp.Repo, Paused: true, PausedAt: sp.PausedAt}, nil
}

// ResumeProject re-enables scheduling new runs for a paused project.
func (s *Service) ResumeProject(ctx context.Context, repo string) (ProjectView, error) {
	repo = strings.ToLower(strings.TrimSpace(repo))
	if !validRepo(repo) {
		return ProjectView{}, newProjectError(ErrProjectValidation, "Nome de repositório inválido.")
	}
	s.mu.Lock()
	if s.fatal != nil {
		s.mu.Unlock()
		return ProjectView{}, newProjectError(ErrProjectUnavailable, "Despachante indisponível.")
	}
	if s.projects[repo].Repo == "" {
		s.mu.Unlock()
		return ProjectView{}, newProjectError(ErrProjectNotFound, "Projeto não encontrado.")
	}
	ev := eventFromContext(ctx, store.Event{
		Kind:   "project_resumed",
		Detail: eventDetail(map[string]string{"repo": repo}),
	})
	sp, changed, err := s.projectStore.setPaused(repo, false, ev)
	if err != nil {
		s.mu.Unlock()
		if errors.Is(err, ErrProjectNotFound) {
			return ProjectView{}, newProjectError(ErrProjectNotFound, "Projeto não encontrado.")
		}
		return ProjectView{}, newProjectError(ErrProjectUnavailable, "Não foi possível salvar o estado do projeto.")
	}
	s.mu.Unlock()
	if changed {
		s.signalWake()
		slog.Info("project resumed", "repo", repo)
	}
	for _, pv := range s.ListProjects(ctx).Projects {
		if pv.Repo == repo {
			return pv, nil
		}
	}
	return ProjectView{Repo: sp.Repo, Paused: false}, nil
}

// DisconnectProject removes a project from the dispatcher without changing anything on GitHub.
// Refuses while any execution for the project is still active.
func (s *Service) DisconnectProject(ctx context.Context, repo string, confirm bool) error {
	if !confirm {
		return newProjectError(ErrProjectValidation, "Confirme a desconexão do projeto.")
	}
	repo = strings.ToLower(strings.TrimSpace(repo))
	if !validRepo(repo) {
		return newProjectError(ErrProjectValidation, "Nome de repositório inválido.")
	}
	s.mu.Lock()
	if s.fatal != nil {
		s.mu.Unlock()
		return newProjectError(ErrProjectUnavailable, "Despachante indisponível.")
	}
	if s.projects[repo].Repo == "" {
		s.mu.Unlock()
		return newProjectError(ErrProjectNotFound, "Projeto não encontrado.")
	}
	for k, rec := range s.state.data.Items {
		itemRepo, _ := splitKey(k)
		if itemRepo == repo && rec.busy() {
			s.mu.Unlock()
			return newProjectError(ErrProjectConflict, "Há uma execução em andamento neste projeto. Pause e aguarde terminar ou pare a execução antes de desconectar.")
		}
	}
	// Persist cleared correction references and notification baseline BEFORE removing
	// the project from projects.json, so a save failure leaves both stores consistent.
	var checkoutIDs []string
	savedCorrections := map[string]*formatCorrection{}
	stateDirty := false
	for k, rec := range s.state.data.Items {
		itemRepo, _ := splitKey(k)
		if itemRepo == repo && rec != nil && rec.FormatCorrection != nil {
			savedCorrections[k] = rec.FormatCorrection
			if id := rec.FormatCorrection.CheckoutID; id != "" {
				checkoutIDs = append(checkoutIDs, id)
			}
			rec.FormatCorrection = nil
			stateDirty = true
		}
	}
	hadBaseline := false
	if s.state.data.Notify != nil && s.state.data.Notify.BaselineRepos != nil && s.state.data.Notify.BaselineRepos[repo] {
		delete(s.state.data.Notify.BaselineRepos, repo)
		hadBaseline = true
		stateDirty = true
	}
	if stateDirty {
		if err := s.save(); err != nil {
			for k, fc := range savedCorrections {
				if rec := s.state.data.Items[k]; rec != nil {
					rec.FormatCorrection = fc
				}
			}
			if hadBaseline {
				s.state.data.Notify.BaselineRepos[repo] = true
			}
			s.mu.Unlock()
			return newProjectError(ErrProjectUnavailable, "Não foi possível atualizar o estado do despachante.")
		}
	}
	ev := eventFromContext(ctx, store.Event{
		Kind:   "project_disconnected",
		Detail: eventDetail(map[string]string{"repo": repo}),
	})
	if _, err := s.projectStore.remove(repo, ev); err != nil {
		s.mu.Unlock()
		if errors.Is(err, ErrProjectNotFound) {
			return newProjectError(ErrProjectNotFound, "Projeto não encontrado.")
		}
		return newProjectError(ErrProjectUnavailable, "Não foi possível atualizar a lista de projetos no disco.")
	}
	s.syncProjectsFromStoreLocked()
	s.mu.Unlock()

	for _, id := range checkoutIDs {
		s.removeCheckoutDirs(card{repo: repo}, id)
	}

	s.timelineMu.Lock()
	for k := range s.timelineByIssue {
		itemRepo, _ := splitKey(k)
		if itemRepo == repo {
			delete(s.timelineByIssue, k)
		}
	}
	s.timelineMu.Unlock()

	s.viewMu.Lock()
	filtered := make([]board.Item, 0, len(s.view.Items))
	for _, it := range s.view.Items {
		if it.Repo != repo {
			filtered = append(filtered, it)
		}
	}
	for k := range s.details {
		itemRepo, _ := splitKey(k)
		if itemRepo == repo {
			delete(s.details, k)
		}
	}
	s.view.Items = filtered
	s.view.GeneratedAt = utcNow()
	s.signalView()
	s.viewMu.Unlock()

	s.signalWake()
	slog.Info("project disconnected", "repo", repo)
	return nil
}

// --- HTTP handlers ---

func writeProjectError(w http.ResponseWriter, err error) {
	var pe *projectError
	if !errors.As(err, &pe) {
		fail(w, http.StatusInternalServerError, "Erro interno ao processar projeto.")
		return
	}
	status := http.StatusInternalServerError
	switch {
	case errors.Is(pe.Kind, ErrProjectValidation):
		status = http.StatusBadRequest
	case errors.Is(pe.Kind, ErrProjectForbidden):
		status = http.StatusForbidden
	case errors.Is(pe.Kind, ErrProjectNotFound):
		status = http.StatusNotFound
	case errors.Is(pe.Kind, ErrProjectConflict):
		status = http.StatusConflict
	case errors.Is(pe.Kind, ErrProjectNotReady):
		status = http.StatusUnprocessableEntity
	case errors.Is(pe.Kind, ErrProjectRateLimited):
		status = http.StatusTooManyRequests
	case errors.Is(pe.Kind, ErrProjectUpstream):
		status = http.StatusBadGateway
	case errors.Is(pe.Kind, ErrProjectUnavailable):
		status = http.StatusServiceUnavailable
	}
	if pe.Report != nil {
		reply(w, status, map[string]any{"error": pe.Message, "readiness": pe.Report})
		return
	}
	fail(w, status, pe.Message)
}

func (s *Service) projectList(w http.ResponseWriter, r *http.Request) {
	reply(w, http.StatusOK, s.ListProjects(r.Context()))
}

func (s *Service) listAvailableProjects(w http.ResponseWriter, r *http.Request) {
	refresh := r.URL.Query().Get("refresh") == "1"
	view, err := s.ListAvailableRepositories(r.Context(), refresh)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	reply(w, http.StatusOK, view)
}

func (s *Service) refreshAvailableProjects(w http.ResponseWriter, r *http.Request) {
	var empty struct{}
	if !readOptionalJSON(w, r, &empty) {
		return
	}
	view, err := s.ListAvailableRepositories(r.Context(), true)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	reply(w, http.StatusOK, view)
}

func (s *Service) checkProject(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Repo   string   `json:"repo"`
		Checks []string `json:"checks,omitempty"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	report, err := s.CheckProjectReadiness(r.Context(), req.Repo, req.Checks)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	reply(w, http.StatusOK, report)
}

func (s *Service) connectProject(w http.ResponseWriter, r *http.Request) {
	var req ConnectProjectRequest
	if !readJSON(w, r, &req) {
		return
	}
	pv, err := s.ConnectProject(r.Context(), req)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	reply(w, http.StatusCreated, pv)
}

func (s *Service) createProjectLabels(w http.ResponseWriter, r *http.Request) {
	repo := r.PathValue("owner") + "/" + r.PathValue("repo")
	var req struct {
		Labels  []string `json:"labels"`
		Confirm bool     `json:"confirm"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	res, err := s.CreateMissingProjectLabels(r.Context(), repo, req.Labels, req.Confirm)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	reply(w, http.StatusOK, res)
}

func (s *Service) pauseProject(w http.ResponseWriter, r *http.Request) {
	repo := r.PathValue("owner") + "/" + r.PathValue("repo")
	var req struct {
		ActiveRunAction string `json:"active_run_action"`
	}
	if !readOptionalJSON(w, r, &req) {
		return
	}
	pv, err := s.PauseProject(r.Context(), repo, req.ActiveRunAction)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	reply(w, http.StatusOK, pv)
}

func (s *Service) resumeProject(w http.ResponseWriter, r *http.Request) {
	repo := r.PathValue("owner") + "/" + r.PathValue("repo")
	var empty struct{}
	if !readOptionalJSON(w, r, &empty) {
		return
	}
	pv, err := s.ResumeProject(r.Context(), repo)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	reply(w, http.StatusOK, pv)
}

func (s *Service) disconnectProject(w http.ResponseWriter, r *http.Request) {
	repo := r.PathValue("owner") + "/" + r.PathValue("repo")
	var req struct {
		Confirm bool `json:"confirm"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if err := s.DisconnectProject(r.Context(), repo, req.Confirm); err != nil {
		writeProjectError(w, err)
		return
	}
	reply(w, http.StatusOK, map[string]any{"disconnected": true, "repo": strings.ToLower(repo)})
}
