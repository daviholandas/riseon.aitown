package dispatch

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

func boardAgent(e AgentEntry) board.Agent {
	return board.Agent{CLI: e.CLI, Provider: e.Provider, Model: e.Model}
}

// The team of a task is what the owner chose, with the labels of each member, for the prompt and for the reviewers.
func TestTeamIsTheAgentsTheOwnerChose(t *testing.T) {
	f := newAgentFixture(t)
	r := &record{
		AgentChains: map[string][]AgentEntry{"engineer": {claudeEntry, codexEntry, piEntry}},
		AgentGoodAt: map[string]map[string][]string{"engineer": {entryKey(codexEntry): {"backend"}, entryKey(piEntry): {"docs"}}},
		Division:    &board.DivisionChoice{Mode: board.DivisionLead, Agents: []board.Agent{boardAgent(codexEntry)}},
	}
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	team := f.s.teamFor(r, "engineer")
	if len(team) != 1 || team[0].AgentEntry != codexEntry || !slices.Equal(team[0].GoodAt, []string{"backend"}) {
		t.Fatalf("team: %+v", team)
	}
	if got := f.s.fullEngineerTeamLocked(r); len(got) != 3 {
		t.Fatalf("the whole team must stay known: %+v", got)
	}
	prompt := f.s.agentsPrompt(r)
	if !strings.Contains(prompt, "good at: backend") || strings.Contains(prompt, "docs") || strings.Contains(prompt, `cli "claude"`) {
		t.Fatalf("prompt: %s", prompt)
	}
	// A part without an agent is planned with the chosen agent, not with the first of the whole team.
	if got := f.s.plannedAuthorsLocked(r, []board.PartSpec{testPart("a")}, false); !slices.Equal(got, []AgentEntry{codexEntry}) {
		t.Fatalf("planned authors: %+v", got)
	}
}

// A choice of the owner never leaves a sensitive task without its two reviewers.
func TestOwnerChoiceKeepsTheReviewers(t *testing.T) {
	f := newAgentFixture(t)
	f.choose(t, "reviewer", agyEntry, codexEntry)
	refining(f.fixture)
	f.agents.script(cliHermes, step{summary: planSummary(testPart("a"), testPart("b"))})
	f.until(t, func() bool { return hasSpec(card{issue: f.f.i}) && f.record12().Active == nil })
	f.f.i.Labels = append(f.f.i.Labels, label{Name: "sensitive"})
	f.ticks(1)

	path := "/api/v1/items/" + testRepo + "/12/"
	codexOnly := `{"mode":"lead","agents":[{"cli":"codex","provider":"openai","model":"gpt-6.2-sol"}]}`
	if w := apiRaw(f, "PUT", path+"division", codexOnly); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "openai") {
		t.Fatalf("a list that leaves one reviewer: %d %s", w.Code, w.Body)
	}
	if w := apiRaw(f, "PUT", path+"parts/b/agent", `{"cli":"codex","provider":"openai","model":"gpt-6.2-sol"}`); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "openai") {
		t.Fatalf("a part that leaves one reviewer: %d %s", w.Code, w.Body)
	}
	both := `{"mode":"lead","agents":[{"cli":"codex","provider":"openai","model":"gpt-6.2-sol"},{"cli":"claude","provider":"anthropic","model":"claude-sonnet-5-6"}]}`
	if w := apiRaw(f, "PUT", path+"division", both); w.Code != http.StatusOK {
		t.Fatalf("a list with one good agent: %d %s", w.Code, w.Body)
	}
}

// GitHub applied the new plan and the answer was lost: the plan stays valid.
func TestPartAgentWithALostAnswerKeepsThePlan(t *testing.T) {
	f := newAgentFixture(t)
	refining(f.fixture)
	f.agents.script(cliHermes, step{summary: planSummary(testPart("a"), testPart("b"))})
	f.until(t, func() bool { return hasSpec(card{issue: f.f.i}) && f.record12().Active == nil })
	old := f.record12().PlanDigest
	base := f.s.g.client.Transport
	f.s.g.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		res, err := base.RoundTrip(req)
		if err == nil && req.Method == "PATCH" && strings.HasSuffix(req.URL.Path, "/issues/12") {
			_ = res.Body.Close()
			rec := httptest.NewRecorder()
			rec.WriteHeader(http.StatusBadGateway)
			return rec.Result(), nil
		}
		return res, err
	})
	if w := apiRaw(f, "PUT", "/api/v1/items/"+testRepo+"/12/parts/a/agent", `{"cli":"codex","provider":"openai","model":"gpt-6.2-sol"}`); w.Code != http.StatusBadGateway {
		t.Fatalf("put: %d %s", w.Code, w.Body)
	}
	f.s.g.client.Transport = base
	f.ticks(1)
	d := f.detail(t)
	if code := f.api(t, "POST", "/api/v1/items/"+testRepo+"/12/move", `{"from":"refining","to":"ready","content_version":"`+d.ContentVersion+`"}`, nil); code != 200 {
		t.Fatalf("approve: %d", code)
	}
	f.until(t, func() bool { return f.record12().Plan != nil })
	r := f.record12()
	part := r.Plan.Parts[0]
	if r.PlanDigest == old || r.PlanDigest != r.Plan.Digest || r.PendingPlanDigest != "" || part.Agent == nil || *part.Agent != boardAgent(codexEntry) {
		t.Fatalf("plan=%q old=%q started=%q pending=%q agent=%+v", r.PlanDigest, old, r.Plan.Digest, r.PendingPlanDigest, part.Agent)
	}
}
