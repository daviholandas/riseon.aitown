package dispatch

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/store"
)

// The Agentes screen. It shows the CLIs, their logins and the order of each role, and tests a choice. It never
// asks for a credential: a login is renewed with a command in the owner's terminal.

// renewCommands are the sign-in commands of docs/v2/agents-install.md. Hermes is not a CLI of the runtime, so its
// command goes to its own container.
var renewCommands = map[string]string{
	cliClaude: "aitown agent login claude",
	cliCodex:  "aitown agent login codex",
	cliAGY:    "aitown agent login agy",
	cliHermes: "sudo docker exec -it aitown-hermes hermes model",
}

const (
	workstationRenewNote = "O comando roda no terminal da sua estação de trabalho."
	hermesRenewNote      = "O comando roda no terminal do servidor."
)

const piRenewNote = "O pi não tem login: a chave do provedor fica no gateway de credenciais dele, nos segredos da instalação."

type cliView struct {
	CLI        string          `json:"cli"`
	Label      string          `json:"label"`
	Version    string          `json:"version,omitempty"`
	Available  bool            `json:"available"`
	SignedIn   bool            `json:"signed_in"`
	ExpiresAt  time.Time       `json:"expires_at,omitzero"`
	CheckedAt  time.Time       `json:"checked_at,omitzero"`
	CheckOK    bool            `json:"check_ok"`
	CheckError string          `json:"check_error,omitempty"`
	Eligible   bool            `json:"eligible"`
	Reason     string          `json:"reason,omitempty"`
	Renew      string          `json:"renew_command,omitempty"`
	RenewNote  string          `json:"renew_note,omitempty"`
	Running    int             `json:"running"`
	MaxRuns    int             `json:"max_runs"`
	Models     []cliModelCheck `json:"models,omitempty"`
}

type agentEntryView struct {
	AgentEntry
	Label    string   `json:"label"`
	Eligible bool     `json:"eligible"`
	Reason   string   `json:"reason,omitempty"`
	GoodAt   []string `json:"good_at,omitempty"`
	// Warning does not keep the choice out: the model was not tested, or its last test failed.
	Warning string `json:"warning,omitempty"`
}

type cliOption struct {
	CLI       string   `json:"cli"`
	Label     string   `json:"label"`
	Providers []string `json:"providers"`
}

type roleAgentsView struct {
	Role          string           `json:"role"`
	Label         string           `json:"label"`
	Version       int              `json:"version"`
	Customized    bool             `json:"customized"`
	ChangedAt     *time.Time       `json:"changed_at"`
	Entries       []agentEntryView `json:"entries"`
	Default       []AgentEntry     `json:"default"`
	Options       []cliOption      `json:"options"`
	ReviewWarning string           `json:"review_warning,omitempty"`
}

func (s *Service) entryViewLocked(e AgentEntry, goodAt []string) agentEntryView {
	view := agentEntryView{AgentEntry: e, Label: e.label(), Reason: s.unusableLocked(e), GoodAt: slices.Clone(goodAt)}
	view.Eligible = view.Reason == ""
	if status, found := s.cliState.status(e.CLI); found && isRuntimeCLI(e.CLI) {
		switch check, tested := status.model(e.Model); {
		case !tested:
			view.Warning = "Este modelo ainda não foi testado nesta versão."
		case !check.OK:
			view.Warning = "O último teste deste modelo falhou."
			if check.Error != "" {
				view.Warning += " " + cleanOwnerText(check.Error, 200)
			}
		}
	}
	return view
}

