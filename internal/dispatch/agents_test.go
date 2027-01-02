package dispatch

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var (
	claudeEntry = AgentEntry{cliClaude, "anthropic", "claude-sonnet-5-6"}
	codexEntry  = AgentEntry{cliCodex, "openai", "gpt-6.2-sol"}
	piEntry     = AgentEntry{cliPi, "zai", "zai/glm-5.4"}
)

// Quota, login or provider: change at once, and the next agent gets the saved work and the factory's note.
func TestAgentChangesAtOnceOnProviderFailures(t *testing.T) {
	for _, kind := range []string{"quota", "login", "provider"} {
		t.Run(kind, func(t *testing.T) {
			f := newAgentFixture(t)
			f.agents.script(cliClaude, step{failure: kind, files: map[string]string{"half.txt": "started\n"}})
			ready(f.fixture, "bug", testOwner)
			f.until(t, f.delivered)
			if got := f.ran("engineer"); !slices.Equal(got, []string{cliClaude, cliCodex}) {
				t.Fatalf("engineer runs: %v", got)
			}
			if files := f.branchFiles(t); !slices.Contains(files, "half.txt") {
				t.Fatalf("the work of the failed run was lost: %v", files)
			}
			prompt := f.lastPrompt("engineer")
			for _, want := range []string{"Factory note about the previous run", "Claude Code", savedNew, "Last test result"} {
				if !strings.Contains(prompt, want) {
					t.Errorf("takeover note without %q", want)
				}
			}
			runs := f.detail(t).Runs
			if runs[0].State != "failed" || runs[0].FailureKind != kind || runs[0].NextStep != "change" || runs[0].WorkSaved == nil || !*runs[0].WorkSaved {
				t.Fatalf("failed run: %+v", runs[0])
			}
			if runs[1].CLI != cliCodex || !strings.Contains(runs[1].TookOverFrom, "Claude Code") || runs[1].TakeoverReason == "" {
				t.Fatalf("takeover not recorded: %+v", runs[1])
			}
			if f.blocked() {
				t.Fatal("a change of agent must not block the item")
			}
		})
	}
}

// An agent that hung, looped or did not deliver is tried once more, then changed.
func TestAgentIsTriedTwiceThenChanged(t *testing.T) {
	cases := map[string]step{
		"silent":      {failure: "agent", stop: "silent"},
		"loop":        {failure: "agent", stop: "loop"},
		"no_delivery": {failure: "agent", stop: "no_delivery"},
		"timeout":     {failure: "agent", stop: "timeout"},
		"bad answer":  {summary: "I think it is done"},
	}
	for name, failure := range cases {
		t.Run(name, func(t *testing.T) {
			f := newAgentFixture(t)
			first, second := failure, failure
			first.files = map[string]string{"one.txt": "1\n"}
			second.files = map[string]string{"two.txt": "2\n"}
			f.agents.script(cliClaude, first, second)
			ready(f.fixture, "bug", testOwner)
			f.until(t, f.delivered)
			if got := f.ran("engineer"); !slices.Equal(got, []string{cliClaude, cliClaude, cliCodex}) {
				t.Fatalf("engineer runs: %v", got)
			}
			files := f.branchFiles(t)
			if !slices.Contains(files, "one.txt") || !slices.Contains(files, "two.txt") {
				t.Fatalf("work lost: %v", files)
			}
			runs := f.detail(t).Runs
			if runs[0].NextStep != "retry" || runs[1].NextStep != "change" {
				t.Fatalf("next steps: %q %q", runs[0].NextStep, runs[1].NextStep)
			}
		})
	}
}

// A successful answer without any change is not a delivery either.
func TestAgentWithoutChangesIsTriedTwiceThenChanged(t *testing.T) {
	f := newAgentFixture(t)
	nothing := step{summary: engineerOutput}
	f.agents.script(cliClaude, nothing, nothing)
	ready(f.fixture, "bug", testOwner)
	f.until(t, f.delivered)
	if got := f.ran("engineer"); !slices.Equal(got, []string{cliClaude, cliClaude, cliCodex}) {
		t.Fatalf("engineer runs: %v", got)
	}
}

