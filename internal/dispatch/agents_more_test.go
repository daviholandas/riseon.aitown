package dispatch

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

func TestAgentDefaultsMatchFactory(t *testing.T) {
	raw, err := os.ReadFile("../../factory/config/roles.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var registry struct {
		Agents map[string][]struct {
			CLI, Provider, Model string
		}
	}
	if err := yaml.Unmarshal(raw, &registry); err != nil {
		t.Fatal(err)
	}
	if len(registry.Agents) != len(defaultAgentEntries) {
		t.Fatalf("roles: %d in roles.yaml, %d in the dispatcher", len(registry.Agents), len(defaultAgentEntries))
	}
	for _, role := range agentRoles {
		var got []AgentEntry
		for _, e := range registry.Agents[role] {
			got = append(got, AgentEntry{e.CLI, e.Provider, e.Model})
		}
		if !slices.Equal(got, defaultAgentEntries[role]) {
			t.Errorf("%s: roles.yaml %+v, dispatcher %+v", role, got, defaultAgentEntries[role])
		}
		if err := ValidateAgentChain(role, got); err != nil {
			t.Errorf("%s: %v", role, err)
		}
	}
}

// A new plan may end in a request for change: the Lead asks and the owner answers.
func TestAgentNewPlanAsksTheOwner(t *testing.T) {
	f := newAgentFixture(t)
	f.f.checksFail = true
	f.s.cfg.DailyRuns = 100
	f.agents.script(cliHermes, step{summary: `{"role":"architect-lead","summary":"The checks need a service the project does not have","spec_path":null,"spec_markdown":null,"acceptance_criteria":["The checks pass without an external service"],"owner_questions":["May the acceptance criteria drop the external service?"],"readiness":{"goal":"ok","criteria":"ok","verification":"missing","access_and_data":"ok","dependencies":"ok","risks":"ok","size":"ok","checked":["AGENTS.md"],"questions":[{"id":"external-service","topic":"verification","question":"May the acceptance criteria drop the external service?"}]},"sensitive":false,"sensitive_reasons":[],"division_reason":"A tarefa depende de decisão do dono antes de dividir."}`})
	ready(f.fixture, "bug", testOwner)
	f.until(t, func() bool {
		return f.record12().Readiness != nil && f.record12().Readiness.State == board.ReadinessQuestions
	})
	f.ticks(3)
	if len(f.ran("lead")) != 1 || len(f.ran("engineer")) != 4 || f.blocked() || len(f.record12().Readiness.Questions) != 1 || !strings.Contains(f.record12().Readiness.Questions[0].Question, "external service") {
		t.Fatalf("no readiness question: lead %d, engineer %d, readiness %+v", len(f.ran("lead")), len(f.ran("engineer")), f.record12().Readiness)
	}
}

// The owner's answer to a question still reaches the agent that takes over from the one that received it.
func TestAgentTakeoverKeepsTheOwnerAnswer(t *testing.T) {
	f := newAgentFixture(t)
	f.agents.script(cliClaude,
		step{files: map[string]string{"half.txt": "x\n"}, summary: `{"role":"engineer","summary":"Waiting","tests_run":[],"risks":[],"blocked":true,"blocked_reason":"Which of the two formats should be kept?"}`},
		step{failure: "quota"})
	ready(f.fixture, "bug", testOwner)
	f.until(t, f.blocked)
	runs := f.detail(t).Runs
	if code := f.api(t, "POST", "/api/v1/items/"+testRepo+"/12/answer", `{"answer":"Keep the first","run_id":"`+runs[len(runs)-1].ID+`"}`, nil); code != 202 {
		t.Fatalf("answer: %d", code)
	}
	f.until(t, f.delivered)
	if got := f.ran("engineer"); !slices.Equal(got, []string{cliClaude, cliClaude, cliCodex}) {
		t.Fatalf("engineer runs: %v", got)
	}
	if !strings.Contains(f.lastPrompt("engineer"), "Keep the first") {
		t.Fatal("the takeover lost the owner's answer")
	}
}

// A run that finds no room is not a run: the correction it was going to make is still asked for.
func TestAgentNoRoomKeepsTheCorrection(t *testing.T) {
	f := newAgentFixture(t)
	f.agents.script(cliClaude,
		step{files: map[string]string{"half.txt": "x\n"}, summary: "not the contract"},
		step{failure: "infra", stop: "no_room"})
	ready(f.fixture, "bug", testOwner)
	f.until(t, f.delivered)
	seen := f.agents.seen()
	if len(seen) != 3 || seen[1].prompt != seen[2].prompt || !strings.Contains(seen[2].prompt, "not the contract") {
		t.Fatalf("the correction was lost: %d runs", len(seen))
	}
}

// While the server has no room the card says so, and a change of agent is told once however often it waits.
func TestAgentNoRoomDuringATakeover(t *testing.T) {
	base, _, _ := newNotifyFixture(t, nil)
	f := withAgents(t, base)
	f.ticks(0)
	baselineRepo(f.s, testRepo)
	f.agents.script(cliClaude, step{failure: "login", files: map[string]string{"half.txt": "x\n"}})
	f.agents.script(cliCodex, step{failure: "infra", stop: "no_room"}, step{failure: "infra", stop: "no_room"})
	ready(f.fixture, "bug", testOwner)
	f.until(t, f.delivered)
	changes := 0
	for _, message := range drainedQueue(f.s) {
		if strings.Contains(message.Text, "Troca de agente") {
			changes++
		}
	}
	if got := f.ran("engineer"); !slices.Equal(got, []string{cliClaude, cliCodex, cliCodex, cliCodex}) || changes != 1 {
		t.Fatalf("engineer runs %v, change messages %d", got, changes)
	}
	if r := f.record12(); r.AgentChanges["in-progress"] != 1 {
		t.Fatalf("changes counted: %v", r.AgentChanges)
	}

	waiting := newAgentFixture(t)
	noRoomWait = time.Hour
	waiting.agents.script(cliClaude, step{failure: "infra", stop: "no_room"})
	ready(waiting.fixture, "bug", testOwner)
	waiting.until(t, func() bool { r := waiting.record12(); return r != nil && len(r.AgentQueue) == 1 })
	waiting.ticks(3)
	d := waiting.detail(t)
	if d.Blocked || len(d.Runs) != 0 || d.WorkStatus == nil || d.WorkStatus.WaitKind != "agent" || !strings.Contains(d.WorkStatus.Label, "não tem espaço") {
		t.Fatalf("wait for room: %+v %+v", d.Runs, d.WorkStatus)
	}
}

// The Telegram /status command lists the runtime CLIs, and only with the runtime configured.
func TestAgentTelegramStatus(t *testing.T) {
	f := newAgentFixture(t)
	f.agents.set(cliAGY, func(c *cliStatus) { c.SignedIn = false })
	f.ticks(1)
	lines := strings.Join(telegramAgentLines(f.s), "\n")
	for _, want := range []string{"Claude Code: pronta, 0 de 2 em execução", "agy: fora da escolha: sem login"} {
		if !strings.Contains(lines, want) {
			t.Errorf("status without %q: %s", want, lines)
		}
	}
	if got := telegramAgentLines(newFixture(t).s); len(got) != 0 {
		t.Fatalf("CLIs without a runtime: %v", got)
	}
}
