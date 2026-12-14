package tui

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/daviholandas/riseon.aitown/internal/setup"
)

type fakeRunner struct {
	mu      sync.Mutex
	actions map[setup.PhaseID][]setup.Action
	calls   []setup.RunRequest
	runFn   func(ctx context.Context, req setup.RunRequest, emit func(setup.Event)) (setup.Result, error)
}

func (f *fakeRunner) Actions(phase setup.PhaseID, _ setup.Snapshot) []setup.Action {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.actions[phase]
}

func (f *fakeRunner) Run(ctx context.Context, req setup.RunRequest, emit func(setup.Event)) (setup.Result, error) {
	f.mu.Lock()
	vals := make(map[string]string, len(req.Values))
	for k, v := range req.Values {
		vals[k] = v
	}
	f.calls = append(f.calls, setup.RunRequest{
		ActionID: req.ActionID,
		Values:   vals,
		Approve:  req.Approve,
	})
	fn := f.runFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, req, emit)
	}
	return setup.Result{Message: "done"}, nil
}

func testSnapshot() setup.Snapshot {
	return setup.Snapshot{
		Phases: []setup.Phase{
			{
				ID:      setup.PhaseWorkstation,
				Title:   "Workstation",
				Summary: "Verify local CLI tools and keys.",
				Checks: []setup.Check{
					{ID: "ssh.keypair", Title: "SSH key pair", Status: setup.StatusDone, Detail: "~/.ssh/id_ed25519"},
					{ID: "age.keypair", Title: "Age key pair", Status: setup.StatusDone, Detail: "age1abc..."},
				},
			},
			{
				ID:      setup.PhaseProvider,
				Title:   "VPS Provider",
				Summary: "Discover Hub and Spoke servers.",
				Checks: []setup.Check{
					{ID: "provider.nodes", Title: "Provider nodes", Status: setup.StatusDone, Detail: "2 nodes"},
				},
			},
			{
				ID:      setup.PhaseDNS,
				Title:   "DNS & Domain",
				Summary: "Configure your domain and generate Terraform variables.",
				Checks: []setup.Check{
					{ID: "dns.domain", Title: "Domain", Status: setup.StatusDone, Detail: "example.com"},
					{ID: "tfvars.generated", Title: "Terraform variables", Status: setup.StatusPending, Detail: "missing"},
				},
			},
			{
				ID:      setup.PhaseHub,
				Title:   "Hub Bring-Up",
				Summary: "Trust host key and provision the Hub VPS.",
				Checks: []setup.Check{
					{ID: "hub.hostkey", Title: "Host key", Status: setup.StatusBlocked, Detail: "waiting on DNS"},
				},
			},
			{
				ID:      setup.PhaseTailnet,
				Title:   "Tailnet",
				Summary: "Enrol Hub and Spoke in Headscale.",
				Checks: []setup.Check{
					{ID: "tailnet.enroll", Title: "Headscale enrolment", Status: setup.StatusPending},
				},
			},
			{
				ID:      setup.PhaseSpoke,
				Title:   "Spoke Bring-Up",
				Summary: "Provision K3s and GitOps on Spoke.",
				Checks: []setup.Check{
					{ID: "spoke.k3s", Title: "K3s cluster", Status: setup.StatusPending},
				},
			},
			{
				ID:      setup.PhaseSecurity,
				Title:   "Security & Audit",
				Summary: "Lock down SSH and run static security audit.",
				Checks: []setup.Check{
					{ID: "security.audit", Title: "Static audit", Status: setup.StatusPending},
				},
			},
		},
	}
}

