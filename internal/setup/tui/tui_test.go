package tui

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/daviholandas/riseon.aitown/internal/setup"
)

func sampleSnapshot() setup.Snapshot {
	return setup.Snapshot{
		Phases: []setup.Phase{
			{
				ID:    setup.PhaseWorkstation,
				Title: "Workstation",
				Checks: []setup.Check{
					{ID: "ssh.keypair", Title: "SSH key pair", Status: setup.StatusDone, Detail: "~/.ssh/id_ed25519.pub"},
				},
			},
			{
				ID:    setup.PhaseProvider,
				Title: "Provider",
				Checks: []setup.Check{
					{ID: "vps.nodes", Title: "VPS nodes", Status: setup.StatusPending, Detail: "2 nodes configured", Hint: "Enter Hostinger token"},
				},
			},
			{
				ID:    setup.PhaseDNS,
				Title: "DNS",
				Checks: []setup.Check{
					{ID: "tfvars.generated", Title: "terraform.tfvars", Status: setup.StatusAttention, Detail: "drifted", Hint: "Review generated files"},
				},
			},
			{
				ID:    setup.PhaseHub,
				Title: "Hub",
				Checks: []setup.Check{
					{ID: "hub.hostkey", Title: "Hub SSH host key", Status: setup.StatusBlocked, Detail: "waiting on provider", Hint: "Confirm fingerprint"},
				},
			},
			{ID: setup.PhaseTailnet, Title: "Tailnet", Checks: []setup.Check{{ID: "tailnet", Title: "Tailnet", Status: setup.StatusBlocked}}},
			{ID: setup.PhaseSpoke, Title: "Spoke", Checks: []setup.Check{{ID: "spoke", Title: "Spoke", Status: setup.StatusBlocked}}},
			{ID: setup.PhaseSecurity, Title: "Security", Checks: []setup.Check{{ID: "sec", Title: "Security", Status: setup.StatusBlocked}}},
		},
	}
}

func keyRune(r rune) tea.KeyMsg {
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}
}

func keyStr(s string) tea.KeyMsg {
	switch s {
	case "up":
		return tea.KeyMsg{Type: tea.KeyUp}
	case "down":
		return tea.KeyMsg{Type: tea.KeyDown}
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	case "tab":
		return tea.KeyMsg{Type: tea.KeyTab}
	default:
		if len(s) == 1 {
			return keyRune(rune(s[0]))
		}
		return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
	}
}

func typeString(m Model, s string) (Model, []string) {
	var views []string
	for _, r := range s {
		updated, cmd := m.Update(keyRune(r))
		m = updated.(Model)
		m = drainCmd(m, cmd)
		views = append(views, m.View())
	}
	return m, views
}

// drainCmd executes immediate tea.Cmds (like huh field transitions) without blocking on timers.
func drainCmd(m Model, cmd tea.Cmd) Model {
	if cmd == nil {
		return m
	}
	ch := make(chan tea.Msg, 1)
	go func() {
		ch <- cmd()
	}()
	select {
	case msg := <-ch:
		if msg == nil {
			return m
		}
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, sub := range batch {
				m = drainCmd(m, sub)
			}
			return m
		}
		updated, next := m.Update(msg)
		m = updated.(Model)
		return drainCmd(m, next)
	case <-time.After(15 * time.Millisecond):
		return m
	}
}

func TestOverviewNavigationAndRefresh(t *testing.T) {
	inspected := 0
	deps := Deps{
		StatePath: func(p string) string { return "/tmp/state.yaml" },
		LoadState: func(p string) (setup.State, error) { return setup.State{Version: 1}, nil },
		Inspect: func(ctx context.Context, env setup.Env, st setup.State) (setup.Snapshot, error) {
			inspected++
			return sampleSnapshot(), nil
		},
	}

	m := NewModel(context.Background(), setup.Env{ConfigPath: "/tmp/config.yaml"}, sampleSnapshot(), setup.State{Version: 1}, deps, true)
	view := m.View()

	for _, title := range []string{"Workstation", "Provider", "DNS", "Hub", "Tailnet", "Spoke", "Security"} {
		if !strings.Contains(view, title) {
			t.Fatalf("expected sidebar to contain phase %q", title)
		}
	}
	if !strings.Contains(view, "[✓]") || !strings.Contains(view, "[○]") || !strings.Contains(view, "[!]") || !strings.Contains(view, "[⊘]") {
		t.Fatalf("expected all status glyphs in sidebar, got:\n%s", view)
	}
	if !strings.Contains(view, "1/7 phases done") {
		t.Fatalf("expected progress count 1/7, got:\n%s", view)
	}

	// Move down to Provider phase and check Title, Detail, Hint.
	updated, _ := m.Update(keyStr("down"))
	m = updated.(Model)
	view = m.View()
	if !strings.Contains(view, "VPS nodes") || !strings.Contains(view, "2 nodes configured") || !strings.Contains(view, "Enter Hostinger token") {
		t.Fatalf("expected Provider check Title/Detail/Hint, got:\n%s", view)
	}

	// Trigger refresh ('r').
	updated, cmd := m.Update(keyStr("r"))
	m = drainCmd(updated.(Model), cmd)
	if inspected != 1 {
		t.Fatalf("expected Inspect to be called once on refresh, got %d", inspected)
	}

	// Quit ('q').
	_, quitCmd := m.Update(keyStr("q"))
	if quitCmd == nil {
		t.Fatalf("expected tea.Quit cmd on 'q'")
	}
}

