package dispatch

import (
	"context"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

// A server without room keeps the parts in the queue, and they start when there is room.
func TestFullServerHoldsTheParts(t *testing.T) {
	f := newParts(t, testPart("a"), testPart("b"))
	f.agents.setFull(true)
	f.ticks(10)
	if got := f.running(); len(got) != 0 || f.blocked() {
		t.Fatalf("runs on a full server: %v", got)
	}
	d := f.detail(t)
	for _, p := range d.Plan.Parts {
		if p.State != board.PartQueued || p.WaitReason == "" {
			t.Fatalf("part on a full server: %s %s %q", p.ID, p.State, p.WaitReason)
		}
	}
	if d.Item.WorkStatus == nil || d.Item.WorkStatus.State != "waiting" {
		t.Fatalf("card: %+v", d.Item.WorkStatus)
	}
	f.agents.setFull(false)
	f.drive(t, func() bool { return f.current("review") })
}

// The queue is one for all items: the priority of the item, then the age of the wait.
func TestQueuedPartsStartByPriority(t *testing.T) {
	f := newAgentFixture(t)
	high, low := "high", "low"
	var cards []card
	now := utcNow()
	for i, priority := range []*string{&low, &high, nil} {
		r := &record{Plan: &taskPlan{Parts: []*planPart{
			{PartSpec: testPart("a"), State: board.PartQueued, UpdatedAt: now},
			{PartSpec: testPart("b"), State: board.PartJoining, UpdatedAt: now.Add(-time.Minute)},
		}}}
		r.link()
		f.s.state.data.Items[key(testRepo, 20+i)] = r
		c := card{repo: testRepo, valid: true, issue: issue{Number: 20 + i, State: "open"}}
		c.item.Stage, c.item.Priority = "in-progress", priority
		cards = append(cards, c)
	}
	var got []string
	for _, q := range f.s.queuedParts(cards) {
		got = append(got, key("", q.c.issue.Number)+q.part.ID)
	}
	if want := []string{"#21b", "#21a", "#20b", "#20a", "#22b", "#22a"}; !slices.Equal(got, want) {
		t.Fatalf("order: %v", got)
	}
}

// A quota changes the agent of the part that hit it. The other part keeps its own.
func TestQuotaChangesTheAgentOfOnePart(t *testing.T) {
	f := newParts(t, testPart("a"), testPart("b"))
	f.part = func(id string, run seenRun) *step {
		if id == "a" && run.cli == cliClaude {
			return &step{failure: "quota"}
		}
		return nil
	}
	f.drive(t, func() bool { return f.current("review") })
	r := f.record()
	clis := func(id string) (out []string) {
		for _, run := range r.part(id).Work.Runs {
			out = append(out, run.CLI)
		}
		return out
	}
	if got := clis("a"); !slices.Equal(got, []string{cliClaude, cliCodex}) {
		t.Fatalf("runs of a: %v", got)
	}
	if got := clis("b"); !slices.Equal(got, []string{cliClaude}) {
		t.Fatalf("runs of b: %v", got)
	}
	for _, vendor := range []string{"openai", "anthropic"} {
		if !slices.Contains(r.Authors, vendor) {
			t.Fatalf("authors: %v", r.Authors)
		}
	}
	// The Reviewer shares no provider with either author.
	f.drive(t, func() bool { f.f.checksPass = true; return f.current("pull-request") })
	for _, run := range f.agents.seen() {
		if run.role == "reviewer" && (run.cli == cliClaude || run.cli == cliCodex) {
			t.Fatalf("the Reviewer is from the provider of an author: %s", run.cli)
		}
	}
}

type crash struct{ at string }

// crashAt stops the service right after the step of GitHub with this name, once.
func crashAt(t *testing.T, point string) *bool {
	t.Helper()
	fired := new(bool)
	previous := crashPoint
	t.Cleanup(func() { crashPoint = previous })
	crashPoint = func(name string) {
		if name == point && !*fired {
			*fired = true
			panic(crash{name})
		}
	}
	return fired
}

func (f *partsFixture) tickOrCrash(t *testing.T) {
	t.Helper()
	defer func() {
		if v := recover(); v != nil {
			if _, ok := v.(crash); !ok {
				panic(v)
			}
			f.restart(t)
		}
	}()
	f.s.Tick(context.Background())
}

func (f *partsFixture) driveThrough(t *testing.T, tick func(), check func() bool) {
	t.Helper()
	for range 300 {
		tick()
		if check() {
			return
		}
	}
	f.drive(t, check)
}

// toStaging takes the task from the approval of its plan to the merge of its pull request.
func (f *partsFixture) toStaging(t *testing.T, tick func()) {
	t.Helper()
	f.driveThrough(t, tick, func() bool { return f.current("review") })
	f.driveThrough(t, tick, func() bool { f.f.checksPass = true; return f.current("pull-request") })
	f.f.prMerged = true
	f.driveThrough(t, tick, func() bool { return f.current("staging") && len(f.remoteBranches()) == 2 })
}

func (f *partsFixture) wholeTask(t *testing.T, files ...string) {
	t.Helper()
	if f.f.prCreated != 1 {
		t.Fatalf("pull requests: %d", f.f.prCreated)
	}
	got := f.branchFiles(t)
	for _, want := range files {
		if !slices.Contains(got, want) {
			t.Fatalf("the task branch is without %s: %v", want, got)
		}
	}
	for id, state := range f.states() {
		if state != board.PartJoined {
			t.Fatalf("part %s: %s", id, state)
		}
	}
}

func showFile(t *testing.T, f *partsFixture, ref, path string) string {
	t.Helper()
	cmd := exec.Command("git", "show", ref+":"+path)
	cmd.Dir = f.f.dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s:%s: %v", ref, path, err)
	}
	return string(out)
}

