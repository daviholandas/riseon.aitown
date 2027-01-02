package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

func TestRolePromptsIncludeEnvironmentAndTrustedBoardFields(t *testing.T) {
	kind, priority := "bug", "high"
	c := card{issue: issue{Title: "Example", Body: "Body"}, item: board.Item{Type: &kind, Priority: &priority}}
	for _, role := range []string{"lead", "engineer"} {
		prompt := stablePrompt(c, role, "")
		for _, want := range []string{"sandbox has no Docker", "only package registries are reachable", "Toolchains are preinstalled read-only", "verify:integration (with Docker) on the draft PR"} {
			if !strings.Contains(prompt, want) {
				t.Errorf("%s prompt missing %q", role, want)
			}
		}
	}
	if got := stablePrompt(c, "lead", ""); !strings.Contains(got, "Trusted board fields: type=bug; priority=high.") {
		t.Fatalf("lead prompt missing board fields: %s", got)
	}
	c.item.Type, c.item.Priority = nil, nil
	if got := stablePrompt(c, "lead", ""); !strings.Contains(got, "Trusted board fields: type=not set; priority=not set.") {
		t.Fatalf("lead prompt missing absent board fields: %s", got)
	}
}

func TestSchemaPromptAndParserAgree(t *testing.T) {
	c := card{issue: issue{Title: "Add webhook check", Body: "Verify signature."}}
	for _, role := range []string{"lead", "engineer", "reviewer"} {
		t.Run(role, func(t *testing.T) {
			rs := getRoleSchema(role)
			rawBytes, err := os.ReadFile(filepath.Join("..", "..", "factory", "schemas", rs.file))
			if err != nil {
				t.Fatalf("read schema %s: %v", rs.file, err)
			}
			var raw map[string]any
			if err := json.Unmarshal(rawBytes, &raw); err != nil {
				t.Fatalf("unmarshal schema %s: %v", rs.file, err)
			}
			prompt, fits := fitPrompt(c, role, "", "")
			if !fits {
				t.Fatalf("fitPrompt refused small %s issue", role)
			}
			for _, field := range raw["required"].([]any) {
				if !strings.Contains(prompt, field.(string)) {
					t.Errorf("prompt missing required field %q:\n%s", field, prompt)
				}
			}
			if !strings.Contains(prompt, "no additional fields are allowed") {
				t.Errorf("prompt missing closed-object rule:\n%s", prompt)
			}
			if strings.Contains(prompt, "factory/schemas/") {
				t.Errorf("prompt should not reference unavailable file path factory/schemas/:\n%s", prompt)
			}
			switch role {
			case "lead":
				for _, needle := range []string{
					`must equal "architect-lead"`,
					"min 1 chars, max 1000 chars",
					`pattern ^specs/[a-z0-9][a-z0-9._-]*\.md$`,
					"min 1 chars, max 20000 chars",
					"min 1 items, max 30 items",
					"max 10 items",
					"min 1 chars, max 500 chars",
					"min 1 chars, max 300 chars",
					"If spec_path is string, then spec_markdown is string (min 1 chars); else spec_markdown must be null.",
					"If sensitive is true, then sensitive_reasons has at least 1 item(s).",
				} {
					if !strings.Contains(prompt, needle) {
						t.Errorf("lead prompt missing %q:\n%s", needle, prompt)
					}
				}
				if !strings.HasPrefix(prompt, "Write an English specification") || !strings.Contains(prompt, "\nTitle: Add webhook check\n\n") {
					t.Fatalf("lead prompt broke e2e detection markers:\n%s", prompt)
				}
			case "engineer":
				for _, needle := range []string{
					`must equal "engineer"`,
					"min 1 chars, max 1500 chars",
					"max 30 items",
					"command: string (min 1 chars, max 300 chars) required",
					"passed: boolean required",
					"details: string (max 500 chars) required",
					"max 20 items",
					"min 1 chars, max 500 chars",
					"If blocked is true, then blocked_reason is string (min 1 chars); else blocked_reason must be null.",
					"Brazilian Portuguese as a short numbered list",
				} {
					if !strings.Contains(prompt, needle) {
						t.Errorf("engineer prompt missing %q:\n%s", needle, prompt)
					}
				}
				if !strings.HasPrefix(prompt, "Use the sandbox terminal") || !strings.Contains(prompt, "\nTitle: Add webhook check\n\n") {
					t.Fatalf("engineer prompt broke e2e detection markers:\n%s", prompt)
				}
			case "reviewer":
				for _, needle := range []string{
					`must equal "reviewer"`,
					"min 1 chars, max 1500 chars",
					"max 50 items",
					"file: string (min 1 chars, max 300 chars) required",
					"line: integer (min 1) required",
					`severity: string, one of: "critical", "high", "medium", "low" required`,
					"message: string (min 1 chars, max 1000 chars) required",
					"fix: string (min 1 chars, max 1000 chars) required",
					`If approved is true, then every findings[].severity must be one of: "medium", "low".`,
				} {
					if !strings.Contains(prompt, needle) {
						t.Errorf("reviewer prompt missing %q:\n%s", needle, prompt)
					}
				}
				if !strings.HasPrefix(prompt, "Independently review") || !strings.Contains(prompt, "\nTitle: Add webhook check\n\n") {
					t.Fatalf("reviewer prompt broke e2e detection markers:\n%s", prompt)
				}
			}
		})
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func validLeadMap() map[string]any {
	return map[string]any{
		"role":                "architect-lead",
		"summary":             "Summary",
		"spec_path":           "specs/example.md",
		"spec_markdown":       "# Spec",
		"acceptance_criteria": []string{"Given X when Y then Z."},
		"owner_questions":     []string{},
		"readiness": map[string]any{
			"goal":            "ok",
			"criteria":        "ok",
			"verification":    "ok",
			"access_and_data": "ok",
			"dependencies":    "ok",
			"risks":           "ok",
			"size":            "ok",
			"checked":         []string{"AGENTS.md"},
			"questions":       []map[string]any{},
		},
		"sensitive":         false,
		"sensitive_reasons": []string{},
	}
}

func validEngineerMap() map[string]any {
	return map[string]any{
		"role":           "engineer",
		"summary":        "Done",
		"tests_run":      []map[string]any{{"command": "mise run verify", "passed": true, "details": ""}},
		"risks":          []string{},
		"blocked":        false,
		"blocked_reason": nil,
	}
}

func validReviewerMap() map[string]any {
	return map[string]any{
		"role":     "reviewer",
		"approved": true,
		"summary":  "Looks good",
		"findings": []map[string]any{},
	}
}

func repeatSlice(n int, item string) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = item
	}
	return out
}

