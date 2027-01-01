package codex

import (
	"fmt"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// tokens are the counters of Codex. The input includes what was cached, and the output includes the reasoning.
type tokens struct {
	Input      int64 `json:"inputTokens"`
	Cached     int64 `json:"cachedInputTokens"`
	CacheWrite int64 `json:"cacheWriteInputTokens"`
	Output     int64 `json:"outputTokens"`
}

func (t tokens) usage() agentrt.Usage {
	input := max(t.Input, 0)
	return agentrt.Usage{Input: input, CachedInput: min(max(t.Cached+t.CacheWrite, 0), input), Output: max(t.Output, 0), Known: true}
}

// minus is what was added since an earlier total. A total that went back was reset.
func (t tokens) minus(earlier tokens) tokens {
	if t.Input < earlier.Input || t.Output < earlier.Output {
		return t
	}
	return tokens{t.Input - earlier.Input, t.Cached - earlier.Cached, t.CacheWrite - earlier.CacheWrite, t.Output - earlier.Output}
}

func sum(a, b agentrt.Usage) agentrt.Usage {
	return agentrt.Usage{Input: a.Input + b.Input, CachedInput: a.CachedInput + b.CachedInput, Output: a.Output + b.Output, Known: a.Known || b.Known}
}

type rateWindow struct {
	Used     float64 `json:"usedPercent"`
	ResetsAt int64   `json:"resetsAt"`
	Minutes  int     `json:"windowDurationMins"`
}

// rateLimits are the windows of the plan. A notification may carry only one of them.
type rateLimits struct {
	Primary   *rateWindow `json:"primary"`
	Secondary *rateWindow `json:"secondary"`
}

func (l *rateLimits) update(later rateLimits) {
	if later.Primary != nil {
		l.Primary = later.Primary
	}
	if later.Secondary != nil {
		l.Secondary = later.Secondary
	}
}

// retryAt is when the last exhausted window returns, or zero when Codex did not say.
func (l rateLimits) retryAt() time.Time {
	var at int64
	for _, window := range []*rateWindow{l.Primary, l.Secondary} {
		if window != nil && window.Used >= 100 {
			at = max(at, window.ResetsAt)
		}
	}
	if at <= 0 {
		return time.Time{}
	}
	return time.Unix(at, 0)
}

func (l rateLimits) warning() (string, bool) {
	for _, window := range []*rateWindow{l.Primary, l.Secondary} {
		if window == nil || window.Used < 90 || window.Used >= 100 {
			continue
		}
		text := fmt.Sprintf("codex used %.0f%% of its %d minute quota", window.Used, window.Minutes)
		if window.ResetsAt > 0 {
			text += ", which resets at " + time.Unix(window.ResetsAt, 0).UTC().Format(time.RFC3339)
		}
		return text, true
	}
	return "", false
}
