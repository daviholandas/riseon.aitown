package board

import "time"

type Item struct {
	Repo            string            `json:"repo"`
	Number          int               `json:"number"`
	Title           string            `json:"title"`
	ContentVersion  string            `json:"content_version"`
	Removed         bool              `json:"removed"`
	URL             string            `json:"url"`
	Type            *string           `json:"type"`
	Stage           string            `json:"stage"`
	Priority        *string           `json:"priority"`
	Blocked         bool              `json:"blocked"`
	BlockedReason   *string           `json:"blocked_reason"`
	Sensitive       bool              `json:"sensitive"`
	NeedsOwner      bool              `json:"needs_owner"`
	OwnerAction     *string           `json:"owner_action"`
	CreatedAt       time.Time         `json:"created_at"`
	UpdatedAt       time.Time         `json:"updated_at"`
	StageSince      time.Time         `json:"stage_since"`
	Author          string            `json:"author"`
	PR              *PR               `json:"pr"`
	Reviews         []ReviewStatus    `json:"reviews,omitempty"`
	ProductionPRURL *string           `json:"production_pr_url"`
	Run             *Run              `json:"run"`
	AllowedMoves    []string          `json:"allowed_moves"`
	AllowedReturns  []string          `json:"allowed_returns,omitempty"`
	AllowedActions  []string          `json:"allowed_actions"`
	Round           int               `json:"round,omitempty"`
	OwnerTurn       bool              `json:"owner_turn,omitempty"`
	Returning       *ReturnStatus     `json:"returning,omitempty"`
	Merged          bool              `json:"merged,omitempty"`
	BranchURL       string            `json:"branch_url,omitempty"`
	Closed          *ItemClosure      `json:"closed,omitempty"`
	Closing         *ItemClosing      `json:"closing,omitempty"`
	WorkStatus      *WorkStatus       `json:"work_status,omitempty"`
	Problem         *ProblemInfo      `json:"problem,omitempty"`
	Division        *DivisionView     `json:"division,omitempty"`
	Readiness       *ReadinessSummary `json:"readiness,omitempty"`
	// Parts counts the parts of a divided task. It is absent when one agent does the whole task.
	Parts *PartsCount `json:"parts,omitempty"`
}

const (
	ReadinessChecking  = "checking"
	ReadinessQuestions = "questions"
	ReadinessReady     = "ready"
)

// ReadinessSummary is what the board card shows of the readiness check.
type ReadinessSummary struct {
	State         string `json:"state"`
	OpenQuestions int    `json:"open_questions"`
}

// ReadinessCheck records what the Lead checked before Pronto.
type ReadinessCheck struct {
	Goal          string   `json:"goal"`
	Criteria      string   `json:"criteria"`
	Verification  string   `json:"verification"`
	AccessAndData string   `json:"access_and_data"`
	Dependencies  string   `json:"dependencies"`
	Risks         string   `json:"risks"`
	Size          string   `json:"size"`
	Checked       []string `json:"checked"`
}

// ReadinessQuestion is one missing item the owner needs to answer before Pronto.
type ReadinessQuestion struct {
	ID       string   `json:"id"`
	Topic    string   `json:"topic"`
	Question string   `json:"question"`
	Options  []string `json:"options,omitempty"`
}

// ReadinessAnswer is the owner's answer to one readiness question.
type ReadinessAnswer struct {
	ID     string    `json:"id"`
	Topic  string    `json:"topic,omitempty"`
	Answer string    `json:"answer"`
	At     time.Time `json:"at"`
}

// Readiness is the full readiness state published in board.Detail.
type Readiness struct {
	State      string              `json:"state"`
	Digest     string              `json:"digest,omitempty"`
	Rounds     int                 `json:"rounds"`
	Check      *ReadinessCheck     `json:"check,omitempty"`
	Questions  []ReadinessQuestion `json:"questions,omitempty"`
	Answers    []ReadinessAnswer   `json:"answers,omitempty"`
	Missing    []string            `json:"missing,omitempty"`
	WaitReason string              `json:"wait_reason,omitempty"`
	ForceSpec  bool                `json:"force_spec,omitempty"`
	UpdatedAt  time.Time           `json:"updated_at,omitempty"`
}

// PartsCount is how far the parts of a task are. Accepted includes those already joined.
type PartsCount struct {
	Total    int `json:"total"`
	Accepted int `json:"accepted"`
}

type ProblemInfo struct {
	Type        string `json:"type"` // "infrastructure" | "provider" | "task" | "decision" | "unknown"
	TypeLabel   string `json:"type_label"`
	ReasonID    string `json:"reason_id"`
	Reason      string `json:"reason"`
	CauseKey    string `json:"cause_key,omitempty"`
	Actor       string `json:"actor"`
	OwnerAction string `json:"owner_action"`
	NeedsOwner  bool   `json:"needs_owner"`
}

type ItemClosure struct {
	Outcome        string    `json:"outcome"` // "completed" | "cancelled"
	WithoutStaging bool      `json:"without_staging,omitempty"`
	PRClosed       bool      `json:"pr_closed,omitempty"`
	At             time.Time `json:"at"`
	ByOwner        bool      `json:"by_owner"`
}

type ItemClosing struct {
	Outcome        string    `json:"outcome"` // "completed" | "cancelled"
	WithoutStaging bool      `json:"without_staging,omitempty"`
	ClosePR        bool      `json:"close_pr,omitempty"`
	RequestedAt    time.Time `json:"requested_at"`
	StopConfirmed  bool      `json:"stop_confirmed,omitempty"`
	Error          string    `json:"error,omitempty"`
}

