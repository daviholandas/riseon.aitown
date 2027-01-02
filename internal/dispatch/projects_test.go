package dispatch

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

type fakeProjectRepo struct {
	id            int64
	fullName      string
	owner         string
	private       bool
	archived      bool
	disabled      bool
	defaultBranch string
	renamedTo     string // when non-empty, GET /repos/{repo} returns 301 or new full_name
	rename301     bool
	files         map[string]string
	fileTypes     map[string]string // optional override: "symlink", "submodule"
	fileStatus    map[string]int    // optional HTTP status override per path
	dirs          map[string]bool
	labels        []ghLabel
	labelStatus   int
	labelCreateOK bool // default true when nil; controlled by denyLabelCreate
	denyLabelPost bool
	rules         []ghBranchRule
	rulesStatus   int
	metaStatus    int
}

type fakeProjectsGitHub struct {
	mu             sync.Mutex
	owner          string
	installations  []ghInstallation
	reposByInstall map[int64][]*fakeProjectRepo
	repos          map[string]*fakeProjectRepo
	labelPosts     map[string][]string
	installCalls   int
	repoListCalls  int
	pageSize       int
	baseURL        string
	failLabelOnce  map[string]bool
}

func newFakeProjectsGitHub(owner string) *fakeProjectsGitHub {
	return &fakeProjectsGitHub{
		owner:          owner,
		reposByInstall: map[int64][]*fakeProjectRepo{},
		repos:          map[string]*fakeProjectRepo{},
		labelPosts:     map[string][]string{},
		failLabelOnce:  map[string]bool{},
		pageSize:       100,
	}
}

func (f *fakeProjectsGitHub) addRepo(instID int64, r *fakeProjectRepo) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.files == nil {
		r.files = map[string]string{}
	}
	if r.fileTypes == nil {
		r.fileTypes = map[string]string{}
	}
	if r.fileStatus == nil {
		r.fileStatus = map[string]int{}
	}
	if r.dirs == nil {
		r.dirs = map[string]bool{}
	}
	if r.defaultBranch == "" {
		r.defaultBranch = "main"
	}
	if r.owner == "" {
		r.owner, _, _ = strings.Cut(r.fullName, "/")
	}
	f.reposByInstall[instID] = append(f.reposByInstall[instID], r)
	f.repos[strings.ToLower(r.fullName)] = r
}

func (f *fakeProjectsGitHub) makePreparedRepo(id int64, fullName, factoryYAML, miseTOML, codeowners string) *fakeProjectRepo {
	allLabels := make([]ghLabel, 0, len(boardLabels))
	for _, spec := range boardLabels {
		allLabels = append(allLabels, ghLabel{Name: spec.Name, Color: spec.Color, Description: spec.Description})
	}
	return &fakeProjectRepo{
		id:            id,
		fullName:      fullName,
		defaultBranch: "main",
		private:       true,
		files: map[string]string{
			"factory.yaml": factoryYAML,
			"AGENTS.md":    "# Agents\nRun `mise run verify` from the repository root.\n",
			"mise.toml":    miseTOML,
			".github/workflows/project.yml": `name: project
on:
  pull_request:
  push:
    branches: [main]
jobs:
  verify:
    uses: octo-org/factory-ci/.github/workflows/verify.yml@1111111111111111111111111111111111111111
  security:
    uses: octo-org/factory-ci/.github/workflows/security.yml@1111111111111111111111111111111111111111
  delivery:
    uses: octo-org/factory-ci/.github/workflows/delivery.yml@1111111111111111111111111111111111111111
`,
			".github/CODEOWNERS": codeowners,
		},
		fileTypes:  map[string]string{},
		fileStatus: map[string]int{},
		dirs:       map[string]bool{"specs": true},
		labels:     allLabels,
		rules: []ghBranchRule{
			{Type: "pull_request"},
			{Type: "required_status_checks", Parameters: json.RawMessage(`{"required_status_checks":[{"context":"verify / verify"},{"context":"security / security"}]}`)},
		},
	}
}

