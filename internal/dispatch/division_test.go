package dispatch

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

func leadJSON(reason string, plan any) string {
	var m map[string]any
	if err := json.Unmarshal([]byte(agentSpecOutput), &m); err != nil {
		panic(err)
	}
	if reason == "" {
		delete(m, "division_reason")
	} else {
		m["division_reason"] = reason
	}
	if plan != nil {
		m["plan"] = plan
	}
	b, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func leadJSONWithNullPlan(reason string) string {
	var m map[string]any
	if err := json.Unmarshal([]byte(agentSpecOutput), &m); err != nil {
		panic(err)
	}
	m["division_reason"] = reason
	m["plan"] = nil
	b, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func apiRaw(f *agentFixture, method, path, body string) *httptest.ResponseRecorder {
	return httpFixture(f.fixture, method, path, body, f.cookie, true)
}

func TestDivisionModesAndReasonValidation(t *testing.T) {
	twoParts := planSpec{Contract: "Each part owns its file.", Parts: []board.PartSpec{testPart("a"), testPart("b")}}
	cases := []struct {
		name    string
		mode    string
		reason  string
		raw     string
		wantErr string
	}{
		{"lead no plan", board.DivisionLead, "Tarefa pequena e sequencial.", leadJSONWithNullPlan("Tarefa pequena e sequencial."), ""},
		{"lead with plan", board.DivisionLead, "Duas partes independentes.", leadJSON("Duas partes independentes.", twoParts), ""},
		{"divide with plan", board.DivisionDivide, "Dividida em duas frentes.", leadJSON("Dividida em duas frentes.", twoParts), ""},
		{"divide null plan accepted", board.DivisionDivide, "Não é possível dividir sem acoplamento.", leadJSONWithNullPlan("Não é possível dividir sem acoplamento."), ""},
		{"single null plan", board.DivisionSingle, "Dono pediu um agente só.", leadJSONWithNullPlan("Dono pediu um agente só."), ""},
		{"single with plan refused", board.DivisionSingle, "Dividida.", leadJSON("Dividida.", twoParts), "deve ser null"},
		{"single with one-part plan refused", board.DivisionSingle, "Uma parte.", leadJSON("Uma parte.", planSpec{Contract: "c", Parts: []board.PartSpec{testPart("a")}}), "deve ser null"},
		{"missing reason refused", board.DivisionLead, "", leadJSON("", nil), "campo obrigatório ausente"},
		{"blank reason refused", board.DivisionLead, "   ", leadJSON("   ", nil), "o mínimo é 1"},
		{"html comment in reason refused", board.DivisionLead, "ok <!-- hidden", leadJSON("ok <!-- hidden", nil), "comentário HTML"},
		{"division marker in reason refused", board.DivisionLead, "ok " + divisionOpen, leadJSON("ok "+divisionOpen, nil), "marcadores do bloco"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAgentFixture(t)
			output, probs := parseRoleOutput("lead", tc.raw)
			if len(probs) > 0 {
				t.Fatalf("parseRoleOutput: %+v", probs)
			}
			r := &record{Division: &board.DivisionChoice{Mode: tc.mode}}
			f.s.mu.Lock()
			got := f.s.checkLeadPlanLocked(r, output.lead)
			f.s.mu.Unlock()
			if tc.wantErr == "" {
				if len(got) > 0 {
					t.Fatalf("expected ok, got %+v", got)
				}
				return
			}
			if len(got) == 0 || !strings.Contains(got[0].Problem, tc.wantErr) {
				t.Fatalf("expected problem containing %q, got %+v", tc.wantErr, got)
			}
		})
	}
}

func TestDivisionReasonBoundsAndHermesOnly(t *testing.T) {
	// Over 400 runes is rejected by parseRoleOutput.
	tooLong := strings.Repeat("á", 401)
	if _, probs := parseRoleOutput("lead", leadJSON(tooLong, nil)); len(probs) == 0 || probs[0].Field != "division_reason" {
		t.Fatalf("expected division_reason max length error, got %+v", probs)
	}
	// Exactly 400 runes is accepted.
	if _, probs := parseRoleOutput("lead", leadJSON(strings.Repeat("á", 400), nil)); len(probs) > 0 {
		t.Fatalf("expected 400 runes to pass, got %+v", probs)
	}

	// Hermes-only installation keeps today's contract unchanged.
	h := newFixture(t)
	refining(h)
	h.until(t, func() bool { return len(h.worker.req) == 1 })
	prompt := h.worker.req[0].Prompt
	if strings.Contains(prompt, "division_reason") || strings.Contains(prompt, "Dividing the work") || strings.Contains(prompt, "Owner choice") {
		t.Fatalf("Hermes-only Lead prompt changed: %s", prompt)
	}
	output, probs := parseRoleOutput("lead", leadJSON("Motivo.", nil))
	if len(probs) > 0 {
		t.Fatalf("parse: %+v", probs)
	}
	h.s.mu.Lock()
	got := h.s.checkLeadPlanLocked(&record{}, output.lead)
	h.s.mu.Unlock()
	if len(got) == 0 || !strings.Contains(got[0].Problem, "campo não permitido") {
		t.Fatalf("Hermes-only should reject division_reason: %+v", got)
	}
	// Both division and part-agent routes return 409 without the agent runtime.
	cookie := loginCookie(t, h.s.Handler())
	if w := httpFixture(h, "PUT", "/api/v1/items/"+testRepo+"/12/division", `{"mode":"divide"}`, cookie, true); w.Code != 409 {
		t.Fatalf("division without runtime: %d %s", w.Code, w.Body)
	}
	if w := httpFixture(h, "PUT", "/api/v1/items/"+testRepo+"/12/parts/a/agent", `null`, cookie, true); w.Code != 409 {
		t.Fatalf("part agent without runtime: %d %s", w.Code, w.Body)
	}
	// Item view omits division in Hermes-only mode.
	w := httpFixture(h, "GET", "/api/v1/items/"+testRepo+"/12", "", cookie, true)
	if w.Code != 200 || strings.Contains(w.Body.String(), `"division"`) {
		t.Fatalf("Hermes-only item JSON included division: %d %s", w.Code, w.Body)
	}
}

func TestDivisionReasonInSpecDigestAndMissingReasonTriggersCorrection(t *testing.T) {
	f := newAgentFixture(t)
	refining(f.fixture)
	// First run omits division_reason -> format correction; second run supplies it.
	f.agents.script(cliHermes,
		step{summary: specOutput},
		step{summary: leadJSON("Motivo claro em português.", nil)},
	)
	f.until(t, func() bool {
		return hasSpec(card{issue: f.f.i}) && f.s.state.data.Items[key(testRepo, 12)].Active == nil
	})
	f.ticks(1)
	if got := len(f.ran("lead")); got != 2 {
		t.Fatalf("expected correction run for missing division_reason, got %d lead runs", got)
	}
	if prompt := f.lastPrompt("lead"); !strings.Contains(prompt, "division_reason") || !strings.Contains(prompt, "campo obrigatório ausente") {
		t.Fatalf("correction prompt did not name missing division_reason: %s", prompt)
	}
	body := f.f.i.Body
	if !strings.Contains(body, divisionOpen) || !strings.Contains(body, "Motivo claro em português.") || !strings.Contains(body, divisionClose) {
		t.Fatalf("specification missing division reason block:\n%s", body)
	}
	d := f.detail(t)
	if d.Division == nil || d.Division.Reason != "Motivo claro em português." || !d.Division.Editable || d.Division.Mode != board.DivisionLead {
		t.Fatalf("unexpected division view: %+v", d.Division)
	}
	// Approve and verify changing only division_reason invalidates the approval digest.
	beforeCV := d.ContentVersion
	if code := f.api(t, "POST", "/api/v1/items/"+testRepo+"/12/move", `{"from":"refining","to":"ready","content_version":"`+beforeCV+`"}`, nil); code != 200 {
		t.Fatalf("approve: %d", code)
	}
	f.s.mu.Lock()
	approvedDigest := f.s.record(testRepo, 12).ReadyDigest
	f.s.mu.Unlock()
	if approvedDigest == "" {
		t.Fatal("expected ReadyDigest after approval")
	}
	// Mutating only the reason changes both content_version and instructions digest.
	f.f.i.Body = strings.Replace(f.f.i.Body, "Motivo claro em português.", "Outro motivo diferente.", 1)
	if contentVersion(f.f.i) == beforeCV {
		t.Fatal("changing division_reason did not change content_version")
	}
	f.s.mu.Lock()
	_, err := f.s.authorizedReady(t.Context(), card{repo: testRepo, issue: f.f.i, valid: true, accepted: true, item: d.Item}, f.s.record(testRepo, 12))
	f.s.mu.Unlock()
	if err == nil {
		t.Fatal("expected approval check to fail after division_reason changed")
	}
}

func TestDivisionOwnerChoiceValidationAndCreateItem(t *testing.T) {
	f := newAgentFixture(t)
	// Agent outside the engineering team is refused on PUT .../division and POST /api/v1/items.
	if w := apiRaw(f, "PUT", "/api/v1/items/"+testRepo+"/12/division", `{"mode":"divide","agents":[{"cli":"agy","provider":"google","model":""}]}`); w.Code != 400 {
		t.Fatalf("expected 400 for agent outside team, got %d: %s", w.Code, w.Body)
	}
	if w := apiRaw(f, "PUT", "/api/v1/items/"+testRepo+"/12/division", `{"mode":"divide","agents":[{"cli":"codex","provider":"openai","model":"other-model"}]}`); w.Code != 400 {
		t.Fatalf("expected 400 for model outside team, got %d: %s", w.Code, w.Body)
	}
	if w := apiRaw(f, "PUT", "/api/v1/items/"+testRepo+"/12/division", `{"mode":"bogus"}`); w.Code != 400 {
		t.Fatalf("expected 400 for invalid mode, got %d: %s", w.Code, w.Body)
	}
	if w := apiRaw(f, "POST", "/api/v1/items", `{"repo":"`+testRepo+`","title":"Bad","body":"b","type":"feature","priority":"medium","division":{"mode":"single","agents":[{"cli":"agy","provider":"google"}]}}`); w.Code != 400 {
		t.Fatalf("expected 400 on create with agent outside team, got %d: %s", w.Code, w.Body)
	}
	// Valid PUT before specification saves choice and logs event with author.
	var item board.Item
	if code := f.api(t, "PUT", "/api/v1/items/"+testRepo+"/12/division", `{"mode":"divide","agents":[{"cli":"codex","provider":"openai","model":"gpt-6.2-sol"},{"cli":"pi","provider":"zai","model":"zai/glm-5.4"}]}`, &item); code != 200 {
		t.Fatalf("put division: %d", code)
	}
	if item.Division == nil || item.Division.Mode != board.DivisionDivide || len(item.Division.Agents) != 2 || !item.Division.Editable {
		t.Fatalf("item division: %+v", item.Division)
	}
	d := f.detail(t)
	if !slices.ContainsFunc(d.Events, func(e board.Event) bool {
		return e.Kind == "division" && strings.Contains(e.Text, "Dono escolheu divisão") && strings.Contains(e.Text, "dividir em partes")
	}) {
		t.Fatalf("missing division event with author: %+v", d.Events)
	}
	// Valid POST /api/v1/items with optional division stores it on the new item.
	var created board.Item
	if code := f.api(t, "POST", "/api/v1/items", `{"repo":"`+testRepo+`","title":"Divided","body":"b","type":"feature","priority":"medium","division":{"mode":"single","agents":[{"cli":"codex","provider":"openai","model":"gpt-6.2-sol"}]}}`, &created); code != 201 {
		t.Fatalf("create with division: %d", code)
	}
	if created.Division == nil || created.Division.Mode != board.DivisionSingle || len(created.Division.Agents) != 1 {
		t.Fatalf("created division: %+v", created.Division)
	}
}

func TestDivisionPromptListsOnlyAllowedAgentsAndHermesWhenIncluded(t *testing.T) {
	f := newAgentFixture(t)
	refining(f.fixture)
	if code := f.api(t, "PUT", "/api/v1/items/"+testRepo+"/12/division", `{"mode":"divide","agents":[{"cli":"codex","provider":"openai","model":"gpt-6.2-sol"}]}`, nil); code != 200 {
		t.Fatalf("put division: %d", code)
	}
	f.until(t, func() bool { return len(f.ran("lead")) == 1 })
	prompt := f.lastPrompt("lead")
	for _, want := range []string{"Owner choice (fixed rule): divide", `cli "codex"`, "gpt-6.2-sol", "Allowed agents chosen by the owner"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt missing %q:\n%s", want, prompt)
		}
	}
	for _, forbid := range []string{`cli "claude"`, `cli "pi"`, `cli "hermes"`} {
		if strings.Contains(prompt, forbid) {
			t.Errorf("prompt leaked disallowed agent %q:\n%s", forbid, prompt)
		}
	}

	// When Hermes is in the engineering team, agentsPrompt shows "one run at a time".
	h := newAgentFixture(t)
	if err := h.s.choices.set("engineer", []AgentEntry{{CLI: cliHermes, Provider: "minimax", Model: "MiniMax-M4"}}, 0, h.s.models); err != nil {
		t.Fatalf("set engineer team: %v", err)
	}
	h.s.mu.Lock()
	hp := h.s.agentsPrompt(&record{})
	h.s.mu.Unlock()
	if !strings.Contains(hp, `cli "hermes"`) || !strings.Contains(hp, "one run at a time") {
		t.Fatalf("expected hermes in agentsPrompt when in team: %s", hp)
	}
}

