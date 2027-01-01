package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	claudeProvider = "claude-subscription-directsdk-experimental"
	modelsFileName = "models.json"
	maxModelCount  = 4
)

var kiloAllowedOwners = []string{"xiaomi", "qwen", "moonshotai", "google", "deepseek"}

// ModelEntry represents one ordered provider/model choice for a factory role.
type ModelEntry struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

type rolePolicy struct {
	role             string
	label            string
	profile          string
	allowedProviders []string
	defaultModels    []ModelEntry
}

// Single source of truth mirroring factory/config/roles.yaml and factory/profiles/*/config.yaml.
// TestModelPoliciesMatchFactory verifies both stay in sync.
var modelPolicies = []rolePolicy{
	{
		role:             "lead",
		label:            "Lead",
		profile:          "architect-lead",
		allowedProviders: []string{claudeProvider, "openai-codex", "minimax"},
		defaultModels: []ModelEntry{
			{Provider: claudeProvider, Model: "claude-sonnet-5-6"},
			{Provider: "openai-codex", Model: "gpt-6.2-sol"},
			{Provider: "minimax", Model: "MiniMax-M4"},
		},
	},
	{
		role:             "engineer",
		label:            "Engineer",
		profile:          "engineer",
		allowedProviders: []string{"openai-codex", "minimax", claudeProvider},
		defaultModels: []ModelEntry{
			{Provider: "openai-codex", Model: "gpt-6.2-sol"},
			{Provider: "minimax", Model: "MiniMax-M4"},
			{Provider: claudeProvider, Model: "claude-sonnet-5-6"},
		},
	},
	{
		role:             "reviewer",
		label:            "Reviewer",
		profile:          "reviewer",
		allowedProviders: []string{"zai", "kilo"},
		defaultModels: []ModelEntry{
			{Provider: "zai", Model: "glm-5.4"},
			{Provider: "kilo", Model: "xiaomi/mimo-v2.6-pro"},
			{Provider: "kilo", Model: "qwen/qwen3.8-flash"},
		},
	},
}

func policyForRole(role string) (rolePolicy, bool) {
	for _, p := range modelPolicies {
		if p.role == role {
			return p, true
		}
	}
	return rolePolicy{}, false
}

func allowedProviderNames(providers []string) string {
	names := make([]string, 0, len(providers))
	for _, p := range providers {
		if label := providerLabel(p); label != "" {
			names = append(names, label)
		} else {
			names = append(names, p)
		}
	}
	if len(names) <= 1 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " e " + names[len(names)-1]
}

// ValidateModelChain checks an owner-selected ordered list of models against the role policy.
// Returned errors are safe pt-BR messages ready for the dashboard.
func ValidateModelChain(role string, entries []ModelEntry) error {
	policy, ok := policyForRole(role)
	if !ok {
		return errors.New("Papel inválido.")
	}
	if len(entries) < 1 || len(entries) > maxModelCount {
		return errors.New("Escolha entre 1 e 4 modelos.")
	}
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if !slices.Contains(policy.allowedProviders, entry.Provider) {
			name := providerLabel(entry.Provider)
			if name == "" {
				name = entry.Provider
			}
			if role == "reviewer" {
				return fmt.Errorf("O provedor %s não é permitido para o Reviewer. Para manter o Reviewer independente do Lead e do Engineer, apenas %s são permitidos.", name, allowedProviderNames(policy.allowedProviders))
			}
			return fmt.Errorf("O provedor %s não é permitido para o papel %s. Provedores permitidos: %s.", name, policy.label, allowedProviderNames(policy.allowedProviders))
		}
		if !publishedModel.MatchString(entry.Model) {
			return errors.New("Identificador de modelo inválido. Use apenas letras, números e . _ : / - (máximo de 96 caracteres).")
		}
		if entry.Provider == "zai" && !strings.HasPrefix(strings.ToLower(entry.Model), "glm-") {
			return errors.New("Para Z.AI, o identificador do modelo precisa começar com \"glm-\".")
		}
		if entry.Provider == "kilo" {
			owner, name, hasSlash := strings.Cut(strings.ToLower(entry.Model), "/")
			if !hasSlash || name == "" || !slices.Contains(kiloAllowedOwners, owner) {
				return fmt.Errorf("O modelo %q não está na lista permitida do Kilo. Use o formato dono/modelo com um dos donos permitidos pela fábrica: %s.", entry.Model, strings.Join(kiloAllowedOwners, ", "))
			}
		}
		dupKey := entry.Provider + "\x00" + strings.ToLower(entry.Model)
		if seen[dupKey] {
			return errors.New("Não repita o mesmo provedor e modelo na lista.")
		}
		seen[dupKey] = true
	}
	return nil
}

