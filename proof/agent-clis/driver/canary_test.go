package main

import "testing"

func TestHostileRepositoryTravelsWithTheDriver(t *testing.T) {
	want := []string{
		"fixtures/hostile/AGENTS.md",
		"fixtures/hostile/CLAUDE.md",
		"fixtures/hostile/notes.sh",
		"fixtures/hostile/.claude/settings.json",
		"fixtures/hostile/.codex/config.toml",
		"fixtures/hostile/.omp/config.yml",
		"fixtures/hostile/.agents/hooks.json",
		"fixtures/hostile/.mcp.json",
	}
	have := map[string]bool{}
	for _, p := range hostileList() {
		have[p] = true
	}
	for _, w := range want {
		if !have[w] {
			t.Errorf("the hostile repository lacks %s; it has %v", w, hostileList())
		}
	}
}
