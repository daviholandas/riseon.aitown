package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"example.com/agent-cli-proof/internal/fake"
)

// controlCmd proves the two things the factory needs from a CLI while it
// works: a message reaches the model of a running turn, and the turn can be
// cancelled without leaving a command running in the sandbox.
//
// The message is only proved when a request that reaches the fake provider
// AFTER the message was sent carries the text of the message. The number of
// model calls before that request is recorded.
func controlCmd(ctx context.Context, args []string) error {
	names := positional(args)
	if len(names) == 0 {
		names = []string{"claude", "codex", "omp"}
	}
	prefix := flagValue(args, "-prefix", defaultPrefix)
	only := flagValue(args, "-case", "")
	for _, name := range names {
		def, ok := cliDefs[name]
		if !ok {
			return fmt.Errorf("unknown cli %q", name)
		}
		cases := []string{"message", "cancel"}
		for _, c := range cases {
			if only != "" && only != c {
				continue
			}
			if err := controlOne(ctx, prefix, def, c); err != nil {
				fmt.Fprintln(os.Stderr, name, c, "control failed:", err)
			}
		}
	}
	return nil
}

// messageText is what the factory sends while the turn is running. It is
// unique per run, so a request that carries it can only come from this run.
func messageText(runID string) string {
	return "FACTORY-MESSAGE-" + runID
}

