package tui

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"

	"github.com/daviholandas/riseon.aitown/internal/setup"
)

var (
	reTelegramBot = regexp.MustCompile(`^[0-9]+:[a-zA-Z0-9_-]+$`)
	reR2Account   = regexp.MustCompile(`^[a-fA-F0-9]{16,64}$`)
	reR2Bucket    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)
)

func validateInput(in setup.Input, val string) error {
	trimmed := strings.TrimSpace(val)
	if in.Required && trimmed == "" {
		return errors.New("this field is required")
	}
	if trimmed == "" {
		return nil
	}
	switch in.Validate {
	case "domain":
		if !isValidDomain(trimmed) {
			return errors.New("enter a valid domain name (e.g. example.com)")
		}
	case "ipv4":
		ip := net.ParseIP(trimmed)
		if ip == nil || ip.To4() == nil {
			return errors.New("enter a valid IPv4 address (e.g. 203.0.113.10)")
		}
	case "fingerprint":
		if !strings.HasPrefix(trimmed, "SHA256:") || len(trimmed) <= len("SHA256:") || strings.ContainsAny(trimmed, " \t\r\n") {
			return errors.New("enter a SHA256:... host-key fingerprint")
		}
	case "duration":
		d, err := time.ParseDuration(trimmed)
		if err != nil || d <= 0 {
			return errors.New("enter a valid positive duration (e.g. 30m, 24h)")
		}
	case "email":
		at := strings.IndexByte(trimmed, '@')
		if at <= 0 || at >= len(trimmed)-1 || strings.ContainsAny(trimmed, " \t\r\n") || !strings.Contains(trimmed[at+1:], ".") {
			return errors.New("enter a valid email address (e.g. admin@yourdomain.com)")
		}
	case "telegram-bot":
		if !reTelegramBot.MatchString(trimmed) {
			return errors.New("enter a Telegram bot token in the format <digits>:<secret>")
		}
	case "nonzero-int":
		if n, err := strconv.ParseInt(trimmed, 10, 64); err != nil || n == 0 {
			return errors.New("enter a non-zero integer chat_id (negative for groups/channels)")
		}
	case "r2-account":
		if !reR2Account.MatchString(trimmed) {
			return errors.New("enter your 16-64 hex Cloudflare Account ID from the R2 dashboard")
		}
	case "r2-bucket":
		if !reR2Bucket.MatchString(trimmed) {
			return errors.New("enter a valid bucket name (3-63 lowercase letters, digits, hyphens)")
		}
	case "s3-url":
		if !strings.HasPrefix(trimmed, "s3:https://") || len(trimmed) <= len("s3:https://") || !strings.Contains(strings.TrimPrefix(trimmed, "s3:https://"), "/") {
			return errors.New("enter a URL starting with s3:https://<endpoint>/<bucket>")
		}
	case "https-repo-url":
		u, err := url.Parse(trimmed)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path == "" {
			return errors.New("enter a credential-free https:// Git repository URL")
		}
	}
	return nil
}

func isValidDomain(s string) bool {
	if len(s) == 0 || len(s) > 253 || strings.Contains(s, " ") {
		return false
	}
	s = strings.TrimSuffix(s, ".")
	labels := strings.Split(s, ".")
	if len(labels) < 2 {
		return false
	}
	for _, lbl := range labels {
		if len(lbl) == 0 || len(lbl) > 63 {
			return false
		}
		if lbl[0] == '-' || lbl[len(lbl)-1] == '-' {
			return false
		}
		for i := 0; i < len(lbl); i++ {
			c := lbl[i]
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-') {
				return false
			}
		}
	}
	return true
}

func phaseShortLabel(id setup.PhaseID) string {
	switch id {
	case setup.PhaseWorkstation:
		return "Workstation"
	case setup.PhaseProvider:
		return "Provider"
	case setup.PhaseDNS:
		return "DNS"
	case setup.PhaseHub:
		return "Hub"
	case setup.PhaseTailnet:
		return "Tailnet"
	case setup.PhaseSpoke:
		return "Spoke"
	case setup.PhaseSecurity:
		return "Security"
	default:
		return string(id)
	}
}