func defaultTestActions() map[setup.PhaseID][]setup.Action {
	return map[setup.PhaseID][]setup.Action{
		setup.PhaseDNS: {
			{
				ID:          "dns.render",
				Phase:       setup.PhaseDNS,
				Title:       "Generate Terraform variables",
				Why:         "Writes terraform/terraform.tfvars from config.yaml.",
				Recommended: true,
			},
			{
				ID:       "dns.verify",
				Phase:    setup.PhaseDNS,
				Title:    "Verify Cloudflare zone",
				Why:      "Checks DNS zone permissions.",
				Disabled: "requires API token",
			},
		},
		setup.PhaseHub: {
			{
				ID:          "hub.provision",
				Phase:       setup.PhaseHub,
				Title:       "Provision Hub VPS",
				Why:         "Applies Terraform and initializes Hub.",
				TwoStep:     true,
				Recommended: true,
			},
		},
	}
}

func keyMsg(s string) tea.KeyMsg {
	switch s {
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	case "left":
		return tea.KeyMsg{Type: tea.KeyLeft}
	case "right":
		return tea.KeyMsg{Type: tea.KeyRight}
	case "up":
		return tea.KeyMsg{Type: tea.KeyUp}
	case "down":
		return tea.KeyMsg{Type: tea.KeyDown}
	case "tab":
		return tea.KeyMsg{Type: tea.KeyTab}
	case "shift+tab":
		return tea.KeyMsg{Type: tea.KeyShiftTab}
	default:
		return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
	}
}

func sendKey(m Model, k string) (Model, tea.Cmd) {
	next, cmd := m.Update(keyMsg(k))
	return next.(Model), cmd
}

func sendSize(m Model, w, h int) Model {
	next, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return next.(Model)
}

func driveRun(t *testing.T, m Model, cmd tea.Cmd) Model {
	t.Helper()
	// Bubble Tea feeds every message a command returns back into Update; mirror that here. Commands that block
	// (cursor blink, spinner ticks) are dropped after a short wait so they cannot stall the test.
	queue := []tea.Cmd{cmd}
	deadline := time.Now().Add(5 * time.Second)
	for len(queue) > 0 {
		if time.Now().After(deadline) {
			t.Fatal("timed out driving commands")
		}
		c := queue[0]
		queue = queue[1:]
		if c == nil {
			continue
		}
		out := make(chan tea.Msg, 1)
		go func() { out <- c() }()
		var msg tea.Msg
		select {
		case msg = <-out:
		case <-time.After(150 * time.Millisecond):
			continue
		}
		if msg == nil {
			continue
		}
		if batch, ok := msg.(tea.BatchMsg); ok {
			queue = append(queue, batch...)
			continue
		}
		nm, next := m.Update(msg)
		m = nm.(Model)
		queue = append(queue, next)
	}
	return m
}

func assertMaxWidth(t *testing.T, view string, maxW int) {
	t.Helper()
	for i, line := range strings.Split(view, "\n") {
		if w := lipgloss.Width(line); w > maxW {
			t.Errorf("line %d exceeds width %d (got %d): %q", i+1, maxW, w, line)
		}
	}
}

func TestLayoutAndWidthAdaptation(t *testing.T) {
	snap := testSnapshot()
	runner := &fakeRunner{actions: defaultTestActions()}
	m := NewModel(context.Background(), setup.Env{}, setup.State{}, snap, Deps{
		Runner: runner,
	})

	for _, tc := range []struct {
		name string
		w, h int
		want []string
	}{
		{
			name: "120x36",
			w:    120,
			h:    36,
			want: []string{
				"aitown configure",
				"Step 3 of 7",
				"Workstation",
				"Provider",
				"DNS & Domain",
				"Generate Terraform variables",
				"recommended",
				"Verify Cloudflare zone",
				"enter run",
				"? help",
				"q quit",
			},
		},
		{
			name: "70x24",
			w:    70,
			h:    24,
			want: []string{
				"aitown configure",
				"Step 3/7",
				"DNS & Domain",
				"Generate Terraform variables",
				"Verify Cloudflare zone",
				"enter run",
				"? help",
				"q quit",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sized := sendSize(m, tc.w, tc.h)
			view := sized.View()
			for _, substr := range tc.want {
				if !strings.Contains(view, substr) {
					t.Errorf("View() at %s missing %q\n%s", tc.name, substr, view)
				}
			}
			assertMaxWidth(t, view, tc.w)
		})
	}
}

