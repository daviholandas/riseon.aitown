package dispatch

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const testReadRun = "abcdefghijklmnopqrstuvwxyz"

// readAs asks as the runner of a run and returns the status and the answer.
func readAs(t *testing.T, h http.Handler, run, args string) (int, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/github", strings.NewReader(fmt.Sprintf(`{"run":%q,"args":%s}`, run, args))))
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("answer is not JSON: %q", w.Body)
	}
	return w.Code, out
}

func TestAgentReadsOnlyTheRepositoryOfItsRun(t *testing.T) {
	f := newFixture(t)
	var paths []string
	intercept(f, func(req *http.Request) *http.Response {
		paths = append(paths, req.Method+" "+req.URL.RequestURI())
		return testResponse(200, []any{
			map[string]any{"number": 3, "title": "Slow \x1b[31mpage\x1b[0m", "state": "open", "user": map[string]any{"login": "someone"}, "author_association": "MEMBER", "labels": []any{map[string]any{"name": "bug"}}},
			map[string]any{"number": 4, "title": "A pull request", "pull_request": map[string]any{}},
		}, "")
	})
	h := f.s.AgentGitHubHandler()
	if code, out := readAs(t, h, testReadRun, `{"action":"issues"}`); code != http.StatusForbidden {
		t.Fatalf("a run nobody knows read GitHub: %d %v", code, out)
	}
	f.s.githubRead.allow(testReadRun, testRepo, "engineer")
	code, out := readAs(t, h, testReadRun, `{"action":"issues"}`)
	list, _ := out["issues"].([]any)
	if code != 200 || len(list) != 1 {
		t.Fatalf("issues: %d %v", code, out)
	}
	if first := list[0].(map[string]any); first["title"] != "Slow page" || first["author"] != "someone (member)" {
		t.Fatalf("issue: %v", first)
	}
	if want := "GET /repos/" + testRepo + "/issues?sort=updated&direction=desc&state=open&per_page=50&page=1"; len(paths) != 1 || paths[0] != want {
		t.Fatalf("asked %q, want %q", paths, want)
	}
	// Nothing in the arguments names a repository, leaves it or is passed on unchecked.
	for _, args := range []string{`{"action":"issues","repo":"octo-org/other"}`, `{"action":"checks","ref":"../../other/commits/main"}`, `{"action":"checks","ref":"main?x=1"}`,
		`{"action":"issue"}`, `{"action":"issue","number":-1}`, `{"action":"issue","number":"1/../2"}`, `{"action":"issues","state":"open&x=1"}`, `{"action":"issues","page":9999}`, `{"action":"merge","number":1}`} {
		if code, out := readAs(t, h, testReadRun, args); code != http.StatusBadRequest || out["error"] == "" {
			t.Errorf("%s: %d %v", args, code, out)
		}
	}
	if len(paths) != 1 {
		t.Fatalf("a refused call reached GitHub: %q", paths)
	}
	// The end of the run ends the access.
	f.s.removeCheckoutDirs(card{repo: testRepo}, testReadRun)
	if code, _ := readAs(t, h, testReadRun, `{"action":"issues"}`); code != http.StatusForbidden {
		t.Fatalf("a finished run still reads GitHub: %d", code)
	}
	f.s.githubRead.allow(testReadRun, testRepo, "engineer")
	f.s.githubRead.runs[testReadRun].until = time.Now().Add(-time.Second)
	if code, _ := readAs(t, h, testReadRun, `{"action":"issues"}`); code != http.StatusForbidden {
		t.Fatalf("a forgotten run still reads GitHub: %d", code)
	}
	f.s.githubRead.allow(testReadRun, testRepo, "engineer")
	f.s.githubRead.runs[testReadRun].calls = githubReadCalls
	if code, _ := readAs(t, h, testReadRun, `{"action":"issues"}`); code != http.StatusTooManyRequests {
		t.Fatalf("the limit of reads of a run was not applied: %d", code)
	}
}

// While the dispatcher follows a run, the run may read; the step that starts it gives the access.
func TestRunOfTheFlowMayReadGitHub(t *testing.T) {
	f := newFixture(t)
	f.until(t, func() bool { return len(f.worker.req) > 0 })
	run := f.worker.req[0]
	repo, role, err := f.s.githubRead.take(run.ID)
	if err != nil || repo != testRepo || role != run.Role {
		t.Fatalf("run %+v: %s %s %v", run, repo, role, err)
	}
	if !strings.Contains(run.Prompt, "github_read") {
		t.Fatal("the prompt does not say that the agent can read GitHub")
	}
}

