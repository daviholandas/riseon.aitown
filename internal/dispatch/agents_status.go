package dispatch

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
)

// Why an agent is kept out of the queue for a while.
const (
	holdQuota        = "quota"
	holdLogin        = "login"
	holdProvider     = "provider"
	holdUnknownModel = "unknown_model"
)

// agentHold keeps an agent out after a failure that another try would repeat. It is saved with the dispatcher
// state, so a restart does not send work to a CLI that is out of quota.
type agentHold struct {
	Kind  string
	Since time.Time
	Until time.Time
	// Count is how many times in a row, and sets the backoff. A successful run forgets it.
	Count int
}

var holdBackoff = map[string]struct{ first, most time.Duration }{
	holdQuota:        {15 * time.Minute, 4 * time.Hour},
	holdLogin:        {time.Hour, 12 * time.Hour},
	holdProvider:     {5 * time.Minute, time.Hour},
	holdUnknownModel: {time.Hour, 12 * time.Hour},
}

// The plan and the login belong to the CLI and its provider. Only a refused model is narrower.
func holdKey(e AgentEntry, kind string) string {
	key := e.CLI + "/" + e.Provider
	if kind == holdUnknownModel {
		key += "/" + e.Model
	}
	return key
}

// holdLocked records a failure. retryAt is the time the CLI said its quota returns, or zero.
func (s *Service) holdLocked(e AgentEntry, kind string, retryAt int64) {
	if s.state.data.AgentHolds == nil {
		s.state.data.AgentHolds = map[string]agentHold{}
	}
	key := holdKey(e, kind)
	now := utcNow()
	h := s.state.data.AgentHolds[key]
	h.Count++
	h.Kind, h.Since = kind, now
	bounds := holdBackoff[kind]
	wait := bounds.first
	for n := 1; n < h.Count && wait < bounds.most; n++ {
		wait *= 2
	}
	h.Until = now.Add(min(wait, bounds.most))
	if reset := time.Unix(retryAt, 0).UTC(); kind == holdQuota && retryAt > 0 && reset.After(now) && !reset.After(now.AddDate(0, 0, 366)) {
		h.Until = reset
	}
	s.state.data.AgentHolds[key] = h
	slog.Warn("agent held", "agent", key, "kind", kind, "until", h.Until)
}

// heldLocked returns the hold that keeps an agent out now.
func (s *Service) heldLocked(e AgentEntry) (agentHold, bool) {
	for _, kind := range []string{holdQuota, holdUnknownModel} {
		h, ok := s.state.data.AgentHolds[holdKey(e, kind)]
		if !ok || !h.Until.After(utcNow()) {
			continue
		}
		// A check that passed after the refusal proves the login was renewed.
		if h.Kind == holdLogin {
			if status, found := s.cliState.status(e.CLI); found && status.SignedIn && status.passedAfter(h.Since) {
				continue
			}
		}
		return h, true
	}
	return agentHold{}, false
}

func (c cliStatus) passedAfter(t time.Time) bool {
	return slices.ContainsFunc(c.Models, func(m cliModelCheck) bool { return m.OK && m.CheckedAt.After(t) })
}

// releaseHoldsLocked forgets what a successful run proves wrong. A run that started before the hold proves nothing:
// with runs at the same time it can end after another one hit the quota.
func (s *Service) releaseHoldsLocked(e AgentEntry, started time.Time) {
	for _, kind := range []string{holdQuota, holdUnknownModel} {
		if h, ok := s.state.data.AgentHolds[holdKey(e, kind)]; ok && !h.Since.After(started) {
			delete(s.state.data.AgentHolds, holdKey(e, kind))
		}
	}
}

// cliState is the last answer of GET /clis.
type cliState struct {
	mu   sync.Mutex
	list []cliStatus
	ok   bool
}

func (c *cliState) set(list []cliStatus, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.list, c.ok = list, ok
}

func (c *cliState) put(status cliStatus) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := slices.IndexFunc(c.list, func(v cliStatus) bool { return v.CLI == status.CLI }); n >= 0 {
		c.list[n] = status
		return
	}
	c.list = append(c.list, status)
}

func (c *cliState) snapshot() ([]cliStatus, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.list), c.ok
}

func (c *cliState) status(cli string) (cliStatus, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := slices.IndexFunc(c.list, func(v cliStatus) bool { return v.CLI == cli }); n >= 0 && c.ok {
		return c.list[n], true
	}
	return cliStatus{}, false
}