// Every step that touches GitHub is safe to repeat: the service stops after it, before it records it.
func TestCrashAfterEveryStep(t *testing.T) {
	for _, point := range []string{"task-branch", "part-pushed", "joined", "pull-opened", "pull-labelled", "branch-deleted"} {
		t.Run(point, func(t *testing.T) {
			f := newParts(t, testPart("a"), testPart("b"), testPart("c", "a", "b"))
			fired := crashAt(t, point)
			f.toStaging(t, func() { f.tickOrCrash(t) })
			if !*fired {
				t.Fatal("the step did not happen")
			}
			f.wholeTask(t, "a.txt", "b.txt", "c.txt")
		})
	}
	t.Run("conflict-joined", func(t *testing.T) {
		f := newParts(t, overlapping()...)
		f.part = solveConflict
		fired := crashAt(t, "conflict-joined")
		f.toStaging(t, func() { f.tickOrCrash(t) })
		if !*fired {
			t.Fatal("the step did not happen")
		}
		f.wholeTask(t, "shared.txt")
	})
	t.Run("part-saved", func(t *testing.T) {
		f := newParts(t, testPart("a"), testPart("b"))
		f.part = heldPart
		f.drive(t, func() bool { return len(f.running()) == 2 })
		fired := crashAt(t, "part-saved")
		f.stop(t)
		f.driveThrough(t, func() { f.tickOrCrash(t) }, func() bool { return f.blocked() && !f.record().busy() })
		if !*fired {
			t.Fatal("the step did not happen")
		}
		f.savedWork(t, "a", "b")
	})
}

func overlapping() []board.PartSpec {
	a, b := testPart("a"), testPart("b")
	a.Files, b.Files = []string{"*.txt"}, []string{"shared*"}
	return []board.PartSpec{a, b}
}

func solveConflict(id string, run seenRun) *step {
	if strings.Contains(run.prompt, "has a conflict") {
		return &step{files: map[string]string{"shared.txt": "from a\nfrom b\n"}}
	}
	return &step{files: map[string]string{"shared.txt": "from " + id + "\n"}}
}

func heldPart(id string, _ seenRun) *step {
	return &step{running: true, files: map[string]string{id + ".txt": "half of " + id + "\n"}}
}

func (f *partsFixture) stop(t *testing.T) {
	t.Helper()
	if code := f.api(t, "POST", "/api/v1/items/"+testRepo+"/12/stop", "{}", nil); code != 202 {
		t.Fatalf("stop: %d", code)
	}
}