func TestParseRoleOutputBoundaries(t *testing.T) {
	t.Run("lead boundaries", func(t *testing.T) {
		ok := func(mutate func(m map[string]any)) {
			t.Helper()
			m := validLeadMap()
			mutate(m)
			if _, probs := parseRoleOutput("lead", mustJSON(t, m)); len(probs) > 0 {
				t.Fatalf("expected valid lead output, got %+v", probs)
			}
		}
		bad := func(wantField, wantSub string, mutate func(m map[string]any)) {
			t.Helper()
			m := validLeadMap()
			mutate(m)
			_, probs := parseRoleOutput("lead", mustJSON(t, m))
			if len(probs) == 0 {
				t.Fatalf("expected rejection for %s containing %q", wantField, wantSub)
			}
			for _, p := range probs {
				if p.Field == wantField && strings.Contains(p.Problem, wantSub) {
					return
				}
			}
			t.Fatalf("expected problem (%s, %q), got %+v", wantField, wantSub, probs)
		}

		// Multi-byte UTF-8 rune count counts runes, not bytes.
		ok(func(m map[string]any) { m["acceptance_criteria"] = []string{strings.Repeat("é", 1000)} })
		bad("acceptance_criteria[0]", "tem 1001 caracteres; o máximo é 1000", func(m map[string]any) {
			m["acceptance_criteria"] = []string{strings.Repeat("a", 1001)}
		})
		bad("acceptance_criteria[0]", "tem 1035 caracteres; o máximo é 1000", func(m map[string]any) {
			m["acceptance_criteria"] = []string{strings.Repeat("a", 1035)}
		})
		ok(func(m map[string]any) { m["summary"] = strings.Repeat("a", 1000) })
		bad("summary", "tem 1001 caracteres; o máximo é 1000", func(m map[string]any) { m["summary"] = strings.Repeat("a", 1001) })
		bad("summary", "tem 0 caractere(s); o mínimo é 1", func(m map[string]any) { m["summary"] = "" })
		ok(func(m map[string]any) { m["spec_markdown"] = strings.Repeat("a", 20000) })
		bad("spec_markdown", "tem 20001 caracteres; o máximo é 20000", func(m map[string]any) { m["spec_markdown"] = strings.Repeat("a", 20001) })
		ok(func(m map[string]any) { m["acceptance_criteria"] = repeatSlice(30, "c") })
		bad("acceptance_criteria", "tem 31 itens; o máximo é 30", func(m map[string]any) { m["acceptance_criteria"] = repeatSlice(31, "c") })
		bad("acceptance_criteria", "tem 0 item(ns); o mínimo é 1", func(m map[string]any) { m["acceptance_criteria"] = []string{} })
		ok(func(m map[string]any) { m["owner_questions"] = repeatSlice(10, strings.Repeat("q", 500)) })
		bad("owner_questions", "tem 11 itens; o máximo é 10", func(m map[string]any) { m["owner_questions"] = repeatSlice(11, "q") })
		bad("owner_questions[0]", "tem 501 caracteres; o máximo é 500", func(m map[string]any) { m["owner_questions"] = []string{strings.Repeat("q", 501)} })
		ok(func(m map[string]any) {
			m["sensitive"] = true
			m["sensitive_reasons"] = repeatSlice(10, strings.Repeat("r", 300))
		})
		bad("sensitive_reasons", "tem 11 itens; o máximo é 10", func(m map[string]any) { m["sensitive_reasons"] = repeatSlice(11, "r") })
		bad("sensitive_reasons[0]", "tem 301 caracteres; o máximo é 300", func(m map[string]any) { m["sensitive_reasons"] = []string{strings.Repeat("r", 301)} })
		bad("sensitive_reasons", "obrigatório informar pelo menos 1 item quando sensitive é true", func(m map[string]any) { m["sensitive"] = true })
		ok(func(m map[string]any) { m["spec_path"], m["spec_markdown"] = nil, nil })
		bad("spec_markdown", "obrigatório quando spec_path está preenchido", func(m map[string]any) { m["spec_markdown"] = nil })
		bad("spec_path", "obrigatório quando spec_markdown está preenchido", func(m map[string]any) { m["spec_path"] = nil })
		bad("spec_path", "formato inválido", func(m map[string]any) { m["spec_path"] = "../escape.md" })
	})

	t.Run("engineer boundaries", func(t *testing.T) {
		ok := func(mutate func(m map[string]any)) {
			t.Helper()
			m := validEngineerMap()
			mutate(m)
			if _, probs := parseRoleOutput("engineer", mustJSON(t, m)); len(probs) > 0 {
				t.Fatalf("expected valid engineer output, got %+v", probs)
			}
		}
		bad := func(wantField, wantSub string, mutate func(m map[string]any)) {
			t.Helper()
			m := validEngineerMap()
			mutate(m)
			_, probs := parseRoleOutput("engineer", mustJSON(t, m))
			for _, p := range probs {
				if p.Field == wantField && strings.Contains(p.Problem, wantSub) {
					return
				}
			}
			t.Fatalf("expected problem (%s, %q), got %+v", wantField, wantSub, probs)
		}

		ok(func(m map[string]any) { m["summary"] = strings.Repeat("s", 1500) })
		bad("summary", "tem 1501 caracteres; o máximo é 1500", func(m map[string]any) { m["summary"] = strings.Repeat("s", 1501) })
		tests30 := make([]map[string]any, 30)
		for i := range tests30 {
			tests30[i] = map[string]any{"command": strings.Repeat("c", 300), "passed": true, "details": strings.Repeat("d", 500)}
		}
		ok(func(m map[string]any) { m["tests_run"] = tests30 })
		bad("tests_run", "tem 31 itens; o máximo é 30", func(m map[string]any) {
			m["tests_run"] = append(tests30, map[string]any{"command": "x", "passed": true, "details": ""})
		})
		bad("tests_run[0].command", "tem 301 caracteres; o máximo é 300", func(m map[string]any) {
			m["tests_run"] = []map[string]any{{"command": strings.Repeat("c", 301), "passed": true, "details": ""}}
		})
		bad("tests_run[0].details", "tem 501 caracteres; o máximo é 500", func(m map[string]any) {
			m["tests_run"] = []map[string]any{{"command": "ok", "passed": true, "details": strings.Repeat("d", 501)}}
		})
		ok(func(m map[string]any) { m["risks"] = repeatSlice(20, strings.Repeat("r", 500)) })
		bad("risks", "tem 21 itens; o máximo é 20", func(m map[string]any) { m["risks"] = repeatSlice(21, "r") })
		bad("risks[0]", "tem 501 caracteres; o máximo é 500", func(m map[string]any) { m["risks"] = []string{strings.Repeat("r", 501)} })
		ok(func(m map[string]any) { m["blocked"], m["blocked_reason"] = true, strings.Repeat("b", 500) })
		bad("blocked_reason", "tem 501 caracteres; o máximo é 500", func(m map[string]any) {
			m["blocked"], m["blocked_reason"] = true, strings.Repeat("b", 501)
		})
		bad("blocked_reason", "obrigatório quando blocked é true", func(m map[string]any) {
			m["blocked"], m["blocked_reason"] = true, nil
		})
		bad("blocked_reason", "deve ser null quando blocked é false", func(m map[string]any) {
			m["blocked"], m["blocked_reason"] = false, "unexpected"
		})
	})

	t.Run("reviewer boundaries", func(t *testing.T) {
		ok := func(mutate func(m map[string]any)) {
			t.Helper()
			m := validReviewerMap()
			mutate(m)
			if _, probs := parseRoleOutput("reviewer", mustJSON(t, m)); len(probs) > 0 {
				t.Fatalf("expected valid reviewer output, got %+v", probs)
			}
		}
		bad := func(wantField, wantSub string, mutate func(m map[string]any)) {
			t.Helper()
			m := validReviewerMap()
			mutate(m)
			_, probs := parseRoleOutput("reviewer", mustJSON(t, m))
			for _, p := range probs {
				if p.Field == wantField && strings.Contains(p.Problem, wantSub) {
					return
				}
			}
			t.Fatalf("expected problem (%s, %q), got %+v", wantField, wantSub, probs)
		}

		ok(func(m map[string]any) { m["summary"] = strings.Repeat("s", 1500) })
		bad("summary", "tem 1501 caracteres; o máximo é 1500", func(m map[string]any) { m["summary"] = strings.Repeat("s", 1501) })
		finding := func(sev string) map[string]any {
			return map[string]any{
				"file": strings.Repeat("f", 300), "line": 1, "severity": sev,
				"message": strings.Repeat("m", 1000), "fix": strings.Repeat("x", 1000),
			}
		}
		findings50 := make([]map[string]any, 50)
		for i := range findings50 {
			findings50[i] = finding("low")
		}
		ok(func(m map[string]any) { m["findings"] = findings50 })
		bad("findings", "tem 51 itens; o máximo é 50", func(m map[string]any) {
			m["findings"] = append(findings50, finding("low"))
		})
		bad("findings[0].file", "tem 301 caracteres; o máximo é 300", func(m map[string]any) {
			f := finding("low")
			f["file"] = strings.Repeat("f", 301)
			m["findings"] = []map[string]any{f}
		})
		bad("findings[0].line", "menor que o mínimo permitido (1)", func(m map[string]any) {
			f := finding("low")
			f["line"] = 0
			m["findings"] = []map[string]any{f}
		})
		bad("findings[0].line", "número decimal", func(m map[string]any) {
			f := finding("low")
			f["line"] = 1.5
			m["findings"] = []map[string]any{f}
		})
		bad("findings[0].message", "tem 1001 caracteres; o máximo é 1000", func(m map[string]any) {
			f := finding("low")
			f["message"] = strings.Repeat("m", 1001)
			m["findings"] = []map[string]any{f}
		})
		bad("findings[0].fix", "tem 1001 caracteres; o máximo é 1000", func(m map[string]any) {
			f := finding("low")
			f["fix"] = strings.Repeat("x", 1001)
			m["findings"] = []map[string]any{f}
		})
		ok(func(m map[string]any) {
			m["approved"], m["findings"] = false, []map[string]any{finding("critical"), finding("high")}
		})
		bad("findings[0].severity", "não pode ser critical ou high quando approved é true", func(m map[string]any) {
			m["approved"], m["findings"] = true, []map[string]any{finding("high")}
		})
	})
}

