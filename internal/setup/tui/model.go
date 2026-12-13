package tui

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/huh"

	"github.com/daviholandas/riseon.aitown/internal/setup"
)

// Deps injects side-effecting dependencies for pure unit testing.
type Deps struct {
	Inspect   func(ctx context.Context, env setup.Env, st setup.State) (setup.Snapshot, error)
	Runner    setup.Runner
	LoadState func(path string) (setup.State, error)
}

type screen int

const (
	screenPhase screen = iota
	screenForm
	screenRun
	screenApproval
	screenHelp
)

type menuItem struct {
	isContinue bool
	title      string
	action     setup.Action
}

type formBinding struct {
	input setup.Input
	buf   *string
}

func (b formBinding) String() string {
	if b.input.Secret {
		return fmt.Sprintf("formBinding{key:%q, value:[REDACTED]}", b.input.Key)
	}
	val := ""
	if b.buf != nil {
		val = *b.buf
	}
	return fmt.Sprintf("formBinding{key:%q, value:%q}", b.input.Key, val)
}

func (b formBinding) GoString() string { return b.String() }

type secretRequest struct {
	req setup.RunRequest
}

func (r *secretRequest) String() string {
	if r == nil {
		return "<nil>"
	}
	return fmt.Sprintf("RunRequest{ActionID:%q, Values:[REDACTED]}", r.req.ActionID)
}

func (r *secretRequest) GoString() string { return r.String() }

type runOutcome struct {
	res setup.Result
	err error
}

type runEventMsg struct {
	ev     setup.Event
	ch     <-chan setup.Event
	doneCh <-chan runOutcome
}

type runFinishedMsg struct {
	res setup.Result
	err error
}

// Model is the Bubble Tea model for `aitown configure`.
type Model struct {
	ctx    context.Context
	env    setup.Env
	state  setup.State
	snap   setup.Snapshot
	deps   Deps
	styles styles

	width  int
	height int

	screen       screen
	prevScreen   screen
	phaseIdx     int
	menu         []menuItem
	cursor       int
	toast        string
	disabledMsg  string
	activeAction setup.Action

	form         *huh.Form
	formBindings []formBinding

	spinner    spinner.Model
	viewport   viewport.Model
	runStep    string
	runLines   []string
	runErr     error
	runCancel  context.CancelFunc
	cancelling bool
	lastReq    *secretRequest

	approval       *setup.Approval
	approvalCursor int
}

// NewModel constructs a Model starting on the first incomplete phase.
func NewModel(ctx context.Context, env setup.Env, st setup.State, snap setup.Snapshot, deps Deps) Model {
	if ctx == nil {
		ctx = context.Background()
	}
	s := newStyles()
	sp := spinner.New()
	sp.Spinner = spinner.Dot
	sp.Style = s.accentBold

	vp := viewport.New(72, 10)

	m := Model{
		ctx:      ctx,
		env:      env,
		state:    st,
		snap:     snap,
		deps:     deps,
		styles:   s,
		width:    80,
		height:   24,
		screen:   screenPhase,
		phaseIdx: firstIncompletePhase(snap),
		spinner:  sp,
		viewport: vp,
	}
	m.rebuildMenu()
	return m
}

// String redacts any secret-bearing state from formatted output.
func (m Model) String() string {
	return fmt.Sprintf("tui.Model{screen:%d, phaseIdx:%d, activeAction:%q}", m.screen, m.phaseIdx, m.activeAction.ID)
}

// GoString redacts any secret-bearing state from %#v formatted output.
func (m Model) GoString() string { return m.String() }

