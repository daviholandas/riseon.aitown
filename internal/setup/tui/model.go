package tui

import (
	"context"
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/progress"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/huh"
	"github.com/charmbracelet/lipgloss"
	"github.com/daviholandas/riseon.aitown/internal/setup"
)

// Screen identifies the active view in the setup TUI.
type Screen int

const (
	ScreenOverview Screen = iota
	ScreenFiles
	ScreenSecrets
	ScreenFingerprint
)

// Tokens holds ephemeral API tokens in memory only.
// It never writes to disk and redacts itself in String/GoString.
type Tokens struct {
	Hostinger  string
	Cloudflare string
}

// String implements fmt.Stringer without leaking secret values.
func (t Tokens) String() string {
	return "Tokens{Hostinger:[REDACTED], Cloudflare:[REDACTED]}"
}

// GoString implements fmt.GoStringer without leaking secret values.
func (t Tokens) GoString() string {
	return t.String()
}

// Deps groups the setup package functions used by Model so tests can inject fakes.
type Deps struct {
	Inspect   func(ctx context.Context, env setup.Env, st setup.State) (setup.Snapshot, error)
	Render    func(env setup.Env, opt setup.Options) ([]setup.FileChange, error)
	Apply     func(changes []setup.FileChange, opt setup.Options) error
	LoadState func(path string) (setup.State, error)
	SaveState func(path string, st setup.State) error
	StatePath func(configPath string) string
}

// DefaultDeps returns the production setup package bindings.
func DefaultDeps() Deps {
	return Deps{
		Inspect:   setup.Inspect,
		Render:    setup.Render,
		Apply:     setup.Apply,
		LoadState: setup.LoadState,
		SaveState: setup.SaveState,
		StatePath: setup.StatePath,
	}
}

type refreshMsg struct {
	snapshot setup.Snapshot
	state    setup.State
	err      error
}

// Model is the pure Bubble Tea model for `aitown setup`.
type Model struct {
	ctx    context.Context
	env    setup.Env
	deps   Deps
	styles Styles

	width  int
	height int

	screen        Screen
	snapshot      setup.Snapshot
	state         setup.State
	selectedPhase int
	progress      progress.Model

	statusMsg string
	errMsg    string

	// Ephemeral in-memory tokens (never persisted or printed).
	tokens Tokens

	// Generated files review state.
	changes      []setup.FileChange
	fileCursor   int
	diffViewport viewport.Model
	confirmApply bool
	hasConflict  bool
	awaitForce   bool
	forceInput   textinput.Model

	// Secret-entry form state.
	secretForm *huh.Form
	// Heap-allocated so the huh form (which binds by pointer) and every value copy of Model share one buffer.
	hostingerBuf  *string
	cloudflareBuf *string

	// SSH host-key fingerprint confirmation state.
	fpRole  string
	fpInput textinput.Model
}

// NewModel creates a ready-to-run Model from an initial Snapshot and State.
func NewModel(ctx context.Context, env setup.Env, snap setup.Snapshot, st setup.State, deps Deps, noColor bool) Model {
	if deps.Inspect == nil {
		deps = DefaultDeps()
	}
	styles := NewStyles(noColor)

	forceTi := textinput.New()
	forceTi.Placeholder = "Type FORCE to overwrite conflicting files"
	forceTi.CharLimit = 16
	forceTi.Width = 44

	fpTi := textinput.New()
	fpTi.Placeholder = "SHA256:..."
	fpTi.CharLimit = 128
	fpTi.Width = 56

	vp := viewport.New(60, 14)

	m := Model{
		ctx:          ctx,
		env:          env,
		deps:         deps,
		styles:       styles,
		width:        100,
		height:       30,
		screen:       ScreenOverview,
		snapshot:     snap,
		state:        st,
		progress:     newProgressBar(noColor, 26),
		diffViewport: vp,
		forceInput:   forceTi,
		fpRole:       "hub",
		fpInput:      fpTi,
	}
	return m
}

// Tokens returns the in-memory tokens collected during the session.
func (m Model) Tokens() Tokens {
	return m.tokens
}

// Screen returns the currently active screen.
func (m Model) Screen() Screen {
	return m.screen
}

// State returns the current setup state.
func (m Model) State() setup.State {
	return m.state
}

// Init implements tea.Model.
func (m Model) Init() tea.Cmd {
	return nil
}

