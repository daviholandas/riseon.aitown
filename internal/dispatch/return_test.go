package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

const (
	returnPath = "/api/v1/items/" + testRepo + "/12/return"
	refinePath = "/api/v1/items/" + testRepo + "/12/refine"
)

func fetchDetail(t *testing.T, f *fixture) board.Detail {
	t.Helper()
	w := httpFixture(f, "GET", "/api/v1/items/"+testRepo+"/12", "", closeLogin(t, f), false)
	if w.Code != 200 {
		t.Fatalf("GET detail: %d %s", w.Code, w.Body.String())
	}
	var d board.Detail
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func postReturn(t *testing.T, f *fixture, body map[string]any) (int, board.Item, string) {
	t.Helper()
	raw, _ := json.Marshal(body)
	w := httpFixture(f, "POST", returnPath, string(raw), closeLogin(t, f), true)
	var item board.Item
	if w.Code == http.StatusOK || w.Code == http.StatusAccepted {
		if err := json.Unmarshal(w.Body.Bytes(), &item); err != nil {
			t.Fatalf("decode return item: %v (%s)", err, w.Body.String())
		}
	}
	return w.Code, item, w.Body.String()
}

func postRefine(t *testing.T, f *fixture, body string) (int, board.Item, string) {
	t.Helper()
	w := httpFixture(f, "POST", refinePath, body, closeLogin(t, f), true)
	var item board.Item
	if w.Code == http.StatusOK || w.Code == http.StatusAccepted {
		if err := json.Unmarshal(w.Body.Bytes(), &item); err != nil {
			t.Fatalf("decode refine item: %v (%s)", err, w.Body.String())
		}
	}
	return w.Code, item, w.Body.String()
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestAllowedReturnsMatrixAndTrustBlocks(t *testing.T) {
	cases := []struct {
		stage string
		want  []string
	}{
		{"backlog", nil},
		{"refining", []string{"backlog"}},
		{"ready", []string{"refining", "backlog"}},
		{"in-progress", []string{"refining", "backlog"}},
		{"review", []string{"refining", "in-progress", "backlog"}},
		{"pull-request", []string{"refining", "in-progress", "backlog"}},
		{"staging", []string{"refining", "in-progress"}},
		{"done", nil},
	}
	for _, tc := range cases {
		c := card{valid: true, issue: issue{State: "open"}, item: board.Item{Stage: tc.stage}}
		if got := allowedReturns(c, &record{}); !slices.Equal(got, tc.want) {
			t.Errorf("stage %s: got %v, want %v", tc.stage, got, tc.want)
		}
	}

	// Closed, closing, already returning, invalid.
	open := card{valid: true, issue: issue{State: "open"}, item: board.Item{Stage: "review"}}
	if got := allowedReturns(card{valid: true, issue: issue{State: "closed"}, item: board.Item{Stage: "review"}}, &record{}); len(got) != 0 {
		t.Fatalf("closed should have no returns: %v", got)
	}
	if got := allowedReturns(open, &record{Closing: &itemClosing{Outcome: closeOutcomeCancelled}}); len(got) != 0 {
		t.Fatalf("closing should have no returns: %v", got)
	}
	if got := allowedReturns(open, &record{ReturnIntent: &returnIntent{Kind: returnKindOwner}}); len(got) != 0 {
		t.Fatalf("returning should have no returns: %v", got)
	}
	if got := allowedReturns(open, &record{Closed: &itemClosure{Outcome: closeOutcomeCancelled}}); len(got) != 0 {
		t.Fatalf("closed record should have no returns: %v", got)
	}

	// Non-trust blocks are returnable; trust/tamper blocks are refused.
	for _, reason := range []string{reasonEngineerBlocked, reasonRevisions, reasonRun, reasonBranch, reasonSensitive, reasonMemory} {
		if got := allowedReturns(open, &record{BlockedReason: reason}); len(got) != 3 {
			t.Errorf("non-trust block %q should allow return, got %v", reason, got)
		}
	}
	for _, r := range []*record{
		{TamperKey: "t1"},
		{BlockedReason: reasonHistory},
		{BlockedReason: reasonTooManyEdits},
	} {
		if got := allowedReturns(open, r); len(got) != 0 {
			t.Errorf("trust block %+v should forbid return, got %v", r, got)
		}
	}
	undetermined := open
	undetermined.undetermined = []string{"actor:1"}
	if got := allowedReturns(undetermined, &record{}); len(got) != 0 {
		t.Fatalf("undetermined history should forbid return, got %v", got)
	}
	tampered := open
	tampered.tampers = []tamper{{Key: "k1", Actor: "evil"}}
	if got := allowedReturns(tampered, &record{}); len(got) != 0 {
		t.Fatalf("unacked tamper should forbid return, got %v", got)
	}
}

func TestReturnValidationAndTrustRefusalHTTP(t *testing.T) {
	f := newFixture(t)
	f.f.labelStage("review", testOwner)
	f.s.Tick(context.Background())

	// Missing / empty / too-long reason.
	if code, _, _ := postReturn(t, f, map[string]any{"from": "review", "to": "in-progress", "reason": "   "}); code != 400 {
		t.Fatalf("empty reason: %d", code)
	}
	if code, _, _ := postReturn(t, f, map[string]any{"from": "review", "to": "in-progress", "reason": strings.Repeat("a", 2001)}); code != 400 {
		t.Fatalf("too long reason: %d", code)
	}
	// Wrong from / disallowed to.
	if code, _, _ := postReturn(t, f, map[string]any{"from": "ready", "to": "refining", "reason": "wrong from"}); code != 409 {
		t.Fatalf("wrong from: %d", code)
	}
	if code, _, _ := postReturn(t, f, map[string]any{"from": "review", "to": "done", "reason": "skip forward"}); code != 409 {
		t.Fatalf("disallowed to: %d", code)
	}
	// Tamper block refused.
	f.s.mu.Lock()
	f.s.record(testRepo, 12).TamperKey = "tamper-1"
	f.s.record(testRepo, 12).BlockedReason = tamperReason("mallory")
	f.s.mu.Unlock()
	if code, _, _ := postReturn(t, f, map[string]any{"from": "review", "to": "refining", "reason": "try bypass"}); code != 409 {
		t.Fatalf("tamper block should refuse return: %d", code)
	}
	// Untrusted text edit block with reasonApproval refused.
	f.s.mu.Lock()
	rec := f.s.record(testRepo, 12)
	rec.TamperKey = ""
	rec.BlockedReason = reasonApproval
	f.s.mu.Unlock()
	f.f.edit = ptr(utcNow())
	f.f.editor = &gqlActor{Type: "User", Login: "stranger"}
	if code, _, _ := postReturn(t, f, map[string]any{"from": "review", "to": "refining", "reason": "try bypass"}); code != 409 {
		t.Fatalf("untrusted text should refuse return: %d", code)
	}
}

func TestReturnBlockedEngineerToRefiningWaitAndRefine(t *testing.T) {
	f := newAgentFixture(t)
	f.until(t, func() bool { return f.record12() != nil && f.record12().LeadDone && f.record12().Active == nil })
	f.f.labelStage("ready", testOwner)
	f.agents.script(cliClaude, step{summary: `{"role":"engineer","blocked":true,"blocked_reason":"Missing database URL format","summary":"Stopped awaiting format.","risks":[],"tests_run":[]}`})
	f.until(t, func() bool { return f.blocked() && f.current("in-progress") })

	// Owner sends back to Refinamento (keep_code omitted -> default true).
	code, item, body := postReturn(t, f.fixture, map[string]any{
		"from":   "in-progress",
		"to":     "refining",
		"reason": "Missing information about database URL format.",
	})
	if code != 200 || item.Stage != "refining" || item.Blocked || !item.OwnerTurn || item.Round != 2 {
		t.Fatalf("return to refining: %d %+v %s", code, item, body)
	}
	r := f.record12()
	if r.ReadyDigest != "" || r.LeadDone || !r.OwnerTurn || len(r.Rounds) != 2 {
		t.Fatalf("record state after return: %+v", r)
	}
	if r.Rounds[1].Origin == nil || !r.Rounds[1].Origin.KeepCode || r.Rounds[1].Origin.Actor != actorOwner || r.Rounds[1].Origin.Source != sourceDashboard {
		t.Fatalf("round 2 origin: %+v", r.Rounds[1].Origin)
	}
	// Lead MUST wait while OwnerTurn is true.
	leadBefore := len(f.ran("lead"))
	f.ticks(3)
	if len(f.ran("lead")) != leadBefore {
		t.Fatalf("Lead ran before owner called refine: %d -> %d", leadBefore, len(f.ran("lead")))
	}
	if f.s.leadShouldRun(card{issue: f.f.i, item: board.Item{Stage: "refining"}}, r, contentVersion(f.f.i)) {
		t.Fatal("leadShouldRun should be false while OwnerTurn")
	}
	// Owner edits issue on GitHub (trusted owner) and requests refine with optional note.
	f.f.i.Body = "## Problem\nUpdated requirements with postgres:// format.\n"
	f.f.editor = &gqlActor{Type: "User", Login: testOwner}
	code, refined, rbody := postRefine(t, f.fixture, `{"note":"Focus on TLS mode."}`)
	if code != 202 || refined.OwnerTurn {
		t.Fatalf("refine: %d %+v %s", code, refined, rbody)
	}
	f.agents.script(cliHermes, step{summary: agentSpecOutput})
	f.until(t, func() bool { return len(f.ran("lead")) == leadBefore+1 && f.record12().LeadDone })
	prompt := f.lastPrompt("lead")
	for _, want := range []string{"Updated requirements with postgres:// format", "Missing information about database URL format", "Focus on TLS mode", "Missing database URL format"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("Lead prompt missing %q:\n%s", want, prompt)
		}
	}
	// History has returned and refine_requested events.
	events, err := f.s.state.db.History(context.Background(), key(testRepo, 12), 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	var sawReturned, sawRefine bool
	for _, e := range events {
		if e.Kind == "returned" && e.From == "in-progress" && e.To == "refining" && strings.Contains(string(e.Detail), `"round":2`) && strings.Contains(string(e.Detail), `"keep_code":true`) {
			sawReturned = true
		}
		if e.Kind == "refine_requested" && e.Reason == "Focus on TLS mode." {
			sawRefine = true
		}
	}
	if !sawReturned || !sawRefine {
		t.Fatalf("missing history events: returned=%v refine=%v events=%+v", sawReturned, sawRefine, events)
	}
}

func TestReturnToInProgressKeepsApprovalAndPassesFeedback(t *testing.T) {
	f := newAgentFixture(t)
	withInbox(t, f)
	ready(f.fixture, "bug", testOwner)
	f.until(t, func() bool { return f.current("review") && f.record12().Active == nil })
	savedDigest := f.record12().ReadyDigest
	pr := f.record12().Pull
	f.agents.script(cliClaude, running("round2.txt"))

	code, item, body := postReturn(t, f.fixture, map[string]any{
		"from":      "review",
		"to":        "in-progress",
		"reason":    "Handle empty input gracefully.",
		"keep_code": true,
	})
	if code != 200 || item.Stage != "in-progress" || item.Round != 2 || item.OwnerTurn {
		t.Fatalf("return to in-progress: %d %+v %s", code, item, body)
	}
	if !f.f.prDraft || f.record12().Pull != pr || f.record12().ReadyDigest != savedDigest {
		t.Fatalf("expected draft open PR and preserved approval: draft=%v pull=%d/%d digest=%q", f.f.prDraft, f.record12().Pull, pr, f.record12().ReadyDigest)
	}
	run := f.working(t, "engineer", 2)
	prompt := f.lastPrompt("engineer")
	if !strings.Contains(prompt, "Handle empty input gracefully.") {
		t.Fatalf("Engineer prompt missing return reason:\n%s", prompt)
	}
	f.end(run)
	f.until(t, func() bool { return f.current("review") && f.record12().Active == nil })
	d := f.detail(t)
	if len(d.Rounds) != 2 || d.Rounds[0].Runs == 0 || d.Rounds[1].Runs == 0 {
		t.Fatalf("expected 2 rounds with computed runs: %+v", d.Rounds)
	}
	if d.Runs[0].Round != 1 || d.Runs[len(d.Runs)-1].Round != 2 {
		t.Fatalf("expected run rounds 1 and 2: %+v", d.Runs)
	}
}

func TestReturnStartFromZeroCreatesMergeCommitInRealGit(t *testing.T) {
	f := newAgentFixture(t)
	withInbox(t, f)
	ready(f.fixture, "bug", testOwner)
	f.until(t, func() bool { return f.current("review") && f.record12().Active == nil })
	oldHead := f.record12().Head
	mainHead := gitOut(t, f.f.dir, "rev-parse", "refs/heads/main")
	mainTree := gitOut(t, f.f.dir, "rev-parse", "refs/heads/main^{tree}")

	code, item, body := postReturn(t, f.fixture, map[string]any{
		"from":      "review",
		"to":        "backlog",
		"reason":    "Start over with a simpler design.",
		"keep_code": false,
	})
	if code != 200 || item.Stage != "backlog" || item.Round != 2 || item.OwnerTurn {
		t.Fatalf("return zero to backlog: %d %+v %s", code, item, body)
	}
	newHead := gitOut(t, f.f.dir, "rev-parse", "refs/heads/factory/12")
	newTree := gitOut(t, f.f.dir, "rev-parse", "refs/heads/factory/12^{tree}")
	parents := strings.Fields(gitOut(t, f.f.dir, "show", "--no-patch", "--format=%P", "refs/heads/factory/12"))
	if newTree != mainTree {
		t.Fatalf("reset commit tree %s != main tree %s", newTree, mainTree)
	}
	if !slices.Equal(parents, []string{oldHead, mainHead}) {
		t.Fatalf("reset commit parents %v != [%s %s]", parents, oldHead, mainHead)
	}
	if diff := gitOut(t, f.f.dir, "diff", "refs/heads/main...refs/heads/factory/12"); diff != "" {
		t.Fatalf("expected empty PR diff after reset, got:\n%s", diff)
	}
	if err := exec.Command("git", "-C", f.f.dir, "merge-base", "--is-ancestor", oldHead, newHead).Run(); err != nil {
		t.Fatalf("old commit lost from history: %v", err)
	}
	if f.record12().ReadyDigest != "" {
		t.Fatal("expected approval removed when returning to backlog")
	}
	// Moving Backlog -> Refinamento afterwards runs Lead with return reason.
	f.f.labelStage("refining", testOwner)
	f.s.mu.Lock()
	c, _ := f.s.readCard(context.Background(), testRepo, 12)
	_, _ = f.s.moveItemLocked(context.Background(), c, f.record12(), "refining", false)
	f.s.mu.Unlock()
	if f.record12().ReplanNote != returnReplanNote {
		t.Fatalf("expected returnReplanNote after moving backlog -> refining, got %q", f.record12().ReplanNote)
	}
}

func TestReturnActiveRunStopsAndSavesWork(t *testing.T) {
	f := newAgentFixture(t)
	withInbox(t, f)
	ready(f.fixture, "bug", testOwner)
	f.agents.script(cliClaude, running("saved-on-return.txt"))
	f.working(t, "engineer", 1)

	code, item, body := postReturn(t, f.fixture, map[string]any{
		"from":   "in-progress",
		"to":     "refining",
		"reason": "Pause and refine.",
	})
	if code != 200 || item.Stage != "refining" || !item.OwnerTurn {
		t.Fatalf("return active run: %d %+v %s", code, item, body)
	}
	if f.record12().Active != nil {
		t.Fatal("expected active run stopped")
	}
	if !slices.Contains(f.branchFiles(t), "saved-on-return.txt") {
		t.Fatalf("expected work saved on branch, got %v", f.branchFiles(t))
	}
}

func TestReturnStopsActivePartsAndLeadAndRetiresPlan(t *testing.T) {
	f := newParts(t, testPart("a"), testPart("b"))
	withInbox(t, f.agentFixture)
	free := holdParts(f)
	f.atWork(t, "a", "b")

	code, item, body := postReturn(t, f.fixture, map[string]any{
		"from":   "in-progress",
		"to":     "refining",
		"reason": "Split differently.",
	})
	if code != 200 && code != 202 {
		t.Fatalf("return parts: %d %s", code, body)
	}
	free.Store(true)
	f.drive(t, func() bool { return f.current("refining") && f.record().ReturnIntent == nil && !f.record().busy() })
	r := f.record()
	if r.Plan != nil || r.LeadRec != nil || !r.OwnerTurn || r.ReadyDigest != "" {
		t.Fatalf("expected plan retired and OwnerTurn set: plan=%v lead=%v ownerTurn=%v digest=%q", r.Plan, r.LeadRec, r.OwnerTurn, r.ReadyDigest)
	}
	if len(r.PastRuns) < 2 {
		t.Fatalf("expected part runs archived in PastRuns: %+v", r.PastRuns)
	}
	_ = item
}

type multiPRTransport struct {
	base   http.RoundTripper
	mu     sync.Mutex
	pulls  []map[string]any
	nextID int
}

func (m *multiPRTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	path := strings.TrimPrefix(req.URL.Path, "/repos/"+testRepo)
	if path == "/pulls" && req.Method == http.MethodPost {
		var body struct {
			Draft bool `json:"draft"`
		}
		raw, _ := io.ReadAll(req.Body)
		_ = json.Unmarshal(raw, &body)
		req.Body = io.NopCloser(bytes.NewReader(raw))
		resp, err := m.base.RoundTrip(req)
		if err != nil || resp.StatusCode >= 300 {
			return resp, err
		}
		m.mu.Lock()
		if m.nextID == 0 {
			m.nextID = 14
		}
		id := m.nextID
		m.nextID++
		m.mu.Unlock()
		var created map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&created)
		_ = resp.Body.Close()
		created["number"] = id
		created["node_id"] = "PR_node_" + strconv.Itoa(id)
		out, _ := json.Marshal(created)
		return &http.Response{StatusCode: 201, Header: resp.Header.Clone(), Body: io.NopCloser(bytes.NewReader(out)), Request: req}, nil
	}
	if path == "/pulls" && req.Method == http.MethodGet {
		m.mu.Lock()
		extra := slices.Clone(m.pulls)
		nextID := m.nextID
		m.mu.Unlock()
		if len(extra) > 0 {
			resp, err := m.base.RoundTrip(req)
			if err != nil || resp.StatusCode != 200 {
				return resp, err
			}
			var list []map[string]any
			_ = json.NewDecoder(resp.Body).Decode(&list)
			_ = resp.Body.Close()
			// Renumber the fakeGitHub PR created for round 2 to #14 so PR #13 stays unique as the merged round 1 PR.
			for _, p := range list {
				if n, ok := p["number"].(float64); ok && int(n) == 13 && nextID > 14 {
					p["number"] = 14
					p["node_id"] = "PR_node_14"
				}
			}
			list = append(extra, list...)
			out, _ := json.Marshal(list)
			return &http.Response{StatusCode: 200, Header: resp.Header.Clone(), Body: io.NopCloser(bytes.NewReader(out)), Request: req}, nil
		}
	}
	if strings.HasPrefix(path, "/pulls/14") {
		rewritten := req.Clone(req.Context())
		rewritten.URL = req.URL.ResolveReference(req.URL)
		rewritten.URL.Path = strings.Replace(req.URL.Path, "/pulls/14", "/pulls/13", 1)
		return m.base.RoundTrip(rewritten)
	}
	if path == "/pulls/13" && req.Method == http.MethodGet {
		m.mu.Lock()
		extra := slices.Clone(m.pulls)
		m.mu.Unlock()
		if len(extra) > 0 {
			out, _ := json.Marshal(extra[0])
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(out)), Request: req}, nil
		}
	}
	return m.base.RoundTrip(req)
}

