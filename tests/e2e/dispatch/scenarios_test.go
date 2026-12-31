//go:build e2e

package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	featureTitle     = "Export the statement as CSV"
	bugTitle         = "Wrong total on the receipt"
	blockedWorkTitle = "Blocked work awaiting owner decision"
	memoryTitle      = "Build that runs out of memory once"
	memoryFailTitle  = "Build that always runs out of memory"
	factoryError     = "A execução falhou na infraestrutura da factory ou foi recusada pelo launcher."
)

const fallbackReviewModel = "xiaomi/mimo-v2.6-pro"

func modelRequests(role, title string) []generation {
	llm.mu.Lock()
	defer llm.mu.Unlock()
	return append([]generation(nil), llm.generations[role+":"+title]...)
}

// profileText keeps each role's test profile with and without its fallback
// providers, as the harness wrote it.
var profileText = map[string][2]string{}

// setFallbacks selects whether a role's next run has fallback providers. Hermes
// mounts the same profiles read-only and reads them when the run starts.
func setFallbacks(t *testing.T, role string, on bool) {
	t.Helper()
	texts, known := profileText[role]
	if !known {
		raw, err := os.ReadFile(filepath.Join(env("E2E_PROFILES", "/e2e/profiles"), role, "config.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(raw), "\n")
		start := slices.Index(lines, "fallback_providers:")
		if start < 0 {
			t.Fatalf("the %s profile has no fallback_providers block", role)
		}
		end := start + 1
		for end < len(lines) && (strings.HasPrefix(lines[end], "- ") || strings.HasPrefix(lines[end], "  ")) {
			end++
		}
		texts = [2]string{string(raw), strings.Join(append(lines[:start:start], lines[end:]...), "\n")}
		profileText[role] = texts
	}
	text := texts[1]
	if on {
		text = texts[0]
	}
	path := filepath.Join(env("E2E_PROFILES", "/e2e/profiles"), role, "config.yaml")
	if err := os.WriteFile(path+".tmp", []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		t.Fatal(err)
	}
}

// resetCredentialPool removes the credential pool of the fixture's Hermes root.
// Hermes records a key that answered 401 as exhausted in the root home's
// auth.json, shared by every later run: the next run of that provider no longer
// reaches the fake. The fixture keeps no login, so the file holds only that state.
func resetCredentialPool(t *testing.T) {
	t.Helper()
	dockerExec(t, hermesC, "rm", "-f", "/var/lib/aitown/hermes-home/auth.json")
}

// credentialPoolReset undoes the pool state a scenario leaves behind, even when it fails.
func credentialPoolReset(t *testing.T) {
	t.Cleanup(func() { resetCredentialPool(t) })
}

func browserAction(t *testing.T, action string, number int) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "/e2e/dashboard.mjs", action, strconv.Itoa(number))
	out, err := cmd.Output()
	if err != nil {
		var stderr string
		if exit, ok := err.(*exec.ExitError); ok {
			stderr = string(exit.Stderr)
		}
		t.Fatalf("browser %s: %v: %s %s", action, err, out, stderr)
	}
	return strings.TrimSpace(string(out))
}