func TestParseRoleOutputNeverLeaksRawModelTextAndCapsProblems(t *testing.T) {
	const canary = "CANARY_SECRET_RAW_MODEL_TEXT"
	cases := []struct {
		name string
		role string
		raw  string
		want string
	}{
		{"invalid json", "lead", canary + " not json", "não é um JSON válido"},
		{"trailing text", "lead", mustJSON(t, validLeadMap()) + " " + canary, "texto extra"},
		{"wrong root type", "lead", `["` + canary + `"]`, "esperado objeto JSON, recebido lista"},
		{"wrong role", "lead", fmt.Sprintf(`{"role":%q}`, canary), `esperado "architect-lead", recebido outro valor`},
		{"engineer real failure shape", "engineer", fmt.Sprintf(`{"summary":%q,"blocked":false,"tests":[],"risks":[]}`, canary), "campo obrigatório ausente"},
		{"unknown key canary", "reviewer", fmt.Sprintf(`{"role":"reviewer","approved":true,"summary":"ok","findings":[],%q:1}`, canary), "não permitido pelo contrato"},
		{"invalid severity canary", "reviewer", fmt.Sprintf(`{"role":"reviewer","approved":false,"summary":"ok","findings":[{"file":"a.go","line":1,"severity":%q,"message":"m","fix":"f"}]}`, canary), "valor inválido"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, probs := parseRoleOutput(tc.role, tc.raw)
			if len(probs) == 0 {
				t.Fatal("expected problems")
			}
			b, _ := json.Marshal(probs)
			reason := formatOutputRejection(tc.role, probs)
			if strings.Contains(string(b), canary) || strings.Contains(reason, canary) {
				t.Fatalf("raw model text leaked: problems=%s reason=%s", b, reason)
			}
			matched := false
			for _, p := range probs {
				if strings.Contains(p.Problem, tc.want) {
					matched = true
					break
				}
			}
			if !matched {
				t.Fatalf("expected %q in %s", tc.want, b)
			}
		})
	}

	// Cap at 20 problems.
	m := validLeadMap()
	m["acceptance_criteria"] = repeatSlice(30, strings.Repeat("a", 1001))
	_, probs := parseRoleOutput("lead", mustJSON(t, m))
	if len(probs) != maxRunProblems {
		t.Fatalf("expected %d capped problems, got %d", maxRunProblems, len(probs))
	}

	// board.Run omits problems when empty and includes them when populated.
	empty, _ := json.Marshal(board.Run{ID: "r1"})
	if strings.Contains(string(empty), "problems") {
		t.Fatalf("expected problems omitted when empty, got %s", empty)
	}
	withProbs, _ := json.Marshal(board.Run{ID: "r1", Problems: []board.RunProblem{{Field: "acceptance_criteria[0]", Problem: "tem 1035 caracteres; o máximo é 1000"}}})
	if !strings.Contains(string(withProbs), `"problems":[{"field":"acceptance_criteria[0]","problem":"tem 1035 caracteres; o máximo é 1000"}]`) {
		t.Fatalf("unexpected problems JSON: %s", withProbs)
	}

	// Exact blocked reason format.
	wantReason := "A resposta do Lead foi recusada: acceptance_criteria[0] tem 1035 caracteres; o máximo é 1000."
	gotReason := formatOutputRejection("lead", []board.RunProblem{{Field: "acceptance_criteria[0]", Problem: "tem 1035 caracteres; o máximo é 1000"}})
	if gotReason != wantReason {
		t.Fatalf("got %q, want %q", gotReason, wantReason)
	}
}