func TestReturnAfterMergeKeepsOldPRAndOpensNewPR(t *testing.T) {
	for _, keepCode := range []bool{true, false} {
		name := "keep_true"
		if !keepCode {
			name = "keep_false"
		}
		t.Run(name, func(t *testing.T) {
			f := newAgentFixture(t)
			mt := &multiPRTransport{base: f.s.g.client.Transport, nextID: 14}
			f.s.g.client = &http.Client{Transport: mt}
			ready(f.fixture, "bug", testOwner)
			f.until(t, func() bool { return f.current("review") && f.record12().Active == nil })
			oldHead := f.record12().Head
			mainHead := gitOut(t, f.f.dir, "rev-parse", "refs/heads/main")
			mergedAt := utcNow()
			f.f.prMerged = true
			f.until(t, func() bool { return f.current("staging") })

			// Record PR #13 as merged in transport and reset fakeGitHub so round 2 opens PR #14 cleanly.
			mt.mu.Lock()
			mt.pulls = []map[string]any{{
				"number": 13, "node_id": "PR_node_13", "draft": false, "state": "closed",
				"merged_at": mergedAt, "merge_commit_sha": oldHead,
				"user": identity{testBot}, "created_at": f.f.i.Created,
				"head": map[string]any{"sha": oldHead, "ref": "factory/12", "repo": map[string]string{"full_name": testRepo}},
				"base": map[string]any{"ref": "main", "repo": map[string]string{"full_name": testRepo}},
			}}
			mt.mu.Unlock()
			f.f.prMerged = false
			f.f.prCreated = 0

			code, item, body := postReturn(t, f.fixture, map[string]any{
				"from":      "staging",
				"to":        "in-progress",
				"reason":    "Regression found in staging.",
				"keep_code": keepCode,
			})
			if code != 200 || item.Stage != "in-progress" || item.Round != 2 || item.Merged {
				t.Fatalf("return after merge: %d %+v %s", code, item, body)
			}
			r := f.record12()
			if r.Rounds[0].PR != 13 || r.Rounds[0].Outcome != "merged" || r.Pull != 0 || r.PullMerged {
				t.Fatalf("round 1 merged PR not preserved: %+v pull=%d merged=%v", r.Rounds[0], r.Pull, r.PullMerged)
			}
			// Branch still existed, so it received the reset commit with [oldHead, mainHead].
			parents := strings.Fields(gitOut(t, f.f.dir, "show", "--no-patch", "--format=%P", "refs/heads/factory/12"))
			if !slices.Equal(parents, []string{oldHead, mainHead}) {
				t.Fatalf("expected reset commit parents [%s %s], got %v", oldHead, mainHead, parents)
			}

			// New PR #14 opens on the same branch name.
			f.until(t, func() bool { return f.current("review") && f.record12().Active == nil })
			if f.record12().Pull != 14 || f.record12().Rounds[1].PR != 14 {
				t.Fatalf("expected new PR #14 in round 2: pull=%d rounds=%+v", f.record12().Pull, f.record12().Rounds)
			}
		})
	}
}

