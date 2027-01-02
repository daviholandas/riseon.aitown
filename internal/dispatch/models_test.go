package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/daviholandas/riseon.aitown/internal/store"
)

func TestModelPoliciesMatchFactory(t *testing.T) {
	raw, err := os.ReadFile("../../factory/config/roles.yaml")
	if err != nil {
		t.Fatalf("read roles.yaml: %v", err)
	}
	var reg struct {
		Roles map[string]struct {
			ProfileDir string   `yaml:"profile_dir"`
			Providers  []string `yaml:"providers"`
		} `yaml:"roles"`
	}
	if err := yaml.Unmarshal(raw, &reg); err != nil {
		t.Fatalf("parse roles.yaml: %v", err)
	}
	if len(modelPolicies) != len(reg.Roles) {
		t.Fatalf("policy count %d != roles.yaml %d", len(modelPolicies), len(reg.Roles))
	}
	for _, policy := range modelPolicies {
		entry, ok := reg.Roles[policy.profile]
		if !ok {
			t.Fatalf("profile %q missing from roles.yaml", policy.profile)
		}
		if !slices.Equal(policy.allowedProviders, entry.Providers) {
			t.Fatalf("%s allowedProviders %v != roles.yaml %v", policy.role, policy.allowedProviders, entry.Providers)
		}
		cfgRaw, err := os.ReadFile(filepath.Join("../..", entry.ProfileDir, "config.yaml"))
		if err != nil {
			t.Fatalf("read %s config.yaml: %v", policy.profile, err)
		}
		var cfg struct {
			Model struct {
				Provider string `yaml:"provider"`
				Default  string `yaml:"default"`
			} `yaml:"model"`
			Fallback []ModelEntry `yaml:"fallback_providers"`
		}
		if err := yaml.Unmarshal(cfgRaw, &cfg); err != nil {
			t.Fatalf("parse %s config.yaml: %v", policy.profile, err)
		}
		want := append([]ModelEntry{{Provider: cfg.Model.Provider, Model: cfg.Model.Default}}, cfg.Fallback...)
		if !slices.Equal(policy.defaultModels, want) {
			t.Fatalf("%s defaultModels %v != profile %v", policy.role, policy.defaultModels, want)
		}
		if err := ValidateModelChain(policy.role, policy.defaultModels); err != nil {
			t.Fatalf("%s defaultModels failed ValidateModelChain: %v", policy.role, err)
		}
		for _, m := range policy.defaultModels {
			if !validProvider(policy.role, m.Provider, m.Model) {
				t.Fatalf("validProvider rejected default model %s/%s for %s", m.Provider, m.Model, policy.role)
			}
		}
	}
}

func TestValidateModelChainAndValidProviderSync(t *testing.T) {
	valid := []struct {
		role   string
		models []ModelEntry
	}{
		{"lead", []ModelEntry{{claudeProvider, "claude-opus-5-6"}, {"minimax", "MiniMax-M4"}}},
		{"engineer", []ModelEntry{{"openai-codex", "gpt-6.2-sol"}}},
		{"reviewer", []ModelEntry{{"zai", "glm-5.5"}, {"kilo", "deepseek/deepseek-r2"}}},
	}
	for _, tc := range valid {
		if err := ValidateModelChain(tc.role, tc.models); err != nil {
			t.Fatalf("expected valid for %s: %v", tc.role, err)
		}
		for _, m := range tc.models {
			if !validProvider(tc.role, m.Provider, m.Model) {
				t.Fatalf("validProvider must accept %s %s:%s", tc.role, m.Provider, m.Model)
			}
		}
	}

	if err := ValidateModelChain("reviewer", []ModelEntry{{"openai-codex", "gpt-6.2-sol"}}); err == nil || !strings.Contains(err.Error(), "independente") {
		t.Fatalf("expected reviewer independence pt-BR message, got: %v", err)
	}
	if err := ValidateModelChain("reviewer", []ModelEntry{{"kilo", "openai/gpt-5"}}); err == nil || !strings.Contains(err.Error(), "xiaomi") {
		t.Fatalf("expected Kilo allowlist pt-BR message, got: %v", err)
	}
	if err := ValidateModelChain("reviewer", []ModelEntry{{"kilo", "xiaomi"}}); err == nil {
		t.Fatalf("expected bare kilo owner to be rejected")
	}
	if validProvider("reviewer", "kilo", "xiaomi") {
		t.Fatalf("validProvider must reject bare kilo owner without model name")
	}
	if err := ValidateModelChain("reviewer", []ModelEntry{{"zai", "other-5"}}); err == nil || !strings.Contains(err.Error(), "glm-") {
		t.Fatalf("expected Z.AI glm- error, got: %v", err)
	}
	if err := ValidateModelChain("lead", []ModelEntry{{"minimax", "MiniMax-M4"}, {"minimax", "minimax-m4"}}); err == nil {
		t.Fatalf("expected duplicate error")
	}
	if err := ValidateModelChain("lead", nil); err == nil {
		t.Fatalf("expected empty list error")
	}
	if err := ValidateModelChain("lead", []ModelEntry{
		{"minimax", "m1"}, {"minimax", "m2"}, {"minimax", "m3"}, {"minimax", "m4"}, {"minimax", "m5"},
	}); err == nil {
		t.Fatalf("expected max 4 error")
	}
}