func TestDivisionLeadRefusesAgentOutsideOwnerList(t *testing.T) {
	f := newAgentFixture(t)
	f.s.mu.Lock()
	r := &record{Division: &board.DivisionChoice{
		Mode:   board.DivisionDivide,
		Agents: []board.Agent{{CLI: cliCodex, Provider: "openai", Model: "gpt-6.2-sol"}},
	}}
	// In Lead plan: claude is outside the owner's list.
	a, b := testPart("a"), testPart("b")
	a.Agent = &board.Agent{CLI: cliClaude, Provider: "anthropic", Model: "claude-sonnet-5-6"}
	out, probs := parseRoleOutput("lead", leadJSON("Dividida.", planSpec{Contract: "c", Parts: []board.PartSpec{a, b}}))
	if len(probs) > 0 {
		t.Fatalf("parse: %+v", probs)
	}
	if got := f.s.checkLeadPlanLocked(r, out.lead); len(got) == 0 || !strings.Contains(got[0].Problem, "escolhidos pelo dono") {
		t.Fatalf("expected plan refusal for agent outside list, got %+v", got)
	}
	// In assign, add, and split actions.
	r.Plan = &taskPlan{Contract: "c", Parts: []*planPart{{PartSpec: testPart("a"), State: board.PartQueued, Work: &record{}}}}
	r.link()
	c := card{repo: testRepo, issue: f.f.i}
	outside := &board.Agent{CLI: cliClaude, Provider: "anthropic", Model: "claude-sonnet-5-6"}
	if why, _ := f.s.applyLeadAction(t.Context(), c, r, &board.LeadAction{Action: "assign", Part: "a", Agent: outside}, "id1"); !strings.Contains(why, "escolhidos pelo dono") {
		t.Fatalf("assign outside list should refuse, got %q", why)
	}
	newPart := testPart("b")
	newPart.Agent = outside
	if why, _ := f.s.applyLeadAction(t.Context(), c, r, &board.LeadAction{Action: "add", Parts: []board.PartSpec{newPart}}, "id2"); !strings.Contains(why, "escolhidos pelo dono") {
		t.Fatalf("add outside list should refuse, got %q", why)
	}
	splitA, splitB := testPart("s1"), testPart("s2")
	splitA.Agent = outside
	if why, _ := f.s.applyLeadAction(t.Context(), c, r, &board.LeadAction{Action: "split", Part: "a", Parts: []board.PartSpec{splitA, splitB}}, "id3"); !strings.Contains(why, "escolhidos pelo dono") {
		t.Fatalf("split outside list should refuse, got %q", why)
	}
	f.s.mu.Unlock()
}

