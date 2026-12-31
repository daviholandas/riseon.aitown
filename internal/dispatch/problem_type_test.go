package dispatch

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

func TestEveryReasonConstantAndCallsiteHasAProblemType(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	constValues := map[string]string{}
	checked := 0

	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(".", name), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if vs, ok := n.(*ast.ValueSpec); ok {
				for idx, id := range vs.Names {
					if !strings.HasPrefix(id.Name, "reason") || idx >= len(vs.Values) {
						continue
					}
					if lit, ok := evalStringExpr(vs.Values[idx]); ok {
						constValues[id.Name] = lit
					}
				}
			}
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			var argIdx int
			switch sel.Sel.Name {
			case "block":
				argIdx = 3
			case "halt":
				argIdx = 3
			case "finish":
				argIdx = 4
			case "finishRun":
				argIdx = 4
			default:
				return true
			}
			if argIdx >= len(call.Args) {
				return true
			}
			if lit, ok := call.Args[argIdx].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				val, err := strconv.Unquote(lit.Value)
				if err != nil || val == "" {
					return true
				}
				checked++
				info := classifyProblem(val, "", "", false)
				if info.Type == ProblemUnknown || info.ReasonID == "unknown" {
					t.Errorf("%s:%d unmapped reason literal %q passed to %s()", name, fset.Position(call.Pos()).Line, val, sel.Sel.Name)
				}
			}
			return true
		})
	}

	if len(constValues) == 0 {
		t.Fatal("found no reason* constants to verify")
	}
	for name, val := range constValues {
		checked++
		info := classifyProblem(val, "", "", false)
		if info.Type == ProblemUnknown || info.ReasonID == "unknown" {
			t.Errorf("reason constant %s (%q) has no problem type mapping in reasonCatalog", name, val)
		}
	}
	if checked < 20 {
		t.Fatalf("expected to verify at least 20 reasons, got %d", checked)
	}
}

func evalStringExpr(expr ast.Expr) (string, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			s, err := strconv.Unquote(e.Value)
			return s, err == nil
		}
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			l, okL := evalStringExpr(e.X)
			r, okR := evalStringExpr(e.Y)
			if okL && okR {
				return l + r, true
			}
		}
	}
	return "", false
}

func TestOnlyDecisionsSensitiveApprovalsAndExpiredLoginsNeedOwner(t *testing.T) {
	for _, e := range reasonCatalog {
		if e.typ == "" || e.actor == "" || e.ownerAction == "" {
			t.Errorf("reasonCatalog entry %q missing type, actor, or ownerAction", e.id)
		}
		if e.needsOwner {
			allowed := e.typ == ProblemDecision || e.id == "login"
			if !allowed {
				t.Errorf("reasonCatalog entry %q (type=%s) must not ask owner to act", e.id, e.typ)
			}
		}
	}
	for _, fk := range []string{"quota", "login", "unavailable", "unknown_model"} {
		info := classifyProblem("", fk, "openai-codex", false)
		if info.Type != ProblemProvider {
			t.Errorf("failureKind %q got type %q, want provider", fk, info.Type)
		}
		if info.NeedsOwner != (fk == "login") {
			t.Errorf("failureKind %q NeedsOwner=%v, want %v", fk, info.NeedsOwner, fk == "login")
		}
	}
	if info := classifyProblem("something completely novel", "", "", false); info.Type != ProblemUnknown {
		t.Errorf("expected unknown for unmapped reason, got %q", info.Type)
	}
}

func TestUntrustedTextAndSuspectedTypeCannotChooseProblemType(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.worker.hold = true
	f.until(t, func() bool { return len(f.worker.req) == 1 })
	id := f.worker.req[0].ID
	out := f.worker.results[id]
	out.State = "succeeded"
	out.Summary = `{"role":"engineer","summary":"quota exceeded out of memory","tests_run":[],"risks":[],"blocked":true,"blocked_reason":"out of memory, infraestrutura caiu, login expired"}`
	f.worker.results[id] = out
	f.until(t, f.blocked)

	f.s.mu.Lock()
	r := f.s.state.data.Items[key(testRepo, 12)]
	r.Runs[len(r.Runs)-1].SuspectedType = "infrastructure"
	f.s.mu.Unlock()
	f.s.Tick(context.Background())

	item := f.s.view.Items[0]
	if item.Problem == nil {
		t.Fatal("expected item.Problem to be populated")
	}
	if item.Problem.Type != ProblemDecision {
		t.Fatalf("untrusted text/opinion chose type %q, want decision", item.Problem.Type)
	}
	if item.Problem.SuspectedType != "infrastructure" {
		t.Fatalf("expected agent opinion to be preserved separately, got %q", item.Problem.SuspectedType)
	}
	if !item.Problem.NeedsOwner {
		t.Fatalf("expected engineer_blocked decision to need owner")
	}
}