func firstIncompletePhase(snap setup.Snapshot) int {
	for i, p := range snap.Phases {
		if !phaseAllDone(p) {
			return i
		}
	}
	return 0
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
		if m.form != nil {
			m.form.WithWidth(m.cardInnerWidth())
		}
		m.resizeViewport()
		return m, nil

	case spinner.TickMsg:
		if m.screen == screenRun && m.runErr == nil {
			var cmd tea.Cmd
			m.spinner, cmd = m.spinner.Update(msg)
			return m, cmd
		}
		return m, nil

	case runEventMsg:
		if msg.ev.Step != "" {
			m.runStep = msg.ev.Step
		}
		if msg.ev.Line != "" {
			m.runLines = append(m.runLines, msg.ev.Line)
			m.viewport.SetContent(strings.Join(m.runLines, "\n"))
			m.viewport.GotoBottom()
		}
		return m, waitForRunMsg(msg.ch, msg.doneCh)

	case runFinishedMsg:
		m.runCancel = nil
		m.cancelling = false
		if msg.err != nil {
			if errors.Is(msg.err, context.Canceled) {
				m.wipeLastReq()
				m.screen = screenPhase
				m.toast = "Cancelled."
				return m, nil
			}
			m.runErr = msg.err
			return m, nil
		}
		if msg.res.Approval != nil {
			m.approval = msg.res.Approval
			m.approvalCursor = 1 // Default to Cancel.
			m.screen = screenApproval
			return m, nil
		}
		m.wipeLastReq()
		m.toast = formatToast(msg.res)
		m.disabledMsg = ""
		m.refreshAfterSuccess()
		m.screen = screenPhase
		return m, nil
	}

	if m.screen == screenForm && m.form != nil {
		return m.updateForm(msg)
	}

	key, ok := msg.(tea.KeyMsg)
	if !ok {
		return m, nil
	}

	switch m.screen {
	case screenHelp:
		switch key.String() {
		case "esc", "?", "q", "ctrl+c":
			m.screen = m.prevScreen
		}
		return m, nil

	case screenRun:
		return m.updateRunKey(key)

	case screenApproval:
		return m.updateApprovalKey(key)

	default:
		return m.updatePhaseKey(key)
	}
}

func (m Model) updatePhaseKey(key tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch key.String() {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "?":
		m.prevScreen = screenPhase
		m.screen = screenHelp
		return m, nil
	case "left", "shift+tab":
		if m.phaseIdx > 0 {
			m.phaseIdx--
			m.toast = ""
			m.disabledMsg = ""
			m.rebuildMenu()
		}
		return m, nil
	case "right", "tab":
		if m.phaseIdx+1 < len(m.snap.Phases) {
			m.phaseIdx++
			m.toast = ""
			m.disabledMsg = ""
			m.rebuildMenu()
		}
		return m, nil
	case "up":
		if len(m.menu) > 0 {
			m.cursor--
			if m.cursor < 0 {
				m.cursor = len(m.menu) - 1
			}
			m.disabledMsg = ""
		}
		return m, nil
	case "down":
		if len(m.menu) > 0 {
			m.cursor = (m.cursor + 1) % len(m.menu)
			m.disabledMsg = ""
		}
		return m, nil
	case "enter":
		if len(m.menu) == 0 || m.cursor < 0 || m.cursor >= len(m.menu) {
			return m, nil
		}
		item := m.menu[m.cursor]
		if item.isContinue {
			if m.phaseIdx+1 < len(m.snap.Phases) {
				m.phaseIdx++
				m.toast = ""
				m.disabledMsg = ""
				m.rebuildMenu()
			}
			return m, nil
		}
		if item.action.Disabled != "" {
			m.disabledMsg = item.action.Disabled
			return m, nil
		}
		return m.startAction(item.action)
	}
	return m, nil
}

func (m Model) updateForm(msg tea.Msg) (tea.Model, tea.Cmd) {
	if key, ok := msg.(tea.KeyMsg); ok {
		if key.String() == "esc" || key.String() == "ctrl+c" {
			m.wipeFormSecrets()
			m.form = nil
			m.formBindings = nil
			m.screen = screenPhase
			return m, nil
		}
	}

	nextForm, cmd := m.form.Update(msg)
	if f, ok := nextForm.(*huh.Form); ok {
		m.form = f
	}

	if m.form.State == huh.StateAborted {
		m.wipeFormSecrets()
		m.form = nil
		m.formBindings = nil
		m.screen = screenPhase
		return m, nil
	}

	if m.form.State == huh.StateCompleted {
		req := setup.RunRequest{
			ActionID: m.activeAction.ID,
			Values:   make(map[string]string, len(m.formBindings)),
		}
		for _, b := range m.formBindings {
			if b.buf != nil {
				req.Values[b.input.Key] = *b.buf
			}
		}
		m.wipeFormSecrets()
		m.form = nil
		m.formBindings = nil
		return m.startRun(req)
	}

	return m, cmd
}