// Update implements tea.Model.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.resizeComponents()
		if m.screen == ScreenSecrets && m.secretForm != nil {
			updated, cmd := m.secretForm.Update(msg)
			if f, ok := updated.(*huh.Form); ok {
				m.secretForm = f
			}
			return m, cmd
		}
		return m, nil

	case refreshMsg:
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			return m, nil
		}
		m.snapshot = msg.snapshot
		m.state = msg.state
		if m.selectedPhase >= len(m.snapshot.Phases) && len(m.snapshot.Phases) > 0 {
			m.selectedPhase = len(m.snapshot.Phases) - 1
		}
		m.errMsg = ""
		m.statusMsg = "State refreshed."
		return m, nil
	}

	switch m.screen {
	case ScreenSecrets:
		return m.updateSecrets(msg)
	case ScreenFiles:
		return m.updateFiles(msg)
	case ScreenFingerprint:
		return m.updateFingerprint(msg)
	default:
		return m.updateOverview(msg)
	}
}

func (m *Model) resizeComponents() {
	sidebarW := 30
	if m.width < 80 {
		sidebarW = 24
	}
	m.progress.Width = sidebarW - 6
	mainW := m.width - sidebarW - 8
	if mainW < 30 {
		mainW = 30
	}
	vpH := m.height - 16
	if vpH < 6 {
		vpH = 6
	}
	m.diffViewport.Width = mainW
	m.diffViewport.Height = vpH
}

func (m Model) updateOverview(msg tea.Msg) (tea.Model, tea.Cmd) {
	key, ok := msg.(tea.KeyMsg)
	if !ok {
		return m, nil
	}

	switch key.String() {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "up", "k":
		if m.selectedPhase > 0 {
			m.selectedPhase--
		}
		m.errMsg = ""
		return m, nil
	case "down", "j":
		if m.selectedPhase < len(m.snapshot.Phases)-1 {
			m.selectedPhase++
		}
		m.errMsg = ""
		return m, nil
	case "r":
		return m, m.refreshCmd()
	case "enter", "g":
		return m.openFilesScreen()
	case "t":
		return m.openSecretsScreen()
	case "f":
		return m.openFingerprintScreen()
	}
	return m, nil
}

func (m Model) refreshCmd() tea.Cmd {
	ctx := m.ctx
	env := m.env
	deps := m.deps
	return func() tea.Msg {
		st, err := deps.LoadState(deps.StatePath(env.ConfigPath))
		if err != nil {
			return refreshMsg{err: err}
		}
		snap, err := deps.Inspect(ctx, env, st)
		if err != nil {
			return refreshMsg{err: err}
		}
		return refreshMsg{snapshot: snap, state: st}
	}
}

func (m Model) openFilesScreen() (tea.Model, tea.Cmd) {
	changes, err := m.deps.Render(m.env, setup.Options{})
	if err != nil {
		m.errMsg = fmt.Sprintf("render failed: %v", err)
		return m, nil
	}
	m.changes = changes
	m.fileCursor = 0
	m.confirmApply = false
	m.awaitForce = false
	m.forceInput.SetValue("")
	m.forceInput.Blur()
	m.hasConflict = false
	for _, c := range changes {
		if c.Action == setup.ActionConflict {
			m.hasConflict = true
			break
		}
	}
	m.errMsg = ""
	m.statusMsg = ""
	m.screen = ScreenFiles
	m.syncDiffViewport()
	return m, nil
}

func (m *Model) syncDiffViewport() {
	if len(m.changes) == 0 {
		m.diffViewport.SetContent("No generated files.")
		return
	}
	if m.fileCursor >= len(m.changes) {
		m.fileCursor = len(m.changes) - 1
	}
	c := m.changes[m.fileCursor]
	var content string
	switch c.Action {
	case setup.ActionUnchanged:
		content = "(unchanged on disk)"
	case setup.ActionCreate:
		content = string(c.Content)
	default:
		if c.Diff != "" {
			content = c.Diff
		} else {
			content = string(c.Content)
		}
	}
	m.diffViewport.SetContent(content)
	m.diffViewport.GotoTop()
}