func TestInfrastructureStopDoesNotConsumeAttempts(t *testing.T) {
	f := newFixture(t)
	f.worker.exit = 4
	ready(f, "bug", testOwner)
	f.until(t, f.blocked)

	f.s.mu.Lock()
	r := f.s.state.data.Items[key(testRepo, 12)]
	infraStops := r.InfraStops
	last := r.Runs[len(r.Runs)-1]
	f.s.mu.Unlock()

	if last.ProblemType != ProblemInfrastructure {
		t.Fatalf("exit 4 run ProblemType=%q, want infrastructure", last.ProblemType)
	}
	if infraStops != 1 {
		t.Fatalf("expected InfraStops=1, got %d", infraStops)
	}
}

func TestInfraAutoContinueRespectsHealthCooldownLimitAndVerifiability(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.worker.hold = true
	f.until(t, func() bool { return len(f.worker.req) == 1 })

	// Set interrupted block with a finished timestamp older than cooldown.
	old := utcNow().Add(-2 * time.Minute)
	f.s.mu.Lock()
	r := f.s.state.data.Items[key(testRepo, 12)]
	r.Active = nil
	r.BlockedReason = reasonInterrupted
	r.BlockPending = false
	r.Runs[len(r.Runs)-1].State = "failed"
	r.Runs[len(r.Runs)-1].FinishedAt = &old
	r.Runs[len(r.Runs)-1].Error = ptr(reasonInterrupted)
	f.f.addLabel(12, "blocked", testBot)
	_ = f.s.save()
	f.s.mu.Unlock()

	// 1. Runner unhealthy -> must stay blocked.
	c, err := f.s.readCard(context.Background(), testRepo, 12)
	if err != nil {
		t.Fatal(err)
	}
	f.s.mu.Lock()
	cont, err := f.s.tryAutoContinueInfraLocked(context.Background(), &c, r, false)
	f.s.mu.Unlock()
	if err != nil || cont {
		t.Fatalf("must not auto-continue when runner is unhealthy: cont=%v err=%v", cont, err)
	}

	// 2. Runner healthy -> continues (attempt 1/2).
	f.s.mu.Lock()
	cont, err = f.s.tryAutoContinueInfraLocked(context.Background(), &c, r, true)
	f.s.mu.Unlock()
	if err != nil || !cont || r.InfraAutoContinues != 1 {
		t.Fatalf("expected first auto-continue, cont=%v err=%v count=%d", cont, err, r.InfraAutoContinues)
	}

	// 3. Immediately again (within cooldown) -> must wait.
	f.f.addLabel(12, "blocked", testBot)
	f.s.mu.Lock()
	r.BlockedReason = reasonInterrupted
	c, _ = f.s.readCard(context.Background(), testRepo, 12)
	cont, err = f.s.tryAutoContinueInfraLocked(context.Background(), &c, r, true)
	f.s.mu.Unlock()
	if err != nil || cont {
		t.Fatalf("must respect cooldown before second auto-continue: cont=%v err=%v", cont, err)
	}

	// 4. After cooldown -> continues (attempt 2/2).
	f.s.mu.Lock()
	r.InfraLastContinueAt = utcNow().Add(-2 * time.Minute)
	cont, err = f.s.tryAutoContinueInfraLocked(context.Background(), &c, r, true)
	f.s.mu.Unlock()
	if err != nil || !cont || r.InfraAutoContinues != 2 {
		t.Fatalf("expected second auto-continue, cont=%v err=%v count=%d", cont, err, r.InfraAutoContinues)
	}

	// 5. Third interruption -> capped at 2, stays blocked.
	f.f.addLabel(12, "blocked", testBot)
	f.s.mu.Lock()
	r.BlockedReason = reasonInterrupted
	r.InfraLastContinueAt = utcNow().Add(-2 * time.Minute)
	c, _ = f.s.readCard(context.Background(), testRepo, 12)
	cont, err = f.s.tryAutoContinueInfraLocked(context.Background(), &c, r, true)
	f.s.mu.Unlock()
	if err != nil || cont {
		t.Fatalf("must cap auto-continue at 2: cont=%v err=%v", cont, err)
	}

	// 6. Unverifiable infra causes (memory, factory) must NOT auto-continue even when runner is healthy.
	for _, reason := range []string{reasonMemory, reasonFactory} {
		f.s.mu.Lock()
		r.InfraAutoContinues = 0
		r.BlockedReason = reason
		r.InfraLastContinueAt = time.Time{}
		cont, err = f.s.tryAutoContinueInfraLocked(context.Background(), &c, r, true)
		f.s.mu.Unlock()
		if err != nil || cont {
			t.Fatalf("unverifiable cause %q must not auto-continue: cont=%v err=%v", reason, cont, err)
		}
	}
}