func TestReturnAfterMergeWhenBranchDeleted(t *testing.T) {
	f := newAgentFixture(t)
	ready(f.fixture, "bug", testOwner)
	f.until(t, func() bool { return f.current("review") && f.record12().Active == nil })
	f.f.prMerged = true
	f.until(t, func() bool { return f.current("staging") })
	// Delete the remote branch as GitHub's "delete branch on merge" would.
	gitOut(t, f.f.dir, "update-ref", "-d", "refs/heads/factory/12")

	code, item, body := postReturn(t, f.fixture, map[string]any{
		"from":   "staging",
		"to":     "in-progress",
		"reason": "Branch was deleted after merge.",
	})
	if code != 200 || item.Stage != "in-progress" || item.Round != 2 {
		t.Fatalf("return with deleted branch: %d %+v %s", code, item, body)
	}
	if f.record12().UnpublishedHead != "" || f.record12().Rounds[0].Outcome != "merged" {
		t.Fatalf("unexpected state: %+v", f.record12())
	}
}

func TestReturnRestartsAtEveryCrashPoint(t *testing.T) {
	for _, point := range []string{"return-stopped", "return-code-reset", "return-drafted", "return-labeled"} {
		t.Run(point, func(t *testing.T) {
			f := newAgentFixture(t)
			ready(f.fixture, "bug", testOwner)
			f.until(t, func() bool { return f.current("review") && f.record12().Active == nil })

			previous := crashPoint
			var hit atomic.Bool
			crashPoint = func(name string) {
				if name == point && hit.CompareAndSwap(false, true) {
					panic(crash{name})
				}
			}
			defer func() { crashPoint = previous }()

			f.s.mu.Lock()
			c, err := f.s.readCard(context.Background(), testRepo, 12)
			if err != nil {
				f.s.mu.Unlock()
				t.Fatal(err)
			}
			rec := f.s.record(testRepo, 12)
			if _, err := f.s.startReturnLocked(withOrigin(context.Background(), actorOwner, sourceDashboard), c, rec, "refining", "Crash test.", false); err != nil {
				f.s.mu.Unlock()
				t.Fatal(err)
			}
			func() {
				defer func() {
					if v := recover(); v != nil {
						if _, ok := v.(crash); !ok {
							panic(v)
						}
					}
				}()
				_ = f.s.processReturnLocked(context.Background(), &c, rec)
			}()
			f.s.mu.Unlock()
			if !hit.Load() {
				t.Fatalf("crashPoint %s did not fire", point)
			}

			// Restart the service on the same state directory.
			crashPoint = previous
			f.restart(t)
			f.until(t, func() bool { return f.current("refining") && f.record12().ReturnIntent == nil })
			r := f.record12()
			if len(r.Rounds) != 2 || !r.OwnerTurn || r.ReadyDigest != "" {
				t.Fatalf("after restart at %s: rounds=%d ownerTurn=%v digest=%q", point, len(r.Rounds), r.OwnerTurn, r.ReadyDigest)
			}
			events, _ := f.s.state.db.History(context.Background(), key(testRepo, 12), 0, 20)
			returnedCount := 0
			for _, e := range events {
				if e.Kind == "returned" {
					returnedCount++
				}
			}
			if returnedCount != 1 {
				t.Fatalf("expected exactly 1 returned event after restart at %s, got %d", point, returnedCount)
			}
		})
	}
}

