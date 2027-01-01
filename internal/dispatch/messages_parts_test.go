package dispatch

import (
	"strings"
	"sync/atomic"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

// The conversation of a task in parts: a message reaches the run of its part, and nothing else stops for it.

// holdParts makes every part wait in its run until "go on".
func holdParts(f *partsFixture) *atomic.Bool {
	var free atomic.Bool
	f.part = func(id string, _ seenRun) *step {
		if free.Load() {
			return nil
		}
		return &step{running: true, files: map[string]string{id + "-half.txt": "half of " + id + "\n"}}
	}
	return &free
}

func (f *partsFixture) unit(id string) *execution {
	r := f.record()
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	return r.part(id).Work.Active
}

func (f *partsFixture) atWork(t *testing.T, ids ...string) {
	t.Helper()
	f.drive(t, func() bool {
		for _, id := range ids {
			if x := f.unit(id); x == nil || x.Phase != "running" {
				return false
			}
		}
		return true
	})
}

func (f *partsFixture) tell(t *testing.T, id, to, mode, text string, scope bool) (int, board.Message) {
	t.Helper()
	code, m, _ := f.write(t, map[string]any{"id": id, "to": to, "mode": mode, "text": text, "changes_scope": scope})
	return code, m
}

func TestMessageReachesARunningPart(t *testing.T) {
	f := newParts(t, testPart("a"), testPart("b"))
	b := withInbox(t, f.agentFixture)
	holdParts(f)
	f.atWork(t, "a", "b")
	run, other := f.unit("a").ID, f.unit("b").ID
	code, m := f.tell(t, "m1", "a", "guide", "Keep the old total.", false)
	if code != 202 || m.State != board.MessageSent || m.RunID != run {
		t.Fatalf("recorded: %d %+v", code, m)
	}
	b.set(board.MessageDelivered)
	f.ticks(3)
	if len(b.of(run)) != 1 || len(b.of(other)) != 0 || f.message(t, "m1").State != board.MessageDelivered {
		t.Fatalf("a got %v, b got %v, message %+v", b.of(run), b.of(other), f.message(t, "m1"))
	}
	if code, _ := f.tell(t, "m2", "engineer", "guide", "Who reads this?", false); code != 409 {
		t.Fatalf("no Engineer of the whole task is at work: %d", code)
	}
	if code, _ := f.tell(t, "m3", "zz", "guide", "Nobody.", false); code != 400 {
		t.Fatalf("unknown part: %d", code)
	}
}

func TestMessagePausesOnlyItsPart(t *testing.T) {
	f := newParts(t, testPart("a"), testPart("b"))
	withInbox(t, f.agentFixture)
	free := holdParts(f)
	f.atWork(t, "a", "b")
	first, other := f.unit("a").ID, f.unit("b").ID
	if code, _ := f.tell(t, "m1", "a", "pause", "Use the other format.", false); code != 202 {
		t.Fatal(code)
	}
	f.drive(t, func() bool { x := f.unit("a"); return x != nil && x.ID != first && x.Phase == "running" })
	if x := f.unit("b"); x == nil || x.ID != other || x.Stopped {
		t.Fatalf("the other part was touched: %+v", x)
	}
	var again seenRun
	for _, run := range f.agents.seen() {
		if run.id == f.unit("a").ID {
			again = run
		}
	}
	if !strings.Contains(instructions(again.prompt), "Use the other format.") {
		t.Fatalf("the next run has no instruction:\n%s", again.prompt)
	}
	p := f.record().part("a")
	if p.Returns != 0 || len(p.Work.AgentChanges) != 0 || f.blocked() || p.Work.branchHead() == "" {
		t.Fatalf("a pause is no failure and saves the work: %+v", p)
	}
	free.Store(true)
	f.end(f.unit("a").ID)
	f.end(other)
	f.drive(t, func() bool { return f.current("review") })
}

func TestMessageChangesTheScopeOfATaskInParts(t *testing.T) {
	f := newParts(t, testPart("a"), testPart("b"))
	withInbox(t, f.agentFixture)
	free := holdParts(f)
	f.atWork(t, "a", "b")
	if code, _ := f.tell(t, "m1", "lead", "guide", "It also needs an export.", true); code != 202 {
		t.Fatal(code)
	}
	free.Store(true)
	f.agents.script(cliHermes, step{summary: planSummary(testPart("c"), testPart("d"))})
	f.drive(t, func() bool { return f.current("refining") && f.record().LeadDone && !f.record().busy() })
	r := f.record()
	if r.ReadyDigest != "" || f.blocked() {
		t.Fatalf("the change needs a new approval: %+v", r)
	}
	f.f.labelStage("ready", testOwner)
	f.drive(t, func() bool { return f.current("review") })
	if got := f.states(); len(got) != 2 || got["c"] != board.PartJoined || got["d"] != board.PartJoined {
		t.Fatalf("the new plan: %v", got)
	}
}

func TestMessageForAPartThatEnded(t *testing.T) {
	f := newParts(t, testPart("a"), testPart("b", "a"))
	withInbox(t, f.agentFixture)
	held := make(chan struct{})
	f.part = func(id string, _ seenRun) *step {
		if id == "b" {
			select {
			case <-held:
			default:
				return &step{running: true, files: map[string]string{"b.txt": "work\n"}}
			}
		}
		return nil
	}
	f.atWork(t, "b")
	if code, _ := f.tell(t, "m1", "a", "guide", "Too late.", false); code != 409 {
		t.Fatalf("a joined part takes no message: %d", code)
	}
	close(held)
	f.end(f.unit("b").ID)
	f.drive(t, func() bool { return f.current("review") })
}

// A failed part reads what the owner wrote when the Lead returns it, and the Lead hears that the owner wrote.
func TestMessageForAFailedPartGoesThroughTheLead(t *testing.T) {
	f := newParts(t, testPart("a"), testPart("b"))
	withInbox(t, f.agentFixture)
	// The other part keeps the task going meanwhile.
	f.part = func(id string, run seenRun) *step {
		if id == "b" {
			return &step{running: true, files: map[string]string{"b.txt": "work\n"}}
		}
		if strings.Contains(instructions(run.prompt), "Use CSV.") {
			return &step{files: map[string]string{"a.csv": "work\n"}}
		}
		return nil
	}
	wrote, stopped := false, false
	f.turn = func(prompt string) []board.LeadAction {
		switch {
		case strings.Contains(prompt, "The owner wrote to part a"):
			return []board.LeadAction{{Action: "return", Part: "a", Text: "Follow the owner."}}
		case !wrote && !stopped:
			stopped = true
			return []board.LeadAction{{Action: "stop", Part: "a", Text: "Wait."}}
		}
		return nil
	}
	f.drive(t, func() bool {
		x := f.unit("b")
		return f.states()["a"] == board.PartFailed && x != nil && x.Phase == "running"
	})
	wrote = true
	if code, m := f.tell(t, "m1", "a", "guide", "Use CSV.", false); code != 202 || m.State != board.MessageNextRun {
		t.Fatalf("%d %+v", code, m)
	}
	f.drive(t, func() bool { return f.states()["a"] == board.PartJoined })
	f.end(f.unit("b").ID)
	f.drive(t, func() bool { return f.current("review") })
	if f.message(t, "m1").State != board.MessageDelivered {
		t.Fatalf("message: %+v", f.message(t, "m1"))
	}
}

func TestLeadMessageIsRecordedAndARefusalDoesNotHoldTheNext(t *testing.T) {
	f := newParts(t, testPart("a"), testPart("b"))
	withInbox(t, f.agentFixture)
	holdParts(f)
	f.atWork(t, "a", "b")
	f.s.mu.Lock()
	r := f.s.state.data.Items[key(testRepo, 12)]
	c, err := f.s.readCard(t.Context(), testRepo, 12)
	if err != nil {
		t.Fatal(err)
	}
	r.Plan.Outbox = []board.Message{{ID: "bad", From: fromLead, To: "gone", Mode: modeGuide, Text: "x"}}
	done, err := f.s.applyLeadActions(t.Context(), c, r, "turn", "run1", "", []board.LeadAction{{Action: "message", Part: "b", Text: "Same date format as a."}})
	left := len(r.Plan.Outbox)
	f.s.mu.Unlock()
	if err != nil || done[0].Refused != "" || left != 0 {
		t.Fatalf("%v %+v left=%d", err, done, left)
	}
	m := f.message(t, "run1-0")
	if m.From != "lead" || m.To != "b" || m.State != board.MessageSent {
		t.Fatalf("message: %+v", m)
	}
}

func TestPlanPartCannotTakeTheNameOfAMessageTarget(t *testing.T) {
	for _, id := range []string{"lead", "engineer", "owner"} {
		if problems := checkParts([]board.PartSpec{testPart(id), testPart("b")}); len(problems) != 1 || !strings.Contains(problems[0].Problem, "reservado") {
			t.Fatalf("%s: %+v", id, problems)
		}
	}
}
