// Package acptest is the program side of a scripted Agent Client Protocol session, for connector
// tests. It wraps the scripted process of agentrttest.
package acptest

import (
	"bytes"
	"encoding/json"

	"github.com/daviholandas/riseon.aitown/internal/agentrt/agentrttest"
)

// Message is one line the connector wrote.
type Message struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

// Agent runs the program side of one scripted process.
type Agent struct {
	cli *agentrttest.CLI
}

// New wraps the scripted process.
func New(cli *agentrttest.CLI) *Agent { return &Agent{cli: cli} }

// Next returns the next line the connector wrote, or false when the process ended.
func (a *Agent) Next() (Message, bool) {
	line, ok := <-a.cli.Stdin
	if !ok {
		return Message{}, false
	}
	var m Message
	if err := json.Unmarshal(line, &m); err != nil {
		panic("acptest: the connector wrote a line that is not JSON: " + string(line))
	}
	return m, true
}

// Reply answers a request of the connector.
func (a *Agent) Reply(id json.RawMessage, result any) {
	a.cli.PrintJSON(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

// ReplyError answers a request of the connector with an error.
func (a *Agent) ReplyError(id json.RawMessage, code int, message string, data any) {
	e := map[string]any{"code": code, "message": message}
	if data != nil {
		e["data"] = data
	}
	a.cli.PrintJSON(map[string]any{"jsonrpc": "2.0", "id": id, "error": e})
}

// Notify writes one notification of the program.
func (a *Agent) Notify(method string, params any) {
	a.cli.PrintJSON(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

// Update writes one session/update notification of the session.
func (a *Agent) Update(sessionID string, update any) {
	a.Notify("session/update", map[string]any{"sessionId": sessionID, "update": update})
}

// Request sends a request of the program.
func (a *Agent) Request(id, method string, params any) {
	a.cli.PrintJSON(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
}

// Line writes one line as it is, for garbage and oversized lines. v must be valid JSON.
func (a *Agent) Line(line string) { a.cli.Print(line) }

// IsResponse says whether m is the answer to the request with the string id.
func IsResponse(m Message, id string) bool {
	return len(m.ID) > 0 && bytes.Equal(m.ID, []byte(`"`+id+`"`))
}