func (f *fakeProjectsGitHub) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if r.URL.Path == "/app/installations" && r.Method == "GET" {
		f.installCalls++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(f.installations)
		return
	}
	if r.URL.Path == "/installation/repositories" && r.Method == "GET" {
		f.repoListCalls++
		var all []ghRepo
		for _, inst := range f.installations {
			for _, repo := range f.reposByInstall[inst.ID] {
				if repo.owner != "" && !strings.EqualFold(repo.owner, f.owner) && len(f.installations) == 1 {
					// Keep in listing so the server-side filter is exercised.
				}
				_, name, _ := strings.Cut(repo.fullName, "/")
				var gr ghRepo
				gr.ID = repo.id
				gr.Name = name
				gr.FullName = repo.fullName
				gr.Owner.Login = repo.owner
				gr.Private = repo.private
				gr.Archived = repo.archived
				gr.Disabled = repo.disabled
				gr.DefaultBranch = repo.defaultBranch
				gr.HTMLURL = "https://github.com/" + repo.fullName
				all = append(all, gr)
			}
		}
		page := 1
		if p := r.URL.Query().Get("page"); p != "" {
			_, _ = fmt.Sscanf(p, "%d", &page)
		}
		ps := f.pageSize
		if ps <= 0 {
			ps = 100
		}
		start := (page - 1) * ps
		if start > len(all) {
			start = len(all)
		}
		end := start + ps
		if end > len(all) {
			end = len(all)
		}
		if end < len(all) {
			nextURL := fmt.Sprintf("%s/installation/repositories?per_page=%d&page=%d", f.baseURL, ps, page+1)
			w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="next"`, nextURL))
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(all), "repositories": all[start:end]})
		return
	}

	if !strings.HasPrefix(r.URL.Path, "/repos/") {
		http.NotFound(w, r)
		return
	}
	trimmed := strings.TrimPrefix(r.URL.Path, "/repos/")
	parts := strings.SplitN(trimmed, "/", 3)
	if len(parts) < 2 {
		http.NotFound(w, r)
		return
	}
	repoName := strings.ToLower(parts[0] + "/" + parts[1])
	rest := ""
	if len(parts) == 3 {
		rest = "/" + parts[2]
	}
	repo := f.repos[repoName]
	if repo == nil {
		http.NotFound(w, r)
		return
	}

	// Issues listing for Tick tests
	if rest == "/issues" && r.Method == "GET" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]issue{})
		return
	}

	if rest == "" && r.Method == "GET" {
		if repo.metaStatus != 0 {
			w.WriteHeader(repo.metaStatus)
			return
		}
		if repo.renamedTo != "" && repo.rename301 {
			w.Header().Set("Location", f.baseURL+"/repos/"+repo.renamedTo)
			w.WriteHeader(http.StatusMovedPermanently)
			return
		}
		full := repo.fullName
		if repo.renamedTo != "" {
			full = repo.renamedTo
		}
		_, name, _ := strings.Cut(full, "/")
		var gr ghRepo
		gr.ID = repo.id
		gr.Name = name
		gr.FullName = full
		gr.Owner.Login = repo.owner
		gr.Private = repo.private
		gr.Archived = repo.archived
		gr.Disabled = repo.disabled
		gr.DefaultBranch = repo.defaultBranch
		gr.HTMLURL = "https://github.com/" + full
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(gr)
		return
	}

	if strings.HasPrefix(rest, "/contents/") && r.Method == "GET" {
		p := strings.TrimPrefix(rest, "/contents/")
		if status := repo.fileStatus[p]; status != 0 {
			w.WriteHeader(status)
			return
		}
		if repo.dirs[p] {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]map[string]any{{"name": "index.md", "type": "file"}})
			return
		}
		content, ok := repo.files[p]
		if !ok {
			http.NotFound(w, r)
			return
		}
		fileType := "file"
		if override := repo.fileTypes[p]; override != "" {
			fileType = override
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"type":     fileType,
			"size":     len(content),
			"encoding": "base64",
			"content":  base64.StdEncoding.EncodeToString([]byte(content)),
		})
		return
	}

	if rest == "/labels" && r.Method == "GET" {
		if repo.labelStatus != 0 {
			w.WriteHeader(repo.labelStatus)
			return
		}
		page := 1
		if p := r.URL.Query().Get("page"); p != "" {
			_, _ = fmt.Sscanf(p, "%d", &page)
		}
		ps := f.pageSize
		if ps <= 0 {
			ps = 100
		}
		start := (page - 1) * ps
		if start > len(repo.labels) {
			start = len(repo.labels)
		}
		end := start + ps
		if end > len(repo.labels) {
			end = len(repo.labels)
		}
		if end < len(repo.labels) {
			nextURL := fmt.Sprintf("%s/repos/%s/labels?per_page=%d&page=%d", f.baseURL, repoName, ps, page+1)
			w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="next"`, nextURL))
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(repo.labels[start:end])
		return
	}

	if rest == "/labels" && r.Method == "POST" {
		if repo.denyLabelPost {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var body ghLabel
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for _, existing := range repo.labels {
			if strings.EqualFold(existing.Name, body.Name) {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"message": "Validation Failed",
					"errors":  []map[string]string{{"code": "already_exists", "field": "name"}},
				})
				return
			}
		}
		f.labelPosts[repoName] = append(f.labelPosts[repoName], body.Name)
		repo.labels = append(repo.labels, body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(body)
		return
	}

	if strings.HasPrefix(rest, "/rules/branches/") && r.Method == "GET" {
		if repo.rulesStatus != 0 {
			w.WriteHeader(repo.rulesStatus)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(repo.rules)
		return
	}

	http.NotFound(w, r)
}

func newProjectFixture(t *testing.T, owner string, initialProjects []Project) (*Service, *fakeProjectsGitHub, string) {
	t.Helper()
	fgh := newFakeProjectsGitHub(owner)
	inst := ghInstallation{
		ID:                  4242,
		HTMLURL:             "https://github.com/organizations/" + owner + "/settings/installations/4242",
		RepositorySelection: "selected",
	}
	inst.Account.Login = owner
	inst.Account.Type = "Organization"
	fgh.installations = []ghInstallation{inst}

	srv := httptest.NewServer(http.HandlerFunc(fgh.serve))
	fgh.baseURL = srv.URL
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	workspaces := filepath.Join(dir, "workspaces")
	stateDir := filepath.Join(dir, "state")
	if err := os.MkdirAll(workspaces, 0700); err != nil {
		t.Fatal(err)
	}
	hash := testHash(t, testPassphrase)
	client := srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	g := &GitHub{base: srv.URL, gitBase: dir, client: client, testToken: fakeToken, installation: "4242"}
	cfg := Config{
		Owner:        owner,
		AppBot:       testBot,
		Authors:      []string{allowedAuthor},
		Projects:     initialProjects,
		Origin:       "https://factory.example.com",
		PasswordHash: hash,
		StateDir:     stateDir,
		Workspaces:   workspaces,
		Socket:       "/unused",
		StaticDir:    dir,
	}
	s, err := New(cfg, g)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, fgh, stateDir
}

