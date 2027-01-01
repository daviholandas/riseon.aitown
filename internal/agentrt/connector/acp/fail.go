package acp

import (
	"context"
	"errors"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/connector/failure"
)

// maxDetail bounds the error text that goes to the trace as an EventNotice.
const maxDetail = 300

// classify turns an error of the CLI into the kind of failure who can act on it. Message holds no
// credential and no raw provider answer; the detail goes to an EventNotice, which the runtime
// redacts and bounds before it is stored.
func (s *session) classify(err error, action string) *agentrt.Error {
	var rpc *rpcError
	switch {
	case errors.As(err, &rpc):
		kind, retryAt := failure.Classify(rpc.Message, rpc.Data)
		if detail := strings.TrimSpace(rpc.Message + " " + string(rpc.Data)); detail != "" {
			s.notice(action + ": " + truncate(detail, maxDetail))
		}
		return &agentrt.Error{Kind: kind, Message: messageOf(kind, action), RetryAt: retryAt}
	case errors.Is(err, context.Canceled):
		return &agentrt.Error{Kind: agentrt.FailCancelled, Message: action + " was cancelled"}
	case errors.Is(err, context.DeadlineExceeded):
		s.notice(action + ": timed out")
		return &agentrt.Error{Kind: agentrt.FailAgent, Message: action + " timed out"}
	case errors.Is(err, errConnClosed), errors.Is(err, errWrite):
		s.notice(action + ": the program ended")
		return &agentrt.Error{Kind: agentrt.FailAgent, Message: action + ": the program ended"}
	default:
		s.notice(action + ": " + truncate(err.Error(), maxDetail))
		return &agentrt.Error{Kind: agentrt.FailAgent, Message: action + " failed"}
	}
}

func messageOf(kind agentrt.FailureKind, action string) string {
	switch kind {
	case agentrt.FailQuota:
		return action + ": the provider quota is exhausted"
	case agentrt.FailLogin:
		return action + ": the CLI is not signed in"
	case agentrt.FailProvider:
		return action + ": the provider refused the request"
	default:
		return action + ": the CLI failed"
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