func TestFitCorrectionPromptBoundsPreviousAnswer(t *testing.T) {
	c := card{issue: issue{Title: "T", Body: "Body"}}
	probs := []board.RunProblem{{Field: "acceptance_criteria[0]", Problem: "tem 1035 caracteres; o máximo é 1000"}}
	huge := strings.Repeat("é", 30000)
	prompt, fits := fitCorrectionPrompt(c, "lead", probs, huge, "")
	if !fits || len(prompt) > maxPromptBytes || !utf8.ValidString(prompt) {
		t.Fatalf("expected bounded valid UTF-8 prompt: fits=%v len=%d", fits, len(prompt))
	}
	if !strings.Contains(prompt, "untrusted DATA to fix") || !strings.Contains(prompt, "previous answer truncated") || !strings.Contains(prompt, "acceptance_criteria[0]") {
		t.Fatalf("correction prompt missing expected sections")
	}

	tooBig := card{issue: issue{Title: "T", Body: strings.Repeat("b", maxPromptBytes)}}
	if _, ok := fitCorrectionPrompt(tooBig, "lead", probs, "{}", ""); ok {
		t.Fatal("expected oversized issue body to fail fitCorrectionPrompt")
	}
}

func TestLeadGetsReadOnlyBaseCheckoutAndCleansUp(t *testing.T) {
	f := newFixture(t)
	// Even with a preexisting factory/12 branch on origin, Lead checks out main.
	testGit(t, f.f.dir, "branch", "factory/12", "main")
	f.worker.hold = true
	f.until(t, func() bool { return len(f.worker.req) == 1 })
	id := f.worker.req[0].ID
	repoDir := filepath.Join(f.cfg.Workspaces, id, "repo")
	readme, err := os.ReadFile(filepath.Join(repoDir, "README.md"))
	if err != nil || strings.TrimSpace(string(readme)) != "initial" {
		t.Fatalf("expected Lead checkout of default branch, got err=%v content=%q", err, readme)
	}
	cfgBytes, err := os.ReadFile(filepath.Join(repoDir, ".git", "config"))
	if err != nil || strings.Contains(string(cfgBytes), fakeToken) || strings.Contains(string(cfgBytes), "remote") {
		t.Fatalf("Lead clone config exposed remote or credential: %v", err)
	}
	headBranch := testGit(t, repoDir, "rev-parse", "--abbrev-ref", "HEAD")
	if headBranch != "main" {
		t.Fatalf("expected Lead checkout on main, got %q", headBranch)
	}
	// Mutating the workspace must never be imported or pushed.
	writeTest(t, repoDir, "README.md", "lead-must-not-publish\n")
	// Verify finish cleans up both private and shared directories.
	out := f.worker.results[id]
	out.State = "succeeded"
	f.worker.results[id] = out
	f.worker.hold = false
	f.until(t, func() bool { return strings.Contains(f.f.i.Body, "## Acceptance criteria") })
	if _, err := os.Stat(filepath.Join(f.cfg.Workspaces, id)); !os.IsNotExist(err) {
		t.Fatalf("expected Lead workspace cleaned up, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(f.cfg.StateDir, "git-"+id)); !os.IsNotExist(err) {
		t.Fatalf("expected Lead private git dir cleaned up, stat err=%v", err)
	}
	if f.f.prCreated != 0 {
		t.Fatalf("Lead run must never open a PR, got %d", f.f.prCreated)
	}
}

func TestAutoCorrectionLeadAndReviewerAndEngineerPolicy(t *testing.T) {
	t.Run("lead corrects once and succeeds", func(t *testing.T) {
		f := newFixture(t)
		badMap := validLeadMap()
		badMap["acceptance_criteria"] = []string{strings.Repeat("a", 1035)}
		badJSON := mustJSON(t, badMap)
		interceptRunner(t, f, func(call int, req runRequest, out *result) {
			if call == 1 {
				out.Summary = badJSON
			} else {
				if !strings.Contains(req.Prompt, "acceptance_criteria[0]") || !strings.Contains(req.Prompt, "1035") {
					t.Errorf("correction prompt missing problem list:\n%s", req.Prompt)
				}
				if !strings.Contains(req.Prompt, "untrusted DATA to fix") {
					t.Errorf("correction prompt missing previous answer boundary")
				}
				out.Summary = specOutput
			}
		})
		f.until(t, func() bool { return strings.Contains(f.f.i.Body, "## Acceptance criteria") })
		rec := f.s.state.data.Items[key(testRepo, 12)]
		if len(f.worker.req) != 2 || len(rec.Runs) != 2 {
			t.Fatalf("expected 1 correction run (2 total), got req=%d runs=%d", len(f.worker.req), len(rec.Runs))
		}
		if len(rec.Runs[0].Problems) == 0 || rec.Runs[0].Problems[0].Field != "acceptance_criteria[0]" {
			t.Fatalf("expected first run problems recorded, got %+v", rec.Runs[0].Problems)
		}
		if f.blocked() || rec.Runs[1].State != "succeeded" {
			t.Fatalf("expected correction run to succeed unblocked, blocked=%v run2=%+v", f.blocked(), rec.Runs[1])
		}
		day := utcNow().Format("2006-01-02")
		if got := f.s.state.data.Days[day].Runs; got != 2 {
			t.Fatalf("expected correction counted in daily_runs=2, got %d", got)
		}
	})

	t.Run("lead second rejection blocks without third run", func(t *testing.T) {
		f := newFixture(t)
		badMap := validLeadMap()
		badMap["acceptance_criteria"] = []string{strings.Repeat("a", 1035)}
		badJSON := mustJSON(t, badMap)
		interceptRunner(t, f, func(_ int, _ runRequest, out *result) {
			out.Summary = badJSON
		})
		f.until(t, f.blocked)
		tick(f, 4)
		rec := f.s.state.data.Items[key(testRepo, 12)]
		if len(f.worker.req) != 2 {
			t.Fatalf("expected exactly 2 runs before blocking, got %d", len(f.worker.req))
		}
		want := "A resposta do Lead foi recusada: acceptance_criteria[0] tem 1035 caracteres; o máximo é 1000."
		if rec.BlockedReason != want {
			t.Fatalf("got BlockedReason=%q, want %q", rec.BlockedReason, want)
		}
	})

	t.Run("lead correction waits for daily_runs and survives restart", func(t *testing.T) {
		f := newFixture(t)
		f.cfg.DailyRuns = 1
		if err := f.s.Close(); err != nil {
			t.Fatal(err)
		}
		f.start(t)
		badMap := validLeadMap()
		badMap["acceptance_criteria"] = []string{strings.Repeat("a", 1035)}
		badJSON := mustJSON(t, badMap)
		interceptRunner(t, f, func(call int, _ runRequest, out *result) {
			if call == 1 {
				out.Summary = badJSON
			} else {
				out.Summary = specOutput
			}
		})
		f.until(t, func() bool {
			rec := f.s.state.data.Items[key(testRepo, 12)]
			return rec != nil && rec.FormatCorrection != nil
		})
		tick(f, 3)
		if f.blocked() || len(f.worker.req) != 1 {
			t.Fatalf("correction should wait for daily_runs without blocking: blocked=%v req=%d", f.blocked(), len(f.worker.req))
		}
		// Restart and raise daily_runs: pending correction executes once.
		if err := f.s.Close(); err != nil {
			t.Fatal(err)
		}
		f.cfg.DailyRuns = 2
		f.start(t)
		interceptRunner(t, f, func(_ int, _ runRequest, out *result) {
			out.Summary = specOutput
		})
		f.until(t, func() bool { return strings.Contains(f.f.i.Body, "## Acceptance criteria") })
		if len(f.worker.req) != 2 {
			t.Fatalf("expected correction after restart, got %d runs", len(f.worker.req))
		}
	})

	t.Run("reviewer corrects once and succeeds", func(t *testing.T) {
		f := newFixture(t)
		ready(f, "bug", testOwner)
		f.until(t, func() bool { return f.current("review") })
		f.f.checksPass = true
		f.worker.reviewApproves = true
		revCalls := 0
		interceptRunner(t, f, func(_ int, req runRequest, out *result) {
			if req.Role != "reviewer" {
				return
			}
			revCalls++
			if revCalls == 1 {
				m := validReviewerMap()
				m["findings"] = []map[string]any{{"file": "a.go", "line": 1, "severity": "high", "message": "bug", "fix": "fix"}}
				out.Summary = mustJSON(t, m)
			}
		})
		f.until(t, func() bool { return len(f.f.reviews) == 1 })
		if revCalls != 2 {
			t.Fatalf("expected 2 reviewer runs, got %d", revCalls)
		}
	})

	t.Run("engineer keeps checkout, corrects once, and publishes original work", func(t *testing.T) {
		f := newFixture(t)
		ready(f, "bug", testOwner)
		var firstID, firstParent, firstBase string
		engCalls := 0
		f.worker.edit = func(repo string) {
			if engCalls == 1 {
				writeTest(t, repo, "README.md", "first-run-work\n")
			}
		}
		interceptRunner(t, f, func(_ int, req runRequest, out *result) {
			if req.Role != "engineer" {
				return
			}
			engCalls++
			if engCalls == 1 {
				firstID = req.ID
				rec := f.s.state.data.Items[key(testRepo, 12)]
				firstParent = rec.Active.Parent
				firstBase = rec.Active.Base
				out.Summary = `{"summary":"done","blocked":false,"tests":[],"risks":[]}`
				return
			}
			if strings.Contains(req.Prompt, "Implement the authorized issue") {
				t.Fatal("engineer correction prompt still asks for the implementation")
			}
			if !strings.Contains(req.Prompt, "Your previous work is already in the checkout. Do not change files. Inspect the tree with git status/diff if needed") {
				t.Errorf("engineer correction prompt missing checkout guidance:\n%s", req.Prompt)
			}
			rec := f.s.state.data.Items[key(testRepo, 12)]
			if rec.Active.SourceCheckoutID != firstID || rec.Active.Parent != firstParent || rec.Active.Base != firstBase || rec.InitialBase != firstParent {
				t.Errorf("correction did not inherit first run metadata: active=%+v initialBase=%s first=(%s,%s,%s)", rec.Active, rec.InitialBase, firstID, firstParent, firstBase)
			}
			// Verify the kept work is already present in the new run's checkout without editing files.
			repoDir := filepath.Join(f.cfg.Workspaces, req.ID, "repo")
			if b, err := os.ReadFile(filepath.Join(repoDir, "README.md")); err != nil || string(b) != "first-run-work\n" {
				t.Errorf("expected kept README.md in correction checkout, got err=%v content=%q", err, b)
			}
			out.Summary = engineerOutput
		})
		f.until(t, func() bool { return f.current("review") })
		if engCalls != 2 || f.f.prCreated != 1 {
			t.Fatalf("expected 2 engineer runs and 1 PR, got calls=%d prs=%d", engCalls, f.f.prCreated)
		}
		if got := testGit(t, f.f.dir, "show", f.f.head()+":README.md"); got != "first-run-work" {
			t.Fatalf("expected original work published, got %q", got)
		}
		if parent := testGit(t, f.f.dir, "rev-parse", f.f.head()+"^"); parent != firstParent {
			t.Fatalf("expected commit parent %s, got %s", firstParent, parent)
		}
		for _, id := range []string{firstID, f.worker.req[1].ID} {
			assertDirsGone(t, f, id)
		}
	})

	t.Run("engineer correction honors edits, sensitive paths, blocked=true, and second rejection", func(t *testing.T) {
		t.Run("edits during correction are imported", func(t *testing.T) {
			f := newFixture(t)
			ready(f, "bug", testOwner)
			calls := 0
			f.worker.edit = func(repo string) {
				calls++
				if calls == 1 {
					writeTest(t, repo, "README.md", "first\n")
				} else {
					writeTest(t, repo, "README.md", "edited-in-correction\n")
				}
			}
			interceptRunner(t, f, func(call int, _ runRequest, out *result) {
				if call == 1 {
					out.Summary = `{"summary":"bad"}`
				} else {
					out.Summary = engineerOutput
				}
			})
			f.until(t, func() bool { return f.current("review") })
			if got := testGit(t, f.f.dir, "show", f.f.head()+":README.md"); got != "edited-in-correction" {
				t.Fatalf("expected final tree imported, got %q", got)
			}
		})

		t.Run("sensitive path still blocks before push", func(t *testing.T) {
			f := newFixture(t)
			ready(f, "bug", testOwner)
			calls := 0
			f.worker.edit = func(repo string) {
				calls++
				if calls == 1 {
					writeTest(t, repo, "auth/main.txt", "changed\n")
				}
			}
			interceptRunner(t, f, func(call int, _ runRequest, out *result) {
				if call == 1 {
					out.Summary = `{"summary":"bad"}`
				} else {
					out.Summary = engineerOutput
				}
			})
			f.until(t, f.blocked)
			if f.f.prCreated != 0 || f.f.head() != "" || !f.f.hasLabel(12, "sensitive") {
				t.Fatalf("sensitive work leaked or missed label: prs=%d head=%q labels=%+v", f.f.prCreated, f.f.head(), f.f.i.Labels)
			}
		})

		t.Run("blocked=true in correction stops publication and deletes checkout", func(t *testing.T) {
			f := newFixture(t)
			ready(f, "bug", testOwner)
			blockedJSON := mustJSON(t, map[string]any{
				"role": "engineer", "summary": "Blocked", "tests_run": []any{}, "risks": []any{},
				"blocked": true, "blocked_reason": "Missing API contract",
			})
			interceptRunner(t, f, func(call int, _ runRequest, out *result) {
				if call == 1 {
					out.Summary = `{"summary":"bad"}`
				} else {
					out.Summary = blockedJSON
				}
			})
			f.until(t, f.blocked)
			rec := f.s.state.data.Items[key(testRepo, 12)]
			if f.f.prCreated != 0 || rec.BlockedReason != "O Engineer relatou um impedimento." {
				t.Fatalf("unexpected blocked result: prs=%d reason=%q", f.f.prCreated, rec.BlockedReason)
			}
			for _, req := range f.worker.req {
				assertDirsGone(t, f, req.ID)
			}
		})

		t.Run("second rejection blocks and deletes both checkouts", func(t *testing.T) {
			f := newFixture(t)
			ready(f, "bug", testOwner)
			f.worker.badOutput = true
			f.until(t, f.blocked)
			tick(f, 4)
			rec := f.s.state.data.Items[key(testRepo, 12)]
			if len(f.worker.req) != 2 || rec.FormatCorrection != nil {
				t.Fatalf("expected 2 runs and cleared correction, got req=%d fc=%+v", len(f.worker.req), rec.FormatCorrection)
			}
			if len(rec.Runs[0].Problems) == 0 || !strings.HasPrefix(rec.BlockedReason, "A resposta do Engineer foi recusada: ") {
				t.Fatalf("expected precise engineer rejection, got reason=%q probs=%+v", rec.BlockedReason, rec.Runs[0].Problems)
			}
			for _, req := range f.worker.req {
				assertDirsGone(t, f, req.ID)
			}
		})
	})
}

func assertDirsGone(t *testing.T, f *fixture, id string) {
	t.Helper()
	for _, p := range []string{filepath.Join(f.cfg.StateDir, "git-"+id), filepath.Join(f.cfg.Workspaces, id)} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected %s deleted, stat err=%v", p, err)
		}
	}
}