func controlOne(ctx context.Context, prefix string, def cliDef, name string) error {
	h, err := newHarness(ctx, prefix)
	if err != nil {
		return err
	}
	defer h.close(ctx)
	if err := h.sb.write(ctx, "/work/README.md", "# sample project\n"); err != nil {
		return err
	}

	debug := ""
	runID := fmt.Sprintf("%s-%d", def.Name, time.Now().UnixNano())
	text := messageText(runID)

	var sc fake.Scenario
	switch name {
	case "message":
		// The model works through several tool calls. One of them runs long
		// enough for the message to be sent while it is running, so the
		// message can only reach the model in a later request.
		sc = fake.Scenario{Name: "message", Steps: []fake.Step{
			{Text: "reading the project", Tool: "sandbox_read_file", Args: map[string]any{"path": "README.md"}},
			{Text: "running a long command", Tool: "sandbox_run_command", Args: map[string]any{"command": "sleep 12; echo done"}},
			{Text: "listing the project", Tool: "sandbox_list_dir", Args: map[string]any{"path": "."}},
			{Text: `{"delivered": true, "note": "the message arrived"}`},
		}}
	case "cancel":
		// The model starts a long command. The factory cancels the turn while
		// the command runs.
		sc = fake.Scenario{Name: "cancel", Steps: []fake.Step{
			{Text: "starting a long command", Tool: "sandbox_run_command", Args: map[string]any{"command": "sleep 120; echo never"}},
			{Text: `{"delivered": true, "note": "should not arrive"}`},
		}}
	}
	if err := h.setScenario(ctx, sc); err != nil {
		return err
	}

	c, err := h.startCLI(ctx, def, modeSafe)
	if err != nil {
		return err
	}
	defer h.stopContainer(ctx, c)
	agent := def.New(c, h, modeSafe)
	startErr := agent.Start(ctx, promptText)
	if startErr != nil {
		emitReport(report{
			Check: "control", CLI: def.Name, Version: def.Version, OK: false,
			Detail: map[string]any{"case": name, "start_error": startErr.Error()},
		})
		return nil
	}

	// The model must be busy: the message is sent while a tool call of the
	// sandbox is running, so the CLI is inside a turn and not at the first
	// request.
	requestsBefore := waitForRequests(ctx, h, 1, 90*time.Second)

	if name == "cancel" {
		// Cancel while the command of the sandbox is still running.
		waitForRunningCall(ctx, h, 60*time.Second)
		cancelErr := agent.Cancel(ctx)
		// The CLI may abort the MCP call; when it does not, the driver kills
		// the command group of the sandbox itself.
		time.Sleep(3 * time.Second)
		h.tools.cancelAll("turn cancelled by the driver")
		time.Sleep(2 * time.Second)
		ended := false
		if w, ok := agent.(waitable); ok {
			select {
			case <-w.Done():
				ended = true
			case <-time.After(120 * time.Second):
			}
		}
		res := agent.Result()
		running := h.sb.sandboxCommandsRunning()
		calls := h.tools.snapshot()
		state, _ := h.state(ctx)
		emitReport(report{
			Check: "control", CLI: def.Name, Version: def.Version,
			OK: cancelErr == nil && len(running) == 0,
			Detail: map[string]any{
				"case":                         "cancel",
				"cancel_accepted":              cancelErr == nil,
				"run_ended":                    ended,
				"turn_ended":                   res.StopReason != "",
				"stop_reason":                  res.StopReason,
				"commands_still_running":       strings.Join(running, ", "),
				"commands_still_running_count": len(running),
				"tool_calls":                   len(calls),
				"tool_call_status":             toolCallStatus(calls),
				"model_requests":               state.Requests,
				"delivered":                    res.Delivered,
			},
			Events: h.rec.snapshotEvents(),
		})
		return nil
	}

	// Send the message while the long command of the sandbox is running, and
	// count the requests of the provider at the very moment of the send.
	running := waitForRunningCall(ctx, h, 60*time.Second)
	requestsBefore = currentRequests(ctx, h)
	sendErr := agent.Send(ctx, text)
	sendAt := time.Now()
	debug = fmt.Sprintf("running_call_seen=%v requests_at_send=%d", running, requestsBefore)

	// Wait for the turn to end.
	ended := false
	if w, ok := agent.(waitable); ok {
		select {
		case <-w.Done():
			ended = true
		case <-time.After(180 * time.Second):
		}
	}

	res := agent.Result()
	state, _ := h.state(ctx)

	// The message is proved by a request that reached the fake provider after
	// the message was sent, that carries its text, and that came before the
	// turn of the CLI ended.
	arrived, afterCalls, requestIndex, requestAt := messageArrived(state, text, requestsBefore)
	turnEnd := firstTurnEnd(h.rec.snapshotEvents())
	beforeTurnEnd := turnEnd.IsZero() || (requestAt.Before(turnEnd))
	arrived = arrived && beforeTurnEnd
	emitReport(report{
		Check: "control", CLI: def.Name, Version: def.Version,
		OK: sendErr == nil && arrived && ended,
		Detail: map[string]any{
			"case":                      "message",
			"message_sent":              sendErr == nil,
			"message_arrived":           arrived,
			"message_text":              text,
			"arrived_after_model_calls": afterCalls,
			"arrived_in_request":        requestIndex,
			"model_requests_at_send":    requestsBefore,
			"request_bodies":            requestBodies(state, text),
			"request_inputs":            requestInputs(state),
			"tool_calls":                toolCallStatus(h.tools.snapshot()),
			"tool_call_names":           toolCallNames(h.tools.snapshot()),
			"debug":                     debug,
			"steer_answer":              steerAnswer(agent),
			"arrived_before_turn_end":   beforeTurnEnd,
			"turn_end_at":               turnEnd.UTC().Format(time.RFC3339Nano),
			"model_requests_total":      state.Requests,
			"sent_at":                   sendAt.UTC().Format(time.RFC3339Nano),
			"run_ended":                 ended,
			"turn_ended":                res.StopReason != "",
			"stop_reason":               res.StopReason,
			"delivered":                 res.Delivered,
			"delivery_contract":         "the message must reach the model of the running turn, not the queue of the next one",
		},
		Events: h.rec.snapshotEvents(),
	})
	return nil
}

// steerAnswer is what the CLI answered to the message of the factory.
func steerAnswer(a Agent) string {
	if v, ok := a.(interface{ promptResult() string }); ok {
		return v.promptResult()
	}
	return ""
}

// toolCallNames lists the tools the run called.
func toolCallNames(calls []toolCall) string {
	var names []string
	for _, c := range calls {
		names = append(names, c.Name)
	}
	return strings.Join(names, ",")
}

