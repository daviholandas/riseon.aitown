package sandbox

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

func TestGitHubToolAsksForItsOwnRun(t *testing.T) {
	f := newFakeBroker(t, fakeOptions{})
	var got struct {
		Run  string         `json:"run"`
		Args map[string]any `json:"args"`
	}
	sock := fakeDigestGateway(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		if got.Args["action"] == "issue" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found in the repository of this task"}`))
			return
		}
		_, _ = w.Write([]byte(`{"issues":[]}`))
	})
	open := func(run string, role agentrt.Role, socket string) *box {
		sb, err := New(Options{BrokerSocket: f.sock, Profiles: testProfiles(), GitHubSocket: socket}).Open(
			context.Background(), agentrt.SandboxRequest{RunID: run, Role: role, TTLSeconds: 300})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sb.Close(context.Background()) })
		return sb.(*box)
	}
	b := open("github-run", agentrt.Reviewer, sock)
	if !contains(toolNames(b), "github_read") {
		t.Fatal("the reviewer lacks github_read")
	}
	// The run comes from the runtime: an argument cannot replace it.
	if res := call(t, b, "github_read", `{"action":"issues","run":"other-run"}`); res.IsError || res.Text != `{"issues":[]}` || got.Run != "github-run" || got.Args["run"] != "other-run" {
		t.Fatalf("answer %+v, asked %+v", res, got)
	}
	if res := call(t, b, "github_read", `{"action":"issue","number":1}`); !res.IsError || res.Text != "not found in the repository of this task" {
		t.Fatalf("refusal: %+v", res)
	}
	for _, other := range []*box{open("github-hk", agentrt.Housekeeper, sock), open("github-off", agentrt.Engineer, "")} {
		if contains(toolNames(other), "github_read") {
			t.Errorf("%s has github_read", other.taskID)
		}
		if res := call(t, other, "github_read", `{"action":"issues"}`); !res.IsError || !strings.Contains(res.Text, "no such tool") {
			t.Errorf("%s: %+v", other.taskID, res)
		}
	}
}
