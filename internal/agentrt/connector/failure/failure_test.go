package failure_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/connector/failure"
)

func TestClassify(t *testing.T) {
	at := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name    string
		message string
		data    string
		want    agentrt.FailureKind
		retry   time.Time
	}{
		{"login", "Authentication required", "", agentrt.FailLogin, time.Time{}},
		{"login key", "invalid api key", "", agentrt.FailLogin, time.Time{}},
		{"quota field", "quota exhausted", `{"retry_at":"2027-01-01T10:00:00Z"}`, agentrt.FailQuota, at},
		{"quota message", "429 Too Many Requests, try at 2027-01-01T10:00:00Z", "", agentrt.FailQuota, at},
		{"quota word", "usage limit reached", "", agentrt.FailQuota, time.Time{}},
		{"provider model", "The requested model is not available for this account", "", agentrt.FailProvider, time.Time{}},
		{"login status", "request failed: 401", "", agentrt.FailLogin, time.Time{}},
		{"server status", "request failed: 500", "", agentrt.FailProvider, time.Time{}},
		{"provider status", "upstream answered 503", "", agentrt.FailProvider, time.Time{}},
		{"agent", "internal error", "", agentrt.FailAgent, time.Time{}},
		{"request id is no status", "failed, request 1234504299 aborted", "", agentrt.FailAgent, time.Time{}},
	} {
		kind, retry := failure.Classify(tt.message, json.RawMessage(tt.data))
		if kind != tt.want {
			t.Errorf("%s: kind = %s, want %s", tt.name, kind, tt.want)
		}
		if !retry.Equal(tt.retry) {
			t.Errorf("%s: retry = %v, want %v", tt.name, retry, tt.retry)
		}
	}
}