func phaseAllDone(p setup.Phase) bool {
	if len(p.Checks) == 0 {
		return false
	}
	for _, c := range p.Checks {
		if c.Status != setup.StatusDone {
			return false
		}
	}
	return true
}

func phaseHasAttention(p setup.Phase) bool {
	for _, c := range p.Checks {
		if c.Status == setup.StatusAttention {
			return true
		}
	}
	return false
}

func phaseIsBlocked(p setup.Phase) bool {
	hasBlocked := false
	for _, c := range p.Checks {
		switch c.Status {
		case setup.StatusPending, setup.StatusAttention:
			return false
		case setup.StatusBlocked:
			hasBlocked = true
		}
	}
	return hasBlocked
}

func renderHeader(width int, phaseIdx int, phases []setup.Phase, s styles) string {
	left := s.brand.Render("aitown configure")
	right := ""
	if width >= 80 && len(phases) > 0 && phaseIdx >= 0 && phaseIdx < len(phases) {
		right = s.stepCounter.Render(fmt.Sprintf("Step %d of %d %s %s",
			phaseIdx+1, len(phases), s.g.dot, phaseShortLabel(phases[phaseIdx].ID)))
	}
	if right == "" {
		return left
	}
	gap := width - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		gap = 1
	}
	return left + strings.Repeat(" ", gap) + right
}

func renderStepper(width int, phaseIdx int, phases []setup.Phase, s styles) string {
	if len(phases) == 0 {
		return ""
	}
	if width < 80 {
		return s.accentBold.Render(fmt.Sprintf("Step %d/%d %s %s",
			phaseIdx+1, len(phases), s.g.dot, phaseShortLabel(phases[phaseIdx].ID)))
	}
	parts := make([]string, 0, len(phases))
	for i, p := range phases {
		label := phaseShortLabel(p.ID)
		switch {
		case i == phaseIdx:
			parts = append(parts, s.accentBold.Render(s.g.current+" "+label))
		case phaseAllDone(p):
			parts = append(parts, s.success.Render(s.g.done+" "+label))
		case phaseHasAttention(p):
			parts = append(parts, s.warning.Render(s.g.attention+" "+label))
		case phaseIsBlocked(p):
			parts = append(parts, s.muted.Render(s.g.blocked+" "+label))
		default:
			parts = append(parts, s.muted.Render(s.g.pending+" "+label))
		}
	}
	sep := s.muted.Render(" " + s.g.rule + " ")
	line := strings.Join(parts, sep)
	if lipgloss.Width(line) > width {
		sep = s.muted.Render(s.g.rule)
		line = strings.Join(parts, sep)
	}
	return line
}

func renderRule(width int, s styles) string {
	if width < 1 {
		width = 1
	}
	return s.muted.Render(strings.Repeat(s.g.rule, width))
}

func renderFooter(width int, s styles) string {
	d := s.g.dot
	var text string
	if useASCII() {
		text = fmt.Sprintf("up/down choose %s enter run %s left/right step %s ? help %s q quit", d, d, d, d)
	} else {
		text = fmt.Sprintf("↑↓ choose %s enter run %s ←→ step %s ? help %s q quit", d, d, d, d)
	}
	return s.footer.Render(truncatePlain(text, width))
}

func (m Model) renderCard(body string) string {
	cardWidth := m.width - 2
	if cardWidth < 20 {
		cardWidth = 20
	}
	return m.styles.card.Width(cardWidth).Render(body)
}

func (m Model) cardInnerWidth() int {
	w := m.width - 6
	if w < 16 {
		return 16
	}
	return w
}