func TestDivisionChangeAfterSpecAndApproval(t *testing.T) {
	// 1. Compatible change keeps spec and approval untouched.
	f := newAgentFixture(t)
	refining(f.fixture)
	a, b := testPart("a"), testPart("b")
	a.Agent = &board.Agent{CLI: cliCodex, Provider: "openai", Model: "gpt-6.2-sol"}
	f.agents.script(cliHermes, step{summary: planSummary(a, b)})
	f.until(t, func() bool { return hasSpec(card{issue: f.f.i}) && f.record12().Active == nil })
	f.ticks(1)
	d := f.detail(t)
	if code := f.api(t, "POST", "/api/v1/items/"+testRepo+"/12/move", `{"from":"refining","to":"ready","content_version":"`+d.ContentVersion+`"}`, nil); code != 200 {
		t.Fatalf("approve: %d", code)
	}
	savedDigest := f.record12().ReadyDigest
	if code := f.api(t, "PUT", "/api/v1/items/"+testRepo+"/12/division", `{"mode":"divide","agents":[{"cli":"codex","provider":"openai","model":"gpt-6.2-sol"},{"cli":"pi","provider":"zai","model":"zai/glm-5.4"}]}`, nil); code != 200 {
		t.Fatalf("compatible put: %d", code)
	}
	if !f.current("ready") || f.record12().ReadyDigest != savedDigest || !f.record12().LeadDone {
		t.Fatalf("compatible change threw away approval or spec: stage=%v digest=%q leadDone=%v", f.f.i.Labels, f.record12().ReadyDigest, f.record12().LeadDone)
	}

	// 2. Incompatible change (single on a multi-part plan) goes back to refinement and drops approval.
	if code := f.api(t, "PUT", "/api/v1/items/"+testRepo+"/12/division", `{"mode":"single"}`, nil); code != 200 {
		t.Fatalf("incompatible put: %d", code)
	}
	if !f.current("refining") || f.record12().ReadyDigest != "" || f.record12().LeadDone || !isDivisionReplan(f.record12().ReplanNote) {
		t.Fatalf("expected replan without approval: labels=%v readyDigest=%q leadDone=%v note=%q", f.f.i.Labels, f.record12().ReadyDigest, f.record12().LeadDone, f.record12().ReplanNote)
	}

	// 3. Lead writes new single-agent spec without plan; division replan replaces the old spec cleanly.
	f.agents.script(cliHermes, step{summary: leadJSONWithNullPlan("Dono pediu um agente só.")})
	f.until(t, func() bool { return f.record12().LeadDone && f.record12().Active == nil })
	if strings.Contains(f.f.i.Body, planOpen) || !strings.Contains(f.f.i.Body, "Dono pediu um agente só.") {
		t.Fatalf("replan did not replace old plan with single-agent reason:\n%s", f.f.i.Body)
	}

	// 4. Incompatible change (divide on a spec without plan) sends back to refinement again.
	if code := f.api(t, "PUT", "/api/v1/items/"+testRepo+"/12/division", `{"mode":"divide"}`, nil); code != 200 {
		t.Fatalf("divide after single: %d", code)
	}
	if f.record12().LeadDone || !isDivisionReplan(f.record12().ReplanNote) {
		t.Fatalf("expected divide mismatch to trigger replan: leadDone=%v note=%q", f.record12().LeadDone, f.record12().ReplanNote)
	}

	// 5. After spec with a part using claude, restricting agents to [codex] triggers replan.
	f2 := newAgentFixture(t)
	refining(f2.fixture)
	pa, pb := testPart("a"), testPart("b")
	pa.Agent = &board.Agent{CLI: cliClaude, Provider: "anthropic", Model: "claude-sonnet-5-6"}
	f2.agents.script(cliHermes, step{summary: planSummary(pa, pb)})
	f2.until(t, func() bool { return hasSpec(card{issue: f2.f.i}) && f2.record12().Active == nil })
	if code := f2.api(t, "PUT", "/api/v1/items/"+testRepo+"/12/division", `{"mode":"divide","agents":[{"cli":"codex","provider":"openai","model":"gpt-6.2-sol"}]}`, nil); code != 200 {
		t.Fatalf("restrict excluding part agent: %d", code)
	}
	if f2.record12().LeadDone || !isDivisionReplan(f2.record12().ReplanNote) {
		t.Fatalf("expected replan when part agent is outside new list: leadDone=%v note=%q", f2.record12().LeadDone, f2.record12().ReplanNote)
	}
}

