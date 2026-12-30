package dispatch

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

type leadOutput struct {
	Summary   string
	Spec      *string
	Criteria  []string
	Questions []string
	Sensitive bool
	Reasons   []string
}

func (o leadOutput) markdown() string {
	body := specMarker + "## Specification\n\n"
	if o.Spec != nil {
		body += *o.Spec + "\n\n"
	} else {
		body += o.Summary + "\n\n"
	}
	body += "## Acceptance criteria\n"
	for _, v := range o.Criteria {
		body += "- " + v + "\n"
	}
	if len(o.Questions) > 0 {
		body += "\n## Questions for the owner\n"
		for _, v := range o.Questions {
			body += "- " + v + "\n"
		}
	}
	if len(o.Reasons) > 0 {
		body += "\n## Sensitive paths and risks\n"
		for _, v := range o.Reasons {
			body += "- " + v + "\n"
		}
	}
	return body
}

type roleOutput struct {
	summary  string
	lead     leadOutput
	blocked  bool
	approved bool
	findings string
}

var errOutput = errors.New("invalid role output")
var specPath = regexp.MustCompile(`^specs/[a-z0-9][a-z0-9._-]*\.md$`)

// These checks implement the closed shapes in factory/schemas for the dispatcher.
func parseRoleOutput(role, raw string) (roleOutput, error) {
	var out roleOutput
	valid := true
	pick := func(obj map[string]json.RawMessage, key string, val any) {
		v, ok := obj[key]
		if !ok || string(v) == "null" || json.Unmarshal(v, val) != nil {
			valid = false
		}
	}
	var obj map[string]json.RawMessage
	if !utf8.ValidString(raw) || json.Unmarshal([]byte(raw), &obj) != nil {
		return out, errOutput
	}
	var declared string
	pick(obj, "role", &declared)
	maxSummary := 1500
	if role == "lead" {
		maxSummary = 1000
	}
	pick(obj, "summary", &out.summary)
	valid = valid && bounded(out.summary, 1, maxSummary)
	switch role {
	case "lead":
		var path *string
		o := &out.lead
		o.Summary = out.summary
		pickNullable(obj, "spec_path", &path, &valid)
		pickNullable(obj, "spec_markdown", &o.Spec, &valid)
		pick(obj, "acceptance_criteria", &o.Criteria)
		pick(obj, "owner_questions", &o.Questions)
		pick(obj, "sensitive", &o.Sensitive)
		pick(obj, "sensitive_reasons", &o.Reasons)
		valid = valid && len(obj) == 8 && declared == "architect-lead" && (path == nil) == (o.Spec == nil) &&
			validStrings(o.Criteria, 1, 30, 500) && validStrings(o.Questions, 0, 10, 500) && validStrings(o.Reasons, 0, 10, 300) && (!o.Sensitive || len(o.Reasons) > 0)
		if path != nil {
			valid = valid && specPath.MatchString(*path) && o.Spec != nil && bounded(*o.Spec, 1, 20000)
		}
	case "engineer":
		var reason *string
		var tests []map[string]json.RawMessage
		var risks []string
		pick(obj, "blocked", &out.blocked)
		pickNullable(obj, "blocked_reason", &reason, &valid)
		pick(obj, "tests_run", &tests)
		pick(obj, "risks", &risks)
		valid = valid && len(obj) == 6 && declared == "engineer" && len(tests) <= 30 && validStrings(risks, 0, 20, 500) && out.blocked == (reason != nil)
		if reason != nil {
			valid = valid && bounded(*reason, 1, 500)
		}
		for _, test := range tests {
			var command, details string
			var passed bool
			pick(test, "command", &command)
			pick(test, "passed", &passed)
			pick(test, "details", &details)
			valid = valid && len(test) == 3 && bounded(command, 1, 300) && bounded(details, 0, 500)
		}
	case "reviewer":
		var findings []map[string]json.RawMessage
		pick(obj, "approved", &out.approved)
		pick(obj, "findings", &findings)
		valid = valid && len(obj) == 4 && declared == "reviewer" && len(findings) <= 50
		var report strings.Builder
		for _, finding := range findings {
			var file, severity, message, fix string
			var line int
			pick(finding, "file", &file)
			pick(finding, "line", &line)
			pick(finding, "severity", &severity)
			pick(finding, "message", &message)
			pick(finding, "fix", &fix)
			low := severity == "medium" || severity == "low"
			valid = valid && len(finding) == 5 && bounded(file, 1, 300) && line >= 1 && bounded(message, 1, 1000) && bounded(fix, 1, 1000) &&
				(low || (!out.approved && (severity == "critical" || severity == "high")))
			fmt.Fprintf(&report, "- %s:%d (%s): %s Suggested fix: %s\n", file, line, severity, message, fix)
		}
		out.findings = report.String()
	default:
		valid = false
	}
	if !valid {
		return roleOutput{}, errOutput
	}
	return out, nil
}

func pickNullable[T any](obj map[string]json.RawMessage, key string, target **T, valid *bool) {
	raw, ok := obj[key]
	if !ok || json.Unmarshal(raw, target) != nil {
		*valid = false
	}
}

func bounded(s string, min, max int) bool {
	n := utf8.RuneCountInString(s)
	return n >= min && n <= max && !strings.ContainsRune(s, 0)
}

func validStrings(v []string, min, max, length int) bool {
	if len(v) < min || len(v) > max {
		return false
	}
	for _, s := range v {
		if !bounded(s, 1, length) {
			return false
		}
	}
	return true
}
