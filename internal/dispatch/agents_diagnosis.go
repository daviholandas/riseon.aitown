package dispatch

import (
	"context"
	"crypto/rand"
	"strings"
)

// The diagnosis of a repository is a read-only Lead run with no board item. It uses the Lead's choice of agent
// and its holds; the owner retries it, so it has no queue and no automatic change.

// diagnosisAgentLocked picks who runs a diagnosis. The agent is nil without the agent runtime.
func (s *Service) diagnosisAgentLocked() (*AgentEntry, []ModelEntry, error) {
	if !s.agentMode() {
		return nil, s.models.pinnedForRun("lead"), nil
	}
	choice := s.chooseLocked(&record{}, agentWork{Role: "lead"}, s.choices.current("lead", s.models).Entries)
	if !choice.ok {
		return nil, nil, newPrepareError(ErrPrepareConflict, PrepareErrOther,
			"Nenhum agente do Lead pode fazer o diagnóstico agora. "+strings.Join(choice.reasons, "; ")+".")
	}
	e := choice.entry
	if e.CLI == cliHermes {
		return &e, []ModelEntry{{Provider: e.Provider, Model: e.Model}}, nil
	}
	return &e, nil, nil
}

func (s *Service) submitDiagnosis(ctx context.Context, x prepareExecution) (result, error) {
	if x.Agent == nil {
		return s.runner.call(ctx, "POST", "", &runRequest{Role: "lead", ID: x.ID, Prompt: x.Prompt, Models: x.Models, TokenLimit: s.cfg.RunTokenLimit})
	}
	return s.sendAgentRun(ctx, *x.Agent, "lead", x.ID, x.Prompt, x.Models, s.cfg.RunTokenLimit, s.cfg.RunMemoryMB)
}

func diagnosisAccepts(agent *AgentEntry, v result) bool {
	if agent == nil {
		return validProvider("lead", v.Provider, v.Model)
	}
	return acceptResult(&execution{Role: "lead", Work: &agentWork{Agent: agent}}, v)
}

func (s *Service) diagnosisAgent(repo, runID string) *AgentEntry {
	s.prepareStore.mu.Lock()
	defer s.prepareStore.mu.Unlock()
	rec := s.prepareStore.openByRepoLocked(repo)
	if rec == nil || rec.Active == nil || rec.Active.ID != runID {
		return nil
	}
	return rec.Active.Agent
}

// diagnosisFailure is the reason the owner reads. A quota, login or provider failure keeps the agent out, so
// the next try takes another one.
func (s *Service) diagnosisFailure(agent *AgentEntry, v result) string {
	if agent == nil {
		return runFailure(v)
	}
	f := classifyFailure(*agent, v)
	if f.Class == failHold {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.holdLocked(*agent, f.Hold, f.RetryAt)
		if err := s.save(); err != nil {
			return f.Reason
		}
	}
	return f.Reason
}

// requeueDiagnosis gives a run that found no room a new ID: the server keeps the old one as finished.
func (s *Service) requeueDiagnosis(repo, runID string) error {
	s.prepareStore.mu.Lock()
	defer s.prepareStore.mu.Unlock()
	rec := s.prepareStore.openByRepoLocked(repo)
	if rec == nil || rec.Active == nil || rec.Active.ID != runID || len(rec.Runs) == 0 {
		return nil
	}
	id := strings.ToLower(rand.Text())
	rec.Active.ID, rec.Active.Phase = id, "prepare"
	run := &rec.Runs[len(rec.Runs)-1]
	run.ID, run.State, run.QueueNote = id, "queued", queuedNoRoom
	if rec.Active.Agent != nil && isRuntimeCLI(rec.Active.Agent.CLI) {
		s.routes.add(id)
	}
	s.removeCheckoutDirs(card{repo: repo}, runID)
	return s.prepareStore.saveLocked()
}
