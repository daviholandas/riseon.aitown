package dispatch

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

// A server that ran omp keeps its role choices, holds, plans and work in progress: they are read as pi. The history
// keeps the name of the agent that did each run.
func TestStateSavedWithOmpIsReadAsPi(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(agentsFileName, `{"roles":{"engineer":{"entries":[{"cli":"omp","provider":"zai","model":"zai/glm-5.3"}],"version":7}}}`)
	write("dispatcher.json", `{"Days":{},"AgentHolds":{"omp/zai":{"Kind":"quota","Count":2},"codex/openai":{"Kind":"login","Count":1}},
		"Items":{"owner/repo#1":{
			"Runs":[{"id":"r1","cli":"omp","tokens":1}],
			"AgentChains":{"engineer":[{"cli":"omp","provider":"zai","model":"zai/glm-5.3"}]},
			"AgentQueue":[{"Role":"engineer","From":{"cli":"omp","provider":"zai","model":"zai/glm-5.3"},"Failed":[{"cli":"omp","provider":"kilo","model":"kilo/owner/model"}]}],
			"Active":{"ID":"a1","Result":{"cli":"omp","input_tokens":9007199254740993},"Work":{"Role":"engineer","Agent":{"cli":"omp","provider":"zai","model":"zai/glm-5.3"}}},
			"Plan":{"Parts":[{"id":"api","agent":{"cli":"omp","provider":"zai"},"Work":{"AgentChains":{"engineer":[{"cli":"omp","provider":"zai","model":"zai/glm-5.3"}]}}}]},
			"TokenBase":9007199254740993}}}`)

	db := testDB(t, dir)
	choice := openAgentStore(db).current("engineer", openModelStore(db))
	want := AgentEntry{cliPi, "zai", "zai/glm-5.3"}
	if !choice.Customized || choice.Version != 7 || len(choice.Entries) != 1 || choice.Entries[0] != want {
		t.Fatalf("stored choice = %+v", choice)
	}

	st, err := openState(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.close()
	if st.data.AgentHolds["pi/zai"].Count != 2 || st.data.AgentHolds["codex/openai"].Count != 1 || len(st.data.AgentHolds) != 2 {
		t.Errorf("holds = %+v", st.data.AgentHolds)
	}
	r := st.data.Items["owner/repo#1"]
	part := r.Plan.Parts[0]
	for name, got := range map[string]string{
		"chain": r.AgentChains["engineer"][0].CLI, "from": r.AgentQueue[0].From.CLI, "failed": r.AgentQueue[0].Failed[0].CLI,
		"active": r.Active.Work.Agent.CLI, "receipt": r.Active.Result.CLI, "part": part.Agent.CLI,
		"part chain": part.Work.AgentChains["engineer"][0].CLI,
	} {
		if got != cliPi {
			t.Errorf("%s = %q, want pi", name, got)
		}
	}
	if r.Runs[0].CLI != cliBeforePi {
		t.Errorf("the history was renamed: %q", r.Runs[0].CLI)
	}
	if r.TokenBase != 9007199254740993 {
		t.Errorf("a number changed: %d", r.TokenBase)
	}
	// A plan the owner approved before the change is still a valid plan.
	e, err := partAgent(board.Agent{CLI: "omp", Provider: "zai", Model: "zai/glm-5.3"})
	if err != nil || e != want {
		t.Errorf("part agent = %+v, %v", e, err)
	}
}
