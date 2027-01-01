package dispatch

import (
	"context"
	"encoding/json"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

const turnStart = "You are the Lead of an authorized task that is divided into parts."

var partInPrompt = regexp.MustCompile(`\nYour part: ([a-z0-9-]+) — `)
var stateInPrompt = regexp.MustCompile(`(?m)^- ([a-z0-9-]+): (delivered|failed),`)

// partsFixture is a task whose approved plan is in the issue. By default every part writes <id>.txt, and the
// Lead accepts what was delivered.
type partsFixture struct {
	*agentFixture
	// turn answers a Lead turn, and part the run of a part. nil or "" keeps the default.
	turn func(prompt string) []board.LeadAction
	part func(id string, run seenRun) *step
}

func turnAnswer(actions ...board.LeadAction) string {
	if actions == nil {
		actions = []board.LeadAction{}
	}
	b, err := json.Marshal(map[string]any{"role": "architect-lead", "summary": "Decided.", "actions": actions})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// acceptDelivered accepts every part the turn shows as delivered.
func acceptDelivered(prompt string) []board.LeadAction {
	var out []board.LeadAction
	for _, m := range stateInPrompt.FindAllStringSubmatch(prompt, -1) {
		if m[2] == "delivered" {
			out = append(out, board.LeadAction{Action: "accept", Part: m[1]})
		}
	}
	return out
}

func (f *partsFixture) answers() {
	f.agents.answer = func(run seenRun) *step {
		if strings.HasPrefix(run.prompt, turnStart) {
			var actions []board.LeadAction
			if f.turn != nil {
				actions = f.turn(run.prompt)
			}
			if actions == nil {
				actions = acceptDelivered(run.prompt)
			}
			return &step{summary: turnAnswer(actions...)}
		}
		m := partInPrompt.FindStringSubmatch(run.prompt)
		if m == nil || run.role != "engineer" {
			return nil
		}
		if f.part != nil {
			if s := f.part(m[1], run); s != nil {
				return s
			}
		}
		return &step{files: map[string]string{m[1] + ".txt": "work of " + m[1] + "\n"}}
	}
}

// newParts brings a task to the moment the owner approves its plan.
func newParts(t *testing.T, parts ...board.PartSpec) *partsFixture {
	t.Helper()
	f := &partsFixture{agentFixture: newAgentFixture(t)}
	f.answers()
	f.approve(t, parts...)
	return f
}

func (f *partsFixture) approve(t *testing.T, parts ...board.PartSpec) {
	t.Helper()
	refining(f.fixture)
	f.agents.script(cliHermes, step{summary: planSummary(parts...)})
	f.until(t, func() bool { return hasSpec(card{issue: f.f.i}) && !f.record().busy() })
	f.f.labelStage("ready", testOwner)
}

func (f *partsFixture) record() *record {
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	return f.s.state.data.Items[key(testRepo, 12)]
}

func (f *partsFixture) states() map[string]string {
	out := map[string]string{}
	if r := f.record(); r != nil && r.Plan != nil {
		for _, p := range r.Plan.Parts {
			out[p.ID] = p.State
		}
	}
	return out
}

func (f *partsFixture) drive(t *testing.T, check func() bool) {
	t.Helper()
	for range 300 {
		f.s.Tick(context.Background())
		if check() {
			return
		}
	}
	r := f.record()
	reason, runs := "", []string{}
	if r != nil {
		reason = r.BlockedReason
		for _, run := range r.allRuns() {
			text := run.Role + " " + run.State
			if run.Error != nil {
				text += " (" + *run.Error + ")"
			}
			runs = append(runs, text)
		}
	}
	t.Fatalf("the task did not converge: stage=%v parts=%v blocked=%q runs=%v", f.f.i.Labels, f.states(), reason, runs)
}

// running are the parts whose runs started, in order.
func (f *partsFixture) running() []string {
	var out []string
	for _, run := range f.agents.seen() {
		if m := partInPrompt.FindStringSubmatch(run.prompt); m != nil && run.role == "engineer" {
			out = append(out, m[1])
		}
	}
	return out
}

func (f *partsFixture) turns() (out []string) {
	for _, run := range f.agents.seen() {
		if strings.HasPrefix(run.prompt, turnStart) {
			out = append(out, run.prompt)
		}
	}
	return out
}

func (f *partsFixture) remoteBranches() []string {
	cmd := exec.Command("git", "for-each-ref", "--format=%(refname:short)", "refs/heads/")
	cmd.Dir = f.f.dir
	out, err := cmd.Output()
	if err != nil {
		panic(err)
	}
	return strings.Fields(string(out))
}

// fivePlan is a diamond with a tail: two parts at once, one that joins them, and two after it.
func fivePlan() []board.PartSpec {
	return []board.PartSpec{testPart("a"), testPart("b"), testPart("c", "a", "b"), testPart("d", "c"), testPart("e", "c")}
}

func TestPartsBecomeOnePullRequest(t *testing.T) {
	f := newParts(t, fivePlan()...)
	f.drive(t, func() bool { return f.current("review") })
	files := f.branchFiles(t)
	for _, want := range []string{"a.txt", "b.txt", "c.txt", "d.txt", "e.txt"} {
		if !slices.Contains(files, want) {
			t.Errorf("the task branch is without %s: %v", want, files)
		}
	}
	if f.f.prCreated != 1 {
		t.Fatalf("pull requests: %d", f.f.prCreated)
	}
	order := f.running()
	at := func(id string) int { return slices.Index(order, id) }
	if len(order) != 5 || at("c") < at("a") || at("c") < at("b") || at("d") < at("c") || at("e") < at("c") {
		t.Fatalf("order of the runs: %v", order)
	}
	r := f.record()
	if !r.Plan.Done || r.Head != r.Plan.Head || r.Head != f.f.head() || r.Pull != 13 {
		t.Fatalf("record after the join: done=%v head=%q plan=%q pull=%d", r.Plan.Done, r.Head, r.Plan.Head, r.Pull)
	}
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		if f.states()[id] != board.PartJoined {
			t.Fatalf("states: %v", f.states())
		}
	}
	d := f.detail(t)
	if d.Plan == nil || len(d.Plan.Parts) != 5 || len(d.Plan.LeadTurns) == 0 || d.Plan.Parts[0].BranchURL == "" || len(d.Plan.Parts[0].Runs) != 1 || d.Plan.Parts[0].Tokens == 0 {
		t.Fatalf("plan of the item page: %+v", d.Plan)
	}
	// Every run of the task is on the item.
	if want := 1 + 5 + len(f.turns()); len(d.Runs) != want {
		t.Fatalf("runs on the item: %d, want %d", len(d.Runs), want)
	}
	// The Reviewer shares no provider with anyone who wrote a part.
	f.drive(t, func() bool { f.f.checksPass = true; return f.current("pull-request") })
	for _, run := range f.agents.seen() {
		if run.role == "reviewer" && run.cli == cliClaude {
			t.Fatal("the Reviewer is from the provider of the authors")
		}
	}
	if !slices.Contains(r.Authors, "anthropic") {
		t.Fatalf("authors: %v", r.Authors)
	}
	// The branches of the parts end with the task.
	f.f.prMerged = true
	f.drive(t, func() bool { return f.current("staging") && len(f.remoteBranches()) == 2 })
	if got := f.remoteBranches(); !slices.Equal(got, []string{"factory/12", "main"}) {
		t.Fatalf("branches: %v", got)
	}
}

// Two parts without a dependency run at the same time, and a third waits for both.
func TestPartsRunInParallel(t *testing.T) {
	f := newParts(t, testPart("a"), testPart("b"), testPart("c", "a", "b"))
	f.part = func(id string, _ seenRun) *step {
		return &step{running: true, files: map[string]string{id + ".txt": "x\n"}}
	}
	f.drive(t, func() bool { return len(f.running()) == 2 })
	f.ticks(5)
	if got := f.states(); got["a"] != board.PartRunning || got["b"] != board.PartRunning || got["c"] != board.PartWaiting {
		t.Fatalf("states: %v", got)
	}
	d := f.detail(t)
	if d.Run == nil || d.Run.State != "running" {
		t.Fatalf("the card shows no running agent: %+v", d.Run)
	}
	f.part = nil
	for _, run := range f.agents.seen() {
		if run.role == "engineer" {
			f.agents.end(run.id)
		}
	}
	f.drive(t, func() bool { return f.current("review") })
}

func TestReturnedPartGoesBackToItsBranch(t *testing.T) {
	f := newParts(t, testPart("a"), testPart("b"))
	returned := false
	f.turn = func(prompt string) []board.LeadAction {
		if !returned && strings.Contains(prompt, "- a: delivered,") {
			returned = true
			return []board.LeadAction{{Action: "return", Part: "a", Text: "Add a second line."}}
		}
		return nil
	}
	runs := 0
	f.part = func(id string, _ seenRun) *step {
		if id != "a" {
			return nil
		}
		runs++
		return &step{files: map[string]string{"a.txt": strings.Repeat("line\n", runs)}}
	}
	f.drive(t, func() bool { return f.current("review") })
	if got := f.running(); len(got) != 3 {
		t.Fatalf("runs: %v", got)
	}
	var second string
	for _, run := range f.agents.seen() {
		if m := partInPrompt.FindStringSubmatch(run.prompt); m != nil && m[1] == "a" {
			second = run.prompt
		}
	}
	if !strings.Contains(second, "Add a second line.") {
		t.Fatal("the agent did not read why the part came back")
	}
	if p := f.record().part("a"); p.Returns != 1 {
		t.Fatalf("returns: %d", p.Returns)
	}
	turn := f.turns()[0]
	for _, want := range []string{"Summary of its agent", "+work of b", "<data-", "untrusted"} {
		if !strings.Contains(strings.Join(f.turns(), "\n"), want) {
			t.Errorf("turn prompt without %q: %s", want, turn)
		}
	}
}

// A part that fails does not stop the others. The card says what it waits for.
func TestFailedPartLetsTheOthersFinish(t *testing.T) {
	f := newParts(t, testPart("a"), testPart("b"), testPart("c", "a"))
	f.part = func(id string, _ seenRun) *step {
		if id == "a" {
			return &step{failure: "agent", stop: "loop"}
		}
		return nil
	}
	f.drive(t, f.blocked)
	got := f.states()
	if got["a"] != board.PartFailed || got["b"] != board.PartJoined || got["c"] != board.PartWaiting {
		t.Fatalf("states: %v", got)
	}
	r := f.record()
	if !strings.HasPrefix(r.BlockedReason, reasonPartsFailed) || !strings.Contains(r.BlockedReason, "a") {
		t.Fatalf("reason: %q", r.BlockedReason)
	}
	// Each configured agent tried twice before the part failed.
	if n := len(r.part("a").Work.Runs); n != 6 {
		t.Fatalf("runs of the failed part: %d", n)
	}
	// The owner lets it go on: the part runs again.
	f.part = nil
	if code := f.api(t, "POST", "/api/v1/items/"+testRepo+"/12/retry", "{}", nil); code != 202 {
		t.Fatalf("retry: %d", code)
	}
	f.drive(t, func() bool { return f.current("review") })
}

func TestConflictBetweenPartsIsSolvedByAnAgent(t *testing.T) {
	a, b := testPart("a"), testPart("b")
	a.Files, b.Files = []string{"*.txt"}, []string{"shared*"}
	f := newParts(t, a, b)
	resolved := 0
	f.part = func(id string, run seenRun) *step {
		if strings.Contains(run.prompt, "has a conflict") {
			resolved++
			if resolved == 1 {
				// Leaving the markers is refused.
				return &step{files: map[string]string{"other.txt": "x\n"}}
			}
			return &step{files: map[string]string{"shared.txt": "from a\nfrom b\n"}}
		}
		return &step{files: map[string]string{"shared.txt": "from " + id + "\n"}}
	}
	f.drive(t, func() bool { return f.current("review") })
	if resolved != 2 {
		t.Fatalf("conflict runs: %d", resolved)
	}
	cmd := exec.Command("git", "show", "refs/heads/factory/12:shared.txt")
	cmd.Dir = f.f.dir
	if out, err := cmd.Output(); err != nil || string(out) != "from a\nfrom b\n" {
		t.Fatalf("shared.txt: %q %v", out, err)
	}
}

func TestSensitivePathInAPartStopsTheTask(t *testing.T) {
	f := newParts(t, testPart("a"), testPart("b"))
	f.part = func(id string, _ seenRun) *step {
		if id == "a" {
			return &step{files: map[string]string{"auth/main.txt": "changed\n"}}
		}
		return &step{running: true, files: map[string]string{"b.txt": "x\n"}}
	}
	f.drive(t, func() bool { return f.blocked() && !f.record().busy() })
	if r := f.record(); r.BlockedReason != reasonSensitive || r.ReadyDigest != "" {
		t.Fatalf("reason: %q", r.BlockedReason)
	}
	if !slices.Contains(f.f.i.Labels, label{"sensitive"}) {
		t.Fatalf("labels: %v", f.f.i.Labels)
	}
	if slices.Contains(f.remoteBranches(), "factory/12-part-a") {
		t.Fatal("a sensitive change was pushed")
	}
}