func TestModelStorePersistenceAndFallback(t *testing.T) {
	dir := t.TempDir()
	db := testDB(t, dir)
	ms := openModelStore(db)
	if ms.warning != "" {
		t.Fatalf("missing file should have no warning, got %q", ms.warning)
	}
	if pinned := ms.pinnedForRun("engineer"); pinned != nil {
		t.Fatalf("default role should pin nil, got %v", pinned)
	}

	custom := []ModelEntry{{"minimax", "MiniMax-M4"}, {"openai-codex", "gpt-6.2-sol"}}
	if _, _, ver, err := ms.put("engineer", custom, 0); err != nil || ver != 1 {
		t.Fatalf("put failed: ver=%d err=%v", ver, err)
	}
	if _, _, _, err := ms.put("engineer", custom, 0); err != errVersionConflict {
		t.Fatalf("expected version conflict, got %v", err)
	}

	// Reopen simulates restart/reinstall with the same volume.
	reopened := openModelStore(db)
	if reopened.warning != "" {
		t.Fatalf("unexpected warning: %q", reopened.warning)
	}
	got := reopened.pinnedForRun("engineer")
	if !slices.Equal(got, custom) {
		t.Fatalf("persisted models mismatch: got %v want %v", got, custom)
	}

	// Reset restores default and increments version.
	if _, _, ver, err := reopened.reset("engineer", ptr(1)); err != nil || ver != 2 {
		t.Fatalf("reset failed: ver=%d err=%v", ver, err)
	}
	if reopened.pinnedForRun("engineer") != nil {
		t.Fatalf("expected nil after reset")
	}

	// Corrupt JSON falls back safely with warning.
	if err := db.Save(store.Change{Documents: map[string][]byte{modelsDocument: []byte("{corrupt")}}); err != nil {
		t.Fatal(err)
	}
	corrupt := openModelStore(db)
	if corrupt.warning == "" {
		t.Fatalf("corrupt file must report a warning")
	}
	if corrupt.pinnedForRun("engineer") != nil {
		t.Fatalf("corrupt file must fall back to default")
	}

	// Invalid single role falls back only that role.
	partial := modelsDisk{Roles: map[string]storedRoleModels{
		"reviewer": {Models: []ModelEntry{{"openai-codex", "gpt-6.2-sol"}}, Version: 3},
		"engineer": {Models: custom, Version: 2},
	}}
	if err := saveDocument(db, modelsDocument, partial); err != nil {
		t.Fatal(err)
	}
	mixed := openModelStore(db)
	if !strings.Contains(mixed.warning, "Reviewer") {
		t.Fatalf("expected Reviewer warning, got %q", mixed.warning)
	}
	if mixed.pinnedForRun("reviewer") != nil {
		t.Fatalf("invalid reviewer config must fall back to default")
	}
	if !slices.Equal(mixed.pinnedForRun("engineer"), custom) {
		t.Fatalf("valid engineer config should stay intact")
	}
}