func TestProjectsTwoStacksAndReadiness(t *testing.T) {
	s, fgh, _ := newProjectFixture(t, "octo-org", []Project{{Repo: "octo-org/initial"}})

	// Stack 1: Go CLI with delivery: none
	goRepo := fgh.makePreparedRepo(
		101,
		"octo-org/go-cli",
		"kind: cli\ndelivery: none\nsensitive_paths:\n  - mise.toml\n  - internal/auth\n",
		"[tools]\ngo = \"1.25\"\n\n[tasks.verify]\nrun = \"go test ./...\"\n",
		"/.github/ @octo-org/maintainers\n/factory.yaml @octo-org/maintainers\n.gitleaks.toml @octo-org/maintainers\n.gitleaksignore @octo-org/maintainers\n.semgrepignore @octo-org/maintainers\n.trivyignore @octo-org/maintainers\n.trivyignore.yaml @octo-org/maintainers\ntrivy.yaml @octo-org/maintainers\nosv-scanner.toml @octo-org/maintainers\n/mise.toml @octo-org/maintainers\n/internal/auth @octo-org/maintainers\n",
	)
	fgh.addRepo(4242, goRepo)

	// Stack 2: Node/Python web service with delivery: compose and multiple images
	webRepo := fgh.makePreparedRepo(
		102,
		"octo-org/web-app",
		"kind: web\ndelivery: compose\nimages:\n  - name: api\n    dockerfile: services/api/Dockerfile\n    context: services/api\nsensitive_paths:\n  - mise.toml\n  - db/migrations\n",
		"[tools]\nnode = \"22\"\n\n[tasks]\nverify = \"npm test\"\n",
		"* @octo-org/maintainers\n",
	)
	fgh.addRepo(4242, webRepo)

	for _, name := range []string{"octo-org/go-cli", "octo-org/web-app"} {
		report, err := s.checkProjectReadiness(context.Background(), name, nil)
		if err != nil {
			t.Fatalf("%s check failed: %v", name, err)
		}
		if !report.Ready {
			t.Fatalf("%s should be ready, got checks: %+v", name, report.Checks)
		}
		pv, err := s.ConnectProject(context.Background(), ConnectProjectRequest{Repo: name})
		if err != nil {
			t.Fatalf("connect %s: %v", name, err)
		}
		if pv.Repo != name || pv.Source != "dashboard" || pv.DefaultBranch != "main" {
			t.Fatalf("unexpected project view for %s: %+v", name, pv)
		}
	}

	list := s.ListProjects(context.Background())
	if len(list.Projects) != 3 {
		t.Fatalf("expected 3 connected projects, got %d", len(list.Projects))
	}
}

func TestProjectsAvailablePaginationCacheOwnerFilterAndURL(t *testing.T) {
	s, fgh, _ := newProjectFixture(t, "octo-org", []Project{{Repo: "octo-org/initial"}})
	fgh.pageSize = 2

	fgh.addRepo(4242, &fakeProjectRepo{id: 1, fullName: "octo-org/repo-a", owner: "octo-org"})
	fgh.addRepo(4242, &fakeProjectRepo{id: 2, fullName: "octo-org/repo-b", owner: "octo-org"})
	fgh.addRepo(4242, &fakeProjectRepo{id: 3, fullName: "octo-org/repo-c", owner: "octo-org", archived: true})
	fgh.addRepo(4242, &fakeProjectRepo{id: 4, fullName: "other-org/secret", owner: "other-org"})

	view, err := s.ListAvailableRepositories(context.Background(), false)
	if err != nil {
		t.Fatalf("list available: %v", err)
	}
	if view.Cached {
		t.Fatal("first fetch should not be cached")
	}
	if view.InstallationURL != "https://github.com/organizations/octo-org/settings/installations/4242" {
		t.Fatalf("unexpected installation URL: %q", view.InstallationURL)
	}
	if len(view.Repositories) != 3 {
		t.Fatalf("expected 3 repos belonging to octo-org (excluding other-org), got %+v", view.Repositories)
	}
	if fgh.repoListCalls != 2 {
		t.Fatalf("expected 2 paginated calls, got %d", fgh.repoListCalls)
	}

	// Second call hits bounded cache
	cached, err := s.ListAvailableRepositories(context.Background(), false)
	if err != nil || !cached.Cached || fgh.repoListCalls != 2 {
		t.Fatalf("expected cached response without new API call: cached=%v calls=%d err=%v", cached.Cached, fgh.repoListCalls, err)
	}

	// Wrong owner repo refused on check, labels, and connect
	if _, err := s.CheckProjectReadiness(context.Background(), "other-org/secret", nil); !errors.Is(err, ErrProjectForbidden) {
		t.Fatalf("expected ErrProjectForbidden on check, got %v", err)
	}
	if _, err := s.CreateMissingProjectLabels(context.Background(), "other-org/secret", []string{"stage:backlog"}, true); !errors.Is(err, ErrProjectForbidden) {
		t.Fatalf("expected ErrProjectForbidden on labels, got %v", err)
	}
	if _, err := s.ConnectProject(context.Background(), ConnectProjectRequest{Repo: "other-org/secret"}); !errors.Is(err, ErrProjectForbidden) {
		t.Fatalf("expected ErrProjectForbidden on connect, got %v", err)
	}
}

func TestFactoryRepositoryIsNeverAProject(t *testing.T) {
	const factory = "octo-org/factory"
	s, fgh, _ := newProjectFixture(t, "octo-org", []Project{{Repo: "octo-org/initial"}})
	s.cfg.FactoryRepo = factory
	fgh.addRepo(4242, &fakeProjectRepo{id: 1, fullName: "octo-org/repo-a", owner: "octo-org"})
	fgh.addRepo(4242, &fakeProjectRepo{id: 2, fullName: "Octo-Org/Factory", owner: "octo-org"})

	view, err := s.ListAvailableRepositories(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Repositories) != 1 || view.Repositories[0].Repo != "octo-org/repo-a" {
		t.Fatalf("the repository of the factory must not be listed: %+v", view.Repositories)
	}
	// Typing the name does not go around the list.
	if _, err := s.CheckProjectReadiness(context.Background(), "Octo-Org/Factory", nil); !errors.Is(err, ErrProjectForbidden) {
		t.Fatalf("check: %v", err)
	}
	if _, err := s.ConnectProject(context.Background(), ConnectProjectRequest{Repo: factory}); !errors.Is(err, ErrProjectForbidden) {
		t.Fatalf("connect: %v", err)
	}
	if _, err := s.StartPreparation(context.Background(), factory); err == nil || !strings.Contains(err.Error(), "própria factory") {
		t.Fatalf("prepare: %v", err)
	}

	cfg := Config{Owner: "octo-org", AppBot: "example[bot]", Origin: "https://factory.example.com", FactoryRepo: " Octo-Org/Factory ", Projects: []Project{{Repo: factory}}}
	if err := ValidateConfig(&cfg); err == nil || !strings.Contains(err.Error(), "repository of the factory") {
		t.Fatalf("config: %v", err)
	}
}

