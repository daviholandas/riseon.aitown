package main

import "context"

// allCmd runs every fake-model check in one go.
func allCmd(ctx context.Context, args []string) error {
	for _, step := range []func(context.Context, []string) error{probeCmd, canaryCmd, takeoverCmd, watchdogCmd, measureCmd, controlCmd} {
		if err := step(ctx, args); err != nil {
			return err
		}
	}
	return nil
}
