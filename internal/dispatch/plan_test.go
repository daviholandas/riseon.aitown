package dispatch

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

// testPart is a part that writes <id>.txt.
func testPart(id string, deps ...string) board.PartSpec {
	return board.PartSpec{ID: id, Title: "Part " + id, Task: "Do the work of " + id + ".", Files: []string{id + ".txt"},
		Acceptance: []string{id + " works"}, DependsOn: append([]string{}, deps...), TokenBudget: 10000}
}

// planSummary is the answer of a Lead that divides the work.
func planSummary(parts ...board.PartSpec) string {
	var out map[string]any
	if err := json.Unmarshal([]byte(agentSpecOutput), &out); err != nil {
		panic(err)
	}
	out["division_reason"] = "As partes têm arquivos distintos e contrato claro."
	out["plan"] = planSpec{Contract: "Each part writes its own file.", Parts: parts}
	b, err := json.Marshal(out)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func TestPlanRules(t *testing.T) {
	agent := func(cli, provider, model string) *board.Agent {
		return &board.Agent{CLI: cli, Provider: provider, Model: model}
	}
	cases := map[string]struct {
		change func(a, b *board.PartSpec)
		want   string
	}{
		"valid":            {func(a, b *board.PartSpec) {}, ""},
		"repeated id":      {func(a, b *board.PartSpec) { b.ID = "a" }, "repete o id"},
		"unknown id":       {func(a, b *board.PartSpec) { b.DependsOn = []string{"c"} }, "não existe"},
		"itself":           {func(a, b *board.PartSpec) { b.DependsOn = []string{"b"} }, "a própria parte"},
		"cycle":            {func(a, b *board.PartSpec) { a.DependsOn, b.DependsOn = []string{"b"}, []string{"a"} }, "ciclo"},
		"other CLI":        {func(a, b *board.PartSpec) { a.Agent = agent("vim", "x", "") }, "não é permitido"},
		"other provider":   {func(a, b *board.PartSpec) { a.Agent = agent("claude", "openai", "") }, "não é permitido"},
		"pi no model":      {func(a, b *board.PartSpec) { a.Agent = agent("pi", "zai", "") }, "não é permitido"},
		"one provider":     {func(a, b *board.PartSpec) { a.Agent = agent("claude", "", "") }, ""},
		"protected":        {func(a, b *board.PartSpec) { a.Files = []string{".github/workflows/x.yml"} }, "não é um caminho permitido"},
		"outside":          {func(a, b *board.PartSpec) { a.Files = []string{"../x"} }, "não é um caminho permitido"},
		"comment":          {func(a, b *board.PartSpec) { a.Title = "a <!-- hidden" }, "comentário HTML"},
		"same file":        {func(a, b *board.PartSpec) { b.Files = []string{"a.txt"} }, "citam o mesmo arquivo"},
		"same file, later": {func(a, b *board.PartSpec) { b.Files, b.DependsOn = []string{"a.txt"}, []string{"a"} }, ""},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			a, b := testPart("a"), testPart("b")
			test.change(&a, &b)
			parts := []board.PartSpec{a, b}
			problems := checkParts(parts)
			if test.want == "" {
				if len(problems) > 0 {
					t.Fatalf("refused: %+v", problems)
				}
				if parts[0].Agent != nil && parts[0].Agent.Provider != "anthropic" {
					t.Fatalf("provider not filled: %+v", parts[0].Agent)
				}
				return
			}
			if len(problems) == 0 || !strings.Contains(problems[0].Problem, test.want) {
				t.Fatalf("problems: %+v", problems)
			}
		})
	}
	if problems := checkBudgets([]int64{600, 401}, 1000); len(problems) != 1 {
		t.Fatalf("budgets above the task: %+v", problems)
	}
	if problems := checkBudgets([]int64{600, 400}, 1000); len(problems) != 0 {
		t.Fatalf("budgets that fit: %+v", problems)
	}
}

func TestPlanFiles(t *testing.T) {
	matches := map[[2]string]bool{
		{"a/b.go", "a/b.go"}: true, {"a", "a/b.go"}: true, {"a/", "a/b.go"}: true, {"a/*.go", "a/b.go"}: true,
		{"a/*.go", "a/b/c.go"}: false, {"a/**", "a/b/c.go"}: true, {"**/c.go", "c.go"}: true, {"**/c.go", "a/b/c.go"}: true,
		{"a/?.go", "a/b.go"}: true, {"a/b.go", "a/b.gox"}: false, {"app/[id].tsx", "app/[id].tsx"}: true,
	}
	for in, want := range matches {
		if got := fileMatches(in[0], in[1]); got != want {
			t.Errorf("fileMatches(%q, %q) = %v", in[0], in[1], got)
		}
	}
	overlaps := map[[2]string]bool{
		{"a/x.go", "a/y.go"}: false, {"a", "a/y.go"}: true, {"a/**", "b/**"}: false, {"a/**", "a/y.go"}: true,
		{"*.go", "*.md"}: false, {"a/*.go", "a/b*"}: true,
	}
	for in, want := range overlaps {
		if got := mayOverlap(in[0], in[1]); got != want || mayOverlap(in[1], in[0]) != want {
			t.Errorf("mayOverlap(%q, %q) = %v", in[0], in[1], got)
		}
	}
	a, b := testPart("a"), testPart("b")
	a.Files, b.Files = []string{"src/**"}, []string{"src/x.go"}
	if w := planWarnings([]board.PartSpec{a, b}); len(w) != 1 || !strings.Contains(w[0], "a e b") {
		t.Fatalf("warnings: %v", w)
	}
	b.DependsOn = []string{"a"}
	if w := planWarnings([]board.PartSpec{a, b}); len(w) != 0 {
		t.Fatalf("parts that never run together: %v", w)
	}
}