// Memory and factory failures are not the agent's: nothing changes, and the owner's retry uses the same agent.
func TestAgentStaysOnInfrastructureFailures(t *testing.T) {
	for name, failure := range map[string]step{"memory": {failure: "infra", stop: "out_of_memory"}, "missing tool": {failure: "infra"}} {
		t.Run(name, func(t *testing.T) {
			f := newAgentFixture(t)
			// codex is the agent at work when the factory fails, not the first choice.
			f.agents.script(cliClaude, step{failure: "quota", retryAt: time.Now().Add(2 * time.Second).Unix()})
			failure.files = map[string]string{"half.txt": "x\n"}
			f.agents.script(cliCodex, failure)
			ready(f.fixture, "bug", testOwner)
			f.until(t, f.blocked)
			time.Sleep(2100 * time.Millisecond) // Claude's quota returns: still no reason to leave Codex
			f.ticks(3)
			if got := f.ran("engineer"); !slices.Equal(got, []string{cliClaude, cliCodex}) {
				t.Fatalf("engineer runs before the retry: %v", got)
			}
			if problem := f.detail(t).Problem; problem == nil || problem.Type != ProblemInfrastructure {
				t.Fatalf("problem: %+v", problem)
			}
			if !slices.Contains(f.branchFiles(t), "half.txt") {
				t.Fatal("work lost")
			}
			if code := f.api(t, "POST", "/api/v1/items/"+testRepo+"/12/retry", "{}", nil); code != 202 {
				t.Fatalf("retry: %d", code)
			}
			f.until(t, f.delivered)
			if got := f.ran("engineer"); !slices.Equal(got, []string{cliClaude, cliCodex, cliCodex}) {
				t.Fatalf("engineer runs: %v", got)
			}
		})
	}
}

// A decision the agent needs goes to the owner, not to another agent.
func TestAgentQuestionAsksTheOwner(t *testing.T) {
	f := newAgentFixture(t)
	f.agents.script(cliClaude, step{files: map[string]string{"half.txt": "x\n"},
		summary: `{"role":"engineer","summary":"Waiting","tests_run":[],"risks":[],"blocked":true,"blocked_reason":"Which of the two formats should be kept?"}`})
	ready(f.fixture, "bug", testOwner)
	f.until(t, f.blocked)
	f.ticks(3)
	if got := f.ran("engineer"); !slices.Equal(got, []string{cliClaude}) {
		t.Fatalf("engineer runs: %v", got)
	}
	d := f.detail(t)
	if d.BlockedReason == nil || !strings.Contains(*d.BlockedReason, "two formats") || !slices.Contains(f.branchFiles(t), "half.txt") {
		t.Fatalf("question or work lost: %+v", d.BlockedReason)
	}
	run := d.Runs[len(d.Runs)-1]
	if code := f.api(t, "POST", "/api/v1/items/"+testRepo+"/12/answer", `{"answer":"Keep the first","run_id":"`+run.ID+`"}`, nil); code != 202 {
		t.Fatalf("answer: %d", code)
	}
	f.until(t, f.delivered)
	if !strings.Contains(f.lastPrompt("engineer"), "Keep the first") {
		t.Fatal("the answer did not reach the agent")
	}
}

// A run that used its tokens goes to the owner: no retry and no other agent.
func TestAgentTokenLimitGoesToTheOwner(t *testing.T) {
	f := newAgentFixture(t)
	f.agents.script(cliClaude, step{failure: "agent", stop: "token_limit", files: map[string]string{"half.txt": "x\n"}})
	ready(f.fixture, "bug", testOwner)
	f.until(t, f.blocked)
	f.ticks(4)
	if got := f.ran("engineer"); !slices.Equal(got, []string{cliClaude}) {
		t.Fatalf("engineer runs: %v", got)
	}
	if !slices.Contains(f.branchFiles(t), "half.txt") {
		t.Fatal("work lost")
	}
}

// Tests that keep failing go back to the Lead for a new plan, and after that the item stops as before.
func TestAgentFailingTestsGoBackToTheLead(t *testing.T) {
	f := newAgentFixture(t)
	f.f.checksFail = true
	f.s.cfg.DailyRuns = 100
	ready(f.fixture, "bug", testOwner)
	f.until(t, func() bool { return len(f.ran("lead")) == 1 })
	if got := len(f.ran("engineer")); got != 4 {
		t.Fatalf("engineer runs before the new plan: %d", got)
	}
	prompt := f.lastPrompt("lead")
	if !strings.Contains(prompt, "keeps failing its checks") {
		t.Fatalf("the Lead was not told why: %s", prompt)
	}
	f.until(t, func() bool { return len(f.ran("engineer")) == 5 })
	if !strings.Contains(f.f.i.Body, "## Specification") {
		t.Fatal("no new specification")
	}
	f.until(t, func() bool { return len(f.ran("lead")) == 2 })
	f.until(t, f.blocked)
	f.ticks(1)
	if got := len(f.ran("lead")); got != maxReplans {
		t.Fatalf("new plans: %d, want %d", got, maxReplans)
	}
	if reason := f.detail(t).BlockedReason; reason == nil || *reason != reasonRevisions {
		t.Fatalf("blocked reason: %v", reason)
	}
	if strings.Count(f.f.i.Body, specMarker) != 1 {
		t.Fatal("the old specification stayed in the issue")
	}
}

