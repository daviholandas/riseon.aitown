package dispatch

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

const maxRunProblems = 20

type leadOutput struct {
	Summary            string
	Spec               *string
	Criteria           []string
	Questions          []string
	Readiness          *board.ReadinessCheck
	ReadinessQuestions []board.ReadinessQuestion
	Sensitive          bool
	Reasons            []string
	DivisionReason     string
	HasDivisionReason  bool
	Plan               *planSpec
	HasPlan            bool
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
	if len(o.Reasons) > 0 {
		body += "\n## Sensitive paths and risks\n"
		for _, v := range o.Reasons {
			body += "- " + v + "\n"
		}
	}
	if o.HasDivisionReason && strings.TrimSpace(o.DivisionReason) != "" {
		body += divisionSection(o.DivisionReason)
	}
	if dividesWork(o.Plan) {
		body += o.Plan.section()
	}
	return body
}

type roleOutput struct {
	summary       string
	lead          leadOutput
	blocked       bool
	blockedReason string
	risks         []string
	testsRun      []board.RunTest
	approved      bool
	findings      string
	findingCounts map[string]int
	actions       []board.LeadAction
}

type problemList []board.RunProblem

func (p *problemList) add(field, problem string) {
	if len(*p) >= maxRunProblems {
		return
	}
	*p = append(*p, board.RunProblem{Field: field, Problem: problem})
}

func jsonTypePT(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "vazio"
	}
	switch trimmed[0] {
	case 'n':
		return "nulo"
	case 't', 'f':
		return "booleano"
	case '"':
		return "texto"
	case '[':
		return "lista"
	case '{':
		return "objeto"
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		if bytes.ContainsAny(trimmed, ".eE") {
			return "número decimal"
		}
		return "número inteiro"
	default:
		return "valor inválido"
	}
}

func formatOutputRejection(role string, problems []board.RunProblem) string {
	label := map[string]string{"lead": "Lead", "engineer": "Engineer", "reviewer": "Reviewer", "turn": "Lead"}[role]
	if label == "" {
		label = "papel"
	}
	if len(problems) == 0 {
		return "A resposta do " + label + " foi recusada: formato inválido."
	}
	first := problems[0]
	if first.Field == "$" {
		return "A resposta do " + label + " foi recusada: " + first.Problem + "."
	}
	return "A resposta do " + label + " foi recusada: " + first.Field + " " + first.Problem + "."
}

// unwrapJSONFence extracts the inner text when the entire answer is a single
// Markdown code fence (```json ... ``` or ``` ... ```). Any text outside the
// fence is left untouched so decodeRootObject rejects it with the normal error.
func unwrapJSONFence(trimmed string) string {
	if !strings.HasPrefix(trimmed, "```") {
		return trimmed
	}
	firstNL := strings.IndexByte(trimmed, '\n')
	if firstNL == -1 {
		return trimmed
	}
	header := strings.TrimRight(trimmed[:firstNL], " \t\r")
	if header != "```" && !strings.EqualFold(header, "```json") {
		return trimmed
	}
	rest := trimmed[firstNL+1:]
	if !strings.HasSuffix(rest, "\n```") {
		return trimmed
	}
	inner := rest[:len(rest)-len("\n```")]
	if strings.HasSuffix(inner, "\r") {
		inner = inner[:len(inner)-1]
	}
	return inner
}

