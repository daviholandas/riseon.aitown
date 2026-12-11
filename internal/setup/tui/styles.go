// Package tui implements the interactive terminal UI for `aitown setup`.
// It communicates exclusively with package setup's exported contract (ADR-0012).
package tui

import (
	"os"

	"github.com/charmbracelet/bubbles/progress"
	"github.com/charmbracelet/lipgloss"
	"github.com/daviholandas/riseon.aitown/internal/setup"
)

// Styles holds all lipgloss styles used by the setup TUI.
type Styles struct {
	NoColor bool

	App          lipgloss.Style
	Header       lipgloss.Style
	Sidebar      lipgloss.Style
	Main         lipgloss.Style
	Footer       lipgloss.Style
	PhaseActive  lipgloss.Style
	PhaseItem    lipgloss.Style
	CheckCard    lipgloss.Style
	CheckTitle   lipgloss.Style
	CheckDetail  lipgloss.Style
	CheckHint    lipgloss.Style
	GlyphDone    lipgloss.Style
	GlyphPending lipgloss.Style
	GlyphBlocked lipgloss.Style
	GlyphAttn    lipgloss.Style
	Warning      lipgloss.Style
	Error        lipgloss.Style
	Success      lipgloss.Style
	Muted        lipgloss.Style
	DiffAdd      lipgloss.Style
	DiffDel      lipgloss.Style
	DiffHeader   lipgloss.Style
	SecretMask   lipgloss.Style
}

// IsNoColor reports whether color output should be disabled (NO_COLOR env var).
func IsNoColor() bool {
	return os.Getenv("NO_COLOR") != ""
}

func adaptiveColor(noColor bool, light, dark string) lipgloss.TerminalColor {
	if noColor {
		return lipgloss.NoColor{}
	}
	return lipgloss.AdaptiveColor{Light: light, Dark: dark}
}

// NewStyles constructs the TUI style set, degrading to no-color when noColor is true.
func NewStyles(noColor bool) Styles {
	borderColor := adaptiveColor(noColor, "#D0D7DE", "#30363D")
	accentColor := adaptiveColor(noColor, "#0969DA", "#58A6FF")
	mutedColor := adaptiveColor(noColor, "#57606A", "#8B949E")
	doneColor := adaptiveColor(noColor, "#1A7F37", "#3FB950")
	pendingColor := adaptiveColor(noColor, "#0969DA", "#58A6FF")
	blockedColor := adaptiveColor(noColor, "#6E7781", "#6E7781")
	warnColor := adaptiveColor(noColor, "#9A6700", "#D29922")
	errColor := adaptiveColor(noColor, "#CF222E", "#F85149")

	border := lipgloss.RoundedBorder()

	return Styles{
		NoColor: noColor,
		App:     lipgloss.NewStyle().Padding(0, 1),
		Header: lipgloss.NewStyle().
			Bold(true).
			Foreground(accentColor).
			Padding(0, 1),
		Sidebar: lipgloss.NewStyle().
			Border(border).
			BorderForeground(borderColor).
			Padding(0, 1),
		Main: lipgloss.NewStyle().
			Border(border).
			BorderForeground(borderColor).
			Padding(0, 1),
		Footer: lipgloss.NewStyle().
			Foreground(mutedColor).
			Padding(0, 1),
		PhaseActive: lipgloss.NewStyle().
			Bold(true).
			Foreground(accentColor),
		PhaseItem: lipgloss.NewStyle(),
		CheckCard: lipgloss.NewStyle().
			MarginBottom(1),
		CheckTitle: lipgloss.NewStyle().
			Bold(true),
		CheckDetail: lipgloss.NewStyle().
			Foreground(mutedColor),
		CheckHint: lipgloss.NewStyle().
			Foreground(warnColor),
		GlyphDone: lipgloss.NewStyle().
			Bold(true).
			Foreground(doneColor),
		GlyphPending: lipgloss.NewStyle().
			Foreground(pendingColor),
		GlyphBlocked: lipgloss.NewStyle().
			Foreground(blockedColor),
		GlyphAttn: lipgloss.NewStyle().
			Bold(true).
			Foreground(warnColor),
		Warning: lipgloss.NewStyle().
			Bold(true).
			Foreground(warnColor),
		Error: lipgloss.NewStyle().
			Bold(true).
			Foreground(errColor),
		Success: lipgloss.NewStyle().
			Bold(true).
			Foreground(doneColor),
		Muted: lipgloss.NewStyle().
			Foreground(mutedColor),
		DiffAdd: lipgloss.NewStyle().
			Foreground(doneColor),
		DiffDel: lipgloss.NewStyle().
			Foreground(errColor),
		DiffHeader: lipgloss.NewStyle().
			Bold(true).
			Foreground(accentColor),
		SecretMask: lipgloss.NewStyle().
			Bold(true).
			Foreground(doneColor),
	}
}

func newProgressBar(noColor bool, width int) progress.Model {
	if width < 10 {
		width = 10
	}
	opts := []progress.Option{
		progress.WithWidth(width),
		progress.WithoutPercentage(),
	}
	if noColor {
		opts = append(opts, progress.WithSolidFill(""))
	} else {
		opts = append(opts, progress.WithDefaultGradient())
	}
	p := progress.New(opts...)
	if noColor {
		p.Full = '#'
		p.Empty = '-'
		p.FullColor = ""
		p.EmptyColor = ""
	}
	return p
}

// statusGlyph returns a styled status indicator for a check or phase status.
func (s Styles) statusGlyph(st setup.Status) string {
	switch st {
	case setup.StatusDone:
		return s.GlyphDone.Render("[✓]")
	case setup.StatusPending:
		return s.GlyphPending.Render("[○]")
	case setup.StatusBlocked:
		return s.GlyphBlocked.Render("[⊘]")
	case setup.StatusAttention:
		return s.GlyphAttn.Render("[!]")
	default:
		return s.Muted.Render("[?]")
	}
}
