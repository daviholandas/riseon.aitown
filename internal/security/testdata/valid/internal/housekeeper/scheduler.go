package housekeeper

func (s *Scheduler) decide(cand Defect) {
	if reason := s.refusal(status); reason != "" {
		return s.deferCandidate(cand, reason)
	}
	run, err := s.Broker.Start(ctx, sandboxbroker.HousekeeperRunRequest{
		RunID:    s.NewRunID(),
		DefectID: cand.ID,
		Env:      s.runEnv(),
	})
	_, _ = run, err
}

func (s *Scheduler) runEnv() map[string]string {
	env := map[string]string{
		"HOUSEKEEPER_API_URL":          s.Cfg.Run.APIURL,
		"HOUSEKEEPER_AGENT_TOKEN":      s.Cfg.AgentToken,
		"HOUSEKEEPER_MINIMAX_BASE_URL": s.Cfg.Run.MinimaxBaseURL,
		"HOUSEKEEPER_ZAI_BASE_URL":     s.Cfg.Run.ZaiBaseURL,
	}
	return env
}