func decodeRootObject(raw string) (map[string]json.RawMessage, *board.RunProblem) {
	if !utf8.ValidString(raw) {
		return nil, &board.RunProblem{Field: "$", Problem: "não é texto UTF-8 válido"}
	}
	trimmed := strings.TrimSpace(unwrapJSONFence(strings.TrimSpace(raw)))
	if trimmed == "" {
		return nil, &board.RunProblem{Field: "$", Problem: "resposta vazia; esperado um objeto JSON"}
	}
	var token json.RawMessage
	dec := json.NewDecoder(strings.NewReader(trimmed))
	if err := dec.Decode(&token); err != nil {
		return nil, &board.RunProblem{Field: "$", Problem: "não é um JSON válido"}
	}
	var trailing json.RawMessage
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, &board.RunProblem{Field: "$", Problem: "há texto extra após o objeto JSON"}
	}
	if t := jsonTypePT(token); t != "objeto" {
		return nil, &board.RunProblem{Field: "$", Problem: fmt.Sprintf("esperado objeto JSON, recebido %s", t)}
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(token, &obj); err != nil {
		return nil, &board.RunProblem{Field: "$", Problem: "não é um JSON válido"}
	}
	return obj, nil
}

func checkExtraFields(path string, obj map[string]json.RawMessage, schema jsonSchema, problems *problemList) {
	if schema.AdditionalProperties == nil || *schema.AdditionalProperties {
		return
	}
	extra := 0
	for key := range obj {
		if _, ok := schema.Properties[key]; !ok {
			extra++
		}
	}
	if extra > 0 {
		if extra == 1 {
			problems.add(path, "há 1 campo não permitido pelo contrato")
		} else {
			problems.add(path, fmt.Sprintf("há %d campos não permitidos pelo contrato", extra))
		}
	}
}

func fieldPath(prefix, name string) string {
	if prefix == "" || prefix == "$" {
		return name
	}
	return prefix + "." + name
}

func requireField(obj map[string]json.RawMessage, prefix, key string, problems *problemList) (json.RawMessage, bool) {
	raw, ok := obj[key]
	if !ok {
		problems.add(fieldPath(prefix, key), "campo obrigatório ausente")
		return nil, false
	}
	return raw, true
}

func checkStringBounds(field, value string, minLen, maxLen int, problems *problemList) bool {
	if strings.ContainsRune(value, 0) {
		problems.add(field, "contém caractere nulo inválido")
		return false
	}
	n := utf8.RuneCountInString(value)
	if n < minLen {
		problems.add(field, fmt.Sprintf("tem %d caractere(s); o mínimo é %d", n, minLen))
		return false
	}
	if maxLen > 0 && n > maxLen {
		problems.add(field, fmt.Sprintf("tem %d caracteres; o máximo é %d", n, maxLen))
		return false
	}
	return true
}

func parseString(obj map[string]json.RawMessage, prefix, key string, prop jsonSchema, problems *problemList) (string, bool) {
	raw, ok := requireField(obj, prefix, key, problems)
	if !ok {
		return "", false
	}
	field := fieldPath(prefix, key)
	if t := jsonTypePT(raw); t != "texto" {
		problems.add(field, fmt.Sprintf("esperado texto, recebido %s", t))
		return "", false
	}
	var val string
	if err := json.Unmarshal(raw, &val); err != nil {
		problems.add(field, "não é um texto JSON válido")
		return "", false
	}
	minLen, maxLen := schemaStringBounds(prop)
	if !checkStringBounds(field, val, minLen, maxLen, problems) {
		return val, false
	}
	return val, true
}

func parseNullableString(obj map[string]json.RawMessage, prefix, key string, prop jsonSchema, rs *roleSchema, problems *problemList) (*string, bool) {
	raw, ok := requireField(obj, prefix, key, problems)
	if !ok {
		return nil, false
	}
	field := fieldPath(prefix, key)
	t := jsonTypePT(raw)
	if t == "nulo" {
		return nil, true
	}
	if t != "texto" {
		problems.add(field, fmt.Sprintf("esperado texto ou null, recebido %s", t))
		return nil, false
	}
	var val string
	if err := json.Unmarshal(raw, &val); err != nil {
		problems.add(field, "não é um texto JSON válido")
		return nil, false
	}
	minLen, maxLen := schemaStringBounds(prop)
	if !checkStringBounds(field, val, minLen, maxLen, problems) {
		return &val, false
	}
	if pat := rs.patterns[key]; pat != nil && !pat.MatchString(val) {
		problems.add(field, fmt.Sprintf("formato inválido; esperado o padrão %s", pat.String()))
		return &val, false
	}
	return &val, true
}

