//go:build e2e

// The flow with the agent runtime configured. Each row of the "When to change" table (docs/v2/dispatcher.md) runs
// here against the real dispatcher, git and the fake GitHub. The runtime is a fake with the API of
// docs/v2/agent-runtime.md that writes into the checkout of a run, as an agent would through its sandbox.
package dispatch

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// agentStep is what one run does. The zero step of an Engineer writes a file and delivers.
type agentStep struct {
	failure, stop string
	retryIn       time.Duration
	files         map[string]string
	question      string
	// waits keeps the run going until a message arrives, which it then writes to src/guided.txt.
	waits bool
}

type agentRun struct {
	ID, Role, CLI, Model, Prompt string
}

// A task in parts: how the dispatcher names the part of a run and shows a Lead turn what was delivered.
const (
	threeParts    = "Receipt in three parts"
	leadTurnStart = "You are the Lead of an authorized task that is divided into parts."
)

var (
	partOfRun     = regexp.MustCompile(`\nYour part: ([a-z0-9-]+) — `)
	deliveredPart = regexp.MustCompile(`(?m)^- ([a-z0-9-]+): delivered,`)
)

// threePartPlan is a plan of two parts at once and one that waits for both.
func threePartPlan() map[string]any {
	part := func(id string, deps ...string) map[string]any {
		return map[string]any{"id": id, "title": "Part " + id, "task": "Write src/" + id + ".txt.",
			"files": []string{"src/" + id + ".txt"}, "acceptance": []string{"The file exists."},
			"depends_on": append([]string{}, deps...), "agent": nil, "token_budget": 10000}
	}
	return map[string]any{"contract": "Each part writes its own file.", "parts": []any{part("a"), part("b"), part("c", "a", "b")}}
}

// leadAnswer is the specification, with a plan for the task in parts, or the decisions of a Lead turn.
func leadAnswer(prompt string) string {
	var out map[string]any
	if strings.HasPrefix(prompt, leadTurnStart) {
		actions := []any{}
		for _, m := range deliveredPart.FindAllStringSubmatch(prompt, -1) {
			actions = append(actions, map[string]any{"action": "accept", "part": m[1]})
		}
		out = map[string]any{"role": "architect-lead", "summary": "Decided", "actions": actions}
	} else {
		out = map[string]any{"role": "architect-lead", "summary": "Spec ready", "spec_path": "specs/spec.md",
			"spec_markdown": "Plan the change", "acceptance_criteria": []string{"Exercise the behavior"},
			"owner_questions": []string{}, "sensitive": false, "sensitive_reasons": []string{}}
		if strings.Contains(prompt, threeParts) {
			out["plan"] = threePartPlan()
		}
	}
	body, err := json.Marshal(out)
	if err != nil {
		panic(err)
	}
	return string(body)
}

type fakeRuntime struct {
	workspaces string

	mu      sync.Mutex
	plan    map[string][]agentStep
	runs    []agentRun
	results map[string]map[string]any
	waiting map[string]bool
	// messages holds what each run received, all of it read.
	messages map[string][]map[string]any
}

var runtimeFake *fakeRuntime

func startRuntime(socket string) error {
	if err := os.Remove(socket); err != nil && !os.IsNotExist(err) {
		return err
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	runtimeFake = &fakeRuntime{workspaces: env("E2E_WORKSPACES", "/workspaces"), plan: map[string][]agentStep{}, results: map[string]map[string]any{},
		waiting: map[string]bool{}, messages: map[string][]map[string]any{}}
	go func() { _ = http.Serve(ln, runtimeFake) }()
	return nil
}

func (f *fakeRuntime) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.URL.Path == "/healthz":
		w.WriteHeader(200)
	case r.URL.Path == "/clis":
		list := []map[string]any{}
		for _, cli := range []string{"claude", "codex", "omp", "agy"} {
			list = append(list, map[string]any{"cli": cli, "version": "1.0.0", "available": true, "signed_in": true,
				"check_ok": true, "running": 0, "max_runs": 2, "models": []any{}})
		}
		writeJSON(w, 200, map[string]any{"clis": list})
	case r.Method == "POST" && r.URL.Path == "/runs":
		var run agentRun
		if json.NewDecoder(r.Body).Decode(&run) != nil || run.ID == "" {
			w.WriteHeader(400)
			return
		}
		result, err := f.run(run)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fake runtime:", err)
			w.WriteHeader(500)
			return
		}
		writeJSON(w, 202, result)
	case strings.HasSuffix(r.URL.Path, "/messages"):
		f.message(w, r, strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/runs/"), "/messages"))
	default:
		result, ok := f.results[strings.TrimPrefix(r.URL.Path, "/runs/")]
		if !ok {
			w.WriteHeader(404)
			return
		}
		writeJSON(w, 200, result)
	}
}

