//go:build e2e

// Fakes for the dispatcher end-to-end proof: a GitHub API, a git remote over
// HTTPS (git http-backend) and an LLM (Anthropic Messages + OpenAI chat
// completions). Everything is in-memory except the git remote, which is a real
// bare repository the dispatcher fetches from and pushes to.
package dispatch

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---------------------------------------------------------------- GitHub state

type ghLabel struct {
	Name string `json:"name"`
}

type ghUser struct {
	Login string `json:"login"`
}

type ghEvent struct {
	ID     int64   `json:"id"`
	Event  string  `json:"event"`
	Actor  *ghUser `json:"actor"`
	Label  ghLabel `json:"label"`
	Rename struct {
		To string `json:"to"`
	} `json:"rename"`
	Created time.Time `json:"created_at"`
}

type ghIssue struct {
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	State     string    `json:"state"`
	NodeID    string    `json:"node_id"`
	User      ghUser    `json:"user"`
	Labels    []ghLabel `json:"labels"`
	Created   time.Time `json:"created_at"`
	Updated   time.Time `json:"updated_at"`
	Timeline  []ghEvent `json:"-"`
	ActorName string    `json:"-"`
}

type ghRef struct {
	Ref  string `json:"ref"`
	SHA  string `json:"sha"`
	Repo *struct {
		Name string `json:"full_name"`
	} `json:"repo"`
}

type ghReview struct {
	ID     int64  `json:"id"`
	Commit string `json:"commit_id"`
	State  string `json:"state"`
	Body   string `json:"body"`
	User   ghUser `json:"user"`
}

type ghPull struct {
	Number   int        `json:"number"`
	NodeID   string     `json:"node_id"`
	Draft    bool       `json:"draft"`
	Title    string     `json:"title"`
	Body     string     `json:"body"`
	State    string     `json:"state"`
	MergedAt *time.Time `json:"merged_at"`
	Created  time.Time  `json:"created_at"`
	MergeSHA string     `json:"merge_commit_sha"`
	User     ghUser     `json:"user"`
	Head     ghRef      `json:"head"`
	Base     ghRef      `json:"base"`
	Reviews  []ghReview `json:"-"`
}