func parseBool(obj map[string]json.RawMessage, prefix, key string, problems *problemList) (bool, bool) {
	raw, ok := requireField(obj, prefix, key, problems)
	if !ok {
		return false, false
	}
	field := fieldPath(prefix, key)
	if t := jsonTypePT(raw); t != "booleano" {
		problems.add(field, fmt.Sprintf("esperado booleano, recebido %s", t))
		return false, false
	}
	var val bool
	if err := json.Unmarshal(raw, &val); err != nil {
		problems.add(field, "esperado booleano")
		return false, false
	}
	return val, true
}

func parseInt(obj map[string]json.RawMessage, prefix, key string, prop jsonSchema, problems *problemList) (int, bool) {
	raw, ok := requireField(obj, prefix, key, problems)
	if !ok {
		return 0, false
	}
	field := fieldPath(prefix, key)
	t := jsonTypePT(raw)
	if t != "número inteiro" {
		problems.add(field, fmt.Sprintf("esperado número inteiro, recebido %s", t))
		return 0, false
	}
	val, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		problems.add(field, "número inteiro inválido ou fora do intervalo suportado")
		return 0, false
	}
	if prop.Minimum != nil && val < *prop.Minimum {
		problems.add(field, fmt.Sprintf("valor %d menor que o mínimo permitido (%d)", val, *prop.Minimum))
		return val, false
	}
	return val, true
}

func parseStringArray(obj map[string]json.RawMessage, prefix, key string, prop jsonSchema, problems *problemList) ([]string, bool) {
	raw, ok := requireField(obj, prefix, key, problems)
	if !ok {
		return nil, false
	}
	field := fieldPath(prefix, key)
	if t := jsonTypePT(raw); t != "lista" {
		problems.add(field, fmt.Sprintf("esperado lista, recebido %s", t))
		return nil, false
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		problems.add(field, "lista JSON inválida")
		return nil, false
	}
	valid := true
	minItems, maxItems := schemaArrayBounds(prop)
	if len(items) < minItems {
		problems.add(field, fmt.Sprintf("tem %d item(ns); o mínimo é %d", len(items), minItems))
		valid = false
	}
	if maxItems > 0 && len(items) > maxItems {
		problems.add(field, fmt.Sprintf("tem %d itens; o máximo é %d", len(items), maxItems))
		valid = false
	}
	var itemMin, itemMax int
	if prop.Items != nil {
		itemMin, itemMax = schemaStringBounds(*prop.Items)
	}
	out := make([]string, 0, len(items))
	for i, item := range items {
		itemField := fmt.Sprintf("%s[%d]", field, i)
		if t := jsonTypePT(item); t != "texto" {
			problems.add(itemField, fmt.Sprintf("esperado texto, recebido %s", t))
			valid = false
			continue
		}
		var s string
		if err := json.Unmarshal(item, &s); err != nil {
			problems.add(itemField, "não é um texto JSON válido")
			valid = false
			continue
		}
		if !checkStringBounds(itemField, s, itemMin, itemMax, problems) {
			valid = false
		}
		out = append(out, s)
	}
	return out, valid
}

