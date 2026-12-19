package housekeeperprotect

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func mustRun(t *testing.T, o Options) *Report {
	t.Helper()
	rep, err := Run(context.Background(), o)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return rep
}

func stepOf(t *testing.T, rep *Report, id string) *Step {
	t.Helper()
	s := rep.step(id)
	if s == nil {
		t.Fatalf("no step %q in %+v", id, rep.Steps)
	}
	return s
}

func assertionOf(t *testing.T, rep *Report, stepID, name string) Assertion {
	t.Helper()
	for _, a := range stepOf(t, rep, stepID).Assertions {
		if a.Name == name {
			return a
		}
	}
	t.Fatalf("step %s has no assertion %q: %+v", stepID, name, stepOf(t, rep, stepID).Assertions)
	return Assertion{}
}

func wantFailed(t *testing.T, rep *Report, stepID, name string) {
	t.Helper()
	if a := assertionOf(t, rep, stepID, name); a.Passed {
		t.Fatalf("%s/%s should fail: %+v", stepID, name, a)
	}
	if !rep.Failed() || stepOf(t, rep, stepID).Status != StatusFailed {
		t.Fatalf("report must be failed: status=%s step=%s", rep.Status, stepOf(t, rep, stepID).Status)
	}
}

func TestApplyPayloadAndFullVerification(t *testing.T) {
	f := newFake(t)
	rep := mustRun(t, f.opts())
	if rep.Failed() {
		b, _ := json.MarshalIndent(rep, "", " ")
		t.Fatalf("expected success:\n%s", b)
	}
	var puts []rec
	for _, w := range f.writes() {
		puts = append(puts, w)
	}
	if len(puts) != 1 || puts[0].Method != "PUT" || puts[0].Path != "/repos/o/r/branches/main/protection" || puts[0].Token != adminTok {
		t.Fatalf("expected exactly one admin PUT of the default-branch protection, got %+v", puts)
	}
	b := puts[0].Body
	rv := b["required_pull_request_reviews"].(map[string]any)
	if rv["required_approving_review_count"] != float64(1) || rv["require_code_owner_reviews"] != true || rv["dismiss_stale_reviews"] != true {
		t.Fatalf("review settings: %v", rv)
	}
	if b["enforce_admins"] != true || b["allow_force_pushes"] != false || b["allow_deletions"] != false {
		t.Fatalf("admin/force/deletion settings: %v", b)
	}
	if v, present := b["restrictions"]; !present || v != nil {
		t.Fatalf("restrictions must be explicit null: %v", b)
	}
	if _, present := b["bypass_pull_request_allowances"]; present {
		t.Fatalf("no bypass allowance may be sent: %v", b)
	}
	got := b["required_status_checks"].(map[string]any)
	var contexts []string
	for _, c := range got["contexts"].([]any) {
		contexts = append(contexts, c.(string))
	}
	// Stable jobs only: no matrix leg, no path-filtered image build, no tag-only release.
	want := []string{"factory-pytest", "test-and-cross-compile", "validate", "workflow-lint (actionlint + zizmor)"}
	if !reflect.DeepEqual(contexts, want) {
		t.Fatalf("required checks = %v, want %v", contexts, want)
	}
	if !got["strict"].(bool) {
		t.Fatalf("strict must be on: %v", got)
	}
	if s := stepOf(t, rep, StepApply); s.Status != StatusApplied {
		t.Fatalf("apply step: %+v", s)
	}
	if len(rep.Remaining) != 1 || !strings.Contains(rep.Remaining[0], "--live") {
		t.Fatalf("only the live demonstration should remain: %v", rep.Remaining)
	}
}

func TestApplyIsIdempotent(t *testing.T) {
	f := newFake(t)
	mustRun(t, f.opts())
	before := len(f.writes())
	rep := mustRun(t, f.opts())
	if rep.Failed() {
		t.Fatalf("second run failed: %+v", rep)
	}
	if s := stepOf(t, rep, StepApply); s.Status != StatusUnchanged {
		t.Fatalf("second apply must be unchanged: %+v", s)
	}
	if len(f.writes()) != before {
		t.Fatalf("an unchanged apply must not write: %+v", f.writes()[before:])
	}
}