type failingLabelTransport struct {
	base http.RoundTripper
	fail atomic.Bool
}

func (ft *failingLabelTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if ft.fail.Load() && req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/labels") {
		return &http.Response{StatusCode: 502, Body: io.NopCloser(strings.NewReader(`{"message":"boom"}`)), Header: http.Header{}, Request: req}, nil
	}
	return ft.base.RoundTrip(req)
}

func TestReturnRetriesGitHubFailureAndShowsErrorOnCard(t *testing.T) {
	f := newAgentFixture(t)
	ready(f.fixture, "bug", testOwner)
	f.until(t, func() bool { return f.current("review") && f.record12().Active == nil })
	ft := &failingLabelTransport{base: f.s.g.client.Transport}
	ft.fail.Store(true)
	f.s.g.client = &http.Client{Transport: ft}

	code, item, body := postReturn(t, f.fixture, map[string]any{
		"from":   "review",
		"to":     "in-progress",
		"reason": "Retry GitHub failure.",
	})
	if code != 202 || item.Returning == nil || item.Returning.Error == "" {
		t.Fatalf("expected 202 with returning.error: %d %+v %s", code, item.Returning, body)
	}
	ft.fail.Store(false)
	f.until(t, func() bool { return f.current("in-progress") && f.record12().ReturnIntent == nil })
}