func (m Model) updateRunKey(key tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.runErr != nil {
		switch key.String() {
		case "r":
			if m.lastReq != nil {
				req := m.lastReq.req
				return m.startRun(req)
			}
		case "esc":
			m.wipeLastReq()
			m.runErr = nil
			m.screen = screenPhase
			return m, nil
		case "q", "ctrl+c":
			m.wipeLastReq()
			return m, tea.Quit
		}
		return m, nil
	}

	switch key.String() {
	case "esc", "ctrl+c":
		if m.runCancel != nil && !m.cancelling {
			m.cancelling = true
			m.runCancel()
		}
		return m, nil
	case "up", "down", "pgup", "pgdown":
		var cmd tea.Cmd
		m.viewport, cmd = m.viewport.Update(key)
		return m, cmd
	}
	return m, nil
}

func (m Model) updateApprovalKey(key tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch key.String() {
	case "up", "down", "tab", "shift+tab":
		m.approvalCursor = 1 - m.approvalCursor
		return m, nil
	case "esc":
		m.wipeLastReq()
		m.approval = nil
		m.screen = screenPhase
		return m, nil
	case "enter":
		if m.approvalCursor == 0 && m.approval != nil && m.lastReq != nil {
			req := m.lastReq.req
			req.Approve = m.approval.Hash
			m.approval = nil
			return m.startRun(req)
		}
		m.wipeLastReq()
		m.approval = nil
		m.screen = screenPhase
		return m, nil
	}
	return m, nil
}

func (m Model) startAction(action setup.Action) (Model, tea.Cmd) {
	m.activeAction = action
	m.toast = ""
	m.disabledMsg = ""

	if len(action.Inputs) == 0 {
		return m.startRun(setup.RunRequest{ActionID: action.ID})
	}

	bindings := make([]formBinding, 0, len(action.Inputs))
	fields := make([]huh.Field, 0, len(action.Inputs))
	for _, in := range action.Inputs {
		inCopy := in
		buf := new(string)
		if !inCopy.Secret && inCopy.Default != "" {
			*buf = inCopy.Default
		}
		bindings = append(bindings, formBinding{input: inCopy, buf: buf})

		field := huh.NewInput().
			Key(inCopy.Key).
			Title(inCopy.Label).
			Description(inCopy.Help).
			Value(buf).
			Validate(func(v string) error {
				return validateInput(inCopy, v)
			})
		if inCopy.Secret {
			field = field.EchoMode(huh.EchoModePassword)
		}
		fields = append(fields, field)
	}

	form := huh.NewForm(huh.NewGroup(fields...)).
		WithWidth(m.cardInnerWidth()).
		WithShowHelp(false)

	m.form = form
	m.formBindings = bindings
	m.screen = screenForm
	return m, m.form.Init()
}

func (m Model) startRun(req setup.RunRequest) (Model, tea.Cmd) {
	if m.deps.Runner == nil {
		m.runErr = errors.New("no action runner configured")
		m.screen = screenRun
		return m, nil
	}
	m.lastReq = &secretRequest{req: req}
	m.screen = screenRun
	m.runErr = nil
	m.runStep = m.activeAction.Title
	m.runLines = nil
	m.cancelling = false
	m.viewport.SetContent("")
	m.resizeViewport()

	runCtx, cancel := context.WithCancel(m.ctx)
	m.runCancel = cancel

	ch := make(chan setup.Event, 32)
	doneCh := make(chan runOutcome, 1)
	runner := m.deps.Runner

	go func() {
		res, err := runner.Run(runCtx, req, func(ev setup.Event) {
			select {
			case ch <- ev:
			case <-runCtx.Done():
			}
		})
		close(ch)
		doneCh <- runOutcome{res: res, err: err}
	}()

	return m, tea.Batch(m.spinner.Tick, waitForRunMsg(ch, doneCh))
}

