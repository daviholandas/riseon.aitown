package acp

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// maxDetail bounds the error text that goes to the trace as an EventNotice.
const maxDetail = 300

// loginWords mark a CLI that is not signed in or whose login was refused.
var loginWords = []string{
	"authentication required",
	"unauthenticated",
	"unauthorized",
	"not signed in",
	"not logged in",
	"login required",
	"no api key",
	"invalid api key",
	"no credentials",
}

// quotaWords mark a plan without room. A timestamp in the answer says when it returns.
var quotaWords = []string{
	"quota",
	"rate limit",
	"rate-limit",
	"ratelimit",
	"too many requests",
	"usage limit",
	"insufficient_quota",
	"over capacity",
}

// providerWords mark a provider that is down or that refused the model.
var providerWords = []string{
	"provider",
	"overloaded",
	"model not found",
	"model is not available",
	"no such model",
	"unsupported model",
	"bad gateway",
	"service unavailable",
	"unavailable",
	"upstream",
	"server error",
}

// statusWords are HTTP status codes that mark a quota or a provider failure. They match as whole
// numbers only, so a request id never classifies an error.
var (
	loginStatus    = []string{"401"}
	quotaStatus    = []string{"429"}
	providerStatus = []string{"500", "502", "503", "504"}
)

var timePattern = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`)

// classify turns an error of the CLI into the kind of failure who can act on it. Message holds no
// credential and no raw provider answer; the detail goes to an EventNotice, which the runtime
// redacts and bounds before it is stored.
func (s *session) classify(err error, action string) *agentrt.Error {
	var rpc *rpcError
	switch {
	case errors.As(err, &rpc):
		kind, retryAt := failureOf(rpc)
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

// failureOf reads the kind of failure and the time the quota returns from a JSON-RPC error.
func failureOf(e *rpcError) (agentrt.FailureKind, time.Time) {
	text := strings.ToLower(e.Message + " " + string(e.Data))
	switch {
	case hasWord(text, loginWords...) || hasStatus(text, loginStatus):
		return agentrt.FailLogin, time.Time{}
	case hasWord(text, quotaWords...) || hasStatus(text, quotaStatus):
		return agentrt.FailQuota, retryTime(e.Message, e.Data)
	case hasWord(text, providerWords...) || hasStatus(text, providerStatus):
		return agentrt.FailProvider, time.Time{}
	default:
		return agentrt.FailAgent, time.Time{}
	}
}

func hasWord(text string, words ...string) bool {
	for _, w := range words {
		if strings.Contains(text, w) {
			return true
		}
	}
	return false
}

// hasStatus matches HTTP status codes as whole numbers.
func hasStatus(text string, codes []string) bool {
	for _, code := range codes {
		for i := 0; ; {
			j := strings.Index(text[i:], code)
			if j < 0 {
				break
			}
			start := i + j
			end := start + len(code)
			if !digitBefore(text, start) && !digitAfter(text, end) {
				return true
			}
			i = end
		}
	}
	return false
}

func digitBefore(text string, i int) bool {
	return i > 0 && text[i-1] >= '0' && text[i-1] <= '9'
}

func digitAfter(text string, i int) bool {
	return i < len(text) && text[i] >= '0' && text[i] <= '9'
}

// retryTime is when the quota returns: a field of the error data or a timestamp in the message.
func retryTime(message string, data json.RawMessage) time.Time {
	var fields map[string]any
	if json.Unmarshal(data, &fields) == nil {
		for _, key := range []string{"retryAt", "retry_at", "resetAt", "reset_at", "resetsAt", "resets_at"} {
			if v, ok := fields[key].(string); ok {
				if at, err := time.Parse(time.RFC3339Nano, v); err == nil {
					return at
				}
			}
		}
	}
	if s := timePattern.FindString(message); s != "" {
		if at, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return at
		}
	}
	if s := timePattern.FindString(string(data)); s != "" {
		if at, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return at
		}
	}
	return time.Time{}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