func TestApplyKeepsStricterSettingsAndDropsBypassAllowances(t *testing.T) {
	f := newFake(t)
	f.protectedGood()
	f.mutateProt(func(p map[string]any) {
		p["required_linear_history"] = map[string]any{"enabled": true}
		rv := p["required_pull_request_reviews"].(map[string]any)
		rv["required_approving_review_count"] = 2
		rv["bypass_pull_request_allowances"] = map[string]any{"users": []any{map[string]any{"login": "bot"}}}
	})
	rep := mustRun(t, f.opts())
	if rep.Failed() {
		t.Fatalf("%+v", rep)
	}
	put := f.writes()[0].Body
	if put["required_linear_history"] != true {
		t.Fatalf("linear history was dropped: %v", put)
	}
	if put["required_pull_request_reviews"].(map[string]any)["required_approving_review_count"] != float64(2) {
		t.Fatalf("a stricter approval count was lowered: %v", put)
	}
	if d := stepOf(t, rep, StepApply).Detail; !strings.Contains(d, "user bot") {
		t.Fatalf("dropped bypass allowance not reported: %s", d)
	}
	// The existing context is kept next to the discovered ones.
	ctxs := put["required_status_checks"].(map[string]any)["contexts"].([]any)
	if !strings.Contains(toJSON(ctxs), `"validate"`) {
		t.Fatalf("contexts: %v", ctxs)
	}
}

func TestExplicitChecksOverrideDiscovery(t *testing.T) {
	f := newFake(t)
	o := f.opts()
	o.RequiredChecks = []string{"ci/custom", "ci/custom", " "}
	mustRun(t, o)
	ctxs := f.writes()[0].Body["required_status_checks"].(map[string]any)["contexts"].([]any)
	if len(ctxs) != 1 || ctxs[0] != "ci/custom" {
		t.Fatalf("contexts: %v", ctxs)
	}
}

func TestNoStableCheckIsAnErrorNotADeadlockingDefault(t *testing.T) {
	f := newFake(t)
	f.workflows = map[string]string{}
	rep := mustRun(t, f.opts())
	s := stepOf(t, rep, StepApply)
	if s.Status != StatusFailed || !strings.Contains(s.Detail, "--check") {
		t.Fatalf("apply: %+v", s)
	}
	for _, w := range f.writes() {
		t.Fatalf("nothing may be written: %+v", w)
	}
}

func TestVerifyOnlyNeverWrites(t *testing.T) {
	f := newFake(t)
	f.protectedGood()
	o := f.opts()
	o.VerifyOnly = true
	rep := mustRun(t, o)
	if rep.Failed() {
		t.Fatalf("%+v", rep)
	}
	if len(f.writes()) != 0 {
		t.Fatalf("verify-only wrote: %+v", f.writes())
	}
	if stepOf(t, rep, StepApply).Status != StatusSkipped {
		t.Fatalf("apply must be skipped")
	}
}

func TestRulesetGovernedBranchIsNotLayered(t *testing.T) {
	f := newFake(t)
	f.rules = []map[string]any{
		{"type": "pull_request", "ruleset_id": 9, "ruleset_source": "o/r", "ruleset_source_type": "Repository",
			"parameters": map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true, "dismiss_stale_reviews_on_push": true}},
		{"type": "required_status_checks", "ruleset_id": 9, "ruleset_source": "o/r", "ruleset_source_type": "Repository",
			"parameters": map[string]any{"required_status_checks": []any{map[string]any{"context": "validate"}}}},
		{"type": "non_fast_forward", "ruleset_id": 9, "ruleset_source": "o/r", "ruleset_source_type": "Repository"},
		{"type": "deletion", "ruleset_id": 9, "ruleset_source": "o/r", "ruleset_source_type": "Repository"},
	}
	f.rsets[9] = map[string]any{"bypass_actors": []any{}}
	rep := mustRun(t, f.opts())
	if rep.Failed() {
		b, _ := json.MarshalIndent(rep, "", " ")
		t.Fatalf("a correct ruleset must verify:\n%s", b)
	}
	if s := stepOf(t, rep, StepApply); s.Status != StatusSkipped || !strings.Contains(s.Detail, "o/r#9") {
		t.Fatalf("apply: %+v", s)
	}
	if len(f.writes()) != 0 {
		t.Fatalf("no classic rule may be layered over a ruleset: %+v", f.writes())
	}

	// A ruleset with a bypass actor fails the no-bypass assertion.
	f.rsets[9] = map[string]any{"bypass_actors": []any{map[string]any{"actor_id": 5, "actor_type": "RepositoryRole", "bypass_mode": "always"}}}
	o := f.opts()
	o.VerifyOnly = true
	wantFailed(t, mustRun(t, o), StepProtection, "no-bypass")

	// An unreadable ruleset cannot be proven bypass-free.
	delete(f.rsets, 9)
	wantFailed(t, mustRun(t, o), StepProtection, "no-bypass")
}

