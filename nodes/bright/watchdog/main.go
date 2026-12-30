// The Bright watchdog runs as separate systemd services for check and report.
package main

import (
	"errors"
	"fmt"
	"os"
	"time"
)

func main() {
	if err := command(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func command(args []string) error {
	if len(args) == 1 {
		switch args[0] {
		case "check":
			return withState(func(s *state, save func() error) error { return s.check(time.Now(), save) })
		case "report", "test":
			return report(args[0] == "test")
		}
	}
	var until time.Time
	var installer bool
	if len(args) >= 2 && len(args) <= 3 && args[0] == "pause" && (len(args) == 2 || args[2] == "installer") {
		duration, err := time.ParseDuration(args[1])
		if err != nil || duration <= 0 || duration > 4*time.Hour {
			return errors.New("pause duration must be greater than zero and at most 4h")
		}
		until = time.Now().Add(duration)
		installer = len(args) == 3
	} else if len(args) >= 1 && len(args) <= 2 && args[0] == "resume" && (len(args) == 1 || args[1] == "installer") {
		installer = len(args) == 2
	} else {
		return errors.New("usage: aitown-watchdog check|report|test|pause <duration>|resume")
	}
	if os.Geteuid() != 0 {
		return errors.New("maintenance requires root")
	}
	return withState(func(s *state, save func() error) error {
		if installer {
			s.InstallPause = until
		} else {
			s.ManualPause = until
		}
		return save()
	})
}