func refining(f *fixture) { f.f.labels([]string{"type:feature", "stage:refining"}, testOwner) }

// The plan is in the specification as a table and a block, and the factory reads only the block it wrote.
func TestPlanInSpecification(t *testing.T) {
	f := newAgentFixture(t)
	refining(f.fixture)
	f.agents.script(cliHermes, step{summary: planSummary(testPart("a"), testPart("b", "a"))})
	f.until(t, func() bool {
		return hasSpec(card{issue: f.f.i}) && f.s.state.data.Items[key(testRepo, 12)].Active == nil
	})
	body := f.f.i.Body
	digest := f.s.state.data.Items[key(testRepo, 12)].PlanDigest
	for _, want := range []string{"## Plan", "| a | Part a |", "| b | Part b | a |", planClose} {
		if !strings.Contains(body, want) {
			t.Errorf("specification without %q", want)
		}
	}
	plan, err := approvedPlan(body, digest)
	if err != nil || len(plan.Parts) != 2 || plan.Parts[1].DependsOn[0] != "a" {
		t.Fatalf("plan: %+v %v", plan, err)
	}
	if _, err = approvedPlan(strings.ReplaceAll(body, "\n", "\r\n"), digest); err != nil {
		t.Fatalf("the web editor changes the line ends: %v", err)
	}
	if _, err = approvedPlan(body+"\nA note of the owner.\n", digest); err != nil {
		t.Fatalf("text after the block: %v", err)
	}
	for name, edited := range map[string]string{
		"a budget": strings.Replace(body, "10000", "90000", 1),
		"removed":  strings.Split(body, planOpen)[0],
		"another":  body + "\n" + planOpen + "\n" + planClose,
		"no spec":  "Authorized acceptance request.",
	} {
		if _, err = approvedPlan(edited, digest); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err = approvedPlan(body, ""); err == nil {
		t.Error("a block the factory did not write was accepted")
	}
	prompt := f.lastPrompt("lead")
	for _, want := range []string{"Dividing the work", "division_reason", `cli "claude"`, `cli "codex"`, `cli "pi"`, "tokens are left"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("Lead prompt without %q", want)
		}
	}
	if strings.Contains(prompt, `cli "hermes"`) {
		t.Errorf("Lead prompt listed hermes outside the engineering team: %s", prompt)
	}
}

// An edited plan block is refused, and the Lead writes the specification again.
func TestPlanEditedAfterTheLeadIsRefused(t *testing.T) {
	f := newAgentFixture(t)
	refining(f.fixture)
	f.agents.script(cliHermes, step{summary: planSummary(testPart("a"), testPart("b"))})
	f.until(t, func() bool {
		return hasSpec(card{issue: f.f.i}) && f.s.state.data.Items[key(testRepo, 12)].Active == nil
	})
	f.f.i.Body = strings.Replace(f.f.i.Body, "Do the work of b.", "Do something else.", 1)
	f.f.labelStage("ready", testOwner)
	f.until(t, f.blocked)
	if reason := f.s.state.data.Items[key(testRepo, 12)].BlockedReason; reason != reasonPlanInvalid {
		t.Fatalf("reason: %q", reason)
	}
	if len(f.ran("engineer")) != 0 {
		t.Fatalf("work started on an edited plan: %v", f.ran("engineer"))
	}
	if code := f.api(t, "POST", "/api/v1/items/"+testRepo+"/12/move", `{"from":"ready","to":"refining"}`, nil); code != 200 {
		t.Fatalf("move: %d", code)
	}
	f.until(t, func() bool { return len(f.ran("lead")) == 2 })
}

// A plan that breaks a rule is a rejected answer: the Lead corrects it.
func TestPlanThatBreaksARuleIsCorrected(t *testing.T) {
	f := newAgentFixture(t)
	refining(f.fixture)
	big := testPart("b")
	big.TokenBudget = f.s.cfg.TaskTokenLimit
	f.agents.script(cliHermes, step{summary: planSummary(testPart("a"), big)}, step{summary: planSummary(testPart("a"), testPart("b"))})
	f.until(t, func() bool { return hasSpec(card{issue: f.f.i}) })
	if got := f.ran("lead"); len(got) != 2 {
		t.Fatalf("lead runs: %v", got)
	}
	if prompt := f.lastPrompt("lead"); !strings.Contains(prompt, "a soma de token_budget") || !strings.Contains(prompt, "Dividing the work") {
		t.Fatalf("correction prompt: %s", prompt)
	}
}

// Without the agent runtime there is no plan, in the prompt or in the answer.
func TestPlanNeedsTheAgentRuntime(t *testing.T) {
	f := newFixture(t)
	refining(f)
	f.until(t, func() bool { return len(f.worker.req) == 1 })
	if prompt := f.worker.req[0].Prompt; strings.Contains(prompt, "Dividing the work") || strings.Contains(prompt, "- plan:") {
		t.Fatalf("the plan was offered: %s", prompt)
	}
	output, problems := parseRoleOutput("lead", planSummary(testPart("a"), testPart("b")))
	if len(problems) > 0 {
		t.Fatalf("parse: %+v", problems)
	}
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	got := f.s.checkLeadPlanLocked(&record{}, output.lead)
	if !slices.ContainsFunc(got, func(p board.RunProblem) bool {
		return strings.Contains(p.Problem, "não permitido") || strings.Contains(p.Problem, "não permitidos")
	}) {
		t.Fatalf("problems: %+v", got)
	}
}
