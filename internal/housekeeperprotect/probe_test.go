package housekeeperprotect

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

func mustURL(s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil {
		panic(err)
	}
	return u
}

func toJSON(v any) string { b, _ := json.Marshal(v); return b2s(b) }

func b2s(b []byte) string { return string(b) }

// assertNoDefaultBranchWrite fails when any non-GET request could change the default branch, directly or through a
// pull request, or when a write is not confined to the probe names.
func assertNoDefaultBranchWrite(t *testing.T, f *fakeGitHub) {
	t.Helper()
	for _, w := range f.writes() {
		p := w.Path
		bad := strings.Contains(p, "/branches/main/") || strings.HasSuffix(p, "/git/refs/heads/main") || strings.HasSuffix(p, "/git/refs/heads/main/")
		if ref, _ := w.Body["ref"].(string); ref == "refs/heads/main" {
			bad = true
		}
		if base, _ := w.Body["base"].(string); w.Path == "/repos/o/r/pulls" && base != probeBranchPrefix+"abcd1234" {
			bad = true
		}
		if bad {
			t.Fatalf("write against the default branch: %+v", w)
		}
		switch {
		case strings.HasPrefix(p, "/repos/o/r/git/refs/heads/"):
			if !strings.Contains(p, "housekeeper") {
				t.Fatalf("ref write outside the probe branches: %+v", w)
			}
		case strings.HasPrefix(p, "/repos/o/r/branches/"):
			if !strings.Contains(p, probeBranchPrefix) {
				t.Fatalf("protection write outside the probe branch: %+v", w)
			}
		}
	}
}

func liveOpts(f *fakeGitHub) Options {
	f.protectedGood()
	o := f.opts()
	o.VerifyOnly, o.Live, o.ReadToken = true, true, readTok
	return o
}

func hasWrite(f *fakeGitHub, method, pathSuffix string) bool {
	for _, w := range f.writes() {
		if w.Method == method && strings.HasSuffix(w.Path, pathSuffix) {
			return true
		}
	}
	return false
}

func assertCleanedUp(t *testing.T, f *fakeGitHub) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for b := range f.refs {
		if b != "main" {
			t.Errorf("leftover branch %q", b)
		}
	}
	for b := range f.prot {
		if b != "main" {
			t.Errorf("leftover protection on %q", b)
		}
	}
	for n, s := range f.prs {
		if s != "closed" {
			t.Errorf("pull request #%d left %s", n, s)
		}
	}
}

func TestLiveProbeDemonstratesRefusalWithoutTouchingTheDefaultBranch(t *testing.T) {
	f := newFake(t)
	rep := mustRun(t, liveOpts(f))
	if rep.Failed() {
		b, _ := json.MarshalIndent(rep, "", " ")
		t.Fatalf("%s", b)
	}
	for _, n := range []string{"probe-setup", "runner-push-rejected", "runner-can-open-pr", "runner-merge-rejected", "read-token-cannot-push", "cleanup"} {
		if a := assertionOf(t, rep, StepLive, n); !a.Passed {
			t.Fatalf("%+v", a)
		}
	}
	assertNoDefaultBranchWrite(t, f)
	assertCleanedUp(t, f)
	// The probe protection is the Apply payload.
	for _, w := range f.writes() {
		if w.Method == "PUT" && strings.HasSuffix(w.Path, "/branches/"+probeBranchPrefix+"abcd1234/protection") {
			rv := w.Body["required_pull_request_reviews"].(map[string]any)
			if w.Token != adminTok || rv["require_code_owner_reviews"] != true || w.Body["enforce_admins"] != true || w.Body["allow_force_pushes"] != false {
				t.Fatalf("probe protection differs from the Apply payload: %+v", w)
			}
		}
		// Runner writes are attempts only: never a protection or ref deletion.
		if w.Token == runnerTok && (w.Method == "DELETE" || strings.Contains(w.Path, "/protection")) {
			t.Fatalf("runner wrote %+v", w)
		}
	}
}

func TestLiveProbeDetectsAProtectionThatDoesNotHold(t *testing.T) {
	f := newFake(t)
	f.ignoreProbePUT = true // the branch ends up unprotected: both attempts would succeed
	rep := mustRun(t, liveOpts(f))
	wantFailed(t, rep, StepLive, "runner-push-rejected")
	if a := assertionOf(t, rep, StepLive, "runner-push-rejected"); !strings.Contains(a.Detail, "VIOLATION") {
		t.Fatalf("%+v", a)
	}
	assertNoDefaultBranchWrite(t, f)
	assertCleanedUp(t, f)
}