func TestProjectsArchivedRenamedAndMissingPermissions(t *testing.T) {
	s, fgh, _ := newProjectFixture(t, "octo-org", []Project{{Repo: "octo-org/initial"}})

	archived := fgh.makePreparedRepo(201, "octo-org/archived", "kind: cli\ndelivery: none\n", "[tasks.verify]\nrun='true'\n", "* @octo-org/owners\n")
	archived.archived = true
	fgh.addRepo(4242, archived)

	renamed := fgh.makePreparedRepo(202, "octo-org/old-name", "kind: cli\ndelivery: none\n", "[tasks.verify]\nrun='true'\n", "* @octo-org/owners\n")
	renamed.renamedTo = "octo-org/new-name"
	renamed.rename301 = true
	fgh.addRepo(4242, renamed)

	noPerm := fgh.makePreparedRepo(203, "octo-org/no-perm", "kind: cli\ndelivery: none\n", "[tasks.verify]\nrun='true'\n", "* @octo-org/owners\n")
	noPerm.rulesStatus = http.StatusForbidden
	noPerm.labelStatus = http.StatusForbidden
	noPerm.fileStatus = map[string]int{"factory.yaml": http.StatusForbidden}
	fgh.addRepo(4242, noPerm)

	repArchived, err := s.checkProjectReadiness(context.Background(), "octo-org/archived", nil)
	if err != nil || repArchived.Ready || repArchived.Checks[0].Status != checkStatusMissing {
		t.Fatalf("archived repo should be refused as missing: %+v err=%v", repArchived, err)
	}

	repRenamed, err := s.checkProjectReadiness(context.Background(), "octo-org/old-name", nil)
	if err != nil || repRenamed.Ready || !strings.Contains(repRenamed.Checks[0].Detail, "octo-org/new-name") {
		t.Fatalf("renamed repo should report new name: %+v err=%v", repRenamed, err)
	}

	repNoPerm, err := s.checkProjectReadiness(context.Background(), "octo-org/no-perm", nil)
	if err != nil || repNoPerm.Ready {
		t.Fatalf("no-perm repo must not be ready: %+v err=%v", repNoPerm, err)
	}
	for _, id := range []string{"factory_yaml", "labels", "branch_rules"} {
		found := false
		for _, c := range repNoPerm.Checks {
			if c.ID == id {
				found = true
				if c.Status != checkStatusUnverified {
					t.Fatalf("check %s must be unverified (never ok), got %q", id, c.Status)
				}
			}
		}
		if !found {
			t.Fatalf("missing check %s", id)
		}
	}
}

func TestProjectsHostileFilesRejected(t *testing.T) {
	cases := []struct {
		name        string
		factoryYAML string
		miseTOML    string
		workflow    string
		codeowners  string
		fileType    map[string]string
		wantCheck   string
	}{
		{
			name:        "yaml anchor bomb",
			factoryYAML: "a: &a [\"x\",\"x\"]\nb: &b [*a,*a]\nkind: cli\ndelivery: none\n",
			wantCheck:   "factory_yaml",
		},
		{
			name:        "yaml merge key",
			factoryYAML: "base: &b\n  kind: cli\n<<: *b\ndelivery: none\n",
			wantCheck:   "factory_yaml",
		},
		{
			name:        "yaml path traversal in sensitive_paths",
			factoryYAML: "kind: cli\ndelivery: none\nsensitive_paths:\n  - ../secret\n",
			wantCheck:   "factory_yaml",
		},
		{
			name:        "yaml duplicate keys",
			factoryYAML: "kind: cli\nkind: web\ndelivery: none\n",
			wantCheck:   "factory_yaml",
		},
		{
			name:        "yaml images without compose",
			factoryYAML: "kind: cli\ndelivery: none\nimages:\n  - name: app\n    dockerfile: Dockerfile\n    context: .\n",
			wantCheck:   "factory_yaml",
		},
		{
			name:        "yaml symlink",
			factoryYAML: "kind: cli\ndelivery: none\n",
			fileType:    map[string]string{"factory.yaml": "symlink"},
			wantCheck:   "factory_yaml",
		},
		{
			name:      "mise fake verify inside multiline string",
			miseTOML:  "description = \"\"\"\n[tasks.verify]\nrun = 'echo fake'\n\"\"\"\n",
			wantCheck: "mise_toml",
		},
		{
			name:      "workflow placeholder sha",
			workflow:  "name: p\non:\n  pull_request:\n  push:\njobs:\n  verify:\n    uses: octo-org/ci/.github/workflows/verify.yml@0000000000000000000000000000000000000000\n  security:\n    uses: octo-org/ci/.github/workflows/security.yml@1111111111111111111111111111111111111111\n",
			wantCheck: "workflow_project_yml",
		},
		{
			name:       "codeowners placeholder",
			codeowners: "* @YOUR-ORG/factory-owners\n",
			wantCheck:  "codeowners",
		},
		{
			name:       "codeowners missing sensitive path",
			codeowners: "/.github/ @octo-org/owners\n/factory.yaml @octo-org/owners\n",
			wantCheck:  "codeowners",
		},
	}

	s, fgh, _ := newProjectFixture(t, "octo-org", []Project{{Repo: "octo-org/initial"}})
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			name := fmt.Sprintf("octo-org/hostile-%d", i)
			fy := tc.factoryYAML
			if fy == "" {
				fy = "kind: cli\ndelivery: none\nsensitive_paths:\n  - auth\n"
			}
			mt := tc.miseTOML
			if mt == "" {
				mt = "[tasks.verify]\nrun = 'true'\n"
			}
			co := tc.codeowners
			if co == "" {
				co = "* @octo-org/owners\n"
			}
			repo := fgh.makePreparedRepo(int64(300+i), name, fy, mt, co)
			if tc.workflow != "" {
				repo.files[".github/workflows/project.yml"] = tc.workflow
			}
			for k, v := range tc.fileType {
				repo.fileTypes[k] = v
			}
			fgh.addRepo(4242, repo)

			rep, err := s.checkProjectReadiness(context.Background(), name, nil)
			if err != nil {
				t.Fatalf("check failed: %v", err)
			}
			if rep.Ready {
				t.Fatalf("hostile repo %s must NOT be ready: %+v", name, rep.Checks)
			}
			for _, c := range rep.Checks {
				if c.ID == tc.wantCheck && c.Status == checkStatusOK {
					t.Fatalf("check %s should have failed for %s, got ok", tc.wantCheck, tc.name)
				}
			}
		})
	}
}