func TestAgentAllOutOfQuotaWaitsAndContinues(t *testing.T) {
	f := newAgentFixture(t)
	back := time.Now().Add(3 * time.Second).Unix()
	f.agents.script(cliClaude, step{failure: "quota", retryAt: back, files: map[string]string{"a.txt": "a\n"}})
	f.agents.script(cliCodex, step{failure: "quota", retryAt: back + 3600, files: map[string]string{"b.txt": "b\n"}})
	f.agents.script(cliPi, step{failure: "quota", files: map[string]string{"c.txt": "c\n"}})
	ready(f.fixture, "bug", testOwner)
	f.until(t, func() bool { d := f.detail(t); return d.WorkStatus != nil && d.WorkStatus.WaitKind == "agent" })
	d := f.detail(t)
	if f.blocked() || d.Blocked {
		t.Fatal("waiting for quota is not a block")
	}
	for _, want := range []string{"Claude Code", "Codex", "pi", "cota esgotada"} {
		if !strings.Contains(d.WorkStatus.Label, want) {
			t.Errorf("wait without %q: %s", want, d.WorkStatus.Label)
		}
	}
	f.restart(t) // the quota holds survive a restart
	f.ticks(3)
	if got := f.ran("engineer"); len(got) != 3 {
		t.Fatalf("a held CLI got work after the restart: %v", got)
	}
	time.Sleep(time.Until(time.Unix(back, 0)) + 100*time.Millisecond)
	f.until(t, f.delivered)
	if got := f.ran("engineer"); !slices.Equal(got, []string{cliClaude, cliCodex, cliPi, cliClaude}) {
		t.Fatalf("Claude did not return to its place: %v", got)
	}
	files := f.branchFiles(t)
	for _, want := range []string{"a.txt", "b.txt", "c.txt"} {
		if !slices.Contains(files, want) {
			t.Errorf("work lost: %s not in %v", want, files)
		}
	}
}

func TestAgentRestartInTheMiddleOfATakeover(t *testing.T) {
	f := newAgentFixture(t)
	f.agents.script(cliClaude, step{failure: "quota", files: map[string]string{"half.txt": "x\n"}})
	ready(f.fixture, "bug", testOwner)
	f.until(t, func() bool { r := f.record12(); return r != nil && r.Active != nil && r.Active.Phase == "salvage" })
	f.restart(t) // before the work is saved
	f.until(t, func() bool { r := f.record12(); return r.Active == nil && len(r.AgentQueue) == 1 })
	f.restart(t) // saved, and the next agent not started
	f.until(t, f.delivered)
	if got := f.ran("engineer"); !slices.Equal(got, []string{cliClaude, cliCodex}) {
		t.Fatalf("engineer runs: %v", got)
	}
	if !slices.Contains(f.branchFiles(t), "half.txt") || !strings.Contains(f.lastPrompt("engineer"), savedNew) {
		t.Fatal("the takeover lost the work")
	}
}

// Work that would not pass a delivery is not kept, and the run says so.
func TestAgentSavedWorkMustPassTheDeliveryChecks(t *testing.T) {
	secret := "-----BEGIN PRIVATE KEY-----\nMIIfake\n-----END PRIVATE KEY-----\n"
	cases := map[string]map[string]string{
		"secret":    {"key.txt": secret, "fine.txt": "x\n"},
		"protected": {".github/workflows/x.yml": "on: push\n", "fine.txt": "x\n"},
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			f := newAgentFixture(t)
			f.agents.script(cliClaude, step{failure: "quota", files: files})
			ready(f.fixture, "bug", testOwner)
			f.until(t, f.delivered)
			for _, file := range f.branchFiles(t) {
				if file == "fine.txt" || file == "key.txt" || file == ".github/workflows/x.yml" {
					t.Errorf("rejected work reached the branch: %s", file)
				}
			}
			run := f.detail(t).Runs[0]
			if run.WorkSaved == nil || *run.WorkSaved || !strings.HasPrefix(run.WorkNote, "O trabalho não foi guardado") {
				t.Fatalf("the run does not say the work was dropped: %+v", run)
			}
			if !strings.Contains(f.lastPrompt("engineer"), savedRejected) {
				t.Fatal("the next agent was not told")
			}
		})
	}
}