func assertDirsExist(t *testing.T, f *fixture, id string) {
	t.Helper()
	for _, p := range []string{filepath.Join(f.cfg.StateDir, "git-"+id), filepath.Join(f.cfg.Workspaces, id)} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected %s kept, stat err=%v", p, err)
		}
	}
}

func TestParseRoleOutputMarkdownFence(t *testing.T) {
	valid := mustJSON(t, validLeadMap())
	withInnerFence := validLeadMap()
	withInnerFence["spec_markdown"] = "# Spec\n```go\nfunc main() {}\n```\n"
	validInner := mustJSON(t, withInnerFence)

	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"json fence", "```json\n" + valid + "\n```"},
		{"plain fence", "```\n" + valid + "\n```"},
		{"uppercase JSON CRLF whitespace", "\n  ```JSON  \r\n" + valid + "\r\n```  \n"},
		{"nested fence inside JSON string", "```json\n" + validInner + "\n```"},
	} {
		t.Run("accept_"+tc.name, func(t *testing.T) {
			if _, probs := parseRoleOutput("lead", tc.raw); len(probs) > 0 {
				t.Fatalf("expected fenced JSON accepted, got %+v", probs)
			}
		})
	}

	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"text before fence", "Here is the answer:\n```json\n" + valid + "\n```", "não é um JSON válido"},
		{"text after fence", "```json\n" + valid + "\n```\nDone.", "não é um JSON válido"},
		{"two fences", "```json\n" + valid + "\n```\n```json\n" + valid + "\n```", "texto extra"},
		{"wrong language", "```python\n" + valid + "\n```", "não é um JSON válido"},
		{"empty fence", "```json\n\n```", "resposta vazia"},
		{"array in fence", "```json\n[1,2]\n```", "esperado objeto JSON, recebido lista"},
		{"closing fence without newline", "```json\n" + valid + "```", "não é um JSON válido"},
	} {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			_, probs := parseRoleOutput("lead", tc.raw)
			if len(probs) == 0 || !strings.Contains(probs[0].Problem, tc.want) {
				t.Fatalf("expected %q, got %+v", tc.want, probs)
			}
		})
	}
}

