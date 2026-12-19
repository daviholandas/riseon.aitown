package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// protectFixture points the command at a fake API whose repository is administrable but has no protection, so a
// verification run fails deterministically, and isolates it from the real checkout, environment and git origin.
func protectFixture(t *testing.T) (cmdOut *bytes.Buffer, hits *[]string) {
	t.Helper()
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		switch {
		case r.Header.Get("Authorization") != "Bearer adm-token":
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/repos/o/r":
			_, _ = w.Write([]byte(`{"default_branch":"main","owner":{"type":"User","login":"op"},"permissions":{"admin":true,"push":true}}`))
		case r.URL.Path == "/user":
			_, _ = w.Write([]byte(`{"login":"op"}`))
		case strings.HasPrefix(r.URL.Path, "/repos/o/r/rules/branches/"):
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		}
	}))
	t.Cleanup(srv.Close)

	oldBase, oldOrigin, oldDir, oldJSON := housekeeperProtectAPIBase, housekeeperProtectOrigin, flagRepoDir, flagJSON
	housekeeperProtectAPIBase = srv.URL
	housekeeperProtectOrigin = func(context.Context, string) (string, error) { return "git@github.com:o/r.git", nil }
	flagRepoDir, flagJSON = t.TempDir(), true
	t.Cleanup(func() {
		housekeeperProtectAPIBase, housekeeperProtectOrigin, flagRepoDir, flagJSON = oldBase, oldOrigin, oldDir, oldJSON
	})
	t.Setenv("GITHUB_TOKEN", "")
	return &bytes.Buffer{}, &seen
}

func runProtect(t *testing.T, out *bytes.Buffer, stdin string, args ...string) error {
	t.Helper()
	cmd := housekeeperProtectCommand()
	cmd.SilenceUsage = true
	cmd.SetOut(out)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetArgs(args)
	return cmd.Execute()
}

func TestHousekeeperProtectFailedVerificationExitsNonZeroWithJSONReport(t *testing.T) {
	out, hits := protectFixture(t)
	err := runProtect(t, out, "adm-token\n", "--verify-only", "--admin-token-stdin")
	if err == nil {
		t.Fatal("a failed verification must return an error (non-zero exit)")
	}
	var rep struct {
		Status string `json:"status"`
		Repo   string `json:"repo"`
		Mode   string `json:"mode"`
		Steps  []struct {
			ID, Status string
		} `json:"steps"`
	}
	if jerr := json.Unmarshal(out.Bytes(), &rep); jerr != nil {
		t.Fatalf("output is not JSON: %v\n%s", jerr, out)
	}
	if rep.Status != "failed" || rep.Repo != "o/r" || rep.Mode != "verify-only" || len(rep.Steps) < 5 {
		t.Fatalf("report: %+v", rep)
	}
	if strings.Contains(out.String(), "adm-token") || strings.Contains(err.Error(), "adm-token") {
		t.Fatal("the token must never be printed")
	}
	for _, h := range *hits {
		if !strings.HasPrefix(h, "GET ") {
			t.Fatalf("--verify-only sent a write: %s", h)
		}
	}
}

func TestHousekeeperProtectRefusesBadInputBeforeAnyRequest(t *testing.T) {
	out, hits := protectFixture(t)
	if err := runProtect(t, out, "", "--admin-token-stdin", "--runner-token-stdin"); err == nil {
		t.Error("both secrets on stdin must be refused")
	}
	housekeeperProtectOrigin = func(context.Context, string) (string, error) { return "https://gitlab.example/o/r.git", nil }
	if err := runProtect(t, out, "adm-token\n", "--admin-token-stdin"); err == nil || !strings.Contains(err.Error(), "GitHub only") {
		t.Errorf("a non-GitHub origin must be refused clearly, got %v", err)
	}
	if err := runProtect(t, out, "", "--forge-repo", "o/r"); err == nil || !strings.Contains(err.Error(), "administrator token") {
		t.Errorf("without a token source (no TTY, no GITHUB_TOKEN) the command must say how to pass one, got %v", err)
	}
	if err := runProtect(t, out, "two words\n", "--forge-repo", "o/r", "--admin-token-stdin"); err == nil {
		t.Error("a multi-word token must be refused")
	}
	if err := runProtect(t, out, "adm-token\n", "--forge-repo", "o/r", "--admin-token-stdin", "--require-reviews", "9"); err == nil || !strings.Contains(err.Error(), "between 0 and 6") {
		t.Errorf("an out-of-range --require-reviews must be refused, got %v", err)
	}
	if len(*hits) != 0 {
		t.Fatalf("requests were sent: %v", *hits)
	}
	if out.Len() != 0 {
		t.Fatalf("nothing should be printed on a refusal: %q", out)
	}
}

func TestHousekeeperProtectTakesTheAdminTokenFromTheEnvironment(t *testing.T) {
	out, _ := protectFixture(t)
	t.Setenv("GITHUB_TOKEN", "adm-token")
	err := runProtect(t, out, "", "--verify-only")
	if err == nil || !strings.Contains(out.String(), `"status": "failed"`) {
		t.Fatalf("expected a failed verification report, err=%v out=%s", err, out)
	}
}
