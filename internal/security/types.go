// Package security implements static repository invariant checks, URL policy enforcement, and runtime Hub/Spoke audits.
package security

// Status classifies an individual audit finding.
type Status string

const (
	StatusPass Status = "pass"
	StatusFail Status = "fail"
	StatusWarn Status = "warn"
)

// Severity classifies the impact of a failed security invariant.
type Severity string

const (
	SeverityCritical Severity = "critical"
	SeverityHigh     Severity = "high"
	SeverityMedium   Severity = "medium"
)

// Finding describes one checked security invariant.
type Finding struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Status   Status   `json:"status"`
	Severity Severity `json:"severity"`
	Detail   string   `json:"detail"`
}

// AuditReport summarizes all static and/or runtime checks.
type AuditReport struct {
	Mode        string    `json:"mode"` // static | runtime | full
	RepoDir     string    `json:"repo_dir,omitempty"`
	Status      string    `json:"status"` // success | failed
	ChecksTotal int       `json:"checks_total"`
	Passed      int       `json:"passed"`
	Failed      int       `json:"failed"`
	Warnings    int       `json:"warnings"`
	Findings    []Finding `json:"findings"`
}

func summarize(mode, repoDir string, findings []Finding) AuditReport {
	rep := AuditReport{
		Mode:        mode,
		RepoDir:     repoDir,
		ChecksTotal: len(findings),
		Findings:    findings,
		Status:      "success",
	}
	for _, f := range findings {
		switch f.Status {
		case StatusPass:
			rep.Passed++
		case StatusFail:
			rep.Failed++
			rep.Status = "failed"
		case StatusWarn:
			rep.Warnings++
		}
	}
	return rep
}
