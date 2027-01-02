package board

import "time"

// ReturnStatus is an in-progress return shown on the card while the factory finishes stopping runs or updating GitHub.
type ReturnStatus struct {
	From     string    `json:"from"`
	To       string    `json:"to"`
	Reason   string    `json:"reason"`
	KeepCode bool      `json:"keep_code"`
	Error    string    `json:"error,omitempty"`
	At       time.Time `json:"at"`
}

// RoundOrigin explains why a round after the first started.
type RoundOrigin struct {
	Reason   string `json:"reason"`
	From     string `json:"from"`
	To       string `json:"to"`
	KeepCode bool   `json:"keep_code"`
	Actor    string `json:"actor"`
	Source   string `json:"source"`
}

// Round is one cycle of work on a task.
type Round struct {
	Number         int          `json:"number"`
	StartedAt      time.Time    `json:"started_at"`
	EndedAt        *time.Time   `json:"ended_at,omitempty"`
	Origin         *RoundOrigin `json:"origin,omitempty"`
	ContentVersion string       `json:"content_version,omitempty"`
	PR             *int         `json:"pr,omitempty"`
	PRURL          string       `json:"pr_url,omitempty"`
	Outcome        string       `json:"outcome,omitempty"` // "returned" | "merged" | "completed" | "cancelled"
	Runs           int          `json:"runs"`
	Tokens         int64        `json:"tokens"`
	DurationHours  float64      `json:"duration_hours"`
}

// ReturnFact records when an owner return sent a task back and from which stage.
type ReturnFact struct {
	From string
	At   time.Time
}
