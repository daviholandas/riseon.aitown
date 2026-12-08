package repoharden

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHardenForgejoAndGitHub(t *testing.T) {
	var seenAuth string
	var seenPath string
	var body map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		seenPath = r.Method + " " + r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	res, err := Harden(context.Background(), Options{
		Provider:       "forgejo",
		BaseURL:        srv.URL,
		Token:          "fj-tok",
		Owner:          "example-org",
		Repo:           "sample-app",
		Branch:         "main",
		RequiredChecks: []string{"ci/verify"},
	})
	if err != nil {
		t.Fatalf("Forgejo Harden failed: %v", err)
	}
	if res.Status != "protected" || seenAuth != "token fj-tok" || seenPath != "POST /api/v1/repos/example-org/sample-app/branch_protections" {
		t.Fatalf("unexpected Forgejo harden result: %+v auth=%q path=%q", res, seenAuth, seenPath)
	}

	resGH, err := Harden(context.Background(), Options{
		Provider:       "github",
		BaseURL:        srv.URL,
		Token:          "gh-tok",
		Owner:          "example-org",
		Repo:           "sample-app",
		Branch:         "main",
		RequiredChecks: []string{"validate"},
	})
	if err != nil {
		t.Fatalf("GitHub Harden failed: %v", err)
	}
	if resGH.Status != "protected" || seenAuth != "Bearer gh-tok" || seenPath != "PUT /repos/example-org/sample-app/branches/main/protection" {
		t.Fatalf("unexpected GitHub harden result: %+v auth=%q path=%q", resGH, seenAuth, seenPath)
	}
}
