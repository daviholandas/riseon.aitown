package dispatch

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/daviholandas/riseon.aitown/factory/schemas"
)

type jsonSchema struct {
	Title                string                `json:"title"`
	Description          string                `json:"description"`
	Type                 string                `json:"type"`
	AdditionalProperties *bool                 `json:"additionalProperties"`
	Required             []string              `json:"required"`
	Properties           map[string]jsonSchema `json:"properties"`
	Const                *string               `json:"const"`
	Enum                 []string              `json:"enum"`
	MinLength            *int                  `json:"minLength"`
	MaxLength            *int                  `json:"maxLength"`
	MinItems             *int                  `json:"minItems"`
	MaxItems             *int                  `json:"maxItems"`
	Minimum              *int                  `json:"minimum"`
	Pattern              string                `json:"pattern"`
	Items                *jsonSchema           `json:"items"`
	AnyOf                []jsonSchema          `json:"anyOf"`
	If                   *jsonSchema           `json:"if"`
	Then                 *jsonSchema           `json:"then"`
	Else                 *jsonSchema           `json:"else"`
	AllOf                []jsonSchema          `json:"allOf"`
}

type roleSchema struct {
	file     string
	raw      jsonSchema
	contract string
	patterns map[string]*regexp.Regexp
}

var (
	roleSchemaFiles = map[string]string{
		"lead":          "architect-lead.schema.json",
		"engineer":      "engineer.schema.json",
		"reviewer":      "reviewer.schema.json",
		"turn":          "lead-turn.schema.json",
		roleHousekeeper: "housekeeper.schema.json",
	}
	loadedSchemasOnce sync.Once
	loadedSchemas     map[string]*roleSchema
)

func getRoleSchema(role string) *roleSchema {
	loadedSchemasOnce.Do(func() {
		loadedSchemas = make(map[string]*roleSchema, len(roleSchemaFiles))
		for r, file := range roleSchemaFiles {
			data, err := schemas.FS.ReadFile(file)
			if err != nil {
				panic(fmt.Sprintf("embedded schema %s unavailable: %v", file, err))
			}
			var raw jsonSchema
			if err := json.Unmarshal(data, &raw); err != nil {
				panic(fmt.Sprintf("invalid embedded schema %s: %v", file, err))
			}
			rs := &roleSchema{
				file:     file,
				raw:      raw,
				contract: renderSchemaContract(withoutPlan(raw)),
				patterns: map[string]*regexp.Regexp{},
			}
			compileSchemaPatterns("", raw, rs.patterns)
			loadedSchemas[r] = rs
		}
	})
	return loadedSchemas[role]
}

// withoutPlan is the contract without the division fields, which only the prompt of the agent runtime offers.
func withoutPlan(s jsonSchema) jsonSchema {
	s.Properties = maps.Clone(s.Properties)
	delete(s.Properties, "plan")
	delete(s.Properties, "division_reason")
	return s
}

func compileSchemaPatterns(prefix string, s jsonSchema, out map[string]*regexp.Regexp) {
	if s.Pattern != "" {
		out[prefix] = regexp.MustCompile(s.Pattern)
	}
	for _, branch := range s.AnyOf {
		if branch.Pattern != "" {
			out[prefix] = regexp.MustCompile(branch.Pattern)
		}
	}
	for name, prop := range s.Properties {
		path := name
		if prefix != "" {
			path = prefix + "." + name
		}
		compileSchemaPatterns(path, prop, out)
	}
	if s.Items != nil {
		compileSchemaPatterns(prefix+"[]", *s.Items, out)
	}
}

func orderedPropertyNames(s jsonSchema) []string {
	seen := map[string]bool{}
	var names []string
	for _, name := range s.Required {
		if _, ok := s.Properties[name]; ok && !seen[name] {
			names = append(names, name)
			seen[name] = true
		}
	}
	var extra []string
	for name := range s.Properties {
		if !seen[name] {
			extra = append(extra, name)
		}
	}
	slices.Sort(extra)
	return append(names, extra...)
}