func (f *partsFixture) savedWork(t *testing.T, parts ...string) {
	t.Helper()
	for _, id := range parts {
		if got := showFile(t, f, "refs/heads/factory/12-part-"+id, id+".txt"); got != "half of "+id+"\n" {
			t.Fatalf("saved work of %s: %q", id, got)
		}
	}
}

// The service restarts after every tick, so in every state a part and a Lead turn go through.
func TestRestartInEveryState(t *testing.T) {
	f := newParts(t, append(overlapping(), testPart("c", "a", "b"))...)
	f.part = func(id string, run seenRun) *step {
		switch {
		case id == "c":
			return nil
		case !strings.Contains(run.prompt, "has a conflict") && strings.Contains(run.prompt, "Check it again."):
			return &step{files: map[string]string{"shared.txt": "from a, checked\n"}}
		}
		return solveConflict(id, run)
	}
	returned := false
	f.turn = func(prompt string) []board.LeadAction {
		if !returned && strings.Contains(prompt, "- a: delivered,") {
			returned = true
			return []board.LeadAction{{Action: "return", Part: "a", Text: "Check it again."}}
		}
		return nil
	}
	f.toStaging(t, func() {
		f.s.Tick(context.Background())
		f.restart(t)
	})
	f.wholeTask(t, "shared.txt", "c.txt")
	if got := f.record().part("a").Returns; got != 1 {
		t.Fatalf("returns: %d", got)
	}
}

// When no agent of the Lead can work, the parts end and the item says why it stops.
func TestNoLeadLeft(t *testing.T) {
	f := &partsFixture{agentFixture: newAgentFixture(t)}
	f.answers()
	base := f.agents.answer
	gone := true
	f.agents.answer = func(run seenRun) *step {
		if gone && strings.HasPrefix(run.prompt, turnStart) {
			return &step{failure: "agent", stop: "loop"}
		}
		return base(run)
	}
	f.approve(t, testPart("a"), testPart("b"))
	f.drive(t, f.blocked)
	if r := f.record(); r.BlockedReason != reasonNoLead {
		t.Fatalf("reason: %q", r.BlockedReason)
	}
	for id, state := range f.states() {
		if state != board.PartDelivered {
			t.Fatalf("part %s: %s", id, state)
		}
	}
	gone = false
	if code := f.api(t, "POST", "/api/v1/items/"+testRepo+"/12/retry", "{}", nil); code != 202 {
		t.Fatalf("retry: %d", code)
	}
	f.drive(t, func() bool { return f.current("review") })
}

// A Lead that decides nothing three times in a row stops the item.
func TestLeadThatChangesNothing(t *testing.T) {
	f := newParts(t, testPart("a"), testPart("b"))
	f.turn = func(string) []board.LeadAction { return []board.LeadAction{} }
	f.drive(t, f.blocked)
	if r := f.record(); r.BlockedReason != reasonLeadStuck {
		t.Fatalf("reason: %q", r.BlockedReason)
	}
	if got := len(f.turns()); got != maxIdleTurns {
		t.Fatalf("turns: %d", got)
	}
}

func TestPartTokenBudget(t *testing.T) {
	small := testPart("a")
	small.TokenBudget = 200
	f := newParts(t, small, testPart("b"))
	f.turn = func(prompt string) []board.LeadAction {
		if strings.Contains(prompt, "- a: delivered, returned 0 times") {
			return []board.LeadAction{{Action: "return", Part: "a", Text: "Do more."}}
		}
		return nil
	}
	f.drive(t, f.blocked)
	if p := f.record().part("a"); p.State != board.PartFailed || p.Problem != reasonPartTokens || len(p.Work.Runs) != 1 {
		t.Fatalf("part without tokens: %s %q", p.State, p.Problem)
	}
}

func TestTaskTokenBudget(t *testing.T) {
	f := newParts(t, testPart("a"), testPart("b"))
	f.cfg.RunTokenReserve, f.cfg.TaskTokenLimit = 100, 100
	f.restart(t)
	f.drive(t, f.blocked)
	f.ticks(3)
	if r := f.record(); !strings.HasPrefix(r.BlockedReason, reasonTaskTokens) || r.busy() {
		t.Fatalf("reason: %q", r.BlockedReason)
	}
	if got := f.running(); len(got) != 0 {
		t.Fatalf("runs without budget: %v", got)
	}
}