func TestOpensOnFirstNonDonePhase(t *testing.T) {
	snap := testSnapshot()
	m := NewModel(context.Background(), setup.Env{}, setup.State{}, snap, Deps{
		Runner: &fakeRunner{actions: defaultTestActions()},
	})
	if m.phaseIdx != 2 {
		t.Fatalf("expected initial phaseIdx 2 (DNS), got %d", m.phaseIdx)
	}
	if !strings.Contains(m.View(), "DNS & Domain") {
		t.Fatalf("expected View() to show DNS & Domain, got:\n%s", m.View())
	}
}

func TestPhaseNavigationLeftRight(t *testing.T) {
	snap := testSnapshot()
	m := NewModel(context.Background(), setup.Env{}, setup.State{}, snap, Deps{
		Runner: &fakeRunner{actions: defaultTestActions()},
	})
	m = sendSize(m, 100, 30)

	m, _ = sendKey(m, "right")
	if m.phaseIdx != 3 || !strings.Contains(m.View(), "Hub Bring-Up") {
		t.Fatalf("expected phaseIdx 3 (Hub Bring-Up), got %d", m.phaseIdx)
	}

	m, _ = sendKey(m, "left")
	if m.phaseIdx != 2 || !strings.Contains(m.View(), "DNS & Domain") {
		t.Fatalf("expected phaseIdx 2 (DNS & Domain), got %d", m.phaseIdx)
	}
}

func TestDisabledActionShowsReason(t *testing.T) {
	snap := testSnapshot()
	runner := &fakeRunner{actions: defaultTestActions()}
	m := NewModel(context.Background(), setup.Env{}, setup.State{}, snap, Deps{
		Runner: runner,
	})
	m = sendSize(m, 100, 30)

	// Move cursor to the disabled action ("Verify Cloudflare zone").
	m, _ = sendKey(m, "down")
	view := m.View()
	if !strings.Contains(view, "requires API token") {
		t.Fatalf("expected disabled reason in menu, got:\n%s", view)
	}

	// Pressing enter should display the reason without calling Runner.Run.
	m, _ = sendKey(m, "enter")
	if len(runner.calls) != 0 {
		t.Fatalf("expected 0 Runner.Run calls for disabled action, got %d", len(runner.calls))
	}
	if !strings.Contains(m.View(), "requires API token") {
		t.Fatalf("expected disabled reason shown after enter, got:\n%s", m.View())
	}
}