func (m Model) updateFiles(msg tea.Msg) (tea.Model, tea.Cmd) {
	key, ok := msg.(tea.KeyMsg)
	if !ok {
		var cmd tea.Cmd
		m.diffViewport, cmd = m.diffViewport.Update(msg)
		return m, cmd
	}

	if m.awaitForce {
		switch key.String() {
		case "esc":
			m.awaitForce = false
			m.forceInput.SetValue("")
			m.forceInput.Blur()
			m.statusMsg = "Force overwrite cancelled."
			return m, nil
		case "enter":
			if strings.TrimSpace(m.forceInput.Value()) != "FORCE" {
				m.errMsg = "Type FORCE exactly to overwrite conflicting unmanaged files."
				return m, nil
			}
			if err := m.deps.Apply(m.changes, setup.Options{Force: true}); err != nil {
				m.errMsg = fmt.Sprintf("apply failed: %v", err)
				return m, nil
			}
			m.awaitForce = false
			m.forceInput.SetValue("")
			m.forceInput.Blur()
			m.screen = ScreenOverview
			m.errMsg = ""
			m.statusMsg = "Generated files applied (Force)."
			return m, m.refreshCmd()
		default:
			var cmd tea.Cmd
			m.forceInput, cmd = m.forceInput.Update(msg)
			return m, cmd
		}
	}

	if m.confirmApply {
		switch key.String() {
		case "y", "Y":
			if err := m.deps.Apply(m.changes, setup.Options{Force: false}); err != nil {
				m.errMsg = fmt.Sprintf("apply failed: %v", err)
				m.confirmApply = false
				return m, nil
			}
			m.confirmApply = false
			m.screen = ScreenOverview
			m.errMsg = ""
			m.statusMsg = "Generated files applied."
			return m, m.refreshCmd()
		case "n", "N", "esc":
			m.confirmApply = false
			m.statusMsg = "Apply cancelled."
			return m, nil
		}
		return m, nil
	}

	switch key.String() {
	case "esc", "q":
		m.screen = ScreenOverview
		m.errMsg = ""
		return m, nil
	case "up", "k":
		if m.fileCursor > 0 {
			m.fileCursor--
			m.syncDiffViewport()
		}
		return m, nil
	case "down", "j":
		if m.fileCursor < len(m.changes)-1 {
			m.fileCursor++
			m.syncDiffViewport()
		}
		return m, nil
	case "pgup", "pgdown":
		var cmd tea.Cmd
		m.diffViewport, cmd = m.diffViewport.Update(msg)
		return m, cmd
	case "a", "enter":
		if !hasPendingChanges(m.changes) {
			m.statusMsg = "All generated files are already up to date."
			return m, nil
		}
		if m.hasConflict {
			m.awaitForce = true
			m.forceInput.SetValue("")
			m.forceInput.Focus()
			m.errMsg = ""
			return m, nil
		}
		m.confirmApply = true
		m.errMsg = ""
		return m, nil
	}

	var cmd tea.Cmd
	m.diffViewport, cmd = m.diffViewport.Update(msg)
	return m, cmd
}

func hasPendingChanges(changes []setup.FileChange) bool {
	for _, c := range changes {
		if c.Action != setup.ActionUnchanged {
			return true
		}
	}
	return false
}

func (m Model) openSecretsScreen() (tea.Model, tea.Cmd) {
	m.hostingerBuf, m.cloudflareBuf = new(string), new(string)
	m.errMsg = ""
	m.statusMsg = ""

	theme := huh.ThemeCharm()
	if m.styles.NoColor {
		theme = huh.ThemeBase()
	}

	hostingerInput := huh.NewInput().
		Title("Hostinger API Token").
		Description("Kept in memory only; never written to disk or logged.").
		Placeholder("Enter Hostinger API token (leave blank to skip)").
		EchoMode(huh.EchoModePassword).
		Value(m.hostingerBuf)

	cloudflareInput := huh.NewInput().
		Title("Cloudflare API Token").
		Description("Kept in memory only; never written to disk or logged.").
		Placeholder("Enter Cloudflare API token (leave blank to skip)").
		EchoMode(huh.EchoModePassword).
		Value(m.cloudflareBuf)

	form := huh.NewForm(huh.NewGroup(hostingerInput, cloudflareInput)).
		WithTheme(theme).
		WithShowHelp(true)

	m.secretForm = form
	m.screen = ScreenSecrets
	return m, form.Init()
}