func (f *fakeRuntime) run(run agentRun) (map[string]any, error) {
	f.runs = append(f.runs, run)
	var step agentStep
	if queue := f.plan[run.CLI]; len(queue) > 0 {
		step, f.plan[run.CLI] = queue[0], queue[1:]
	}
	result := map[string]any{"cli": run.CLI, "state": "succeeded", "model": run.Model, "usage_known": true,
		"input_tokens": 300, "output_tokens": 50}
	files := step.files
	switch run.Role {
	case "lead":
		result["summary"] = leadAnswer(run.Prompt)
	case "reviewer":
		result["summary"] = `{"role":"reviewer","summary":"Reviewed the exact head","approved":true,"findings":[]}`
	default:
		result["summary"] = `{"role":"engineer","summary":"Implemented the change","tests_run":[{"command":"sh tests/run.sh","passed":true,"details":""}],"risks":[],"blocked":false,"blocked_reason":null}`
		if step.question != "" {
			result["summary"] = fmt.Sprintf(`{"role":"engineer","summary":"Waiting","tests_run":[],"risks":[],"blocked":true,"blocked_reason":%q}`, step.question)
		}
		if m := partOfRun.FindStringSubmatch(run.Prompt); m != nil && files == nil && step.failure == "" {
			files = map[string]string{"src/" + m[1] + ".txt": m[1] + "\n"}
		}
		if files == nil && step.failure == "" {
			files = map[string]string{fmt.Sprintf("src/work-%d.txt", len(f.runs)): "work\n"}
		}
	}
	for name, body := range files {
		full := filepath.Join(f.workspaces, run.ID, "repo", name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			return nil, err
		}
	}
	if step.failure != "" {
		result["state"], result["summary"] = "failed", ""
		result["failure_kind"], result["stop_reason"] = step.failure, step.stop
		if step.retryIn > 0 {
			result["retry_at"] = time.Now().Add(step.retryIn).Unix()
		}
	}
	if step.waits {
		result["state"], f.waiting[run.ID] = "running", true
	}
	f.results[run.ID] = result
	return result, nil
}

// message serves /runs/{id}/messages. The caller holds f.mu.
func (f *fakeRuntime) message(w http.ResponseWriter, r *http.Request, id string) {
	if f.results[id] == nil {
		w.WriteHeader(404)
		return
	}
	if r.Method == "GET" {
		writeJSON(w, 200, map[string]any{"messages": append([]map[string]any{}, f.messages[id]...)})
		return
	}
	var m struct{ ID, From, Text string }
	if json.NewDecoder(r.Body).Decode(&m) != nil || m.ID == "" || m.From != "owner" {
		w.WriteHeader(400)
		return
	}
	if f.waiting[id] {
		name := filepath.Join(f.workspaces, id, "repo", "src", "guided.txt")
		if os.MkdirAll(filepath.Dir(name), 0o755) != nil || os.WriteFile(name, []byte(m.Text+"\n"), 0o644) != nil {
			w.WriteHeader(500)
			return
		}
		delete(f.waiting, id)
		f.results[id]["state"] = "succeeded"
	}
	sent := map[string]any{"id": m.ID, "state": "delivered"}
	f.messages[id] = append(f.messages[id], sent)
	writeJSON(w, 202, sent)
}

func (f *fakeRuntime) script(cli string, steps ...agentStep) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.plan[cli] = steps
}

func (f *fakeRuntime) since(n int, role string) []agentRun {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []agentRun
	for _, run := range f.runs[n:] {
		if run.Role == role {
			out = append(out, run)
		}
	}
	return out
}

