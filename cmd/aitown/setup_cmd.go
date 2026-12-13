package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"text/tabwriter"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/setup"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

var (
	setupNonInteractive bool
	setupWrite          bool
	setupForce          bool
	runSetupTUI         func(ctx context.Context, env setup.Env, runner setup.Runner) error
)

var configureCmd = func() *cobra.Command {
	cmd := &cobra.Command{Use: "configure", Args: cobra.NoArgs, Short: "Guided, resumable workstation/Hub/Spoke configuration (TUI on a terminal)", RunE: func(cmd *cobra.Command, args []string) error {
		env, st, err := setupEnv()
		if err != nil {
			return err
		}
		if !flagJSON && !setupNonInteractive && term.IsTerminal(int(os.Stdout.Fd())) && runSetupTUI != nil {
			self, e := os.Executable()
			if e != nil {
				return e
			}
			runner := setup.NewRunner(env, setup.RunnerDeps{Self: self, HomeDir: os.Getenv("HOME"), Exec: execChild})
			return runSetupTUI(cmd.Context(), env, runner)
		}
		return setupStatus(env, st, flagJSON)
	}}
	status := &cobra.Command{Use: "status", Short: "Show offline setup progress", RunE: func(cmd *cobra.Command, args []string) error {
		env, st, err := setupEnv()
		if err != nil {
			return err
		}
		return setupStatus(env, st, flagJSON)
	}}
	render := &cobra.Command{Use: "render", Short: "Preview or write generated setup files", RunE: func(cmd *cobra.Command, args []string) error {
		env, _, err := setupEnv()
		if err != nil {
			return err
		}
		changes, err := setup.Render(env, setup.Options{Force: setupForce})
		if err != nil {
			return err
		}
		if setupWrite {
			if err := setup.Apply(changes, setup.Options{Force: setupForce}); err != nil {
				return err
			}
		}
		if flagJSON {
			return printJSON(changes)
		}
		for _, c := range changes {
			fmt.Fprintf(cmd.OutOrStdout(), "%s %s\n", c.Action, c.Path)
			if c.Diff != "" {
				fmt.Fprint(cmd.OutOrStdout(), c.Diff)
			} else if c.Action == setup.ActionCreate {
				fmt.Fprint(cmd.OutOrStdout(), string(c.Content))
			}
		}
		return nil
	}}
	status.Flags().BoolVar(&flagJSON, "json", false, "Print JSON")
	render.Flags().BoolVar(&setupWrite, "write", false, "Apply generated files")
	render.Flags().BoolVar(&setupForce, "force", false, "Overwrite unmanaged files")
	cmd.Flags().BoolVar(&setupNonInteractive, "non-interactive", false, "Skip the interactive setup UI")
	cmd.AddCommand(status, render)
	return cmd
}()

func setupEnv() (setup.Env, setup.State, error) {
	path := config.ResolvePath(flagConfig)
	cfg, err := config.Load(path)
	if errors.Is(err, fs.ErrNotExist) {
		// First run: there is no config.yaml yet. The assistant creates it, so start from the built-in example.
		cfg, err = config.ExampleConfig(), nil
	}
	if err != nil {
		return setup.Env{}, setup.State{}, err
	}
	root := resolveRepoDir()
	env := setup.Env{ConfigPath: path, RepoRoot: root, Config: cfg}
	st, err := setup.LoadState(setup.StatePath(path))
	if err != nil {
		return env, st, err
	}
	return env, st, nil
}

func setupStatus(env setup.Env, st setup.State, asJSON bool) error {
	snap, err := setup.Inspect(context.Background(), env, st)
	if err != nil {
		return err
	}
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(snap)
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "PHASE\tCHECK\tSTATUS\tDETAIL")
	for _, p := range snap.Phases {
		for _, c := range p.Checks {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", p.Title, c.Title, c.Status, c.Detail)
		}
	}
	if snap.Next != nil {
		fmt.Fprintf(w, "NEXT\t%s\t%s\t%s\n", "", snap.Next.ID, snap.Next.Hint)
	}
	return w.Flush()
}