func (m Model) updateSecrets(msg tea.Msg) (tea.Model, tea.Cmd) {
	if key, ok := msg.(tea.KeyMsg); ok && key.String() == "esc" {
		m.scrubBuffers()
		m.secretForm = nil
		m.screen = ScreenOverview
		m.statusMsg = "Token entry cancelled."
		return m, nil
	}

	if m.secretForm == nil {
		m.screen = ScreenOverview
		return m, nil
	}

	updated, cmd := m.secretForm.Update(msg)
	if f, ok := updated.(*huh.Form); ok {
		m.secretForm = f
	}

	switch m.secretForm.State {
	case huh.StateCompleted:
		if strings.TrimSpace(*m.hostingerBuf) != "" {
			m.tokens.Hostinger = *m.hostingerBuf
		}
		if strings.TrimSpace(*m.cloudflareBuf) != "" {
			m.tokens.Cloudflare = *m.cloudflareBuf
		}
		// Immediately scrub temporary form buffers from memory.
		m.scrubBuffers()
		m.secretForm = nil
		m.screen = ScreenOverview
		m.errMsg = ""
		m.statusMsg = "API tokens updated in memory only."
		return m, nil

	case huh.StateAborted:
		m.scrubBuffers()
		m.secretForm = nil
		m.screen = ScreenOverview
		m.statusMsg = "Token entry cancelled."
		return m, nil
	}

	return m, cmd
}

func (m Model) openFingerprintScreen() (tea.Model, tea.Cmd) {
	m.errMsg = ""
	m.statusMsg = ""
	m.fpInput.SetValue("")
	m.fpInput.Focus()
	m.screen = ScreenFingerprint
	return m, nil
}

func (m Model) updateFingerprint(msg tea.Msg) (tea.Model, tea.Cmd) {
	key, ok := msg.(tea.KeyMsg)
	if !ok {
		var cmd tea.Cmd
		m.fpInput, cmd = m.fpInput.Update(msg)
		return m, cmd
	}

	switch key.String() {
	case "esc":
		m.fpInput.SetValue("")
		m.fpInput.Blur()
		m.screen = ScreenOverview
		m.errMsg = ""
		return m, nil
	case "tab":
		if m.fpRole == "hub" {
			m.fpRole = "spoke"
		} else {
			m.fpRole = "hub"
		}
		m.errMsg = ""
		return m, nil
	case "enter":
		fp := strings.TrimSpace(m.fpInput.Value())
		if !strings.HasPrefix(fp, "SHA256:") || len(fp) <= len("SHA256:") {
			m.errMsg = "Enter the full SSH host-key fingerprint starting with SHA256: from your provider console."
			return m, nil
		}
		if m.state.FingerprintsTrusted == nil {
			m.state.FingerprintsTrusted = make(map[string]string)
		}
		m.state.FingerprintsTrusted[m.fpRole] = fp
		if err := m.deps.SaveState(m.deps.StatePath(m.env.ConfigPath), m.state); err != nil {
			m.errMsg = fmt.Sprintf("save state failed: %v", err)
			return m, nil
		}
		m.fpInput.SetValue("")
		m.fpInput.Blur()
		m.screen = ScreenOverview
		m.errMsg = ""
		m.statusMsg = fmt.Sprintf("Trusted %s SSH fingerprint recorded.", m.fpRole)
		return m, m.refreshCmd()
	}

	var cmd tea.Cmd
	m.fpInput, cmd = m.fpInput.Update(msg)
	return m, cmd
}

// View implements tea.Model.
func (m Model) View() string {
	var body string
	switch m.screen {
	case ScreenFiles:
		body = m.viewFiles()
	case ScreenSecrets:
		body = m.viewSecrets()
	case ScreenFingerprint:
		body = m.viewFingerprint()
	default:
		body = m.viewOverview()
	}

	header := m.styles.Header.Render("aitown setup — Interactive Bring-Up")
	footer := m.viewFooter()

	parts := []string{header, body}
	if m.errMsg != "" {
		parts = append(parts, m.styles.Error.Render("Error: "+m.errMsg))
	} else if m.statusMsg != "" {
		parts = append(parts, m.styles.Success.Render(m.statusMsg))
	}
	parts = append(parts, footer)

	return m.styles.App.Render(lipgloss.JoinVertical(lipgloss.Left, parts...))
}

func (m Model) viewOverview() string {
	sidebar := m.viewSidebar()
	main := m.viewPhaseDetails()
	return lipgloss.JoinHorizontal(lipgloss.Top, sidebar, main)
}