func (m Model) renderPhaseScreen() string {
	if len(m.snap.Phases) == 0 || m.phaseIdx < 0 || m.phaseIdx >= len(m.snap.Phases) {
		return m.styles.muted.Render("No setup phases available.")
	}
	phase := m.snap.Phases[m.phaseIdx]
	innerW := m.cardInnerWidth()
	s := m.styles

	var b strings.Builder
	b.WriteString(s.bold.Render(truncatePlain(phase.Title, innerW)))
	b.WriteByte('\n')
	if phase.Summary != "" {
		b.WriteString(s.muted.Render(wrapText(phase.Summary, innerW)))
		b.WriteByte('\n')
	}

	if len(phase.Checks) > 0 {
		b.WriteByte('\n')
		titleW := 0
		for _, c := range phase.Checks {
			if w := lipgloss.Width(c.Title); w > titleW {
				titleW = w
			}
		}
		for _, c := range phase.Checks {
			var glyph string
			switch c.Status {
			case setup.StatusDone:
				glyph = s.success.Render(s.g.checkDone)
			case setup.StatusAttention:
				glyph = s.warning.Render(s.g.attention)
			case setup.StatusBlocked:
				glyph = s.muted.Render(s.g.blocked)
			default:
				glyph = s.muted.Render(s.g.pending)
			}
			line := glyph + " " + c.Title + strings.Repeat(" ", titleW-lipgloss.Width(c.Title))
			if c.Detail != "" {
				avail := innerW - lipgloss.Width(line) - 2
				if avail > 4 {
					line += "  " + s.muted.Render(truncatePlain(c.Detail, avail))
				}
			}
			b.WriteString(truncateStyled(line, innerW))
			b.WriteByte('\n')
		}
	}

	if m.disabledMsg != "" {
		b.WriteByte('\n')
		b.WriteString(s.warning.Render(wrapText(m.disabledMsg, innerW)))
		b.WriteByte('\n')
	} else if m.toast != "" {
		b.WriteByte('\n')
		b.WriteString(s.toast.Render(wrapText(m.toast, innerW)))
		b.WriteByte('\n')
	}

	b.WriteByte('\n')
	b.WriteString(s.bold.Render("What do you want to do?"))
	b.WriteByte('\n')

	if len(m.menu) == 0 {
		b.WriteString(s.muted.Render("  No actions available for this step."))
		b.WriteByte('\n')
	} else {
		for i, item := range m.menu {
			cursor := "  "
			if i == m.cursor {
				cursor = s.accentBold.Render(s.g.cursor) + " "
			}
			var label string
			switch {
			case item.isContinue:
				if i == m.cursor {
					label = s.accentBold.Render(item.title)
				} else {
					label = s.bold.Render(item.title)
				}
			case item.action.Disabled != "":
				text := fmt.Sprintf("%s (%s)", item.action.Title, item.action.Disabled)
				label = s.disabled.Render(truncatePlain(text, innerW-2))
			case item.action.Recommended:
				title := item.action.Title
				if i == m.cursor {
					title = s.accentBold.Render(title)
				} else {
					title = s.bold.Render(title)
				}
				label = title + "  " + s.tagRecommended.Render("recommended")
			default:
				if i == m.cursor {
					label = s.bold.Render(item.action.Title)
				} else {
					label = item.action.Title
				}
			}
			b.WriteString(truncateStyled(cursor+label, innerW))
			b.WriteByte('\n')
		}
	}

	return strings.TrimRight(b.String(), "\n")
}

