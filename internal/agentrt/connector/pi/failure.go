package pi

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/connector/failure"
)

// The messages are fixed: a provider answer never reaches them.
const (
	msgLogin    = "the key of the provider of pi was refused"
	msgQuota    = "the provider of pi has no room now"
	msgModel    = "the provider refused the model"
	msgProvider = "the provider of pi is not available"
	msgTurn     = "pi could not finish the turn"
)

// status is how pi starts the text of an error the provider answered: "429 {...}".
var status = regexp.MustCompile(`^\s*(\d{3})\b`)

// unreachable marks a request that got no answer.
var unreachable = []string{"connection error", "fetch failed", "unable to connect", "socket", "econnre", "etimedout", "timed out", "terminated"}

// providerFailure classifies the error text of a call to the model.
func providerFailure(answer string) *agentrt.Error {
	kind, retryAt := failure.Classify(answer, nil)
	code := 0
	if found := status.FindStringSubmatch(answer); found != nil {
		code, _ = strconv.Atoi(found[1])
	}
	lower := strings.ToLower(answer)
	switch {
	case code == 401 || code == 403:
		kind = agentrt.FailLogin
	case code == 402 || code == 429:
		kind, retryAt = agentrt.FailQuota, failure.RetryTime(answer, nil)
	case code == 404 || code >= 500 || code == 400 && strings.Contains(lower, "model"):
		kind = agentrt.FailProvider
	case kind == agentrt.FailAgent && code == 0:
		for _, word := range unreachable {
			if strings.Contains(lower, word) {
				kind = agentrt.FailProvider
			}
		}
	}
	e := &agentrt.Error{Kind: kind, Message: msgTurn}
	switch kind {
	case agentrt.FailLogin:
		e.Message = msgLogin
	case agentrt.FailQuota:
		e.Message, e.RetryAt = msgQuota, retryAt
	case agentrt.FailProvider:
		e.Message = msgProvider
		if code == 404 || code == 400 {
			e.Message = msgModel
		}
	}
	return e
}

// requestFailure is a prompt pi refused.
func requestFailure(answer string) *agentrt.Error {
	lower := strings.ToLower(answer)
	if strings.Contains(lower, "api key") || strings.Contains(lower, "credential") {
		return &agentrt.Error{Kind: agentrt.FailLogin, Message: msgLogin}
	}
	return &agentrt.Error{Kind: agentrt.FailAgent, Message: "pi refused the prompt"}
}

func exitFailure(process agentrt.Process) *agentrt.Error {
	if strings.Contains(process.Stderr(), "Failed to load extension") {
		return &agentrt.Error{Kind: agentrt.FailInfra, Message: "pi could not load its guard"}
	}
	return &agentrt.Error{Kind: agentrt.FailAgent, Message: fmt.Sprintf("pi ended with exit code %d before the turn did", process.ExitCode())}
}

func asFailure(err error) *agentrt.Error {
	var known *agentrt.Error
	if errors.As(err, &known) {
		return known
	}
	return &agentrt.Error{Kind: agentrt.FailAgent, Message: "pi could not be reached"}
}

func launchFailure(err error) error {
	var known *agentrt.Error
	if errors.As(err, &known) {
		return known
	}
	return &agentrt.Error{Kind: agentrt.FailInfra, Message: "pi could not be started"}
}

func contextFailure(ctx context.Context, message string) *agentrt.Error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return &agentrt.Error{Kind: agentrt.FailCancelled, Message: "the run was cancelled"}
	}
	return &agentrt.Error{Kind: agentrt.FailAgent, Message: message}
}