func (m Model) viewSidebar() string {
	sidebarW := 30
	if m.width < 80 {
		sidebarW = 24
	}

	var lines []string
	lines = append(lines, m.styles.CheckTitle.Render("Phases"))
	lines = append(lines, "")

	doneCount := 0
	for i, p := range m.snapshot.Phases {
		st := phaseStatus(p)
		if st == setup.StatusDone {
			doneCount++
		}
		glyph := m.styles.statusGlyph(st)
		label := p.Title
		if label == "" {
			label = string(p.ID)
		}
		line := fmt.Sprintf("%s %s", glyph, label)
		if i == m.selectedPhase {
			line = m.styles.PhaseActive.Render("> " + line)
		} else {
			line = m.styles.PhaseItem.Render("  " + line)
		}
		lines = append(lines, line)
	}

	lines = append(lines, "")
	pct := 0.0
	if len(m.snapshot.Phases) > 0 {
		pct = float64(doneCount) / float64(len(m.snapshot.Phases))
	}
	lines = append(lines, m.progress.ViewAs(pct))
	lines = append(lines, m.styles.Muted.Render(fmt.Sprintf("%d/%d phases done", doneCount, len(m.snapshot.Phases))))

	return m.styles.Sidebar.Width(sidebarW).Render(strings.Join(lines, "\n"))
}

func phaseStatus(p setup.Phase) setup.Status {
	if len(p.Checks) == 0 {
		return setup.StatusPending
	}
	hasPending := false
	hasBlocked := false
	for _, c := range p.Checks {
		if c.Status == setup.StatusAttention {
			return setup.StatusAttention
		}
		if c.Status == setup.StatusPending {
			hasPending = true
		}
		if c.Status == setup.StatusBlocked {
			hasBlocked = true
		}
	}
	if hasPending {
		return setup.StatusPending
	}
	if hasBlocked {
		return setup.StatusBlocked
	}
	return setup.StatusDone
}

func (m Model) viewPhaseDetails() string {
	sidebarW := 30
	if m.width < 80 {
		sidebarW = 24
	}
	mainW := m.width - sidebarW - 8
	if mainW < 36 {
		mainW = 36
	}

	var lines []string
	if len(m.snapshot.Phases) == 0 {
		lines = append(lines, m.styles.Muted.Render("No phases loaded."))
	} else {
		p := m.snapshot.Phases[m.selectedPhase]
		title := p.Title
		if title == "" {
			title = string(p.ID)
		}
		lines = append(lines, m.styles.CheckTitle.Render(fmt.Sprintf("Phase: %s (%s)", title, p.ID)))
		lines = append(lines, "")

		for _, c := range p.Checks {
			glyph := m.styles.statusGlyph(c.Status)
			lines = append(lines, fmt.Sprintf("%s %s", glyph, m.styles.CheckTitle.Render(c.Title)))
			if c.Detail != "" {
				lines = append(lines, "    "+m.styles.CheckDetail.Render(c.Detail))
			}
			if c.Hint != "" && c.Status != setup.StatusDone {
				lines = append(lines, "    "+m.styles.CheckHint.Render("Hint: "+c.Hint))
			}
			lines = append(lines, "")
		}
	}

	lines = append(lines, m.styles.Muted.Render("Session Tokens (in-memory only):"))
	lines = append(lines, fmt.Sprintf("  Hostinger:  %s", m.maskToken(m.tokens.Hostinger)))
	lines = append(lines, fmt.Sprintf("  Cloudflare: %s", m.maskToken(m.tokens.Cloudflare)))

	return m.styles.Main.Width(mainW).Render(strings.Join(lines, "\n"))
}

func (m Model) maskToken(val string) string {
	if strings.TrimSpace(val) == "" {
		return m.styles.Muted.Render("(not set)")
	}
	return m.styles.SecretMask.Render("••••••• (set)")
}

