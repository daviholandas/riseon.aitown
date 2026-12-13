package tui

import (
	"context"
	"fmt"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/daviholandas/riseon.aitown/internal/setup"
)

// Run launches the interactive `aitown configure` terminal UI.
func Run(ctx context.Context, env setup.Env, runner setup.Runner) error {
	if ctx == nil {
		ctx = context.Background()
	}

	st, err := setup.LoadState(setup.StatePath(env.ConfigPath))
	if err != nil {
		return fmt.Errorf("load setup state: %w", err)
	}

	snap, err := setup.Inspect(ctx, env, st)
	if err != nil {
		return fmt.Errorf("inspect setup state: %w", err)
	}

	m := NewModel(ctx, env, st, snap, Deps{
		Inspect:   setup.Inspect,
		Runner:    runner,
		LoadState: setup.LoadState,
	})

	prog := tea.NewProgram(m, tea.WithAltScreen(), tea.WithContext(ctx))
	if _, err := prog.Run(); err != nil {
		return fmt.Errorf("run configure ui: %w", err)
	}
	return nil
}