// Every static property fails verification when it is the only thing broken.
func TestVerifyFailsWhenEachPropertyIsBroken(t *testing.T) {
	cases := []struct {
		name, assertion string
		break_          func(p map[string]any)
	}{
		{"no review", "required-review", func(p map[string]any) {
			p["required_pull_request_reviews"].(map[string]any)["required_approving_review_count"] = 0
		}},
		{"no code owner review", "code-owner-review", func(p map[string]any) {
			p["required_pull_request_reviews"].(map[string]any)["require_code_owner_reviews"] = false
		}},
		{"stale approvals kept", "stale-approvals-dismissed", func(p map[string]any) {
			p["required_pull_request_reviews"].(map[string]any)["dismiss_stale_reviews"] = false
		}},
		{"no checks", "required-checks", func(p map[string]any) {
			p["required_status_checks"] = map[string]any{"strict": true, "contexts": []any{}}
		}},
		{"force push allowed", "force-push-blocked", func(p map[string]any) { p["allow_force_pushes"] = map[string]any{"enabled": true} }},
		{"deletion allowed", "deletion-blocked", func(p map[string]any) { p["allow_deletions"] = map[string]any{"enabled": true} }},
		{"admins exempt", "enforced-for-admins", func(p map[string]any) { p["enforce_admins"] = map[string]any{"enabled": false} }},
		{"runner may bypass reviews", "no-bypass", func(p map[string]any) {
			p["required_pull_request_reviews"].(map[string]any)["bypass_pull_request_allowances"] =
				map[string]any{"users": []any{map[string]any{"login": "BOT"}}}
		}},
		{"wildcard bypass", "no-bypass", func(p map[string]any) {
			p["required_pull_request_reviews"].(map[string]any)["bypass_pull_request_allowances"] =
				map[string]any{"users": []any{map[string]any{"login": "*"}}}
		}},
		{"team bypass", "no-bypass", func(p map[string]any) {
			p["required_pull_request_reviews"].(map[string]any)["bypass_pull_request_allowances"] =
				map[string]any{"teams": []any{map[string]any{"slug": "ops"}}}
		}},
		{"runner may push", "no-bypass", func(p map[string]any) {
			p["restrictions"] = map[string]any{"users": []any{map[string]any{"login": "bot"}}, "teams": []any{}, "apps": []any{}}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			f.protectedGood()
			f.mutateProt(c.break_)
			o := f.opts()
			o.VerifyOnly = true
			wantFailed(t, mustRun(t, o), StepProtection, c.assertion)
		})
	}

	t.Run("unprotected branch", func(t *testing.T) {
		f := newFake(t)
		o := f.opts()
		o.VerifyOnly = true
		wantFailed(t, mustRun(t, o), StepProtection, "protected")
	})
	t.Run("bypass allowance with unknown runner cannot be cleared", func(t *testing.T) {
		f := newFake(t)
		f.protectedGood()
		f.mutateProt(func(p map[string]any) {
			p["required_pull_request_reviews"].(map[string]any)["bypass_pull_request_allowances"] =
				map[string]any{"users": []any{map[string]any{"login": "op"}}}
		})
		o := f.opts()
		o.VerifyOnly, o.RunnerToken = true, ""
		wantFailed(t, mustRun(t, o), StepProtection, "no-bypass")
	})
	t.Run("operator bypass is still a bypass but names no runner", func(t *testing.T) {
		f := newFake(t)
		f.protectedGood()
		f.mutateProt(func(p map[string]any) {
			p["required_pull_request_reviews"].(map[string]any)["bypass_pull_request_allowances"] =
				map[string]any{"users": []any{map[string]any{"login": "op"}}}
		})
		o := f.opts()
		o.VerifyOnly = true
		if a := assertionOf(t, mustRun(t, o), StepProtection, "no-bypass"); !a.Passed {
			t.Fatalf("a named operator allowance with a known runner account is not a runner bypass: %+v", a)
		}
	})
}