func TestDivisionRefusedAfterFirstEngineerRun(t *testing.T) {
	f := newAgentFixture(t)
	f.agents.script(cliClaude, running("work.txt"))
	ready(f.fixture, "bug", testOwner)
	f.working(t, "engineer", 1)
	if w := apiRaw(f, "PUT", "/api/v1/items/"+testRepo+"/12/division", `{"mode":"single"}`); w.Code != 409 {
		t.Fatalf("expected 409 after Engineer started, got %d: %s", w.Code, w.Body)
	}
	if d := f.detail(t); d.Division == nil || d.Division.Editable {
		t.Fatalf("expected editable=false after Engineer started, got %+v", d.Division)
	}
}

func TestDivisionFallbackStaysInsideListEverywhere(t *testing.T) {
	// 1. Waiting case (quota): only chosen agents [pi, codex] run, card says both wait, claude never runs.
	// Even if global team changes while waiting, claude is still excluded.
	fq := newAgentFixture(t)
	if code := fq.api(t, "PUT", "/api/v1/items/"+testRepo+"/12/division", `{"mode":"single","agents":[{"cli":"pi","provider":"zai","model":"zai/glm-5.4"},{"cli":"codex","provider":"openai","model":"gpt-6.2-sol"}]}`, nil); code != 200 {
		t.Fatalf("put division: %d", code)
	}
	fq.agents.script(cliPi, step{failure: "quota"})
	fq.agents.script(cliCodex, step{failure: "quota"})
	ready(fq.fixture, "bug", testOwner)
	fq.until(t, func() bool {
		r := fq.record12()
		return r != nil && len(r.AgentQueue) > 0 && r.AgentQueue[0].Waiting != ""
	})
	if got := fq.ran("engineer"); !slices.Equal(got, []string{cliPi, cliCodex}) {
		t.Fatalf("expected only [pi, codex] in owner order, got %v", got)
	}
	waitMsg := fq.record12().AgentQueue[0].Waiting
	if !strings.Contains(waitMsg, "pi") || !strings.Contains(waitMsg, "Codex") || strings.Contains(waitMsg, "Claude") {
		t.Fatalf("wait reason should list only chosen agents: %q", waitMsg)
	}
	// Global config changes to put Claude first while waiting -> still must NOT run Claude.
	if err := fq.s.choices.set("engineer", []AgentEntry{
		{CLI: cliClaude, Provider: "anthropic", Model: "claude-sonnet-5-6"},
		{CLI: cliCodex, Provider: "openai", Model: "gpt-6.2-sol"},
		{CLI: cliPi, Provider: "zai", Model: "zai/glm-5.4"},
	}, 0, fq.s.models); err != nil {
		t.Fatalf("update global team: %v", err)
	}
	fq.ticks(2)
	if got := fq.ran("engineer"); !slices.Equal(got, []string{cliPi, cliCodex}) {
		t.Fatalf("global team change leaked excluded agent: %v", got)
	}

	// 2. Exhausted case (agent failures): blocks with reasonNoAgentLeft and never runs claude.
	f := newAgentFixture(t)
	if code := f.api(t, "PUT", "/api/v1/items/"+testRepo+"/12/division", `{"mode":"single","agents":[{"cli":"pi","provider":"zai","model":"zai/glm-5.4"},{"cli":"codex","provider":"openai","model":"gpt-6.2-sol"}]}`, nil); code != 200 {
		t.Fatalf("put division: %d", code)
	}
	f.agents.script(cliPi, step{failure: "unavailable"}, step{failure: "unavailable"})
	f.agents.script(cliCodex, step{failure: "unavailable"}, step{failure: "unavailable"})
	ready(f.fixture, "bug", testOwner)
	f.until(t, f.blocked)
	f.ticks(1)
	if got := f.ran("engineer"); slices.Contains(got, cliClaude) {
		t.Fatalf("excluded agent claude ran: %v", got)
	}
	if reason := f.detail(t).BlockedReason; reason == nil || *reason != reasonNoAgentLeft {
		t.Fatalf("expected %q when all chosen agents failed, got %v", reasonNoAgentLeft, reason)
	}

	// Inside a part, in a correction after review, and after a restart.
	f.s.mu.Lock()
	r := f.s.record(testRepo, 12)
	r.AgentChains = map[string][]AgentEntry{
		"engineer": {
			{CLI: cliClaude, Provider: "anthropic", Model: "claude-sonnet-5-6"},
			{CLI: cliCodex, Provider: "openai", Model: "gpt-6.2-sol"},
			{CLI: cliPi, Provider: "zai", Model: "zai/glm-5.4"},
		},
	}
	r.Plan = &taskPlan{Contract: "c", Parts: []*planPart{{PartSpec: testPart("a"), State: board.PartQueued, Work: &record{}}}}
	r.link()
	partChain := f.s.chainFor(r.Plan.Parts[0].Work, "engineer")
	f.s.mu.Unlock()
	if len(partChain) != 2 || partChain[0].CLI != cliPi || partChain[1].CLI != cliCodex {
		t.Fatalf("part chain leaked outside division list or lost order: %+v", partChain)
	}

	// Save and reload state (simulating restart) and verify chain still respects division list.
	if err := f.s.save(); err != nil {
		t.Fatal(err)
	}
	copyDir := t.TempDir()
	saved, err := os.ReadFile(filepath.Join(f.s.state.dir, "dispatcher.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copyDir, "dispatcher.json"), saved, 0600); err != nil {
		t.Fatal(err)
	}
	reloaded, err := openState(copyDir)
	if err != nil {
		t.Fatal(err)
	}
	defer reloaded.lock.Close()
	rr := reloaded.data.Items[key(testRepo, 12)]
	f.s.mu.Lock()
	afterRestart := f.s.chainFor(rr.Plan.Parts[0].Work, "engineer")
	f.s.mu.Unlock()
	if len(afterRestart) != 2 || afterRestart[0].CLI != cliPi || afterRestart[1].CLI != cliCodex {
		t.Fatalf("chain after restart leaked outside list: %+v", afterRestart)
	}

	// Correction after review (same record, new engineer run) stays inside list.
	f.s.mu.Lock()
	corrChain := f.s.chainFor(rr, "engineer")
	f.s.mu.Unlock()
	if len(corrChain) != 2 || corrChain[0].CLI != cliPi || corrChain[1].CLI != cliCodex {
		t.Fatalf("correction chain leaked outside list: %+v", corrChain)
	}
}

func TestPartAgentChangeBeforeApprovalAndConcurrentEdit(t *testing.T) {
	f := newAgentFixture(t)
	refining(f.fixture)
	f.agents.script(cliHermes, step{summary: planSummary(testPart("a"), testPart("b"))})
	f.until(t, func() bool { return hasSpec(card{issue: f.f.i}) && f.record12().Active == nil })

	// Restrict to [claude, codex] so pi is refused.
	if code := f.api(t, "PUT", "/api/v1/items/"+testRepo+"/12/division", `{"mode":"divide","agents":[{"cli":"claude","provider":"anthropic","model":"claude-sonnet-5-6"},{"cli":"codex","provider":"openai","model":"gpt-6.2-sol"}]}`, nil); code != 200 {
		t.Fatalf("put division: %d", code)
	}
	if w := apiRaw(f, "PUT", "/api/v1/items/"+testRepo+"/12/parts/a/agent", `{"cli":"pi","provider":"zai","model":"zai/glm-5.4"}`); w.Code != 400 {
		t.Fatalf("expected 400 for agent outside division list, got %d: %s", w.Code, w.Body)
	}
	oldCV := f.detail(t).ContentVersion
	var updated board.Item
	if code := f.api(t, "PUT", "/api/v1/items/"+testRepo+"/12/parts/a/agent", `{"cli":"codex","provider":"openai","model":"gpt-6.2-sol"}`, &updated); code != 200 {
		t.Fatalf("put part agent: %d", code)
	}
	if updated.ContentVersion == oldCV {
		t.Fatal("content_version did not change after rewriting part agent")
	}
	body := f.f.i.Body
	if !strings.Contains(body, "| a | Part a | - | codex gpt-6.2-sol |") {
		t.Fatalf("plan table not rewritten:\n%s", body)
	}
	digest := f.record12().PlanDigest
	plan, err := approvedPlan(body, digest)
	if err != nil || plan.Parts[0].Agent == nil || plan.Parts[0].Agent.CLI != cliCodex {
		t.Fatalf("approvedPlan after part agent change: %+v %v", plan, err)
	}
	// Approving with the old content_version gives 409; approving with the new one succeeds.
	if code := f.api(t, "POST", "/api/v1/items/"+testRepo+"/12/move", `{"from":"refining","to":"ready","content_version":"`+oldCV+`"}`, nil); code != 409 {
		t.Fatalf("expected 409 for stale content_version, got %d", code)
	}
	// Reset part agent to null (configured order) before approval.
	if code := f.api(t, "PUT", "/api/v1/items/"+testRepo+"/12/parts/a/agent", `null`, &updated); code != 200 {
		t.Fatalf("reset part agent: %d", code)
	}
	if !strings.Contains(f.f.i.Body, "| a | Part a | - | configured order |") {
		t.Fatalf("plan table not reset to configured order:\n%s", f.f.i.Body)
	}
	// Now approve with current version.
	if code := f.api(t, "POST", "/api/v1/items/"+testRepo+"/12/move", `{"from":"refining","to":"ready","content_version":"`+updated.ContentVersion+`"}`, nil); code != 200 {
		t.Fatalf("approve new version: %d", code)
	}
	// After approval, changing a part agent is refused with 409.
	if w := apiRaw(f, "PUT", "/api/v1/items/"+testRepo+"/12/parts/a/agent", `{"cli":"codex","provider":"openai","model":"gpt-6.2-sol"}`); w.Code != 409 {
		t.Fatalf("expected 409 after approval, got %d: %s", w.Code, w.Body)
	}
}

func TestPartAgentConcurrentEditReturns409(t *testing.T) {
	f := newAgentFixture(t)
	refining(f.fixture)
	f.agents.script(cliHermes, step{summary: planSummary(testPart("a"), testPart("b"))})
	f.until(t, func() bool { return hasSpec(card{issue: f.f.i}) && f.record12().Active == nil })

	// Inject a concurrent edit on the second GET right before PATCH.
	base := f.s.g.client.Transport
	gets := 0
	f.s.g.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method == "GET" && req.URL.Path == "/repos/"+testRepo+"/issues/12" {
			gets++
			if gets == 2 {
				f.f.i.Body += "\nConcurrent owner edit."
			}
		}
		return base.RoundTrip(req)
	})
	w := apiRaw(f, "PUT", "/api/v1/items/"+testRepo+"/12/parts/a/agent", `{"cli":"codex","provider":"openai","model":"gpt-6.2-sol"}`)
	if w.Code != 409 {
		t.Fatalf("expected 409 on concurrent edit, got %d: %s", w.Code, w.Body)
	}
	if !strings.Contains(f.f.i.Body, "Concurrent owner edit.") {
		t.Fatal("concurrent edit was lost")
	}
	if strings.Contains(f.f.i.Body, "codex gpt-6.2-sol") {
		t.Fatal("part agent edit overwrote concurrent edit")
	}
}

