package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/factory/schemas"
	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// github_read reads the repository of the run (docs/v2/agent-github.md). The runtime has no network and no GitHub
// credential: it gives the arguments and the id of the run to the dispatcher, which knows the repository of that run
// and checks everything else.
const (
	githubTimeout          = 30 * time.Second // the dispatcher gives up at 25 s
	githubMaxResponseBytes = 2 << 20
)

// githubTool is the file that Hermes reads too, so every agent sees the same tool.
var githubTool = func() agentrt.Tool {
	var file struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	}
	data, err := schemas.FS.ReadFile("github-read.tool.json")
	if err == nil {
		err = json.Unmarshal(data, &file)
	}
	if err != nil {
		panic("github-read.tool.json: " + err.Error())
	}
	return agentrt.Tool{Name: file.Name, Description: file.Description, InputSchema: file.Parameters}
}()

func (t *toolset) readGitHub(ctx context.Context, callID string, raw json.RawMessage) agentrt.ToolResult {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	callCtx, lc, done := t.startLookup(ctx, callID, githubTimeout)
	defer done()
	status, body, err := t.box.sb.postGitHub(callCtx, t.box.taskID, raw)
	if err != nil {
		if ctx.Err() != nil || lc.stopped.Load() {
			return cancelledResult()
		}
		return errResult("could not read GitHub now; wait briefly and try again.")
	}
	if status != http.StatusOK {
		var answer struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &answer) != nil || strings.TrimSpace(answer.Error) == "" {
			answer.Error = fmt.Sprintf("the read failed (HTTP %d); try again later.", status)
		}
		return errResult(answer.Error)
	}
	return okResult(string(body))
}

func (s *Sandboxes) postGitHub(ctx context.Context, runID string, args json.RawMessage) (int, []byte, error) {
	payload, err := json.Marshal(map[string]any{"run": runID, "args": args})
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://dispatcher/v1/github", bytes.NewReader(payload))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.githubHTTP.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, githubMaxResponseBytes+1))
	if err == nil && len(data) > githubMaxResponseBytes {
		err = errors.New("the answer of the dispatcher is too large")
	}
	return resp.StatusCode, data, err
}
