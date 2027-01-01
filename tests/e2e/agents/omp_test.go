package agents

import (
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/connector/omp"
)

// This exercises the actual program with the gateway confined to the container's loopback.
func TestOMPGateway(t *testing.T) {
	cli := agentCLI{name: agentrt.OMP, connector: omp.New, program: []string{"omp"}, process: "omp acp"}
	for _, tc := range []struct{ model, path string }{
		{"zai/glm-5.4", "/zai/api/anthropic/v1/messages"},
		{"minimax/MiniMax-M4", "/minimax/anthropic/v1/messages"},
		{"kilo/xiaomi/mimo-v2.6-pro", "/kilocode/chat/completions"},
	} {
		t.Run(strings.Split(tc.model, "/")[0], func(t *testing.T) {
			b := newBench(t, cli, setup{model: tc.model, script: script{Steps: []step{{Tool: "sandbox_read_file", Args: map[string]any{"path": "file.txt"}}, {Text: "finished"}}}})
			b.sandbox.container.write(workspace+"/file.txt", "sandbox content")
			ctx := testContext(t)
			session := b.open(ctx, "Read the file.")
			outcome, err := session.Wait(ctx)
			if err != nil || !strings.Contains(outcome.Text, "finished") {
				t.Fatalf("outcome = %+v, %v; events: %s", outcome, err, b.transcript())
			}
			calls, _ := b.sandbox.seen()
			if len(calls) != 1 || !strings.Contains(calls[0], "sandbox_read_file") {
				t.Errorf("sandbox calls = %v", calls)
			}
			var found bool
			for _, r := range b.requests() {
				if r.Method == "POST" && r.URL == tc.path {
					found = true
				}
			}
			if !found {
				t.Errorf("no request to %s: %+v", tc.path, b.requests())
			}
		})
	}
}
