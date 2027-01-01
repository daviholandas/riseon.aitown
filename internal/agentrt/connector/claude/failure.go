package claude

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// Claude Code retries an error ten times. These are the attempts after which the factory stops waiting: one retry lets
// it renew an expired token, and an overloaded provider often recovers within a few.
const (
	loginAttempts    = 2
	quotaAttempts    = 3
	providerAttempts = 6
	longRetry        = time.Minute
)

// The messages are fixed: a provider answer never reaches them.
const (
	msgLogin    = "claude is not signed in or the login was refused"
	msgQuota    = "the claude plan has no room now"
	msgModel    = "the provider refused the model"
	msgProvider = "the provider of claude is not available"
)

type retryLine struct {
	Attempt int     `json:"attempt"`
	DelayMS float64 `json:"retry_delay_ms"`
	Status  int     `json:"error_status"`
	Error   string  `json:"error"`
}

func (r retryLine) delay() time.Duration { return time.Duration(r.DelayMS) * time.Millisecond }

func (r retryLine) failure() *agentrt.Error {
	switch {
	case r.Error == "authentication_failed" || r.Status == 401 || r.Status == 403:
		return &agentrt.Error{Kind: agentrt.FailLogin, Message: msgLogin}
	case r.Error == "rate_limit" || r.Error == "billing_error" || r.Status == 429:
		return &agentrt.Error{Kind: agentrt.FailQuota, Message: msgQuota}
	}
	return &agentrt.Error{Kind: agentrt.FailProvider, Message: msgProvider}
}

func (r retryLine) giveUp(kind agentrt.FailureKind) bool {
	switch kind {
	case agentrt.FailLogin:
		return r.Attempt >= loginAttempts
	case agentrt.FailQuota:
		return r.Attempt >= quotaAttempts || r.delay() >= longRetry
	}
	return r.Attempt >= providerAttempts
}

type resultLine struct {
	Subtype  string   `json:"subtype"`
	IsError  bool     `json:"is_error"`
	Text     string   `json:"result"`
	Status   int      `json:"api_error_status"`
	Type     string   `json:"api_error_type"`
	APIError string   `json:"api_error"`
	Reason   string   `json:"terminal_reason"`
	Usage    usage    `json:"usage"`
	Inputs   []string `json:"user_message_uuids"`
}

// failure classifies a turn that ended in an error.
func (r resultLine) failure(resetsAt time.Time) *agentrt.Error {
	switch {
	case r.APIError == "no_credential" || r.Status == 401 || r.Status == 403:
		return &agentrt.Error{Kind: agentrt.FailLogin, Message: msgLogin}
	case r.Status == 429 || r.Type == "rate_limit_error" || r.APIError == "usage_limit_reached":
		return &agentrt.Error{Kind: agentrt.FailQuota, Message: msgQuota, RetryAt: resetsAt}
	case r.Status == 404 || r.Status == 400 && strings.Contains(strings.ToLower(r.Text), "model"):
		return &agentrt.Error{Kind: agentrt.FailProvider, Message: msgModel}
	case r.Status >= 500 || r.Status == 0 && r.Reason == "api_error":
		return &agentrt.Error{Kind: agentrt.FailProvider, Message: msgProvider}
	case r.Status != 0:
		return &agentrt.Error{Kind: agentrt.FailAgent, Message: fmt.Sprintf("the provider refused the request of claude (HTTP %d)", r.Status)}
	}
	return &agentrt.Error{Kind: agentrt.FailAgent, Message: "claude could not finish the turn: " + bound(r.Subtype)}
}

func exitFailure(process agentrt.Process) *agentrt.Error {
	stderr := strings.ToLower(process.Stderr())
	if strings.Contains(stderr, "not logged in") || strings.Contains(stderr, "please run /login") {
		return &agentrt.Error{Kind: agentrt.FailLogin, Message: msgLogin}
	}
	return &agentrt.Error{Kind: agentrt.FailAgent, Message: fmt.Sprintf("claude ended with exit code %d before the turn did", process.ExitCode())}
}

func launchFailure(err error) error {
	var known *agentrt.Error
	if errors.As(err, &known) {
		return known
	}
	return &agentrt.Error{Kind: agentrt.FailInfra, Message: "claude could not be started"}
}

func contextFailure(ctx context.Context, message string) *agentrt.Error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return &agentrt.Error{Kind: agentrt.FailCancelled, Message: "the run was cancelled"}
	}
	return &agentrt.Error{Kind: agentrt.FailAgent, Message: message}
}

func quotaWarning(window string, used float64, resetsAt time.Time) string {
	text := fmt.Sprintf("claude used %.0f%% of its %s quota", used*100, strings.ReplaceAll(bound(window), "_", " "))
	if !resetsAt.IsZero() {
		text += ", which resets at " + resetsAt.UTC().Format(time.RFC3339)
	}
	return text
}