func TestProjectsLabelsConfirmationAndIdempotency(t *testing.T) {
	s, fgh, _ := newProjectFixture(t, "octo-org", []Project{{Repo: "octo-org/initial"}})
	repo := fgh.makePreparedRepo(401, "octo-org/needs-labels", "kind: cli\ndelivery: none\n", "[tasks.verify]\nrun='true'\n", "* @octo-org/owners\n")
	repo.labels = []ghLabel{{Name: "stage:backlog"}}
	fgh.addRepo(4242, repo)

	// Without confirmation -> refused
	if _, err := s.CreateMissingProjectLabels(context.Background(), repo.fullName, []string{"stage:ready"}, false); !errors.Is(err, ErrProjectValidation) {
		t.Fatalf("expected ErrProjectValidation without confirm, got %v", err)
	}
	// Label outside canonical contract -> refused
	if _, err := s.CreateMissingProjectLabels(context.Background(), repo.fullName, []string{"arbitrary-label"}, true); !errors.Is(err, ErrProjectValidation) {
		t.Fatalf("expected ErrProjectValidation for unknown label, got %v", err)
	}

	rep, err := s.checkProjectReadiness(context.Background(), repo.fullName, nil)
	if err != nil || rep.Ready {
		t.Fatalf("repo with missing labels should not be ready: %+v err=%v", rep, err)
	}
	var missing []string
	for _, c := range rep.Checks {
		if c.ID == "labels" {
			missing = c.Items
		}
	}
	if len(missing) != len(boardLabels)-1 {
		t.Fatalf("expected %d missing labels, got %d", len(boardLabels)-1, len(missing))
	}

	// First create succeeds
	res1, err := s.CreateMissingProjectLabels(context.Background(), repo.fullName, missing, true)
	if err != nil {
		t.Fatalf("create labels: %v", err)
	}
	if len(res1.Created) != len(missing) || !res1.Readiness.Ready {
		t.Fatalf("expected all labels created and ready: created=%d ready=%v", len(res1.Created), res1.Readiness.Ready)
	}

	// Second call is idempotent
	res2, err := s.CreateMissingProjectLabels(context.Background(), repo.fullName, missing, true)
	if err != nil {
		t.Fatalf("idempotent label create: %v", err)
	}
	if len(res2.Created) != 0 || len(res2.AlreadyExisted) != len(missing) {
		t.Fatalf("expected idempotent no-op: created=%d existing=%d", len(res2.Created), len(res2.AlreadyExisted))
	}
}