func awaitItem(t *testing.T, n int, what string, accept func(map[string]any) bool) map[string]any {
	t.Helper()
	var last map[string]any
	deadline := time.Now().Add(6 * time.Minute)
	for time.Now().Before(deadline) {
		last = api.item(t, n)
		if accept(last) {
			return last
		}
		if last["blocked"] == true && (runState(last) == "failed" || runState(last) == "stopped") {
			t.Fatalf("issue %d ended while waiting for %s: %v", n, what, last)
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatalf("issue %d timed out waiting for %s: %v", n, what, last)
	return nil
}

func runID(item map[string]any) string {
	run, _ := item["run"].(map[string]any)
	return str(run, "id")
}

func prView(item map[string]any) map[string]any {
	value, _ := item["pr"].(map[string]any)
	return value
}

func prNumber(item map[string]any) int {
	value, _ := prView(item)["number"].(float64)
	return int(value)
}

func confirmSpec(t *testing.T, n int, oldVersion string) {
	t.Helper()
	item := awaitItem(t, n, "published specification and owner approval", func(item map[string]any) bool {
		return runRole(item) == "lead" && runState(item) == "succeeded" && str(item, "owner_action") == "approve_spec"
	})
	if str(item, "stage") != "refining" || item["needs_owner"] != true || prNumber(item) != 0 {
		t.Fatalf("expected the issue to wait for the owner: %v", item)
	}
	conflict := api.json(t, "POST", api.itemPath(n)+"/move", map[string]string{
		"from": "refining", "to": "ready", "content_version": oldVersion,
	}, 409)
	refreshed, _ := conflict["item"].(map[string]any)
	detail := api.detail(t, n)
	if oldVersion == "" || str(refreshed, "stage") != "refining" || str(refreshed, "content_version") == oldVersion ||
		str(refreshed, "content_version") != str(detail, "content_version") ||
		!strings.Contains(str(conflict, "error"), "Leia a versão atual") {
		t.Fatalf("the rejected approval did not refresh the item: %v", conflict)
	}
	if !llm.saw("lead", str(detail, "title"), "E2E_LEAD_READONLY") {
		t.Fatal("the Lead did not read the repository in a read-only workspace")
	}
	body := str(detail, "body_markdown")
	for _, expected := range []string{"## Specification", "Deliver the change.", "## Acceptance criteria", "The repository test passes"} {
		if !strings.Contains(body, expected) {
			t.Fatalf("published spec is missing %q: %s", expected, body)
		}
	}
}

func checkReview(t *testing.T, n int, title string) {
	t.Helper()
	item := awaitItem(t, n, "passing checks and independent review", func(item map[string]any) bool {
		pr := prView(item)
		return str(pr, "checks") == "passing" && str(pr, "review") == "approved" &&
			str(item, "stage") == "pull-request" &&
			runRole(item) == "reviewer" && runState(item) == "succeeded"
	})
	run := item["run"].(map[string]any)
	if str(run, "provider") != "zai" || !llm.saw("reviewer", title, "E2E_REVIEWER_READONLY") {
		t.Fatalf("missing evidence of independent review on a read-only workspace: %v", run)
	}
	gh.mu.Lock()
	p := gh.pull(prNumber(item))
	draft := p != nil && p.Draft
	gh.mu.Unlock()
	if p == nil || draft {
		t.Fatalf("expected pull request to leave draft after approval: %+v", p)
	}
}

// runHistory reads a run's steps from the API and checks that no secret is in them.
func runHistory(t *testing.T, n int, id string) []any {
	t.Helper()
	trace := api.json(t, "GET", api.itemPath(n)+"/runs/"+id, nil, 200)
	raw, _ := json.Marshal(trace)
	if strings.Contains(string(raw), tracedSecret) {
		t.Fatalf("the run history holds a secret: %s", raw)
	}
	steps, _ := trace["steps"].([]any)
	if trace["available"] != true || len(steps) == 0 {
		t.Fatalf("the run has no history: %s", raw)
	}
	return steps
}

func findStep(steps []any, kind, title string) map[string]any {
	for _, value := range steps {
		if step, ok := value.(map[string]any); ok && str(step, "kind") == kind && strings.HasPrefix(str(step, "title"), title) {
			return step
		}
	}
	return nil
}

// assertProviderSwitch checks that the history says which provider was left and why.
func assertProviderSwitch(t *testing.T, n int, id, from, to string) {
	t.Helper()
	steps := runHistory(t, n, id)
	step := findStep(steps, "provider_switch", "Troca de provedor")
	text := fmt.Sprint(step)
	if step == nil || !strings.Contains(text, from) || !strings.Contains(text, to) || str(step, "output") == "" {
		raw, _ := json.MarshalIndent(steps, "", " ")
		t.Errorf("the history does not explain the switch from %s to %s: %s", from, to, raw)
	}
}

func assertNoPublication(t *testing.T, n, before int) {
	t.Helper()
	if prNumber(api.item(t, n)) != 0 || pullCount() != before {
		t.Fatalf("issue %d unexpectedly published a PR", n)
	}
	if out, err := git(gh.gitPath(), "branch", "--list", "factory/"+strconv.Itoa(n)); err != nil || out != "" {
		t.Fatalf("issue %d unexpectedly published a branch: %v %s", n, err, out)
	}
}

func TestDispatchFlow(t *testing.T) {
	t.Run("feature", func(t *testing.T) {
		n, err := strconv.Atoi(browserAction(t, "create", 0))
		if err != nil || n < 1 {
			t.Fatalf("browser did not create an issue: %d %v", n, err)
		}
		oldVersion := str(api.detail(t, n), "content_version")
		api.move(t, n, "backlog", "refining")
		confirmSpec(t, n, oldVersion)
		browserAction(t, "approve", n)
		item := awaitItem(t, n, "engineer PR", func(item map[string]any) bool {
			return prNumber(item) != 0 && str(item, "stage") == "review"
		})
		branch := "factory/" + strconv.Itoa(n)
		if got := branchFile(t, branch, "src/app.txt"); got != "hello\n" {
			t.Fatalf("unexpected pushed file: %q", got)
		}
		if !llm.saw("engineer", featureTitle, "E2E_TEST_PASSED") || pullCount() != 1 {
			t.Fatal("expected the repository test to pass in the engineer sandbox and exactly one PR")
		}
		if pr := prView(item); str(pr, "checks") != "pending" || str(pr, "review") != "pending" {
			t.Fatalf("review advanced before any green check: %v", pr)
		}
		gh.mu.Lock()
		openedDraft := gh.pull(prNumber(item)) != nil && gh.pull(prNumber(item)).Draft
		gh.mu.Unlock()
		if !openedDraft {
			t.Fatalf("expected engineer PR to open as draft: %v", item)
		}
		head := branchHead(t, branch)
		gh.setCheck(head, "build", "github-actions", "completed", "success")
		checkReview(t, n, featureTitle)
		if err := gh.merge(prNumber(item), head); err != nil {
			t.Fatal(err)
		}
		awaitItem(t, n, "Homologação", func(item map[string]any) bool { return str(item, "stage") == "staging" })
		assertClean(t)
	})

	t.Run("bug and restart recovery", func(t *testing.T) {
		n := api.create(t, "bug", bugTitle, "The receipt total is off by one cent.")
		if item := api.item(t, n); item["needs_owner"] != false || item["owner_action"] != nil {
			t.Fatalf("ordinary bugs must not require approval: %v", item)
		}
		api.move(t, n, "backlog", "ready")
		item := awaitItem(t, n, "ordinary bug PR", func(item map[string]any) bool {
			return prNumber(item) != 0 && str(item, "stage") == "review"
		})
		history, _ := api.detail(t, n)["runs"].([]any)
		if len(history) != 1 || runRole(item) != "engineer" || runState(item) != "succeeded" ||
			!llm.saw("engineer", bugTitle, "E2E_TEST_PASSED") {
			t.Fatalf("ordinary bug must go directly to Engineer without a specification: %v", history)
		}

		number := prNumber(item)
		head := branchHead(t, "factory/"+strconv.Itoa(n))
		before := pullCount()
		gh.mu.Lock()
		posts := gh.requests["POST /repos/"+repo+"/pulls"]
		gh.mu.Unlock()
		for index, mode := range []string{"watchdog restart", "SIGKILL"} {
			t.Run(mode, func(t *testing.T) {
				held := holdModel("reviewer", bugTitle)
				defer func() {
					// A held run keeps the only slot, and every later scenario would fail with it.
					if t.Failed() {
						holdModel("", "")
					}
				}()
				if index == 0 {
					gh.setCheck(head, "build", "github-actions", "completed", "success")
				}
				active := awaitHeld(t, n, "reviewer", held)
				oldPID := docker(t, "inspect", "-f", "{{.State.Pid}}", hermesC)
				docker(t, "container", "restart", "--time", "10", "--", dispatchC)
				if err := api.waitReady(2 * time.Minute); err != nil {
					t.Fatal(err)
				}
				resumed := awaitItem(t, n, "same running review after dispatcher restart", func(item map[string]any) bool {
					return runState(item) == "running"
				})
				if runID(resumed) != active || prNumber(resumed) != number {
					t.Fatalf("dispatcher restarted with a different run or PR: %v", resumed)
				}
				if mode == "watchdog restart" {
					docker(t, "container", "restart", "--time", "10", "--", hermesC)
				} else {
					docker(t, "container", "kill", "--signal", "KILL", "--", hermesC)
					if code := docker(t, "inspect", "-f", "{{.State.ExitCode}}", hermesC); code != "137" {
						t.Fatalf("SIGKILL gave exit code %q", code)
					}
					docker(t, "container", "start", hermesC)
				}
				if pid := docker(t, "inspect", "-f", "{{.State.Pid}}", hermesC); pid == oldPID || pid == "0" {
					t.Fatalf("Hermes did not get a new PID: %s -> %s", oldPID, pid)
				}
				failed := awaitItem(t, n, "interrupted review receipt", func(item map[string]any) bool {
					return runState(item) == "failed" && item["blocked"] == true
				})
				run, _ := failed["run"].(map[string]any)
				if runID(failed) != active || str(failed, "stage") != "review" || str(failed, "title") != bugTitle ||
					failed["removed"] != false || prNumber(failed) != number || str(failed, "blocked_reason") != factoryError ||
					str(run, "error") != factoryError {
					t.Fatalf("interrupted item was lost, changed, or lacks the infrastructure diagnostic: %v", failed)
				}
				assertClean(t)
				awaitHermesHealth(t)
				if mode == "SIGKILL" {
					holdModel("", "")
				}
				api.json(t, "POST", api.itemPath(n)+"/retry", map[string]any{}, 202)
			})
			if t.Failed() {
				t.FailNow()
			}
		}
		checkReview(t, n, bugTitle)
		gh.mu.Lock()
		after := gh.requests["POST /repos/"+repo+"/pulls"]
		gh.mu.Unlock()
		if pullCount() != before || after != posts || prNumber(api.item(t, n)) != number ||
			branchHead(t, "factory/"+strconv.Itoa(n)) != head {
			t.Fatalf("recovery republished the pull request or changed its head: %d -> %d creation requests", posts, after)
		}
		assertClean(t)
	})

	t.Run("sandbox out of memory is recovered and the run continues", func(t *testing.T) {
		n := api.create(t, "bug", memoryTitle, "The build uses more memory than the sandbox has.")
		api.move(t, n, "backlog", "ready")
		item := awaitItem(t, n, "engineer PR after the sandbox was recreated", func(item map[string]any) bool {
			return prNumber(item) != 0 && str(item, "stage") == "review"
		})
		if got := branchFile(t, "factory/"+strconv.Itoa(n), "src/memory.txt"); got != "hello\n" {
			t.Fatalf("the work done before the sandbox was killed must survive: %q", got)
		}
		steps := runHistory(t, n, runID(item))
		step := findStep(steps, "sandbox", "Ambiente de trabalho sem memória")
		if step == nil || str(step, "status") != "failed" || !strings.Contains(str(step, "output"), "limite de 4 GB") ||
			!strings.Contains(str(step, "output"), "tentativa 1 de 2") {
			raw, _ := json.MarshalIndent(steps, "", " ")
			t.Fatalf("the run history must show the sandbox that ran out of memory and was recreated: %s", raw)
		}
		assertClean(t)
	})

	t.Run("repeated memory failures stop the run with a memory reason", func(t *testing.T) {
		before := pullCount()
		n := api.create(t, "bug", memoryFailTitle, "Every command uses more memory than the sandbox has.")
		api.move(t, n, "backlog", "ready")
		item := awaitItem(t, n, "the item blocked for memory", func(item map[string]any) bool {
			return item["blocked"] == true && runState(item) == "failed"
		})
		reason := str(item, "blocked_reason")
		if !strings.Contains(reason, "limite de memória") || !strings.Contains(reason, "menos paralelismo") {
			t.Fatalf("the blocked item must say that memory was the cause: %q", reason)
		}
		assertNoPublication(t, n, before)
		steps := runHistory(t, n, runID(item))
		var sandbox []map[string]any
		for _, value := range steps {
			if step, ok := value.(map[string]any); ok && str(step, "kind") == "sandbox" {
				sandbox = append(sandbox, step)
			}
		}
		if len(sandbox) != 3 || !strings.Contains(str(sandbox[2], "output"), "pela 3ª vez") {
			raw, _ := json.MarshalIndent(steps, "", " ")
			t.Fatalf("the history must show the two restarts and the kill that ended the run: %s", raw)
		}
		assertClean(t)
	})

	t.Run("sensitive item waits for the owner", func(t *testing.T) {
		before := pullCount()
		n := api.create(t, "bug", "Change the payment gateway", "Touches the payment path.")
		oldVersion := str(api.detail(t, n), "content_version")
		gh.mu.Lock()
		gh.addLabels(gh.issue(n), []string{"sensitive"}, owner)
		gh.mu.Unlock()
		api.move(t, n, "backlog", "refining")
		confirmSpec(t, n, oldVersion)
		// The next poll must still see the finished Lead and no Engineer.
		time.Sleep(16 * time.Second)
		item := api.item(t, n)
		if item["sensitive"] != true || str(item, "stage") != "refining" ||
			str(item, "owner_action") != "approve_spec" || runRole(item) != "lead" {
			t.Fatalf("sensitive issue advanced without the owner: %v", item)
		}
		assertNoPublication(t, n, before)
	})

	t.Run("sensitive diff blocks before publication", func(t *testing.T) {
		const title = "Adjust the charge rounding"
		before := pullCount()
		llm.setSensitive(true)
		defer llm.setSensitive(false)
		n := api.create(t, "bug", title, "Rounding in the charge path.")
		api.move(t, n, "backlog", "ready")
		item := awaitItem(t, n, "sensitive diff block", func(item map[string]any) bool {
			return item["blocked"] == true && runState(item) == "failed"
		})
		if str(item, "blocked_reason") != "O diff toca caminhos sensíveis. O dono precisa aprovar." ||
			item["sensitive"] != true || !llm.saw("engineer", title, "E2E_TEST_PASSED") {
			t.Fatalf("unexpected sensitive-diff evidence: %v", item)
		}
		assertNoPublication(t, n, before)
		assertClean(t)
	})

	t.Run("stop interrupts a live sandbox", func(t *testing.T) {
		const title = "Slow report"
		before := pullCount()
		held := holdModel("engineer", title)
		defer holdModel("", "")
		n := api.create(t, "bug", title, "A run that will be stopped.")
		api.move(t, n, "backlog", "ready")
		active := awaitHeld(t, n, "engineer", held)
		api.json(t, "POST", api.itemPath(n)+"/stop", map[string]any{}, 202)
		item := awaitItem(t, n, "stopped run", func(item map[string]any) bool { return runState(item) == "stopped" })
		run, _ := item["run"].(map[string]any)
		if runID(item) != active || str(run, "error") != "A execução foi parada." {
			t.Fatalf("the live execution did not stop with the expected reason: %v", item)
		}
		assertNoPublication(t, n, before)
		assertClean(t)
	})

	t.Run("provider failures show actionable reasons", func(t *testing.T) {
		// With a fallback configured the run would continue on the next provider;
		// a failure only reaches the owner once the chain is exhausted.
		setFallbacks(t, "engineer", false)
		defer setFallbacks(t, "engineer", true)
		for _, scenario := range providerFailures {
			t.Run(scenario.kind, func(t *testing.T) {
				credentialPoolReset(t)
				before := pullCount()
				n := api.create(t, "bug", scenario.title, "Exercise a synthetic provider failure.")
				api.move(t, n, "backlog", "ready")
				item := awaitItem(t, n, "provider failure", func(item map[string]any) bool {
					return runState(item) == "failed" && item["blocked"] == true
				})
				run, _ := item["run"].(map[string]any)
				requests := modelRequests("engineer", scenario.title)
				reason := str(item, "blocked_reason")
				if len(requests) == 0 || requests[0] != (generation{"anthropic", scenario.status}) ||
					str(run, "failure_kind") != scenario.kind || str(run, "provider") != "anthropic" ||
					str(run, "error") != reason || !strings.Contains(reason, "Claude") || !strings.Contains(reason, scenario.action) ||
					strings.Contains(reason, "e2e-private-provider-text") {
					t.Fatalf("expected a classified provider failure: requests=%v item=%v", requests, item)
				}
				if scenario.kind == "quota" {
					reset, err := time.Parse(time.RFC3339, str(run, "retry_at"))
					if err != nil || time.Until(reset) <= 0 || time.Until(reset) > 3*time.Minute || !strings.Contains(reason, "UTC") {
						t.Fatalf("expected a validated quota reset: %v (%v)", run, err)
					}
				}
				assertNoPublication(t, n, before)
				assertClean(t)
			})
		}
	})

	t.Run("answer outside the contract is corrected once", func(t *testing.T) {
		for _, scenario := range []struct{ role, title, kind, to, field string }{
			{"lead", leadFormatTitle, "feature", "refining", "acceptance_criteria[0]"},
			{"engineer", engineerFormatTitle, "bug", "ready", "blocked"},
		} {
			t.Run(scenario.role, func(t *testing.T) {
				before := pullCount()
				n := api.create(t, scenario.kind, scenario.title, "Complete the work after a malformed answer.")
				api.move(t, n, "backlog", scenario.to)
				awaitItem(t, n, "corrected answer", func(item map[string]any) bool {
					return runRole(item) == scenario.role && runState(item) == "succeeded" &&
						(scenario.role == "lead" || prNumber(item) != 0)
				})
				runs, _ := api.detail(t, n)["runs"].([]any)
				if len(runs) != 2 {
					t.Fatalf("expected the rejected run and one correction: %v", runs)
				}
				rejected, _ := runs[0].(map[string]any)
				corrected, _ := runs[1].(map[string]any)
				if str(rejected, "state") != "failed" {
					rejected, corrected = corrected, rejected
				}
				if str(rejected, "state") != "failed" || !strings.Contains(fmt.Sprint(rejected["problems"]), scenario.field) {
					t.Fatalf("the rejected run does not name the field: %v", rejected)
				}
				history := runHistory(t, n, str(rejected, "id"))
				if step := findStep(history, "error", ""); !strings.Contains(str(step, "output"), scenario.field) {
					t.Fatalf("the history does not explain the rejection: %v", history)
				}
				if findStep(history, "command", "") == nil && findStep(history, "tool", "") == nil {
					t.Fatalf("the history has no command: %v", history)
				}
				if findStep(runHistory(t, n, str(corrected, "id")), "phase", "Correção automática") == nil {
					t.Fatal("the history does not mark the automatic correction")
				}
				if scenario.role == "lead" {
					assertNoPublication(t, n, before)
				} else if got := branchFile(t, "factory/"+strconv.Itoa(n), "src/format.txt"); got != "hello\n" ||
					pullCount() != before+1 || !llm.saw("engineer", scenario.title, "E2E_ENGINEER_KEPT") {
					t.Fatalf("the correction lost the engineer's work: %q", got)
				}
				assertClean(t)
			})
		}
	})

	t.Run("model chosen in the dashboard", func(t *testing.T) {
		const path = "/api/v1/models/engineer"
		chosen := []map[string]string{{"provider": "minimax", "model": "MiniMax-M4"}}
		api.json(t, "PUT", path, map[string]any{"version": 0, "models": []map[string]string{{"provider": "zai", "model": "glm-5.4"}}}, 400)
		api.json(t, "PUT", path, map[string]any{"version": 0, "models": chosen}, 200)
		api.json(t, "PUT", path, map[string]any{"version": 0, "models": chosen}, 409)
		t.Cleanup(func() { api.json(t, "DELETE", path, map[string]any{"version": 1}, 200) })
		n := api.create(t, "bug", chosenModelTitle, "Complete the work on the chosen model.")
		api.move(t, n, "backlog", "ready")
		item := awaitItem(t, n, "run on the chosen model", func(item map[string]any) bool {
			return runRole(item) == "engineer" && runState(item) == "succeeded" && prNumber(item) != 0
		})
		run, _ := item["run"].(map[string]any)
		requests := modelRequests("engineer", chosenModelTitle)
		if len(requests) == 0 || slices.ContainsFunc(requests, func(g generation) bool { return g != (generation{"minimax", 200}) }) ||
			str(run, "provider") != "minimax" || str(run, "model") != "MiniMax-M4" {
			t.Fatalf("the run did not use the chosen model alone: requests=%v run=%v", requests, run)
		}
		assertClean(t)
	})

	t.Run("reviewer provider fallback", func(t *testing.T) {
		for _, scenario := range []struct {
			title  string
			status int
		}{
			{"Review with primary quota exhausted", 429},
			{"Review with expired primary login", 401},
		} {
			t.Run(strconv.Itoa(scenario.status), func(t *testing.T) {
				credentialPoolReset(t)
				n := api.create(t, "bug", scenario.title, "Review a file after the primary provider refuses the request.")
				api.move(t, n, "backlog", "ready")
				item := awaitItem(t, n, "engineer PR for fallback review", func(item map[string]any) bool {
					return prNumber(item) != 0 && str(item, "stage") == "review"
				})
				number := prNumber(item)
				head := branchHead(t, "factory/"+strconv.Itoa(n))
				gh.setCheck(head, "build", "github-actions", "completed", "success")
				reviewed := awaitItem(t, n, "review by the configured fallback provider", func(item map[string]any) bool {
					return runRole(item) == "reviewer" && runState(item) == "succeeded" &&
						str(prView(item), "review") == "approved"
				})
				run, _ := reviewed["run"].(map[string]any)
				requests := modelRequests("reviewer", scenario.title)
				if len(requests) < 3 || requests[0] != (generation{"zai", scenario.status}) ||
					requests[len(requests)-1] != (generation{"kilo", 200}) || str(run, "provider") != "kilo" ||
					str(run, "model") != fallbackReviewModel || prNumber(reviewed) != number ||
					!llm.saw("reviewer", scenario.title, "E2E_REVIEWER_READONLY") {
					t.Fatalf("expected a successful native fallback on the same PR: requests=%v run=%v", requests, run)
				}
				assertProviderSwitch(t, n, runID(reviewed), "zai", "kilo")
				assertClean(t)
			})
		}
	})

	t.Run("lead and engineer provider fallback", func(t *testing.T) {
		for _, scenario := range []struct {
			role   string
			title  string
			status int
		}{
			{"engineer", "Engineer with primary quota exhausted", 429},
			{"engineer", "Engineer with expired primary login", 401},
			{"lead", "Lead with primary quota exhausted", 429},
			{"lead", "Lead with expired primary login", 401},
		} {
			t.Run(scenario.role+"_"+strconv.Itoa(scenario.status), func(t *testing.T) {
				credentialPoolReset(t)
				before := pullCount()
				kind, to := "feature", "refining"
				if scenario.role == "engineer" {
					kind, to = "bug", "ready"
				}
				n := api.create(t, kind, scenario.title, "Complete the work on the fallback provider.")
				api.move(t, n, "backlog", to)
				item := awaitItem(t, n, "run completed by the fallback provider", func(item map[string]any) bool {
					return runRole(item) == scenario.role && runState(item) == "succeeded" &&
						(scenario.role == "lead" || prNumber(item) != 0)
				})
				run, _ := item["run"].(map[string]any)
				requests := modelRequests(scenario.role, scenario.title)
				if requests[0] != (generation{"anthropic", scenario.status}) ||
					requests[len(requests)-1] != (generation{"minimax", 200}) ||
					str(run, "provider") != "minimax" || str(run, "model") != "MiniMax-M4" {
					t.Fatalf("expected the run to complete on the configured fallback: requests=%v run=%v", requests, run)
				}
				assertProviderSwitch(t, n, runID(item), "anthropic", "minimax")
				if scenario.role == "lead" {
					// The chain has no Codex login in the fixture: MiniMax answers next. The
					// approval is only offered once the poll reads the published specification.
					item = awaitItem(t, n, "fallback specification offered for approval", func(item map[string]any) bool {
						return str(item, "owner_action") == "approve_spec"
					})
					if str(item, "stage") != "refining" || item["needs_owner"] != true ||
						!strings.Contains(str(api.detail(t, n), "body_markdown"), "## Specification") {
						t.Fatalf("expected the fallback specification published for approval: %v", item)
					}
					assertNoPublication(t, n, before)
				}
				assertClean(t)
			})
		}
	})

	t.Run("blocked work saved and answered", func(t *testing.T) {
		n := api.create(t, "bug", blockedWorkTitle, "Needs an owner choice after initial implementation.")
		api.move(t, n, "backlog", "ready")
		var blocked map[string]any
		deadline := time.Now().Add(6 * time.Minute)
		for time.Now().Before(deadline) {
			cur := api.item(t, n)
			if cur["blocked"] == true && runState(cur) == "failed" {
				blocked = cur
				break
			}
			time.Sleep(2 * time.Second)
		}
		if blocked == nil {
			t.Fatalf("issue %d did not stop as blocked", n)
		}
		run, _ := blocked["run"].(map[string]any)
		if !strings.Contains(str(run, "blocked_reason"), "Qual opção você prefere") || run["work_saved"] != true {
			t.Fatalf("unexpected blocked run metadata: %v", run)
		}
		if prNumber(blocked) != 0 {
			t.Fatalf("blocked run opened a PR unexpectedly: %v", blocked)
		}
		branch := "factory/" + strconv.Itoa(n)
		savedHead := branchHead(t, branch)
		if got := branchFile(t, branch, "src/blocked.txt"); got != "hello\n" {
			t.Fatalf("unexpected saved file: %q", got)
		}
		api.answer(t, n, runID(blocked), "Use option A")
		item := awaitItem(t, n, "answered blocked work PR", func(item map[string]any) bool {
			return prNumber(item) != 0 && str(item, "stage") == "review"
		})
		if !llm.saw("engineer", blockedWorkTitle, "E2E_BLOCKED_SAVED") {
			t.Fatalf("next run did not resume from the saved commit")
		}
		if got := branchHead(t, branch); got != savedHead {
			t.Fatalf("expected saved commit %s to be delivered, got %s", savedHead, got)
		}
		if got := branchFile(t, branch, "src/blocked.txt"); got != "hello\n" {
			t.Fatalf("unexpected delivered file: %q", got)
		}
		if pr := prView(item); str(pr, "checks") != "pending" {
			t.Fatalf("unexpected PR checks state: %v", pr)
		}
		assertClean(t)
	})

	t.Run("problem type shown on infrastructure failure", func(t *testing.T) {
		n := api.create(t, "bug", memoryFailTitle, "Every command uses more memory than the sandbox has.")
		api.move(t, n, "backlog", "ready")
		item := awaitItem(t, n, "blocked infrastructure failure", func(item map[string]any) bool {
			return item["blocked"] == true && runState(item) == "failed"
		})
		prob, _ := item["problem"].(map[string]any)
		if str(prob, "type") != "infrastructure" || prob["needs_owner"] != true || str(prob, "owner_action") == "" {
			t.Fatalf("unexpected problem classification: %v", prob)
		}
		assertClean(t)
	})

	t.Run("finish merged card without staging environment", func(t *testing.T) {
		n := api.create(t, "bug", bugTitle, "Finish merged card without staging.")
		api.move(t, n, "backlog", "ready")
		item := awaitItem(t, n, "PR in review", func(item map[string]any) bool {
			return prNumber(item) != 0 && str(item, "stage") == "review"
		})
		head := branchHead(t, "factory/"+strconv.Itoa(n))
		gh.setCheck(head, "build", "github-actions", "completed", "success")
		checkReview(t, n, bugTitle)
		if err := gh.merge(prNumber(item), head); err != nil {
			t.Fatal(err)
		}
		awaitItem(t, n, "merged item waiting in staging", func(item map[string]any) bool {
			return str(item, "stage") == "staging" && item["merged"] == true
		})
		res := api.json(t, "POST", api.itemPath(n)+"/close", map[string]any{
			"outcome":         "completed",
			"without_staging": true,
		}, 200)
		closed, _ := res["closed"].(map[string]any)
		if str(closed, "outcome") != "completed" || closed["without_staging"] != true {
			t.Fatalf("unexpected close response: %v", res)
		}
		assertClean(t)
	})

	t.Run("network and credential isolation", func(t *testing.T) {
		addresses := containerIPs(t, dispatchC)
		if len(addresses) != 2 {
			t.Fatalf("expected two dispatcher addresses, got %v", addresses)
		}
		dockerExec(t, dispatchC, "test", "-r", "/run/secrets/github-app.pem")
		script := isolationProbe(addresses, "aitown-e2e-dispatch-fake", "8080")
		if got := strings.TrimSpace(dockerExec(t, hermesC, "bash", "-c", script)); got != "E2E_ISOLATED" {
			t.Fatalf("Hermes isolation probe: %q", got)
		}
		id, cleanup := sandbox(t)
		proxy := docker(t, "inspect", "-f", `{{(index .NetworkSettings.Networks "aitown-e2e-dispatch-sandbox-net").IPAddress}}`, "aitown-e2e-dispatch-sandbox-egress")
		script = isolationProbe(addresses, proxy, "3128")
		if got := strings.TrimSpace(sandboxExec(t, id, script)); got != "E2E_ISOLATED" {
			t.Fatalf("sandbox isolation probe: %q", got)
		}
		cleanup()
		assertClean(t)
	})
}

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func holdModel(role, title string) int {
	llm.mu.Lock()
	defer llm.mu.Unlock()
	llm.holdRole, llm.holdTitle = role, title
	return llm.held
}

func awaitHeld(t *testing.T, n int, role string, held int) string {
	t.Helper()
	item := awaitItem(t, n, "sandbox command before held model response", func(item map[string]any) bool {
		llm.mu.Lock()
		defer llm.mu.Unlock()
		return llm.held > held && runRole(item) == role && runState(item) == "running"
	})
	id := runID(item)
	if state := docker(t, "inspect", "-f", "{{.HostConfig.Runtime}} {{.State.Status}}", "aitown-sbx-"+id); state != "runsc running" {
		t.Fatalf("sandbox %s is not active under runsc: %s", id, state)
	}
	dockerExec(t, hermesC, "/opt/venv/bin/python3", "-c", "from pathlib import Path; from hermes_cli.gateway_runtime import discover_gateway_endpoint; import os, sys; home = Path(os.environ['HERMES_HOME']) / 'profiles' / sys.argv[1]; assert discover_gateway_endpoint(home).state == 'ready'", id)
	awaitHermesHealth(t)
	return id
}

func awaitHermesHealth(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(70 * time.Second)
	var status string
	for time.Now().Before(deadline) {
		status = docker(t, "inspect", "-f", "{{.State.Health.Status}}", hermesC)
		if status == "healthy" {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("Hermes health did not recover: %s", status)
}

func assertClean(t *testing.T) {
	t.Helper()
	sandboxes := docker(t, "ps", "-aq", "--filter", "label=aitown.io/managed-by=sandbox-broker",
		"--filter", "network=aitown-e2e-dispatch-sandbox-net")
	if sandboxes != "" {
		t.Fatalf("sandboxes left behind: %s", sandboxes)
	}
	dockerExec(t, hermesC, "/opt/venv/bin/python3", "-c", `
from pathlib import Path
import os

root = Path(os.environ["HERMES_HOME"])
assert (root / "memory").is_dir()
homes = list((root / "profiles").glob("*"))
assert not homes, homes
marker = f"HERMES_HOME={root / 'profiles'}/".encode()
for proc in Path("/proc").glob("[0-9]*/environ"):
    try:
        env = proc.read_bytes().split(b"\0")
    except (OSError, ProcessLookupError):
        continue
    assert not any(value.startswith(marker) for value in env), f"run process left behind: {proc}"
`)
}

func containerIPs(t *testing.T, name string) []string {
	t.Helper()
	raw := docker(t, "inspect", "-f", "{{json .NetworkSettings.Networks}}", name)
	var networks map[string]struct{ IPAddress string }
	if err := json.Unmarshal([]byte(raw), &networks); err != nil {
		t.Fatal(err)
	}
	addresses := make([]string, 0, len(networks))
	for _, network := range networks {
		if net.ParseIP(network.IPAddress).To4() == nil {
			t.Fatalf("invalid fixture address: %q", network.IPAddress)
		}
		addresses = append(addresses, network.IPAddress)
	}
	return addresses
}

func isolationProbe(addresses []string, control, port string) string {
	script := fmt.Sprintf("set -eu; timeout 5 bash -c 'exec 3<>/dev/tcp/%s/%s'; ", control, port)
	for _, address := range addresses {
		script += fmt.Sprintf("if timeout 4 bash -c 'exec 3<>/dev/tcp/%s/8080' 2>/dev/null; then exit 11; fi; ", address)
	}
	return script + "test ! -e /run/secrets/github-app.pem; test ! -e /var/run/docker.sock; " +
		"test ! -e \"$HOME/.git-credentials\"; " +
		"if env | grep -qE '^(DISPATCHER_APP_KEY|DISPATCHER_APP_ID|DISPATCHER_INSTALLATION_ID|GH_TOKEN|GITHUB_TOKEN)=|e2e-installation-token'; then exit 12; fi; echo E2E_ISOLATED"
}