// before counts the runs of a role from n to the first run of another.
func (f *fakeRuntime) before(n int, end, role string) (count int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, run := range f.runs[n:] {
		if run.Role == end {
			break
		}
		if run.Role == role {
			count++
		}
	}
	return count
}

func (f *fakeRuntime) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.runs)
}

func clis(runs []agentRun) []string {
	out := []string{}
	for _, run := range runs {
		out = append(out, run.CLI)
	}
	return out
}

// agentBug files a bug, moves it to development, which needs no approval, and closes it when the scenario ends.
func agentBug(t *testing.T, title string) (number, firstRun int) {
	t.Helper()
	if runtimeFake == nil {
		t.Skip("the agent runtime phase runs with E2E_AGENTS=1")
	}
	first := runtimeFake.count()
	n := api.create(t, "bug", title, "The receipt shows the wrong total.\n")
	t.Cleanup(func() {
		api.json(t, "POST", api.itemPath(n)+"/close", map[string]any{"outcome": "cancelled"}, 200)
		awaitAgents(t, n, "the item to close", func(item map[string]any) bool { return item["closed"] != nil })
	})
	api.move(t, n, "backlog", "ready")
	return n, first
}

func awaitAgents(t *testing.T, n int, what string, accept func(map[string]any) bool) map[string]any {
	t.Helper()
	var last map[string]any
	for deadline := time.Now().Add(3 * time.Minute); time.Now().Before(deadline); time.Sleep(time.Second) {
		if last = api.item(t, n); accept(last) {
			return last
		}
	}
	t.Fatalf("issue %d timed out waiting for %s: %v", n, what, last)
	return nil
}

func atStage(stage string) func(map[string]any) bool {
	return func(item map[string]any) bool { return str(item, "stage") == stage }
}

func isBlocked(item map[string]any) bool { return item["blocked"] == true }

func itemRuns(t *testing.T, n int) []map[string]any {
	t.Helper()
	raw, _ := api.detail(t, n)["runs"].([]any)
	out := []map[string]any{}
	for _, run := range raw {
		out = append(out, run.(map[string]any))
	}
	return out
}

func branchName(n int) string { return fmt.Sprintf("factory/%d", n) }

// Quota, login or provider: change at once. The next agent continues the saved work.
func TestAgentRuntimeQuotaChangesAtOnce(t *testing.T) {
	if runtimeFake != nil {
		runtimeFake.script("claude", agentStep{failure: "quota", retryIn: 3 * time.Second, files: map[string]string{"src/half.txt": "started\n"}})
	}
	n, first := agentBug(t, "Quota in the middle of a fix")
	awaitAgents(t, n, "the pull request", atStage("review"))
	if got := clis(runtimeFake.since(first, "engineer")); !slices.Equal(got, []string{"claude", "codex"}) {
		t.Fatalf("engineer runs: %v", got)
	}
	if branchFile(t, branchName(n), "src/half.txt") != "started\n" {
		t.Fatal("the saved work did not reach the pull request")
	}
	runs := itemRuns(t, n)
	if str(runs[0], "failure_kind") != "quota" || str(runs[0], "next_step") != "change" || runs[0]["work_saved"] != true ||
		!strings.Contains(str(runs[1], "took_over_from"), "Claude Code") {
		t.Fatalf("runs: %v", runs)
	}
	gh.setCheck(branchHead(t, branchName(n)), "build", "github-actions", "completed", "success")
	awaitAgents(t, n, "the review", atStage("pull-request"))
	if got := clis(runtimeFake.since(first, "reviewer")); !slices.Equal(got, []string{"agy"}) {
		t.Fatalf("reviewer runs: %v", got)
	}
}

// An agent that hung or did not deliver is tried once more, then changed.
func TestAgentRuntimeStuckAgentIsTriedTwice(t *testing.T) {
	if runtimeFake != nil {
		runtimeFake.script("claude",
			agentStep{failure: "agent", stop: "silent", files: map[string]string{"src/one.txt": "1\n"}},
			agentStep{failure: "agent", stop: "loop", files: map[string]string{"src/two.txt": "2\n"}})
	}
	n, first := agentBug(t, "An agent that hangs")
	awaitAgents(t, n, "the pull request", atStage("review"))
	if got := clis(runtimeFake.since(first, "engineer")); !slices.Equal(got, []string{"claude", "claude", "codex"}) {
		t.Fatalf("engineer runs: %v", got)
	}
	if branchFile(t, branchName(n), "src/one.txt") != "1\n" || branchFile(t, branchName(n), "src/two.txt") != "2\n" {
		t.Fatal("work lost")
	}
	runs := itemRuns(t, n)
	if str(runs[0], "next_step") != "retry" || str(runs[1], "next_step") != "change" {
		t.Fatalf("runs: %v", runs)
	}
}

