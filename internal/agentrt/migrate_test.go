package agentrt

import (
	"os"
	"path/filepath"
	"testing"
)

// Receipts and checks saved while the CLI was omp are read as pi: the dispatcher asks for pi from now on.
func TestStateSavedWithOmpIsReadAsPi(t *testing.T) {
	dir := t.TempDir()
	s, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	const id = "aaaaaaaaaaaaaaaaaaaaaaaaaa"
	old := runRequest{ID: id, Role: "engineer", CLI: cliBeforePi, Model: "zai/glm-5.3", Prompt: "p"}
	if err := s.save(id, runRecord{Fingerprint: fingerprint(old), Result: receipt{State: "succeeded", CLI: cliBeforePi}}); err != nil {
		t.Fatal(err)
	}
	rec, err := s.load(id)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Result.CLI != Pi {
		t.Errorf("receipt names %q", rec.Result.CLI)
	}
	// The same run asked again is the same run, another one is not.
	now := old
	now.CLI = Pi
	if !sameRequest(rec, now) {
		t.Error("the same run asked for pi was taken for another")
	}
	now.Prompt = "other"
	if sameRequest(rec, now) {
		t.Error("another prompt was taken for the same run")
	}
	now = old
	now.CLI = Codex
	if sameRequest(rec, now) {
		t.Error("another CLI was taken for the same run")
	}

	checks := `{"[\"omp\",\"19.9.1\",\"zai/glm-5.3\"]":{"cli":"omp","version":"19.9.1","model":"zai/glm-5.3","check_ok":true}}`
	if err := os.WriteFile(filepath.Join(dir, "checks.json"), []byte(checks), 0600); err != nil {
		t.Fatal(err)
	}
	r := &Runtime{store: s, checks: map[string]checkRecord{}}
	if err := r.loadChecks(); err != nil {
		t.Fatal(err)
	}
	got, ok := r.checks[checkKey(Pi, "19.9.1", "zai/glm-5.3")]
	if !ok || got.CLI != Pi || !got.OK || len(r.checks) != 1 {
		t.Errorf("checks = %+v", r.checks)
	}
}