func TestSecretInputRedactedAndPassedOnce(t *testing.T) {
	const secretVal = "hcloud_secret_token_XYZ987"
	snap := testSnapshot()
	runner := &fakeRunner{
		actions: map[setup.PhaseID][]setup.Action{
			setup.PhaseDNS: {
				{
					ID:          "dns.token",
					Phase:       setup.PhaseDNS,
					Title:       "Configure Cloudflare token",
					Why:         "Authenticates DNS updates.",
					Recommended: true,
					Inputs: []setup.Input{
						{
							Key:      "cf_token",
							Label:    "Cloudflare API token",
							Help:     "Create a scoped Zone:DNS:Edit token.",
							Secret:   true,
							Required: true,
						},
					},
				},
			},
		},
		runFn: func(_ context.Context, _ setup.RunRequest, emit func(setup.Event)) (setup.Result, error) {
			emit(setup.Event{Step: "Validating", Line: "Token accepted"})
			return setup.Result{Message: "Cloudflare configured"}, nil
		},
	}

	m := NewModel(context.Background(), setup.Env{}, setup.State{}, snap, Deps{
		Runner: runner,
		Inspect: func(_ context.Context, _ setup.Env, _ setup.State) (setup.Snapshot, error) {
			return snap, nil
		},
	})
	m = sendSize(m, 100, 30)

	// Open the form.
	m, _ = sendKey(m, "enter")
	if m.screen != screenForm {
		t.Fatalf("expected screenForm, got %d", m.screen)
	}

	// Type the secret one rune at a time; never visible in View() or %+v.
	for _, r := range secretVal {
		m, _ = sendKey(m, string(r))
		if strings.Contains(m.View(), secretVal) {
			t.Fatalf("secret leaked in View() during typing")
		}
		if strings.Contains(fmt.Sprintf("%+v", m), secretVal) {
			t.Fatalf("secret leaked in %%+v during typing")
		}
	}

	// Submit the form.
	var cmd tea.Cmd
	m, cmd = sendKey(m, "enter")
	if strings.Contains(m.View(), secretVal) {
		t.Fatalf("secret leaked in View() after submit")
	}
	if strings.Contains(fmt.Sprintf("%+v", m), secretVal) {
		t.Fatalf("secret leaked in %%+v after submit")
	}

	m = driveRun(t, m, cmd)
	if strings.Contains(m.View(), secretVal) {
		t.Fatalf("secret leaked in View() after run")
	}
	if strings.Contains(fmt.Sprintf("%+v", m), secretVal) {
		t.Fatalf("secret leaked in %%+v after run")
	}

	if len(runner.calls) != 1 {
		t.Fatalf("expected Runner.Run called once, got %d", len(runner.calls))
	}
	if got := runner.calls[0].Values["cf_token"]; got != secretVal {
		t.Fatalf("expected Runner to receive exact secret, got %q", got)
	}
}

func TestTwoStepApprovalRequiresExplicitApprove(t *testing.T) {
	snap := testSnapshot()
	const planHash = "sha256:deadbeef"
	runner := &fakeRunner{
		actions: defaultTestActions(),
		runFn: func(_ context.Context, req setup.RunRequest, emit func(setup.Event)) (setup.Result, error) {
			if req.Approve == "" {
				return setup.Result{
					Approval: &setup.Approval{
						Hash:    planHash,
						Summary: []string{"Create 1 Hub VPS", "Configure firewall"},
					},
				}, nil
			}
			emit(setup.Event{Step: "Applying", Line: "Provisioned Hub"})
			return setup.Result{Message: "Hub provisioned"}, nil
		},
	}

	m := NewModel(context.Background(), setup.Env{}, setup.State{}, snap, Deps{
		Runner: runner,
		Inspect: func(_ context.Context, _ setup.Env, _ setup.State) (setup.Snapshot, error) {
			return snap, nil
		},
	})
	m = sendSize(m, 100, 30)

	// Navigate to Hub phase (index 3) and run the TwoStep action.
	m, _ = sendKey(m, "right")
	var cmd tea.Cmd
	m, cmd = sendKey(m, "enter")
	m = driveRun(t, m, cmd)

	if m.screen != screenApproval {
		t.Fatalf("expected screenApproval, got %d", m.screen)
	}
	if len(runner.calls) != 1 {
		t.Fatalf("expected 1 Runner.Run call before approval, got %d", len(runner.calls))
	}

	// Default cursor is Cancel (index 1); pressing enter cancels without calling Runner.Run again.
	m, _ = sendKey(m, "enter")
	if len(runner.calls) != 1 {
		t.Fatalf("expected Cancel not to call Runner.Run, got %d calls", len(runner.calls))
	}

	// Re-run and explicitly choose "Approve and run" (up -> enter).
	m, cmd = sendKey(m, "enter")
	m = driveRun(t, m, cmd)
	if m.screen != screenApproval {
		t.Fatalf("expected screenApproval, got %d", m.screen)
	}
	m, _ = sendKey(m, "up")
	m, cmd = sendKey(m, "enter")
	m = driveRun(t, m, cmd)

	if len(runner.calls) != 3 {
		t.Fatalf("expected 3 total Runner.Run calls, got %d", len(runner.calls))
	}
	if runner.calls[2].Approve != planHash {
		t.Fatalf("expected Approve=%q, got %q", planHash, runner.calls[2].Approve)
	}
	if !strings.Contains(m.View(), "Hub provisioned") {
		t.Fatalf("expected success toast in View(), got:\n%s", m.View())
	}
}