func TestRunnerScope(t *testing.T) {
	verifyOnly := func(f *fakeGitHub) Options {
		f.protectedGood()
		o := f.opts()
		o.VerifyOnly = true
		return o
	}
	t.Run("plain push token passes", func(t *testing.T) {
		f := newFake(t)
		o := verifyOnly(f)
		o.ReadToken = readTok
		rep := mustRun(t, o)
		if rep.Failed() {
			b, _ := json.MarshalIndent(rep, "", " ")
			t.Fatalf("%s", b)
		}
		for _, n := range []string{"runner-push", "runner-not-admin", "runner-denied-branch-protection", "runner-denied-hooks", "read-only-push", "read-only-denied-hooks"} {
			assertionOf(t, rep, StepRunner, n)
		}
	})
	t.Run("admin capable runner", func(t *testing.T) {
		f := newFake(t)
		f.tokens[runnerTok] = tokenInfo{login: "bot", push: true, admin: true, maintain: true}
		wantFailed(t, mustRun(t, verifyOnly(f)), StepRunner, "runner-not-admin")
	})
	t.Run("maintain only runner", func(t *testing.T) {
		f := newFake(t)
		f.tokens[runnerTok] = tokenInfo{login: "bot", push: true, maintain: true}
		wantFailed(t, mustRun(t, verifyOnly(f)), StepRunner, "runner-not-admin")
	})
	t.Run("runner can read admin endpoints", func(t *testing.T) {
		f := newFake(t)
		f.adminEndpointsOK = map[string]bool{runnerTok: true}
		f.override = func(r rec) (int, any, bool) {
			if r.Token == runnerTok && strings.HasSuffix(r.Path, "/protection") {
				return 200, map[string]any{}, true
			}
			return 0, nil, false
		}
		wantFailed(t, mustRun(t, verifyOnly(f)), StepRunner, "runner-denied-branch-protection")
	})
	t.Run("runner cannot push", func(t *testing.T) {
		f := newFake(t)
		f.tokens[runnerTok] = tokenInfo{login: "bot"}
		wantFailed(t, mustRun(t, verifyOnly(f)), StepRunner, "runner-push")
	})
	t.Run("runner is the administrator", func(t *testing.T) {
		f := newFake(t)
		f.tokens[runnerTok] = tokenInfo{login: "op", push: true}
		wantFailed(t, mustRun(t, verifyOnly(f)), StepRunner, "distinct-from-admin")
	})
	t.Run("read token that can push", func(t *testing.T) {
		f := newFake(t)
		f.tokens[readTok] = tokenInfo{login: "botro", push: true}
		o := verifyOnly(f)
		o.ReadToken = readTok
		wantFailed(t, mustRun(t, o), StepRunner, "read-only-push")
	})
	t.Run("no runner token is skipped and reported", func(t *testing.T) {
		f := newFake(t)
		o := verifyOnly(f)
		o.RunnerToken = ""
		rep := mustRun(t, o)
		if rep.Failed() || stepOf(t, rep, StepRunner).Status != StatusSkipped || len(rep.Remaining) == 0 {
			t.Fatalf("%+v", rep)
		}
	})
}

func TestCodeowners(t *testing.T) {
	run := func(t *testing.T, mutate func(f *fakeGitHub)) *Report {
		f := newFake(t)
		f.protectedGood()
		mutate(f)
		o := f.opts()
		o.VerifyOnly = true
		return mustRun(t, o)
	}
	t.Run("good", func(t *testing.T) {
		rep := run(t, func(*fakeGitHub) {})
		if s := stepOf(t, rep, StepCodeowners); s.Status != StatusPassed {
			t.Fatalf("%+v", s)
		}
	})
	t.Run("placeholder owner", func(t *testing.T) {
		rep := run(t, func(f *fakeGitHub) {
			f.codeowners = strings.ReplaceAll(goodCodeowners, "@op", "@example-owner/operators")
		})
		wantFailed(t, rep, StepCodeowners, "no-placeholder-owner")
		wantFailed(t, rep, StepCodeowners, "owners-resolve")
	})
	t.Run("unknown owner", func(t *testing.T) {
		wantFailed(t, run(t, func(f *fakeGitHub) { f.codeowners = strings.ReplaceAll(goodCodeowners, "@op", "@ghost") }), StepCodeowners, "owners-resolve")
	})
	t.Run("owner without write access", func(t *testing.T) {
		wantFailed(t, run(t, func(f *fakeGitHub) { f.collab["op"] = "read" }), StepCodeowners, "owners-resolve")
	})
	t.Run("team owner needs write access", func(t *testing.T) {
		co := strings.ReplaceAll(goodCodeowners, "@op", "@org/ops")
		wantFailed(t, run(t, func(f *fakeGitHub) { f.codeowners = co }), StepCodeowners, "owners-resolve")
		rep := run(t, func(f *fakeGitHub) { f.codeowners, f.teams = co, map[string]bool{"org/ops": true} })
		if a := assertionOf(t, rep, StepCodeowners, "owners-resolve"); !a.Passed {
			t.Fatalf("%+v", a)
		}
	})
	t.Run("email owner", func(t *testing.T) {
		wantFailed(t, run(t, func(f *fakeGitHub) { f.codeowners = strings.ReplaceAll(goodCodeowners, "@op", "ops@corp.test") }), StepCodeowners, "owners-resolve")
	})
	t.Run("uncovered protected path", func(t *testing.T) {
		rep := run(t, func(f *fakeGitHub) {
			f.codeowners = strings.ReplaceAll(goodCodeowners, "/hub/compose.yaml                        @op\n", "")
		})
		wantFailed(t, rep, StepCodeowners, "protected-paths-covered")
		if !strings.Contains(assertionOf(t, rep, StepCodeowners, "protected-paths-covered").Detail, "hub/compose.yaml") {
			t.Fatal("the uncovered path must be named")
		}
	})
	t.Run("later rule un-owns a path", func(t *testing.T) {
		wantFailed(t, run(t, func(f *fakeGitHub) { f.codeowners = goodCodeowners + "/hub/compose.yaml\n" }), StepCodeowners, "protected-paths-covered")
	})
	t.Run("missing file", func(t *testing.T) {
		wantFailed(t, run(t, func(f *fakeGitHub) { f.codeowners = "" }), StepCodeowners, "file-exists")
	})
	t.Run("runner owns a path", func(t *testing.T) {
		f := newFake(t)
		f.protectedGood()
		f.codeowners = goodCodeowners + "/Makefile @bot\n"
		f.collab["bot"] = "write"
		o := f.opts()
		o.VerifyOnly = true
		wantFailed(t, mustRun(t, o), StepCodeowners, "runner-not-owner")
	})
	t.Run("GitHub reports an error", func(t *testing.T) {
		wantFailed(t, run(t, func(f *fakeGitHub) { f.ceErrors = []string{"@x does not exist"} }), StepCodeowners, "github-reports-no-errors")
	})
}

