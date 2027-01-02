package dispatch

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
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
				if _, mapped := problemReasonID(val, "", "", false); !mapped {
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
		if _, mapped := problemReasonID(val, "", "", false); !mapped {
			t.Errorf("reason constant %s (%q) has no explicit entry in reasonCatalog", name, val)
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

func TestStoppedCardsTellTheTruthAboutWhoActsToday(t *testing.T) {
	for _, e := range reasonCatalog {
		if e.typ == "" || e.actor == "" || e.ownerAction == "" {
			t.Errorf("reasonCatalog entry %q missing type, actor, or ownerAction", e.id)
		}
		if e.id == "ended_by_owner" || e.id == "returned_by_owner" || e.id == "merged_during_review" {
			if e.needsOwner {
				t.Errorf("non-actionable entry %q should not need owner", e.id)
			}
			continue
		}
		// Without an active automatic continuation or format correction, every stopped card asks the owner to act TODAY.
		if !e.needsOwner {
			t.Errorf("reasonCatalog entry %q must have needsOwner=true until automatic repair/switching exists", e.id)
		}
		if strings.Contains(e.ownerAction, "Housekeeper verifica") || strings.Contains(e.ownerAction, "Nenhuma ação obrigatória agora") {
			t.Errorf("reasonCatalog entry %q gives false passive reassurance: %q", e.id, e.ownerAction)
		}
	}

	// Only interrupted with continuations left, and format correction in progress, report needs_owner=false.
	pAuto := classifyProblemWithState(reasonInterrupted, "", "", false, problemState{autoContinuePending: true})
	if pAuto.NeedsOwner || pAuto.Actor != "Factory" {
		t.Fatalf("interrupted with auto-continue pending should be Factory/needs_owner=false, got %+v", pAuto)
	}
	pExhausted := classifyProblemWithState(reasonInterrupted, "", "", false, problemState{autoContinuePending: false})
	if !pExhausted.NeedsOwner || !strings.Contains(pExhausted.OwnerAction, "Tentar novamente") {
		t.Fatalf("interrupted after 2 continuations must ask owner with Tentar novamente, got %+v", pExhausted)
	}
	pFormat := classifyProblemWithState("A resposta foi recusada: violou o contrato.", "", "", true, problemState{formatCorrectionPending: true})
	if pFormat.NeedsOwner || pFormat.Actor != "Factory" {
		t.Fatalf("active format correction should be Factory/needs_owner=false, got %+v", pFormat)
	}
	pFormatDone := classifyProblemWithState("A resposta foi recusada: violou o contrato.", "", "", true, problemState{formatCorrectionPending: false})
	if !pFormatDone.NeedsOwner {
		t.Fatalf("rejected format without correction pending must ask owner, got %+v", pFormatDone)
	}
	for _, fk := range []string{"quota", "login", "unavailable", "unknown_model"} {
		info := classifyProblem("", fk, "openai-codex", false)
		if info.Type != ProblemProvider || !info.NeedsOwner {
			t.Errorf("failureKind %q got type=%q needsOwner=%v, want provider/true", fk, info.Type, info.NeedsOwner)
		}
	}
	// Unproven Hermes exits must be unknown and count attempts as before.
	for _, reason := range []string{reasonRun, "O Hermes não concluiu a execução com Codex.", reasonUnconfirmedResult} {
		info := classifyProblem(reason, "", "", false)
		if info.Type != ProblemUnknown {
			t.Errorf("unproven reason %q got type %q, want unknown", reason, info.Type)
		}
	}
}

func TestUntrustedTextCannotChooseProblemType(t *testing.T) {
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

	f.s.Tick(context.Background())

	item := f.s.view.Items[0]
	if item.Problem == nil {
		t.Fatal("expected item.Problem to be populated")
	}
	if item.Problem.Type != ProblemDecision {
		t.Fatalf("untrusted text chose type %q, want decision", item.Problem.Type)
	}
	if !item.Problem.NeedsOwner || !strings.Contains(item.Problem.OwnerAction, "Responder e continuar") {
		t.Fatalf("expected engineer_blocked decision to ask owner to answer, got %+v", item.Problem)
	}
}

func TestInfrastructureAndUnknownAttemptCounting(t *testing.T) {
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

	// Unproven Hermes exit (exit 1) is unknown and DOES consume an attempt.
	f2 := newFixture(t)
	f2.worker.exit = 1
	ready(f2, "bug", testOwner)
	f2.until(t, f2.blocked)
	f2.s.mu.Lock()
	r2 := f2.s.state.data.Items[key(testRepo, 12)]
	infraStops2 := r2.InfraStops
	last2 := r2.Runs[len(r2.Runs)-1]
	f2.s.mu.Unlock()
	if last2.ProblemType != ProblemUnknown {
		t.Fatalf("exit 1 run ProblemType=%q, want unknown", last2.ProblemType)
	}
	if infraStops2 != 0 {
		t.Fatalf("unknown Hermes exit must still count as attempt, got InfraStops=%d", infraStops2)
	}
}

func TestInfraAutoContinueRespectsHealthCooldownLimitAndVerifiability(t *testing.T) {
	f := newFixture(t)
	ready(f, "bug", testOwner)
	f.worker.hold = true
	f.until(t, func() bool { return len(f.worker.req) == 1 })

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

	f.s.mu.Lock()
	cont, err = f.s.tryAutoContinueInfraLocked(context.Background(), &c, r, true)
	f.s.mu.Unlock()
	if err != nil || !cont || r.InfraAutoContinues != 1 {
		t.Fatalf("expected first auto-continue, cont=%v err=%v count=%d", cont, err, r.InfraAutoContinues)
	}

	f.f.addLabel(12, "blocked", testBot)
	f.s.mu.Lock()
	r.BlockedReason = reasonInterrupted
	c, _ = f.s.readCard(context.Background(), testRepo, 12)
	cont, err = f.s.tryAutoContinueInfraLocked(context.Background(), &c, r, true)
	f.s.mu.Unlock()
	if err != nil || cont {
		t.Fatalf("must respect cooldown before second auto-continue: cont=%v err=%v", cont, err)
	}

	f.s.mu.Lock()
	r.InfraLastContinueAt = utcNow().Add(-2 * time.Minute)
	cont, err = f.s.tryAutoContinueInfraLocked(context.Background(), &c, r, true)
	f.s.mu.Unlock()
	if err != nil || !cont || r.InfraAutoContinues != 2 {
		t.Fatalf("expected second auto-continue, cont=%v err=%v count=%d", cont, err, r.InfraAutoContinues)
	}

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

	// Without a way to give the sandbox more memory, the same run would fail the same way.
	for _, reason := range []string{reasonMemory} {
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

func TestNotificationsGroupSameCauseAndFlushSummaryAcrossRestart(t *testing.T) {
	f, _, _ := newNotifyFixture(t, nil)
	f.s.mu.Lock()
	ns := f.s.ensureNotifyStateLocked()
	ns.BaselineRepos[testRepo] = true
	now := utcNow()

	// Group 12 tasks under the same infra:factory cause; only 1 immediate alert.
	for i := 1; i <= 12; i++ {
		item := board.Item{
			Repo:          testRepo,
			Number:        i,
			Title:         fmt.Sprintf("Task %d", i),
			Stage:         "in-progress",
			Blocked:       true,
			BlockedReason: ptr(reasonFactory),
			Problem:       classifyProblem(reasonFactory, "", "", false),
		}
		q := f.s.emitItemTransitionLocked(item, notifiedItem{}, true, snapshotNotifiedItem(item, false), nil, now.Add(time.Duration(i)*time.Second))
		if i == 1 && !q {
			t.Fatal("expected first infrastructure alert to be queued")
		}
		if i > 1 && q {
			t.Fatalf("expected task %d with same infrastructure cause to be grouped", i)
		}
	}
	if err := f.s.save(); err != nil {
		t.Fatal(err)
	}
	f.s.mu.Unlock()

	q := drainedQueue(f.s)
	if len(q) != 1 {
		t.Fatalf("expected 1 immediate message in queue, got %d", len(q))
	}
	if !strings.Contains(q[0].Text, "Infraestrutura") || !strings.Contains(q[0].Text, "Operador / Dono") || !strings.Contains(q[0].Text, "Tentar novamente") {
		t.Fatalf("notification text must match honest actor and action: %s", q[0].Text)
	}

	// Simulate dispatcher restart: group state must survive and flush summary after window expires.
	_ = f.s.Close()
	cfg := f.s.cfg
	f.start(t)
	f.s.cfg.NotifyURL = cfg.NotifyURL
	f.s.cfg.NotifyKey = cfg.NotifyKey

	f.s.mu.Lock()
	dirty, queued := f.s.flushExpiredCauseGroupsLocked(now.Add(notifyCauseGroupWindow + time.Minute))
	f.s.mu.Unlock()
	if !dirty || !queued {
		t.Fatalf("expected expired group summary to flush after restart: dirty=%v queued=%v", dirty, queued)
	}
	q = drainedQueue(f.s)
	if len(q) != 2 {
		t.Fatalf("expected initial alert + summary message, got %d", len(q))
	}
	summary := q[1].Text
	if !strings.Contains(summary, "12 tasks") || !strings.Contains(summary, "e mais 2") || !strings.Contains(summary, "Infraestrutura") || strings.Contains(summary, "infra:") {
		t.Fatalf("unexpected grouped summary message: %s", summary)
	}

	// Provider quota grouping flushes summary when provider recovers.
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

// A blocked card can go back to Refinamento only for the reasons that moves
// accepts: the owner must never be told to use an action that is not there.
func TestOwnerActionsOfferOnlyAvailableMoves(t *testing.T) {
	for _, e := range reasonCatalog {
		if !strings.Contains(e.ownerAction, "Refinamento") {
			continue
		}
		c := card{valid: true, issue: issue{State: "open"}, item: board.Item{Blocked: true, Stage: "in-progress"}}
		if got := moves(c, &record{BlockedReason: e.exact}); !slices.Contains(got, "refining") {
			t.Errorf("%s tells the owner to move to Refinamento, but the moves are %v", e.id, got)
		}
	}
}