func TestGeneratedFilesConfirmAndConflictForce(t *testing.T) {
	var applied bool
	var appliedForce bool
	changes := []setup.FileChange{
		{
			Path:   "/repo/terraform/terraform.tfvars",
			Action: setup.ActionUpdate,
			Diff:   "- old = 1\n+ new = 2\n",
		},
	}

	deps := Deps{
		StatePath: func(p string) string { return "/tmp/state.yaml" },
		LoadState: func(p string) (setup.State, error) { return setup.State{}, nil },
		Inspect: func(ctx context.Context, env setup.Env, st setup.State) (setup.Snapshot, error) {
			return sampleSnapshot(), nil
		},
		Render: func(env setup.Env, opt setup.Options) ([]setup.FileChange, error) { return changes, nil },
		Apply: func(c []setup.FileChange, opt setup.Options) error {
			applied = true
			appliedForce = opt.Force
			return nil
		},
	}

	m := NewModel(context.Background(), setup.Env{}, sampleSnapshot(), setup.State{}, deps, true)
	updated, _ := m.Update(keyStr("g"))
	m = updated.(Model)
	if m.Screen() != ScreenFiles {
		t.Fatalf("expected ScreenFiles, got %v", m.Screen())
	}
	if !strings.Contains(m.View(), "+ new = 2") {
		t.Fatalf("expected diff in view, got:\n%s", m.View())
	}

	// Pressing 'a' must ask for confirmation, NOT apply immediately.
	updated, _ = m.Update(keyStr("a"))
	m = updated.(Model)
	if applied {
		t.Fatalf("Apply must not be called before explicit confirmation")
	}
	if !strings.Contains(m.View(), "Press 'y' to confirm") {
		t.Fatalf("expected confirmation prompt, got:\n%s", m.View())
	}

	// Confirm with 'y'.
	updated, cmd := m.Update(keyStr("y"))
	m = drainCmd(updated.(Model), cmd)
	if !applied || appliedForce {
		t.Fatalf("expected Apply(Force=false), got applied=%v force=%v", applied, appliedForce)
	}

	// Now test ActionConflict requiring typed "FORCE".
	applied = false
	appliedForce = false
	changes[0].Action = setup.ActionConflict

	updated, _ = m.Update(keyStr("g"))
	m = updated.(Model)
	if !strings.Contains(m.View(), "ActionConflict") {
		t.Fatalf("expected ActionConflict warning, got:\n%s", m.View())
	}

	updated, _ = m.Update(keyStr("a"))
	m = updated.(Model)
	if applied {
		t.Fatalf("Apply must not run on conflict before typing FORCE")
	}

	// Typing wrong word must not apply.
	m, _ = typeString(m, "yes")
	updated, _ = m.Update(keyStr("enter"))
	m = updated.(Model)
	if applied {
		t.Fatalf("Apply must not run when confirmation != FORCE")
	}

	// Clear and type FORCE.
	m.forceInput.SetValue("")
	m, _ = typeString(m, "FORCE")
	updated, cmd = m.Update(keyStr("enter"))
	m = drainCmd(updated.(Model), cmd)
	if !applied || !appliedForce {
		t.Fatalf("expected Apply(Force=true), got applied=%v force=%v", applied, appliedForce)
	}
}

