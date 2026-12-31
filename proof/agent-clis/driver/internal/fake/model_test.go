package fake

import (
	"testing"
	"time"
)

func TestFlattenRecordsNamespaceTools(t *testing.T) {
	tools := []respTool{
		{Type: "function", Name: "shell"},
		{Type: "namespace", Name: "mcp__sandbox", Tools: []respTool{
			{Type: "function", Name: "sandbox_read_file"},
			{Type: "function", Name: "sandbox_run_command"},
		}},
	}
	var refs []toolRef
	var names []string
	flatten(tools, "", &refs, &names)

	wantRefs := []toolRef{
		{Name: "shell"},
		{Name: "sandbox_read_file", Namespace: "mcp__sandbox"},
		{Name: "sandbox_run_command", Namespace: "mcp__sandbox"},
	}
	if len(refs) != len(wantRefs) {
		t.Fatalf("refs = %+v, want %+v", refs, wantRefs)
	}
	for i := range wantRefs {
		if refs[i] != wantRefs[i] {
			t.Errorf("ref %d = %+v, want %+v", i, refs[i], wantRefs[i])
		}
	}
	for _, want := range []string{"mcp__sandbox__sandbox_read_file", "sandbox_read_file", "shell"} {
		if !contains(names, want) {
			t.Errorf("names %v lack %q", names, want)
		}
	}
}

func TestResolve(t *testing.T) {
	m := New(Scenario{})
	m.recordTools([]string{"mcp__sandbox__sandbox_read_file", "sandbox_read_file"}, []toolRef{
		{Name: "sandbox_read_file", Namespace: "mcp__sandbox"},
	})

	if ref, ok := m.resolve("sandbox_read_file"); !ok || ref.Name != "sandbox_read_file" || ref.Namespace != "mcp__sandbox" {
		t.Errorf("resolve by plain name = %+v, %v", ref, ok)
	}
	if ref, ok := m.resolve("mcp__sandbox__sandbox_read_file"); !ok || ref.Namespace != "mcp__sandbox" {
		t.Errorf("resolve by qualified name = %+v, %v", ref, ok)
	}
	if ref, ok := m.resolve("Bash"); ok || ref.Name != "Bash" {
		t.Errorf("resolve of a tool that is not exposed = %+v, %v; want the name back and false", ref, ok)
	}
}

func TestPickAdvancesPastAStuckStep(t *testing.T) {
	m := New(Scenario{Steps: []Step{{Tool: "a"}, {Tool: "b"}}})
	if step, _ := m.pick(0); step.Tool != "a" {
		t.Fatalf("first answer = %+v, want tool a", step)
	}
	// The CLI answers the same history again three times: the script moves on.
	for range 2 {
		m.pick(0)
	}
	if step, _ := m.pick(0); step.Tool != "b" {
		t.Fatalf("after three identical requests = %+v, want tool b", step)
	}
}

func TestPickKeepsAQuotaStep(t *testing.T) {
	m := New(Scenario{Steps: []Step{{Tool: "a"}, {Quota: true}}})
	for range 10 {
		if step, _ := m.pick(1); !step.Quota {
			t.Fatalf("quota step was skipped: %+v", step)
		}
	}
}

func TestPickRepeatsAndEnds(t *testing.T) {
	m := New(Scenario{Steps: []Step{{Tool: "a", Repeat: 3}, {Text: "done"}}})
	for i := range 3 {
		if step, _ := m.pick(i); step.Tool != "a" {
			t.Fatalf("answer %d = %+v, want tool a", i, step)
		}
	}
	if step, _ := m.pick(3); step.Text != "done" {
		t.Fatalf("answer 3 = %+v, want the final text", step)
	}
	if step, _ := m.pick(9); step.Text != "end of script" {
		t.Fatalf("answer past the script = %+v, want the end marker", step)
	}
}

func TestSetScenarioClearsTheState(t *testing.T) {
	m := New(Scenario{Steps: []Step{{Hang: time.Second}}})
	m.pick(0)
	m.Record("one")
	m.SetScenario(Scenario{Steps: []Step{{Text: "x"}}})
	st := m.State()
	if len(st.Net) != 0 || st.Requests != 0 || len(st.Steps) != 1 {
		t.Fatalf("state after SetScenario = %+v, want it cleared", st)
	}
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