// The Reviewer never comes from a company that wrote part of the change, whoever finished it. A takeover that
// would use up the last independent reviewer waits until another independent reviewer is usable.
func TestAgentReviewerIsNeverAnAuthor(t *testing.T) {
	f := newAgentFixture(t)
	f.f.checksPass = true
	f.choose(t, "reviewer", claudeEntry, codexEntry, piEntry)
	f.agents.script(cliClaude, step{failure: "quota", files: map[string]string{"half.txt": "x\n"}})
	f.agents.set(cliPi, func(c *cliStatus) { c.SignedIn = false })
	ready(f.fixture, "bug", testOwner)
	f.until(t, func() bool { d := f.detail(t); return d.Stage == "in-progress" && d.WorkStatus.WaitKind == "agent" })
	label := f.detail(t).WorkStatus.Label
	if !strings.Contains(label, "não sobra revisor independente") || !strings.Contains(label, "openai") || !strings.Contains(label, "sem login") {
		t.Fatalf("wait reason: %s", label)
	}
	if got := f.ran("engineer"); !slices.Equal(got, []string{cliClaude}) {
		t.Fatalf("codex took over and broke the reviewer reservation: %v", got)
	}
	if got := f.ran("reviewer"); len(got) != 0 {
		t.Fatalf("an author reviewed: %v", got)
	}
	f.agents.set(cliPi, func(c *cliStatus) { c.SignedIn = true })
	f.until(t, func() bool { return len(f.ran("reviewer")) == 1 })
	if got := f.ran("engineer"); !slices.Equal(got, []string{cliClaude, cliCodex}) {
		t.Fatalf("engineer: %v", got)
	}
	if got := f.ran("reviewer"); !slices.Equal(got, []string{cliPi}) {
		t.Fatalf("reviewer: %v", got)
	}
}

func TestAgentEligibility(t *testing.T) {
	f := newAgentFixture(t)
	f.f.checksPass = true
	f.agents.set(cliAGY, func(c *cliStatus) { c.CheckOK, c.CheckError = false, "model unavailable" })
	f.agents.set(cliClaude, func(c *cliStatus) { c.Available = false })
	ready(f.fixture, "bug", testOwner)
	f.until(t, func() bool { return len(f.ran("reviewer")) == 1 })
	if got := f.ran("engineer"); !slices.Equal(got, []string{cliCodex}) {
		t.Fatalf("engineer: %v", got)
	}
	// Codex wrote it, so pi reviews when agy cannot.
	if got := f.ran("reviewer"); !slices.Equal(got, []string{cliPi}) {
		t.Fatalf("reviewer: %v", got)
	}
	p := f.payload(t)
	if entry := p.role("reviewer").Entries[0]; entry.Eligible || !strings.Contains(entry.Reason, "model unavailable") {
		t.Fatalf("agy reason: %+v", entry)
	}
	if entry := p.role("engineer").Entries[0]; entry.Eligible || entry.Reason != "indisponível no servidor" {
		t.Fatalf("claude reason: %+v", entry)
	}
	capacity := f.s.AgentCapacity()
	if len(capacity) != len(runtimeCLIs) || capacity[1].MaxRuns != 2 || capacity[0].Eligible {
		t.Fatalf("capacity: %+v", capacity)
	}
}

