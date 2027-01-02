package board

import "time"

// TaskFacts is what the delivery metrics of one task are computed from. It holds only what the Owner or the
// dispatcher did and what the dispatcher recorded.
type TaskFacts struct {
	History []StageChange
	Blocks  []TimeSpan // oldest first; a zero To is a block still in force
	Runs    []Run      // every run of the task, once
	Merged  bool
	// MergedAt is nil in records from before it was stored.
	MergedAt     *time.Time
	PullOpenedAt time.Time
	ClosedAt     *time.Time
	Cancelled    bool
	// AutoContinues counts the blocks the factory lifted by itself.
	AutoContinues int
	OwnerReviewed bool // the Owner asked for changes on the pull request
	OwnerMessaged bool // the Owner guided, paused or asked for an adjustment
	// Adjustments and LeadMessages are when the Owner wrote what can send work back.
	Adjustments     []time.Time
	LeadMessages    []time.Time
	ReadinessRounds int
	Returns         []ReturnFact
}

type StageChange struct {
	Stage   string
	At      time.Time
	ByOwner bool
}

type TimeSpan struct{ From, To time.Time }

// TaskMetrics are the delivery numbers of one task. A nil value has no sample.
type TaskMetrics struct {
	StartedAt        *time.Time     `json:"started_at"`
	MergedAt         *time.Time     `json:"merged_at"`
	LeadTimeHours    *float64       `json:"lead_time_hours"`
	Stages           []StageTime    `json:"stages"`
	AgentHours       *float64       `json:"agent_hours"`
	OwnerWaitHours   *float64       `json:"owner_wait_hours"`
	Breakdown        *TimeBreakdown `json:"breakdown"`
	Tokens           *TokenTotals   `json:"tokens"`
	Runs             int            `json:"runs"`
	FailedRuns       int            `json:"failed_runs"`
	Corrections      Corrections    `json:"corrections"`
	FirstPassChecks  *bool          `json:"first_pass_checks"`
	WithoutOwnerFix  *bool          `json:"without_owner_fix"`
	AgentChanges     int            `json:"agent_changes"`
	Blocked          int            `json:"blocked"`
	MissingInfoStops int            `json:"missing_info_stops"`
	ReadinessRounds  int            `json:"readiness_rounds"`
	Returns          int            `json:"returns"`
	ReturnsByFrom    map[string]int `json:"returns_by_from,omitempty"`
	Findings         map[string]int `json:"findings,omitempty"`
}

type StageTime struct {
	Stage   string  `json:"stage"`
	Hours   float64 `json:"hours"`
	Entries int     `json:"entries"`
}

// TimeBreakdown splits the time from the start to the merge (or to now); the four parts add up to it.
type TimeBreakdown struct {
	AgentsHours float64 `json:"agents_hours"`
	CIHours     float64 `json:"ci_hours"`
	OwnerHours  float64 `json:"owner_hours"`
	OtherHours  float64 `json:"other_hours"`
}

type TokenTotals struct {
	Input       int64    `json:"input"`
	FreshInput  int64    `json:"fresh_input"`
	CachedInput int64    `json:"cached_input"`
	Output      int64    `json:"output"`
	Total       int64    `json:"total"`
	CachedPct   *float64 `json:"cached_pct"`
}

type Corrections struct {
	Total   int `json:"total"`
	CI      int `json:"ci"`
	Review  int `json:"review"`
	Owner   int `json:"owner"`
	Unknown int `json:"unknown"`
}