func readPullServer(req *http.Request) *http.Response {
	bot, person := map[string]any{"login": testBot}, map[string]any{"login": "someone"}
	secret := "ghp_" + strings.Repeat("a1B2", 9)
	switch path := strings.TrimPrefix(req.URL.Path, "/repos/"+testRepo); path {
	case "/pulls/9":
		return testResponse(200, map[string]any{"number": 9, "title": "Update", "state": "open", "user": bot, "body": "Author summary",
			"head": map[string]any{"ref": "factory/issue-12", "sha": strings.Repeat("a", 40)}, "base": map[string]any{"ref": "main"}, "mergeable": true, "mergeable_state": "clean"}, "")
	case "/issues/9/comments":
		return testResponse(200, []any{map[string]any{"user": bot, "body": "Factory note"}, map[string]any{"user": person, "body": "token " + secret}}, "")
	case "/pulls/9/reviews":
		return testResponse(200, []any{map[string]any{"user": bot, "state": "APPROVED", "body": "First opinion"}}, "")
	case "/pulls/9/comments":
		return testResponse(200, []any{map[string]any{"user": person, "body": "Why?", "path": "a.go", "line": 2}}, "")
	case "/pulls/9/files":
		return testResponse(200, []any{map[string]any{"filename": "a.go", "status": "modified", "additions": 1, "deletions": 1, "patch": "@@ -1 +1 @@\n-old <b>\n+\tnew <b>"},
			map[string]any{"filename": "logo.png", "status": "added"}}, "")
	case "/commits/" + strings.Repeat("a", 40) + "/check-runs":
		return testResponse(200, map[string]any{"check_runs": []any{map[string]any{"name": "verify", "status": "completed", "conclusion": "failure", "app": map[string]any{"slug": "github-actions"},
			"html_url": "https://github.com/" + testRepo + "/actions/runs/123/job/456"}}}, "")
	}
	return testResponse(404, nil, "")
}

func TestAgentReadsAPullRequest(t *testing.T) {
	f := newFixture(t)
	intercept(f, readPullServer)
	h := f.s.AgentGitHubHandler()
	f.s.githubRead.allow(testReadRun, testRepo, "engineer")
	code, out := readAs(t, h, testReadRun, `{"action":"pull","number":9}`)
	text, _ := json.Marshal(out)
	if code != 200 || out["body"] != "Author summary" || !strings.Contains(string(text), "First opinion") || !strings.Contains(string(text), "modified a.go (+1 -1)") {
		t.Fatalf("pull: %d %s", code, text)
	}
	if strings.Contains(string(text), "ghp_") {
		t.Fatalf("a secret in a comment reached the agent: %s", text)
	}
	if c := out["checks"].([]any)[0].(map[string]any); c["run_id"] != 123.0 || c["job_id"] != 456.0 || c["conclusion"] != "failure" {
		t.Fatalf("check: %v", c)
	}
	code, out = readAs(t, h, testReadRun, `{"action":"pull_diff","number":9,"path":"a.go"}`)
	if code != 200 || out["text"] != "=== modified a.go (+1 -1)\n@@ -1 +1 @@\n-old <b>\n+\tnew <b>" || out["all_files"] != true {
		t.Fatalf("diff: %d %q", code, out)
	}
	if code, _ = readAs(t, h, testReadRun, `{"action":"pull","number":10}`); code != http.StatusNotFound {
		t.Fatalf("a pull request that does not exist: %d", code)
	}
	// A Reviewer gives an opinion of its own: it does not read the author's summary or the other review.
	f.s.githubRead.allow(testReadRun, testRepo, "reviewer")
	_, out = readAs(t, h, testReadRun, `{"action":"pull","number":9}`)
	text, _ = json.Marshal(out)
	for _, hidden := range []string{"Author summary", "First opinion", "Factory note"} {
		if strings.Contains(string(text), hidden) {
			t.Errorf("the Reviewer reads %q: %s", hidden, text)
		}
	}
	if !strings.Contains(string(text), "Why?") {
		t.Errorf("the Reviewer must read what people wrote: %s", text)
	}
}

