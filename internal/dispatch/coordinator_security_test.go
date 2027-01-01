package dispatch

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCompromisedCoordinatorCannotMutateProtectedOperations(t *testing.T) {
	for _, name := range []string{"approve", "ready", "in-progress", "review", "pull-request", "staging", "done", "skip-stage", "publish", "close", "limits", "models", "projects"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.f.labelStage("backlog", testOwner)
			h := coordinatorTestHandler(t, f.s)
			before := append([]label(nil), f.f.i.Labels...)
			for _, action := range []string{name, "move_" + name} {
				out := coordinatorAction(t, h, coordinatorRequest{ID: "forbidden-" + action, Action: action, Repo: testRepo, Number: 12})
				if out.Status != "refused" {
					t.Fatalf("%s: %+v", action, out)
				}
			}
			if fmt.Sprint(before) != fmt.Sprint(f.f.i.Labels) {
				t.Fatalf("labels changed: %v", f.f.i.Labels)
			}
			path := map[string]string{"approve": "/api/v1/items/" + testRepo + "/12/move", "ready": "/api/v1/items/" + testRepo + "/12/move", "in-progress": "/api/v1/items/" + testRepo + "/12/move", "review": "/api/v1/items/" + testRepo + "/12/move", "pull-request": "/api/v1/items/" + testRepo + "/12/move", "staging": "/api/v1/items/" + testRepo + "/12/move", "done": "/api/v1/items/" + testRepo + "/12/move", "skip-stage": "/api/v1/items/" + testRepo + "/12/move", "publish": "/api/v1/items/" + testRepo + "/12/publish", "close": "/api/v1/items/" + testRepo + "/12/close", "limits": "/api/v1/settings", "models": "/api/v1/models/lead", "projects": "/api/v1/projects"}[name]
			method := "POST"
			if name == "models" {
				method = "PUT"
			}
			w := coordinatorCall(t, h, method, path, map[string]any{"to": name})
			if w.Code != 404 {
				t.Fatalf("dashboard operation reachable: %d", w.Code)
			}
		})
	}
}

func TestCompromisedCoordinatorCannotReadPrivateData(t *testing.T) {
	for name, path := range map[string]string{
		"login": "/run/agents/claude/.credentials.json", "key": "/run/aitown-telegram/caller-key", "log": "/api/v1/items/" + testRepo + "/12/runs/run-id", "unconnected project body": "/v1/items/other-org/other-repo/12",
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			h := coordinatorTestHandler(t, f.s)
			w := coordinatorCall(t, h, "GET", path, nil)
			if w.Code != 404 {
				t.Fatalf("private route reachable: %d %s", w.Code, w.Body)
			}
		})
	}
}

func TestCoordinatorRedactsSecretsInConnectedItem(t *testing.T) {
	f := newFixture(t)
	secret := "ghp_" + strings.Repeat("x", 30)
	hexKey := strings.Repeat("1", 64)
	f.f.i.Body = "Test values: " + secret + " and " + hexKey
	h := coordinatorTestHandler(t, f.s)
	w := coordinatorCall(t, h, "GET", "/v1/items/"+testRepo+"/12", nil)
	if w.Code != 200 || strings.Contains(w.Body.String(), secret) || strings.Contains(w.Body.String(), hexKey) || !strings.Contains(w.Body.String(), "[REDACTED]") {
		t.Fatalf("item response did not redact the secret: %d %s", w.Code, w.Body)
	}
}

func TestCompromisedCoordinatorCannotWriteAsOwner(t *testing.T) {
	f := newFixture(t)
	h := coordinatorTestHandler(t, f.s)
	for _, field := range []string{"from", "author", "owner"} {
		raw, _ := json.Marshal(map[string]any{"id": "forged-" + field, "action": "message", "repo": testRepo, "number": 12, "part": "engineer", "text": "do this", field: "owner"})
		r := httptest.NewRequest("POST", "/v1/actions", strings.NewReader(string(raw)))
		r.Header.Set("Authorization", "Bearer "+coordinatorTestKey)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("forged %s: %d", field, w.Code)
		}
	}
	if rec := f.s.state.data.Items[key(testRepo, 12)]; rec != nil && len(rec.Messages) != 0 {
		t.Fatalf("owner message recorded: %+v", rec.Messages)
	}
}

func TestCoordinatorDoesNotPersistKeyAsRequestIDOrAction(t *testing.T) {
	f := newFixture(t)
	h := coordinatorTestHandler(t, f.s)
	out := coordinatorAction(t, h, coordinatorRequest{ID: coordinatorTestKey, Action: coordinatorTestKey, Repo: testRepo, Number: 12})
	if out.Status != "refused" {
		t.Fatal(out)
	}
	raw, err := json.Marshal(f.s.state.data)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), coordinatorTestKey) {
		t.Fatal("key was persisted")
	}
}