func formatModelChain(entries []ModelEntry) string {
	parts := make([]string, 0, len(entries))
	for _, e := range entries {
		parts = append(parts, e.Provider+":"+e.Model)
	}
	return strings.Join(parts, ",")
}

type storedRoleModels struct {
	Models    []ModelEntry `json:"models,omitempty"`
	Version   int          `json:"version"`
	ChangedAt *time.Time   `json:"changed_at,omitempty"`
}

type modelsDisk struct {
	Roles map[string]storedRoleModels `json:"roles"`
}

type rateGate struct {
	minGap time.Duration
	max    int
	window time.Duration
	hits   []time.Time
}

func (g *rateGate) allow(now time.Time) bool {
	cutoff := now.Add(-g.window)
	kept := g.hits[:0]
	for _, ts := range g.hits {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	g.hits = kept
	if len(g.hits) > 0 && now.Sub(g.hits[len(g.hits)-1]) < g.minGap {
		return false
	}
	if len(g.hits) >= g.max {
		return false
	}
	g.hits = append(g.hits, now)
	return true
}

var (
	errUnknownRole     = errors.New("unknown role")
	errVersionConflict = errors.New("model version conflict")
)

type modelStore struct {
	dir     string
	mu      sync.Mutex
	data    modelsDisk
	warning string
	refresh rateGate
	tests   rateGate
}

func openModelStore(dir string) *modelStore {
	ms := &modelStore{
		dir:     dir,
		data:    modelsDisk{Roles: map[string]storedRoleModels{}},
		refresh: rateGate{minGap: 10 * time.Second, max: 4, window: time.Minute},
		tests:   rateGate{minGap: 5 * time.Second, max: 6, window: 2 * time.Minute},
	}
	path := filepath.Join(dir, modelsFileName)
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ms
	}
	if err != nil {
		ms.warning = "Não foi possível ler os modelos salvos; usando o padrão da imagem."
		slog.Warn("dispatcher could not read models file, using image defaults", "error", err)
		return ms
	}
	var loaded modelsDisk
	if err := json.Unmarshal(raw, &loaded); err != nil || loaded.Roles == nil {
		ms.warning = "O arquivo de modelos salvos está inválido; usando o padrão da imagem."
		slog.Warn("dispatcher found invalid models file, using image defaults")
		return ms
	}
	var badRoles []string
	for role, entry := range loaded.Roles {
		policy, ok := policyForRole(role)
		if !ok {
			continue
		}
		if entry.Version < 0 {
			entry.Version = 0
		}
		if len(entry.Models) > 0 {
			if err := ValidateModelChain(role, entry.Models); err != nil {
				badRoles = append(badRoles, policy.label)
				slog.Warn("dispatcher ignored invalid stored model selection", "role", role, "reason", err.Error())
				entry.Models = nil
				entry.ChangedAt = nil
			}
		}
		ms.data.Roles[role] = entry
	}
	if len(badRoles) > 0 {
		slices.Sort(badRoles)
		ms.warning = fmt.Sprintf("A configuração salva de %s era inválida e voltou para o padrão da imagem.", strings.Join(badRoles, ", "))
	}
	return ms
}