// leadOnRuntime puts the Lead on a CLI of the fake runtime until the scenario ends.
func leadOnRuntime(t *testing.T) {
	t.Helper()
	version := func() any {
		roles := api.json(t, "GET", "/api/v1/clis", nil, 200)["roles"].([]any)
		for _, raw := range roles {
			if role := raw.(map[string]any); str(role, "role") == "lead" {
				return role["version"]
			}
		}
		t.Fatal("no Lead role")
		return nil
	}
	api.json(t, "PUT", "/api/v1/clis/roles/lead", map[string]any{"version": version(),
		"entries": []map[string]string{{"cli": "claude", "provider": "anthropic", "model": "claude-sonnet-5-6"}}}, 200)
	t.Cleanup(func() { api.json(t, "DELETE", "/api/v1/clis/roles/lead", map[string]any{"version": version()}, 200) })
}

// A task of three parts, two of them at once, becomes one pull request.
func TestAgentRuntimeTaskInParts(t *testing.T) {
	if runtimeFake == nil {
		t.Skip("the agent runtime phase runs with E2E_AGENTS=1")
	}
	leadOnRuntime(t)
	first := runtimeFake.count()
	n := api.create(t, "feature", threeParts, "The receipt needs three files.\n")
	t.Cleanup(func() {
		api.json(t, "POST", api.itemPath(n)+"/close", map[string]any{"outcome": "cancelled"}, 200)
		awaitAgents(t, n, "the item to close", func(item map[string]any) bool { return item["closed"] != nil })
	})
	api.move(t, n, "backlog", "refining")
	awaitAgents(t, n, "the plan", func(item map[string]any) bool {
		moves, _ := item["allowed_moves"].([]any)
		return slices.Contains(moves, any("ready"))
	})
	api.json(t, "POST", api.itemPath(n)+"/move", map[string]any{"from": "refining", "to": "ready",
		"content_version": str(api.detail(t, n), "content_version")}, 200)
	item := awaitAgents(t, n, "the pull request", atStage("review"))
	var order []string
	for _, run := range runtimeFake.since(first, "engineer") {
		if m := partOfRun.FindStringSubmatch(run.Prompt); m != nil {
			order = append(order, m[1])
		}
	}
	if len(order) != 3 || order[2] != "c" {
		t.Fatalf("runs of the parts: %v", order)
	}
	for _, id := range []string{"a", "b", "c"} {
		if got := branchFile(t, branchName(n), "src/"+id+".txt"); got != id+"\n" {
			t.Fatalf("part %s on the task branch: %q", id, got)
		}
	}
	plan, _ := api.detail(t, n)["plan"].(map[string]any)
	if parts, _ := plan["parts"].([]any); len(parts) != 3 {
		t.Fatalf("plan of the item page: %v", plan)
	}
	head := branchHead(t, branchName(n))
	gh.setCheck(head, "build", "github-actions", "completed", "success")
	awaitAgents(t, n, "the review", atStage("pull-request"))
	if got := clis(runtimeFake.since(first, "reviewer")); !slices.Equal(got, []string{"agy"}) {
		t.Fatalf("reviewer runs: %v", got)
	}
	if err := gh.merge(prNumber(item), head); err != nil {
		t.Fatal(err)
	}
	awaitAgents(t, n, "the end of the part branches", func(item map[string]any) bool {
		branches, err := git(path.Join(gitRoot, repo+".git"), "for-each-ref", "--format=%(refname)", "refs/heads/"+branchName(n)+"-part-*")
		return err == nil && str(item, "stage") == "staging" && strings.TrimSpace(branches) == ""
	})
}

