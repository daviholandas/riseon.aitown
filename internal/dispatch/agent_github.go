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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The github_read tool of the agents (docs/v2/agent-github.md). An agent never gets a GitHub credential or a network
// route: its runner asks here, on a private Unix socket, with the id of the run. The dispatcher knows the repository
// of the run, so a call cannot name another one, and it reads with a token that can only read that repository.
const (
	githubReadTTL      = 15 * time.Minute // without news of the run
	githubReadTimeout  = 25 * time.Second
	githubReadCalls    = 400 // for each run
	githubReadAtOnce   = 4
	githubReadPage     = 50
	githubReadMaxPage  = 200
	githubReadLines    = 600
	githubReadText     = 48 << 10 // one body, diff or log
	githubReadComment  = 6 << 10
	githubReadLogBytes = 4 << 20
	githubReadDiffs    = 3 // pages of 100 files
)

var (
	githubRefPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_./+@-]{0,199}$`)
	actionsJobPath   = regexp.MustCompile(`^/[^/]+/[^/]+/actions/runs/([0-9]+)/job/([0-9]+)/?$`)
)

type githubReadRun struct {
	repo  string
	role  string
	until time.Time
	calls int
}

// githubReaders are the runs that may read now. It has its own lock: a call must not wait for the work of the board.
type githubReaders struct {
	mu   sync.Mutex
	runs map[string]*githubReadRun
	sem  chan struct{}
}

// allow lets a run read the repository of its item, and keeps it allowed while the dispatcher follows the run.
func (g *githubReaders) allow(runID, repo, role string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	for id, r := range g.runs {
		if now.After(r.until) {
			delete(g.runs, id)
		}
	}
	if g.runs == nil {
		g.runs = map[string]*githubReadRun{}
	}
	r := g.runs[runID]
	if r == nil || r.repo != repo {
		r = &githubReadRun{repo: repo}
		g.runs[runID] = r
	}
	r.role, r.until = role, now.Add(githubReadTTL)
}

func (g *githubReaders) forget(runID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.runs, runID)
}

func (g *githubReaders) take(runID string) (repo, role string, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r := g.runs[runID]
	if r == nil || time.Now().After(r.until) {
		return "", "", githubReadError{http.StatusForbidden, "this run has no GitHub repository to read"}
	}
	if r.calls >= githubReadCalls {
		return "", "", githubReadError{http.StatusTooManyRequests, fmt.Sprintf("this run already read GitHub %d times; go on with what you have", githubReadCalls)}
	}
	r.calls++
	return r.repo, r.role, nil
}

// githubReadError is an answer the agent can act on.
type githubReadError struct {
	status  int
	message string
}

func (e githubReadError) Error() string { return e.message }

func badRead(format string, args ...any) error {
	return githubReadError{http.StatusBadRequest, fmt.Sprintf(format, args...)}
}

type githubReadArgs struct {
	Action   string `json:"action"`
	Number   int64  `json:"number"`
	State    string `json:"state"`
	Ref      string `json:"ref"`
	Path     string `json:"path"`
	Page     int    `json:"page"`
	FromLine int    `json:"from_line"`
}

func (a *githubReadArgs) check() error {
	a.State, a.Ref, a.Path = strings.TrimSpace(a.State), strings.TrimSpace(a.Ref), strings.TrimSpace(a.Path)
	if a.State == "" {
		a.State = "open"
	}
	if !slices.Contains([]string{"open", "closed", "all"}, a.State) {
		return badRead("state must be open, closed or all")
	}
	if a.Ref != "" && (!githubRefPattern.MatchString(a.Ref) || strings.Contains(a.Ref, "..") || strings.Contains(a.Ref, "//")) {
		return badRead("ref must be a branch or a full commit SHA")
	}
	if len(a.Path) > 1000 || strings.ContainsAny(a.Path, "\x00\r\n") {
		return badRead("path is not valid")
	}
	if a.Page == 0 {
		a.Page = 1
	}
	if a.Page < 1 || a.Page > githubReadMaxPage {
		return badRead("page must be between 1 and %d", githubReadMaxPage)
	}
	if a.FromLine < 0 {
		return badRead("from_line must be 1 or more")
	}
	if slices.Contains([]string{"issue", "pull", "pull_diff", "workflow_run", "job_log"}, a.Action) && a.Number <= 0 {
		return badRead("action %s needs number", a.Action)
	}
	return nil
}

// AgentGitHubHandler serves the github_read tool on the private socket of the runners.
func (s *Service) AgentGitHubHandler() http.Handler {
	s.githubRead.sem = make(chan struct{}, githubReadAtOnce)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/github", func(w http.ResponseWriter, r *http.Request) {
		answer := func(status int, v any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write(compactJSON(v))
		}
		refuse := func(status int, message string) { answer(status, map[string]string{"error": message}) }
		var req struct {
			Run  string          `json:"run"`
			Args json.RawMessage `json:"args"`
		}
		body := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		if body.Decode(&req) != nil || !runIDPattern.MatchString(req.Run) {
			refuse(http.StatusBadRequest, "invalid request")
			return
		}
		var args githubReadArgs
		dec := json.NewDecoder(bytes.NewReader(req.Args))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&args); err != nil {
			refuse(http.StatusBadRequest, "invalid arguments; pass action and only the fields of the tool, with numbers as integers")
			return
		}
		if err := args.check(); err != nil {
			refuse(http.StatusBadRequest, err.Error())
			return
		}
		repo, role, err := s.githubRead.take(req.Run)
		if err == nil {
			ctx, cancel := context.WithTimeout(r.Context(), githubReadTimeout)
			defer cancel()
			select {
			case s.githubRead.sem <- struct{}{}:
				defer func() { <-s.githubRead.sem }()
			case <-ctx.Done():
				refuse(http.StatusTooManyRequests, "GitHub reads are busy; try again in a moment")
				return
			}
			var out any
			out, err = s.readGitHub(ctx, repo, role, args)
			slog.Info("agent read GitHub", "run_id", req.Run, "repo", repo, "action", args.Action, "ok", err == nil)
			if err == nil {
				answer(http.StatusOK, out)
				return
			}
			if ctx.Err() != nil && r.Context().Err() == nil {
				err = githubReadError{http.StatusGatewayTimeout, "GitHub took too long; try again or read less"}
			}
		}
		var known githubReadError
		var status statusError
		switch {
		case errors.As(err, &known):
			refuse(known.status, known.message)
		case errors.As(err, &status) && (status == http.StatusNotFound || status == http.StatusGone):
			refuse(http.StatusNotFound, "not found in the repository of this task, or already deleted by GitHub")
		case errors.As(err, &status) && (status == http.StatusForbidden || status == http.StatusUnprocessableEntity || status == http.StatusTooManyRequests):
			refuse(http.StatusBadGateway, fmt.Sprintf("GitHub refused this read (HTTP %d): the factory has no permission for it, or the limit of requests was reached", int(status)))
		default:
			slog.Warn("agent GitHub read failed", "run_id", req.Run, "repo", repo, "action", args.Action, "error", err)
			refuse(http.StatusBadGateway, "could not read GitHub now; try again in a moment")
		}
	})
	return mux
}

// compactJSON keeps <, > and & as they are: a diff is easier to read and has fewer tokens.
func compactJSON(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimSpace(b.Bytes())
}

// Each token can only read, and only one repository. Actions has its own, because an installation may not have that
// permission, and the other reads must go on without it.
func (g *GitHub) readToken(ctx context.Context, repo string, actions bool) (string, error) {
	if actions {
		return g.limitedToken(ctx, repo, "#agent-read-actions", map[string]string{"actions": "read"})
	}
	return g.limitedToken(ctx, repo, "#agent-read", map[string]string{"contents": "read", "issues": "read", "pull_requests": "read", "checks": "read"})
}

func (g *GitHub) readRepo(ctx context.Context, repo, suffix string, out any) error {
	token, err := g.readToken(ctx, repo, strings.HasPrefix(suffix, "/actions/"))
	if err != nil {
		return err
	}
	return g.request(ctx, "GET", "/repos/"+repo+suffix, token, nil, out)
}

// readPage reads one page of a list, and says whether there is another.
func readPage[T any](ctx context.Context, g *GitHub, repo, suffix string, page int) ([]T, bool, error) {
	sep := "?"
	if strings.Contains(suffix, "?") {
		sep = "&"
	}
	var list []T
	err := g.readRepo(ctx, repo, suffix+sep+"per_page="+strconv.Itoa(githubReadPage)+"&page="+strconv.Itoa(page), &list)
	return list, len(list) == githubReadPage, err
}

// githubText cleans what people and programs wrote: no secret, no terminal code, bounded.
func githubText(text string, maxBytes int) string {
	lines := githubLines(text)
	return sanitizeBoundedText(strings.Join(lines, "\n"), maxBytes)
}

const tabMark = "\uE000"

func githubLines(text string) []string {
	// First the whole text, for a secret of several lines; then each line, which keeps its place.
	lines := strings.Split(redactTraceSecrets(strings.ReplaceAll(text, "\r\n", "\n")), "\n")
	for i, line := range lines {
		// A tab is code in a diff. cleanOwnerText would make it a space, so it travels as a mark.
		line = strings.ReplaceAll(line, "\t", tabMark)
		indent := line[:len(line)-len(strings.TrimLeft(line, " "))]
		lines[i] = strings.ReplaceAll(indent+cleanOwnerText(line, len(line)+64), tabMark, "\t")
	}
	return lines
}

func sanitizeBoundedText(text string, maxBytes int) string {
	if len(text) <= maxBytes {
		return text
	}
	return strings.ToValidUTF8(text[:maxBytes], "") + "\n[… cut: the text is longer …]"
}

type textPart struct {
	FromLine   int    `json:"from_line"`
	ToLine     int    `json:"to_line"`
	TotalLines int    `json:"total_lines"`
	Text       string `json:"text"`
}

// linesFrom is one window of a long text, bounded in lines and in bytes. It always moves forward by one line at least.
func linesFrom(lines []string, from int) textPart {
	from = max(1, min(from, len(lines)))
	size, to := 0, from-1
	for to < len(lines) && to-from+1 < githubReadLines {
		size += len(lines[to]) + 1
		if size > githubReadText && to >= from {
			break
		}
		to++
	}
	return textPart{FromLine: from, ToLine: to, TotalLines: len(lines), Text: sanitizeBoundedText(strings.Join(lines[from-1:to], "\n"), githubReadText)}
}

// Who wrote a text, and how GitHub relates that person to the repository.
type githubAuthor struct {
	User        identity `json:"user"`
	Association string   `json:"author_association"`
}

func (a githubAuthor) String() string {
	if a.Association == "" || a.Association == "NONE" {
		return a.User.Login
	}
	return a.User.Login + " (" + strings.ToLower(a.Association) + ")"
}

type readIssue struct {
	githubAuthor
	Number      int        `json:"number"`
	Title       string     `json:"title"`
	Body        string     `json:"body"`
	State       string     `json:"state"`
	StateReason string     `json:"state_reason"`
	Labels      []label    `json:"labels"`
	PullRequest *struct{}  `json:"pull_request"`
	Comments    int        `json:"comments"`
	Created     time.Time  `json:"created_at"`
	Updated     time.Time  `json:"updated_at"`
	Closed      *time.Time `json:"closed_at"`
	// Only of a pull request.
	Draft     bool       `json:"draft"`
	MergedAt  *time.Time `json:"merged_at"`
	Mergeable *bool      `json:"mergeable"`
	MergeInfo string     `json:"mergeable_state"`
	Head      pullRef    `json:"head"`
	Base      pullRef    `json:"base"`
}

func (i readIssue) summary() map[string]any {
	out := map[string]any{"number": i.Number, "title": githubText(i.Title, 500), "state": i.State, "author": i.String(),
		"created_at": i.Created, "updated_at": i.Updated, "comments": i.Comments}
	var names []string
	for _, l := range i.Labels {
		names = append(names, githubText(l.Name, 100))
	}
	if len(names) > 0 {
		out["labels"] = names
	}
	if i.StateReason != "" {
		out["state_reason"] = i.StateReason
	}
	if i.Closed != nil {
		out["closed_at"] = i.Closed
	}
	if i.Head.Ref != "" {
		delete(out, "comments")
		out["draft"], out["head"], out["head_sha"], out["base"] = i.Draft, githubText(i.Head.Ref, 250), i.Head.SHA, githubText(i.Base.Ref, 250)
		if i.MergedAt != nil {
			out["merged_at"] = i.MergedAt
		}
	}
	return out
}

type readComment struct {
	githubAuthor
	Body      string     `json:"body"`
	State     string     `json:"state"`
	Path      string     `json:"path"`
	Line      int        `json:"line"`
	Created   *time.Time `json:"created_at"`
	Submitted *time.Time `json:"submitted_at"`
}

// readGitHub answers one call. A Reviewer does not see what the factory itself wrote on GitHub: each review has to be
// made without the opinion of the author or of the other Reviewer.
func (s *Service) readGitHub(ctx context.Context, repo, role string, a githubReadArgs) (any, error) {
	hidden := func(login string) bool { return role == "reviewer" && s.app(login) }
	comments := func(list []readComment) []map[string]any {
		out := []map[string]any{}
		for _, c := range list {
			if hidden(c.User.Login) || (c.Body == "" && c.State == "") {
				continue
			}
			item := map[string]any{"author": c.String(), "text": githubText(c.Body, githubReadComment)}
			if c.State != "" {
				item["state"] = strings.ToLower(c.State)
			}
			if c.Path != "" {
				item["path"], item["line"] = githubText(c.Path, 1000), c.Line
			}
			if c.Created != nil {
				item["at"] = c.Created
			} else if c.Submitted != nil {
				item["at"] = c.Submitted
			}
			out = append(out, item)
		}
		return out
	}
	more := func(out map[string]any, has bool) map[string]any {
		if has {
			out["next_page"] = a.Page + 1
		}
		return out
	}
	switch a.Action {
	case "issues", "pulls":
		list, has, err := readPage[readIssue](ctx, s.g, repo, "/"+a.Action+"?sort=updated&direction=desc&state="+a.State, a.Page)
		if err != nil {
			return nil, err
		}
		out := []map[string]any{}
		for _, i := range list {
			if a.Action == "issues" && i.PullRequest != nil {
				continue
			}
			out = append(out, i.summary())
		}
		return more(map[string]any{a.Action: out}, has), nil
	case "issue":
		var i readIssue
		if err := s.g.readRepo(ctx, repo, fmt.Sprintf("/issues/%d", a.Number), &i); err != nil {
			return nil, err
		}
		if i.PullRequest != nil {
			return nil, badRead("%d is a pull request; use the action pull", a.Number)
		}
		list, has, err := readPage[readComment](ctx, s.g, repo, fmt.Sprintf("/issues/%d/comments", a.Number), a.Page)
		if err != nil {
			return nil, err
		}
		out := i.summary()
		out["comments"] = comments(list)
		if a.Page == 1 {
			out["body"] = githubText(i.Body, githubReadText)
		}
		return more(out, has), nil
	case "pull":
		return s.readPull(ctx, repo, a, hidden, comments, more)
	case "pull_diff":
		files, all, err := s.pullFiles(ctx, repo, a.Number)
		if err != nil {
			return nil, err
		}
		var lines []string
		for _, f := range files {
			if a.Path != "" && f.Name != a.Path {
				continue
			}
			lines = append(lines, fmt.Sprintf("=== %s %s (+%d -%d)", f.Status, githubText(f.Name, 1000), f.Additions, f.Deletions))
			if f.Patch == "" {
				lines = append(lines, "[GitHub shows no text for this file: it is binary or too large]")
				continue
			}
			lines = append(lines, githubLines(f.Patch)...)
		}
		if len(lines) == 0 {
			return nil, githubReadError{http.StatusNotFound, "the pull request does not change that path; the action pull lists its files"}
		}
		return struct {
			textPart
			AllFiles bool `json:"all_files"`
		}{linesFrom(lines, a.FromLine), all}, nil
	case "commits":
		query := url.Values{}
		if a.Ref != "" {
			query.Set("sha", a.Ref)
		}
		if a.Path != "" {
			query.Set("path", a.Path)
		}
		list, has, err := readPage[struct {
			SHA    string `json:"sha"`
			Commit struct {
				Message string `json:"message"`
				Author  struct {
					Name string    `json:"name"`
					Date time.Time `json:"date"`
				} `json:"author"`
			} `json:"commit"`
		}](ctx, s.g, repo, "/commits?"+query.Encode(), a.Page)
		if err != nil {
			return nil, err
		}
		out := []map[string]any{}
		for _, c := range list {
			out = append(out, map[string]any{"sha": c.SHA, "author": githubText(c.Commit.Author.Name, 200), "at": c.Commit.Author.Date, "message": githubText(c.Commit.Message, 1000)})
		}
		return more(map[string]any{"commits": out}, has), nil
	case "checks":
		ref := a.Ref
		if ref == "" {
			var err error
			if ref, err = s.g.defaultBranch(ctx, repo); err != nil {
				return nil, err
			}
		}
		checks, has, err := s.readChecks(ctx, repo, ref, a.Page)
		if err != nil {
			return nil, err
		}
		return more(map[string]any{"ref": ref, "checks": checks}, has), nil
	case "workflow_runs":
		query := "/actions/runs?per_page=" + strconv.Itoa(githubReadPage) + "&page=" + strconv.Itoa(a.Page)
		if a.Ref != "" {
			query += "&branch=" + url.QueryEscape(a.Ref)
		}
		var list struct {
			Runs []workflowRun `json:"workflow_runs"`
		}
		if err := s.g.readRepo(ctx, repo, query, &list); err != nil {
			return nil, err
		}
		out := []map[string]any{}
		for _, r := range list.Runs {
			out = append(out, r.summary())
		}
		return more(map[string]any{"workflow_runs": out}, len(list.Runs) == githubReadPage), nil
	case "workflow_run":
		var r workflowRun
		if err := s.g.readRepo(ctx, repo, fmt.Sprintf("/actions/runs/%d", a.Number), &r); err != nil {
			return nil, err
		}
		var list struct {
			Jobs []struct {
				ID         int64  `json:"id"`
				Name       string `json:"name"`
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
				Steps      []struct {
					Name       string `json:"name"`
					Conclusion string `json:"conclusion"`
				} `json:"steps"`
			} `json:"jobs"`
		}
		if err := s.g.readRepo(ctx, repo, fmt.Sprintf("/actions/runs/%d/jobs?filter=latest&per_page=%d&page=%d", a.Number, githubReadPage, a.Page), &list); err != nil {
			return nil, err
		}
		jobs := []map[string]any{}
		for _, j := range list.Jobs {
			job := map[string]any{"job_id": j.ID, "name": githubText(j.Name, 300), "status": j.Status, "conclusion": j.Conclusion}
			var failed []string
			for _, step := range j.Steps {
				if step.Conclusion == "failure" || step.Conclusion == "timed_out" {
					failed = append(failed, githubText(step.Name, 300))
				}
			}
			if len(failed) > 0 {
				job["failed_steps"] = failed
			}
			jobs = append(jobs, job)
		}
		out := r.summary()
		out["jobs"] = jobs
		return more(out, len(list.Jobs) == githubReadPage), nil
	case "job_log":
		token, err := s.g.readToken(ctx, repo, true)
		if err != nil {
			return nil, err
		}
		log, err := s.g.jobLog(ctx, repo, token, a.Number, githubReadLogBytes)
		if err != nil {
			return nil, err
		}
		lines := githubLines(strings.TrimRight(logTimestampRE.ReplaceAllString(log, ""), "\n"))
		from := a.FromLine
		if from == 0 {
			// The end of the step that failed: after the last error there is only the cleanup of the job.
			end := len(lines)
			for i := len(lines) - 1; i >= 0; i-- {
				if strings.HasPrefix(lines[i], "##[error]") {
					end = i + 1
					break
				}
			}
			size := 0
			for from = end; from > 1 && end-from+1 < githubReadLines; from-- {
				if size += len(lines[from-2]) + 1; size > githubReadText*3/4 {
					break
				}
			}
		}
		return linesFrom(lines, from), nil
	}
	return nil, badRead("unknown action; see the actions in the description of the tool")
}

type workflowRun struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	Title      string    `json:"display_title"`
	Event      string    `json:"event"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	Branch     string    `json:"head_branch"`
	SHA        string    `json:"head_sha"`
	Path       string    `json:"path"`
	Attempt    int       `json:"run_attempt"`
	Created    time.Time `json:"created_at"`
}

