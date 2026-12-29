// Package provision implements preflight checks, SHA-256 plan-gated Bright setup, and workstation orchestration.
package provision

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// CheckResult holds one preflight dependency or config verification.
type CheckResult struct {
	Name     string `json:"name"`
	Required bool   `json:"required"`
	OK       bool   `json:"ok"`
	Detail   string `json:"detail"`
}

// PreflightReport summarizes workstation readiness before running provision.
type PreflightReport struct {
	Ready  bool          `json:"ready"`
	Checks []CheckResult `json:"checks"`
}

// PlanStep describes one planned convergence action.
type PlanStep struct {
	ID          string `json:"id"`
	Target      string `json:"target"` // workstation | bright | handover
	Description string `json:"description"`
	Command     string `json:"command"`
}

// Plan represents a deterministic execution plan with an immutable SHA-256 approval hash.
type Plan struct {
	Inputs string     `json:"inputs_sha256,omitempty"`
	Action string     `json:"action"` // setup-bright | setup-handover | provision
	Target string     `json:"target"`
	Hash   string     `json:"hash"`
	Steps  []PlanStep `json:"steps"`
}

// ComputeHash deterministically hashes Action, Target, and Steps into a full SHA-256 approval digest.
func (p *Plan) ComputeHash() string {
	canon, _ := json.Marshal(struct {
		Inputs string     `json:"inputs_sha256,omitempty"`
		Action string     `json:"action"`
		Target string     `json:"target"`
		Steps  []PlanStep `json:"steps"`
	}{
		Inputs: p.Inputs, Action: p.Action,
		Target: p.Target,
		Steps:  p.Steps,
	})
	sum := sha256.Sum256(canon)
	p.Hash = hex.EncodeToString(sum[:])
	return p.Hash
}

// ExecutionReport records the outcome of plan-gated setup or provisioning.
type ExecutionReport struct {
	DryRun  bool   `json:"dry_run"`
	Plan    Plan   `json:"plan"`
	Applied []bool `json:"applied,omitempty"`
	Status  string `json:"status"` // planned | applied | awaiting-tailnet
	// Detail explains a status that needs operator action (awaiting-tailnet: what to do next).
	Detail string `json:"detail,omitempty"`
	// RemoteOutput holds the last lines each remote `aitown setup` printed (provision only).
	RemoteOutput map[string]string `json:"remote_output,omitempty"`
}
