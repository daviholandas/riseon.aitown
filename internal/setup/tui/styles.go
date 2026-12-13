// Package tui implements the interactive terminal UI for `aitown configure` (ADR-0012).
package tui

import (
	"os"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

type glyphs struct {
	done      string
	current   string
	pending   string
	blocked   string
	attention string
	checkDone string
	cursor    string
	rule      string
	dot       string
}

type styles struct {
	noColor bool
	g       glyphs

	brand          lipgloss.Style
	stepCounter    lipgloss.Style
	accent         lipgloss.Style
	accentBold     lipgloss.Style
	bold           lipgloss.Style
	muted          lipgloss.Style
	success        lipgloss.Style
	warning        lipgloss.Style
	danger         lipgloss.Style
	card           lipgloss.Style
	errBox         lipgloss.Style
	toast          lipgloss.Style
	tagRecommended lipgloss.Style
	disabled       lipgloss.Style
	footer         lipgloss.Style
}

func useASCII() bool {
	for _, k := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		v := strings.TrimSpace(os.Getenv(k))
		if v == "" {
			continue
		}
		upper := strings.ToUpper(v)
		if strings.Contains(upper, "UTF-8") || strings.Contains(upper, "UTF8") {
			return false
		}
		if upper == "C" || upper == "POSIX" {
			return true
		}
		return false
	}
	return false
}

func newStyles() styles {
	noColor := os.Getenv("NO_COLOR") != ""

	g := glyphs{
		done:      "●",
		current:   "◉",
		pending:   "○",
		blocked:   "⊘",
		attention: "!",
		checkDone: "✔",
		cursor:    "▶",
		rule:      "─",
		dot:       "·",
	}
	if useASCII() {
		g = glyphs{
			done:      "*",
			current:   "@",
			pending:   "o",
			blocked:   "x",
			attention: "!",
			checkDone: "+",
			cursor:    ">",
			rule:      "-",
			dot:       ".",
		}
	}

	s := styles{
		noColor: noColor,
		g:       g,
	}

	if noColor {
		s.brand = lipgloss.NewStyle().Bold(true)
		s.stepCounter = lipgloss.NewStyle()
		s.accent = lipgloss.NewStyle()
		s.accentBold = lipgloss.NewStyle().Bold(true)
		s.bold = lipgloss.NewStyle().Bold(true)
		s.muted = lipgloss.NewStyle()
		s.success = lipgloss.NewStyle()
		s.warning = lipgloss.NewStyle().Bold(true)
		s.danger = lipgloss.NewStyle().Bold(true)
		s.card = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			Padding(1, 2)
		s.errBox = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			Padding(0, 1)
		s.toast = lipgloss.NewStyle().Bold(true)
		s.tagRecommended = lipgloss.NewStyle().Bold(true)
		s.disabled = lipgloss.NewStyle()
		s.footer = lipgloss.NewStyle()
		return s
	}

	accentColor := lipgloss.AdaptiveColor{Light: "#0284C7", Dark: "#38BDF8"}
	mutedColor := lipgloss.AdaptiveColor{Light: "#64748B", Dark: "#94A3B8"}
	borderColor := lipgloss.AdaptiveColor{Light: "#CBD5E1", Dark: "#334155"}
	successColor := lipgloss.AdaptiveColor{Light: "#15803D", Dark: "#4ADE80"}
	warningColor := lipgloss.AdaptiveColor{Light: "#B45309", Dark: "#FBBF24"}
	dangerColor := lipgloss.AdaptiveColor{Light: "#B91C1C", Dark: "#F87171"}

	s.brand = lipgloss.NewStyle().Bold(true)
	s.stepCounter = lipgloss.NewStyle().Foreground(mutedColor)
	s.accent = lipgloss.NewStyle().Foreground(accentColor)
	s.accentBold = lipgloss.NewStyle().Foreground(accentColor).Bold(true)
	s.bold = lipgloss.NewStyle().Bold(true)
	s.muted = lipgloss.NewStyle().Foreground(mutedColor)
	s.success = lipgloss.NewStyle().Foreground(successColor)
	s.warning = lipgloss.NewStyle().Foreground(warningColor)
	s.danger = lipgloss.NewStyle().Foreground(dangerColor).Bold(true)
	s.card = lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(borderColor).
		Padding(1, 2)
	s.errBox = lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(dangerColor).
		Foreground(dangerColor).
		Padding(0, 1)
	s.toast = lipgloss.NewStyle().Foreground(successColor).Bold(true)
	s.tagRecommended = lipgloss.NewStyle().Foreground(accentColor).Bold(true)
	s.disabled = lipgloss.NewStyle().Foreground(mutedColor).Faint(true)
	s.footer = lipgloss.NewStyle().Foreground(mutedColor)
	return s
}