func TestRepositoryStepFailures(t *testing.T) {
	t.Run("non-default branch", func(t *testing.T) {
		f := newFake(t)
		o := f.opts()
		o.Branch = "develop"
		wantFailed(t, mustRun(t, o), StepRepository, "default-branch")
		if len(f.writes()) != 0 {
			t.Fatalf("nothing may be written: %+v", f.writes())
		}
	})
	t.Run("token without admin", func(t *testing.T) {
		f := newFake(t)
		o := f.opts()
		o.AdminToken = runnerTok
		o.RunnerToken = readTok
		wantFailed(t, mustRun(t, o), StepRepository, "admin-token-has-admin")
	})
	t.Run("archived", func(t *testing.T) {
		f := newFake(t)
		f.archived = true
		wantFailed(t, mustRun(t, f.opts()), StepRepository, "not-archived")
	})
	t.Run("not found skips the rest", func(t *testing.T) {
		f := newFake(t)
		o := f.opts()
		o.Repo = "missing"
		rep := mustRun(t, o)
		if !rep.Failed() || stepOf(t, rep, StepProtection).Status != StatusSkipped {
			t.Fatalf("%+v", rep)
		}
	})
}

func TestOptionsAreValidatedBeforeAnyRequest(t *testing.T) {
	f := newFake(t)
	for name, mut := range map[string]func(*Options){
		"bad owner":          func(o *Options) { o.Owner = "o/../x" },
		"no admin token":     func(o *Options) { o.AdminToken = "" },
		"same tokens":        func(o *Options) { o.RunnerToken = o.AdminToken },
		"remote base":        func(o *Options) { o.BaseURL = "https://evil.example" },
		"remote http base":   func(o *Options) { o.BaseURL = "http://api.github.com.evil.test" },
		"read equals runner": func(o *Options) { o.ReadToken = o.RunnerToken },
		"too many reviews":   func(o *Options) { n := 7; o.RequireReviews = &n },
		"negative reviews":   func(o *Options) { n := -1; o.RequireReviews = &n },
	} {
		o := f.opts()
		mut(&o)
		if _, err := Run(context.Background(), o); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	if len(f.requests()) != 0 {
		t.Fatalf("requests were sent: %+v", f.requests())
	}
	if c, err := newClient("", nil); err != nil || c.base != APIBase {
		t.Fatalf("default base: %v %v", c, err)
	}
}

func TestReportNeverContainsTokens(t *testing.T) {
	f := newFake(t)
	o := f.opts()
	o.Live, o.ReadToken = true, readTok
	rep := mustRun(t, o)
	b, _ := json.Marshal(rep)
	for _, tok := range []string{adminTok, runnerTok, readTok} {
		if strings.Contains(string(b), tok) {
			t.Fatalf("report leaks a token: %s", b)
		}
	}
}

func TestStableChecksFromWorkflow(t *testing.T) {
	cases := []struct {
		name, yaml string
		want       []string
	}{
		{"list trigger", "on: [push, pull_request]\njobs:\n  a: {}\n  b:\n    name: Bee\n", []string{"Bee", "a"}},
		{"scalar trigger", "on: pull_request\njobs:\n  a: {}\n", []string{"a"}},
		{"push only", "on: push\njobs:\n  a: {}\n", nil},
		{"paths filter", "on:\n  pull_request:\n    paths: [x]\njobs:\n  a: {}\n", nil},
		{"paths-ignore", "on:\n  pull_request:\n    paths-ignore: [x]\njobs:\n  a: {}\n", nil},
		{"branches other", "on:\n  pull_request:\n    branches: [release]\njobs:\n  a: {}\n", nil},
		{"branches glob", "on:\n  pull_request:\n    branches: ['ma*']\njobs:\n  a: {}\n", []string{"a"}},
		{"matrix, reusable, conditional", "on: pull_request\njobs:\n  m:\n    strategy: {matrix: {x: [1]}}\n  u:\n    uses: ./.github/workflows/x.yml\n  c:\n    if: github.event_name == 'push'\n  ok:\n    if: always()\n  t:\n    name: ${{ matrix.x }}\n", []string{"ok"}},
	}
	for _, c := range cases {
		got, err := stableChecksFromWorkflow([]byte(c.yaml), "main")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestCodeownersMatching(t *testing.T) {
	rules := parseCodeowners("*.md @a\n/docs/ @b\n/src/** @c\n/Makefile @d # trailing\nnested/dir @e\n/solo/* @f\n")
	for path, want := range map[string]string{
		"README.md": "@a", "x/y/z.md": "@a", "docs/a/b.txt": "@b", "src/a/b.go": "@c",
		"Makefile": "@d", "nested/dir/f": "@e", "solo/x": "@f",
	} {
		r, ok := ownersOf(rules, path)
		if !ok || r.Owners[0] != want {
			t.Errorf("%s: got %+v ok=%v, want %s", path, r, ok, want)
		}
	}
	for _, path := range []string{"src2/a", "solo/x/y", "other.txt", "a/Makefile", "a/nested/dir/f"} {
		if r, ok := ownersOf(rules, path); ok {
			t.Errorf("%s must be unowned, matched %+v", path, r)
		}
	}
}

func TestParseRepo(t *testing.T) {
	for in, want := range map[string]string{
		"o/r": "o/r", "https://github.com/o/r.git": "o/r", "https://x:secret@github.com/o/r": "o/r",
		"git@github.com:o/r.git": "o/r", "ssh://git@github.com/o/r": "o/r",
	} {
		o, r, err := ParseRepo(in)
		if err != nil || o+"/"+r != want {
			t.Errorf("%q: %v %s/%s", in, err, o, r)
		}
	}
	for _, in := range []string{"", "o", "o/r/x", "https://gitlab.com/o/r", "git@codeberg.org:o/r.git", "https://x:secret@forge.test/o/r", "o/r r"} {
		if _, _, err := ParseRepo(in); err == nil {
			t.Errorf("%q must be refused", in)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("%q: the error leaks credentials: %v", in, err)
		}
	}
}

func TestRedirectsNeverLeaveTheAPIHost(t *testing.T) {
	f := newFake(t)
	f.override = func(r rec) (int, any, bool) { return http.StatusFound, nil, false }
	c, err := newClient(f.srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.hc.CheckRedirect(&http.Request{URL: mustURL("https://evil.test/x")}, nil); err == nil {
		t.Fatal("cross-host redirect must be refused")
	}
	if err := c.hc.CheckRedirect(&http.Request{URL: mustURL(f.srv.URL + "/x")}, nil); err != nil {
		t.Fatalf("same-host redirect: %v", err)
	}
}

// Single-owner mode: the runner token is a fine-grained token of the administrator's own account.

const (
	ownerRunnerTok = "github_pat_owner_runner_0004"
	ownerReadTok   = "github_pat_owner_read_0005"
)

// ownerRunner gives f an owner-account runner token whose scope lacks Administration.
func ownerRunner(f *fakeGitHub) Options {
	f.tokens[ownerRunnerTok] = tokenInfo{login: "op", push: true, admin: true, maintain: true, scoped: true}
	o := f.opts()
	o.RunnerToken = ownerRunnerTok
	return o
}

func appliedReviews(t *testing.T, f *fakeGitHub) map[string]any {
	t.Helper()
	for _, w := range f.writes() {
		if w.Method == "PUT" && w.Path == "/repos/o/r/branches/main/protection" {
			return w.Body["required_pull_request_reviews"].(map[string]any)
		}
	}
	t.Fatalf("no protection PUT: %+v", f.writes())
	return nil
}

func TestSingleOwnerModeRequiresAPullRequestButNoApproval(t *testing.T) {
	f := newFake(t)
	f.protectedGood() // an earlier run left one required approval: it would deadlock the owner and must be lowered
	rep := mustRun(t, ownerRunner(f))
	if rep.Failed() {
		b, _ := json.MarshalIndent(rep, "", " ")
		t.Fatalf("%s", b)
	}
	rv := appliedReviews(t, f)
	if n, present := rv["required_approving_review_count"]; !present || n != float64(0) {
		t.Fatalf("single-owner mode must send an explicit count of 0: %v", rv)
	}
	if rv["require_code_owner_reviews"] == true || rv["dismiss_stale_reviews"] != true {
		t.Fatalf("an author-owner can never satisfy CODEOWNERS approval; stale dismissal stays: %v", rv)
	}
	body := f.writes()[0].Body
	if body["enforce_admins"] != true || body["allow_force_pushes"] != false || body["allow_deletions"] != false || !body["required_status_checks"].(map[string]any)["strict"].(bool) {
		t.Fatalf("every other rule must stay: %v", body)
	}
	if v, present := body["restrictions"]; !present || v != nil {
		t.Fatalf("no push restriction or bypass: %v", body)
	}
	for _, n := range []string{"distinct-from-admin", "runner-not-admin", "runner-denied-hooks", "runner-denied-branch-protection"} {
		if a := assertionOf(t, rep, StepRunner, n); !a.Passed {
			t.Fatalf("%+v", a)
		}
	}
	if a := assertionOf(t, rep, StepRunner, "distinct-from-admin"); !strings.Contains(a.Detail, "single-owner mode") {
		t.Fatalf("%+v", a)
	}
	if a := assertionOf(t, rep, StepRunner, "runner-not-admin"); !strings.Contains(a.Detail, "account role is owner; token scope proven limited by capability probes") {
		t.Fatalf("%+v", a)
	}
	if !strings.Contains(strings.Join(rep.Remaining, "\n"), "Single-owner mode: the runner token can merge its own PR once required checks pass; the merge gate is you merging manually and the runner code never calls merge.") {
		t.Fatalf("remaining: %v", rep.Remaining)
	}
	if rr := assertionOf(t, rep, StepProtection, "required-review"); !rr.Passed || !strings.Contains(rr.Detail, "single-owner") {
		t.Fatalf("%+v", rr)
	}
	// And a second run finds nothing to change.
	if s := stepOf(t, mustRun(t, ownerRunner(f)), StepApply); s.Status != StatusUnchanged {
		t.Fatalf("second apply: %+v", s)
	}
}

func TestSingleOwnerModeExplicitReviewsWin(t *testing.T) {
	f := newFake(t)
	o := ownerRunner(f)
	two := 2
	o.RequireReviews = &two
	rep := mustRun(t, o)
	if rep.Failed() {
		t.Fatalf("%+v", rep)
	}
	rv := appliedReviews(t, f)
	if rv["required_approving_review_count"] != float64(2) || rv["require_code_owner_reviews"] != true {
		t.Fatalf("an explicit --require-reviews must win: %v", rv)
	}
}

func TestSingleOwnerModeNeedsAProvenLimitedFineGrainedToken(t *testing.T) {
	t.Run("hooks readable", func(t *testing.T) {
		f := newFake(t)
		o := ownerRunner(f)
		f.adminEndpointsOK = map[string]bool{ownerRunnerTok: true}
		o.VerifyOnly = true
		f.protectedGood()
		rep := mustRun(t, o)
		wantFailed(t, rep, StepRunner, "runner-denied-hooks")
		for _, n := range []string{"distinct-from-admin", "runner-not-admin"} {
			if a := assertionOf(t, rep, StepRunner, n); a.Passed {
				t.Fatalf("%s must fail when the token reads admin-only endpoints: %+v", n, a)
			}
		}
	})
	t.Run("classic token of the administrator account", func(t *testing.T) {
		f := newFake(t)
		f.tokens[runnerTok] = tokenInfo{login: "op", push: true, admin: true, maintain: true, scoped: true}
		o := f.opts()
		o.VerifyOnly = true
		f.protectedGood()
		rep := mustRun(t, o)
		// Every capability probe is denied, but a classic token cannot be limited: the role decides.
		for _, n := range []string{"distinct-from-admin", "runner-not-admin"} {
			wantFailed(t, rep, StepRunner, n)
		}
		if a := assertionOf(t, rep, StepRunner, "runner-denied-hooks"); !a.Passed {
			t.Fatalf("%+v", a)
		}
	})
	t.Run("distinct accounts keep strict reviews", func(t *testing.T) {
		f := newFake(t)
		rep := mustRun(t, f.opts())
		rv := appliedReviews(t, f)
		if rv["required_approving_review_count"] != float64(1) || rv["require_code_owner_reviews"] != true {
			t.Fatalf("%v", rv)
		}
		if strings.Contains(strings.Join(rep.Remaining, "\n"), "Single-owner") {
			t.Fatalf("%v", rep.Remaining)
		}
	})
	t.Run("distinct accounts fail with zero approvals", func(t *testing.T) {
		f := newFake(t)
		zero := 0
		o := f.opts()
		o.RequireReviews = &zero
		wantFailed(t, mustRun(t, o), StepProtection, "required-review")
	})
}

func TestOwnerReadOnlyTokenIsJudgedByTheBogusRefProbe(t *testing.T) {
	run := func(t *testing.T, info tokenInfo) (*Report, *fakeGitHub) {
		f := newFake(t)
		f.tokens[ownerReadTok] = info
		o := f.opts()
		o.VerifyOnly = true
		o.ReadToken = ownerReadTok
		f.protectedGood()
		return mustRun(t, o), f
	}
	t.Run("no Contents write is accepted", func(t *testing.T) {
		rep, f := run(t, tokenInfo{login: "op", push: true, admin: true, maintain: true, scoped: true, noWrite: true})
		for _, n := range []string{"read-only-push", "read-only-not-admin", "read-only-denied-hooks"} {
			if a := assertionOf(t, rep, StepRunner, n); !a.Passed {
				t.Fatalf("%+v", a)
			}
		}
		for _, w := range f.writes() {
			if w.Token == ownerReadTok && (w.Method != "POST" || w.Path != "/repos/o/r/git/refs" || w.Body["sha"] != strings.Repeat("0", 40) || w.Body["ref"] != "refs/heads/aitown-probe-nowrite") {
				t.Fatalf("the read-only token may only send the bogus-ref probe: %+v", w)
			}
		}
	})
	t.Run("a 422 means it can write and is refused", func(t *testing.T) {
		rep, f := run(t, tokenInfo{login: "op", push: true, admin: true, maintain: true, scoped: true})
		wantFailed(t, rep, StepRunner, "read-only-push")
		if a := assertionOf(t, rep, StepRunner, "read-only-push"); !strings.Contains(a.Detail, "422") {
			t.Fatalf("%+v", a)
		}
		for _, r := range f.requests() {
			if r.Token == ownerReadTok && r.Method == "POST" && r.Body["sha"] != strings.Repeat("0", 40) {
				t.Fatalf("only a bogus SHA may ever be sent: %+v", r)
			}
		}
		if _, created := f.refs[noWriteProbeRef]; created {
			t.Fatal("the probe must never create a branch")
		}
	})
	t.Run("classic read token with a write role is refused without probing", func(t *testing.T) {
		f := newFake(t)
		f.tokens[readTok] = tokenInfo{login: "op", push: true, admin: true, scoped: true, noWrite: true}
		o := f.opts()
		o.VerifyOnly = true
		o.ReadToken = readTok
		f.protectedGood()
		wantFailed(t, mustRun(t, o), StepRunner, "read-only-push")
		for _, r := range f.requests() {
			if r.Token == readTok && r.Method == "POST" {
				t.Fatalf("a classic token is judged by role alone: %+v", r)
			}
		}
	})
}

func TestProbeHelpersExportedForInit(t *testing.T) {
	f := newFake(t)
	f.tokens[ownerRunnerTok] = tokenInfo{login: "op", push: true, admin: true, scoped: true, noWrite: true}
	f.tokens[ownerReadTok] = tokenInfo{login: "op", push: true, admin: true, scoped: true}
	ctx := context.Background()
	if err := ProbeAdminDenied(ctx, f.srv.URL, "o/r", "main", ownerRunnerTok); err != nil {
		t.Fatal(err)
	}
	if err := ProbeAdminDenied(ctx, f.srv.URL, "o/r", "main", adminTok); err == nil {
		t.Fatal("an administrator token must not be proven denied")
	}
	if err := ProbeWriteDenied(ctx, f.srv.URL, "o/r", ownerRunnerTok); err != nil {
		t.Fatal(err)
	}
	if err := ProbeWriteDenied(ctx, f.srv.URL, "o/r", ownerReadTok); err == nil {
		t.Fatal("a token that reaches ref validation (422) can write")
	}
	if err := ProbeWriteDenied(ctx, "https://evil.example", "o/r", ownerReadTok); err == nil {
		t.Fatal("a remote base must be refused")
	}
}
