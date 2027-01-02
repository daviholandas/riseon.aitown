package dispatch

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const testRepo = "octo-org/example"
const testBot = "factory-test[bot]"
const fakeToken = "test-installation-token"
const allowedAuthor = "octocat"
const testOwner = "owner"

// testBotGraphQL is how GitHub GraphQL names the same App the REST API calls testBot:
// a Bot actor carries no "[bot]" suffix there.
const testBotGraphQL = "factory-test"

type fakeGitHub struct {
	t                 *testing.T
	dir               string
	i                 issue
	timeline          []timelineEntry
	other             *issue
	otherTimeline     []timelineEntry
	checksPass        bool
	checksFail        bool
	checkApp          string
	prCreated         int
	prResponseLost    bool
	prMerged          bool
	prClosed          bool
	prDraft           bool
	prNodeID          string
	prCreateDrafts    []bool
	prDraftMutations  []string
	draftUnsupported  bool
	deployment        bool
	deployActor       string
	issuesUnavailable bool
	issueMissing      bool
	reviews           []ghReview
	edit              *time.Time
	editor            *gqlActor
	priorEditor       *gqlActor
	created           *issue
	createdTimeline   []timelineEntry
}

func testGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com")
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %q: %v: %s", args, err, b)
	}
	return strings.TrimSpace(string(b))
}

func setupOrigin(t *testing.T) (string, string) {
	t.Helper()
	d := t.TempDir()
	seed := t.TempDir()
	repo := filepath.Join(d, testRepo+".git")
	if err := os.MkdirAll(filepath.Dir(repo), 0700); err != nil {
		t.Fatal(err)
	}
	testGit(t, seed, "init", "-b", "main")
	writeTest(t, seed, "factory.yaml", "kind: cli\ndelivery: none\nsensitive_paths: [auth]\n")
	writeTest(t, seed, ".github/workflows/project.yml", "name: tests\n")
	writeTest(t, seed, "CODEOWNERS", "* @owner\n")
	writeTest(t, seed, "README.md", "initial\n")
	writeTest(t, seed, "auth/main.txt", "original\n")
	testGit(t, seed, "add", ".")
	testGit(t, seed, "commit", "-m", "Initial")
	testGit(t, seed, "clone", "--bare", seed, repo)
	return d, repo
}
func writeTest(t *testing.T, root, path, body string) {
	t.Helper()
	f := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(f), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeGitHub) labelStage(stage, actor string) {
	ls := []string{"type:feature", "stage:" + stage}
	f.labels(ls, actor)
}

// labels makes an actor replace the whole label set of issue 12, the way a
// person editing labels on GitHub does.
func (f *fakeGitHub) labels(ls []string, actor string) {
	for _, l := range f.i.Labels {
		if !slices.Contains(ls, l.Name) {
			f.removeLabel(12, l.Name, actor)
		}
	}
	for _, name := range ls {
		f.addLabel(12, name, actor)
	}
}

func (f *fakeGitHub) target(n int) *issue {
	switch n {
	case 12:
		if f.issueMissing {
			return nil
		}
		return &f.i
	case 13:
		return f.other
	case 99:
		return f.created
	}
	return nil
}

func (f *fakeGitHub) events(n int) []timelineEntry {
	switch n {
	case 12:
		return f.timeline
	case 13:
		return f.otherTimeline
	case 99:
		return f.createdTimeline
	}
	return nil
}

func (f *fakeGitHub) appendEvent(n int, e timelineEntry) {
	switch n {
	case 12:
		f.timeline = append(f.timeline, e)
	case 13:
		f.otherTimeline = append(f.otherTimeline, e)
	case 99:
		f.createdTimeline = append(f.createdTimeline, e)
	}
}

func (f *fakeGitHub) hasLabel(n int, name string) bool {
	i := f.target(n)
	return i != nil && slices.ContainsFunc(i.Labels, func(l label) bool { return l.Name == name })
}

func (f *fakeGitHub) addLabel(n int, name, actor string) {
	i := f.target(n)
	if i == nil || f.hasLabel(n, name) {
		return
	}
	i.Labels = append(i.Labels, label{Name: name})
	f.appendEvent(n, timelineEntry{Event: "labeled", Actor: &identity{actor}, Label: label{Name: name}, Created: utcNow()})
	i.Updated = utcNow()
}

