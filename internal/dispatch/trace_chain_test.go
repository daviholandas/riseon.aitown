package dispatch

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

func buildTraceWithPython(t *testing.T, repoRoot, pyScript string) (runnerTracePayload, string) {
	t.Helper()
	cmd := exec.Command("python3", "-c", pyScript, filepath.Join(repoRoot, "nodes/bright/images/hermes"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("python run_trace failed: %v\n%s", err, out)
	}
	var payload runnerTracePayload
	// First line may be diagnostic secret marker passed back separately after newline? Keep JSON pure on stdout.
	if err := json.Unmarshal(out, &payload); err != nil {
		t.Fatalf("invalid run_trace JSON: %v\n%s", err, out)
	}
	return payload, string(out)
}

func TestRealChainDashboard(t *testing.T) {
	shotsDir := os.Getenv("AITOWN_REAL_CHAIN_SHOTS")
	if shotsDir == "" {
		t.Skip("set AITOWN_REAL_CHAIN_SHOTS to run the full real-chain Chrome browser verification")
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	repoRoot := filepath.Clean(filepath.Join(wd, "..", ".."))
	staticDir := filepath.Join(repoRoot, "web", "dashboard")
	cdpPath := filepath.Join(staticDir, "dev", "cdp.mjs")

	// Build three real traces using run_trace.py reading real synthetic WAL SQLite DBs + logs.
	fakeSecret := "gh" + "p_" + "Z9y8X7w6V5u4T3s2R1q0P9o8N7m6L5k4J3i2"
	now := utcNow()
	tFailStart := now.Add(-60 * time.Second)
	tFailEnd := now.Add(-5 * time.Second)
	tSwitchStart := now.Add(-30 * time.Second)
	tSwitchEnd := now.Add(-2 * time.Second)
	tLiveStart := now.Add(-12 * time.Second)
	tOldStart := now.Add(-40 * 24 * time.Hour)
	tOldEnd := tOldStart.Add(3 * time.Minute)
	logTS := func(ts time.Time) string { return ts.UTC().Format("2006-01-02 15:04:05,000") }

	failedTrace, _ := buildTraceWithPython(t, repoRoot, fmt.Sprintf(`
import json, sqlite3, sys, tempfile
from pathlib import Path
sys.path.insert(0, sys.argv[1])
import run_trace
secret = %q
t_call = %f
with tempfile.TemporaryDirectory() as tmp:
    home = Path(tmp) / "profile"
    logs = home / "logs"
    logs.mkdir(parents=True)
    conn = sqlite3.connect(str(home / "state.db"))
    conn.execute("PRAGMA journal_mode=WAL")
    conn.execute("CREATE TABLE messages (id INTEGER PRIMARY KEY AUTOINCREMENT, role TEXT, content TEXT, tool_calls TEXT, tool_call_id TEXT, tool_name TEXT, timestamp REAL, provider TEXT, model TEXT)")
    conn.execute("CREATE TABLE tool_attempts (request_row INTEGER NOT NULL, call_uid TEXT NOT NULL, attempt_uid TEXT NOT NULL)")
    calls = json.dumps([{"id": "c1", "function": {"name": "terminal", "arguments": json.dumps({"command": "python3 validate.py --token " + secret})}}])
    conn.execute("INSERT INTO messages (role, content, tool_calls, timestamp, provider, model) VALUES (?,?,?,?,?,?)",
                 ("assistant", "Vou validar a especificacao antes de devolver.", calls, t_call, "anthropic", "claude-sonnet"))
    conn.execute("INSERT INTO messages (role, content, tool_call_id, tool_name, timestamp) VALUES (?,?,?,?,?)",
                 ("tool", json.dumps({"output": "FAIL: acceptance_criteria[0] exceeded 500 chars\nkey=" + secret, "exit_code": 1}), "c1", "terminal", t_call + 2))
    conn.commit()
    (logs / "agent.log").write_text(
        %q + " INFO agent.conversation_loop: API call #1: model=claude-sonnet provider=anthropic in=1240 out=380 total=1620 latency=2.4s\n" +
        %q + " WARNING agent.tool_executor: Tool terminal returned error (0.42s): {\"error\": \"validation failed\"}\n",
        encoding="utf-8",
    )
    tr = run_trace.build_trace(
        home, live=False,
        final_output='{"role":"architect-lead","summary":"Spec","acceptance_criteria":["' + ('x' * 535) + '"],"secret":"' + secret + '"}',
        diagnostics="aitown-hermes-role: exit 2 token=" + secret + "\n",
    )
    print(json.dumps(tr))
    conn.close()
`, fakeSecret, float64(tFailStart.Add(15*time.Second).Unix()), logTS(tFailStart.Add(12*time.Second)), logTS(tFailStart.Add(17*time.Second))))

	switchTrace, _ := buildTraceWithPython(t, repoRoot, fmt.Sprintf(`
import json, sqlite3, sys, tempfile
from pathlib import Path
sys.path.insert(0, sys.argv[1])
import run_trace
secret = %q
t_call = %f
with tempfile.TemporaryDirectory() as tmp:
    home = Path(tmp) / "profile"
    logs = home / "logs"
    logs.mkdir(parents=True)
    conn = sqlite3.connect(str(home / "state.db"))
    conn.execute("PRAGMA journal_mode=WAL")
    conn.execute("CREATE TABLE messages (id INTEGER PRIMARY KEY AUTOINCREMENT, role TEXT, content TEXT, tool_calls TEXT, tool_call_id TEXT, tool_name TEXT, timestamp REAL)")
    calls = json.dumps([{"id": "c2", "function": {"name": "terminal", "arguments": json.dumps({"command": "go test ./..."})}}])
    conn.execute("INSERT INTO messages (role, content, tool_calls, timestamp) VALUES (?,?,?,?)", ("assistant", "Implementacao concluida, rodando testes.", calls, t_call))
    conn.execute("INSERT INTO messages (role, content, tool_call_id, tool_name, timestamp) VALUES (?,?,?,?,?)",
                 ("tool", json.dumps({"output": "ok example.com/app 0.12s", "exit_code": 0}), "c2", "terminal", t_call + 2))
    conn.commit()
    (logs / "agent.log").write_text(
        %q + " WARNING agent.conversation_loop: API call failed (attempt 1/3, not retryable) error_type=RateLimitError provider=anthropic model=claude-opus summary=HTTP 429 quota exceeded key=" + secret + "\n" +
        %q + " WARNING agent.chat_completion_helpers: Profile engineer: claude-opus via anthropic refused for billing/credits — using fallback gpt-6.2-sol via openai-codex. Top up credits.\n" +
        %q + " INFO agent.conversation_loop: API call #1: model=gpt-6.2-sol provider=openai-codex in=900 out=210 total=1110 latency=2.9s\n",
        encoding="utf-8",
    )
    (logs / "gateway-stdio.log").write_text(
        %q + " WARNING gateway: ⚠️ Model fallback: claude-opus via anthropic could not respond (billing or quota exhausted: HTTP 429 quota exceeded); using gpt-6.2-sol via openai-codex.\n",
        encoding="utf-8",
    )
    tr = run_trace.build_trace(home, live=False, final_output='{"role":"engineer","summary":"Corrigido com fallback Codex."}')
    print(json.dumps(tr))
    conn.close()
`, fakeSecret, float64(tSwitchStart.Add(10*time.Second).Unix()), logTS(tSwitchStart.Add(5*time.Second)), logTS(tSwitchStart.Add(6*time.Second)), logTS(tSwitchStart.Add(9*time.Second)), logTS(tSwitchStart.Add(6*time.Second))))

	liveTrace, _ := buildTraceWithPython(t, repoRoot, fmt.Sprintf(`
import json, sqlite3, sys, tempfile
from pathlib import Path
sys.path.insert(0, sys.argv[1])
import run_trace
t_call = %f
with tempfile.TemporaryDirectory() as tmp:
    home = Path(tmp) / "profile"
    logs = home / "logs"
    logs.mkdir(parents=True)
    conn = sqlite3.connect(str(home / "state.db"))
    conn.execute("PRAGMA journal_mode=WAL")
    conn.execute("CREATE TABLE messages (id INTEGER PRIMARY KEY AUTOINCREMENT, role TEXT, content TEXT, tool_calls TEXT, tool_call_id TEXT, tool_name TEXT, timestamp REAL)")
    calls = json.dumps([{"id": "c3", "function": {"name": "terminal", "arguments": json.dumps({"command": "go test -race ./..."})}}])
    conn.execute("INSERT INTO messages (role, content, tool_calls, timestamp) VALUES (?,?,?,?)", ("assistant", "Executando a suite completa com race detector.", calls, t_call))
    conn.commit()
    (logs / "agent.log").write_text(
        %q + " INFO agent.conversation_loop: API call #1: model=claude-sonnet provider=anthropic in=650 out=90 total=740 latency=1.5s\n",
        encoding="utf-8",
    )
    # Keep writer open to verify live WAL read!
    tr = run_trace.build_trace(home, live=True)
    print(json.dumps(tr))
    conn.close()
`, float64(tLiveStart.Add(5*time.Second).Unix()), logTS(tLiveStart.Add(4*time.Second))))

	pass := "real-chain-passphrase"
	hash, err := bcrypt.GenerateFromPassword([]byte(pass), 10)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		_, _ = w.Write([]byte("{}"))
	}))
	defer ghServer.Close()

	// Pre-create TLS server so we know its exact HTTPS origin before constructing Service.
	var handler http.Handler
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r)
	}))
	defer tlsSrv.Close()

	cfg := Config{
		Owner:           testOwner,
		AppBot:          testBot,
		Authors:         []string{allowedAuthor},
		Projects:        []Project{{Repo: testRepo, ProductionURL: "https://app.example.com"}},
		Origin:          tlsSrv.URL,
		PasswordHash:    string(hash),
		StateDir:        filepath.Join(dir, "state"),
		Workspaces:      filepath.Join(dir, "workspaces"),
		Socket:          "/unused",
		StaticDir:       staticDir,
		Concurrent:      1,
		DailyRuns:       12,
		DailyTokens:     60000000,
		RunTokenReserve: 10000000,
	}
	if err := os.MkdirAll(cfg.Workspaces, 0700); err != nil {
		t.Fatal(err)
	}
	s, err := New(cfg, &GitHub{base: ghServer.URL, gitBase: ghServer.URL, client: ghServer.Client(), testToken: fakeToken})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	const (
		runFail   = "aaaaaaaaaaaaaaaaaaaaaaaaaa"
		runSwitch = "bbbbbbbbbbbbbbbbbbbbbbbbbb"
		runLive   = "cccccccccccccccccccccccccc"
		runOld    = "dddddddddddddddddddddddddd"
	)
	traces := map[string]runnerTracePayload{
		runFail:   failedTrace,
		runSwitch: switchTrace,
		runLive:   liveTrace,
	}
	s.runner = runner{&http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasPrefix(r.URL.Path, "/runs/") && strings.HasSuffix(r.URL.Path, "/trace") {
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/runs/"), "/trace")
			if tr, ok := traces[id]; ok {
				b, _ := json.Marshal(tr)
				w := httptest.NewRecorder()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(200)
				_, _ = w.Write(b)
				return w.Result(), nil
			}
			w := httptest.NewRecorder()
			w.WriteHeader(404)
			return w.Result(), nil
		}
		w := httptest.NewRecorder()
		w.WriteHeader(404)
		return w.Result(), nil
	})}}

	now = utcNow()

	// Record real dispatcher phase lifecycles into the real store.
	s.traceQueuedAt(runFail, tFailStart.Add(-15*time.Second), tFailStart)
	s.appendLocalStepAt(runFail, tFailStart, "phase", "running", "Preparando checkout", "", true)
	s.appendLocalStepAt(runFail, tFailStart.Add(2*time.Second), "phase", "running", "Enviado ao Hermes", "", true)
	s.appendLocalStepAt(runFail, tFailStart.Add(40*time.Second), "phase", "ok", "Resposta recebida do Hermes", "", true)
	s.appendLocalStepAt(runFail, tFailStart.Add(41*time.Second), "phase", "running", "Validando resposta", "", true)
	s.traceFinish(t.Context(), runFail, "failed", "O papel devolveu uma resposta fora do esquema.", "acceptance_criteria[0]: tem 535 caracteres; o máximo é 500")

	s.appendLocalStepAt(runSwitch, tSwitchStart, "phase", "running", "Preparando checkout", "", true)
	s.appendLocalStepAt(runSwitch, tSwitchStart.Add(2*time.Second), "phase", "running", "Enviado ao Hermes", "", true)
	s.appendLocalStepAt(runSwitch, tSwitchStart.Add(22*time.Second), "phase", "ok", "Resposta recebida do Hermes", "", true)
	s.appendLocalStepAt(runSwitch, tSwitchStart.Add(23*time.Second), "phase", "running", "Validando resposta", "", true)
	s.appendLocalStepAt(runSwitch, tSwitchStart.Add(25*time.Second), "phase", "ok", "Publicado no GitHub", "", true)
	s.traceFinish(t.Context(), runSwitch, "succeeded", "", "")

	s.appendLocalStepAt(runLive, tLiveStart, "phase", "running", "Preparando checkout", "", true)
	s.appendLocalStepAt(runLive, tLiveStart.Add(2*time.Second), "phase", "running", "Enviado ao Hermes", "", true)

	// Populate real board + detail views served by s.Handler().
	errMsg := "O papel devolveu uma resposta fora do esquema."
	reasonMsg := errMsg
	actionUnblock := "unblock"
	feat := "feature"
	bug := "bug"
	imp := "improvement"
	prio := "high"
	sumOk := "Corrigido com fallback Codex."

	items := []board.Item{
		{
			Repo: testRepo, Number: 201, Title: "Especificar fluxo de onboarding",
			URL: "https://github.com/" + testRepo + "/issues/201", Type: &feat, Priority: &prio,
			Stage: "refining", Blocked: true, BlockedReason: &reasonMsg, NeedsOwner: true, OwnerAction: &actionUnblock,
			CreatedAt: tFailStart, UpdatedAt: tFailEnd, StageSince: tFailStart, Author: allowedAuthor,
			Run:          &board.Run{ID: runFail, Role: "lead", State: "failed", Provider: "anthropic", Model: "claude-sonnet", Attempt: 1, StartedAt: tFailStart, FinishedAt: &tFailEnd, InputTokens: 1240, OutputTokens: 380, Error: &errMsg},
			AllowedMoves: []string{},
		},
		{
			Repo: testRepo, Number: 202, Title: "Corrigir cache com fallback de provedor",
			URL: "https://github.com/" + testRepo + "/issues/202", Type: &bug, Priority: &prio,
			Stage: "in-progress", CreatedAt: tSwitchStart, UpdatedAt: tSwitchEnd, StageSince: tSwitchStart, Author: allowedAuthor,
			Run:          &board.Run{ID: runSwitch, Role: "engineer", State: "succeeded", Provider: "openai-codex", Model: "gpt-6.2-sol", Attempt: 1, StartedAt: tSwitchStart, FinishedAt: &tSwitchEnd, InputTokens: 900, OutputTokens: 210, Summary: &sumOk},
			AllowedMoves: []string{},
		},
		{
			Repo: testRepo, Number: 203, Title: "Rodar testes com execucao ativa",
			URL: "https://github.com/" + testRepo + "/issues/203", Type: &feat, Priority: &prio,
			Stage: "in-progress", CreatedAt: tLiveStart, UpdatedAt: now, StageSince: tLiveStart, Author: allowedAuthor,
			Run:          &board.Run{ID: runLive, Role: "engineer", State: "running", Provider: "anthropic", Model: "claude-sonnet", Attempt: 1, StartedAt: tLiveStart},
			AllowedMoves: []string{},
		},
		{
			Repo: testRepo, Number: 204, Title: "Execucao antiga sem historico",
			URL: "https://github.com/" + testRepo + "/issues/204", Type: &imp, Priority: &prio,
			Stage: "done", CreatedAt: tOldStart, UpdatedAt: tOldEnd, StageSince: tOldEnd, Author: allowedAuthor,
			Run:          &board.Run{ID: runOld, Role: "lead", State: "succeeded", Provider: "anthropic", Model: "claude-sonnet", Attempt: 1, StartedAt: tOldStart, FinishedAt: &tOldEnd, InputTokens: 500, OutputTokens: 120},
			AllowedMoves: []string{},
		},
	}
	s.viewMu.Lock()
	s.view = board.Board{GeneratedAt: now, GitHubOK: true, Items: items}
	for _, item := range items {
		s.details[key(item.Repo, item.Number)] = board.Detail{
			Item:   item,
			Body:   "Issue sintetica para verificacao real do historico de execucao.",
			Runs:   []board.Run{*item.Run},
			Events: []board.Event{{At: item.Run.StartedAt, Kind: "run_started", Text: item.Run.Role}},
		}
	}
	s.viewMu.Unlock()
	handler = s.Handler()

	// Drive real headless Chrome against the real TLS dispatcher handler.
	driver := filepath.Join(t.TempDir(), "real-chain.mjs")
	nodeScript := fmt.Sprintf(`
import path from 'node:path';
import assert from 'node:assert/strict';
import { launchBrowser } from %q;

const baseUrl = %q;
const outDir = %q;
const secret = %q;
const browser = await launchBrowser();
try {
  await browser.send('Security.enable');
  await browser.send('Security.setIgnoreCertificateErrors', { ignore: true });
  await browser.setViewport(1440, 900, false);
  await browser.goto(baseUrl + '/#overview');
  await browser.waitFor("document.querySelector('#login-password')");
  await browser.evalJs("document.querySelector('#login-password').value = '%s'; document.querySelector('form button[type=submit]').click();");
  await browser.waitFor("document.querySelector('#owner-turn-heading')");

  // 1. Failed run (#201): closed phases, Onde falhou: Lead · Validando resposta, problems, redacted secret.
  await browser.evalJs("window.location.hash = '#item/octo-org/example/201'");
  await browser.waitFor("document.querySelector('#problem-panel-heading') && document.querySelector('.step-timeline')");
  await new Promise((r) => setTimeout(r, 250));
  const failText = await browser.evalJs("document.body.innerText");
  assert.ok(failText.includes('Onde falhou: Lead · Validando resposta'), 'missing Onde falhou: ' + failText.slice(0, 600));
  assert.ok(failText.includes('Na fila do despachante'), 'missing Na fila do despachante');
  assert.ok(failText.includes('acceptance_criteria[0]'), 'missing validation problem');
  assert.ok(failText.includes('"secret":"[REDACTED]"'), 'expected JSON quotes preserved around [REDACTED]');
  assert.ok(!failText.includes(secret), 'secret leaked into DOM!');
  assert.equal(await browser.evalJs("document.querySelectorAll('.step-row-running').length"), 0, 'failed run must have no running steps');
  await browser.screenshot(path.join(outDir, 'real-failed-1440-dark.png'), true);
  await browser.evalJs("document.documentElement.setAttribute('data-theme', 'light')");
  await new Promise((r) => setTimeout(r, 120));
  await browser.screenshot(path.join(outDir, 'real-failed-1440-light.png'), true);
  await browser.evalJs("document.documentElement.setAttribute('data-theme', 'dark')");
  await browser.setViewport(390, 844, true);
  await new Promise((r) => setTimeout(r, 150));
  await browser.screenshot(path.join(outDir, 'real-failed-390-dark.png'), true);
  await browser.setViewport(1440, 900, false);

  // 2. Provider switch run (#202): expand succeeded run, verify highlighted switch with reason, no running phases.
  await browser.evalJs("window.location.hash = '#item/octo-org/example/202'");
  await browser.waitFor("document.querySelector('[data-focus-key=\"run-toggle:bbbbbbbbbbbbbbbbbbbbbbbbbb\"]')");
  await browser.evalJs("(() => { const b = document.querySelector('[data-focus-key=\"run-toggle:bbbbbbbbbbbbbbbbbbbbbbbbbb\"]'); if (b && b.getAttribute('aria-expanded') === 'false') b.click(); })()");
  await browser.waitFor("document.querySelector('.step-row-switch')");
  await new Promise((r) => setTimeout(r, 200));
  const swText = await browser.evalJs("document.body.innerText");
  assert.ok(swText.includes('429'), 'missing 429 switch reason');
  assert.ok(!swText.includes(secret), 'secret leaked into switch DOM!');
  assert.equal(await browser.evalJs("document.querySelectorAll('.step-row-switch').length"), 1, 'expected deduplicated single switch');
  assert.equal(await browser.evalJs("document.querySelectorAll('.step-row-running').length"), 0, 'succeeded run must have no running steps');
  await browser.screenshot(path.join(outDir, 'real-provider-switch-1440-dark.png'), true);

  // 3. Live run (#203): Passo atual shows agent command, NOT Enviado ao Hermes.
  await browser.evalJs("window.location.hash = '#item/octo-org/example/203'");
  await browser.waitFor("document.querySelector('[data-focus-key=\"run-toggle:cccccccccccccccccccccccccc\"]')");
  await browser.evalJs("(() => { const b = document.querySelector('[data-focus-key=\"run-toggle:cccccccccccccccccccccccccc\"]'); if (b && b.getAttribute('aria-expanded') === 'false') b.click(); })()");
  await browser.waitFor("document.querySelector('.live-run-bar')");
  await new Promise((r) => setTimeout(r, 250));
  const liveText = await browser.evalJs("document.body.innerText");
  assert.ok(liveText.includes('Passo atual: Comando no terminal'), 'live bar must show active command, got: ' + liveText.slice(0, 800));
  assert.ok(!liveText.includes('Passo atual: Enviado ao Hermes'), 'Enviado ao Hermes hid active command');
  await browser.screenshot(path.join(outDir, 'real-live-run-1440-dark.png'), true);

  // 4. Old run without trace (#204): expand run, shows anterior ao histórico detalhado.
  await browser.evalJs("window.location.hash = '#item/octo-org/example/204'");
  await browser.waitFor("document.querySelector('[data-focus-key=\"run-toggle:dddddddddddddddddddddddddd\"]')");
  await browser.evalJs("(() => { const b = document.querySelector('[data-focus-key=\"run-toggle:dddddddddddddddddddddddddd\"]'); if (b && b.getAttribute('aria-expanded') === 'false') b.click(); })()");
  await browser.waitFor("document.body.innerText.toLowerCase().includes('anterior ao histórico detalhado')");
  await new Promise((r) => setTimeout(r, 200));
  await browser.screenshot(path.join(outDir, 'real-old-run-1440-dark.png'), true);

  assert.deepEqual(browser.pageErrors, [], 'page errors: ' + browser.pageErrors.join('; '));
  console.log('real-chain-ok');
} finally {
  await browser.close();
}
`, cdpPath, tlsSrv.URL, shotsDir, fakeSecret, pass)
	if err := os.WriteFile(driver, []byte(nodeScript), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", driver)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("real chain browser check failed: %v\n%s", err, out)
	}
	t.Log(string(out))
}