func (s *Service) agentsPayload() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, reachable := s.cliState.snapshot()
	clis := []cliView{}
	for _, cli := range append(slices.Clone(runtimeCLIs), cliHermes) {
		view := cliView{CLI: cli, Label: cliLabel(cli), Renew: renewCommands[cli]}
		switch cli {
		case cliPi:
			view.RenewNote = piRenewNote
		case cliHermes:
			view.RenewNote = hermesRenewNote
		default:
			view.RenewNote = workstationRenewNote
		}
		if cli == cliHermes {
			view.Available, view.SignedIn, view.CheckOK, view.Eligible = true, true, true, true
		} else {
			if status, found := s.cliState.status(cli); found {
				view.Version, view.Available, view.SignedIn = status.Version, status.Available, status.SignedIn
				view.ExpiresAt, view.CheckedAt, view.CheckOK = status.ExpiresAt, status.CheckedAt, status.CheckOK
				view.CheckError = cleanOwnerText(status.CheckError, 200)
				view.Running, view.MaxRuns, view.Models = status.Running, status.MaxRuns, status.Models
			}
			view.Reason = s.notEligible(cli)
			view.Eligible = view.Reason == ""
		}
		clis = append(clis, view)
	}
	roleViews := []roleAgentsView{}
	reviewWarning := reviewWarningForTeams(s.teamFor(nil, "engineer"), s.teamFor(nil, "reviewer"))
	for _, role := range agentRoles {
		choice := s.choices.current(role, s.models)
		view := roleAgentsView{Role: role, Label: agentRoleLabel(role), Version: choice.Version, Customized: choice.Customized,
			ChangedAt: choice.ChangedAt, Default: slices.Clone(defaultAgentEntries[role]), Entries: []agentEntryView{}}
		if role == "engineer" || role == "reviewer" {
			view.ReviewWarning = reviewWarning
		}
		for _, e := range choice.Entries {
			view.Entries = append(view.Entries, s.entryViewLocked(e, choice.GoodAt[entryKey(e)]))
		}
		for _, cli := range append([]string{cliHermes}, runtimeCLIs...) {
			if providers := allowedAgentProviders(role, cli); len(providers) > 0 {
				view.Options = append(view.Options, cliOption{CLI: cli, Label: cliLabel(cli), Providers: providers})
			}
		}
		roleViews = append(roleViews, view)
	}
	s.choices.mu.Lock()
	warning := s.choices.warning
	s.choices.mu.Unlock()
	if !reachable && warning == "" {
		warning = "O runtime de agentes não respondeu. Só o Hermes pode receber trabalho agora."
	}
	return map[string]any{"enabled": true, "warning": warning, "clis": clis, "roles": roleViews,
		"limits": map[string]any{"agent_changes": s.cfg.AgentChangeLimit, "task_tokens": s.cfg.TaskTokenLimit}}
}

func (s *Service) getCLIs(w http.ResponseWriter, r *http.Request) {
	if !s.agentMode() {
		reply(w, http.StatusOK, map[string]any{"enabled": false})
		return
	}
	s.refreshCLIs(r.Context())
	reply(w, http.StatusOK, s.agentsPayload())
}

// agentRole checks the request of a write: the runtime is configured and the role exists.
func (s *Service) agentRole(w http.ResponseWriter, r *http.Request) (string, bool) {
	if !s.agentMode() {
		fail(w, http.StatusConflict, "O runtime de agentes não está configurado.")
		return "", false
	}
	role := r.PathValue("role")
	if !slices.Contains(agentRoles, role) {
		fail(w, http.StatusNotFound, "Papel não encontrado.")
		return "", false
	}
	return role, true
}

type roleEntryInput struct {
	AgentEntry
	GoodAt *[]string `json:"good_at"`
}