// A configuration saved during a run does not change the item that is running.
func TestAgentConfigurationChangedDuringARun(t *testing.T) {
	f := newAgentFixture(t)
	f.agents.script(cliClaude, step{running: true, files: map[string]string{"half.txt": "x\n"}})
	ready(f.fixture, "bug", testOwner)
	f.until(t, func() bool { return len(f.ran("engineer")) == 1 })
	f.choose(t, "engineer", piEntry)
	f.choose(t, "reviewer", codexEntry)
	f.f.checksPass = true
	f.agents.mu.Lock()
	id := f.agents.runs[0].id
	f.agents.results[id] = result{State: "failed", FailureKind: "quota", UsageKnown: true, CLI: cliClaude}
	f.agents.mu.Unlock()
	f.until(t, func() bool { return len(f.ran("reviewer")) == 1 })
	if got := f.ran("engineer"); !slices.Equal(got, []string{cliClaude, cliCodex}) {
		t.Fatalf("the running item did not keep its configuration: %v", got)
	}
	// agy is the first Reviewer the item started with; the order saved meanwhile had only codex, an author.
	if got := f.ran("reviewer"); !slices.Equal(got, []string{cliAGY}) {
		t.Fatalf("the review did not keep its configuration: %v", got)
	}
}

// A server with no room keeps the run in the queue: nothing fails and no agent changes.
func TestAgentNoRoomWaitsInTheQueue(t *testing.T) {
	f := newAgentFixture(t)
	f.agents.setFull(true)
	ready(f.fixture, "bug", testOwner)
	f.until(t, func() bool { d := f.detail(t); return d.Run != nil && d.Run.QueueNote != "" })
	f.ticks(4)
	d := f.detail(t)
	if len(d.Runs) != 1 || d.Runs[0].State != "queued" || d.WorkStatus.WaitKind != "queued" || !strings.Contains(d.WorkStatus.Label, "espaço") {
		t.Fatalf("queued run: %+v %+v", d.Runs, d.WorkStatus)
	}
	f.agents.setFull(false)
	// Then the server accepts the run and finds no room when it starts it.
	f.agents.script(cliClaude, step{failure: "infra", stop: "no_room"})
	f.until(t, f.delivered)
	if got := f.ran("engineer"); !slices.Equal(got, []string{cliClaude, cliClaude}) {
		t.Fatalf("engineer runs: %v", got)
	}
	runs := f.detail(t).Runs
	if len(runs) != 1 || runs[0].State != "succeeded" || runs[0].TookOverFrom != "" {
		t.Fatalf("a wait for room was counted: %+v", runs)
	}
	day := time.Now().UTC().Format(time.DateOnly)
	if got := f.s.state.data.Days[day].Runs; got != 1 {
		t.Fatalf("runs counted today: %d, want only the run that worked", got)
	}
}

func TestAgentLimitsHandTheTaskToTheOwner(t *testing.T) {
	t.Run("changes", func(t *testing.T) {
		f := newAgentFixture(t)
		f.s.cfg.AgentChangeLimit = 1
		f.agents.script(cliClaude, step{failure: "quota"})
		f.agents.script(cliCodex, step{failure: "login"})
		ready(f.fixture, "bug", testOwner)
		f.until(t, f.blocked)
		f.ticks(1)
		if got := f.ran("engineer"); !slices.Equal(got, []string{cliClaude, cliCodex}) {
			t.Fatalf("engineer runs: %v", got)
		}
		d := f.detail(t)
		if d.BlockedReason == nil || !strings.HasPrefix(*d.BlockedReason, reasonAgentChanges) || d.Problem.Type != ProblemDecision {
			t.Fatalf("blocked: %v %+v", d.BlockedReason, d.Problem)
		}
		if code := f.api(t, "POST", "/api/v1/items/"+testRepo+"/12/retry", "{}", nil); code != 202 {
			t.Fatalf("retry: %d", code)
		}
		f.until(t, f.delivered)
	})
	t.Run("every agent failed", func(t *testing.T) {
		f := newAgentFixture(t)
		f.s.cfg.AgentChangeLimit = 10
		stuck := step{failure: "agent", stop: "silent"}
		for _, cli := range []string{cliClaude, cliCodex, cliPi} {
			f.agents.script(cli, stuck, stuck)
		}
		ready(f.fixture, "bug", testOwner)
		f.until(t, f.blocked)
		f.ticks(1)
		if reason := f.detail(t).BlockedReason; reason == nil || *reason != reasonNoAgentLeft {
			t.Fatalf("blocked: %v", reason)
		}
		if got := len(f.ran("engineer")); got != 6 {
			t.Fatalf("engineer runs: %d", got)
		}
	})
	t.Run("tokens", func(t *testing.T) {
		f := newAgentFixture(t)
		f.s.cfg.RunTokenReserve = 100
		f.s.cfg.TaskTokenLimit = 500
		f.agents.script(cliClaude, step{failure: "agent", stop: "silent"})
		f.agents.script(cliClaude, step{failure: "agent", stop: "silent"})
		ready(f.fixture, "bug", testOwner)
		f.until(t, f.blocked)
		f.ticks(1)
		runs := f.agents.seen()
		// Each run used 350 tokens: the second one only got what was left, and there is no third.
		if len(runs) != 2 || runs[0].tokenLimit != 500 || runs[1].tokenLimit != 150 {
			t.Fatalf("runs: %+v", runs)
		}
		if reason := f.detail(t).BlockedReason; reason == nil || !strings.HasPrefix(*reason, reasonTaskTokens) {
			t.Fatalf("blocked: %v", reason)
		}
	})
}