func TestLiveProbeDetectsAMergeThatSucceeds(t *testing.T) {
	f := newFake(t)
	f.override = func(r rec) (int, any, bool) {
		if strings.HasSuffix(r.Path, "/merge") {
			return 200, map[string]any{"merged": true}, true
		}
		return 0, nil, false
	}
	rep := mustRun(t, liveOpts(f))
	wantFailed(t, rep, StepLive, "runner-merge-rejected")
	assertNoDefaultBranchWrite(t, f)
	assertCleanedUp(t, f)
}

func TestLiveProbeInconclusiveAnswersAreFailures(t *testing.T) {
	for _, status := range []int{500, 429, 401} {
		f := newFake(t)
		f.override = func(r rec) (int, any, bool) {
			if r.Method == "PATCH" && r.Token == runnerTok && strings.Contains(r.Path, "/git/refs/heads/") {
				return status, map[string]any{"message": "boom"}, true
			}
			return 0, nil, false
		}
		wantFailed(t, mustRun(t, liveOpts(f)), StepLive, "runner-push-rejected")
		assertCleanedUp(t, f)
	}
}

func TestLiveProbeReadOnlyTokenThatCanCreateBranchesFails(t *testing.T) {
	f := newFake(t)
	f.tokens[readTok] = tokenInfo{login: "botro", push: true}
	rep := mustRun(t, liveOpts(f))
	wantFailed(t, rep, StepLive, "read-token-cannot-push")
	assertNoDefaultBranchWrite(t, f)
	assertCleanedUp(t, f) // the stray -ro branch is removed too
}

// Cleanup runs on every failure path of the probe.
func TestLiveProbeCleansUpOnEveryFailurePath(t *testing.T) {
	fail := func(method, suffix string, status int) func(rec) (int, any, bool) {
		return func(r rec) (int, any, bool) {
			if r.Method == method && strings.HasSuffix(r.Path, suffix) && r.Token != "" {
				return status, map[string]any{"message": "injected"}, true
			}
			return 0, nil, false
		}
	}
	paths := map[string]struct {
		override  func(rec) (int, any, bool)
		assertion string
	}{
		"probe protection fails":      {fail("PUT", "/protection", 500), "probe-setup"},
		"runner commit fails":         {fail("POST", "/git/commits", 403), "runner-can-create-commit"},
		"probe branch creation fails": {fail("POST", "/git/refs", 500), "probe-setup"},
		"pull request fails":          {fail("POST", "/pulls", 422), "runner-can-open-pr"},
		"merge answers 500":           {fail("PUT", "/merge", 500), "runner-merge-rejected"},
	}
	for name, c := range paths {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.override = c.override
			rep := mustRun(t, liveOpts(f))
			wantFailed(t, rep, StepLive, c.assertion)
			assertNoDefaultBranchWrite(t, f)
			assertCleanedUp(t, f)
			if a := assertionOf(t, rep, StepLive, "cleanup"); !a.Passed && name != "probe branch creation fails" {
				t.Fatalf("cleanup failed: %+v", a)
			}
		})
	}
}

// A cancelled context (Ctrl-C) mid-probe still removes everything.
func TestLiveProbeCleansUpAfterCancellation(t *testing.T) {
	f := newFake(t)
	ctx, cancel := context.WithCancel(context.Background())
	f.override = func(r rec) (int, any, bool) {
		if strings.HasSuffix(r.Path, "/merge") {
			cancel()
		}
		return 0, nil, false
	}
	rep, err := Run(ctx, liveOpts(f))
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Failed() {
		t.Fatal("a cancelled probe cannot succeed")
	}
	assertNoDefaultBranchWrite(t, f)
	assertCleanedUp(t, f)
	if !hasWrite(f, "DELETE", "/git/refs/heads/"+probeBranchPrefix+"abcd1234") {
		t.Fatal("probe branch was not deleted after cancellation")
	}
}

func TestLiveProbeReportsLeftoversWhenCleanupFails(t *testing.T) {
	f := newFake(t)
	f.override = func(r rec) (int, any, bool) {
		if r.Method == "DELETE" && strings.Contains(r.Path, "/git/refs/heads/"+probeBranchPrefix) {
			return 500, map[string]any{"message": "down"}, true
		}
		return 0, nil, false
	}
	rep := mustRun(t, liveOpts(f))
	wantFailed(t, rep, StepLive, "cleanup")
	if a := assertionOf(t, rep, StepLive, "cleanup"); !strings.Contains(a.Detail, probeBranchPrefix+"abcd1234") {
		t.Fatalf("the leftover branch must be named: %+v", a)
	}
}