func parseObjectArray(obj map[string]json.RawMessage, prefix, key string, prop jsonSchema, problems *problemList) ([]map[string]json.RawMessage, bool) {
	raw, ok := requireField(obj, prefix, key, problems)
	if !ok {
		return nil, false
	}
	field := fieldPath(prefix, key)
	if t := jsonTypePT(raw); t != "lista" {
		problems.add(field, fmt.Sprintf("esperado lista, recebido %s", t))
		return nil, false
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		problems.add(field, "lista JSON inválida")
		return nil, false
	}
	valid := true
	minItems, maxItems := schemaArrayBounds(prop)
	if len(items) < minItems {
		problems.add(field, fmt.Sprintf("tem %d item(ns); o mínimo é %d", len(items), minItems))
		valid = false
	}
	if maxItems > 0 && len(items) > maxItems {
		problems.add(field, fmt.Sprintf("tem %d itens; o máximo é %d", len(items), maxItems))
		valid = false
	}
	out := make([]map[string]json.RawMessage, 0, len(items))
	for i, item := range items {
		itemField := fmt.Sprintf("%s[%d]", field, i)
		if t := jsonTypePT(item); t != "objeto" {
			problems.add(itemField, fmt.Sprintf("esperado objeto JSON, recebido %s", t))
			valid = false
			out = append(out, nil)
			continue
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(item, &m); err != nil {
			problems.add(itemField, "objeto JSON inválido")
			valid = false
			out = append(out, nil)
			continue
		}
		out = append(out, m)
	}
	return out, valid
}

// parseRoleOutput validates the role's final JSON answer against the embedded
// schema in factory/schemas/*.schema.json and returns plain pt-BR problems
// without echoing raw model text.
func parseRoleOutput(role, raw string) (roleOutput, []board.RunProblem) {
	var out roleOutput
	rs := getRoleSchema(role)
	if rs == nil {
		return out, []board.RunProblem{{Field: "$", Problem: "papel desconhecido"}}
	}
	obj, rootProblem := decodeRootObject(raw)
	if rootProblem != nil {
		return out, []board.RunProblem{*rootProblem}
	}
	var problems problemList
	props := rs.raw.Properties
	wantRole := schemaConstString(props["role"])
	if rawRole, ok := requireField(obj, "$", "role", &problems); ok {
		if t := jsonTypePT(rawRole); t != "texto" {
			problems.add("role", fmt.Sprintf("esperado \"%s\", recebido %s", wantRole, t))
		} else {
			var declared string
			if err := json.Unmarshal(rawRole, &declared); err != nil || declared != wantRole {
				problems.add("role", fmt.Sprintf("esperado \"%s\", recebido outro valor", wantRole))
			}
		}
	}
	out.summary, _ = parseString(obj, "$", "summary", props["summary"], &problems)

	switch role {
	case "lead":
		o := &out.lead
		o.Summary = out.summary
		path, pathOK := parseNullableString(obj, "$", "spec_path", props["spec_path"], rs, &problems)
		spec, specOK := parseNullableString(obj, "$", "spec_markdown", props["spec_markdown"], rs, &problems)
		o.Spec = spec
		o.Criteria, _ = parseStringArray(obj, "$", "acceptance_criteria", props["acceptance_criteria"], &problems)
		o.Questions, _ = parseStringArray(obj, "$", "owner_questions", props["owner_questions"], &problems)
		if rawReadiness, ok := requireField(obj, "$", "readiness", &problems); ok {
			o.Readiness, o.ReadinessQuestions = parseReadiness(rawReadiness, props["readiness"], &problems)
		}
		sensitive, sensOK := parseBool(obj, "$", "sensitive", &problems)
		o.Sensitive = sensitive
		o.Reasons, _ = parseStringArray(obj, "$", "sensitive_reasons", props["sensitive_reasons"], &problems)
		if _, set := obj["division_reason"]; set {
			o.HasDivisionReason = true
			o.DivisionReason, _ = parseString(obj, "$", "division_reason", props["division_reason"], &problems)
		}
		if raw, set := obj["plan"]; set {
			o.HasPlan = true
			o.Plan = parsePlan(raw, props["plan"], &problems)
		}
		if pathOK && specOK {
			if path != nil && spec == nil {
				problems.add("spec_markdown", "obrigatório quando spec_path está preenchido")
			} else if path == nil && spec != nil {
				problems.add("spec_path", "obrigatório quando spec_markdown está preenchido")
			}
		}
		if sensOK && sensitive && len(o.Reasons) == 0 {
			problems.add("sensitive_reasons", "obrigatório informar pelo menos 1 item quando sensitive é true")
		}
		checkExtraFields("$", obj, rs.raw, &problems)
	case "turn":
		out.actions = parseActions(obj, props["actions"], &problems)
		checkExtraFields("$", obj, rs.raw, &problems)
	case "engineer":
		testsProp := props["tests_run"]
		tests, _ := parseObjectArray(obj, "$", "tests_run", testsProp, &problems)
		if testsProp.Items != nil {
			itemProps := testsProp.Items.Properties
			for i, test := range tests {
				if test == nil {
					continue
				}
				prefix := fmt.Sprintf("tests_run[%d]", i)
				command, _ := parseString(test, prefix, "command", itemProps["command"], &problems)
				passed, _ := parseBool(test, prefix, "passed", &problems)
				details, _ := parseString(test, prefix, "details", itemProps["details"], &problems)
				out.testsRun = append(out.testsRun, board.RunTest{Command: command, Passed: passed, Details: details})
				checkExtraFields(prefix, test, *testsProp.Items, &problems)
			}
		}
		out.risks, _ = parseStringArray(obj, "$", "risks", props["risks"], &problems)
		blocked, blockedOK := parseBool(obj, "$", "blocked", &problems)
		out.blocked = blocked
		reason, reasonOK := parseNullableString(obj, "$", "blocked_reason", props["blocked_reason"], rs, &problems)
		if reason != nil {
			out.blockedReason = *reason
		}
		if blockedOK && reasonOK {
			if blocked && reason == nil {
				problems.add("blocked_reason", "obrigatório quando blocked é true")
			} else if !blocked && reason != nil {
				problems.add("blocked_reason", "deve ser null quando blocked é false")
			}
		}
		checkExtraFields("$", obj, rs.raw, &problems)
	case "reviewer":
		approved, approvedOK := parseBool(obj, "$", "approved", &problems)
		out.approved = approved
		findingsProp := props["findings"]
		findings, _ := parseObjectArray(obj, "$", "findings", findingsProp, &problems)
		allowedWhenApproved := schemaAllowedSeveritiesWhenApproved(rs.raw)
		var report strings.Builder
		if findingsProp.Items != nil {
			itemProps := findingsProp.Items.Properties
			sevEnum := itemProps["severity"].Enum
			for i, finding := range findings {
				if finding == nil {
					continue
				}
				prefix := fmt.Sprintf("findings[%d]", i)
				file, _ := parseString(finding, prefix, "file", itemProps["file"], &problems)
				line, _ := parseInt(finding, prefix, "line", itemProps["line"], &problems)
				sev, sevOK := parseString(finding, prefix, "severity", itemProps["severity"], &problems)
				if sevOK && !slices.Contains(sevEnum, sev) {
					problems.add(prefix+".severity", "valor inválido; esperado um de: "+strings.Join(sevEnum, ", "))
				} else if sevOK && approvedOK && approved && !slices.Contains(allowedWhenApproved, sev) {
					problems.add(prefix+".severity", "não pode ser critical ou high quando approved é true")
				} else if sevOK {
					if out.findingCounts == nil {
						out.findingCounts = map[string]int{}
					}
					out.findingCounts[sev]++
				}
				message, _ := parseString(finding, prefix, "message", itemProps["message"], &problems)
				fix, _ := parseString(finding, prefix, "fix", itemProps["fix"], &problems)
				checkExtraFields(prefix, finding, *findingsProp.Items, &problems)
				fmt.Fprintf(&report, "- %s:%d (%s): %s Suggested fix: %s\n", file, line, sev, message, fix)
			}
		}
		out.findings = report.String()
		checkExtraFields("$", obj, rs.raw, &problems)
	}
	if len(problems) > 0 {
		return roleOutput{}, problems
	}
	return out, nil
}