func TestRoundsOldRecordMetricsAndRunLimitPerRound(t *testing.T) {
	f := newFixture(t)
	rec := f.s.record(testRepo, 12)
	// Old record: no Rounds, runs without Round.
	now := utcNow()
	for i := 0; i < 50; i++ {
		rec.Runs = append(rec.Runs, board.Run{ID: "r" + strconv.Itoa(i), Role: "engineer", State: "failed", StartedAt: now.Add(-time.Hour), FinishedAt: ptr(now.Add(-59 * time.Minute)), InputTokens: 10, OutputTokens: 5})
	}
	f.f.labelStage("review", testOwner)
	f.s.Tick(context.Background())

	d := fetchDetail(t, f)
	if d.Round != 0 {
		t.Fatalf("Item.Round should be 0 on round 1, got %d", d.Round)
	}
	if len(d.Rounds) != 1 || d.Rounds[0].Number != 1 || d.Rounds[0].Runs != 50 || d.Rounds[0].Tokens != 750 {
		t.Fatalf("synthesized round 1 mismatch: %+v", d.Rounds)
	}
	if d.Runs[0].Round != 1 {
		t.Fatalf("old run Round should default to 1, got %d", d.Runs[0].Round)
	}

	// Return to round 2: round run counts reset to 0 so new runs are NOT blocked immediately.
	code, item, body := postReturn(t, f, map[string]any{
		"from":   "review",
		"to":     "in-progress",
		"reason": "Fresh round after 50 runs.",
	})
	if code != 200 || item.Round != 2 {
		t.Fatalf("return: %d %+v %s", code, item, body)
	}
	total, nonInfra := f.s.record(testRepo, 12).roundRunCounts()
	if total != 0 || nonInfra != 0 {
		t.Fatalf("expected 0 runs in round 2, got total=%d nonInfra=%d", total, nonInfra)
	}

	f.s.Tick(context.Background())
	d2 := fetchDetail(t, f)
	if d2.Metrics == nil || d2.Metrics.Returns != 1 || d2.Metrics.ReturnsByFrom["review"] != 1 {
		t.Fatalf("task metrics returns: %+v", d2.Metrics)
	}
	rep := f.s.report(now.Add(-24*time.Hour), now.Add(time.Hour), testRepo)
	if rep.Operations.Returns != 1 || rep.Operations.ReturnsByFrom["review"] != 1 {
		t.Fatalf("project metrics returns: %+v", rep.Operations)
	}
}