func TestLiveRequiresRunnerToken(t *testing.T) {
	f := newFake(t)
	o := liveOpts(f)
	o.RunnerToken = ""
	rep := mustRun(t, o)
	wantFailed(t, rep, StepLive, "runner-token")
	if len(f.writes()) != 0 {
		t.Fatalf("nothing may be written without a runner token: %+v", f.writes())
	}
}

func TestProbeGuardRefusesEverythingOutsideTheProbe(t *testing.T) {
	f := newFake(t)
	c, _ := newClient(f.srv.URL, nil)
	r := &run{c: c, repo: repoRef{"o", "r"}, defaultBranch: "main", branch: "main"}
	p := &probeState{r: r, probe: probeBranchPrefix + "x", check: checkBranchPrefix + "x", pr: 7}
	refuse := []struct {
		method, rel string
		body        map[string]any
	}{
		{"PATCH", "/git/refs/heads/main", map[string]any{"sha": "s"}},
		{"DELETE", "/git/refs/heads/main", nil},
		{"POST", "/git/refs", map[string]any{"ref": "refs/heads/main", "sha": "s"}},
		{"POST", "/git/refs", map[string]any{"ref": "refs/heads/other", "sha": "s"}},
		{"PUT", "/branches/main/protection", map[string]any{}},
		{"DELETE", "/branches/main/protection", nil},
		{"POST", "/pulls", map[string]any{"base": "main", "head": p.check}},
		{"POST", "/pulls", map[string]any{"base": p.probe, "head": "main"}},
		{"PUT", "/pulls/8/merge", nil},
		{"PATCH", "/pulls/8", nil},
		{"POST", "/merges", map[string]any{"base": "main"}},
		{"POST", "/git/tags", nil},
	}
	for _, c := range refuse {
		var body any
		if c.body != nil {
			body = c.body
		}
		if err := p.allowed(c.method, c.rel, body); err == nil {
			t.Errorf("%s %s %v must be refused", c.method, c.rel, c.body)
		}
	}
	allow := []struct {
		method, rel string
		body        map[string]any
	}{
		{"POST", "/git/refs", map[string]any{"ref": "refs/heads/" + p.probe}},
		{"POST", "/git/refs", map[string]any{"ref": "refs/heads/" + p.check}},
		{"PATCH", "/git/refs/heads/" + p.probe, map[string]any{}},
		{"DELETE", "/git/refs/heads/" + refPath(p.check), nil},
		{"PUT", "/branches/" + p.probe + "/protection", map[string]any{}},
		{"POST", "/pulls", map[string]any{"base": p.probe, "head": p.check}},
		{"PUT", "/pulls/7/merge", nil},
	}
	for _, c := range allow {
		var body any
		if c.body != nil {
			body = c.body
		}
		if err := p.allowed(c.method, c.rel, body); err != nil {
			t.Errorf("%s %s must be allowed: %v", c.method, c.rel, err)
		}
	}
	// A default branch that collides with the probe names disables the probe.
	r.defaultBranch = probeBranchPrefix + "x"
	if err := p.allowed("POST", "/git/commits", nil); err == nil {
		t.Error("a colliding default branch name must refuse every write")
	}
}

func TestLiveProbeSingleOwnerRecordsTheMergeAsAFindingNotAGuarantee(t *testing.T) {
	for name, merge := range map[string]func(r rec) (int, any, bool){
		"merge refused": nil,
		"merge succeeds": func(r rec) (int, any, bool) {
			if strings.HasSuffix(r.Path, "/merge") {
				return 200, map[string]any{"merged": true}, true
			}
			return 0, nil, false
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.override = merge
			f.protectedGood()
			o := ownerRunner(f)
			o.VerifyOnly, o.Live, o.ReadToken = true, true, readTok
			rep := mustRun(t, o)
			if rep.Failed() {
				b, _ := json.MarshalIndent(rep, "", " ")
				t.Fatalf("%s", b)
			}
			a := assertionOf(t, rep, StepLive, "runner-merge-finding")
			if !a.Passed || !strings.Contains(a.Detail, "not a guarantee") {
				t.Fatalf("%+v", a)
			}
			for _, x := range stepOf(t, rep, StepLive).Assertions {
				if x.Name == "runner-merge-rejected" {
					t.Fatal("the strict merge assertion must not be used when the accounts are the same")
				}
			}
			// Everything else stays strict: the direct push is still refused and the probe still cleans up.
			if p := assertionOf(t, rep, StepLive, "runner-push-rejected"); !p.Passed {
				t.Fatalf("%+v", p)
			}
			assertNoDefaultBranchWrite(t, f)
			assertCleanedUp(t, f)
		})
	}
}