func TestAgentReadsWorkflowsAndLogs(t *testing.T) {
	f := newFixture(t)
	var log strings.Builder
	for i := 1; i <= 2000; i++ {
		fmt.Fprintf(&log, "2027-01-02T03:04:05.0000000Z line %d\n", i)
		if i == 1500 {
			log.WriteString("2027-01-02T03:04:05.0000000Z ##[error]Process completed with exit code 1.\n")
		}
	}
	intercept(f, func(req *http.Request) *http.Response {
		switch strings.TrimPrefix(req.URL.Path, "/repos/"+testRepo) {
		case "/actions/runs":
			if req.URL.Query().Get("branch") != "release/1.x" {
				t.Errorf("branch: %s", req.URL.RawQuery)
			}
			return testResponse(200, map[string]any{"workflow_runs": []any{map[string]any{"id": 123, "name": "CI", "conclusion": "failure"}}}, "")
		case "/actions/runs/123":
			return testResponse(200, map[string]any{"id": 123, "name": "CI", "conclusion": "failure"}, "")
		case "/actions/runs/123/jobs":
			return testResponse(200, map[string]any{"jobs": []any{map[string]any{"id": 456, "name": "verify", "conclusion": "failure", "steps": []any{map[string]any{"name": "Build", "conclusion": "failure"}}}}}, "")
		case "/actions/jobs/456/logs":
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(log.String()))}
		case "/actions/jobs/457/logs":
			return testResponse(403, nil, "")
		}
		return testResponse(404, nil, "")
	})
	h := f.s.AgentGitHubHandler()
	f.s.githubRead.allow(testReadRun, testRepo, "lead")
	if code, out := readAs(t, h, testReadRun, `{"action":"workflow_runs","ref":"release/1.x"}`); code != 200 || !strings.Contains(fmt.Sprint(out), "CI") {
		t.Fatalf("runs: %d %v", code, out)
	}
	if code, out := readAs(t, h, testReadRun, `{"action":"workflow_run","number":123}`); code != 200 || !strings.Contains(fmt.Sprint(out), "failed_steps:[Build]") {
		t.Fatalf("run: %d %v", code, out)
	}
	code, out := readAs(t, h, testReadRun, `{"action":"job_log","number":456}`)
	text, _ := out["text"].(string)
	if code != 200 || !strings.HasPrefix(text, "line ") || !strings.Contains(text, "line 1500\n##[error]Process completed") || out["total_lines"] != 2001.0 {
		t.Fatalf("log: %d %v %.200s", code, out["from_line"], text)
	}
	if _, out = readAs(t, h, testReadRun, `{"action":"job_log","number":456,"from_line":1}`); !strings.HasPrefix(out["text"].(string), "line 1\nline 2\n") || out["to_line"] != float64(githubReadLines) {
		t.Fatalf("start of the log: %v", out["to_line"])
	}
	if code, out = readAs(t, h, testReadRun, `{"action":"job_log","number":457}`); code != http.StatusBadGateway || !strings.Contains(fmt.Sprint(out["error"]), "no permission") {
		t.Fatalf("a refused log: %d %v", code, out)
	}
}

// The token of a read can change nothing, and Actions has its own because an installation may not allow it.
func TestAgentReadTokensCannotWrite(t *testing.T) {
	var asked []map[string]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Permissions  map[string]string `json:"permissions"`
			Repositories []string          `json:"repositories"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Repositories) != 1 || body.Repositories[0] != "example" {
			t.Errorf("repositories: %v", body.Repositories)
		}
		asked = append(asked, body.Permissions)
		reply(w, 201, installationToken{Value: "t", Expires: time.Now().Add(time.Hour)})
	}))
	defer server.Close()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	g := &GitHub{base: server.URL, client: server.Client(), key: key, appID: "1", installation: "2", tokens: map[string]installationToken{}}
	for _, actions := range []bool{false, true, false} {
		if _, err := g.readToken(context.Background(), "octo-org/example", actions); err != nil {
			t.Fatal(err)
		}
	}
	want := []map[string]string{{"contents": "read", "issues": "read", "pull_requests": "read", "checks": "read"}, {"actions": "read"}}
	if len(asked) != len(want) || !maps.Equal(asked[0], want[0]) || !maps.Equal(asked[1], want[1]) {
		t.Fatalf("asked %v, want %v", asked, want)
	}
}

func TestLinesFromAlwaysMovesForward(t *testing.T) {
	lines := []string{strings.Repeat("x", githubReadText+10), "two", "three"}
	part := linesFrom(lines, 0)
	if part.FromLine != 1 || part.ToLine != 1 || len(part.Text) > githubReadText+100 {
		t.Fatalf("first: %d-%d %d bytes", part.FromLine, part.ToLine, len(part.Text))
	}
	if part = linesFrom(lines, part.ToLine+1); part.Text != "two\nthree" || part.ToLine != 3 || part.TotalLines != 3 {
		t.Fatalf("next: %+v", part)
	}
	if part = linesFrom(lines, 99); part.Text != "three" {
		t.Fatalf("past the end: %+v", part)
	}
}