func TestMultiGroupWizardSelectConditionalAndSecretRedaction(t *testing.T) {
	const r2Secret = "dummy-r2-pass"
	const s3Secret = "dummy-s3-pass"
	const acctID = "0123456789abcdef0123456789abcdef"
	const s3URL = "s3:https://s3.acme.test/backups"

	snap := testSnapshot()
	runner := &fakeRunner{
		actions: map[setup.PhaseID][]setup.Action{
			setup.PhaseDNS: {
				{
					ID:          "secrets.wizard",
					Phase:       setup.PhaseDNS,
					Title:       "Configure Wave-1 secrets (guided wizard)",
					Why:         "Collects backup settings once.",
					Recommended: true,
					Inputs: []setup.Input{
						{
							Key:          "backup_provider",
							Label:        "Backup provider",
							Help:         "Select Cloudflare R2 or S3.",
							Required:     true,
							Default:      "cloudflare-r2",
							Group:        "Storage Provider",
							GroupSummary: "Choose where encrypted Restic backups are stored.",
							Options: []setup.InputOption{
								{Label: "Cloudflare R2 (Recommended)", Value: "cloudflare-r2"},
								{Label: "Other S3-compatible", Value: "s3-compatible"},
							},
						},
						{
							Key:          "r2_account_id",
							Label:        "Cloudflare Account ID",
							Help:         "Copy from R2 Overview sidebar.",
							Required:     true,
							Validate:     "r2-account",
							WhenKey:      "backup_provider",
							WhenValue:    "cloudflare-r2",
							Group:        "Cloudflare R2 Bucket",
							GroupSummary: "R2 maps to Restic S3 credentials with region=auto.",
						},
						{
							Key:          "r2_secret",
							Label:        "Cloudflare R2 Secret",
							Help:         "Copy from R2 API Token page.",
							Secret:       true,
							Required:     true,
							WhenKey:      "backup_provider",
							WhenValue:    "cloudflare-r2",
							Group:        "Cloudflare R2 Bucket",
							GroupSummary: "R2 maps to Restic S3 credentials with region=auto.",
						},
						{
							Key:          "s3_base_url",
							Label:        "S3 Base URL",
							Help:         "Start with s3:https://...",
							Required:     true,
							Validate:     "s3-url",
							WhenKey:      "backup_provider",
							WhenValue:    "s3-compatible",
							Group:        "S3 Bucket",
							GroupSummary: "Generic HTTPS S3 bucket.",
						},
						{
							Key:          "s3_secret",
							Label:        "S3 Secret",
							Help:         "IAM secret key.",
							Secret:       true,
							Required:     true,
							WhenKey:      "backup_provider",
							WhenValue:    "s3-compatible",
							Group:        "S3 Bucket",
							GroupSummary: "Generic HTTPS S3 bucket.",
						},
					},
				},
			},
		},
		runFn: func(_ context.Context, _ setup.RunRequest, emit func(setup.Event)) (setup.Result, error) {
			emit(setup.Event{Step: "Encrypt", Line: "Encrypted profiles"})
			return setup.Result{Message: "Secrets encrypted"}, nil
		},
	}

	newSizedModel := func(w, h int) Model {
		m := NewModel(context.Background(), setup.Env{}, setup.State{}, snap, Deps{
			Runner: runner,
			Inspect: func(_ context.Context, _ setup.Env, _ setup.State) (setup.Snapshot, error) {
				return snap, nil
			},
		})
		return sendSize(m, w, h)
	}

	typeString := func(m Model, s, secretCheck string) Model {
		for _, r := range s {
			m, _ = sendKey(m, string(r))
			if secretCheck != "" {
				if strings.Contains(m.View(), secretCheck) || strings.Contains(fmt.Sprintf("%+v", m), secretCheck) {
					t.Fatalf("secret leaked during typing")
				}
			}
		}
		return m
	}

	// 1. Cloudflare R2 path (width 120x36): selects default R2, completes Group 2, skips Group 3.
	m := newSizedModel(120, 36)
	var cmd tea.Cmd
	m, cmd = sendKey(m, "enter")
	m = driveRun(t, m, cmd)
	if m.screen != screenForm {
		t.Fatalf("expected screenForm, got %d", m.screen)
	}
	view := m.View()
	if !strings.Contains(view, "Storage Provider") || !strings.Contains(view, "Cloudflare R2") {
		t.Fatalf("expected Storage Provider select page, got:\n%s", view)
	}
	assertMaxWidth(t, view, 120)

	// Submit Select (default cloudflare-r2).
	m, cmd = sendKey(m, "enter")
	m = driveRun(t, m, cmd)
	if !strings.Contains(m.View(), "Cloudflare R2 Bucket") {
		t.Fatalf("expected conditional Cloudflare R2 page, got:\n%s", m.View())
	}
	m = typeString(m, acctID, "")
	m, cmd = sendKey(m, "enter")
	m = driveRun(t, m, cmd)
	m = typeString(m, r2Secret, r2Secret)
	m, cmd = sendKey(m, "enter")
	m = driveRun(t, m, cmd)

	if strings.Contains(m.View(), r2Secret) || strings.Contains(fmt.Sprintf("%+v", m), r2Secret) {
		t.Fatalf("secret leaked after R2 run")
	}
	if len(runner.calls) != 1 {
		t.Fatalf("expected 1 Runner call after skipping S3 group, got %d", len(runner.calls))
	}
	call1 := runner.calls[0].Values
	if call1["backup_provider"] != "cloudflare-r2" || call1["r2_account_id"] != acctID || call1["r2_secret"] != r2Secret {
		t.Fatalf("unexpected R2 call values: %+v", call1)
	}
	if _, hasS3 := call1["s3_base_url"]; hasS3 {
		t.Fatalf("hidden S3 field should not be present in R2 submission: %+v", call1)
	}

	// 2. S3-compatible path (compact 70x24): picks second option, skips R2 group, completes S3 group.
	m2 := newSizedModel(70, 24)
	m2, cmd = sendKey(m2, "enter")
	m2 = driveRun(t, m2, cmd)
	assertMaxWidth(t, m2.View(), 70)
	m2, cmd = sendKey(m2, "down")
	m2 = driveRun(t, m2, cmd)
	m2, cmd = sendKey(m2, "enter")
	m2 = driveRun(t, m2, cmd)
	if !strings.Contains(m2.View(), "S3 Bucket") {
		t.Fatalf("expected conditional S3 Bucket page at 70x24, got:\n%s", m2.View())
	}
	assertMaxWidth(t, m2.View(), 70)
	m2 = typeString(m2, s3URL, "")
	m2, cmd = sendKey(m2, "enter")
	m2 = driveRun(t, m2, cmd)
	m2 = typeString(m2, s3Secret, s3Secret)
	m2, cmd = sendKey(m2, "enter")
	m2 = driveRun(t, m2, cmd)

	if strings.Contains(m2.View(), s3Secret) || strings.Contains(fmt.Sprintf("%+v", m2), s3Secret) {
		t.Fatalf("secret leaked after S3 run")
	}
	if len(runner.calls) != 2 {
		t.Fatalf("expected 2 total Runner calls, got %d", len(runner.calls))
	}
	call2 := runner.calls[1].Values
	if call2["backup_provider"] != "s3-compatible" || call2["s3_base_url"] != s3URL || call2["s3_secret"] != s3Secret {
		t.Fatalf("unexpected S3 call values: %+v", call2)
	}
	if _, hasR2 := call2["r2_account_id"]; hasR2 {
		t.Fatalf("hidden R2 field should not be present in S3 submission: %+v", call2)
	}
}