// CI that keeps failing goes back to the Lead for a new plan.
func TestAgentRuntimeFailingChecksGoToTheLead(t *testing.T) {
	if runtimeFake != nil {
		leadOnRuntime(t)
	}
	n, first := agentBug(t, "A check that never passes")
	failed := map[string]bool{}
	awaitAgents(t, n, "a new plan", func(item map[string]any) bool {
		if str(item, "stage") == "review" {
			if head := branchHead(t, branchName(n)); !failed[head] {
				failed[head] = true
				gh.setCheck(head, "build", "github-actions", "completed", "failure")
			}
		}
		return len(runtimeFake.since(first, "lead")) > 0
	})
	if prompt := runtimeFake.since(first, "lead")[0].Prompt; !strings.Contains(prompt, "keeps failing its checks") {
		t.Fatalf("the Lead was not told why: %s", prompt)
	}
	// The Engineer may already be at work on the new plan.
	if got := runtimeFake.before(first, "lead", "engineer"); got != 4 {
		t.Fatalf("engineer runs before the new plan: %d", got)
	}
}

// Memory is the factory's problem: the card stops and a retry uses the same agent.
func TestAgentRuntimeMemoryKeepsTheAgent(t *testing.T) {
	if runtimeFake != nil {
		runtimeFake.script("claude", agentStep{failure: "infra", stop: "out_of_memory", files: map[string]string{"src/half.txt": "x\n"}})
	}
	n, first := agentBug(t, "A build that needs more memory")
	item := awaitAgents(t, n, "the block", isBlocked)
	if branchFile(t, branchName(n), "src/half.txt") != "x\n" {
		t.Fatal("work lost")
	}
	if problem, _ := item["problem"].(map[string]any); str(problem, "type") != "infrastructure" {
		t.Fatalf("problem: %v", item["problem"])
	}
	api.json(t, "POST", api.itemPath(n)+"/retry", map[string]any{}, 202)
	awaitAgents(t, n, "the pull request", atStage("review"))
	if got := clis(runtimeFake.since(first, "engineer")); !slices.Equal(got, []string{"claude", "claude"}) {
		t.Fatalf("engineer runs: %v", got)
	}
}

// A decision the agent needs goes to the owner, not to another agent.
func TestAgentRuntimeQuestionAsksTheOwner(t *testing.T) {
	if runtimeFake != nil {
		runtimeFake.script("claude", agentStep{question: "Which of the two totals is right?"})
	}
	n, first := agentBug(t, "Two possible totals")
	awaitAgents(t, n, "the question", isBlocked)
	runs := itemRuns(t, n)
	api.answer(t, n, str(runs[len(runs)-1], "id"), "Keep the first")
	awaitAgents(t, n, "the pull request", atStage("review"))
	engineer := runtimeFake.since(first, "engineer")
	if got := clis(engineer); !slices.Equal(got, []string{"claude", "claude"}) || !strings.Contains(engineer[1].Prompt, "Keep the first") {
		t.Fatalf("engineer runs: %v", got)
	}
}

// A message of the owner reaches the agent that is working and is in what it delivers.
func TestAgentRuntimeGuidedRun(t *testing.T) {
	if runtimeFake != nil {
		runtimeFake.script("claude", agentStep{waits: true})
	}
	n, first := agentBug(t, "A fix that needs a hint")
	awaitAgents(t, n, "the Engineer at work", func(map[string]any) bool {
		runs := itemRuns(t, n)
		return len(runs) > 0 && str(runs[len(runs)-1], "state") == "running"
	})
	api.json(t, "POST", api.itemPath(n)+"/messages",
		map[string]any{"id": "guided", "to": "engineer", "mode": "guide", "text": "Round only at the end."}, 202)
	awaitAgents(t, n, "the pull request", atStage("review"))
	if branchFile(t, branchName(n), "src/guided.txt") != "Round only at the end.\n" {
		t.Fatal("the message did not reach the work")
	}
	list, _ := api.detail(t, n)["messages"].([]any)
	if len(list) == 0 || str(list[0].(map[string]any), "state") != "delivered" {
		t.Fatalf("messages: %v", list)
	}
	if got := clis(runtimeFake.since(first, "engineer")); !slices.Equal(got, []string{"claude"}) {
		t.Fatalf("engineer runs: %v", got)
	}
}