func waitForRunMsg(ch <-chan setup.Event, doneCh <-chan runOutcome) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			out := <-doneCh
			return runFinishedMsg{res: out.res, err: out.err}
		}
		return runEventMsg{ev: ev, ch: ch, doneCh: doneCh}
	}
}

func (m *Model) wipeFormSecrets() {
	for _, b := range m.formBindings {
		if b.input.Secret && b.buf != nil {
			*b.buf = ""
		}
	}
}

func (m *Model) wipeLastReq() {
	if m.lastReq != nil {
		m.lastReq.req.Values = nil
		m.lastReq.req.Approve = ""
		m.lastReq = nil
	}
}

func (m *Model) rebuildMenu() {
	m.menu = nil
	m.cursor = 0
	if len(m.snap.Phases) == 0 || m.phaseIdx < 0 || m.phaseIdx >= len(m.snap.Phases) {
		return
	}
	phase := m.snap.Phases[m.phaseIdx]
	if phaseAllDone(phase) && m.phaseIdx+1 < len(m.snap.Phases) {
		next := m.snap.Phases[m.phaseIdx+1]
		m.menu = append(m.menu, menuItem{
			isContinue: true,
			title:      "Continue to " + phaseShortLabel(next.ID),
		})
	}
	if m.deps.Runner == nil {
		return
	}
	actions := m.deps.Runner.Actions(phase.ID, m.snap)
	ordered := make([]setup.Action, len(actions))
	copy(ordered, actions)
	sort.SliceStable(ordered, func(i, j int) bool {
		return ordered[i].Recommended && !ordered[j].Recommended
	})
	for _, a := range ordered {
		// The guided path has a single deployment approval. Individual remote
		// operations are maintenance commands, never a shortcut in the menu.
		switch a.ID {
		case "hub.host-init", "hub.sync", "hub.install-tools", "hub.secrets", "hub.bring-up", "spoke.host-init", "spoke.sync", "spoke.install-tools", "spoke.provision", "spoke.secrets", "tailnet.join", "tailnet.switch":
			continue
		}
		m.menu = append(m.menu, menuItem{action: a})
	}
}

func (m *Model) refreshAfterSuccess() {
	// The runner is the only writer of the progress file: reload it, never write it from here.
	if m.deps.LoadState != nil && m.env.ConfigPath != "" {
		if st, err := m.deps.LoadState(setup.StatePath(m.env.ConfigPath)); err == nil {
			m.state = st
		}
	}
	if m.deps.Inspect != nil {
		if snap, err := m.deps.Inspect(m.ctx, m.env, m.state); err == nil {
			m.snap = snap
		}
	}
	m.rebuildMenu()
}

func (m *Model) resizeViewport() {
	w := m.cardInnerWidth()
	h := m.height - 14
	if h < 4 {
		h = 4
	}
	if h > 16 {
		h = 16
	}
	m.viewport.Width = w
	m.viewport.Height = h
}

func formatToast(res setup.Result) string {
	if res.Message == "" {
		return res.NextHint
	}
	if res.NextHint == "" {
		return res.Message
	}
	return res.Message + " — " + res.NextHint
}

// View implements tea.Model.
func (m Model) View() string {
	w := m.width
	if w <= 0 {
		w = 80
	}

	header := renderHeader(w, m.phaseIdx, m.snap.Phases, m.styles)
	stepper := renderStepper(w, m.phaseIdx, m.snap.Phases, m.styles)
	rule := renderRule(w, m.styles)

	var body string
	switch m.screen {
	case screenForm:
		body = m.renderFormScreen()
	case screenRun:
		body = m.renderRunScreen()
	case screenApproval:
		body = m.renderApprovalScreen()
	case screenHelp:
		body = m.renderHelpScreen()
	default:
		body = m.renderPhaseScreen()
	}

	card := m.renderCard(body)
	footer := renderFooter(w, m.styles)

	out := strings.Join([]string{header, stepper, rule, card, footer}, "\n")
	return clampLines(out, w)
}