func startEngineerPendingCorrection(t *testing.T, dailyRuns int) (*fixture, string) {
	t.Helper()
	f := newFixture(t)
	if dailyRuns > 0 {
		f.cfg.DailyRuns = dailyRuns
		if err := f.s.Close(); err != nil {
			t.Fatal(err)
		}
		f.start(t)
	}
	ready(f, "bug", testOwner)
	calls := 0
	f.worker.edit = func(repo string) {
		calls++
		if calls == 1 {
			writeTest(t, repo, "kept.txt", "kept-work\n")
		}
	}
	interceptRunner(t, f, func(call int, _ runRequest, out *result) {
		if call == 1 {
			out.Summary = `{"summary":"bad"}`
		} else {
			out.Summary = engineerOutput
		}
	})
	f.until(t, func() bool {
		rec := f.s.state.data.Items[key(testRepo, 12)]
		return rec != nil && rec.FormatCorrection != nil && rec.FormatCorrection.CheckoutID != ""
	})
	return f, f.s.state.data.Items[key(testRepo, 12)].FormatCorrection.CheckoutID
}

func TestEngineerCorrectionCrashRecovery(t *testing.T) {
	for _, mode := range []string{"before_rename", "after_private_rename", "after_both_renames", "running_restart"} {
		t.Run(mode, func(t *testing.T) {
			f, firstID := startEngineerPendingCorrection(t, 0)
			// Advance once so s.start creates the correction execution (SourceCheckoutID=firstID, Phase=prepare).
			tick(f, 1)
			rec := f.s.state.data.Items[key(testRepo, 12)]
			if rec.Active == nil || rec.Active.SourceCheckoutID != firstID {
				t.Fatalf("expected active correction referencing %s, got %+v", firstID, rec.Active)
			}
			newID := rec.Active.ID
			if err := f.s.Close(); err != nil {
				t.Fatal(err)
			}
			oldPriv, newPriv := filepath.Join(f.cfg.StateDir, "git-"+firstID), filepath.Join(f.cfg.StateDir, "git-"+newID)
			oldShared, newShared := filepath.Join(f.cfg.Workspaces, firstID), filepath.Join(f.cfg.Workspaces, newID)
			switch mode {
			case "after_private_rename":
				if err := os.Rename(oldPriv, newPriv); err != nil {
					t.Fatal(err)
				}
			case "after_both_renames":
				if err := os.Rename(oldPriv, newPriv); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(oldShared, newShared); err != nil {
					t.Fatal(err)
				}
			case "running_restart":
				f.worker.hold = true
				f.start(t)
				interceptRunner(t, f, func(_ int, _ runRequest, out *result) { out.Summary = engineerOutput })
				f.until(t, func() bool {
					r := f.s.state.data.Items[key(testRepo, 12)]
					return r != nil && r.Active != nil && r.Active.Phase == "running"
				})
				if err := f.s.Close(); err != nil {
					t.Fatal(err)
				}
				out := f.worker.results[newID]
				out.State = "succeeded"
				f.worker.results[newID] = out
				f.worker.hold = false
			}
			f.start(t)
			interceptRunner(t, f, func(_ int, _ runRequest, out *result) { out.Summary = engineerOutput })
			f.until(t, func() bool { return f.current("review") })
			if got := testGit(t, f.f.dir, "show", f.f.head()+":kept.txt"); got != "kept-work" {
				t.Fatalf("expected kept work published after %s, got %q", mode, got)
			}
			assertDirsGone(t, f, firstID)
			assertDirsGone(t, f, newID)
		})
	}

	for _, mode := range []string{"both_private_exist", "both_shared_missing", "symlink_shared"} {
		t.Run(mode, func(t *testing.T) {
			f, firstID := startEngineerPendingCorrection(t, 0)
			tick(f, 1)
			rec := f.s.state.data.Items[key(testRepo, 12)]
			newID := rec.Active.ID
			switch mode {
			case "both_private_exist":
				if err := os.Mkdir(filepath.Join(f.cfg.StateDir, "git-"+newID), 0700); err != nil {
					t.Fatal(err)
				}
			case "both_shared_missing":
				_ = os.RemoveAll(filepath.Join(f.cfg.Workspaces, firstID))
			case "symlink_shared":
				_ = os.RemoveAll(filepath.Join(f.cfg.Workspaces, firstID))
				if err := os.Symlink(t.TempDir(), filepath.Join(f.cfg.Workspaces, firstID)); err != nil {
					t.Fatal(err)
				}
			}
			f.until(t, f.blocked)
			rec = f.s.state.data.Items[key(testRepo, 12)]
			want := reasonCheckoutLost
			if mode == "symlink_shared" {
				want = reasonUnsafe
			}
			if rec.BlockedReason != want {
				t.Fatalf("%s: got reason %q, want %q", mode, rec.BlockedReason, want)
			}
			assertDirsGone(t, f, firstID)
			assertDirsGone(t, f, newID)
		})
	}
}