func (m Model) viewFiles() string {
	var lines []string
	lines = append(lines, m.styles.CheckTitle.Render("Generated Files Review (terraform.tfvars, .sops.yaml)"))
	lines = append(lines, "")

	for i, c := range m.changes {
		prefix := "  "
		if i == m.fileCursor {
			prefix = "> "
		}
		badge := string(c.Action)
		switch c.Action {
		case setup.ActionConflict:
			badge = m.styles.Warning.Render("CONFLICT")
		case setup.ActionCreate:
			badge = m.styles.Success.Render("create")
		case setup.ActionUpdate:
			badge = m.styles.GlyphPending.Render("update")
		case setup.ActionUnchanged:
			badge = m.styles.Muted.Render("unchanged")
		}
		lines = append(lines, fmt.Sprintf("%s[%s] %s", prefix, badge, c.Path))
	}

	lines = append(lines, "")
	lines = append(lines, m.styles.DiffHeader.Render("Diff / Content Preview:"))
	lines = append(lines, m.diffViewport.View())
	lines = append(lines, "")

	if m.hasConflict {
		lines = append(lines, m.styles.Warning.Render("WARNING: One or more files exist without the 'managed by aitown' header (ActionConflict)."))
	}

	if m.awaitForce {
		lines = append(lines, m.styles.Warning.Render("Type FORCE and press Enter to overwrite conflicting unmanaged files (Esc to cancel):"))
		lines = append(lines, m.forceInput.View())
	} else if m.confirmApply {
		lines = append(lines, m.styles.Warning.Render("Apply generated files to disk? Press 'y' to confirm, 'n' or Esc to cancel."))
	} else if hasPendingChanges(m.changes) {
		lines = append(lines, m.styles.Muted.Render("Press 'a' or Enter to apply changes, Esc to return."))
	} else {
		lines = append(lines, m.styles.Muted.Render("All files are up to date. Press Esc to return."))
	}

	w := m.width - 6
	if w < 40 {
		w = 40
	}
	return m.styles.Main.Width(w).Render(strings.Join(lines, "\n"))
}

func (m Model) viewSecrets() string {
	var lines []string
	lines = append(lines, m.styles.CheckTitle.Render("Ephemeral API Token Entry"))
	lines = append(lines, m.styles.Muted.Render("Tokens stay in memory only and are never written to disk, logged, or echoed."))
	lines = append(lines, "")
	if m.secretForm != nil {
		lines = append(lines, m.secretForm.View())
	}
	w := m.width - 6
	if w < 40 {
		w = 40
	}
	return m.styles.Main.Width(w).Render(strings.Join(lines, "\n"))
}

func (m Model) viewFingerprint() string {
	var lines []string
	lines = append(lines, m.styles.CheckTitle.Render("SSH Host-Key Fingerprint Confirmation"))
	lines = append(lines, m.styles.Muted.Render("Type the exact SHA256:... fingerprint shown in your VPS provider console. Never auto-confirmed."))
	lines = append(lines, "")
	lines = append(lines, fmt.Sprintf("Target role (Tab to switch): %s", m.styles.PhaseActive.Render(m.fpRole)))
	if existing, ok := m.state.FingerprintsTrusted[m.fpRole]; ok && existing != "" {
		lines = append(lines, m.styles.Muted.Render("Currently trusted: "+existing))
	} else {
		lines = append(lines, m.styles.Muted.Render("Currently trusted: (none)"))
	}
	lines = append(lines, "")
	lines = append(lines, m.fpInput.View())
	lines = append(lines, "")
	lines = append(lines, m.styles.Muted.Render("Press Enter to confirm, Tab to switch hub/spoke, Esc to cancel."))

	w := m.width - 6
	if w < 40 {
		w = 40
	}
	return m.styles.Main.Width(w).Render(strings.Join(lines, "\n"))
}

func (m Model) viewFooter() string {
	switch m.screen {
	case ScreenFiles:
		return m.styles.Footer.Render("↑/↓ select file • pgup/pgdn scroll diff • a/enter apply • esc back")
	case ScreenSecrets:
		return m.styles.Footer.Render("enter next/submit • esc cancel (tokens stay in memory only)")
	case ScreenFingerprint:
		return m.styles.Footer.Render("tab switch hub/spoke • enter confirm fingerprint • esc cancel")
	default:
		return m.styles.Footer.Render("↑/↓ phases • enter/g generated files • t tokens • f fingerprint • r refresh • q quit")
	}
}

// scrubBuffers wipes the shared form buffers and drops them; the tokens themselves live only in m.tokens.
func (m *Model) scrubBuffers() {
	if m.hostingerBuf != nil {
		*m.hostingerBuf = ""
	}
	if m.cloudflareBuf != nil {
		*m.cloudflareBuf = ""
	}
	m.hostingerBuf, m.cloudflareBuf = nil, nil
}
