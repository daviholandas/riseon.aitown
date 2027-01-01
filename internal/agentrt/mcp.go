package agentrt

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
)

// NewMCPHandler exposes the tools of a run over MCP. Each run needs its own handler.
func NewMCPHandler(tools Tools) MCPHandler {
	s := &mcpServer{tools: tools, calls: make(map[string]mcpCall)}
	return s.handle
}

type mcpServer struct {
	tools    Tools
	mu       sync.Mutex
	calls    map[string]mcpCall
	sequence uint64
}

type mcpCall struct {
	id     string
	cancel context.CancelFunc
}

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  struct {
		Name            string          `json:"name"`
		Arguments       json.RawMessage `json:"arguments"`
		ProtocolVersion string          `json:"protocolVersion"`
		RequestID       json.RawMessage `json:"requestId"`
	} `json:"params"`
}

func mcpReply(id json.RawMessage, result any, code int, message string) json.RawMessage {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	reply := map[string]any{"jsonrpc": "2.0", "id": id}
	if code != 0 {
		reply["error"] = map[string]any{"code": code, "message": message}
	} else {
		reply["result"] = result
	}
	b, _ := json.Marshal(reply)
	return b
}

func (s *mcpServer) handle(ctx context.Context, data json.RawMessage) json.RawMessage {
	var req mcpRequest
	if json.Unmarshal(data, &req) != nil {
		return mcpReply(nil, nil, -32700, "parse error")
	}
	if req.Method == "" || req.JSONRPC != "2.0" {
		return mcpReply(req.ID, nil, -32600, "invalid request")
	}
	if req.Method == "notifications/cancelled" {
		key := string(req.Params.RequestID)
		s.mu.Lock()
		call, ok := s.calls[key]
		s.mu.Unlock()
		if ok {
			call.cancel()
			s.tools.Cancel(call.id)
		}
		return nil
	}
	if len(req.ID) == 0 {
		return nil
	}
	switch req.Method {
	case "server/discover":
		return mcpReply(req.ID, map[string]any{"resultType": "complete", "supportedVersions": []string{"2026-07-28", "2025-06-18", "2024-11-05"}, "capabilities": map[string]any{"tools": map[string]any{}}, "_meta": map[string]any{"io.modelcontextprotocol/serverInfo": map[string]string{"name": "sandbox", "version": "1"}}, "instructions": "Every tool acts on the project inside the sandbox container."}, 0, "")
	case "initialize":
		v := req.Params.ProtocolVersion
		if v == "" {
			v = "2024-11-05"
		}
		return mcpReply(req.ID, map[string]any{"protocolVersion": v, "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]string{"name": "sandbox", "version": "1"}}, 0, "")
	case "ping":
		return mcpReply(req.ID, map[string]any{}, 0, "")
	case "tools/list":
		return mcpReply(req.ID, map[string]any{"tools": s.tools.List()}, 0, "")
	case "tools/call":
		if req.Params.Name == "" {
			return mcpReply(req.ID, nil, -32602, "missing tool name")
		}
		key := string(req.ID)
		s.mu.Lock()
		if _, ok := s.calls[key]; ok {
			s.mu.Unlock()
			return mcpReply(req.ID, nil, -32600, "duplicate request id")
		}
		s.sequence++
		callID := fmt.Sprintf("mcp-%d", s.sequence)
		callCtx, cancel := context.WithCancel(ctx)
		s.calls[key] = mcpCall{id: callID, cancel: cancel}
		s.mu.Unlock()
		result := s.tools.Call(callCtx, callID, req.Params.Name, req.Params.Arguments)
		cancel()
		s.mu.Lock()
		delete(s.calls, key)
		s.mu.Unlock()
		return mcpReply(req.ID, map[string]any{"content": []map[string]string{{"type": "text", "text": result.Text}}, "isError": result.IsError}, 0, "")
	default:
		return mcpReply(req.ID, nil, -32601, "method not found")
	}
}
