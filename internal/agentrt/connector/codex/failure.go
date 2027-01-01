package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// The messages are fixed: a provider answer never reaches them.
const (
	msgLogin    = "codex is not signed in or the login was refused"
	msgQuota    = "the codex plan has no room now"
	msgModel    = "the provider refused the model"
	msgProvider = "the provider of codex is not available"
	msgTurn     = "codex could not finish the turn"
)

// The retries after which the factory stops waiting. One retry lets Codex renew an expired token.
const (
	loginAttempts    = 2
	quotaAttempts    = 3
	providerAttempts = 6
)

func giveUp(kind agentrt.FailureKind, attempt int) bool {
	switch kind {
	case agentrt.FailLogin:
		return attempt >= loginAttempts
	case agentrt.FailQuota:
		return attempt >= quotaAttempts
	case agentrt.FailProvider:
		return attempt >= providerAttempts
	}
	return false
}

type turnError struct {
	Message string `json:"message"`
	// Info is a name, or an object with one name and the HTTP status.
	Info json.RawMessage `json:"codexErrorInfo"`
}

func (e turnError) failure(resetsAt time.Time) *agentrt.Error {
	quota := &agentrt.Error{Kind: agentrt.FailQuota, Message: msgQuota, RetryAt: resetsAt}
	login := &agentrt.Error{Kind: agentrt.FailLogin, Message: msgLogin}
	model := &agentrt.Error{Kind: agentrt.FailProvider, Message: msgModel}
	down := &agentrt.Error{Kind: agentrt.FailProvider, Message: msgProvider}

	var name string
	if json.Unmarshal(e.Info, &name) != nil {
		var detail map[string]struct {
			Status int `json:"httpStatusCode"`
		}
		_ = json.Unmarshal(e.Info, &detail)
		for variant, http := range detail {
			switch variant {
			case "httpConnectionFailed", "responseStreamConnectionFailed", "responseStreamDisconnected", "responseTooManyFailedAttempts":
				switch http.Status {
				case 401, 403:
					return login
				case 429:
					return quota
				case 404:
					return model
				}
				return down
			}
		}
	}
	switch name {
	case "usageLimitExceeded", "rateLimitExceeded", "apiKeySpendLimitExceeded", "projectSpendLimitExceeded",
		"organizationSpendLimitExceeded", "gatewaySpendLimitExceeded":
		return quota
	case "unauthorized":
		return login
	case "modelNotFound":
		return model
	case "serverOverloaded", "internalServerError", "policyCapacityUnavailable", "flexUnavailable":
		return down
	}
	// A refused model has no name of its own when the provider answers HTTP 400.
	text := strings.ToLower(e.Message)
	if strings.Contains(text, "model") && (strings.Contains(text, "not supported") || strings.Contains(text, "does not exist")) {
		return model
	}
	return &agentrt.Error{Kind: agentrt.FailAgent, Message: msgTurn}
}

// requestFailure is a request Codex refused.
func requestFailure(method, answer string) *agentrt.Error {
	text := strings.ToLower(answer)
	switch {
	case strings.Contains(text, "unauthorized") || strings.Contains(text, "not logged in"):
		return &agentrt.Error{Kind: agentrt.FailLogin, Message: msgLogin}
	case strings.Contains(text, "model") && (strings.Contains(text, "not supported") || strings.Contains(text, "not found")):
		return &agentrt.Error{Kind: agentrt.FailProvider, Message: msgModel}
	}
	return &agentrt.Error{Kind: agentrt.FailAgent, Message: "codex refused " + method}
}

func exitFailure(process agentrt.Process) *agentrt.Error {
	stderr := strings.ToLower(process.Stderr())
	if strings.Contains(stderr, "not logged in") || strings.Contains(stderr, "401 unauthorized") {
		return &agentrt.Error{Kind: agentrt.FailLogin, Message: msgLogin}
	}
	return &agentrt.Error{Kind: agentrt.FailAgent, Message: fmt.Sprintf("codex ended with exit code %d before the turn did", process.ExitCode())}
}

func asFailure(err error) *agentrt.Error {
	var known *agentrt.Error
	if errors.As(err, &known) {
		return known
	}
	return &agentrt.Error{Kind: agentrt.FailAgent, Message: "codex could not be reached"}
}

func launchFailure(err error) error {
	var known *agentrt.Error
	if errors.As(err, &known) {
		return known
	}
	return &agentrt.Error{Kind: agentrt.FailInfra, Message: "codex could not be started"}
}

func contextFailure(ctx context.Context, message string) *agentrt.Error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return &agentrt.Error{Kind: agentrt.FailCancelled, Message: "the run was cancelled"}
	}
	return &agentrt.Error{Kind: agentrt.FailAgent, Message: message}
}