func TestCoordinatorHasNoAccessToDivision(t *testing.T) {
	f := newAgentFixture(t)
	h := coordinatorTestHandler(t, f.s)
	for _, tc := range []struct {
		method string
		path   string
		body   any
		want   int
	}{
		{"PUT", "/api/v1/items/" + testRepo + "/12/division", map[string]any{"mode": "single"}, 404},
		{"PUT", "/api/v1/items/" + testRepo + "/12/parts/a/agent", map[string]any{"cli": "codex"}, 404},
		{"PUT", "/v1/items/" + testRepo + "/12/division", map[string]any{"mode": "single"}, 404},
		{"PUT", "/v1/items/" + testRepo + "/12/parts/a/agent", map[string]any{"cli": "codex"}, 404},
	} {
		w := coordinatorCall(t, h, tc.method, tc.path, tc.body)
		if w.Code != tc.want {
			t.Errorf("%s %s: got %d, want %d", tc.method, tc.path, w.Code, tc.want)
		}
	}
	// Action endpoint refuses division / part_agent actions.
	for _, action := range []string{"division", "set_division", "part_agent"} {
		out := coordinatorAction(t, h, coordinatorRequest{ID: "div-" + action, Action: action, Repo: testRepo, Number: 12})
		if out.Status != "refused" {
			t.Errorf("action %s: got %+v", action, out)
		}
	}
	// Forged division field on create_item is rejected with 400.
	r := httptest.NewRequest("POST", "/v1/actions", strings.NewReader(`{"id":"c1","action":"create_item","repo":"`+testRepo+`","title":"t","body":"b","type":"feature","priority":"medium","division":{"mode":"single"}}`))
	r.Header.Set("Authorization", "Bearer "+coordinatorTestKey)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("forged division field on create_item: %d %s", w.Code, w.Body)
	}
}