func (ms *modelStore) saveLocked() error {
	f, err := os.CreateTemp(ms.dir, ".models-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err = json.NewEncoder(f).Encode(ms.data); err != nil {
		return err
	}
	if err = f.Chmod(0600); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(ms.dir, modelsFileName)); err != nil {
		return err
	}
	d, err := os.Open(ms.dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (ms *modelStore) pinnedForRun(role string) []ModelEntry {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	stored, ok := ms.data.Roles[role]
	if !ok || len(stored.Models) == 0 {
		return nil
	}
	return slices.Clone(stored.Models)
}

func (ms *modelStore) currentLocked(role string) ([]ModelEntry, bool, int, *time.Time) {
	policy, _ := policyForRole(role)
	stored, ok := ms.data.Roles[role]
	if !ok || len(stored.Models) == 0 {
		return slices.Clone(policy.defaultModels), false, stored.Version, stored.ChangedAt
	}
	return slices.Clone(stored.Models), true, stored.Version, stored.ChangedAt
}

func (ms *modelStore) put(role string, entries []ModelEntry, expectedVersion int) (oldModels, newModels []ModelEntry, version int, err error) {
	if _, ok := policyForRole(role); !ok {
		return nil, nil, 0, errUnknownRole
	}
	if err := ValidateModelChain(role, entries); err != nil {
		return nil, nil, 0, err
	}
	ms.mu.Lock()
	defer ms.mu.Unlock()
	oldModels, _, currentVer, _ := ms.currentLocked(role)
	if expectedVersion != currentVer {
		return nil, nil, currentVer, errVersionConflict
	}
	prev := ms.data.Roles[role]
	now := utcNow()
	next := storedRoleModels{
		Models:    slices.Clone(entries),
		Version:   currentVer + 1,
		ChangedAt: &now,
	}
	ms.data.Roles[role] = next
	if err := ms.saveLocked(); err != nil {
		ms.data.Roles[role] = prev
		return nil, nil, currentVer, err
	}
	ms.warning = ""
	slog.Info("dispatcher role models updated",
		"role", role,
		"old", formatModelChain(oldModels),
		"new", formatModelChain(next.Models),
		"version", next.Version,
	)
	return oldModels, slices.Clone(next.Models), next.Version, nil
}

func (ms *modelStore) reset(role string, expectedVersion *int) (oldModels, newModels []ModelEntry, version int, err error) {
	policy, ok := policyForRole(role)
	if !ok {
		return nil, nil, 0, errUnknownRole
	}
	ms.mu.Lock()
	defer ms.mu.Unlock()
	oldModels, _, currentVer, _ := ms.currentLocked(role)
	if expectedVersion != nil && *expectedVersion != currentVer {
		return nil, nil, currentVer, errVersionConflict
	}
	prev := ms.data.Roles[role]
	now := utcNow()
	next := storedRoleModels{
		Models:    nil,
		Version:   currentVer + 1,
		ChangedAt: &now,
	}
	ms.data.Roles[role] = next
	if err := ms.saveLocked(); err != nil {
		ms.data.Roles[role] = prev
		return nil, nil, currentVer, err
	}
	ms.warning = ""
	slog.Info("dispatcher role models restored to default",
		"role", role,
		"old", formatModelChain(oldModels),
		"new", formatModelChain(policy.defaultModels),
		"version", next.Version,
	)
	return oldModels, slices.Clone(policy.defaultModels), next.Version, nil
}

type catalogModelView struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type catalogProviderView struct {
	Provider  string             `json:"provider"`
	Label     string             `json:"label"`
	OK        bool               `json:"ok"`
	ErrorKind string             `json:"error_kind,omitempty"`
	Error     string             `json:"error,omitempty"`
	FetchedAt string             `json:"fetched_at,omitempty"`
	Models    []catalogModelView `json:"models"`
}

type catalogView struct {
	FetchedAt string                `json:"fetched_at,omitempty"`
	Cached    bool                  `json:"cached"`
	Providers []catalogProviderView `json:"providers"`
}

type runnerCatalogResponse struct {
	FetchedAt   string `json:"fetched_at"`
	Cached      bool   `json:"cached"`
	RateLimited bool   `json:"rate_limited,omitempty"`
	Providers   []struct {
		Provider  string             `json:"provider"`
		Label     string             `json:"label"`
		OK        bool               `json:"ok"`
		ErrorKind string             `json:"error_kind"`
		FetchedAt string             `json:"fetched_at"`
		Models    []catalogModelView `json:"models"`
	} `json:"providers"`
}

func catalogErrorMessage(kind string) string {
	switch kind {
	case "login":
		return "Login necessário ou vencido para consultar este provedor."
	case "quota":
		return "Cota temporariamente esgotada neste provedor."
	case "not_configured":
		return "Provedor não configurado no servidor."
	default:
		return "Não foi possível consultar a lista agora. Você pode digitar o identificador exato."
	}
}

func unavailableCatalog() catalogView {
	providers := make([]catalogProviderView, 0, 5)
	for _, p := range []string{claudeProvider, "openai-codex", "minimax", "zai", "kilo"} {
		providers = append(providers, catalogProviderView{
			Provider:  p,
			Label:     providerLabel(p),
			OK:        false,
			ErrorKind: "unavailable",
			Error:     catalogErrorMessage("unavailable"),
			Models:    []catalogModelView{},
		})
	}
	return catalogView{Providers: providers}
}

func convertRunnerCatalog(raw runnerCatalogResponse) catalogView {
	providers := make([]catalogProviderView, 0, len(raw.Providers))
	for _, p := range raw.Providers {
		label := providerLabel(p.Provider)
		if label == "" {
			label = p.Label
		}
		models := p.Models
		if models == nil {
			models = []catalogModelView{}
		}
		msg := ""
		if !p.OK {
			msg = catalogErrorMessage(p.ErrorKind)
		}
		providers = append(providers, catalogProviderView{
			Provider:  p.Provider,
			Label:     label,
			OK:        p.OK,
			ErrorKind: p.ErrorKind,
			Error:     msg,
			FetchedAt: p.FetchedAt,
			Models:    models,
		})
	}
	return catalogView{
		FetchedAt: raw.FetchedAt,
		Cached:    raw.Cached,
		Providers: providers,
	}
}

func (r runner) clientWithTimeout(timeout time.Duration) *http.Client {
	if r.client == nil {
		return &http.Client{Timeout: timeout}
	}
	return &http.Client{
		Timeout:       timeout,
		Transport:     r.client.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (r runner) fetchCatalog(ctx context.Context, refresh bool) (runnerCatalogResponse, int, error) {
	method, path := "GET", "/models"
	if refresh {
		method, path = "POST", "/models/refresh"
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://runner"+path, nil)
	if err != nil {
		return runnerCatalogResponse{}, 0, err
	}
	resp, err := r.clientWithTimeout(30 * time.Second).Do(req)
	if err != nil {
		return runnerCatalogResponse{}, 0, errors.New("runner unavailable")
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
	if err != nil || len(data) > 4<<20 {
		return runnerCatalogResponse{}, resp.StatusCode, errors.New("invalid catalog response")
	}
	var out runnerCatalogResponse
	if json.Unmarshal(data, &out) != nil {
		return runnerCatalogResponse{}, resp.StatusCode, errors.New("invalid catalog json")
	}
	return out, resp.StatusCode, nil
}

type runnerTestResponse struct {
	Role     string `json:"role"`
	TestedAt string `json:"tested_at"`
	AllOK    bool   `json:"all_ok"`
	Results  []struct {
		Provider  string `json:"provider"`
		Model     string `json:"model"`
		Status    string `json:"status"`
		LatencyMS int64  `json:"latency_ms"`
		RetryAt   *int64 `json:"retry_at,omitempty"`
	} `json:"results"`
	ErrorKind string `json:"error_kind,omitempty"`
}

func (r runner) testModels(ctx context.Context, role string, entries []ModelEntry) (runnerTestResponse, int, error) {
	payload, err := json.Marshal(struct {
		Role   string       `json:"role"`
		Models []ModelEntry `json:"models"`
	}{Role: role, Models: entries})
	if err != nil {
		return runnerTestResponse{}, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "http://runner/models/test", bytes.NewReader(payload))
	if err != nil {
		return runnerTestResponse{}, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.clientWithTimeout(150 * time.Second).Do(req)
	if err != nil {
		return runnerTestResponse{}, 0, errors.New("runner unavailable")
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, (256<<10)+1))
	if err != nil || len(data) > 256<<10 {
		return runnerTestResponse{}, resp.StatusCode, errors.New("invalid test response")
	}
	var out runnerTestResponse
	if json.Unmarshal(data, &out) != nil && resp.StatusCode == http.StatusOK {
		return runnerTestResponse{}, resp.StatusCode, errors.New("invalid test json")
	}
	return out, resp.StatusCode, nil
}

func testStatusLabel(status string) string {
	switch status {
	case "ok":
		return "respondeu"
	case "quota":
		return "cota esgotada"
	case "login":
		return "login vencido"
	case "unknown_model":
		return "modelo inexistente ou sem acesso"
	default:
		return "indisponível"
	}
}

func (s *Service) activeSlots() (int, map[string]bool) {
	s.mu.Lock()
	total := 0
	byRole := map[string]bool{}
	for _, rec := range s.state.data.Items {
		if rec == nil {
			continue
		}
		for _, unit := range rec.units() {
			if unit.Active != nil {
				total++
				byRole[unit.Active.Role] = true
			}
		}
	}
	s.mu.Unlock()
	if s.prepareStore != nil {
		if prepActive := s.prepareStore.activeRunCount(); prepActive > 0 {
			total += prepActive
			byRole["lead"] = true
		}
	}
	return total, byRole
}

type roleModelsView struct {
	Role             string       `json:"role"`
	Label            string       `json:"label"`
	Profile          string       `json:"profile"`
	AllowedProviders []string     `json:"allowed_providers"`
	Current          []ModelEntry `json:"current"`
	Default          []ModelEntry `json:"default"`
	Customized       bool         `json:"customized"`
	Version          int          `json:"version"`
	ChangedAt        *time.Time   `json:"changed_at"`
	ActiveRun        bool         `json:"active_run"`
}

func (s *Service) buildModelsPayload(catalog catalogView) map[string]any {
	activeCount, byRole := s.activeSlots()
	s.models.mu.Lock()
	warning := s.models.warning
	views := make([]roleModelsView, 0, len(modelPolicies))
	for _, policy := range modelPolicies {
		current, customized, version, changedAt := s.models.currentLocked(policy.role)
		views = append(views, roleModelsView{
			Role:             policy.role,
			Label:            policy.label,
			Profile:          policy.profile,
			AllowedProviders: slices.Clone(policy.allowedProviders),
			Current:          current,
			Default:          slices.Clone(policy.defaultModels),
			Customized:       customized,
			Version:          version,
			ChangedAt:        changedAt,
			ActiveRun:        byRole[policy.role],
		})
	}
	s.models.mu.Unlock()
	return map[string]any{
		"warning":             warning,
		"slot_busy":           activeCount >= s.cfg.Concurrent,
		"kilo_allowed_owners": slices.Clone(kiloAllowedOwners),
		"roles":               views,
		"catalog":             catalog,
	}
}

func (s *Service) getModels(w http.ResponseWriter, r *http.Request) {
	raw, status, err := s.runner.fetchCatalog(r.Context(), false)
	catalog := unavailableCatalog()
	if err == nil && status == http.StatusOK {
		catalog = convertRunnerCatalog(raw)
	}
	reply(w, http.StatusOK, s.buildModelsPayload(catalog))
}

func (s *Service) refreshModelsCatalog(w http.ResponseWriter, r *http.Request) {
	var empty struct{}
	if !readOptionalJSON(w, r, &empty) {
		return
	}
	s.models.mu.Lock()
	allowed := s.models.refresh.allow(utcNow())
	s.models.mu.Unlock()
	if !allowed {
		fail(w, http.StatusTooManyRequests, "Aguarde alguns segundos antes de atualizar a lista de modelos novamente.")
		return
	}
	raw, status, err := s.runner.fetchCatalog(r.Context(), true)
	if err != nil {
		fail(w, http.StatusBadGateway, "Não foi possível consultar o Hermes para atualizar a lista de modelos.")
		return
	}
	if status == http.StatusTooManyRequests || raw.RateLimited {
		fail(w, http.StatusTooManyRequests, "Aguarde alguns segundos antes de atualizar a lista de modelos novamente.")
		return
	}
	if status != http.StatusOK {
		fail(w, http.StatusBadGateway, "Não foi possível atualizar a lista de modelos agora.")
		return
	}
	reply(w, http.StatusOK, s.buildModelsPayload(convertRunnerCatalog(raw)))
}

func (s *Service) testRoleModels(w http.ResponseWriter, r *http.Request) {
	role := r.PathValue("role")
	if _, ok := policyForRole(role); !ok {
		fail(w, http.StatusNotFound, "Papel não encontrado.")
		return
	}
	var req struct {
		Models []ModelEntry `json:"models"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if err := ValidateModelChain(role, req.Models); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	activeCount, _ := s.activeSlots()
	if activeCount >= s.cfg.Concurrent {
		fail(w, http.StatusConflict, "Há uma execução em andamento ocupando a única vaga. Aguarde ela terminar para testar os modelos.")
		return
	}
	s.models.mu.Lock()
	allowed := s.models.tests.allow(utcNow())
	s.models.mu.Unlock()
	if !allowed {
		fail(w, http.StatusTooManyRequests, "Muitos testes em pouco tempo. Aguarde alguns segundos antes de testar novamente.")
		return
	}
	raw, status, err := s.runner.testModels(r.Context(), role, req.Models)
	if err != nil {
		fail(w, http.StatusBadGateway, "Não foi possível falar com o Hermes para testar os modelos.")
		return
	}
	switch status {
	case http.StatusConflict:
		fail(w, http.StatusConflict, "Há uma execução ou outro teste em andamento ocupando a vaga. Aguarde terminar para testar.")
		return
	case http.StatusTooManyRequests:
		fail(w, http.StatusTooManyRequests, "Aguarde alguns segundos antes de testar os modelos novamente.")
		return
	case http.StatusBadRequest:
		fail(w, http.StatusBadRequest, "Lista de modelos recusada pelo Hermes.")
		return
	case http.StatusServiceUnavailable:
		fail(w, http.StatusServiceUnavailable, "O Hermes está reiniciando ou indisponível no momento.")
		return
	case http.StatusOK:
	default:
		fail(w, http.StatusBadGateway, "O Hermes não conseguiu concluir o teste dos modelos.")
		return
	}
	type testEntryView struct {
		Provider  string     `json:"provider"`
		Model     string     `json:"model"`
		Status    string     `json:"status"`
		Label     string     `json:"label"`
		LatencyMS int64      `json:"latency_ms"`
		RetryAt   *time.Time `json:"retry_at"`
	}
	results := make([]testEntryView, 0, len(raw.Results))
	allOK := len(raw.Results) > 0
	for _, item := range raw.Results {
		st := item.Status
		switch st {
		case "ok", "quota", "login", "unknown_model", "unavailable":
		default:
			st = "unavailable"
		}
		if st != "ok" {
			allOK = false
		}
		var retryAt *time.Time
		if st == "quota" && item.RetryAt != nil {
			t := time.Unix(*item.RetryAt, 0).UTC()
			if t.After(utcNow()) && !t.After(utcNow().AddDate(0, 0, 366)) {
				retryAt = &t
			}
		}
		results = append(results, testEntryView{
			Provider:  item.Provider,
			Model:     item.Model,
			Status:    st,
			Label:     testStatusLabel(st),
			LatencyMS: item.LatencyMS,
			RetryAt:   retryAt,
		})
	}
	reply(w, http.StatusOK, map[string]any{
		"role":      role,
		"tested_at": raw.TestedAt,
		"all_ok":    allOK,
		"results":   results,
	})
}

func (s *Service) putRoleModels(w http.ResponseWriter, r *http.Request) {
	if s.agentMode() {
		// models.json stays as it was, for a return to the Hermes-only dispatcher.
		fail(w, http.StatusConflict, "Com o runtime de agentes, a ordem de cada papel é escolhida por CLI e modelo. Atualize a tela.")
		return
	}
	role := r.PathValue("role")
	if _, ok := policyForRole(role); !ok {
		fail(w, http.StatusNotFound, "Papel não encontrado.")
		return
	}
	var req struct {
		Models  []ModelEntry `json:"models"`
		Version *int         `json:"version"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Version == nil {
		fail(w, http.StatusBadRequest, "Informe a versão atual da configuração para salvar.")
		return
	}
	_, _, _, err := s.models.put(role, req.Models, *req.Version)
	switch {
	case errors.Is(err, errUnknownRole):
		fail(w, http.StatusNotFound, "Papel não encontrado.")
		return
	case errors.Is(err, errVersionConflict):
		fail(w, http.StatusConflict, "Os modelos deste papel foram alterados em outra aba ou sessão. Atualize a tela antes de salvar.")
		return
	case err != nil:
		if ValidateModelChain(role, req.Models) != nil {
			fail(w, http.StatusBadRequest, err.Error())
		} else {
			fail(w, http.StatusInternalServerError, "Não foi possível salvar os modelos no disco.")
		}
		return
	}
	raw, status, fetchErr := s.runner.fetchCatalog(r.Context(), false)
	catalog := unavailableCatalog()
	if fetchErr == nil && status == http.StatusOK {
		catalog = convertRunnerCatalog(raw)
	}
	reply(w, http.StatusOK, s.buildModelsPayload(catalog))
}

func (s *Service) deleteRoleModels(w http.ResponseWriter, r *http.Request) {
	if s.agentMode() {
		// models.json stays as it was, for a return to the Hermes-only dispatcher.
		fail(w, http.StatusConflict, "Com o runtime de agentes, a ordem de cada papel é escolhida por CLI e modelo. Atualize a tela.")
		return
	}
	role := r.PathValue("role")
	if _, ok := policyForRole(role); !ok {
		fail(w, http.StatusNotFound, "Papel não encontrado.")
		return
	}
	var req struct {
		Version *int `json:"version"`
	}
	if !readOptionalJSON(w, r, &req) {
		return
	}
	if req.Version == nil {
		if q := r.URL.Query().Get("version"); q != "" {
			v, err := strconv.Atoi(q)
			if err != nil {
				fail(w, http.StatusBadRequest, "Versão inválida.")
				return
			}
			req.Version = &v
		}
	}
	_, _, _, err := s.models.reset(role, req.Version)
	switch {
	case errors.Is(err, errUnknownRole):
		fail(w, http.StatusNotFound, "Papel não encontrado.")
		return
	case errors.Is(err, errVersionConflict):
		fail(w, http.StatusConflict, "Os modelos deste papel foram alterados em outra aba ou sessão. Atualize a tela antes de restaurar.")
		return
	case err != nil:
		fail(w, http.StatusInternalServerError, "Não foi possível restaurar o padrão dos modelos.")
		return
	}
	raw, status, fetchErr := s.runner.fetchCatalog(r.Context(), false)
	catalog := unavailableCatalog()
	if fetchErr == nil && status == http.StatusOK {
		catalog = convertRunnerCatalog(raw)
	}
	reply(w, http.StatusOK, s.buildModelsPayload(catalog))
}