func (f *fakeGitHub) removeLabel(n int, name, actor string) {
	i := f.target(n)
	if i == nil {
		return
	}
	kept := []label{}
	for _, l := range i.Labels {
		if l.Name == name {
			f.appendEvent(n, timelineEntry{Event: "unlabeled", Actor: &identity{actor}, Label: l, Created: utcNow()})
			continue
		}
		kept = append(kept, l)
	}
	i.Labels = kept
	i.Updated = utcNow()
}

// issueRequest serves every /issues/{number} route: the issue, its timeline and
// the single-label writes the dispatcher uses.
func (f *fakeGitHub) issueRequest(w http.ResponseWriter, r *http.Request, rest string) {
	number, tail, _ := strings.Cut(rest, "/")
	n, err := strconv.Atoi(number)
	target := f.target(n)
	if err != nil || n < 1 || target == nil {
		w.WriteHeader(404)
		return
	}
	switch {
	case tail == "" && r.Method == "GET":
		reply(w, 200, *target)
	case tail == "" && r.Method == "PATCH":
		var req map[string]string
		_ = json.NewDecoder(r.Body).Decode(&req)
		if title, ok := req["title"]; ok {
			target.Title = title
			e := timelineEntry{Event: "renamed", Actor: &identity{testBot}, Created: utcNow()}
			e.Rename.To = title
			f.appendEvent(n, e)
		}
		if body, ok := req["body"]; ok {
			target.Body = body
			if n == 12 {
				f.editor = &gqlActor{Type: "Bot", Login: testBotGraphQL}
				f.edit = ptr(utcNow())
			}
		}
		if state, ok := req["state"]; ok {
			target.State = state
		}
		if reason, ok := req["state_reason"]; ok {
			target.StateReason = reason
		}
		target.Updated = utcNow()
		reply(w, 200, *target)
	case tail == "timeline" && r.Method == "GET":
		reply(w, 200, f.events(n))
	case tail == "labels" && r.Method == "POST":
		var req struct{ Labels []string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		for _, name := range req.Labels {
			f.addLabel(n, name, testBot)
		}
		reply(w, 200, target.Labels)
	case strings.HasPrefix(tail, "labels/") && r.Method == "DELETE":
		name, err := url.PathUnescape(strings.TrimPrefix(tail, "labels/"))
		if err != nil || !f.hasLabel(n, name) {
			w.WriteHeader(404)
			return
		}
		f.removeLabel(n, name, testBot)
		reply(w, 200, target.Labels)
	default:
		f.t.Errorf("unexpected issue request %s %s", r.Method, r.URL.Path)
		w.WriteHeader(404)
	}
}
func (f *fakeGitHub) head() string {
	cmd := exec.Command("git", "rev-parse", "--verify", "refs/heads/factory/12")
	cmd.Dir = f.dir
	b, _ := cmd.Output()
	return strings.TrimSpace(string(b))
}
func (f *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	if got := r.Header.Get("Authorization"); got != "Bearer "+fakeToken {
		f.t.Errorf("wrong GitHub credential %q", got)
		w.WriteHeader(401)
		return
	}
	if r.URL.Path == "/graphql" {
		var req struct {
			Query     string `json:"query"`
			Variables struct {
				ID string `json:"id"`
			} `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if strings.Contains(req.Query, "markPullRequestReadyForReview") {
			f.prDraftMutations = append(f.prDraftMutations, "ready")
			f.prDraft = false
			reply(w, 200, map[string]any{"data": map[string]any{"markPullRequestReadyForReview": map[string]any{
				"pullRequest": map[string]any{"id": req.Variables.ID, "isDraft": false},
			}}})
			return
		}
		if strings.Contains(req.Query, "convertPullRequestToDraft") {
			f.prDraftMutations = append(f.prDraftMutations, "draft")
			if f.draftUnsupported {
				reply(w, 200, map[string]any{"errors": []map[string]any{{"message": "Draft pull requests are not supported on your current plan."}}})
				return
			}
			f.prDraft = true
			reply(w, 200, map[string]any{"data": map[string]any{"convertPullRequestToDraft": map[string]any{
				"pullRequest": map[string]any{"id": req.Variables.ID, "isDraft": true},
			}}})
			return
		}
		subject := &f.i
		for _, candidate := range []*issue{f.other, f.created} {
			if candidate != nil && candidate.NodeID == req.Variables.ID {
				subject = candidate
			}
		}
		history := []any{}
		if f.editor != nil {
			history = append(history, map[string]any{"editor": f.editor})
		}
		if f.priorEditor != nil {
			history = append(history, map[string]any{"editor": f.priorEditor})
		}
		reply(w, 200, map[string]any{"data": map[string]any{"node": map[string]any{
			"title": subject.Title, "body": subject.Body, "editor": f.editor, "lastEditedAt": f.edit,
			"userContentEdits": map[string]any{"totalCount": len(history), "nodes": history},
		}}})
		return
	}
	path, ok := strings.CutPrefix(r.URL.Path, "/repos/"+testRepo)
	if !ok {
		f.t.Errorf("non-allowlisted GitHub request %s", r.URL.Path)
		w.WriteHeader(404)
		return
	}
	switch {
	case path == "" && r.Method == "GET":
		reply(w, 200, map[string]string{"default_branch": "main"})
	case path == "/issues" && r.Method == "GET":
		if f.issuesUnavailable {
			w.WriteHeader(503)
			return
		}
		out := []issue{}
		if !f.issueMissing {
			out = append(out, f.i)
		}
		if f.other != nil {
			out = append(out, *f.other)
		}
		reply(w, 200, out)
	case path == "/issues" && r.Method == "POST":
		var req struct {
			Title, Body string
			Labels      []string
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		i := f.i
		i.Number, i.Title, i.Body, i.User = 99, req.Title, req.Body, identity{testBot}
		i.NodeID, i.Created, i.Updated = "issue-created", utcNow(), utcNow()
		i.Labels = nil
		for _, name := range req.Labels {
			i.Labels = append(i.Labels, label{Name: name})
		}
		f.created = &i
		f.createdTimeline = nil
		for _, name := range req.Labels {
			f.createdTimeline = append(f.createdTimeline, timelineEntry{Event: "labeled", Actor: &identity{testBot}, Label: label{Name: name}, Created: utcNow()})
		}
		reply(w, 201, i)
	case strings.HasPrefix(path, "/issues/"):
		f.issueRequest(w, r, strings.TrimPrefix(path, "/issues/"))
	case (path == "/pulls" || path == "/pulls/13") && r.Method == "GET":
		out := []any{}
		if f.prCreated > 0 {
			head := f.head()
			nodeID := f.prNodeID
			if nodeID == "" {
				nodeID = "PR_node_13"
			}
			pr := map[string]any{"number": 13, "node_id": nodeID, "draft": f.prDraft, "state": "open", "user": identity{testBot}, "created_at": f.i.Created,
				"head": map[string]any{"sha": head, "ref": "factory/12", "repo": map[string]string{"full_name": testRepo}},
				"base": map[string]any{"ref": "main", "repo": map[string]string{"full_name": testRepo}}}
			if f.prMerged {
				pr["state"] = "closed"
				pr["merged_at"] = utcNow()
				pr["merge_commit_sha"] = head
			} else if f.prClosed {
				pr["state"] = "closed"
			}
			out = append(out, pr)
			if path == "/pulls/13" {
				reply(w, 200, pr)
				return
			}
		}
		reply(w, 200, out)
	case path == "/pulls" && r.Method == "POST":
		var req struct {
			Draft bool `json:"draft"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.prCreateDrafts = append(f.prCreateDrafts, req.Draft)
		if req.Draft && f.draftUnsupported {
			reply(w, 422, map[string]any{"message": "Draft pull requests are not supported on your current plan."})
			return
		}
		f.prCreated++
		f.prDraft = req.Draft
		if f.prResponseLost {
			f.prResponseLost = false
			w.WriteHeader(502)
			return
		}
		reply(w, 201, map[string]any{"number": 13, "node_id": "PR_node_13", "draft": f.prDraft})
	case path == "/pulls/13" && r.Method == "PATCH":
		var req map[string]string
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req["state"] == "closed" && !f.prMerged {
			f.prClosed = true
		}
		reply(w, 200, map[string]any{"number": 13, "state": "closed"})
	case path == "/pulls/13/reviews" && r.Method == "GET":
		reply(w, 200, f.reviews)
	case path == "/pulls/13/reviews" && r.Method == "POST":
		var req struct {
			Commit string `json:"commit_id"`
			Body   string
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.reviews = append(f.reviews, ghReview{ID: int64(len(f.reviews) + 1), Commit: req.Commit, State: "COMMENTED", Body: req.Body, User: identity{testBot}})
		reply(w, 200, f.reviews[len(f.reviews)-1])
	case strings.HasPrefix(path, "/actions/runs/") && strings.HasSuffix(path, "/jobs"):
		w.WriteHeader(http.StatusForbidden)
	case strings.HasPrefix(path, "/check-runs/") && strings.HasSuffix(path, "/annotations"):
		reply(w, 200, []any{})
	case strings.HasSuffix(path, "/check-runs"):
		result := []check{}
		if f.checksFail || f.checksPass {
			for _, name := range []string{"verify / verify", "security / security"} {
				x := check{
					ID:         100,
					Name:       name,
					Head:       f.head(),
					Status:     "completed",
					Conclusion: "success",
					HTMLURL:    "https://github.com/" + testRepo + "/actions/runs/12345",
				}
				x.App.Slug = f.checkApp
				if f.checksFail && name == "verify / verify" {
					x.Conclusion = "failure"
				}
				result = append(result, x)
			}
		}
		reply(w, 200, map[string]any{"check_runs": result})
	case path == "/deployments":
		out := []any{}
		if f.deployment {
			out = append(out, map[string]any{"id": 1, "sha": f.head(), "environment": "production", "creator": identity{f.deployActor}})
		}
		reply(w, 200, out)
	case path == "/deployments/1/statuses":
		reply(w, 200, []any{map[string]any{"id": 2, "state": "success", "target_url": "https://github.com/octo-org/deploy/pull/42", "creator": identity{f.deployActor}}})
	default:
		f.t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path)
		w.WriteHeader(404)
	}
}

type fakeRunner struct {
	t              *testing.T
	workspaces     string
	req            []runRequest
	results        map[string]result
	hold           bool
	stopWait       bool
	stopCalls      int
	onDelete       func()
	exit           int
	edit           func(string)
	provider       string
	reviewApproves bool
	reviewSummary  string
	badOutput      bool
	extraInput     int64
	serveOverride  func(runRequest) result
}

const specOutput = `{"role":"architect-lead","summary":"Spec ready","spec_path":"specs/spec.md","spec_markdown":"Plan the change","acceptance_criteria":["Exercise the behavior"],"owner_questions":[],"readiness":{"goal":"ok","criteria":"ok","verification":"ok","access_and_data":"ok","dependencies":"ok","risks":"ok","size":"ok","checked":["AGENTS.md"],"questions":[]},"sensitive":false,"sensitive_reasons":[]}`
const engineerOutput = `{"role":"engineer","summary":"Implemented the change","tests_run":[{"command":"mise run verify","passed":true,"details":""}],"risks":[],"blocked":false,"blocked_reason":null}`

func (f *fakeRunner) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		f.t.Error("GitHub credential reached runner")
	}
	if r.Method == "POST" && r.URL.Path == "/runs" {
		var req runRequest
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if dec.Decode(&req) != nil {
			f.t.Error("invalid run request")
			w.WriteHeader(400)
			return
		}
		if strings.Contains(req.Prompt, fakeToken) || strings.Contains(req.Prompt, "THIRD-PARTY") {
			f.t.Error("prompt contains forbidden data")
		}
		if _, started := f.results[req.ID]; started {
			f.t.Error("duplicate run")
			w.WriteHeader(409)
			return
		}
		f.req = append(f.req, req)
		var out result
		if f.serveOverride != nil {
			out = f.serveOverride(req)
			f.results[req.ID] = out
			reply(w, 202, out)
			return
		}
		out = result{State: "succeeded", Model: "fixture", UsageKnown: true, Input: 300 + f.extraInput, Output: 50}
		switch req.Role {
		case "lead":
			out.Provider, out.Summary = "anthropic", specOutput
		case "engineer":
			out.Provider, out.Summary = "openai-codex", engineerOutput
			p := filepath.Join(f.workspaces, req.ID, "repo")
			config, err := os.ReadFile(filepath.Join(p, ".git", "config"))
			if err != nil || strings.Contains(string(config), fakeToken) || strings.Contains(string(config), "remote") {
				f.t.Errorf("agent clone config exposed remote or credential: %v", err)
			}
			writeTest(f.t, p, "README.md", fmt.Sprintf("agent change %d\n", len(f.req)))
			if f.edit != nil {
				f.edit(p)
			}
		case "reviewer":
			out.Provider, out.Summary = "zai", fmt.Sprintf(`{"role":"reviewer","summary":%q,"approved":%t,"findings":[]}`, cmp.Or(f.reviewSummary, "Reviewed the exact head"), f.reviewApproves)
			out.Model = "glm-5.4"
		}
		if f.provider != "" {
			out.Provider = f.provider
		}
		if f.badOutput {
			out.Summary = "invalid JSON"
		}
		if f.hold {
			out.State = "running"
		}
		if f.exit != 0 {
			out = result{State: "failed", Exit: f.exit}
		}
		f.results[req.ID] = out
		reply(w, 202, out)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/runs/")
	if old, ok := f.results[id]; ok {
		if r.Method == "DELETE" {
			f.stopCalls++
			if f.onDelete != nil {
				f.onDelete()
			}
			if !f.stopWait {
				old.State = "stopped"
				f.results[id] = old
			}
		}
		reply(w, 200, old)
		return
	}
	w.WriteHeader(404)
}

type fixture struct {
	cfg          Config
	g            *GitHub
	f            *fakeGitHub
	worker       *fakeRunner
	runnerServer *httptest.Server
	s            *Service
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root, repo := setupOrigin(t)
	dir := t.TempDir()
	f := &fakeGitHub{t: t, dir: repo, checkApp: "github-actions", deployActor: "deploy[bot]",
		i: issue{Number: 12, Title: "Implement a feature", Body: "Authorized acceptance request.", NodeID: "issue-fixture", State: "open", User: identity{allowedAuthor}, Created: utcNow().Add(-time.Hour), Updated: utcNow()}}
	f.labelStage("refining", testOwner)
	f.timeline = append(f.timeline, timelineEntry{Event: "commented", Actor: &identity{"THIRD-PARTY"}, Created: utcNow()})
	gh := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(gh.Close)
	g := &GitHub{base: gh.URL, gitBase: root, client: gh.Client(), testToken: fakeToken}
	hash := testHash(t, testPassphrase)
	cfg := Config{Owner: testOwner, AppBot: testBot, Authors: []string{allowedAuthor},
		Projects: []Project{{Repo: testRepo, DeployRepo: "octo-org/deploy", DeployActor: "deploy[bot]"}}, Origin: "https://factory.example.com",
		PasswordHash: hash, StateDir: filepath.Join(dir, "state"), Workspaces: filepath.Join(dir, "workspaces"), Socket: "/unused", StaticDir: dir}
	if err := os.Mkdir(cfg.Workspaces, 0700); err != nil {
		t.Fatal(err)
	}
	fr := &fakeRunner{t: t, workspaces: cfg.Workspaces, results: map[string]result{}}
	frServer := httptest.NewServer(http.HandlerFunc(fr.serve))
	t.Cleanup(frServer.Close)
	fixture := &fixture{cfg: cfg, g: g, f: f, worker: fr, runnerServer: frServer}
	fixture.start(t)
	t.Cleanup(func() { _ = fixture.s.Close() })
	return fixture
}
func (f *fixture) start(t *testing.T) {
	t.Helper()
	s, err := New(f.cfg, f.g)
	if err != nil {
		t.Fatal(err)
	}
	transport := f.runnerServer.Client()
	// The fake uses HTTP, while production pins the client to the Unix socket.
	s.runner = runner{&http.Client{Transport: rewriteHost{transport.Transport, f.runnerServer.URL}}}
	f.s = s
}

type rewriteHost struct {
	transport http.RoundTripper
	host      string
}

func (rt rewriteHost) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != "runner" {
		return nil, fmt.Errorf("unexpected runner destination")
	}
	r = r.Clone(r.Context())
	r.URL.Scheme = "http"
	r.URL.Host = strings.TrimPrefix(rt.host, "http://")
	return rt.transport.RoundTrip(r)
}
func (f *fixture) until(t *testing.T, check func() bool) {
	t.Helper()
	for range 60 {
		f.s.Tick(context.Background())
		if check() {
			return
		}
	}
	rec := f.s.state.data.Items[key(testRepo, 12)]
	t.Fatalf("reconciliation did not converge: labels=%+v record=%+v runs=%d", f.f.i.Labels, rec, len(f.worker.req))
}
func (f *fixture) current(stage string) bool {
	return slices.Contains(f.f.i.Labels, label{"stage:" + stage})
}
func (f *fixture) blocked() bool { return slices.Contains(f.f.i.Labels, label{"blocked"}) }