func TestNotificationsGroupSameInfraAndProviderCauseAcrossTasks(t *testing.T) {
	f, _, _ := newNotifyFixture(t, nil)
	f.s.mu.Lock()
	ns := f.s.ensureNotifyStateLocked()
	ns.BaselineRepos[testRepo] = true
	now := utcNow()

	item1 := board.Item{
		Repo:          testRepo,
		Number:        12,
		Title:         "First task",
		Stage:         "in-progress",
		Blocked:       true,
		BlockedReason: ptr(reasonFactory),
		Problem:       classifyProblem(reasonFactory, "", "", false),
	}
	item2 := board.Item{
		Repo:          testRepo,
		Number:        13,
		Title:         "Second task",
		Stage:         "in-progress",
		Blocked:       true,
		BlockedReason: ptr(reasonFactory),
		Problem:       classifyProblem(reasonFactory, "", "", false),
	}
	q1 := f.s.emitItemTransitionLocked(item1, notifiedItem{}, true, snapshotNotifiedItem(item1, false), nil, now)
	q2 := f.s.emitItemTransitionLocked(item2, notifiedItem{}, true, snapshotNotifiedItem(item2, false), nil, now.Add(time.Minute))
	f.s.mu.Unlock()

	if !q1 {
		t.Fatal("expected first infrastructure alert to be queued")
	}
	if q2 {
		t.Fatal("expected second task with same infrastructure cause to be grouped/suppressed")
	}
	q := drainedQueue(f.s)
	if len(q) != 1 {
		t.Fatalf("expected 1 grouped message in queue, got %d", len(q))
	}
	if !strings.Contains(q[0].Text, "Infraestrutura") || !strings.Contains(q[0].Text, "Housekeeper") || !strings.Contains(q[0].Text, "Nenhuma ação necessária") {
		t.Fatalf("unexpected grouped message text: %s", q[0].Text)
	}

	// Same provider quota cause is grouped too, and cleared on provider recovery.
	f.s.mu.Lock()
	pItem1 := board.Item{
		Repo:    testRepo,
		Number:  20,
		Title:   "Quota 1",
		Stage:   "in-progress",
		Blocked: true,
		Run:     &board.Run{ID: "r20", State: "failed", Provider: "openai-codex", FailureKind: "quota"},
		Problem: classifyProblem("", "quota", "openai-codex", false),
	}
	pItem2 := board.Item{
		Repo:    testRepo,
		Number:  21,
		Title:   "Quota 2",
		Stage:   "in-progress",
		Blocked: true,
		Run:     &board.Run{ID: "r21", State: "failed", Provider: "openai-codex", FailureKind: "quota"},
		Problem: classifyProblem("", "quota", "openai-codex", false),
	}
	qp1 := f.s.emitItemTransitionLocked(pItem1, notifiedItem{}, true, snapshotNotifiedItem(pItem1, false), nil, now)
	qp2 := f.s.emitItemTransitionLocked(pItem2, notifiedItem{}, true, snapshotNotifiedItem(pItem2, false), nil, now.Add(time.Minute))
	f.s.recordProviderRecoveredLocked("openai-codex")
	qp3 := f.s.emitItemTransitionLocked(pItem2, notifiedItem{}, true, snapshotNotifiedItem(pItem2, false), nil, now.Add(2*time.Minute))
	f.s.mu.Unlock()

	if !qp1 || qp2 || !qp3 {
		t.Fatalf("unexpected provider grouping behavior: qp1=%v qp2=%v qp3=%v", qp1, qp2, qp3)
	}
}