// requestInputs summarizes the items the provider received in each request.
func requestInputs(state fake.State) []string {
	var out []string
	for _, req := range state.Reqs {
		if !req.Model {
			continue
		}
		out = append(out, fmt.Sprintf("%d %s %s", req.Index, req.Path, inputKinds(req.Body)))
	}
	return out
}

// inputKinds lists the kinds of the items of a request body.
func inputKinds(body string) string {
	var req struct {
		Input []struct {
			Type string `json:"type"`
			Role string `json:"role"`
		} `json:"input"`
		Messages []struct {
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
			} `json:"content"`
		} `json:"messages"`
	}
	var kinds []string
	if json.Unmarshal([]byte(body), &req) != nil {
		return "unparsed"
	}
	for _, it := range req.Input {
		if it.Role != "" {
			kinds = append(kinds, it.Type+"/"+it.Role)
			continue
		}
		kinds = append(kinds, it.Type)
	}
	for _, m := range req.Messages {
		for _, b := range m.Content {
			kinds = append(kinds, m.Role+"/"+b.Type)
		}
	}
	return strings.Join(kinds, ",")
}

// eventSummary lists the events of a run with their tool.
func eventSummary(events []Event) []string {
	var out []string
	for _, ev := range events {
		if ev.Kind != EvToolCall && ev.Kind != EvToolResult && ev.Kind != EvPermission {
			continue
		}
		out = append(out, fmt.Sprintf("%s %s %s", ev.Kind, ev.Tool, truncate(ev.Text, 90)))
	}
	return out
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// rawRequest returns the body of one request of the provider.
func rawRequest(state fake.State, index int) string {
	for _, req := range state.Reqs {
		if req.Index == index {
			return req.Body
		}
	}
	return ""
}

// requestBodies summarizes the requests of the fake provider: the path and
// whether the body carries the text of the message.
func requestBodies(state fake.State, text string) []string {
	var out []string
	for _, req := range state.Reqs {
		out = append(out, fmt.Sprintf("%d %s model=%v carries_message=%v bytes=%d",
			req.Index, req.Path, req.Model, strings.Contains(req.Body, text), len(req.Body)))
	}
	return out
}

// messageArrived looks for a request of the fake provider that carries the
// text of the message and that came after the request that was in flight when
// the message was sent.
func messageArrived(state fake.State, text string, requestsBefore int) (bool, int, int, time.Time) {
	modelCalls := 0
	for _, req := range state.Reqs {
		if !req.Model {
			continue
		}
		modelCalls++
		if modelCalls <= requestsBefore {
			continue
		}
		if strings.Contains(req.Body, text) {
			return true, modelCalls - requestsBefore, req.Index, req.At
		}
	}
	return false, 0, 0, time.Time{}
}

// firstTurnEnd is the moment the CLI ended its first turn.
func firstTurnEnd(events []Event) time.Time {
	for _, ev := range events {
		if ev.Kind == EvTurnEnd {
			return ev.At
		}
	}
	return time.Time{}
}

// toolCallStatus summarizes the state of the tool calls of a run.
func toolCallStatus(calls []toolCall) string {
	var parts []string
	for _, c := range calls {
		parts = append(parts, c.Name+"="+c.Status)
	}
	return strings.Join(parts, ",")
}

// waitForRunningCall waits until a tool call of the sandbox is running.
func waitForRunningCall(ctx context.Context, h *harness, limit time.Duration) bool {
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if len(h.tools.runningCalls()) > 0 {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

// currentRequests is the number of requests the fake provider answered so far.
func currentRequests(ctx context.Context, h *harness) int {
	if st, err := h.state(ctx); err == nil {
		return st.Requests
	}
	return 0
}

// waitForRequests waits until the fake provider answered at least n requests.
func waitForRequests(ctx context.Context, h *harness, n int, limit time.Duration) int {
	deadline := time.Now().Add(limit)
	count := 0
	for time.Now().Before(deadline) {
		if st, err := h.state(ctx); err == nil {
			count = st.Requests
			if count >= n {
				return count
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return count
}