// Stopping the item stops every part and saves the work of each one.
func TestOwnerStopSavesEveryPart(t *testing.T) {
	f := newParts(t, testPart("a"), testPart("b"), testPart("c", "a"))
	f.part = heldPart
	f.drive(t, func() bool { return len(f.running()) == 2 })
	f.stop(t)
	f.drive(t, func() bool { return f.blocked() && !f.record().busy() })
	r := f.record()
	if r.BlockedReason != reasonStopped {
		t.Fatalf("reason: %q", r.BlockedReason)
	}
	f.savedWork(t, "a", "b")
	f.ticks(5)
	if got := f.running(); len(got) != 2 {
		t.Fatalf("runs after the stop: %v", got)
	}
	f.part = nil
	if code := f.api(t, "POST", "/api/v1/items/"+testRepo+"/12/retry", "{}", nil); code != 202 {
		t.Fatalf("retry: %d", code)
	}
	f.drive(t, func() bool { return f.current("review") })
	f.wholeTask(t, "c.txt")
}

func TestClosingATaskInParts(t *testing.T) {
	f := newParts(t, testPart("a"), testPart("b"))
	f.part = heldPart
	f.drive(t, func() bool { return len(f.running()) == 2 })
	if code := f.api(t, "POST", "/api/v1/items/"+testRepo+"/12/close", `{"outcome":"cancelled"}`, nil); code != 202 && code != 200 {
		t.Fatalf("close: %d", code)
	}
	f.drive(t, func() bool {
		r := f.record()
		return f.f.i.State == "closed" && !r.busy() && len(f.remoteBranches()) <= 2
	})
	for _, name := range f.remoteBranches() {
		if strings.Contains(name, "-part-") {
			t.Fatalf("branches after the close: %v", f.remoteBranches())
		}
	}
}

// A question for the owner holds the Lead until the owner writes.
func TestLeadAsksTheOwner(t *testing.T) {
	previous := takeInstructions
	t.Cleanup(func() { takeInstructions = previous })
	takeInstructions = func(r *record, to, _ string) []board.Message {
		for i := range r.Messages {
			if r.Messages[i].To == to {
				r.Messages[i].State = board.MessageDelivered
			}
		}
		return nil
	}
	f := newParts(t, testPart("a"), testPart("b"))
	asked := false
	f.turn = func(string) []board.LeadAction {
		if !asked {
			asked = true
			return []board.LeadAction{{Action: "ask_owner", Text: "Qual das duas opções?"}}
		}
		return nil
	}
	f.drive(t, func() bool { return f.record().Question != "" && !f.record().busy() })
	f.ticks(5)
	d := f.detail(t)
	if len(f.turns()) != 1 || f.blocked() || !d.Item.NeedsOwner || d.Item.WorkStatus == nil || d.Item.WorkStatus.WaitKind != "owner" {
		t.Fatalf("while it waits: turns=%d needs=%v status=%+v", len(f.turns()), d.Item.NeedsOwner, d.Item.WorkStatus)
	}
	f.s.mu.Lock()
	r := f.s.state.data.Items[key(testRepo, 12)]
	r.Messages = append(r.Messages, board.Message{ID: "m1", At: utcNow(), From: "owner", To: "lead", Text: "A primeira.", State: board.MessageSent})
	f.s.mu.Unlock()
	f.drive(t, func() bool { return f.current("review") })
	if f.record().Question != "" {
		t.Fatal("the question stayed open")
	}
}

