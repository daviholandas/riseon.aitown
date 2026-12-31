package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"time"
)

type runner struct{ client *http.Client }
type runRequest struct {
	Role       string       `json:"role"`
	ID         string       `json:"id"`
	Prompt     string       `json:"prompt"`
	Models     []ModelEntry `json:"models,omitempty"`
	TokenLimit int64        `json:"token_limit,omitempty"`
}
type result struct {
	State       string `json:"state"`
	Provider    string `json:"provider"`
	Model       string `json:"model"`
	Input       int64  `json:"input_tokens"`
	FreshInput  int64  `json:"fresh_input_tokens,omitempty"`
	CachedInput int64  `json:"cached_input_tokens,omitempty"`
	Output      int64  `json:"output_tokens"`
	UsageKnown  bool   `json:"usage_known"`
	Summary     string `json:"summary"`
	// Exit is the launcher's exit code: 0 completed; 1, 2 and 130 come from
	// Hermes; 3 asked for human input; 4 the launcher refused or its
	// infrastructure failed.
	Exit        int    `json:"exit_code"`
	FailureKind string `json:"failure_kind,omitempty"`
	RetryAt     int64  `json:"retry_at,omitempty"`
	StopReason  string `json:"stop_reason,omitempty"`
}

func unixRunner(socket string) runner {
	return runner{&http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

var errRunnerMissing = errors.New("runner receipt unavailable")

func (r runner) call(ctx context.Context, method, id string, body *runRequest) (result, error) {
	var output result
	var b []byte
	suffix := "/runs/" + id
	if body != nil {
		b, _ = json.Marshal(body)
		suffix = "/runs"
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://runner"+suffix, bytes.NewReader(b))
	if err != nil {
		return output, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		return output, errors.New("runner unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return output, errRunnerMissing
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		return output, errors.New("runner rejected request")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (384<<10)+1))
	if err != nil || len(data) > 384<<10 || json.Unmarshal(data, &output) != nil {
		return result{}, errors.New("invalid runner receipt")
	}
	switch output.State {
	case "queued", "running", "succeeded", "failed", "stopped":
	default:
		return result{}, errors.New("unknown runner state")
	}
	if output.Input < 0 || output.FreshInput < 0 || output.CachedInput < 0 || output.Output < 0 ||
		output.Input > 1e12 || output.FreshInput > 1e12 || output.CachedInput > 1e12 || output.Output > 1e12 {
		return result{}, errors.New("invalid runner token counts")
	}
	return output, nil
}

func (r runner) trace(ctx context.Context, id string) (runnerTracePayload, error) {
	var out runnerTracePayload
	tctx, cancel := context.WithTimeout(ctx, traceFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodGet, "http://runner/runs/"+id+"/trace", nil)
	if err != nil {
		return out, err
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return out, errors.New("runner trace unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return out, errRunnerMissing
	}
	if resp.StatusCode != http.StatusOK {
		return out, errors.New("runner trace rejected")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, traceMaxRunBytes+1))
	if err != nil || len(data) > traceMaxRunBytes || json.Unmarshal(data, &out) != nil {
		return runnerTracePayload{}, errors.New("invalid runner trace")
	}
	return out, nil
}