func TestSecretFormNeverLeaksInView(t *testing.T) {
	const secretHostinger = "hst-super-secret-token-98765"
	const secretCloudflare = "cf-super-secret-token-12345"

	m := NewModel(context.Background(), setup.Env{}, sampleSnapshot(), setup.State{}, DefaultDeps(), true)
	updated, cmd := m.Update(keyStr("t"))
	m = drainCmd(updated.(Model), cmd)
	if m.Screen() != ScreenSecrets {
		t.Fatalf("expected ScreenSecrets, got %v", m.Screen())
	}

	// Type Hostinger token and verify no View() output ever contains it.
	var views []string
	m, views = typeString(m, secretHostinger)
	for i, v := range views {
		if strings.Contains(v, secretHostinger) {
			t.Fatalf("Hostinger secret leaked in View() at keystroke %d", i)
		}
	}

	// Advance to Cloudflare field.
	updated, cmd = m.Update(keyStr("enter"))
	m = drainCmd(updated.(Model), cmd)

	// Type Cloudflare token and verify no View() output ever contains it.
	m, views = typeString(m, secretCloudflare)
	for i, v := range views {
		if strings.Contains(v, secretCloudflare) {
			t.Fatalf("Cloudflare secret leaked in View() at keystroke %d", i)
		}
	}

	// Submit form.
	updated, cmd = m.Update(keyStr("enter"))
	m = drainCmd(updated.(Model), cmd)

	if m.Screen() != ScreenOverview {
		t.Fatalf("expected return to ScreenOverview after submit, got %v", m.Screen())
	}

	finalView := m.View()
	if strings.Contains(finalView, secretHostinger) || strings.Contains(finalView, secretCloudflare) {
		t.Fatalf("secret leaked in overview View() after submit")
	}
	if !strings.Contains(finalView, "••••••• (set)") {
		t.Fatalf("expected masked token indicator '••••••• (set)' in View(), got:\n%s", finalView)
	}

	tok := m.Tokens()
	if tok.Hostinger != secretHostinger || tok.Cloudflare != secretCloudflare {
		t.Fatalf("expected tokens stored in memory")
	}
	if strings.Contains(fmt.Sprintf("%+v", tok), secretHostinger) || strings.Contains(fmt.Sprintf("%v", tok), secretCloudflare) {
		t.Fatalf("Tokens.String/GoString leaked secret")
	}
}

func TestFingerprintConfirmationNeverAutoConfirms(t *testing.T) {
	var savedState setup.State
	saveCalls := 0
	deps := Deps{
		StatePath: func(p string) string { return "/tmp/state.yaml" },
		LoadState: func(p string) (setup.State, error) { return savedState, nil },
		Inspect: func(ctx context.Context, env setup.Env, st setup.State) (setup.Snapshot, error) {
			return sampleSnapshot(), nil
		},
		SaveState: func(path string, st setup.State) error {
			saveCalls++
			savedState = st
			return nil
		},
	}

	m := NewModel(context.Background(), setup.Env{ConfigPath: "/tmp/config.yaml"}, sampleSnapshot(), setup.State{}, deps, true)
	updated, _ := m.Update(keyStr("f"))
	m = updated.(Model)
	if m.Screen() != ScreenFingerprint {
		t.Fatalf("expected ScreenFingerprint")
	}

	// Pressing Enter immediately must NOT auto-confirm.
	updated, _ = m.Update(keyStr("enter"))
	m = updated.(Model)
	if saveCalls != 0 {
		t.Fatalf("fingerprint must never auto-confirm")
	}

	// Type valid SHA256 fingerprint and confirm.
	const fp = "SHA256:abcdef1234567890"
	m, _ = typeString(m, fp)
	updated, cmd := m.Update(keyStr("enter"))
	m = drainCmd(updated.(Model), cmd)

	if saveCalls != 1 {
		t.Fatalf("expected SaveState to be called once, got %d", saveCalls)
	}
	if savedState.FingerprintsTrusted["hub"] != fp {
		t.Fatalf("expected trusted hub fingerprint %q, got %q", fp, savedState.FingerprintsTrusted["hub"])
	}
}

func TestNoColorDisablesANSI(t *testing.T) {
	styles := NewStyles(true)
	rendered := styles.Warning.Render("warning") + styles.GlyphDone.Render("[✓]") + styles.DiffAdd.Render("+add")
	if strings.Contains(rendered, "\x1b[") {
		t.Fatalf("expected no ANSI escape sequences when noColor=true, got %q", rendered)
	}
}