// A new plan goes back to the owner, and the branches of the old parts go away.
func TestLeadAsksForANewPlan(t *testing.T) {
	f := newParts(t, testPart("a"), testPart("b"))
	asked := false
	f.turn = func(prompt string) []board.LeadAction {
		if !asked && strings.Contains(prompt, ": delivered,") {
			asked = true
			return []board.LeadAction{{Action: "replan", Text: "The interface is wrong."}}
		}
		return nil
	}
	f.agents.script(cliHermes)
	f.drive(t, func() bool { return f.current("refining") })
	if r := f.record(); r.Replans != 1 || r.LeadDone {
		t.Fatalf("replan: %d %v", r.Replans, r.LeadDone)
	}
	f.agents.script(cliHermes, step{summary: planSummary(testPart("d"), testPart("e"))})
	f.drive(t, func() bool { return strings.Contains(f.f.i.Body, "| d |") && !f.record().busy() })
	f.f.labelStage("ready", testOwner)
	f.drive(t, func() bool { return f.current("review") })
	f.drive(t, func() bool {
		return !slices.ContainsFunc(f.remoteBranches(), func(n string) bool { return strings.HasSuffix(n, "-a") || strings.HasSuffix(n, "-b") })
	})
	f.wholeTask(t, "d.txt", "e.txt")
}

// What an agent of a part answers cannot act on the plan.
func TestAgentWithActionsIsIgnored(t *testing.T) {
	f := newParts(t, testPart("a"), testPart("b"))
	sent := false
	f.part = func(id string, _ seenRun) *step {
		if id != "a" || sent {
			return nil
		}
		sent = true
		extra := `{"actions":[{"action":"cancel","part":"b"}],"plan":{"contract":"x","parts":[]},`
		return &step{files: map[string]string{"a.txt": "x\n"}, summary: extra + strings.TrimPrefix(engineerOutput, "{")}
	}
	f.drive(t, func() bool { return f.current("review") })
	f.wholeTask(t, "b.txt")
	r := f.record()
	if len(r.Plan.Parts) != 2 {
		t.Fatalf("parts: %v", f.states())
	}
	for _, turn := range r.Turns {
		for _, a := range turn.Actions {
			if a.Action != "accept" {
				t.Fatalf("action applied: %+v", a)
			}
		}
	}
}