// refreshCLIs reads the CLI list. It must be called without s.mu. A failed read makes every runtime CLI not
// eligible: the dispatcher does not send work on an old answer.
func (s *Service) refreshCLIs(ctx context.Context) {
	if !s.agentMode() {
		return
	}
	list, err := s.agentRuntime.listCLIs(ctx)
	if err != nil {
		slog.Warn("dispatcher could not read the agent CLIs", "error", err)
	}
	s.cliState.set(list, err == nil)
}

// notEligible says why a CLI cannot take work: only one that is available, signed in and checked can.
func (s *Service) notEligible(cli string) string {
	if cli == cliHermes {
		return ""
	}
	if _, ok := s.cliState.snapshot(); !ok {
		return "o runtime de agentes não respondeu"
	}
	status, found := s.cliState.status(cli)
	switch {
	case !found || !status.Available:
		return "indisponível no servidor"
	case !status.SignedIn:
		return "sem login"
	case !status.CheckOK && status.CheckError != "":
		return "a verificação falhou: " + cleanOwnerText(status.CheckError, 200)
	case !status.CheckOK:
		return "a versão instalada ainda não passou na verificação"
	}
	return ""
}

func holdText(h agentHold) string {
	what := map[string]string{holdQuota: "cota esgotada", holdLogin: "login recusado",
		holdProvider: "provedor fora do ar", holdUnknownModel: "modelo recusado"}[h.Kind]
	return what + "; volta a ser tentado em " + h.Until.UTC().Format("02/01 às 15:04 UTC")
}

// unusableLocked says why an agent cannot take a run now, or "".
func (s *Service) unusableLocked(e AgentEntry) string {
	if h, held := s.heldLocked(e); held {
		return holdText(h)
	}
	return s.notEligible(e.CLI)
}

// CLICapacity is what fits of one CLI now. Nobody sets a number of agents: the Lead plans with this.
type CLICapacity struct {
	CLI      string `json:"cli"`
	Eligible bool   `json:"eligible"`
	Running  int    `json:"running"`
	MaxRuns  int    `json:"max_runs"`
}

// AgentCapacity lists the runtime CLIs as last read. It is empty without an agent runtime.
func (s *Service) AgentCapacity() []CLICapacity {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, _ := s.cliState.snapshot()
	out := make([]CLICapacity, 0, len(list))
	for _, c := range list {
		eligible := s.notEligible(c.CLI) == ""
		out = append(out, CLICapacity{CLI: c.CLI, Eligible: eligible, Running: c.Running, MaxRuns: c.MaxRuns})
	}
	return out
}

// telegramCLIStates gives the Telegram panel the state of each runtime CLI. It is empty without an agent runtime.
// The mark is the color of the state: ready, full or held, and not usable.
func (s *Service) telegramCLIStates() []telegramCLIStatus {
	var out []telegramCLIStatus
	for _, c := range s.AgentCapacity() {
		v := telegramCLIStatus{Name: cliLabel(c.CLI), Mark: "🟢", State: fmt.Sprintf("pronta, %d de %d em execução", c.Running, c.MaxRuns)}
		s.mu.Lock()
		hold, held := s.activeHoldLocked(c.CLI)
		switch {
		case !c.Eligible:
			v.Mark, v.State = "🔴", "fora da escolha: "+s.notEligible(c.CLI)
		case held:
			v.Mark, v.State = "🟡", holdText(hold)
		case c.MaxRuns == 0:
			v.State = "pronta"
		case c.Running >= c.MaxRuns:
			v.Mark = "🟡"
		}
		s.mu.Unlock()
		out = append(out, v)
	}
	return out
}

// activeHoldLocked is the longest hold that keeps a CLI, or one of its models, out now.
func (s *Service) activeHoldLocked(cli string) (agentHold, bool) {
	var out agentHold
	found := false
	for key, h := range s.state.data.AgentHolds {
		if !strings.HasPrefix(key, cli+"/") || !h.Until.After(utcNow()) || !h.Until.After(out.Until) {
			continue
		}
		if h.Kind == holdLogin {
			if status, ok := s.cliState.status(cli); ok && status.SignedIn && status.passedAfter(h.Since) {
				continue
			}
		}
		out, found = h, true
	}
	return out, found
}