func TestDivisionOlderStateAndIssueLoad(t *testing.T) {
	dir := t.TempDir()
	raw := `{"Items":{"octo-org/example#12":{"LeadDone":true,"Runs":[]}},"Days":{}}`
	if err := os.WriteFile(filepath.Join(dir, "dispatcher.json"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	st, err := openState(dir)
	if err != nil {
		t.Fatalf("older state failed to load: %v", err)
	}
	defer st.lock.Close()
	r := st.data.Items["octo-org/example#12"]
	if r.Division != nil || r.divisionMode() != board.DivisionLead {
		t.Fatalf("unexpected division default: %+v", r.Division)
	}
	// Older issue without <!-- aitown:division --> returns empty reason cleanly.
	oldBody := "User text" + specMarker + "## Specification\nPlan\n## Acceptance criteria\n- Done\n"
	if got := divisionReasonFromBody(oldBody); got != "" {
		t.Fatalf("expected empty reason for older issue, got %q", got)
	}
}

func TestTelegramItemShowsDivisionReasonInOneLine(t *testing.T) {
	p := newPanel(t)
	typ := "feature"
	p.fill("refining", 1, func(_ int, item *board.Item) {
		item.Type = &typ
		item.AllowedMoves = []string{"backlog", "ready"}
		item.Division = &board.DivisionView{
			Mode:     board.DivisionDivide,
			Agents:   []board.Agent{},
			Reason:   "Linha um\nlinha dois porque os módulos são independentes.",
			Editable: true,
		}
	})
	open := p.view("item:" + itemRef(testRepo, 1))
	if !strings.Contains(open.Text, "Divisão: Linha um linha dois porque os módulos são independentes.") {
		t.Fatalf("telegram item did not show division reason on one line:\n%s", open.Text)
	}
}

func TestPartNamedAgentWinsOverOwnerListOrder(t *testing.T) {
	f := newAgentFixture(t)
	refining(f.fixture)
	// Owner list is [claude, codex], part "a" explicitly names codex, part "b" uses configured order (null).
	if code := f.api(t, "PUT", "/api/v1/items/"+testRepo+"/12/division", `{"mode":"divide","agents":[{"cli":"claude","provider":"anthropic","model":"claude-sonnet-5-6"},{"cli":"codex","provider":"openai","model":"gpt-6.2-sol"}]}`, nil); code != 200 {
		t.Fatalf("put division: %d", code)
	}
	pa, pb := testPart("a"), testPart("b", "a")
	pa.Agent = &board.Agent{CLI: cliCodex, Provider: "openai", Model: "gpt-6.2-sol"}
	f.agents.script(cliHermes, step{summary: planSummary(pa, pb)})
	f.until(t, func() bool { return hasSpec(card{issue: f.f.i}) && f.record12().Active == nil })
	f.ticks(1)

	// Approve and start part "a": it must run on codex (NOT claude), and if codex hits quota it falls back to claude.
	f.agents.script(cliCodex, step{failure: "quota"})
	d := f.detail(t)
	if code := f.api(t, "POST", "/api/v1/items/"+testRepo+"/12/move", `{"from":"refining","to":"ready","content_version":"`+d.ContentVersion+`"}`, nil); code != 200 {
		t.Fatalf("approve: %d", code)
	}
	f.until(t, func() bool { return len(f.ran("engineer")) >= 2 })
	if got := f.ran("engineer"); !slices.Equal(got[:2], []string{cliCodex, cliClaude}) {
		t.Fatalf("expected part a to run on [codex, claude], got %v", got)
	}

	// Verify assign and chainFor also keep the named agent first, then owner order.
	f.s.mu.Lock()
	r := &record{
		Division: &board.DivisionChoice{
			Mode: board.DivisionDivide,
			Agents: []board.Agent{
				{CLI: cliClaude, Provider: "anthropic", Model: "claude-sonnet-5-6"},
				{CLI: cliCodex, Provider: "openai", Model: "gpt-6.2-sol"},
				{CLI: cliPi, Provider: "zai", Model: "zai/glm-5.4"},
			},
		},
		Plan: &taskPlan{Contract: "c", Parts: []*planPart{{PartSpec: testPart("x"), State: board.PartQueued, Work: &record{}}}},
	}
	r.link()
	if why, _ := f.s.applyLeadAction(t.Context(), card{repo: testRepo, issue: f.f.i}, r,
		&board.LeadAction{Action: "assign", Part: "x", Agent: &board.Agent{CLI: cliPi, Provider: "zai", Model: "zai/glm-5.4"}}, "assign-1"); why != "" {
		f.s.mu.Unlock()
		t.Fatalf("assign refused: %s", why)
	}
	chain := f.s.chainFor(r.part("x").Work, "engineer")
	f.s.mu.Unlock()
	if len(chain) != 3 || chain[0].CLI != cliPi || chain[1].CLI != cliClaude || chain[2].CLI != cliCodex {
		t.Fatalf("expected [pi, claude, codex] after assign, got %+v", chain)
	}
}

func TestDivisionChangedWhileLeadWorksRerunsWithoutCorrection(t *testing.T) {
	// Case A: Owner switches to single while Lead is working on a 2-part plan -> rerun with single prompt, no correction.
	f := newAgentFixture(t)
	refining(f.fixture)
	twoParts := planSummary(testPart("a"), testPart("b"))
	f.agents.script(cliHermes,
		step{summary: twoParts, running: true},
		step{summary: leadJSONWithNullPlan("Dono pediu um agente só.")},
	)
	f.working(t, "lead", 1)
	firstID := f.record12().Active.ID
	if code := f.api(t, "PUT", "/api/v1/items/"+testRepo+"/12/division", `{"mode":"single"}`, nil); code != 200 {
		t.Fatalf("put single while Lead runs: %d", code)
	}
	f.agents.end(firstID)
	f.until(t, func() bool { return f.record12().LeadDone && f.record12().Active == nil })
	if len(f.ran("lead")) != 2 {
		t.Fatalf("expected 2 lead runs (rerun with new choice), got %d", len(f.ran("lead")))
	}
	runs := f.record12().Runs
	if runs[0].State != "stopped" || runs[0].Error != nil || len(runs[0].Problems) != 0 {
		t.Fatalf("first run should stop without failure/problems: %+v", runs[0])
	}
	if !strings.Contains(f.lastPrompt("lead"), "do NOT divide") || strings.Contains(f.f.i.Body, planOpen) {
		t.Fatalf("second run did not use single prompt or wrote a plan")
	}

	// Case B: Owner switches to divide while Lead is working on a null plan -> rerun with divide prompt.
	f2 := newAgentFixture(t)
	refining(f2.fixture)
	f2.agents.script(cliHermes,
		step{summary: leadJSONWithNullPlan("Pequena."), running: true},
		step{summary: twoParts},
	)
	f2.working(t, "lead", 1)
	id2 := f2.record12().Active.ID
	if code := f2.api(t, "PUT", "/api/v1/items/"+testRepo+"/12/division", `{"mode":"divide"}`, nil); code != 200 {
		t.Fatalf("put divide while Lead runs: %d", code)
	}
	f2.agents.end(id2)
	f2.until(t, func() bool { return f2.record12().LeadDone && f2.record12().Active == nil })
	if len(f2.ran("lead")) != 2 || f2.record12().Runs[0].State != "stopped" || !strings.Contains(f2.f.i.Body, planOpen) {
		t.Fatalf("expected rerun with divide prompt: runs=%+v body=%s", f2.record12().Runs, f2.f.i.Body)
	}

	// Case C: Owner switches to single while Lead runs, and the answer happens to have plan: null -> accepted with 1 run.
	f3 := newAgentFixture(t)
	refining(f3.fixture)
	f3.agents.script(cliHermes, step{summary: leadJSONWithNullPlan("Um agente resolve."), running: true})
	f3.working(t, "lead", 1)
	id3 := f3.record12().Active.ID
	if code := f3.api(t, "PUT", "/api/v1/items/"+testRepo+"/12/division", `{"mode":"single"}`, nil); code != 200 {
		t.Fatalf("put single while Lead runs: %d", code)
	}
	f3.agents.end(id3)
	f3.until(t, func() bool { return f3.record12().LeadDone && f3.record12().Active == nil })
	if len(f3.ran("lead")) != 1 || f3.record12().Runs[0].State != "succeeded" {
		t.Fatalf("compatible answer should be accepted without rerun: %+v", f3.record12().Runs)
	}
}

func TestDivisionAndPartAgentFailedCallsLeaveNoHalfChange(t *testing.T) {
	// 1. putDivision with GitHub 502 on label move leaves record and history untouched.
	f := newAgentFixture(t)
	refining(f.fixture)
	f.agents.script(cliHermes, step{summary: planSummary(testPart("a"), testPart("b"))})
	f.until(t, func() bool { return hasSpec(card{issue: f.f.i}) && f.record12().Active == nil })
	f.ticks(1)
	d := f.detail(t)
	if code := f.api(t, "POST", "/api/v1/items/"+testRepo+"/12/move", `{"from":"refining","to":"ready","content_version":"`+d.ContentVersion+`"}`, nil); code != 200 {
		t.Fatalf("approve: %d", code)
	}
	savedDigest := f.record12().ReadyDigest
	base := f.s.g.client.Transport
	failLabels := true
	f.s.g.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if failLabels && req.Method == "POST" && strings.HasSuffix(req.URL.Path, "/labels") {
			rec := httptest.NewRecorder()
			rec.WriteHeader(502)
			return rec.Result(), nil
		}
		return base.RoundTrip(req)
	})
	if w := apiRaw(f, "PUT", "/api/v1/items/"+testRepo+"/12/division", `{"mode":"single"}`); w.Code != 502 {
		t.Fatalf("expected 502 on GitHub label failure, got %d: %s", w.Code, w.Body)
	}
	failLabels = false
	r := f.record12()
	if r.Division != nil || len(r.DivisionEvents) != 0 || r.ReadyDigest != savedDigest || !r.LeadDone || r.ReplanNote != "" {
		t.Fatalf("half change left in memory after 502: div=%+v events=%+v digest=%q leadDone=%v note=%q", r.Division, r.DivisionEvents, r.ReadyDigest, r.LeadDone, r.ReplanNote)
	}

	// 2. putPartAgent with GitHub 502 on PATCH leaves PlanDigest, PendingPlanDigest, and events untouched.
	f2 := newAgentFixture(t)
	refining(f2.fixture)
	f2.agents.script(cliHermes, step{summary: planSummary(testPart("a"), testPart("b"))})
	f2.until(t, func() bool { return hasSpec(card{issue: f2.f.i}) && f2.record12().Active == nil })
	oldDigest := f2.record12().PlanDigest
	base2 := f2.s.g.client.Transport
	f2.s.g.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method == "PATCH" && req.URL.Path == "/repos/"+testRepo+"/issues/12" {
			rec := httptest.NewRecorder()
			rec.WriteHeader(502)
			return rec.Result(), nil
		}
		return base2.RoundTrip(req)
	})
	if w := apiRaw(f2, "PUT", "/api/v1/items/"+testRepo+"/12/parts/a/agent", `{"cli":"codex","provider":"openai","model":"gpt-6.2-sol"}`); w.Code != 502 {
		t.Fatalf("expected 502 on PATCH failure, got %d: %s", w.Code, w.Body)
	}
	r2 := f2.record12()
	if r2.PlanDigest != oldDigest || r2.PendingPlanDigest != "" || len(r2.DivisionEvents) != 0 {
		t.Fatalf("half change after part agent 502: plan=%q pending=%q events=%+v", r2.PlanDigest, r2.PendingPlanDigest, r2.DivisionEvents)
	}

	// 3. putDivision and createItem with failed save() leave nothing in memory.
	if os.Geteuid() == 0 {
		t.Skip("chmod 0500 does not prevent root writes")
	}
	stateDir := f2.s.state.dir
	if err := os.Chmod(stateDir, 0500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(stateDir, 0700) }()
	if w := apiRaw(f2, "PUT", "/api/v1/items/"+testRepo+"/12/division", `{"mode":"single"}`); w.Code != 503 {
		t.Fatalf("expected 503 on save failure, got %d: %s", w.Code, w.Body)
	}
	if f2.record12().Division != nil || len(f2.record12().DivisionEvents) != 0 || !f2.record12().LeadDone {
		t.Fatalf("putDivision save failure left memory mutated: %+v %+v %v", f2.record12().Division, f2.record12().DivisionEvents, f2.record12().LeadDone)
	}
	if w := apiRaw(f2, "POST", "/api/v1/items", `{"repo":"`+testRepo+`","title":"Unsaved","body":"b","type":"feature","priority":"medium","division":{"mode":"single"}}`); w.Code != 503 {
		t.Fatalf("expected 503 on createItem save failure, got %d: %s", w.Code, w.Body)
	}
	f2.s.mu.Lock()
	for k, rec := range f2.s.state.data.Items {
		if k != key(testRepo, 12) && rec != nil {
			f2.s.mu.Unlock()
			t.Fatalf("createItem save failure left record %s in memory: %+v", k, rec)
		}
	}
	f2.s.mu.Unlock()
}

