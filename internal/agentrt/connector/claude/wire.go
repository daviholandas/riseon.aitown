package claude

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// userLine is an instruction in the stream. "next" makes Claude Code read it in the running turn, and without the
// human origin it would be taken as the output of a tool.
func userLine(uuid, text string) []byte {
	line, _ := json.Marshal(map[string]any{
		"type":               "user",
		"message":            map[string]any{"role": "user", "content": []map[string]any{{"type": "text", "text": text}}},
		"parent_tool_use_id": nil,
		"uuid":               uuid,
		"priority":           "next",
		"origin":             map[string]any{"kind": "human"},
	})
	return line
}

// interruptLine also drops the messages still in the queue, which would otherwise start a turn of their own.
func interruptLine(request int) []byte {
	line, _ := json.Marshal(map[string]any{
		"type":       "control_request",
		"request_id": fmt.Sprintf("aitown-%d", request),
		"request":    map[string]any{"subtype": "interrupt", "cancel_queued": true},
	})
	return line
}

func refusalLine(request string) []byte {
	line, _ := json.Marshal(map[string]any{
		"type":     "control_response",
		"response": map[string]any{"subtype": "error", "request_id": request, "error": "refused by the factory"},
	})
	return line
}

// signed puts the author before a message, so the agent knows who speaks.
func signed(m agentrt.Message) (string, bool) {
	switch m.From {
	case agentrt.AuthorOwner:
		return "Message from the owner:\n" + m.Text, true
	case agentrt.AuthorLead:
		return "Message from the Lead:\n" + m.Text, true
	}
	return "", false
}

// plain keeps a text that starts with a slash from being run as a command of Claude Code.
func plain(text string) string {
	if strings.HasPrefix(text, "/") {
		return "\n" + text
	}
	return text
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // crypto/rand does not fail.
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