func TestFlowRestartReviewAndProduction(t *testing.T) {
	f := newFixture(t)
	f.until(t, func() bool { return strings.Contains(f.f.i.Body, "## Acceptance criteria") })
	f.f.labelStage("ready", testOwner)
	f.worker.hold = true
	f.until(t, func() bool { return len(f.worker.req) == 2 })
	id := f.worker.req[1].ID
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	f.start(t)
	out := f.worker.results[id]
	out.State = "succeeded"
	f.worker.results[id] = out
	f.worker.hold = false
	f.f.prResponseLost = true
	f.until(t, func() bool { return f.current("review") })
	if f.f.prCreated != 1 || len(f.worker.req) != 2 {
		t.Fatalf("restart duplicated run or PR: %d, %d", len(f.worker.req), f.f.prCreated)
	}
	f.f.checksFail = true
	f.until(t, func() bool { return f.current("in-progress") })
	f.f.checksFail = false
	f.until(t, func() bool { return f.current("review") })
	f.f.checksPass = true
	f.f.checkApp = "untrusted-app"
	for range 4 {
		f.s.Tick(context.Background())
	}
	if len(f.worker.req) != 3 {
		t.Fatal("untrusted checks advanced the reviewer")
	}
	f.f.checkApp = "github-actions"
	f.until(t, func() bool { return f.current("in-progress") })
	f.worker.reviewApproves = true
	f.f.checksPass = false
	f.until(t, func() bool { return f.current("review") })
	f.f.checksPass = true
	f.until(t, func() bool { return f.current("pull-request") })
	if f.f.prDraft || len(f.f.reviews) != 2 || !slices.Equal(f.f.prCreateDrafts, []bool{true}) || !slices.Equal(f.f.prDraftMutations, []string{"ready"}) {
		t.Fatalf("unexpected draft flow: draft=%v reviews=%d createDrafts=%v mutations=%v",
			f.f.prDraft, len(f.f.reviews), f.f.prCreateDrafts, f.f.prDraftMutations)
	}
	f.f.prMerged = true
	f.until(t, func() bool { return f.current("staging") })
	f.f.deployment = true
	f.f.deployActor = "untrusted-deployer"
	for range 4 {
		f.s.Tick(context.Background())
	}
	if f.f.i.State != "open" {
		t.Fatal("untrusted deployment closed issue")
	}
	f.f.deployActor = "deploy[bot]"
	f.until(t, func() bool { return f.current("done") })
	if f.f.i.State != "closed" || f.f.prCreated != 1 || len(f.worker.req) != 6 {
		t.Fatalf("unexpected result: issue=%s PRs=%d runs=%d", f.f.i.State, f.f.prCreated, len(f.worker.req))
	}
	f.s.Tick(context.Background())
	f.f.issuesUnavailable = true
	f.s.Tick(context.Background())
	if !f.s.view.Stale || f.s.view.GitHubOK || len(f.s.view.Items) != 1 {
		t.Fatal("lost cached board on GitHub outage")
	}
}