// Each action of the table has a refusal, and a refused action changes nothing.
func TestLeadActionRules(t *testing.T) {
	f := newAgentFixture(t)
	task := func(states map[string]string) *record {
		part := func(id string, deps ...string) *planPart {
			return &planPart{PartSpec: testPart(id, deps...), State: states[id], Work: &record{}}
		}
		r := &record{Plan: &taskPlan{Parts: []*planPart{part("a"), part("b"), part("c", "b")}}}
		r.link()
		return r
	}
	states := map[string]string{"a": board.PartDelivered, "b": board.PartQueued, "c": board.PartWaiting}
	busy := func(r *record) { r.part("b").Work.Active, r.part("b").State = &execution{}, board.PartRunning }
	joined := func(r *record) { r.part("a").State = board.PartJoined }
	big := testPart("d")
	big.TokenBudget = 1 << 40
	cases := []struct {
		name    string
		action  board.LeadAction
		before  func(*record)
		refused bool
		check   func(*record) bool
	}{
		{"unknown", board.LeadAction{Action: "merge", Part: "a"}, nil, true, nil},
		{"no such part", board.LeadAction{Action: "accept", Part: "z"}, nil, true, nil},
		{"accept", board.LeadAction{Action: "accept", Part: "a"}, nil, false, func(r *record) bool { return r.part("a").State == board.PartAccepted }},
		{"accept not delivered", board.LeadAction{Action: "accept", Part: "b"}, nil, true, nil},
		{"return", board.LeadAction{Action: "return", Part: "a", Text: "Again."}, nil, false, func(r *record) bool { return r.part("a").State == board.PartReturned && r.part("a").Returns == 1 }},
		{"return without text", board.LeadAction{Action: "return", Part: "a"}, nil, true, nil},
		{"return queued", board.LeadAction{Action: "return", Part: "b", Text: "Again."}, nil, true, nil},
		{"fourth return", board.LeadAction{Action: "return", Part: "a", Text: "Again."}, func(r *record) { r.part("a").Returns = maxPartReturns }, true,
			func(r *record) bool { return r.part("a").State == board.PartFailed }},
		{"split", board.LeadAction{Action: "split", Part: "b", Parts: []board.PartSpec{testPart("d"), testPart("e")}}, nil, false,
			func(r *record) bool {
				return r.part("b").State == board.PartCancelled && slices.Equal(r.part("c").DependsOn, []string{"d", "e"}) && len(r.Plan.Parts) == 5
			}},
		{"split joined", board.LeadAction{Action: "split", Part: "a", Parts: []board.PartSpec{testPart("d")}}, joined, true, nil},
		{"split into nothing", board.LeadAction{Action: "split", Part: "b"}, nil, true, nil},
		{"add", board.LeadAction{Action: "add", Parts: []board.PartSpec{testPart("d", "a")}}, nil, false, func(r *record) bool { return len(r.Plan.Parts) == 4 }},
		{"add nothing", board.LeadAction{Action: "add"}, nil, true, nil},
		{"add a used id", board.LeadAction{Action: "add", Parts: []board.PartSpec{testPart("a")}}, nil, true, nil},
		{"add with unknown dependency", board.LeadAction{Action: "add", Parts: []board.PartSpec{testPart("d", "z")}}, nil, true, nil},
		{"add over the budget", board.LeadAction{Action: "add", Parts: []board.PartSpec{big}}, nil, true, nil},
		{"assign", board.LeadAction{Action: "assign", Part: "b", Agent: &board.Agent{CLI: cliCodex, Provider: "openai", Model: "gpt-5.5"}}, nil, false,
			func(r *record) bool {
				chain := r.part("b").Work.AgentChains["engineer"]
				return len(chain) > 0 && chain[0].CLI == cliCodex
			}},
		{"assign running", board.LeadAction{Action: "assign", Part: "b", Agent: &board.Agent{CLI: cliCodex, Model: "gpt-5.5"}}, busy, true, nil},
		{"assign joined", board.LeadAction{Action: "assign", Part: "a", Agent: &board.Agent{CLI: cliCodex, Model: "gpt-5.5"}}, joined, true, nil},
		{"assign nothing", board.LeadAction{Action: "assign", Part: "b"}, nil, true, nil},
		{"assign hermes", board.LeadAction{Action: "assign", Part: "b", Agent: &board.Agent{CLI: cliHermes, Provider: "zai", Model: "glm-5.4"}}, nil, true, nil},
		{"message", board.LeadAction{Action: "message", Part: "b", Text: "Keep the names."}, nil, false, func(r *record) bool { return len(r.Plan.Outbox) == 1 && r.Plan.Outbox[0].To == "b" }},
		{"message nobody", board.LeadAction{Action: "message", Part: "z", Text: "Hello."}, nil, true, nil},
		{"empty message", board.LeadAction{Action: "message", Part: "b"}, nil, true, nil},
		{"stop", board.LeadAction{Action: "stop", Part: "b"}, busy, false, func(r *record) bool { return r.part("b").State == board.PartFailed && r.part("b").Work.Active.Stopped }},
		{"stop joined", board.LeadAction{Action: "stop", Part: "a"}, joined, true, nil},
		{"cancel", board.LeadAction{Action: "cancel", Part: "c"}, nil, false, func(r *record) bool { return r.part("c").State == board.PartCancelled }},
		{"cancel with a dependent", board.LeadAction{Action: "cancel", Part: "b"}, nil, true, nil},
		{"cancel joined", board.LeadAction{Action: "cancel", Part: "a"}, joined, true, nil},
		{"ask", board.LeadAction{Action: "ask_owner", Text: "Qual?"}, nil, false, func(r *record) bool { return r.Question == "Qual?" }},
		{"ask nothing", board.LeadAction{Action: "ask_owner"}, nil, true, nil},
		{"replan", board.LeadAction{Action: "replan", Text: "Wrong interface."}, nil, false, func(r *record) bool { return r.Plan.Replan != "" }},
		{"replan without a reason", board.LeadAction{Action: "replan"}, nil, true, nil},
		{"replan too often", board.LeadAction{Action: "replan", Text: "Again."}, func(r *record) { r.Replans = maxReplans }, true, nil},
		{"without a plan", board.LeadAction{Action: "accept", Part: "a"}, func(r *record) { r.Plan = nil }, true, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := task(states)
			if tc.before != nil {
				tc.before(r)
			}
			var before []string
			if r.Plan != nil {
				for _, p := range r.Plan.Parts {
					before = append(before, p.ID+p.State+strings.Join(p.DependsOn, ","))
				}
			}
			why, _ := f.s.applyLeadAction(context.Background(), card{repo: testRepo}, r, &tc.action, "id")
			if (why != "") != tc.refused {
				t.Fatalf("refusal: %q", why)
			}
			if tc.check != nil {
				if !tc.check(r) {
					t.Fatalf("after the action: %+v", r.Plan)
				}
				return
			}
			var after []string
			if r.Plan != nil {
				for _, p := range r.Plan.Parts {
					after = append(after, p.ID+p.State+strings.Join(p.DependsOn, ","))
				}
			}
			if !slices.Equal(before, after) {
				t.Fatalf("a refused action changed the plan: %v %v", before, after)
			}
		})
	}
}