func TestProjectsPauseResumeDisconnectAndRestartPersistence(t *testing.T) {
	s, fgh, stateDir := newProjectFixture(t, "octo-org", []Project{{Repo: "octo-org/initial"}})
	repoA := fgh.makePreparedRepo(501, "octo-org/app-a", "kind: service\ndelivery: none\n", "[tasks.verify]\nrun='true'\n", "* @octo-org/owners\n")
	fgh.addRepo(4242, repoA)

	if _, err := s.ConnectProject(context.Background(), ConnectProjectRequest{Repo: repoA.fullName}); err != nil {
		t.Fatalf("connect app-a: %v", err)
	}

	// Simulate an active run on app-a
	s.mu.Lock()
	rec := s.record(repoA.fullName, 7)
	rec.Active = &execution{ID: "run00000000000000000000001", Role: "engineer", Phase: "run"}
	rec.Runs = nil
	s.mu.Unlock()

	// Disconnect refused while run is active
	if err := s.DisconnectProject(context.Background(), repoA.fullName, true); !errors.Is(err, ErrProjectConflict) {
		t.Fatalf("disconnect should refuse active run, got %v", err)
	}
	// Disconnect without confirm refused
	if err := s.DisconnectProject(context.Background(), repoA.fullName, false); !errors.Is(err, ErrProjectValidation) {
		t.Fatalf("disconnect without confirm should fail, got %v", err)
	}

	// Pause with finish lets active run stay active while blocking new runs
	pv, err := s.PauseProject(context.Background(), repoA.fullName, "finish")
	if err != nil || !pv.Paused {
		t.Fatalf("pause finish failed: %+v err=%v", pv, err)
	}
	if !s.isProjectPausedLocked(repoA.fullName) {
		t.Fatal("project should be paused")
	}

	// beginExecution must return nil without starting anything while paused
	s.mu.Lock()
	err = s.beginExecution(context.Background(), card{repo: repoA.fullName}, s.record(repoA.fullName, 8), "lead", "d", "main", "prompt", nil)
	active8 := s.record(repoA.fullName, 8).Active
	s.mu.Unlock()
	if err != nil || active8 != nil {
		t.Fatalf("paused project must not start new run: active=%+v err=%v", active8, err)
	}

	// Clear active run, resume, then disconnect
	s.mu.Lock()
	s.record(repoA.fullName, 7).Active = nil
	s.mu.Unlock()
	pv, err = s.ResumeProject(context.Background(), repoA.fullName)
	if err != nil || pv.Paused {
		t.Fatalf("resume failed: %+v err=%v", pv, err)
	}

	// Disconnect initial YAML project and restart with the SAME YAML -> must NOT resurrect it, and must KEEP app-a!
	if err := s.DisconnectProject(context.Background(), "octo-org/initial", true); err != nil {
		t.Fatalf("disconnect initial: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// Restart with original YAML config containing only octo-org/initial
	hash := testHash(t, testPassphrase)
	restarted, err := New(Config{
		Owner:        "octo-org",
		AppBot:       testBot,
		Authors:      []string{allowedAuthor},
		Projects:     []Project{{Repo: "octo-org/initial"}},
		Origin:       "https://factory.example.com",
		PasswordHash: hash,
		StateDir:     stateDir,
		Workspaces:   s.cfg.Workspaces,
		Socket:       "/unused",
		StaticDir:    s.cfg.StaticDir,
	}, s.g)
	if err != nil {
		t.Fatalf("restart failed: %v", err)
	}
	defer restarted.Close()

	after := restarted.ListProjects(context.Background()).Projects
	if len(after) != 1 || after[0].Repo != repoA.fullName {
		t.Fatalf("restart should preserve state (not resurrect initial, keep app-a): %+v", after)
	}
}

func TestProjectsCorruptFileFailsClosed(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, projectsFileName), []byte(`{not valid json`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := openProjectStore(stateDir, []Project{{Repo: "octo-org/example"}}); err == nil {
		t.Fatal("corrupt projects.json must fail closed")
	}

	// Unknown version also fails closed
	if err := os.WriteFile(filepath.Join(stateDir, projectsFileName), []byte(`{"version":99,"imported":true,"projects":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := openProjectStore(stateDir, []Project{{Repo: "octo-org/example"}}); err == nil {
		t.Fatal("unsupported version projects.json must fail closed")
	}
}

func TestProjectsHTTPRoutesAuthCSRFAndRace(t *testing.T) {
	s, fgh, _ := newProjectFixture(t, "octo-org", []Project{{Repo: "octo-org/initial"}})
	repo := fgh.makePreparedRepo(601, "octo-org/http-app", "kind: web\ndelivery: none\n", "[tasks.verify]\nrun='true'\n", "* @octo-org/owners\n")
	fgh.addRepo(4242, repo)

	h := s.Handler()
	cookie := loginCookie(t, h)

	do := func(method, path, body string, useOrigin, useCookie bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "https://factory.example.com"+path, bytes.NewBufferString(body))
		req.Host = "factory.example.com"
		if method != "GET" {
			req.Header.Set("Content-Type", "application/json")
		}
		if useOrigin {
			req.Header.Set("Origin", "https://factory.example.com")
		}
		if useCookie {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	// Unauthenticated -> 401
	if w := do("GET", "/api/v1/projects/available", "", false, false); w.Code != 401 {
		t.Fatalf("expected 401 without cookie, got %d", w.Code)
	}
	// Missing Origin -> 403
	if w := do("POST", "/api/v1/projects", `{"repo":"octo-org/http-app"}`, false, true); w.Code != 403 {
		t.Fatalf("expected 403 without origin, got %d", w.Code)
	}
	// Available repos
	if w := do("GET", "/api/v1/projects/available", "", false, true); w.Code != 200 {
		t.Fatalf("available repos: %d %s", w.Code, w.Body.String())
	}
	// Check
	if w := do("POST", "/api/v1/projects/check", `{"repo":"octo-org/http-app"}`, true, true); w.Code != 200 {
		t.Fatalf("check: %d %s", w.Code, w.Body.String())
	}
	// Connect
	if w := do("POST", "/api/v1/projects", `{"repo":"octo-org/http-app"}`, true, true); w.Code != 201 {
		t.Fatalf("connect: %d %s", w.Code, w.Body.String())
	}
	// Duplicate connect -> 409
	if w := do("POST", "/api/v1/projects", `{"repo":"octo-org/http-app"}`, true, true); w.Code != 409 {
		t.Fatalf("duplicate connect expected 409, got %d", w.Code)
	}

	// Concurrent reads + pause/resume under -race
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 5 {
				_ = s.ListProjects(context.Background())
				s.Tick(context.Background())
			}
		}()
	}
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = s.PauseProject(context.Background(), repo.fullName, "finish")
			_, _ = s.ResumeProject(context.Background(), repo.fullName)
		}()
	}
	wg.Wait()

	// Disconnect via HTTP
	if w := do("POST", "/api/v1/projects/octo-org/http-app/disconnect", `{"confirm":true}`, true, true); w.Code != 200 {
		t.Fatalf("disconnect: %d %s", w.Code, w.Body.String())
	}
	if !slices.Equal([]string{"octo-org/initial"}, func() []string {
		p := s.ListProjects(context.Background()).Projects
		out := make([]string, len(p))
		for i, x := range p {
			out[i] = x.Repo
		}
		return out
	}()) {
		t.Fatalf("unexpected remaining projects after disconnect")
	}
}

func TestProjectsNotificationBaselineOnConnectAndReconnect(t *testing.T) {
	s, fgh, _ := newProjectFixture(t, "octo-org", []Project{{Repo: "octo-org/initial"}})
	repo := fgh.makePreparedRepo(701, "octo-org/old-issues", "kind: cli\ndelivery: none\n", "[tasks.verify]\nrun='true'\n", "* @octo-org/owners\n")
	fgh.addRepo(4242, repo)

	// Enable notifications and mark initial repo baselined.
	s.cfg.NotifyURL = "http://notify-gateway:8080/notify/send"
	s.cfg.NotifyKey = "test-notify-key"
	s.mu.Lock()
	ns := s.ensureNotifyStateLocked()
	ns.BaselineRepos["octo-org/initial"] = true
	// Pretend this repo had a stale BaselineRepos entry from before disconnect.
	ns.BaselineRepos[repo.fullName] = true
	s.mu.Unlock()

	if _, err := s.ConnectProject(context.Background(), ConnectProjectRequest{Repo: repo.fullName}); err != nil {
		t.Fatalf("connect: %v", err)
	}
	s.mu.Lock()
	stillBaselined := s.state.data.Notify.BaselineRepos[repo.fullName]
	s.mu.Unlock()
	if stillBaselined {
		t.Fatal("ConnectProject must clear BaselineRepos for newly connected repo so notify.go baselines without bursting")
	}

	// Simulate first publishView with an old blocked item in the newly connected repo.
	s.mu.Lock()
	s.publishView([]card{{
		repo:  repo.fullName,
		valid: true,
		issue: issue{Number: 1, Title: "Old blocked issue", State: "open", User: identity{allowedAuthor}},
		item:  boardItemBlocked(repo.fullName, 1, "Old blocked issue"),
	}}, nil)
	queued := len(s.state.data.Notify.Queue)
	baselinedAfter := s.state.data.Notify.BaselineRepos[repo.fullName]
	s.mu.Unlock()
	if queued != 0 {
		t.Fatalf("expected 0 notifications on first tick for newly connected project, got %d", queued)
	}
	if !baselinedAfter {
		t.Fatal("expected notify.go to mark repo baselined after first publishView")
	}
}

func boardItemBlocked(repo string, num int, title string) (item board.Item) {
	reason := "Motivo antigo"
	item.Repo = repo
	item.Number = num
	item.Title = title
	item.Stage = "in-progress"
	item.Blocked = true
	item.BlockedReason = &reason
	return item
}

func TestProjectsPauseDoesNotStrandReadyRetryOrCorrection(t *testing.T) {
	t.Run("ready item stays in ready while paused and starts after resume", func(t *testing.T) {
		f := newFixture(t)
		f.f.labels([]string{"type:bug", "stage:ready"}, testOwner)
		if _, err := f.s.PauseProject(context.Background(), testRepo, "finish"); err != nil {
			t.Fatalf("pause: %v", err)
		}
		for range 4 {
			f.s.Tick(context.Background())
		}
		if !f.current("ready") || f.current("in-progress") {
			t.Fatalf("paused ready item must stay in ready with no label change, got %+v", f.f.i.Labels)
		}
		if len(f.worker.req) != 0 {
			t.Fatalf("paused ready item must not start a run, got %d", len(f.worker.req))
		}
		if r := f.s.state.data.Items[key(testRepo, 12)]; r != nil && !r.Waiting.IsZero() {
			t.Fatalf("paused item must not record quota/slot waiting event")
		}
		if _, err := f.s.ResumeProject(context.Background(), testRepo); err != nil {
			t.Fatalf("resume: %v", err)
		}
		f.until(t, func() bool { return len(f.worker.req) == 1 && f.current("in-progress") })
	})

	t.Run("pending retry stays ready while paused and starts after resume", func(t *testing.T) {
		f := newFixture(t)
		f.f.labels([]string{"type:bug", "stage:ready", "blocked"}, testOwner)
		f.s.mu.Lock()
		rec := f.s.record(testRepo, 12)
		rec.BlockedReason = "Falha anterior"
		rec.Runs = []board.Run{{ID: "run00000000000000000000002", Role: "engineer", State: "failed"}}
		f.s.mu.Unlock()
		if _, err := f.s.PauseProject(context.Background(), testRepo, "finish"); err != nil {
			t.Fatalf("pause: %v", err)
		}
		h := f.s.Handler()
		cookie := loginCookie(t, h)
		req := httptest.NewRequest("POST", "https://factory.example.com/api/v1/items/octo-org/example/12/retry", bytes.NewBufferString("{}"))
		req.Host = "factory.example.com"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://factory.example.com")
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusAccepted {
			t.Fatalf("retry while paused expected 202, got %d %s", w.Code, w.Body.String())
		}
		for range 4 {
			f.s.Tick(context.Background())
		}
		if !f.current("ready") || len(f.worker.req) != 0 {
			t.Fatalf("retried item while paused must stay in ready with no run: labels=%+v runs=%d", f.f.i.Labels, len(f.worker.req))
		}
		if _, err := f.s.ResumeProject(context.Background(), testRepo); err != nil {
			t.Fatalf("resume: %v", err)
		}
		f.until(t, func() bool { return len(f.worker.req) == 1 && f.current("in-progress") })
	})

	t.Run("pending format correction is preserved while paused and runs after resume", func(t *testing.T) {
		f := newFixture(t)
		f.f.labelStage("refining", testOwner)
		c, err := f.s.readCard(context.Background(), testRepo, 12)
		if err != nil {
			t.Fatalf("readCard: %v", err)
		}
		f.s.mu.Lock()
		digest, _, err := f.s.instructions(context.Background(), c)
		if err != nil {
			f.s.mu.Unlock()
			t.Fatalf("instructions: %v", err)
		}
		rec := f.s.record(testRepo, 12)
		rec.FormatCorrection = &formatCorrection{
			Role:     "lead",
			Base:     "main",
			Digest:   digest,
			Previous: "{bad json}",
			Problems: []board.RunProblem{{Field: "$", Problem: "JSON inválido"}},
		}
		f.s.mu.Unlock()

		if _, err := f.s.PauseProject(context.Background(), testRepo, "finish"); err != nil {
			t.Fatalf("pause: %v", err)
		}
		for range 4 {
			f.s.Tick(context.Background())
		}
		if len(f.worker.req) != 0 {
			t.Fatalf("paused project must not start format correction, got %d runs", len(f.worker.req))
		}
		f.s.mu.Lock()
		kept := f.s.record(testRepo, 12).FormatCorrection != nil
		f.s.mu.Unlock()
		if !kept {
			t.Fatal("pending FormatCorrection must not be discarded or consumed while paused")
		}
		if _, err := f.s.ResumeProject(context.Background(), testRepo); err != nil {
			t.Fatalf("resume: %v", err)
		}
		f.until(t, func() bool { return len(f.worker.req) == 1 })
		if !strings.Contains(f.worker.req[0].Prompt, "JSON inválido") {
			t.Fatalf("expected correction prompt to be preserved and dispatched after resume")
		}
	})
}

func TestProjectsDisconnectSaveFailureIsConsistent(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("chmod 0500 does not prevent root writes")
	}
	s, _, stateDir := newProjectFixture(t, "octo-org", []Project{{Repo: "octo-org/initial"}})
	s.cfg.NotifyURL = "http://notify-gateway:8080/notify/send"
	s.cfg.NotifyKey = "test-notify-key"
	s.mu.Lock()
	ns := s.ensureNotifyStateLocked()
	ns.BaselineRepos["octo-org/initial"] = true
	rec := s.record("octo-org/initial", 4)
	rec.FormatCorrection = &formatCorrection{Role: "lead", Base: "main"}
	s.mu.Unlock()

	if err := os.Chmod(stateDir, 0500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(stateDir, 0700) }()

	err := s.DisconnectProject(context.Background(), "octo-org/initial", true)
	if !errors.Is(err, ErrProjectUnavailable) {
		t.Fatalf("expected ErrProjectUnavailable on save failure, got %v", err)
	}
	// Both stores and in-memory state must remain consistent (project still connected).
	if !s.hasProject("octo-org/initial") {
		t.Fatal("project must remain connected when dispatcher.json save fails")
	}
	if _, ok := s.projectStore.get("octo-org/initial"); !ok {
		t.Fatal("projectStore must not drop project when dispatcher.json save fails")
	}
	s.mu.Lock()
	stillBaselined := s.state.data.Notify.BaselineRepos["octo-org/initial"]
	stillHasFC := s.record("octo-org/initial", 4).FormatCorrection != nil
	s.mu.Unlock()
	if !stillBaselined || !stillHasFC {
		t.Fatalf("expected baseline and FormatCorrection restored on save failure: baseline=%v fc=%v", stillBaselined, stillHasFC)
	}
}

func TestProjectsDisconnectAndReconnectPreservesHistoryAndOpenPR(t *testing.T) {
	f := newFixture(t)
	// Align fixture owner with repo owner so ConnectProject permits reconnecting testRepo.
	f.s.cfg.Owner = "octo-org"
	f.s.authors["octo-org"] = true
	f.f.labels([]string{"type:bug", "stage:ready"}, "octo-org")

	// Add prepared repository contract endpoints on top of fakeGitHub.
	fgh := newFakeProjectsGitHub("octo-org")
	inst := ghInstallation{ID: 4242, HTMLURL: "https://github.com/organizations/octo-org/settings/installations/4242"}
	inst.Account.Login = "octo-org"
	inst.Account.Type = "Organization"
	fgh.installations = []ghInstallation{inst}
	prep := fgh.makePreparedRepo(901, testRepo, "kind: cli\ndelivery: none\nsensitive_paths:\n  - auth\n", "[tasks.verify]\nrun='true'\n", "* @octo-org/owners\n")
	fgh.addRepo(4242, prep)

	combined := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/app/installations",
			r.URL.Path == "/installation/repositories",
			strings.HasPrefix(r.URL.Path, "/repos/"+testRepo+"/contents/"),
			r.URL.Path == "/repos/"+testRepo+"/labels",
			strings.HasPrefix(r.URL.Path, "/repos/"+testRepo+"/rules/branches/"):
			fgh.serve(w, r)
			return
		}
		f.f.serve(w, r)
	}))
	defer combined.Close()
	fgh.baseURL = combined.URL
	client := combined.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	f.s.g.base = combined.URL
	f.s.g.client = client

	// Run Engineer until PR is opened and card sits in review.
	f.until(t, func() bool { return f.current("review") && f.f.prCreated == 1 })
	f.s.mu.Lock()
	recBefore := f.s.record(testRepo, 12)
	runsBefore := len(recBefore.Runs)
	headBefore := recBefore.Head
	pullBefore := recBefore.Pull
	baseBefore := recBefore.InitialBase
	f.s.mu.Unlock()
	if runsBefore == 0 || headBefore == "" || pullBefore == 0 {
		t.Fatalf("expected active PR state before disconnect: runs=%d head=%q pull=%d", runsBefore, headBefore, pullBefore)
	}

	// Enable notifications and mark baselined before disconnect.
	f.s.cfg.NotifyURL = "http://notify-gateway:8080/notify/send"
	f.s.cfg.NotifyKey = "test-notify-key"
	f.s.mu.Lock()
	f.s.ensureNotifyStateLocked().BaselineRepos[testRepo] = true
	f.s.mu.Unlock()

	if err := f.s.DisconnectProject(context.Background(), testRepo, true); err != nil {
		t.Fatalf("disconnect: %v", err)
	}
	for range 3 {
		f.s.Tick(context.Background())
	}
	f.s.mu.Lock()
	recWhile := f.s.record(testRepo, 12)
	vanished := !recWhile.Vanished.IsZero()
	f.s.mu.Unlock()
	if vanished {
		t.Fatal("disconnected repo item must not be marked vanished by Tick")
	}

	// Reconnect the same repository and tick.
	if _, err := f.s.ConnectProject(context.Background(), ConnectProjectRequest{Repo: testRepo}); err != nil {
		t.Fatalf("reconnect: %v", err)
	}
	for range 3 {
		f.s.Tick(context.Background())
	}

	f.s.mu.Lock()
	recAfter := f.s.record(testRepo, 12)
	runsAfter := len(recAfter.Runs)
	headAfter := recAfter.Head
	pullAfter := recAfter.Pull
	baseAfter := recAfter.InitialBase
	tamper := recAfter.tamperOpen()
	queued := len(f.s.state.data.Notify.Queue)
	f.s.mu.Unlock()

	if runsAfter != runsBefore {
		t.Fatalf("reconnect must keep run history and not restart from zero: before=%d after=%d", runsBefore, runsAfter)
	}
	if headAfter != headBefore || pullAfter != pullBefore || baseAfter != baseBefore {
		t.Fatalf("reconnect lost open PR state: before=(%d,%s,%s) after=(%d,%s,%s)", pullBefore, headBefore, baseBefore, pullAfter, headAfter, baseAfter)
	}
	if tamper || f.blocked() {
		t.Fatalf("reconnect must not block item as tampered: tamper=%v blocked=%v", tamper, f.blocked())
	}
	if queued != 0 {
		t.Fatalf("reconnect must not send burst alerts for existing items, got %d queued", queued)
	}
}