func (s *Service) putRoleAgents(w http.ResponseWriter, r *http.Request) {
	role, ok := s.agentRole(w, r)
	if !ok {
		return
	}
	var req struct {
		Entries []roleEntryInput `json:"entries"`
		Version *int             `json:"version"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	entries := make([]AgentEntry, len(req.Entries))
	goodAt := make([]*[]string, len(req.Entries))
	for i, item := range req.Entries {
		entries[i] = item.AgentEntry
		if item.GoodAt != nil {
			if err := ValidateGoodAt(*item.GoodAt); err != nil {
				fail(w, http.StatusBadRequest, err.Error())
				return
			}
			goodAt[i] = item.GoodAt
		}
	}
	if err := ValidateAgentChain(role, entries); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	s.saveRoleAgents(w, r, role, entries, goodAt, req.Version)
}

func (s *Service) deleteRoleAgents(w http.ResponseWriter, r *http.Request) {
	role, ok := s.agentRole(w, r)
	if !ok {
		return
	}
	var req struct {
		Version *int `json:"version"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	s.saveRoleAgents(w, r, role, nil, nil, req.Version)
}

func (s *Service) saveRoleAgents(w http.ResponseWriter, r *http.Request, role string, entries []AgentEntry, goodAt []*[]string, version *int) {
	if version == nil {
		fail(w, http.StatusBadRequest, "Informe a versão atual da configuração para salvar.")
		return
	}
	ev := eventFromContext(r.Context(), store.Event{
		Kind:   "agents_changed",
		Detail: eventDetail(map[string]any{"role": role, "entries": formatAgentChain(entries), "restored": len(entries) == 0}),
	})
	switch err := s.choices.setMerged(role, entries, goodAt, *version, s.models, ev); {
	case errors.Is(err, errVersionConflict):
		fail(w, http.StatusConflict, "Os agentes deste papel foram alterados em outra aba ou sessão. Atualize a tela antes de salvar.")
	case err != nil:
		fail(w, http.StatusInternalServerError, "Não foi possível salvar os agentes no disco.")
	default:
		// A card that waits for an agent may take the new order at once.
		s.signalWake()
		reply(w, http.StatusOK, s.agentsPayload())
	}
}

type agentTestResult struct {
	Status   string    `json:"status"` // ok | failed | quota | login | unknown_model | unavailable
	Message  string    `json:"message"`
	TestedAt time.Time `json:"tested_at"`
}

func (s *Service) testRoleAgent(w http.ResponseWriter, r *http.Request) {
	role, ok := s.agentRole(w, r)
	if !ok {
		return
	}
	var req struct {
		Entry AgentEntry `json:"entry"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if err := validateAgentEntry(role, req.Entry); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	s.choices.mu.Lock()
	allowed := s.choices.tests.allow(utcNow())
	s.choices.mu.Unlock()
	if !allowed {
		fail(w, http.StatusTooManyRequests, "Muitos testes em pouco tempo. Aguarde alguns segundos antes de testar novamente.")
		return
	}
	test := s.testRuntimeEntry
	if req.Entry.CLI == cliHermes {
		test = s.testHermesEntry
	}
	outcome, status, err := test(r.Context(), role, req.Entry)
	if err != nil {
		fail(w, status, err.Error())
		return
	}
	if outcome.Status == "ok" {
		s.mu.Lock()
		// The choice just worked: whatever held it out is over.
		for _, kind := range []string{holdQuota, holdUnknownModel} {
			delete(s.state.data.AgentHolds, holdKey(req.Entry, kind))
		}
		err = s.save()
		s.mu.Unlock()
		if err != nil {
			fail(w, http.StatusInternalServerError, "O teste passou, mas não foi possível gravar o estado.")
			return
		}
		s.signalWake()
	}
	reply(w, http.StatusOK, outcome)
}

func (s *Service) testRuntimeEntry(ctx context.Context, _ string, e AgentEntry) (agentTestResult, int, error) {
	status, code, err := s.agentRuntime.checkCLI(ctx, e.CLI, e.Model)
	if err != nil {
		switch code {
		case http.StatusTooManyRequests:
			return agentTestResult{}, code, errors.New("O servidor não tem espaço para o teste agora. Aguarde uma execução terminar.")
		case http.StatusConflict:
			return agentTestResult{}, code, errors.New("Já há um teste desta CLI em andamento.")
		case http.StatusServiceUnavailable:
			return agentTestResult{}, code, errors.New("A CLI está sem login válido, ou o runtime de agentes está reiniciando.")
		}
		return agentTestResult{}, http.StatusBadGateway, errors.New("O runtime de agentes não concluiu o teste.")
	}
	s.cliState.put(status)
	// The answer is about the model that was asked.
	ok, why := status.CheckOK, status.CheckError
	if check, found := status.model(e.Model); found {
		ok, why = check.OK, check.Error
	}
	out := agentTestResult{Status: "ok", Message: e.label() + " respondeu.", TestedAt: utcNow()}
	if !ok {
		out.Status, out.Message = "failed", e.label()+" não passou no teste."
		if why != "" {
			out.Message += " " + cleanOwnerText(why, 200)
		}
	}
	return out, http.StatusOK, nil
}

func (s *Service) testHermesEntry(ctx context.Context, role string, e AgentEntry) (agentTestResult, int, error) {
	raw, status, err := s.runner.testModels(ctx, role, []ModelEntry{{Provider: e.Provider, Model: e.Model}})
	switch {
	case err != nil:
		return agentTestResult{}, http.StatusBadGateway, errors.New("Não foi possível falar com o Hermes para testar.")
	case status == http.StatusBadRequest:
		return agentTestResult{}, status, errors.New("O Hermes recusou este provedor ou modelo para o papel.")
	case status == http.StatusConflict || status == http.StatusTooManyRequests:
		return agentTestResult{}, status, errors.New("O Hermes está ocupado. Aguarde para testar de novo.")
	case status != http.StatusOK || len(raw.Results) != 1:
		return agentTestResult{}, http.StatusBadGateway, errors.New("O Hermes não conseguiu concluir o teste.")
	}
	st := raw.Results[0].Status
	if !slices.Contains([]string{"ok", "quota", "login", "unknown_model"}, st) {
		st = "unavailable"
	}
	return agentTestResult{Status: st, Message: e.label() + ": " + testStatusLabel(st) + ".", TestedAt: utcNow()}, http.StatusOK, nil
}
