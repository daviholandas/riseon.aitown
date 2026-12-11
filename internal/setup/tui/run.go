package tui

import (
	"context"
	"fmt"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/daviholandas/riseon.aitown/internal/setup"
)

// Run launches the interactive `aitown setup` Bubble Tea program.
func Run(ctx context.Context, env setup.Env) error {
	st, err := setup.LoadState(setup.StatePath(env.ConfigPath))
	if err != nil {
		return fmt.Errorf("load setup state: %w", err)
	}

	snap, err := setup.Inspect(ctx, env, st)
	if err != nil {
		return fmt.Errorf("inspect setup state: %w", err)
	}

	m := NewModel(ctx, env, snap, st, DefaultDeps(), IsNoColor())
	p := tea.NewProgram(m, tea.WithContext(ctx), tea.WithAltScreen())
	if _, err := p.Run(); err != nil {
		return fmt.Errorf("run setup tui: %w", err)
	}
	return nil
}
