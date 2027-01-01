package dispatch

import (
	"context"
	"errors"
)

// The owner's controls over a task with many runs.

// stopTaskLocked asks every run of the task to stop and returns the ones their server has to be told about. The
// parts that wait do not start, and the item is blocked when the last run ended.
func (s *Service) stopTaskLocked(r *record) []string {
	if r.planning() && !r.Plan.Stopped {
		r.Plan.Stopped = true
		if s.save() != nil {
			return nil
		}
	}
	var ids []string
	for _, unit := range r.units() {
		// A run already asked to stop is asked again: a real stop wins over what stopped it before.
		if unit.Active == nil {
			continue
		}
		if id, err := s.markStopLocked(unit); err == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

// closeUnitsLocked ends the runs of the parts and of the Lead turns of an item the owner closes. Nothing of them
// is published. It reports false while a server still runs one of them.
func (s *Service) closeUnitsLocked(ctx context.Context, c card, r *record) (bool, error) {
	stopped := true
	for _, unit := range r.units()[1:] {
		x := unit.Active
		if x == nil {
			continue
		}
		x.Stopped = true
		asked := x.Phase == "running" || x.Phase == "submit"
		var receipt result
		var err error
		if asked {
			receipt, err = s.runnerFor(x.ID).call(ctx, "DELETE", x.ID, nil)
			if (err != nil && !errors.Is(err, errRunnerMissing)) || receipt.State == "queued" || receipt.State == "running" {
				stopped = false
				continue
			}
		}
		if err := s.finalizeClosedStopLocked(ctx, c, unit, receipt, err, asked); err != nil {
			return false, err
		}
	}
	return stopped, nil
}