func TestPartAgentCrashBetweenPatchAndSaveRecovers(t *testing.T) {
	f := newAgentFixture(t)
	refining(f.fixture)
	f.agents.script(cliHermes, step{summary: planSummary(testPart("a"), testPart("b"))})
	f.until(t, func() bool { return hasSpec(card{issue: f.f.i}) && f.record12().Active == nil })
	oldDigest := f.record12().PlanDigest

	fired := crashAt(t, "part-agent-patched")
	func() {
		defer func() { _ = recover() }()
		_ = apiRaw(f, "PUT", "/api/v1/items/"+testRepo+"/12/parts/a/agent", `{"cli":"codex","provider":"openai","model":"gpt-6.2-sol"}`)
	}()
	if !*fired {
		t.Fatal("crashPoint did not fire")
	}
	newDigest := planBlockDigest(f.f.i.Body)
	if newDigest == oldDigest {
		t.Fatal("GitHub issue body was not patched before crash")
	}

	// Simulate restart: reload state from disk. PlanDigest is still old, PendingPlanDigest is new.
	copyDir := t.TempDir()
	saved, err := os.ReadFile(filepath.Join(f.s.state.dir, "dispatcher.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copyDir, "dispatcher.json"), saved, 0600); err != nil {
		t.Fatal(err)
	}
	reloaded, err := openState(copyDir)
	if err != nil {
		t.Fatal(err)
	}
	defer reloaded.lock.Close()
	rec := reloaded.data.Items[key(testRepo, 12)]
	if rec.PlanDigest != oldDigest || rec.PendingPlanDigest != newDigest {
		t.Fatalf("unexpected crash state: plan=%q pending=%q want old=%q new=%q", rec.PlanDigest, rec.PendingPlanDigest, oldDigest, newDigest)
	}
	// Replace live state in memory with the reloaded disk state, approve new content, and tick.
	f.s.mu.Lock()
	f.s.state.data = reloaded.data
	f.s.mu.Unlock()
	f.ticks(1)
	d := f.detail(t)
	if code := f.api(t, "POST", "/api/v1/items/"+testRepo+"/12/move", `{"from":"refining","to":"ready","content_version":"`+d.ContentVersion+`"}`, nil); code != 200 {
		t.Fatalf("approve after crash: %d", code)
	}
	f.until(t, func() bool { return f.record12().Plan != nil || f.blocked() })
	if f.blocked() {
		t.Fatalf("task blocked after crash recovery: %s", f.record12().BlockedReason)
	}
	if f.record12().PlanDigest != newDigest || f.record12().PendingPlanDigest != "" {
		t.Fatalf("PendingPlanDigest not promoted/cleared: plan=%q pending=%q", f.record12().PlanDigest, f.record12().PendingPlanDigest)
	}
}

func TestDivisionChangingOnlyAgentsOnAnsweredDivideDoesNotReplan(t *testing.T) {
	f := newAgentFixture(t)
	refining(f.fixture)
	if code := f.api(t, "PUT", "/api/v1/items/"+testRepo+"/12/division", `{"mode":"divide"}`, nil); code != 200 {
		t.Fatalf("put divide: %d", code)
	}
	f.agents.script(cliHermes, step{summary: leadJSONWithNullPlan("Não é possível dividir sem acoplamento.")})
	f.until(t, func() bool { return f.record12().LeadDone && f.record12().Active == nil })
	f.ticks(1)
	d := f.detail(t)
	if code := f.api(t, "POST", "/api/v1/items/"+testRepo+"/12/move", `{"from":"refining","to":"ready","content_version":"`+d.ContentVersion+`"}`, nil); code != 200 {
		t.Fatalf("approve: %d", code)
	}
	savedDigest := f.record12().ReadyDigest
	if code := f.api(t, "PUT", "/api/v1/items/"+testRepo+"/12/division", `{"mode":"divide","agents":[{"cli":"codex","provider":"openai","model":"gpt-6.2-sol"}]}`, nil); code != 200 {
		t.Fatalf("change only agents: %d", code)
	}
	r := f.record12()
	if !f.current("ready") || r.ReadyDigest != savedDigest || !r.LeadDone || r.ReplanNote != "" {
		t.Fatalf("changing only agents triggered useless replan: labels=%v digest=%q leadDone=%v note=%q", f.f.i.Labels, r.ReadyDigest, r.LeadDone, r.ReplanNote)
	}
}

func TestResolveAllowedAgentEnforcesTeamWhenListIsEmpty(t *testing.T) {
	f := newAgentFixture(t)
	// Remove codex from the engineering team.
	if err := f.s.choices.set("engineer", []AgentEntry{
		{CLI: cliClaude, Provider: "anthropic", Model: "claude-sonnet-5-6"},
		{CLI: cliPi, Provider: "zai", Model: "zai/glm-5.4"},
	}, 0, f.s.models); err != nil {
		t.Fatalf("update engineer team: %v", err)
	}
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	r := &record{}
	if _, ok := f.s.resolveAllowedAgentLocked(r, AgentEntry{CLI: cliCodex, Provider: "openai", Model: "gpt-6.2-sol"}); ok {
		t.Fatal("resolveAllowedAgentLocked accepted codex after it was removed from the engineering team")
	}
	if _, ok := f.s.resolveAllowedAgentLocked(r, AgentEntry{CLI: cliClaude, Provider: "anthropic", Model: "claude-sonnet-5-6"}); !ok {
		t.Fatal("resolveAllowedAgentLocked refused claude which is in the engineering team")
	}
	// An item that already started with codex keeps its own team untouched.
	running := &record{AgentChains: map[string][]AgentEntry{
		"engineer": {{CLI: cliCodex, Provider: "openai", Model: "gpt-6.2-sol"}},
	}}
	if _, ok := f.s.resolveAllowedAgentLocked(running, AgentEntry{CLI: cliCodex, Provider: "openai", Model: "gpt-6.2-sol"}); !ok {
		t.Fatal("running item lost an agent from its own team")
	}
}

func TestDivisionAndPartAgentReviewerCheckTable(t *testing.T) {
	// Realistic reviewer-independence stub: normal needs 1 reviewer outside author vendors; sensitive needs 2.
	// Reviewers available: google (agy) and openai (codex).
	reviewers := []string{"google", "openai"}
	fakeCheck := func(authors []AgentEntry, sensitive bool) []board.RunProblem {
		need := 1
		if sensitive {
			need = 2
		}
		authorVendors := map[string]bool{}
		for _, a := range authors {
			for _, v := range vendors(a.Provider, a.Model) {
				authorVendors[v] = true
			}
		}
		avail := 0
		for _, rv := range reviewers {
			if !authorVendors[rv] {
				avail++
			}
		}
		if avail < need {
			return []board.RunProblem{{Field: "agents", Problem: "não sobram revisores independentes"}}
		}
		return nil
	}
	claude := AgentEntry{CLI: cliClaude, Provider: "anthropic", Model: "claude-sonnet-5-6"}
	codex := AgentEntry{CLI: cliCodex, Provider: "openai", Model: "gpt-6.2-sol"}
	agy := AgentEntry{CLI: cliAGY, Provider: "google", Model: ""}

	cases := []struct {
		name      string
		entries   []AgentEntry
		sensitive bool
		wantOK    bool
	}{
		{"single valid normal", []AgentEntry{codex}, false, true},
		{"single valid sensitive", []AgentEntry{claude}, true, true},
		{"single invalid sensitive", []AgentEntry{codex}, true, false},
		{"three fallbacks where one works sensitive", []AgentEntry{codex, agy, claude}, true, true},
		{"two fallbacks where neither works sensitive", []AgentEntry{codex, agy}, true, false},
		{"empty list allowed", nil, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			probs := checkDivisionReviewers(tc.entries, tc.sensitive, fakeCheck)
			if tc.wantOK && len(probs) > 0 {
				t.Fatalf("expected allowed, got %+v", probs)
			}
			if !tc.wantOK && len(probs) == 0 {
				t.Fatal("expected refusal")
			}
		})
	}

	// Whole-plan check for putPartAgent: part a = claude, part b = codex leaves only google (1 < 2 for sensitive).
	pa, pb := testPart("a"), testPart("b")
	pa.Agent = &board.Agent{CLI: cliClaude, Provider: "anthropic", Model: "claude-sonnet-5-6"}
	pb.Agent = &board.Agent{CLI: cliCodex, Provider: "openai", Model: "gpt-6.2-sol"}
	if probs := fakeCheck(planAuthors(planSpec{Parts: []board.PartSpec{pa, pb}}), true); len(probs) == 0 {
		t.Fatal("whole-plan check should refuse claude + codex when sensitive needs 2 reviewers")
	}
	pb.Agent = &board.Agent{CLI: cliClaude, Provider: "anthropic", Model: "claude-sonnet-5-6"}
	if probs := fakeCheck(planAuthors(planSpec{Parts: []board.PartSpec{pa, pb}}), true); len(probs) > 0 {
		t.Fatalf("whole-plan check should allow claude + claude: %+v", probs)
	}
}