func TestModelRunPinningAcrossEdits(t *testing.T) {
	dir := t.TempDir()
	db := testDB(t, dir)
	ms := openModelStore(db)
	s := &Service{
		cfg:    Config{StateDir: dir, RunTokenReserve: 1000, Concurrent: 1},
		state:  &stateFile{dir: dir, db: db, data: diskState{Items: map[string]*record{}, Days: map[string]budget{}}},
		models: ms,
	}
	firstChoice := []ModelEntry{{"minimax", "MiniMax-M4"}}
	secondChoice := []ModelEntry{{"openai-codex", "gpt-6.2-sol"}}
	if _, _, _, err := ms.put("engineer", firstChoice, 0); err != nil {
		t.Fatal(err)
	}
	rec := s.record("octo-org/example", 1)
	if err := s.start(context.Background(), card{repo: "octo-org/example"}, rec, "engineer", "d1", "main", "p1", nil, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rec.Active.Models, firstChoice) {
		t.Fatalf("active run did not pin firstChoice: %v", rec.Active.Models)
	}
	// Owner changes models while run is active.
	if _, _, _, err := ms.put("engineer", secondChoice, 1); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rec.Active.Models, firstChoice) {
		t.Fatalf("active run changed models after owner edit: %v", rec.Active.Models)
	}
	// Next run gets the new list.
	rec2 := s.record("octo-org/example", 2)
	if err := s.start(context.Background(), card{repo: "octo-org/example"}, rec2, "engineer", "d2", "main", "p2", nil, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rec2.Active.Models, secondChoice) {
		t.Fatalf("next run did not pick secondChoice: %v", rec2.Active.Models)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func newModelsTestService(t *testing.T, rt roundTripFunc) (*Service, string, string) {
	t.Helper()
	fx := newFixture(t)
	s := fx.s
	s.runner = runner{client: &http.Client{Transport: rt, Timeout: 5 * time.Second}}
	token := "test-session-token"
	s.auth.mu.Lock()
	s.auth.sessions[token] = utcNow().Add(time.Hour)
	s.auth.mu.Unlock()
	return s, s.auth.origin, token
}

func TestModelsHTTPAPI(t *testing.T) {
	var mu sync.Mutex
	refreshCalls := 0
	testStatus := http.StatusOK
	future := utcNow().Add(2 * time.Hour).Unix()
	s, origin, token := newModelsTestService(t, func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/models":
			body := `{"fetched_at":"2026-12-30T18:00:00Z","cached":true,"providers":[{"provider":"zai","label":"Z.AI","ok":true,"error_kind":"","fetched_at":"2026-12-30T18:00:00Z","models":[{"id":"glm-5.4","name":"GLM 5.4"}]},{"provider":"kilo","label":"Kilo","ok":false,"error_kind":"login","fetched_at":"2026-12-30T18:00:00Z","models":[]}]}`
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		case "/models/refresh":
			refreshCalls++
			body := `{"fetched_at":"2026-12-30T18:01:00Z","cached":false,"providers":[{"provider":"zai","label":"Z.AI","ok":true,"error_kind":"","fetched_at":"2026-12-30T18:01:00Z","models":[{"id":"glm-5.5","name":"GLM 5.5"}]}]}`
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		case "/models/test":
			if testStatus != http.StatusOK {
				return &http.Response{StatusCode: testStatus, Body: io.NopCloser(strings.NewReader(`{"error_kind":"busy"}`))}, nil
			}
			out, _ := json.Marshal(map[string]any{
				"role":      "reviewer",
				"tested_at": "2026-12-30T18:02:00Z",
				"all_ok":    false,
				"results": []map[string]any{
					{"provider": "zai", "model": "glm-5.4", "status": "ok", "latency_ms": 420},
					{"provider": "kilo", "model": "qwen/qwen3.8-flash", "status": "quota", "latency_ms": 300, "retry_at": future},
				},
			})
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(out))}, nil
		}
		return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	})
	handler := s.Handler()
	do := func(method, path string, body any, withAuth, withOrigin bool) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Host = strings.TrimPrefix(origin, "https://")
		if method != "GET" {
			req.Header.Set("Content-Type", "application/json")
			if withOrigin {
				req.Header.Set("Origin", origin)
			}
		}
		if withAuth {
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// Unauthenticated and bad Origin rejected.
	if rec := do("GET", "/api/v1/models", nil, false, false); rec.Code != 401 {
		t.Fatalf("expected 401 without session, got %d", rec.Code)
	}
	if rec := do("PUT", "/api/v1/models/reviewer", map[string]any{"version": 0, "models": []ModelEntry{{"zai", "glm-5.5"}}}, true, false); rec.Code != 403 {
		t.Fatalf("expected 403 without Origin, got %d", rec.Code)
	}

	// GET returns roles and catalog with pt-BR error for failed provider.
	rec := do("GET", "/api/v1/models", nil, true, false)
	if rec.Code != 200 {
		t.Fatalf("GET /models: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Login necessário") {
		t.Fatalf("expected pt-BR catalog error message, got %s", rec.Body.String())
	}

	// PUT enforces policy (reviewer independence + Kilo allowlist) and optimistic version.
	if rec := do("PUT", "/api/v1/models/reviewer", map[string]any{"version": 0, "models": []ModelEntry{{"openai-codex", "gpt-6.2-sol"}}}, true, true); rec.Code != 400 || !strings.Contains(rec.Body.String(), "independente") {
		t.Fatalf("expected 400 independence error, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := do("PUT", "/api/v1/models/reviewer", map[string]any{"version": 0, "models": []ModelEntry{{"kilo", "openai/gpt-5"}}}, true, true); rec.Code != 400 || !strings.Contains(rec.Body.String(), "xiaomi") {
		t.Fatalf("expected 400 Kilo allowlist error, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := do("PUT", "/api/v1/models/reviewer", map[string]any{"models": []ModelEntry{{"zai", "glm-5.5"}}}, true, true); rec.Code != 400 {
		t.Fatalf("expected 400 when version omitted, got %d", rec.Code)
	}
	if rec := do("PUT", "/api/v1/models/reviewer", map[string]any{"version": 0, "models": []ModelEntry{{"zai", "glm-5.5"}}}, true, true); rec.Code != 200 {
		t.Fatalf("expected 200 on valid PUT, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := do("PUT", "/api/v1/models/reviewer", map[string]any{"version": 0, "models": []ModelEntry{{"zai", "glm-5.4"}}}, true, true); rec.Code != 409 {
		t.Fatalf("expected 409 on stale version, got %d", rec.Code)
	}

	// DELETE restores default.
	if rec := do("DELETE", "/api/v1/models/reviewer", map[string]any{"version": 0}, true, true); rec.Code != 409 {
		t.Fatalf("expected 409 on stale DELETE version, got %d", rec.Code)
	}
	if rec := do("DELETE", "/api/v1/models/reviewer", map[string]any{"version": 1}, true, true); rec.Code != 200 {
		t.Fatalf("expected 200 on DELETE, got %d %s", rec.Code, rec.Body.String())
	}
	if s.models.pinnedForRun("reviewer") != nil {
		t.Fatalf("expected reviewer restored to default")
	}

	// Refresh works once, then rate-limits.
	if rec := do("POST", "/api/v1/models/refresh", map[string]any{}, true, true); rec.Code != 200 || refreshCalls != 1 {
		t.Fatalf("expected 200 on refresh, got %d (calls=%d)", rec.Code, refreshCalls)
	}
	if rec := do("POST", "/api/v1/models/refresh", map[string]any{}, true, true); rec.Code != 429 {
		t.Fatalf("expected 429 on rapid refresh, got %d", rec.Code)
	}

	// Test returns structured pt-BR labels and retry_at.
	testReq := map[string]any{"models": []ModelEntry{{"zai", "glm-5.4"}, {"kilo", "qwen/qwen3.8-flash"}}}
	rec = do("POST", "/api/v1/models/reviewer/test", testReq, true, true)
	if rec.Code != 200 {
		t.Fatalf("expected 200 on test, got %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "respondeu") || !strings.Contains(rec.Body.String(), "cota esgotada") {
		t.Fatalf("expected pt-BR test labels, got %s", rec.Body.String())
	}
	// Rapid repeat rate-limited.
	if rec := do("POST", "/api/v1/models/reviewer/test", testReq, true, true); rec.Code != 429 {
		t.Fatalf("expected 429 on rapid test, got %d", rec.Code)
	}
	// Active run occupying the single slot refuses tests with 409.
	s.record("octo-org/example", 77).Active = &execution{ID: "run1", Role: "engineer", Phase: "running"}
	if rec := do("POST", "/api/v1/models/reviewer/test", testReq, true, true); rec.Code != 409 || !strings.Contains(rec.Body.String(), "única vaga") {
		t.Fatalf("expected 409 slot busy, got %d %s", rec.Code, rec.Body.String())
	}
}