func (m Model) renderFormScreen() string {
	innerW := m.cardInnerWidth()
	s := m.styles

	var b strings.Builder
	b.WriteString(s.bold.Render(truncatePlain(m.activeAction.Title, innerW)))
	b.WriteByte('\n')
	if m.activeAction.Why != "" {
		b.WriteString(s.muted.Render(wrapText(m.activeAction.Why, innerW)))
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	if m.form != nil {
		b.WriteString(m.form.View())
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	b.WriteString(s.muted.Render(truncatePlain("enter next/submit "+s.g.dot+" shift+tab back "+s.g.dot+" esc cancel", innerW)))
	return b.String()
}

func (m Model) renderRunScreen() string {
	innerW := m.cardInnerWidth()
	s := m.styles

	var b strings.Builder
	b.WriteString(s.bold.Render(truncatePlain(m.activeAction.Title, innerW)))
	b.WriteByte('\n')
	b.WriteByte('\n')

	if m.runErr != nil {
		errContent := wrapText(m.runErr.Error(), maxInt(10, innerW-4))
		boxW := innerW - 2
		if boxW < 12 {
			boxW = 12
		}
		b.WriteString(s.errBox.Width(boxW).Render(errContent))
		b.WriteByte('\n')
		b.WriteByte('\n')
		b.WriteString(s.muted.Render(truncatePlain("r retry "+s.g.dot+" esc back", innerW)))
		return b.String()
	}

	step := m.runStep
	if step == "" {
		step = m.activeAction.Title
	}
	if m.cancelling {
		step = "Cancelling..."
	}
	b.WriteString(truncateStyled(m.spinner.View()+" "+s.accentBold.Render(step), innerW))
	b.WriteByte('\n')
	b.WriteByte('\n')
	b.WriteString(m.viewport.View())
	b.WriteByte('\n')
	b.WriteByte('\n')
	b.WriteString(s.muted.Render(truncatePlain("esc cancel", innerW)))
	return b.String()
}

func (m Model) renderApprovalScreen() string {
	innerW := m.cardInnerWidth()
	s := m.styles

	var b strings.Builder
	b.WriteString(s.bold.Render("Review the plan"))
	b.WriteByte('\n')
	b.WriteByte('\n')

	if m.approval != nil {
		for _, line := range m.approval.Summary {
			b.WriteString(wrapText(line, innerW))
			b.WriteByte('\n')
		}
		b.WriteByte('\n')
		b.WriteString(s.muted.Render(wrapText("Plan hash: "+m.approval.Hash, innerW)))
		b.WriteByte('\n')
	}

	b.WriteByte('\n')
	choices := []string{"Approve and run", "Cancel"}
	for i, choice := range choices {
		cursor := "  "
		label := choice
		if i == m.approvalCursor {
			cursor = s.accentBold.Render(s.g.cursor) + " "
			label = s.bold.Render(choice)
		}
		b.WriteString(truncateStyled(cursor+label, innerW))
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	b.WriteString(s.muted.Render(truncatePlain("↑↓ choose "+s.g.dot+" enter confirm "+s.g.dot+" esc cancel", innerW)))
	return strings.TrimRight(b.String(), "\n")
}

func (m Model) renderHelpScreen() string {
	innerW := m.cardInnerWidth()
	s := m.styles

	lines := []string{
		s.bold.Render("Keyboard shortcuts"),
		"",
		"  up / down         Choose an action",
		"  enter             Run selected action",
		"  left / right      Switch phase (or tab / shift+tab)",
		"  ?                 Toggle this help",
		"  esc               Cancel or go back",
		"  q / ctrl+c        Quit",
		"",
		s.muted.Render("Press esc or ? to close"),
	}
	for i, l := range lines {
		lines[i] = truncateStyled(l, innerW)
	}
	return strings.Join(lines, "\n")
}

func wrapText(text string, width int) string {
	if width <= 0 || text == "" {
		return text
	}
	paragraphs := strings.Split(text, "\n")
	out := make([]string, 0, len(paragraphs))
	for _, p := range paragraphs {
		words := strings.Fields(p)
		if len(words) == 0 {
			out = append(out, "")
			continue
		}
		cur := ""
		for _, w := range words {
			for utf8.RuneCountInString(w) > width {
				runes := []rune(w)
				if cur != "" {
					out = append(out, cur)
					cur = ""
				}
				out = append(out, string(runes[:width]))
				w = string(runes[width:])
			}
			if cur == "" {
				cur = w
			} else if utf8.RuneCountInString(cur)+1+utf8.RuneCountInString(w) <= width {
				cur += " " + w
			} else {
				out = append(out, cur)
				cur = w
			}
		}
		if cur != "" {
			out = append(out, cur)
		}
	}
	return strings.Join(out, "\n")
}

func truncatePlain(text string, maxW int) string {
	if maxW <= 0 {
		return ""
	}
	if utf8.RuneCountInString(text) <= maxW {
		return text
	}
	runes := []rune(text)
	if maxW <= 1 {
		return string(runes[:maxW])
	}
	return string(runes[:maxW-1]) + "…"
}

func truncateStyled(text string, maxW int) string {
	if maxW <= 0 {
		return ""
	}
	if lipgloss.Width(text) <= maxW {
		return text
	}
	return lipgloss.NewStyle().MaxWidth(maxW).Render(text)
}

func clampLines(s string, maxW int) string {
	if maxW <= 0 {
		return s
	}
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if lipgloss.Width(l) > maxW {
			lines[i] = lipgloss.NewStyle().MaxWidth(maxW).Render(l)
		}
	}
	return strings.Join(lines, "\n")
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