// The first Lead is a Hermes choice; a provider it refuses moves the work to the next one.
func TestAgentHermesLeadAndItsFallback(t *testing.T) {
	f := newAgentFixture(t)
	f.agents.script(cliHermes, step{failure: "unavailable"})
	f.until(t, func() bool { return strings.Contains(f.f.i.Body, "## Acceptance criteria") })
	runs := f.agents.seen()
	if len(runs) != 2 || runs[0].model != "glm-5.4" || runs[1].model != "MiniMax-M4" || !runs[1].hermes {
		t.Fatalf("lead runs: %+v", runs)
	}
}

// Saved choices of the Hermes-only dispatcher are kept, and its file is not touched.
func TestAgentMigratesSavedModels(t *testing.T) {
	f := newFixture(t)
	old := `{"roles":{"lead":{"models":[{"provider":"openai-codex","model":"gpt-6.2-sol"},{"provider":"claude-subscription-directsdk-experimental","model":"claude-sonnet-5-6"}],"version":1},"engineer":{"models":[{"provider":"claude-subscription-directsdk-experimental","model":"claude-opus-5-6"},{"provider":"openai-codex","model":"gpt-6.2-sol"},{"provider":"minimax","model":"MiniMax-M4"}],"version":3},"reviewer":{"models":[{"provider":"kilo","model":"qwen/qwen3.8-flash"}],"version":1}}}`
	path := filepath.Join(f.cfg.StateDir, modelsFileName)
	if err := os.WriteFile(path, []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	f.start(t)
	agents := &agentFixture{fixture: f, agents: newFakeAgents(t, f.cfg.Workspaces)}
	agents.connectServers(t)
	p := agents.payload(t)
	entries := func(role string) []AgentEntry {
		var out []AgentEntry
		for _, e := range p.role(role).Entries {
			out = append(out, e.AgentEntry)
		}
		return out
	}
	want := []AgentEntry{{cliClaude, "anthropic", "claude-opus-5-6"}, {cliCodex, "openai", "gpt-6.2-sol"}, {cliHermes, "minimax", "MiniMax-M4"}}
	if !slices.Equal(entries("engineer"), want) || !p.role("engineer").Customized {
		t.Fatalf("engineer: %+v", entries("engineer"))
	}
	if !slices.Equal(entries("reviewer"), []AgentEntry{{cliHermes, "kilo", "qwen/qwen3.8-flash"}}) {
		t.Fatalf("reviewer: %+v", entries("reviewer"))
	}
	// The Lead's Codex choice stays in Hermes; the Claude login only exists in Claude Code now.
	if !slices.Equal(entries("lead"), []AgentEntry{{cliHermes, "openai-codex", "gpt-6.2-sol"}, {cliClaude, "anthropic", "claude-sonnet-5-6"}}) {
		t.Fatalf("lead: %+v", entries("lead"))
	}
	if !slices.Equal(entries(roleHousekeeper), defaultAgentEntries[roleHousekeeper]) {
		t.Fatalf("housekeeper: %+v", entries(roleHousekeeper))
	}
	// A saved choice wins over the old file from then on, also after a restart.
	agents.choose(t, "engineer", piEntry)
	if got := agents.payload(t).role("engineer"); got.Entries[0].AgentEntry != piEntry {
		t.Fatalf("saved choice: %+v", got.Entries)
	}
	if code := agents.api(t, "PUT", "/api/v1/models/engineer", `{"models":[{"provider":"minimax","model":"MiniMax-M4"}],"version":3}`, nil); code != 409 {
		t.Fatalf("legacy write: %d", code)
	}
	if kept, err := os.ReadFile(path); err != nil || string(kept) != old {
		t.Fatalf("models.json changed: %s %v", kept, err)
	}
}

func TestAgentScreenAPI(t *testing.T) {
	f := newAgentFixture(t)
	f.ticks(1)
	p := f.payload(t)
	if !p.Enabled || len(p.CLIs) != len(runtimeCLIs)+1 || len(p.Roles) != len(agentRoles) {
		t.Fatalf("payload: %+v", p)
	}
	if p.CLIs[0].Renew != "aitown agent login claude" {
		t.Fatalf("renew command: %+v", p.CLIs[0])
	}
	// A model never tested warns, and does not keep the CLI out.
	if entry := p.role("engineer").Entries[0]; !entry.Eligible || entry.Warning == "" {
		t.Fatalf("untested model: %+v", entry)
	}
	var out agentTestResult
	if code := f.api(t, "POST", "/api/v1/clis/roles/engineer/test", `{"entry":{"cli":"claude","provider":"anthropic","model":"broken-model"}}`, &out); code != 200 || out.Status != "failed" {
		t.Fatalf("failed test: %d %+v", code, out)
	}
	if code := f.api(t, "POST", "/api/v1/clis/roles/engineer/test", `{"entry":{"cli":"claude","provider":"openai","model":"x"}}`, nil); code != 400 {
		t.Fatalf("invalid entry: %d", code)
	}
	for name, body := range map[string]string{
		"hermes claude login": `{"entries":[{"cli":"hermes","provider":"claude-subscription-directsdk-experimental","model":"claude-sonnet-5-6"}],"version":0}`,
		"unknown cli":         `{"entries":[{"cli":"vim","provider":"anthropic","model":""}],"version":0}`,
		"pi without prefix":   `{"entries":[{"cli":"pi","provider":"zai","model":"glm-5.4"}],"version":0}`,
		"empty":               `{"entries":[],"version":0}`,
	} {
		if code := f.api(t, "PUT", "/api/v1/clis/roles/engineer", body, nil); code != 400 {
			t.Errorf("%s: %d", name, code)
		}
	}
	f.choose(t, "engineer", codexEntry, claudeEntry)
	if code := f.api(t, "PUT", "/api/v1/clis/roles/engineer", `{"entries":[{"cli":"codex","provider":"openai","model":""}],"version":0}`, nil); code != 409 {
		t.Fatalf("stale version: %d", code)
	}
	if code := f.api(t, "DELETE", "/api/v1/clis/roles/engineer", `{"version":1}`, nil); code != 200 {
		t.Fatalf("reset: %d", code)
	}
	if got := f.payload(t).role("engineer"); got.Customized || got.Entries[0].AgentEntry != claudeEntry {
		t.Fatalf("after reset: %+v", got)
	}
}

// Without the runtime the dispatcher is the Hermes one.
func TestAgentRuntimeNotConfigured(t *testing.T) {
	f := newFixture(t)
	cookie := loginFixture(t, f)
	w := httpFixture(f, "GET", "/api/v1/clis", "", cookie, true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"enabled":false`) {
		t.Fatalf("clis: %d %s", w.Code, w.Body)
	}
	if code := httpFixture(f, "PUT", "/api/v1/clis/roles/engineer", `{"entries":[],"version":0}`, cookie, true).Code; code != 409 {
		t.Fatalf("write: %d", code)
	}
}

// One message for each change of agent, and none for a retry or for a failure the factory handles.
func TestAgentChangeSendsOneMessage(t *testing.T) {
	base, _, _ := newNotifyFixture(t, nil)
	f := withAgents(t, base)
	f.ticks(0)
	baselineRepo(f.s, testRepo)
	stuck := step{failure: "agent", stop: "silent"}
	f.agents.script(cliClaude, stuck, stuck)
	f.agents.script(cliCodex, step{failure: "login"})
	ready(f.fixture, "bug", testOwner)
	f.until(t, f.delivered)
	var changes, others []string
	for _, message := range drainedQueue(f.s) {
		switch {
		case strings.Contains(message.Text, "Troca de agente"):
			changes = append(changes, message.Text)
		case message.Kind != "moved":
			others = append(others, message.Text)
		}
	}
	if len(changes) != 2 || len(others) != 0 {
		t.Fatalf("changes: %d %q\nothers: %q", len(changes), changes, others)
	}
	if !strings.Contains(changes[0], "ficou sem dar sinal") || !strings.Contains(changes[1], "login") {
		t.Fatalf("reasons: %q", changes)
	}
}