func renderSchemaContract(s jsonSchema) string {
	var b strings.Builder
	b.WriteString("Output contract (return only one JSON object matching this exact contract, with no markdown fences or extra text):\n")
	if s.AdditionalProperties != nil && !*s.AdditionalProperties {
		b.WriteString("- Closed object: every required field must be present; no additional fields are allowed.\n")
	}
	for _, name := range orderedPropertyNames(s) {
		prop := s.Properties[name]
		req := ""
		if slices.Contains(s.Required, name) {
			req = " (required)"
		}
		desc := ""
		if prop.Description != "" {
			desc = " — " + prop.Description
		}
		fmt.Fprintf(&b, "- %s: %s%s%s\n", name, describeSchema(prop), req, desc)
	}
	var rules []string
	if s.If != nil {
		rules = append(rules, describeConditional(s))
	}
	for _, sub := range s.AllOf {
		if sub.If != nil {
			rules = append(rules, describeConditional(sub))
		}
	}
	if len(rules) > 0 {
		b.WriteString("Conditional rules:\n")
		for _, rule := range rules {
			fmt.Fprintf(&b, "- %s\n", rule)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func describeSchema(s jsonSchema) string {
	if s.Const != nil {
		var str string
		if json.Unmarshal([]byte(*s.Const), &str) == nil {
			return fmt.Sprintf("string, must equal %q", str)
		}
		return "must equal " + *s.Const
	}
	if len(s.Enum) > 0 {
		quoted := make([]string, len(s.Enum))
		for i, v := range s.Enum {
			quoted[i] = fmt.Sprintf("%q", v)
		}
		return "string, one of: " + strings.Join(quoted, ", ")
	}
	if len(s.AnyOf) > 0 {
		parts := make([]string, 0, len(s.AnyOf))
		for _, branch := range s.AnyOf {
			parts = append(parts, describeSchema(branch))
		}
		return strings.Join(parts, " or ")
	}
	switch s.Type {
	case "string":
		var constraints []string
		if s.MinLength != nil {
			constraints = append(constraints, fmt.Sprintf("min %d chars", *s.MinLength))
		}
		if s.MaxLength != nil {
			constraints = append(constraints, fmt.Sprintf("max %d chars", *s.MaxLength))
		}
		if s.Pattern != "" {
			constraints = append(constraints, fmt.Sprintf("pattern %s", s.Pattern))
		}
		if len(constraints) == 0 {
			return "string"
		}
		return "string (" + strings.Join(constraints, ", ") + ")"
	case "integer":
		if s.Minimum != nil {
			return fmt.Sprintf("integer (min %d)", *s.Minimum)
		}
		return "integer"
	case "boolean":
		return "boolean"
	case "null":
		return "null"
	case "array":
		var constraints []string
		if s.MinItems != nil {
			constraints = append(constraints, fmt.Sprintf("min %d items", *s.MinItems))
		}
		if s.MaxItems != nil {
			constraints = append(constraints, fmt.Sprintf("max %d items", *s.MaxItems))
		}
		head := "array"
		if len(constraints) > 0 {
			head += " (" + strings.Join(constraints, ", ") + ")"
		}
		if s.Items != nil {
			return head + " of " + describeSchema(*s.Items)
		}
		return head
	case "object":
		var fields []string
		for _, name := range orderedPropertyNames(s) {
			req := ""
			if slices.Contains(s.Required, name) {
				req = " required"
			}
			fields = append(fields, fmt.Sprintf("%s: %s%s", name, describeSchema(s.Properties[name]), req))
		}
		closed := ""
		if s.AdditionalProperties != nil && !*s.AdditionalProperties {
			closed = "closed "
		}
		return closed + "object {" + strings.Join(fields, "; ") + "}"
	default:
		return "value"
	}
}

func describeConditional(s jsonSchema) string {
	var b strings.Builder
	b.WriteString("If ")
	b.WriteString(describeClause(*s.If))
	if s.Then != nil {
		b.WriteString(", then ")
		b.WriteString(describeClause(*s.Then))
	}
	if s.Else != nil {
		b.WriteString("; else ")
		b.WriteString(describeClause(*s.Else))
	}
	b.WriteString(".")
	return b.String()
}

func describeClause(s jsonSchema) string {
	var parts []string
	names := make([]string, 0, len(s.Properties))
	for name := range s.Properties {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		p := s.Properties[name]
		switch {
		case p.Const != nil:
			parts = append(parts, fmt.Sprintf("%s is %s", name, *p.Const))
		case p.Type == "null":
			parts = append(parts, fmt.Sprintf("%s must be null", name))
		case p.Type == "string" && p.MinLength != nil:
			parts = append(parts, fmt.Sprintf("%s is string (min %d chars)", name, *p.MinLength))
		case p.Type == "string":
			parts = append(parts, fmt.Sprintf("%s is string", name))
		case p.MinItems != nil:
			parts = append(parts, fmt.Sprintf("%s has at least %d item(s)", name, *p.MinItems))
		case p.Items != nil && p.Items.Properties != nil:
			for subName, sub := range p.Items.Properties {
				if len(sub.Enum) > 0 {
					quoted := make([]string, len(sub.Enum))
					for i, v := range sub.Enum {
						quoted[i] = fmt.Sprintf("%q", v)
					}
					parts = append(parts, fmt.Sprintf("every %s[].%s must be one of: %s", name, subName, strings.Join(quoted, ", ")))
				}
			}
		default:
			if strings.HasPrefix(describeSchema(p), "value") && p.MinItems == nil {
				parts = append(parts, name+" matches schema constraint")
			} else {
				parts = append(parts, fmt.Sprintf("%s is %s", name, describeSchema(p)))
			}
		}
	}
	return strings.Join(parts, " and ")
}

// UnmarshalJSON keeps JSON-schema const values (strings or booleans) intact.
func (s *jsonSchema) UnmarshalJSON(data []byte) error {
	type alias jsonSchema
	var raw struct {
		alias
		Const json.RawMessage `json:"const"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*s = jsonSchema(raw.alias)
	if len(raw.Const) > 0 {
		trimmed := strings.TrimSpace(string(raw.Const))
		s.Const = &trimmed
	}
	return nil
}

func schemaConstString(s jsonSchema) string {
	if s.Const == nil {
		return ""
	}
	var out string
	if json.Unmarshal([]byte(*s.Const), &out) == nil {
		return out
	}
	return *s.Const
}

func schemaStringBounds(s jsonSchema) (minLen, maxLen int) {
	if s.MinLength != nil {
		minLen = *s.MinLength
	}
	if s.MaxLength != nil {
		maxLen = *s.MaxLength
	}
	for _, b := range s.AnyOf {
		if b.Type == "string" {
			if b.MinLength != nil {
				minLen = *b.MinLength
			}
			if b.MaxLength != nil {
				maxLen = *b.MaxLength
			}
		}
	}
	return minLen, maxLen
}

func schemaArrayBounds(s jsonSchema) (minItems, maxItems int) {
	if s.MinItems != nil {
		minItems = *s.MinItems
	}
	if s.MaxItems != nil {
		maxItems = *s.MaxItems
	}
	return minItems, maxItems
}

func schemaAllowedSeveritiesWhenApproved(s jsonSchema) []string {
	if s.Then == nil {
		return nil
	}
	f, ok := s.Then.Properties["findings"]
	if !ok || f.Items == nil {
		return nil
	}
	sev, ok := f.Items.Properties["severity"]
	if !ok {
		return nil
	}
	return sev.Enum
}
