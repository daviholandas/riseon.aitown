package board

import "time"

// These are the parts of a task and its conversation, as the dashboard and the coordinator read them
// (docs/v2/orchestration.md).

// Agent names who does a part. An empty provider and model are the default of the CLI.
type Agent struct {
	CLI      string `json:"cli"`
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
}

// PartSpec is a part as the Lead planned it.
type PartSpec struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Task        string   `json:"task"`
	Files       []string `json:"files"`
	Acceptance  []string `json:"acceptance"`
	DependsOn   []string `json:"depends_on"`
	Agent       *Agent   `json:"agent"`
	TokenBudget int64    `json:"token_budget"`
}

// States of a part.
const (
	PartWaiting   = "waiting"
	PartQueued    = "queued"
	PartRunning   = "running"
	PartDelivered = "delivered"
	PartReturned  = "returned"
	PartAccepted  = "accepted"
	PartJoining   = "joining"
	PartJoined    = "joined"
	PartFailed    = "failed"
	PartCancelled = "cancelled"
)

// Part is a part with what happened to it.
type Part struct {
	PartSpec
	State      string    `json:"state"`
	WaitReason string    `json:"wait_reason,omitempty"`
	Returns    int       `json:"returns"`
	Tokens     int64     `json:"tokens"`
	Runs       []Run     `json:"runs"`
	BranchURL  string    `json:"branch_url,omitempty"`
	Decision   string    `json:"decision,omitempty"` // the last decision of the Lead, in Portuguese for the owner
	UpdatedAt  time.Time `json:"updated_at"`
}

// Plan is the plan of a task.
type Plan struct {
	Contract  string     `json:"contract"`
	Parts     []Part     `json:"parts"`
	Warnings  []string   `json:"warnings,omitempty"`
	LeadTurns []LeadTurn `json:"lead_turns,omitempty"`
}

// LeadAction is one request of the Lead: an action of docs/v2/orchestration.md and its fields.
type LeadAction struct {
	Action string     `json:"action"`
	Part   string     `json:"part,omitempty"`
	Text   string     `json:"text,omitempty"`
	Agent  *Agent     `json:"agent,omitempty"`
	Parts  []PartSpec `json:"parts,omitempty"`
	// Refused is why the dispatcher did not apply it. Empty means applied.
	Refused string `json:"refused,omitempty"`
}

// LeadTurn is a decision of the Lead. Source is "turn" or "coordinator".
type LeadTurn struct {
	At      time.Time    `json:"at"`
	Source  string       `json:"source"`
	RunID   string       `json:"run_id,omitempty"`
	Summary string       `json:"summary"`
	Actions []LeadAction `json:"actions"`
}

// States of a message.
const (
	MessageSent         = "sent"
	MessageDelivered    = "delivered"
	MessageNextRun      = "next_run"
	MessageNotDelivered = "not_delivered"
)

// Message is one message of the conversation of a task.
type Message struct {
	ID    string    `json:"id"`
	At    time.Time `json:"at"`
	From  string    `json:"from"` // "owner" | "lead" | "agent" | "factory"
	To    string    `json:"to"`   // a part id, "engineer", "lead" or "owner"
	Mode  string    `json:"mode"` // "guide" | "pause" | "adjust"
	Text  string    `json:"text"`
	State string    `json:"state"`
	RunID string    `json:"run_id,omitempty"`
}

// Modes of dividing a task (issue #145).
const (
	DivisionLead   = "lead"
	DivisionDivide = "divide"
	DivisionSingle = "single"
)

// DivisionChoice is what the owner asked for on a task.
type DivisionChoice struct {
	Mode   string  `json:"mode"`             // "lead" | "divide" | "single"
	Agents []Agent `json:"agents,omitempty"` // empty means the whole engineering team
}

// DivisionView is what the item shows about its division.
type DivisionView struct {
	Mode     string  `json:"mode"`
	Agents   []Agent `json:"agents"`
	Reason   string  `json:"reason,omitempty"`
	Editable bool    `json:"editable"`
}