// A plan that stops tells the owner once, not once for each part.
func TestOneNotificationForAStoppedPlan(t *testing.T) {
	f := &partsFixture{agentFixture: newAgentFixture(t)}
	f.answers()
	f.s.cfg.NotifyURL, f.s.cfg.NotifyKey = "http://notify.invalid/send", "test-notify-caller-key-1234567890"
	f.s.notifyState, f.s.notifyReason = "on", ""
	f.approve(t, testPart("a"), testPart("b"), testPart("c"))
	f.part = func(string, seenRun) *step { return &step{failure: "agent", stop: "loop"} }
	clearQueue(f.s)
	f.drive(t, f.blocked)
	f.ticks(5)
	var alerts []queuedMessage
	for _, m := range drainedQueue(f.s) {
		if !m.Silent {
			alerts = append(alerts, m)
		}
	}
	if len(alerts) != 1 || alerts[0].Kind != "problem" {
		t.Fatalf("alerts: %+v", alerts)
	}
}

func TestPausingAProjectStopsTheParts(t *testing.T) {
	f := newParts(t, testPart("a"), testPart("b"))
	f.part = heldPart
	f.drive(t, func() bool { return len(f.running()) == 2 })
	if _, err := f.s.PauseProject(context.Background(), testRepo, "stop"); err != nil {
		t.Fatal(err)
	}
	f.drive(t, func() bool { return !f.record().busy() })
	f.ticks(5)
	if got := f.running(); len(got) != 2 {
		t.Fatalf("runs of a paused project: %v", got)
	}
	f.savedWork(t, "a", "b")
}

// Without the agent runtime a task in parts stops and says why.
func TestRuntimeTurnedOffInTheMiddleOfAPlan(t *testing.T) {
	f := newParts(t, testPart("a"), testPart("b"))
	f.part = heldPart
	f.drive(t, func() bool { return len(f.running()) == 2 })
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	f.start(t)
	for range 20 {
		f.s.Tick(context.Background())
	}
	r := f.record()
	var left []string
	for _, p := range r.Plan.Parts {
		if x := p.Work.Active; x != nil {
			left = append(left, p.ID+" "+x.Phase)
		}
	}
	if !f.blocked() || r.BlockedReason != reasonPlanNeedsRuntime || len(f.running()) != 2 {
		t.Fatalf("blocked=%v reason=%q runs=%v active=%v", f.blocked(), r.BlockedReason, f.running(), left)
	}
}

// An issue that disappears from GitHub stops the runs of its parts.
func TestVanishedIssueStopsTheParts(t *testing.T) {
	f := newParts(t, testPart("a"), testPart("b"))
	f.part = heldPart
	f.drive(t, func() bool { return len(f.running()) == 2 })
	d := f.detail(t)
	if d.Item.WorkStatus == nil || d.Item.WorkStatus.Label != "2 agentes trabalhando, 0 de 2 partes juntadas" {
		t.Fatalf("card: %+v", d.Item.WorkStatus)
	}
	f.f.issueMissing = true
	f.drive(t, func() bool { return !f.record().busy() })
	f.ticks(3)
	if got := f.running(); len(got) != 2 {
		t.Fatalf("runs of a vanished issue: %v", got)
	}
}