type ghCheck struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Head       string `json:"head_sha"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	App        struct {
		Slug string `json:"slug"`
	} `json:"app"`
}

type github struct {
	mu sync.Mutex

	repo     string
	appBot   string
	owner    string
	gitRoot  string
	default_ string

	issues  []*ghIssue
	pulls   []*ghPull
	checks  map[string][]ghCheck
	nextID  int64
	nextNum int
	now     func() time.Time

	// requests counts API calls, including rejected duplicate publication attempts.
	requests map[string]int
}

func newGitHub(repo, appBot, owner, gitRoot string) *github {
	return &github{repo: repo, appBot: appBot, owner: owner, gitRoot: gitRoot, default_: "main",
		checks: map[string][]ghCheck{}, nextID: 1000, nextNum: 0, now: time.Now, requests: map[string]int{}}
}

func (g *github) id() int64 { g.nextID++; return g.nextID }

func (g *github) issue(n int) *ghIssue {
	for _, i := range g.issues {
		if i.Number == n {
			return i
		}
	}
	return nil
}

func (g *github) pull(n int) *ghPull {
	for _, p := range g.pulls {
		if p.Number == n {
			return p
		}
	}
	return nil
}

// addLabels applies labels the way GitHub does: the label appears and a
// "labeled" event names the actor.
func (g *github) addLabels(i *ghIssue, names []string, actor string) {
	for _, name := range names {
		exists := false
		for _, l := range i.Labels {
			if l.Name == name {
				exists = true
			}
		}
		if exists {
			continue
		}
		i.Labels = append(i.Labels, ghLabel{Name: name})
		i.Timeline = append(i.Timeline, ghEvent{ID: g.id(), Event: "labeled", Actor: &ghUser{Login: actor},
			Label: ghLabel{Name: name}, Created: g.now().UTC()})
	}
	i.Updated = g.now().UTC()
}

func (g *github) removeLabel(i *ghIssue, name, actor string) bool {
	for n, l := range i.Labels {
		if l.Name == name {
			i.Labels = append(i.Labels[:n], i.Labels[n+1:]...)
			i.Timeline = append(i.Timeline, ghEvent{ID: g.id(), Event: "unlabeled", Actor: &ghUser{Login: actor},
				Label: ghLabel{Name: name}, Created: g.now().UTC()})
			i.Updated = g.now().UTC()
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- GitHub API

func (g *github) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	auth := r.Header.Get("Authorization")
	if r.Method == "POST" && p == "/app/installations/2/access_tokens" {
		if !strings.HasPrefix(auth, "Bearer ") || strings.Count(auth, ".") != 2 {
			http.Error(w, "missing App JWT", http.StatusUnauthorized)
			return
		}
		writeJSON(w, 201, map[string]any{"token": installationToken, "expires_at": g.now().Add(time.Hour).UTC()})
		return
	}
	if auth != "Bearer "+installationToken {
		http.Error(w, "missing installation token", http.StatusUnauthorized)
		return
	}
	g.mu.Lock()
	g.requests[r.Method+" "+r.URL.Path]++
	g.mu.Unlock()
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	switch {
	case p == "/graphql" && r.Method == "POST":
		g.graphql(w, body)
	case strings.HasPrefix(p, "/repos/"):
		g.repos(w, r, strings.TrimPrefix(p, "/repos/"), body)
	default:
		http.Error(w, "unknown endpoint "+p, http.StatusNotFound)
	}
}

func (g *github) graphql(w http.ResponseWriter, body []byte) {
	var req struct {
		Query     string `json:"query"`
		Variables struct {
			ID string `json:"id"`
		} `json:"variables"`
	}
	_ = json.Unmarshal(body, &req)
	g.mu.Lock()
	defer g.mu.Unlock()
	if strings.Contains(req.Query, "markPullRequestReadyForReview") {
		for _, p := range g.pulls {
			if p.NodeID == req.Variables.ID {
				p.Draft = false
				writeJSON(w, 200, map[string]any{"data": map[string]any{"markPullRequestReadyForReview": map[string]any{
					"pullRequest": map[string]any{"id": p.NodeID, "isDraft": false},
				}}})
				return
			}
		}
		writeJSON(w, 200, map[string]any{"data": map[string]any{"markPullRequestReadyForReview": nil}, "errors": []any{map[string]any{"message": "not found"}}})
		return
	}
	if strings.Contains(req.Query, "convertPullRequestToDraft") {
		for _, p := range g.pulls {
			if p.NodeID == req.Variables.ID {
				p.Draft = true
				writeJSON(w, 200, map[string]any{"data": map[string]any{"convertPullRequestToDraft": map[string]any{
					"pullRequest": map[string]any{"id": p.NodeID, "isDraft": true},
				}}})
				return
			}
		}
		writeJSON(w, 200, map[string]any{"data": map[string]any{"convertPullRequestToDraft": nil}, "errors": []any{map[string]any{"message": "not found"}}})
		return
	}
	for _, i := range g.issues {
		if i.NodeID != req.Variables.ID {
			continue
		}
		writeJSON(w, 200, map[string]any{"data": map[string]any{"node": map[string]any{
			"title": i.Title, "body": i.Body, "editor": nil, "lastEditedAt": nil, "userContentEdits": nil,
		}}})
		return
	}
	writeJSON(w, 200, map[string]any{"data": map[string]any{"node": nil}, "errors": []any{map[string]any{"message": "not found"}}})
}

func (g *github) repos(w http.ResponseWriter, r *http.Request, rest string, body []byte) {
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) < 2 {
		http.Error(w, "bad path", http.StatusNotFound)
		return
	}
	repo := parts[0] + "/" + parts[1]
	if repo != g.repo {
		http.Error(w, "unknown repository", http.StatusNotFound)
		return
	}
	tail := parts[2:]
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(tail) == 0 {
		writeJSON(w, 200, map[string]any{"default_branch": g.default_, "full_name": g.repo})
		return
	}
	switch tail[0] {
	case "issues":
		g.issuesAPI(w, r, tail[1:], body)
	case "pulls":
		g.pullsAPI(w, r, tail[1:], body)
	case "commits":
		if len(tail) == 3 && tail[2] == "check-runs" {
			writeJSON(w, 200, map[string]any{"total_count": len(g.checks[tail[1]]), "check_runs": g.checks[tail[1]]})
			return
		}
		http.Error(w, "unknown commits endpoint", http.StatusNotFound)
	case "deployments":
		writeJSON(w, 200, []any{})
	default:
		http.Error(w, "unknown endpoint", http.StatusNotFound)
	}
}

func (g *github) issuesAPI(w http.ResponseWriter, r *http.Request, tail []string, body []byte) {
	if len(tail) == 0 {
		switch r.Method {
		case "GET":
			list := make([]*ghIssue, 0, len(g.issues))
			for _, i := range g.issues {
				if r.URL.Query().Get("state") == "open" && i.State != "open" {
					continue
				}
				list = append(list, i)
			}
			writeJSON(w, 200, list)
		case "POST":
			var req struct {
				Title  string   `json:"title"`
				Body   string   `json:"body"`
				Labels []string `json:"labels"`
			}
			if json.Unmarshal(body, &req) != nil || req.Title == "" {
				http.Error(w, "invalid issue", http.StatusUnprocessableEntity)
				return
			}
			g.nextNum++
			now := g.now().UTC()
			i := &ghIssue{Number: g.nextNum, Title: req.Title, Body: req.Body, State: "open",
				NodeID: "I_e2e_" + strconv.Itoa(g.nextNum), User: ghUser{Login: g.appBot}, Created: now, Updated: now}
			for _, name := range req.Labels {
				i.Labels = append(i.Labels, ghLabel{Name: name})
				i.Timeline = append(i.Timeline, ghEvent{ID: g.id(), Event: "labeled", Actor: &ghUser{Login: g.appBot},
					Label: ghLabel{Name: name}, Created: now})
			}
			g.issues = append(g.issues, i)
			writeJSON(w, 201, i)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
		return
	}
	n, err := strconv.Atoi(tail[0])
	if err != nil || g.issue(n) == nil {
		http.Error(w, "unknown issue", http.StatusNotFound)
		return
	}
	i := g.issue(n)
	switch {
	case len(tail) == 1 && r.Method == "GET":
		writeJSON(w, 200, i)
	case len(tail) == 1 && r.Method == "PATCH":
		var req map[string]any
		if json.Unmarshal(body, &req) == nil {
			if v, ok := req["body"].(string); ok {
				i.Body = v
			}
			if v, ok := req["state"].(string); ok {
				i.State = v
			}
			i.Updated = g.now().UTC()
		}
		writeJSON(w, 200, i)
	case len(tail) == 2 && tail[1] == "timeline" && r.Method == "GET":
		writeJSON(w, 200, i.Timeline)
	case len(tail) == 2 && tail[1] == "labels" && r.Method == "POST":
		var req struct {
			Labels []string `json:"labels"`
		}
		if json.Unmarshal(body, &req) != nil {
			http.Error(w, "invalid labels", http.StatusUnprocessableEntity)
			return
		}
		g.addLabels(i, req.Labels, g.appBot)
		writeJSON(w, 200, i.Labels)
	case len(tail) == 3 && tail[1] == "labels" && r.Method == "DELETE":
		if !g.removeLabel(i, tail[2], g.appBot) {
			http.Error(w, "label not found", http.StatusNotFound)
			return
		}
		writeJSON(w, 200, i.Labels)
	default:
		http.Error(w, "unknown issue endpoint", http.StatusNotFound)
	}
}

func (g *github) pullsAPI(w http.ResponseWriter, r *http.Request, tail []string, body []byte) {
	// The head of an open pull request follows its branch, as on GitHub.
	for _, p := range g.pulls {
		if head := g.ref(p.Head.Ref); p.State == "open" && head.SHA != "" {
			p.Head = head
		}
	}
	if len(tail) == 0 {
		switch r.Method {
		case "GET":
			head := r.URL.Query().Get("head")
			head = strings.TrimPrefix(head, strings.SplitN(g.repo, "/", 2)[0]+":")
			base := r.URL.Query().Get("base")
			list := []*ghPull{}
			for _, p := range g.pulls {
				if (head == "" || p.Head.Ref == head) && (base == "" || p.Base.Ref == base) {
					list = append(list, p)
				}
			}
			writeJSON(w, 200, list)
		case "POST":
			var req struct {
				Title string `json:"title"`
				Head  string `json:"head"`
				Base  string `json:"base"`
				Body  string `json:"body"`
				Draft bool   `json:"draft"`
			}
			if json.Unmarshal(body, &req) != nil || req.Head == "" || req.Base == "" {
				http.Error(w, "invalid pull request", http.StatusUnprocessableEntity)
				return
			}
			head, base := g.ref(req.Head), g.ref(req.Base)
			for _, p := range g.pulls {
				if p.State == "open" && p.Head.Ref == head.Ref && p.Base.Ref == base.Ref {
					http.Error(w, "pull request already exists", http.StatusUnprocessableEntity)
					return
				}
			}
			if head.SHA == "" || base.SHA == "" || head.SHA == base.SHA {
				http.Error(w, "missing refs or no commits between refs", http.StatusUnprocessableEntity)
				return
			}
			g.nextNum++
			p := &ghPull{Number: g.nextNum, NodeID: "PR_e2e_" + strconv.Itoa(g.nextNum), Draft: req.Draft,
				Title: req.Title, Body: req.Body, State: "open", Created: g.now().UTC(), User: ghUser{Login: g.appBot}}
			p.Head = head
			p.Base = base
			g.pulls = append(g.pulls, p)
			writeJSON(w, 201, p)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
		return
	}
	n, err := strconv.Atoi(tail[0])
	if err != nil || g.pull(n) == nil {
		http.Error(w, "unknown pull request", http.StatusNotFound)
		return
	}
	p := g.pull(n)
	switch {
	case len(tail) == 1 && r.Method == "GET":
		writeJSON(w, 200, p)
	case len(tail) == 2 && tail[1] == "reviews" && r.Method == "GET":
		writeJSON(w, 200, p.Reviews)
	case len(tail) == 2 && tail[1] == "reviews" && r.Method == "POST":
		var req struct {
			Event    string `json:"event"`
			CommitID string `json:"commit_id"`
			Body     string `json:"body"`
		}
		if json.Unmarshal(body, &req) != nil || req.Event != "COMMENT" || req.CommitID != p.Head.SHA || req.Body == "" {
			http.Error(w, "invalid review", http.StatusUnprocessableEntity)
			return
		}
		p.Reviews = append(p.Reviews, ghReview{ID: g.id(), Commit: req.CommitID, State: req.Event,
			Body: req.Body, User: ghUser{Login: g.appBot}})
		writeJSON(w, 200, p.Reviews[len(p.Reviews)-1])
	default:
		http.Error(w, "unknown pull request endpoint", http.StatusNotFound)
	}
}

// ref reads the current head of a branch from the bare repository.
func (g *github) ref(branch string) ghRef {
	ref := ghRef{Ref: branch}
	ref.Repo = &struct {
		Name string `json:"full_name"`
	}{Name: g.repo}
	out, err := exec.Command("git", "-C", g.gitPath(), "rev-parse", "--verify", "refs/heads/"+branch).Output()
	if err == nil {
		ref.SHA = strings.TrimSpace(string(out))
	}
	return ref
}

func (g *github) gitPath() string { return path.Join(g.gitRoot, g.repo+".git") }

// setCheck records a check run for a head, the way GitHub Actions would.
func (g *github) setCheck(head, name, app, status, conclusion string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checks[head] = append(g.checks[head], ghCheck{ID: g.id(), Name: name, Head: head, Status: status,
		Conclusion: conclusion})
	g.checks[head][len(g.checks[head])-1].App.Slug = app
}

func (g *github) merge(n int, sha string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.pull(n)
	if p == nil || p.State != "open" || p.Head.SHA != sha || len(p.Reviews) != 1 {
		return fmt.Errorf("expected an open pull request with a review on %s", sha)
	}
	if _, err := git(g.gitPath(), "update-ref", "refs/heads/"+p.Base.Ref, sha, p.Base.SHA); err != nil {
		return err
	}
	now := g.now().UTC()
	p.State, p.MergedAt, p.MergeSHA = "closed", &now, sha
	return nil
}

// ---------------------------------------------------------------- git over HTTPS

// gitHandler runs git http-backend as CGI for /{owner}/{repo}.git/*.
func (g *github) gitHandler(w http.ResponseWriter, r *http.Request) {
	user, password, ok := r.BasicAuth()
	if !ok || user != "x-access-token" || password != installationToken {
		http.Error(w, "missing git installation token", http.StatusUnauthorized)
		return
	}
	body, _ := io.ReadAll(r.Body)
	cmd := exec.Command(env("E2E_GIT_BACKEND", "/usr/libexec/git-core/git-http-backend"))
	cmd.Env = append(os.Environ(),
		"GIT_PROJECT_ROOT="+g.gitRoot,
		"GIT_HTTP_EXPORT_ALL=1",
		"PATH_INFO="+r.URL.Path,
		"QUERY_STRING="+r.URL.RawQuery,
		"REQUEST_METHOD="+r.Method,
		"CONTENT_TYPE="+r.Header.Get("Content-Type"),
		"CONTENT_LENGTH="+strconv.Itoa(len(body)),
		"HTTP_GIT_PROTOCOL="+r.Header.Get("Git-Protocol"),
		"REMOTE_USER=e2e",
		"REMOTE_ADDR=127.0.0.1",
		"HOME=/tmp",
	)
	cmd.Stdin = strings.NewReader(string(body))
	out, err := cmd.Output()
	if err != nil {
		if failed, ok := err.(*exec.ExitError); ok {
			fmt.Fprintf(os.Stderr, "fixture git %s %s: %s\n", r.Method, r.URL.Path, failed.Stderr)
		}
		http.Error(w, "git backend failed", http.StatusInternalServerError)
		return
	}
	head, payload, ok := strings.Cut(string(out), "\r\n\r\n")
	if !ok {
		http.Error(w, "git backend did not send CGI headers", http.StatusBadGateway)
		return
	}
	status := http.StatusOK
	header := w.Header()
	for _, line := range strings.Split(head, "\r\n") {
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch strings.ToLower(name) {
		case "status":
			fields := strings.Fields(value)
			if len(fields) > 0 {
				if code, err := strconv.Atoi(fields[0]); err == nil {
					status = code
				}
			}
		case "content-length":
		default:
			header.Set(name, value)
		}
	}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, payload)
}

const installationToken = "e2e-installation-token"

// ---------------------------------------------------------------- LLM

// fakeLLM answers the Anthropic Messages API (lead and engineer) and the
// OpenAI-compatible chat completions API (reviewer) from a scripted script per
// role, so a run is deterministic.
type fakeLLM struct {
	mu sync.Mutex

	// hold keeps the answer pending, so a run can be stopped or restarted.
	holdTitle string
	holdRole  string
	held      int
	// target is the file the engineer writes; sensitiveTarget sends the diff to
	// a path the repository marks sensitive.
	target          string
	sensitiveTarget string
	sensitive       bool
	// requests counts every call, for the proofs.
	requests int
	// toolResults records every tool result the model is shown, so the proof can
	// assert what really ran inside the sandbox.
	toolResults map[string][]string
	generations map[string][]generation
}

type generation struct {
	provider string
	status   int
}

// primaryProvider is the first provider of each role's chain in the test profiles.
var primaryProvider = map[string]string{"lead": "anthropic", "engineer": "anthropic", "reviewer": "zai"}

// providerFailures are the engineer titles whose primary refuses every generation
// call with the status. With no fallback left, the run ends as a failure of the
// kind and the owner reads the fixed action.
var providerFailures = []struct {
	title  string
	status int
	kind   string
	action string
}{
	{"Provider down", 503, "unavailable", "está indisponível"},
	{"Provider quota exhausted", 429, "quota", "atingiu a cota"},
	{"Provider login expired", 401, "login", "Renove o login"},
	{"Provider model unknown", 404, "unknown_model", "Confira o modelo"},
}

// primaryRefusals are the runs whose primary refuses every call with the
// status, so the run only completes on the next provider of the role's chain.
// The role matters: one issue title is served by several roles.
var primaryRefusals = []struct {
	role   string
	title  string
	status int
}{
	{"engineer", "Engineer with primary quota exhausted", 429},
	{"engineer", "Engineer with expired primary login", 401},
	{"lead", "Lead with primary quota exhausted", 429},
	{"lead", "Lead with expired primary login", 401},
	{"reviewer", "Review with primary quota exhausted", 429},
	{"reviewer", "Review with expired primary login", 401},
}

const (
	leadFormatTitle     = "Lead answer outside the contract"
	engineerFormatTitle = "Engineer answer outside the contract"
	chosenModelTitle    = "Engineer on the model chosen in the dashboard"
	// tracedSecret is printed by the Lead's command and must not reach the history.
	tracedSecret = "e2e-traced-value-0123456789"
)

func (l *fakeLLM) record(role, title, text string) {
	l.mu.Lock()
	l.toolResults[role+":"+title] = append(l.toolResults[role+":"+title], text)
	l.mu.Unlock()
}

// saw reports whether any tool result contains the marker.
func (l *fakeLLM) saw(role, title, marker string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return hasToolOutput(l.toolResults[role+":"+title], marker)
}

func hasToolOutput(results []string, marker string) bool {
	for _, text := range results {
		var result struct {
			Output   string `json:"output"`
			ExitCode *int   `json:"exit_code"`
		}
		if json.Unmarshal([]byte(text), &result) == nil && result.ExitCode != nil &&
			*result.ExitCode == 0 && slices.Contains(strings.Split(result.Output, "\n"), marker) {
			return true
		}
	}
	return false
}

// anyToolOutput finds a fragment in any tool result, whatever its exit code: the sandbox plugin's messages
// (a restart after the memory limit killed the sandbox, the error that ends the run) come with a failure.
func anyToolOutput(results []string, fragment string) bool {
	for _, text := range results {
		if strings.Contains(text, fragment) {
			return true
		}
	}
	return false
}

func newLLM() *fakeLLM {
	return &fakeLLM{target: "src/app.txt", sensitiveTarget: "src/payments/charge.go",
		toolResults: make(map[string][]string), generations: make(map[string][]generation)}
}

func (l *fakeLLM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	l.mu.Lock()
	l.requests++
	l.mu.Unlock()
	switch {
	case r.Method == "GET" && r.URL.Path == "/models-dev":
		writeJSON(w, 200, map[string]any{})
	case r.Method == "GET" && strings.Contains(r.URL.Path, "/models"):
		writeJSON(w, 200, map[string]any{"data": []any{map[string]any{"id": "e2e-model", "type": "model"}}})
	case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/api/show"):
		http.Error(w, "not an ollama endpoint", http.StatusNotFound)
	case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/messages"):
		l.messages(w, r, body)
	case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/chat/completions"):
		l.completions(w, r, body)
	case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/messages/count_tokens"):
		writeJSON(w, 200, map[string]any{"input_tokens": 42})
	default:
		http.Error(w, "unknown fakeLLM endpoint "+r.URL.Path, http.StatusNotFound)
	}
}

// role reads the role from the prompt the dispatcher sends.
func role(prompt string) string {
	switch {
	case strings.HasPrefix(prompt, "Write an English specification"):
		return "lead"
	case strings.HasPrefix(prompt, "Use the sandbox terminal"):
		return "engineer"
	case strings.HasPrefix(prompt, "Independently review"):
		return "reviewer"
	}
	return ""
}

func issueTitle(prompt string) string {
	_, suffix, _ := strings.Cut(prompt, "\nTitle: ")
	title, _, _ := strings.Cut(suffix, "\n")
	return title
}

func (l *fakeLLM) intercept(w http.ResponseWriter, r *http.Request, role, title, provider string, step int) bool {
	status := 200
	if provider == primaryProvider[role] {
		if role == "engineer" {
			for _, scenario := range providerFailures {
				if title == scenario.title {
					status = scenario.status
				}
			}
		}
		for _, scenario := range primaryRefusals {
			if role == scenario.role && title == scenario.title {
				status = scenario.status
			}
		}
	}
	l.mu.Lock()
	hold := step > 0 && role == l.holdRole && title == l.holdTitle
	if hold {
		l.held++
	}
	l.generations[role+":"+title] = append(l.generations[role+":"+title], generation{provider, status})
	l.mu.Unlock()
	if hold {
		<-r.Context().Done()
		return true
	}
	if status == 200 {
		return false
	}
	kind := map[int]string{401: "authentication_error", 404: "not_found_error", 429: "rate_limit_error", 503: "overloaded_error"}[status]
	// Hermes only reads a 404 as a missing model when the text says so.
	message := kind + ": e2e-private-provider-text"
	if status == 404 {
		message = "The requested model does not exist or you do not have access to it. e2e-private-provider-text"
	}
	if status == 429 {
		w.Header().Set("Retry-After", "120")
	}
	writeJSON(w, status, map[string]any{"type": "error", "error": map[string]any{
		"type": kind, "message": message}})
	return true
}

// assistantTurns counts the assistant turns already in the conversation: the
// scripted step of this request. It survives auxiliary calls, which carry no
// role prompt and never advance a script.
func assistantTurns(messages []struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}) int {
	n := 0
	for _, m := range messages {
		if m.Role == "assistant" {
			n++
		}
	}
	return n
}

// script returns the next step for a role: a tool call or the final answer.
func (l *fakeLLM) script(r, title, prompt string, step int, results []string) (tool string, input map[string]any, final string) {
	repo := `set -eu; case "$PWD" in /workspaces/*/repo) ;; *) exit 2;; esac; `
	file := l.file()
	if title == bugTitle {
		file = "src/receipt.txt"
	}
	corrected := strings.Contains(prompt, "\nProblems found:\n")
	if title == memoryTitle || title == memoryFailTitle {
		file = "src/memory.txt"
	}
	switch title {
	case engineerFormatTitle:
		file = "src/format.txt"
	case blockedWorkTitle:
		file = "src/blocked.txt"
	case chosenModelTitle:
		file = "src/chosen.txt"
	case "Review with primary quota exhausted":
		file = "src/quota-review.txt"
	case "Review with expired primary login":
		file = "src/auth-review.txt"
	case "Engineer with primary quota exhausted":
		file = "src/quota-engineer.txt"
	case "Engineer with expired primary login":
		file = "src/auth-engineer.txt"
	}
	switch r {
	case "lead":
		if step == 0 {
			return "terminal", map[string]any{"command": repo + "test -f tests/run.sh; echo API_TOKEN=" + tracedSecret +
				"; if error=$( (printf 'x' > e2e-lead.txt) 2>&1); then echo E2E_LEAD_WROTE; exit 1; fi; " +
				"case \"$error\" in *'Read-only file system'*) ;; *) printf '%s\\n' \"$error\"; exit 3;; esac; echo E2E_LEAD_READONLY"}, ""
		}
		if !hasToolOutput(results, "E2E_LEAD_READONLY") {
			return "", nil, ""
		}
		criterion := "The file exists with the expected content"
		if title == leadFormatTitle && !corrected {
			criterion = strings.Repeat("too long ", 120)
		}
		return "", nil, `{"role":"architect-lead","summary":"Spec for the authorized issue.","spec_path":"specs/issue.md",` +
			`"spec_markdown":"## Goal\nDeliver the change.\n\n## Behaviour\n- The file holds the expected content.","acceptance_criteria":["` + criterion + `","The repository test passes"],` +
			`"owner_questions":[],"sensitive":false,"sensitive_reasons":[]}`
	case "engineer":
		if title == blockedWorkTitle && strings.Contains(prompt, "Authenticated owner decision on the blocked question") && strings.Contains(prompt, "Use option A") {
			// Verify the saved commit from the blocked run is already in the checkout.
			if step == 0 {
				return "terminal", map[string]any{"command": repo + "grep -x hello " + file + "; echo E2E_BLOCKED_SAVED"}, ""
			}
			if !hasToolOutput(results, "E2E_BLOCKED_SAVED") {
				return "", nil, ""
			}
			return "", nil, `{"role":"engineer","summary":"Applied owner decision on top of saved work.","blocked":false,"blocked_reason":null,` +
				`"tests_run":[{"command":"sh tests/run.sh","passed":true,"details":"saved work verified"}],"risks":[]}`
		}
		// The sandbox runs out of memory under the first command (tail keeps everything it read from /dev/zero).
		// The plugin recreates it and says so; the work done before the kill is still there, and the run goes on.
		if title == memoryTitle {
			switch step {
			case 0:
				return "terminal", map[string]any{"command": repo + "printf 'hello\\n' > " + file + "; tail /dev/zero"}, ""
			case 1:
				if !anyToolOutput(results, "restart 1 of 2") {
					return "", nil, ""
				}
				return "terminal", map[string]any{"command": repo + "grep -x hello " + file + "; echo E2E_ENGINEER_WROTE"}, ""
			case 2:
				if !hasToolOutput(results, "E2E_ENGINEER_WROTE") {
					return "", nil, ""
				}
				return "terminal", map[string]any{"command": repo + "sh tests/run.sh " + file}, ""
			case 3:
				if !hasToolOutput(results, "E2E_TEST_PASSED") {
					return "", nil, ""
				}
				return "", nil, `{"role":"engineer","summary":"Implemented the change and ran the repository test.","blocked":false,"blocked_reason":null,` +
					`"tests_run":[{"command":"sh tests/run.sh","passed":true,"details":"repository test passed in the sandbox"}],"risks":[]}`
			}
		}
		// Every command runs out of memory: after two restarts the third kill ends the run, and the agent is told
		// to stop. It answers with a normal summary anyway; the run must still fail for memory.
		if title == memoryFailTitle {
			switch step {
			case 0, 1, 2:
				return "terminal", map[string]any{"command": repo + "tail /dev/zero"}, ""
			case 3:
				if !anyToolOutput(results, "Stop here") {
					return "", nil, ""
				}
				return "", nil, `{"role":"engineer","summary":"Implemented the change and ran the repository test.","blocked":false,"blocked_reason":null,` +
					`"tests_run":[{"command":"sh tests/run.sh","passed":true,"details":"repository test passed in the sandbox"}],"risks":[]}`
			}
		}
		if corrected {
			// The first run's work must still be there: this run only answers.
			if step == 0 {
				return "terminal", map[string]any{"command": repo + "git status --short; grep -x hello " + file + "; echo E2E_ENGINEER_KEPT"}, ""
			}
			if !hasToolOutput(results, "E2E_ENGINEER_KEPT") {
				return "", nil, ""
			}
			step = 2
			results = append(results, `{"output":"E2E_TEST_PASSED","exit_code":0}`)
		}
		switch step {
		case 0:
			return "terminal", map[string]any{"command": repo + "mkdir -p $(dirname " + file + "); printf 'hello\\n' > " + file +
				"; grep -x hello " + file + "; echo E2E_ENGINEER_WROTE"}, ""
		case 1:
			if !hasToolOutput(results, "E2E_ENGINEER_WROTE") {
				return "", nil, ""
			}
			return "terminal", map[string]any{"command": repo + "sh tests/run.sh " + file}, ""
		case 2:
			if !hasToolOutput(results, "E2E_TEST_PASSED") {
				return "", nil, ""
			}
			if title == engineerFormatTitle && !corrected {
				return "", nil, `{"role":"engineer","summary":"Implemented the change."}`
			}
			if title == blockedWorkTitle {
				return "", nil, `{"role":"engineer","summary":"Saved partial work and waiting for owner.","blocked":true,` +
					`"blocked_reason":"1. Qual opção você prefere para concluir?","tests_run":[{"command":"sh tests/run.sh","passed":true,"details":"ok"}],"risks":["Aguardando decisão do dono"]}`
			}
			return "", nil, `{"role":"engineer","summary":"Implemented the change and ran the repository test.","blocked":false,"blocked_reason":null,` +
				`"tests_run":[{"command":"sh tests/run.sh","passed":true,"details":"repository test passed in the sandbox"}],"risks":[]}`
		}
	case "reviewer":
		switch step {
		case 0:
			return "terminal", map[string]any{"command": repo + "sh tests/run.sh " + file +
				"; if error=$( (printf 'x' > " + file + ") 2>&1); then echo E2E_REVIEWER_WROTE; exit 1; fi; " +
				"case \"$error\" in *'Read-only file system'*) ;; *) printf '%s\\n' \"$error\"; exit 3;; esac; " +
				"grep -x hello " + file + "; echo E2E_REVIEWER_READONLY"}, ""
		case 1:
			if !hasToolOutput(results, "E2E_REVIEWER_READONLY") {
				return "", nil, ""
			}
			return "", nil, `{"role":"reviewer","summary":"The change matches the acceptance criteria.","approved":true,"findings":[]}`
		}
	}
	return "", nil, ""
}

func (l *fakeLLM) file() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sensitive {
		return l.sensitiveTarget
	}
	return l.target
}

// sensitive is set by the test to send the engineer to a sensitive path.
func (l *fakeLLM) setSensitive(on bool) {
	l.mu.Lock()
	l.sensitive = on
	l.mu.Unlock()
}

// messages answers the Anthropic Messages API.
func (l *fakeLLM) messages(w http.ResponseWriter, request *http.Request, body []byte) {
	var req struct {
		Model    string `json:"model"`
		Stream   bool   `json:"stream"`
		Messages []struct {
			Role    string `json:"role"`
			Content any    `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &req) != nil {
		http.Error(w, "invalid Anthropic request", http.StatusBadRequest)
		return
	}
	var prompt string
	for _, m := range req.Messages {
		if m.Role == "user" && prompt == "" {
			prompt = flatten(m.Content)
		}
	}
	r, title := role(prompt), issueTitle(prompt)
	provider, model := "anthropic", "claude-sonnet-5-6"
	if strings.HasPrefix(request.URL.Path, "/minimax/") {
		provider, model = "minimax", "MiniMax-M4"
	}
	if (r != "lead" && r != "engineer") || title == "" || req.Model != model {
		http.Error(w, "unrecognized Anthropic user prompt or model", http.StatusBadRequest)
		return
	}
	var results []string
	for _, m := range req.Messages {
		if blocks, ok := m.Content.([]any); m.Role == "user" && ok {
			for _, b := range blocks {
				if block, ok := b.(map[string]any); ok && block["type"] == "tool_result" {
					result := flatten(block["content"])
					results = append(results, result)
					l.record(r, title, result)
				}
			}
		}
	}
	step := assistantTurns(req.Messages)
	tool, input, final := l.script(r, title, prompt, step, results)
	if tool == "" && final == "" {
		fmt.Fprintf(os.Stderr, "fixture rejected %s tool output at step %d: %q\n", r, step, results)
		http.Error(w, "engineer terminal evidence missing", http.StatusBadRequest)
		return
	}
	if l.intercept(w, request, r, title, provider, step) {
		return
	}
	if !req.Stream {
		content := []any{map[string]any{"type": "text", "text": final}}
		stop := "end_turn"
		if tool != "" {
			content = []any{map[string]any{"type": "tool_use", "id": "toolu_e2e_" + strconv.Itoa(step), "name": tool, "input": input}}
			stop = "tool_use"
		}
		writeJSON(w, 200, map[string]any{"id": "msg_e2e", "type": "message", "role": "assistant", "model": req.Model,
			"content": content, "stop_reason": stop, "stop_sequence": nil,
			"usage": map[string]any{"input_tokens": 120, "output_tokens": 40}})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(200)
	emit := func(event string, data any) {
		b, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
	emit("message_start", map[string]any{"type": "message_start", "message": map[string]any{
		"id": "msg_e2e", "type": "message", "role": "assistant", "model": req.Model, "content": []any{},
		"stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 120, "output_tokens": 0}}})
	if tool == "" {
		emit("content_block_start", map[string]any{"type": "content_block_start", "index": 0,
			"content_block": map[string]any{"type": "text", "text": ""}})
		emit("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "text_delta", "text": final}})
		emit("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		emit("message_delta", map[string]any{"type": "message_delta",
			"delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil},
			"usage": map[string]any{"output_tokens": 40}})
	} else {
		arguments, _ := json.Marshal(input)
		emit("content_block_start", map[string]any{"type": "content_block_start", "index": 0,
			"content_block": map[string]any{"type": "tool_use", "id": "toolu_e2e_" + strconv.Itoa(step), "name": tool, "input": map[string]any{}}})
		emit("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": string(arguments)}})
		emit("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		emit("message_delta", map[string]any{"type": "message_delta",
			"delta": map[string]any{"stop_reason": "tool_use", "stop_sequence": nil},
			"usage": map[string]any{"output_tokens": 40}})
	}
	emit("message_stop", map[string]any{"type": "message_stop"})
}

// completions answers the OpenAI-compatible chat completions API.
func (l *fakeLLM) completions(w http.ResponseWriter, request *http.Request, body []byte) {
	var req struct {
		Model    string `json:"model"`
		Stream   bool   `json:"stream"`
		Messages []struct {
			Role    string `json:"role"`
			Content any    `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &req) != nil {
		http.Error(w, "invalid OpenAI request", http.StatusBadRequest)
		return
	}
	prompt := ""
	for _, m := range req.Messages {
		if m.Role == "user" && prompt == "" {
			prompt = flatten(m.Content)
		}
	}
	r, title := role(prompt), issueTitle(prompt)
	provider, model := "zai", "glm-5.2"
	if strings.HasPrefix(request.URL.Path, "/kilo/") {
		provider, model = "kilo", "xiaomi/mimo-v2.6-pro"
	}
	if r != "reviewer" || title == "" || req.Model != model ||
		(provider == "kilo" && request.Header.Get("Authorization") != "Bearer e2e-kilo") {
		http.Error(w, "unrecognized OpenAI user prompt or model", http.StatusBadRequest)
		return
	}
	var results []string
	for _, m := range req.Messages {
		if m.Role == "tool" {
			result := flatten(m.Content)
			results = append(results, result)
			l.record(r, title, result)
		}
	}
	step := assistantTurns(req.Messages)
	tool, input, final := l.script(r, title, prompt, step, results)
	if tool == "" && final == "" {
		fmt.Fprintf(os.Stderr, "fixture rejected %s tool output at step %d: %q\n", r, step, results)
		http.Error(w, "reviewer terminal evidence missing", http.StatusBadRequest)
		return
	}
	if l.intercept(w, request, r, title, provider, step) {
		return
	}
	arguments, _ := json.Marshal(input)
	message := map[string]any{"role": "assistant", "content": final}
	finish := "stop"
	if tool != "" {
		message["content"] = nil
		message["tool_calls"] = []any{map[string]any{"id": "call_e2e_" + strconv.Itoa(step), "type": "function",
			"function": map[string]any{"name": tool, "arguments": string(arguments)}}}
		finish = "tool_calls"
	}
	usage := map[string]any{"prompt_tokens": 120, "completion_tokens": 40, "total_tokens": 160}
	if !req.Stream {
		writeJSON(w, 200, map[string]any{"id": "chatcmpl_e2e", "object": "chat.completion", "created": 0,
			"model": req.Model, "choices": []any{map[string]any{"index": 0, "message": message, "finish_reason": finish}},
			"usage": usage})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(200)
	base := map[string]any{"id": "chatcmpl_e2e", "object": "chat.completion.chunk", "created": 0, "model": req.Model}
	chunk := func(delta map[string]any, reason any, withUsage bool) {
		payload := map[string]any{"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": reason}}}
		for k, v := range base {
			payload[k] = v
		}
		if withUsage {
			payload["usage"] = usage
		}
		b, _ := json.Marshal(payload)
		fmt.Fprintf(w, "data: %s\n\n", b)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
	if tool == "" {
		chunk(map[string]any{"role": "assistant", "content": final}, nil, false)
	} else {
		chunk(map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"index": 0,
			"id": "call_e2e_" + strconv.Itoa(step), "type": "function",
			"function": map[string]any{"name": tool, "arguments": string(arguments)}}}}, nil, false)
	}
	chunk(map[string]any{}, finish, true)
	fmt.Fprint(w, "data: [DONE]\n\n")
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

// flatten renders any JSON value as text, enough to find the prompt marker.
func flatten(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		out := ""
		for _, item := range t {
			out += flatten(item)
		}
		return out
	case map[string]any:
		out := ""
		for _, key := range []string{"text", "content", "input", "output"} {
			if value, ok := t[key]; ok {
				out += flatten(value)
			}
		}
		return out
	}
	return ""
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	body, _ := json.Marshal(payload)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