func TestTelegramReturnFlowAndSensitiveLink(t *testing.T) {
	s, f, h, api, _ := newTelegramTestService(t)
	f.labelStage("review", testOwner)
	s.Tick(context.Background())
	p := &panel{t: t, s: s, h: h, api: api, update: 500}

	// Non-sensitive task shows "Devolver" as a view button.
	ref := itemRef(testRepo, 12)
	itemScreen := p.view("item:" + ref)
	retBtn := button(t, itemScreen, "Devolver")
	if retBtn.View != "return:"+ref {
		t.Fatalf("expected return view button, got %+v", retBtn)
	}

	// Step 1: pick destination.
	destScreen := p.view(retBtn.View)
	refiningBtn := button(t, destScreen, "Refinamento")
	// Step 2: ask reason.
	askScreen := p.press(refiningBtn.Token)
	if askScreen.Ask == "" {
		t.Fatalf("expected Ask token for reason: %+v", askScreen)
	}
	// Step 3: send reason -> confirmation showing keep_code default.
	confirmScreen := p.call("answer", askScreen.Ask+" Need clearer criteria.")
	if !strings.Contains(confirmScreen.Text, "Manter o código existente") || !strings.Contains(confirmScreen.Text, "Need clearer criteria.") {
		t.Fatalf("confirm screen: %s", confirmScreen.Text)
	}
	// Step 4: confirm -> executes return with source=telegram.
	doneScreen := p.press(button(t, confirmScreen, "Confirmar").Token)
	if !strings.Contains(doneScreen.Text, "Devolução de #12") {
		t.Fatalf("done screen: %s", doneScreen.Text)
	}
	r := s.record(testRepo, 12)
	if len(r.Rounds) != 2 || r.Rounds[1].Origin == nil || r.Rounds[1].Origin.Source != sourceTelegram || !r.Rounds[1].Origin.KeepCode {
		t.Fatalf("expected round 2 from telegram with keep_code=true: %+v", r.Rounds)
	}

	// The Lead waits until the owner asks for the refinement, here with one button and a confirmation.
	if !r.OwnerTurn {
		t.Fatal("the Lead must wait for the owner after the return")
	}
	s.Tick(context.Background())
	refineBtn := button(t, p.view("item:"+ref), "Refinar")
	if refineBtn.View != "refine:"+ref {
		t.Fatalf("expected refine view button, got %+v", refineBtn)
	}
	refineScreen := p.view(refineBtn.View)
	if !r.OwnerTurn {
		t.Fatal("nothing may change before the confirmation")
	}
	if out := p.press(button(t, refineScreen, "Confirmar").Token); !strings.Contains(out.Text, "O Lead vai refinar #12") {
		t.Fatalf("refine screen: %s", out.Text)
	}
	if r = s.record(testRepo, 12); r.OwnerTurn || r.ReplanNote == "" {
		t.Fatalf("the Lead was not released: owner_turn=%v", r.OwnerTurn)
	}
	if again := p.view("refine:" + ref); !strings.Contains(again.Text, "não") {
		t.Fatalf("a second refine must be refused: %s", again.Text)
	}

	// Sensitive task gets dashboard link and refuses return view.
	f.i.Labels = append(f.i.Labels, label{"sensitive"})
	f.timeline = append(f.timeline, timelineEntry{Event: "labeled", Label: label{"sensitive"}, Actor: &identity{testOwner}, Created: utcNow()})
	s.Tick(context.Background())
	sensScreen := p.view("item:" + ref)
	sensBtn := button(t, sensScreen, "Devolver")
	if sensBtn.URL == "" || sensBtn.View != "" {
		t.Fatalf("expected link button for sensitive task, got %+v", sensBtn)
	}
	blockedView := p.view("return:" + ref)
	if !strings.Contains(blockedView.Text, "painel web") {
		t.Fatalf("expected sensitive refusal on return view: %s", blockedView.Text)
	}
	_ = filepath.Base
}