type WorkStatus struct {
	State    string    `json:"state"`               // "running" | "waiting" | "blocked" | "closed" | "idle"
	WaitKind string    `json:"wait_kind,omitempty"` // "owner" | "ci" | "environment" | "slot" | "paused" | "stop" | "queued" | "agent"
	Label    string    `json:"label,omitempty"`
	Since    time.Time `json:"since,omitempty"`
}

type PR struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	Checks string `json:"checks"`
	Review string `json:"review"`
}

type RunProblem struct {
	Field   string `json:"field"`
	Problem string `json:"problem"`
}

type RunReview struct {
	Decision string         `json:"decision"`
	Findings map[string]int `json:"findings,omitempty"`
}

// ReviewStatus is the state of one needed review of the current head.
type ReviewStatus struct {
	Kind   string `json:"kind"`  // "behavior" | "security" | "full"
	State  string `json:"state"` // "waiting" | "running" | "approved" | "changes_requested"
	Agent  string `json:"agent,omitempty"`
	RunID  string `json:"run_id,omitempty"`
	Tokens int64  `json:"tokens,omitempty"`
}

type RunTest struct {
	Command string `json:"command"`
	Passed  bool   `json:"passed"`
	Details string `json:"details"`
}

type Run struct {
	ID                string       `json:"id"`
	Role              string       `json:"role"`
	State             string       `json:"state"`
	Provider          string       `json:"provider"`
	Model             string       `json:"model"`
	Attempt           int          `json:"attempt"`
	Round             int          `json:"round,omitempty"`
	StartedAt         time.Time    `json:"started_at"`
	FinishedAt        *time.Time   `json:"finished_at"`
	InputTokens       int64        `json:"input_tokens"`
	FreshInputTokens  int64        `json:"fresh_input_tokens,omitempty"`
	CachedInputTokens int64        `json:"cached_input_tokens,omitempty"`
	OutputTokens      int64        `json:"output_tokens"`
	Summary           *string      `json:"summary"`
	Warning           *string      `json:"warning,omitempty"`
	Error             *string      `json:"error"`
	Problems          []RunProblem `json:"problems,omitempty"`
	FailureKind       string       `json:"failure_kind,omitempty"`
	RetryAt           *time.Time   `json:"retry_at,omitempty"`
	Activity          string       `json:"activity,omitempty"`
	Review            *RunReview   `json:"review,omitempty"`
	ReviewKind        string       `json:"review_kind,omitempty"`
	BlockedReason     string       `json:"blocked_reason,omitempty"`
	WorkSaved         *bool        `json:"work_saved,omitempty"`
	Risks             []string     `json:"risks,omitempty"`
	TestsRun          []RunTest    `json:"tests_run,omitempty"`
	ProblemType       string       `json:"problem_type,omitempty"`
	ProblemCause      string       `json:"problem_cause,omitempty"`
	ProblemReasonID   string       `json:"problem_reason_id,omitempty"`
	ProblemActor      string       `json:"problem_actor,omitempty"`
	ProblemOwnerAct   string       `json:"problem_owner_action,omitempty"`
	// With the agent runtime: the program that did the run, whom it took over from and why, and what the factory
	// does after a failure ("retry" or "change").
	CLI            string `json:"cli,omitempty"`
	TookOverFrom   string `json:"took_over_from,omitempty"`
	TakeoverReason string `json:"takeover_reason,omitempty"`
	NextStep       string `json:"next_step,omitempty"`
	WorkNote       string `json:"work_note,omitempty"`
	QueueNote      string `json:"queue_note,omitempty"`
	UsageUnknown   bool   `json:"usage_unknown,omitempty"`
}

type Event struct {
	At   time.Time `json:"at"`
	Kind string    `json:"kind"`
	Text string    `json:"text"`
	URL  *string   `json:"url"`
}

// RelatedTask links a task to its origin or follow-up.
type RelatedTask struct {
	Repo     string `json:"repo"`
	Number   int    `json:"number"`
	Title    string `json:"title"`
	URL      string `json:"url"`
	Relation string `json:"relation"` // "follow_up" | "origin"
}

type Detail struct {
	Item
	Body    string        `json:"body_markdown"`
	Runs    []Run         `json:"runs"`
	Events  []Event       `json:"events"`
	Related []RelatedTask `json:"related,omitempty"`
	// With the agent runtime (docs/v2/orchestration.md).
	Plan      *Plan      `json:"plan,omitempty"`
	Messages  []Message  `json:"messages,omitempty"`
	Readiness *Readiness `json:"readiness,omitempty"`
	Rounds    []Round    `json:"rounds,omitempty"`
	// Metrics is filled when the item is read, from Facts (docs/v2/metrics.md).
	Metrics *TaskMetrics `json:"metrics,omitempty"`
	Facts   *TaskFacts   `json:"-"`
}

type Notifications struct {
	State  string `json:"state"`            // "on", "off", or "failing"
	Reason string `json:"reason,omitempty"` // fixed error class when failing
}

type Board struct {
	GeneratedAt   time.Time      `json:"generated_at"`
	GitHubOK      bool           `json:"github_ok"`
	Stale         bool           `json:"stale"`
	Notifications *Notifications `json:"notifications,omitempty"`
	Items         []Item         `json:"items"`
}
