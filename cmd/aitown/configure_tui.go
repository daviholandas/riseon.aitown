package main

import "github.com/daviholandas/riseon.aitown/internal/setup/tui"

// The Charm-based assistant is wired here and only here (ADR-0012); every other command stays stdlib-only.
func init() { runSetupTUI = tui.Run }