func (r workflowRun) summary() map[string]any {
	return map[string]any{"run_id": r.ID, "workflow": githubText(r.Name, 300), "file": githubText(r.Path, 300), "title": githubText(r.Title, 300),
		"event": r.Event, "status": r.Status, "conclusion": r.Conclusion, "branch": githubText(r.Branch, 250), "sha": r.SHA, "attempt": r.Attempt, "created_at": r.Created}
}

type pullFile struct {
	Name      string `json:"filename"`
	Status    string `json:"status"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Patch     string `json:"patch"`
}

// pullFiles also says whether the list is complete.
func (s *Service) pullFiles(ctx context.Context, repo string, number int64) ([]pullFile, bool, error) {
	var files []pullFile
	for page := 1; page <= githubReadDiffs; page++ {
		var batch []pullFile
		if err := s.g.readRepo(ctx, repo, fmt.Sprintf("/pulls/%d/files?per_page=100&page=%d", number, page), &batch); err != nil {
			return nil, false, err
		}
		files = append(files, batch...)
		if len(batch) < 100 {
			return files, true, nil
		}
	}
	return files, false, nil
}

func (s *Service) readChecks(ctx context.Context, repo, ref string, page int) ([]map[string]any, bool, error) {
	var list struct {
		Checks []check `json:"check_runs"`
	}
	err := s.g.readRepo(ctx, repo, "/commits/"+url.PathEscape(ref)+"/check-runs?filter=latest&per_page="+strconv.Itoa(githubReadPage)+"&page="+strconv.Itoa(page), &list)
	if err != nil {
		return nil, false, err
	}
	out := []map[string]any{}
	for _, c := range list.Checks {
		item := map[string]any{"name": githubText(c.Name, 300), "status": c.Status, "conclusion": c.Conclusion, "app": c.App.Slug}
		if u, err := url.Parse(safeCheckURL(c.HTMLURL, repo)); err == nil {
			if m := actionsJobPath.FindStringSubmatch(u.Path); m != nil {
				run, _ := strconv.ParseInt(m[1], 10, 64)
				job, _ := strconv.ParseInt(m[2], 10, 64)
				item["run_id"], item["job_id"] = run, job
			}
		}
		out = append(out, item)
	}
	return out, len(list.Checks) == githubReadPage, nil
}

func (s *Service) readPull(ctx context.Context, repo string, a githubReadArgs, hidden func(string) bool,
	comments func([]readComment) []map[string]any, more func(map[string]any, bool) map[string]any) (any, error) {
	path := fmt.Sprintf("/pulls/%d", a.Number)
	var p readIssue
	if err := s.g.readRepo(ctx, repo, path, &p); err != nil {
		return nil, err
	}
	talk, moreTalk, err := readPage[readComment](ctx, s.g, repo, fmt.Sprintf("/issues/%d/comments", a.Number), a.Page)
	if err != nil {
		return nil, err
	}
	reviews, moreReviews, err := readPage[readComment](ctx, s.g, repo, path+"/reviews", a.Page)
	if err != nil {
		return nil, err
	}
	inline, moreInline, err := readPage[readComment](ctx, s.g, repo, path+"/comments", a.Page)
	if err != nil {
		return nil, err
	}
	out := p.summary()
	out["comments"], out["reviews"], out["code_comments"] = comments(talk), comments(reviews), comments(inline)
	if a.Page > 1 {
		return more(out, moreTalk || moreReviews || moreInline), nil
	}
	if !hidden(p.User.Login) {
		out["body"] = githubText(p.Body, githubReadText)
	}
	out["mergeable"], out["mergeable_state"] = p.Mergeable, p.MergeInfo
	files, all, err := s.pullFiles(ctx, repo, a.Number)
	if err != nil {
		return nil, err
	}
	list := []string{}
	for _, f := range files {
		list = append(list, fmt.Sprintf("%s %s (+%d -%d)", f.Status, githubText(f.Name, 1000), f.Additions, f.Deletions))
	}
	out["files"], out["all_files"] = list, all
	if shaPattern.MatchString(p.Head.SHA) {
		checks, _, err := s.readChecks(ctx, repo, p.Head.SHA, 1)
		if err != nil {
			return nil, err
		}
		out["checks"] = checks
	}
	return more(out, moreTalk || moreReviews || moreInline), nil
}

// jobLog downloads the log of one GitHub Actions job: the end of it, when it is longer than limit. The redirect is
// followed by hand, without the token and only to the log storage of GitHub.
func (g *GitHub) jobLog(ctx context.Context, repo, token string, jobID int64, limit int) (string, error) {
	client := *g.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.base+"/repos/"+repo+"/actions/jobs/"+strconv.FormatInt(jobID, 10)+"/logs", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	if resp.StatusCode == http.StatusFound {
		location := resp.Header.Get("Location")
		resp.Body.Close()
		target, err := url.Parse(location)
		if err != nil || target.Scheme != "https" || target.User != nil || target.Port() != "" || target.Fragment != "" || !validActionsLogHost(target.Hostname()) {
			return "", errors.New("unexpected log address")
		}
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
		if err != nil {
			return "", err
		}
		resp, err = client.Do(req)
		if err != nil {
			return "", err
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", statusError(resp.StatusCode)
	}
	const readLimit = 8 << 20
	b, err := io.ReadAll(io.LimitReader(resp.Body, readLimit+1))
	if err != nil {
		return "", err
	}
	if len(b) > readLimit {
		// Discard a partial final line so truncation cannot split a secret.
		b = b[:readLimit]
		b = b[:bytes.LastIndexByte(b, '\n')+1]
	}
	if len(b) > limit {
		// Keep the end of the bounded log, where failed job output normally appears, while discarding a partial first
		// line before redaction.
		b = b[len(b)-limit:]
		if i := bytes.IndexByte(b, '\n'); i >= 0 {
			b = b[i+1:]
		} else {
			b = nil
		}
	}
	return string(b), nil
}