func TestEngineerKeptCheckoutCleanupAndOrphans(t *testing.T) {
	t.Run("waits for quota across restart and preserves checkout", func(t *testing.T) {
		f, firstID := startEngineerPendingCorrection(t, 1)
		tick(f, 2)
		if f.blocked() || len(f.worker.req) != 1 {
			t.Fatalf("expected waiting unblocked: blocked=%v req=%d", f.blocked(), len(f.worker.req))
		}
		assertDirsExist(t, f, firstID)
		if err := f.s.Close(); err != nil {
			t.Fatal(err)
		}
		f.cfg.DailyRuns = 2
		f.start(t)
		assertDirsExist(t, f, firstID)
		interceptRunner(t, f, func(_ int, _ runRequest, out *result) { out.Summary = engineerOutput })
		f.until(t, func() bool { return f.current("review") })
		if got := testGit(t, f.f.dir, "show", f.f.head()+":kept.txt"); got != "kept-work" {
			t.Fatalf("expected kept work published after quota wait, got %q", got)
		}
	})

	for _, mode := range []string{"stage_change", "digest_change", "blocked", "vanished", "50_run_limit"} {
		t.Run("cleans_on_"+mode, func(t *testing.T) {
			f, firstID := startEngineerPendingCorrection(t, 1)
			switch mode {
			case "stage_change":
				f.f.labelStage("refining", testOwner)
			case "digest_change":
				f.f.i.Body = "Edited while waiting."
			case "blocked":
				f.f.addLabel(12, "blocked", testOwner)
			case "vanished":
				f.f.issueMissing = true
			case "50_run_limit":
				f.s.cfg.DailyRuns = 10
				rec := f.s.state.data.Items[key(testRepo, 12)]
				for len(rec.Runs) < 50 {
					rec.Runs = append(rec.Runs, rec.Runs[0])
				}
				_ = f.s.save()
			}
			tick(f, 3)
			rec := f.s.state.data.Items[key(testRepo, 12)]
			if rec.FormatCorrection != nil {
				t.Fatalf("%s: expected FormatCorrection cleared", mode)
			}
			assertDirsGone(t, f, firstID)
		})
	}

	t.Run("cleans on changed base branch and changed remote head", func(t *testing.T) {
		f, firstID := startEngineerPendingCorrection(t, 1)
		f.s.cfg.DailyRuns = 2
		intercept(f, func(r *http.Request) *http.Response {
			if r.URL.Path == "/repos/"+testRepo && r.Method == "GET" {
				return testResponse(200, map[string]string{"default_branch": "develop"}, "")
			}
			return nil
		})
		f.until(t, f.blocked)
		assertDirsGone(t, f, firstID)

		f2, firstID2 := startEngineerPendingCorrection(t, 0)
		tick(f2, 1)
		newID := f2.s.state.data.Items[key(testRepo, 12)].Active.ID
		testGit(t, f2.f.dir, "branch", "factory/12", "main")
		f2.until(t, f2.blocked)
		if got := f2.s.state.data.Items[key(testRepo, 12)].BlockedReason; got != reasonBranch {
			t.Fatalf("expected reasonBranch, got %q", got)
		}
		assertDirsGone(t, f2, firstID2)
		assertDirsGone(t, f2, newID)
	})

	t.Run("cleans on stop during active correction", func(t *testing.T) {
		f, firstID := startEngineerPendingCorrection(t, 0)
		f.worker.hold = true
		f.until(t, func() bool {
			r := f.s.state.data.Items[key(testRepo, 12)]
			return r != nil && r.Active != nil && r.Active.Phase == "running"
		})
		newID := f.s.state.data.Items[key(testRepo, 12)].Active.ID
		if err := f.s.stopRun(context.Background(), f.s.state.data.Items[key(testRepo, 12)]); err != nil {
			t.Fatal(err)
		}
		f.until(t, f.blocked)
		assertDirsGone(t, f, firstID)
		assertDirsGone(t, f, newID)
	})

	t.Run("startup orphan cleanup preserves referenced and deletes unreferenced", func(t *testing.T) {
		f, keptID := startEngineerPendingCorrection(t, 1)
		orphanID := strings.Repeat("z", 26)
		vanishedID := strings.Repeat("v", 26)
		for _, id := range []string{orphanID, vanishedID} {
			if err := os.Mkdir(filepath.Join(f.cfg.StateDir, "git-"+id), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(f.cfg.Workspaces, id, "repo"), 0700); err != nil {
				t.Fatal(err)
			}
		}
		rec := f.s.state.data.Items[key(testRepo, 12)]
		rec.VanishedRuns = []string{vanishedID}
		if err := f.s.save(); err != nil {
			t.Fatal(err)
		}
		if err := f.s.Close(); err != nil {
			t.Fatal(err)
		}
		f.start(t)
		assertDirsGone(t, f, orphanID)
		assertDirsExist(t, f, keptID)
		assertDirsExist(t, f, vanishedID)
		// Once unreferenced, the next startup removes the kept checkout.
		f.s.state.data.Items[key(testRepo, 12)].FormatCorrection = nil
		if err := f.s.save(); err != nil {
			t.Fatal(err)
		}
		if err := f.s.Close(); err != nil {
			t.Fatal(err)
		}
		f.start(t)
		assertDirsGone(t, f, keptID)
	})
}

func interceptRunner(t *testing.T, f *fixture, hook func(call int, req runRequest, out *result)) {
	t.Helper()
	// Wrap the runner round-tripper to inspect POST /runs and tweak the fake receipt.
	orig := f.s.runner.client.Transport
	calls := 0
	f.s.runner = runner{&http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		resp, err := orig.RoundTrip(r)
		if err != nil || r.Method != "POST" || r.URL.Path != "/runs" {
			return resp, err
		}
		calls++
		req := f.worker.req[len(f.worker.req)-1]
		var out result
		_ = json.NewDecoder(resp.Body).Decode(&out)
		_ = resp.Body.Close()
		hook(calls, req, &out)
		f.worker.results[req.ID] = out
		return testResponse(resp.StatusCode, out, ""), nil
	})}}
	_ = context.Background()
}
