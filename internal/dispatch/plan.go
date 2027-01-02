package dispatch

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

// The plan of a task (docs/v2/orchestration.md): the Lead writes it in its answer, the factory checks it with fixed
// rules and writes it in the specification, and the owner approves it with the digest of the issue.

// planSpec is the plan as the Lead wrote it.
type planSpec struct {
	Contract string           `json:"contract"`
	Parts    []board.PartSpec `json:"parts"`
}

var partIDPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,23}$`)

// objectBranch is the object alternative of a schema that also accepts null.
func objectBranch(s jsonSchema) jsonSchema {
	for _, branch := range s.AnyOf {
		if branch.Type == "object" {
			return branch
		}
	}
	return s
}

func parsePlan(raw json.RawMessage, prop jsonSchema, problems *problemList) *planSpec {
	obj, ok := parseOptionalObject(raw, "plan", problems)
	if !ok {
		return nil
	}
	schema := objectBranch(prop)
	p := &planSpec{}
	p.Contract, _ = parseString(obj, "plan", "contract", schema.Properties["contract"], problems)
	p.Parts = parseParts(obj, "plan", schema.Properties["parts"], problems)
	checkExtraFields("plan", obj, schema, problems)
	return p
}

// parseOptionalObject reads a value that is an object or null.
func parseOptionalObject(raw json.RawMessage, field string, problems *problemList) (map[string]json.RawMessage, bool) {
	switch t := jsonTypePT(raw); t {
	case "nulo":
		return nil, false
	case "objeto":
	default:
		problems.add(field, fmt.Sprintf("esperado objeto ou null, recebido %s", t))
		return nil, false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		problems.add(field, "objeto JSON inválido")
		return nil, false
	}
	return obj, true
}

// parseParts reads the "parts" list of a plan or of an action of the Lead.
func parseParts(obj map[string]json.RawMessage, prefix string, prop jsonSchema, problems *problemList) []board.PartSpec {
	items, _ := parseObjectArray(obj, prefix, "parts", prop, problems)
	if prop.Items == nil {
		return nil
	}
	props := prop.Items.Properties
	var out []board.PartSpec
	for i, item := range items {
		if item == nil {
			continue
		}
		at := fmt.Sprintf("%s.parts[%d]", prefix, i)
		var p board.PartSpec
		var ok bool
		if p.ID, ok = parseString(item, at, "id", props["id"], problems); ok && !partIDPattern.MatchString(p.ID) {
			problems.add(at+".id", "formato inválido; esperado o padrão "+partIDPattern.String())
		}
		p.Title, _ = parseString(item, at, "title", props["title"], problems)
		p.Task, _ = parseString(item, at, "task", props["task"], problems)
		p.Files, _ = parseStringArray(item, at, "files", props["files"], problems)
		p.Acceptance, _ = parseStringArray(item, at, "acceptance", props["acceptance"], problems)
		p.DependsOn, _ = parseStringArray(item, at, "depends_on", props["depends_on"], problems)
		if raw, ok := requireField(item, at, "agent", problems); ok {
			p.Agent = parseAgent(raw, at+".agent", props["agent"], problems)
		}
		budget, _ := parseInt(item, at, "token_budget", props["token_budget"], problems)
		p.TokenBudget = int64(budget)
		checkExtraFields(at, item, *prop.Items, problems)
		out = append(out, p)
	}
	return out
}

func parseAgent(raw json.RawMessage, field string, prop jsonSchema, problems *problemList) *board.Agent {
	obj, ok := parseOptionalObject(raw, field, problems)
	if !ok {
		return nil
	}
	schema := objectBranch(prop)
	a := &board.Agent{}
	a.CLI, _ = parseString(obj, field, "cli", schema.Properties["cli"], problems)
	for name, into := range map[string]*string{"provider": &a.Provider, "model": &a.Model} {
		if _, set := obj[name]; set {
			*into, _ = parseString(obj, field, name, schema.Properties[name], problems)
		}
	}
	checkExtraFields(field, obj, schema, problems)
	return a
}

// partAgent is the entry of the queue for the agent of a plan. An empty provider of a CLI that has only one is that
// one, and an empty model is the default of the CLI.
func partAgent(a board.Agent) (AgentEntry, error) {
	e := AgentEntry{CLI: a.CLI, Provider: a.Provider, Model: a.Model}
	// A plan the owner approved before pi replaced omp still says omp.
	if e.CLI == cliBeforePi {
		e.CLI = cliPi
	}
	if allowed := allowedAgentProviders("engineer", e.CLI); e.Provider == "" && len(allowed) == 1 {
		e.Provider = allowed[0]
	}
	return e, validateAgentEntry("engineer", e)
}

// checkParts applies the rules of the plan to the whole set of parts of a task. It fills the provider of an agent
// that left it out.
func checkParts(parts []board.PartSpec) []board.RunProblem {
	var problems problemList
	byID := map[string]int{}
	for i, p := range parts {
		if _, repeated := byID[p.ID]; repeated {
			problems.add(fmt.Sprintf("plan.parts[%d].id", i), "repete o id de outra parte")
		}
		// A message names its target by these words.
		if slices.Contains([]string{toEngineer, toLead, fromOwner}, p.ID) {
			problems.add(fmt.Sprintf("plan.parts[%d].id", i), "é um nome reservado")
		}
		byID[p.ID] = i
	}
	for i := range parts {
		p := &parts[i]
		at := fmt.Sprintf("plan.parts[%d]", i)
		seen := map[string]bool{}
		for _, dep := range p.DependsOn {
			switch _, known := byID[dep]; {
			case !known:
				problems.add(at+".depends_on", "cita uma parte que não existe")
			case dep == p.ID:
				problems.add(at+".depends_on", "cita a própria parte")
			case seen[dep]:
				problems.add(at+".depends_on", "repete uma parte")
			}
			seen[dep] = true
		}
		if p.Agent != nil {
			e, err := partAgent(*p.Agent)
			if err != nil {
				problems.add(at+".agent", "não é permitido para o Engineer")
			}
			p.Agent = &board.Agent{CLI: e.CLI, Provider: e.Provider, Model: e.Model}
		}
		for n, file := range p.Files {
			name := strings.TrimSuffix(file, "/")
			if !safeTreePath(name) || protected(name) || strings.ContainsAny(name, "<>`|") {
				problems.add(fmt.Sprintf("%s.files[%d]", at, n), "não é um caminho permitido no repositório")
			}
		}
		for _, text := range append([]string{p.Title, p.Task}, p.Acceptance...) {
			if strings.Contains(text, "<!--") {
				problems.add(at, "não pode conter comentário HTML")
				break
			}
		}
	}
	if len(problems) > 0 {
		return problems
	}
	before, cycle := partOrder(parts)
	if cycle {
		return []board.RunProblem{{Field: "plan.parts", Problem: "as dependências formam um ciclo"}}
	}
	for i, a := range parts {
		for _, b := range parts[i+1:] {
			if before[a.ID][b.ID] || before[b.ID][a.ID] {
				continue
			}
			for _, file := range a.Files {
				if !isGlob(file) && slices.ContainsFunc(b.Files, func(other string) bool {
					return strings.TrimSuffix(other, "/") == strings.TrimSuffix(file, "/")
				}) {
					problems.add("plan.parts", fmt.Sprintf("as partes %s e %s rodam juntas e citam o mesmo arquivo", a.ID, b.ID))
					break
				}
			}
		}
	}
	return problems
}

// partOrder gives, for each part, every part that has to be joined before it.
func partOrder(parts []board.PartSpec) (map[string]map[string]bool, bool) {
	before := map[string]map[string]bool{}
	for len(before) < len(parts) {
		grew := false
		for _, p := range parts {
			if before[p.ID] != nil || slices.ContainsFunc(p.DependsOn, func(dep string) bool { return before[dep] == nil }) {
				continue
			}
			all := map[string]bool{}
			for _, dep := range p.DependsOn {
				all[dep] = true
				for id := range before[dep] {
					all[id] = true
				}
			}
			before[p.ID], grew = all, true
		}
		if !grew {
			return before, true
		}
	}
	return before, false
}

// checkBudgets refuses budgets above what is left of the task.
func checkBudgets(budgets []int64, left int64) []board.RunProblem {
	rest := left
	for _, b := range budgets {
		if rest -= min(b, left+1); rest < 0 {
			return []board.RunProblem{{Field: "plan.parts", Problem: fmt.Sprintf("a soma de token_budget passa dos %d tokens que restam à tarefa", max(left, 0))}}
		}
	}
	return nil
}

// checkLeadPlanLocked checks the division reason and the plan in the answer of the Lead. Without the agent runtime
// neither field is part of the contract.
func (s *Service) checkLeadPlanLocked(r *record, o leadOutput) []board.RunProblem {
	if !s.agentMode() {
		extra := 0
		if o.HasPlan {
			extra++
		}
		if o.HasDivisionReason {
			extra++
		}
		if extra == 1 {
			return []board.RunProblem{{Field: "$", Problem: "há 1 campo não permitido pelo contrato"}}
		}
		if extra > 1 {
			return []board.RunProblem{{Field: "$", Problem: fmt.Sprintf("há %d campos não permitidos pelo contrato", extra)}}
		}
		return nil
	}
	if !o.HasDivisionReason {
		return []board.RunProblem{{Field: "division_reason", Problem: "campo obrigatório ausente"}}
	}
	if strings.TrimSpace(o.DivisionReason) == "" {
		return []board.RunProblem{{Field: "division_reason", Problem: "tem 0 caractere(s); o mínimo é 1"}}
	}
	texts := append([]string{o.Summary, o.DivisionReason}, o.Criteria...)
	texts = append(append(texts, o.Questions...), o.Reasons...)
	if o.Spec != nil {
		texts = append(texts, *o.Spec)
	}
	if slices.ContainsFunc(texts, hasSpecBlockMarker) {
		return []board.RunProblem{{Field: "$", Problem: "não pode conter os marcadores do bloco do plano"}}
	}
	if strings.Contains(o.DivisionReason, "<!--") {
		return []board.RunProblem{{Field: "division_reason", Problem: "não pode conter comentário HTML"}}
	}
	if r.divisionMode() == board.DivisionSingle && o.Plan != nil {
		return []board.RunProblem{{Field: "plan", Problem: "deve ser null quando o dono escolheu um agente só"}}
	}
	if !dividesWork(o.Plan) {
		return nil
	}
	if strings.Contains(o.Plan.Contract, "<!--") {
		return []board.RunProblem{{Field: "plan.contract", Problem: "não pode conter comentário HTML"}}
	}
	if problems := checkParts(o.Plan.Parts); len(problems) > 0 {
		return problems
	}
	if problems := s.checkPartsAllowedLocked(r, o.Plan.Parts); len(problems) > 0 {
		return problems
	}
	budgets := make([]int64, len(o.Plan.Parts))
	for i, p := range o.Plan.Parts {
		budgets[i] = p.TokenBudget
	}
	if problems := checkBudgets(budgets, s.cfg.TaskTokenLimit-r.taskTokens(s.cfg.RunTokenReserve)); len(problems) > 0 {
		return problems
	}
	sensitive := o.Sensitive || r.isSensitive()
	if problems := s.checkReviewersLocked(r, s.plannedAuthorsLocked(r, o.Plan.Parts, sensitive), sensitive); len(problems) > 0 && s.someEngineerPassesLocked(r, sensitive) {
		return problems
	}
	return nil
}

// dividesWork reports a plan that changes the flow: one part is the work of one agent.
func dividesWork(p *planSpec) bool { return p != nil && len(p.Parts) > 1 }

func isGlob(pattern string) bool { return strings.ContainsAny(pattern, "*?") }

// fileMatches reports a file that a path, a directory or a glob of a part covers.
func fileMatches(pattern, name string) bool {
	var b strings.Builder
	b.WriteByte('^')
	rest := strings.TrimSuffix(pattern, "/")
	for rest != "" {
		switch {
		case strings.HasPrefix(rest, "**/"):
			b.WriteString("(?:.*/)?")
			rest = rest[3:]
		case strings.HasPrefix(rest, "**"):
			b.WriteString(".*")
			rest = rest[2:]
		case rest[0] == '*':
			b.WriteString("[^/]*")
			rest = rest[1:]
		case rest[0] == '?':
			b.WriteString("[^/]")
			rest = rest[1:]
		default:
			n := strings.IndexAny(rest, "*?")
			if n < 0 {
				n = len(rest)
			}
			b.WriteString(regexp.QuoteMeta(rest[:n]))
			rest = rest[n:]
		}
	}
	b.WriteString("(?:/.*)?$")
	re, err := regexp.Compile(b.String())
	return err == nil && re.MatchString(name)
}

// mayOverlap reports two entries of files that can cover the same file.
func mayOverlap(a, b string) bool {
	a, b = strings.TrimSuffix(a, "/"), strings.TrimSuffix(b, "/")
	switch {
	case !isGlob(a) && !isGlob(b):
		return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
	case !isGlob(a):
		return fileMatches(b, a) || strings.HasPrefix(b, a+"/")
	case !isGlob(b):
		return fileMatches(a, b) || strings.HasPrefix(a, b+"/")
	}
	// Two globs: only their fixed start and end can tell them apart.
	startA, startB := a[:strings.IndexAny(a, "*?")], b[:strings.IndexAny(b, "*?")]
	endA, endB := a[strings.LastIndexAny(a, "*?")+1:], b[strings.LastIndexAny(b, "*?")+1:]
	return (strings.HasPrefix(startA, startB) || strings.HasPrefix(startB, startA)) &&
		(strings.HasSuffix(endA, endB) || strings.HasSuffix(endB, endA))
}

const maxPlanWarnings = 20

// planWarnings are the files that parts which run together may both change.
func planWarnings(parts []board.PartSpec) []string {
	before, cycle := partOrder(parts)
	if cycle {
		return nil
	}
	var out []string
	for i, a := range parts {
		for _, b := range parts[i+1:] {
			if before[a.ID][b.ID] || before[b.ID][a.ID] {
				continue
			}
			for _, file := range a.Files {
				n := slices.IndexFunc(b.Files, func(other string) bool { return mayOverlap(file, other) })
				if n < 0 {
					continue
				}
				if len(out) < maxPlanWarnings {
					out = append(out, fmt.Sprintf("As partes %s e %s rodam juntas e podem mudar os mesmos arquivos (%s e %s).", a.ID, b.ID, file, b.Files[n]))
				}
				break
			}
		}
	}
	return out
}

// The plan section of the specification. The block of data is what the factory reads.
const (
	planOpen  = "<!-- aitown:plan -->"
	planClose = "<!-- /aitown:plan -->"
)

func hasPlanMarker(text string) bool {
	return strings.Contains(text, planOpen) || strings.Contains(text, planClose)
}

func (p planSpec) section() string {
	cell := func(text string) string {
		return strings.NewReplacer("\r", " ", "\n", " ", "|", `\|`).Replace(text)
	}
	var b strings.Builder
	b.WriteString("\n" + planOpen + "\n## Plan\n\n" + p.Contract + "\n\n")
	b.WriteString("| Part | Work | Waits for | Agent | Files | Tokens |\n|---|---|---|---|---|---|\n")
	for _, part := range p.Parts {
		waits, agent := "-", "configured order"
		if len(part.DependsOn) > 0 {
			waits = strings.Join(part.DependsOn, ", ")
		}
		if part.Agent != nil {
			agent = strings.TrimSpace(part.Agent.CLI + " " + part.Agent.Model)
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %d |\n", part.ID, cell(part.Title), cell(waits), cell(agent), cell("`"+strings.Join(part.Files, "`, `")+"`"), part.TokenBudget)
	}
	if warnings := planWarnings(p.Parts); len(warnings) > 0 {
		b.WriteString("\n")
		for _, w := range warnings {
			b.WriteString("- " + w + "\n")
		}
	}
	// The encoder escapes < and >, so no text of a part can close the block.
	data, err := json.MarshalIndent(p, "", " ")
	if err != nil {
		panic(err)
	}
	fmt.Fprintf(&b, "\n```json\n%s\n```\n%s\n", data, planClose)
	return b.String()
}

// planBlock is the plan section of the specification of the Lead, as it is in the issue now. The web editor changes
// the line ends and nothing else.
func planBlock(body string) (string, bool) {
	_, spec, ok := strings.Cut(strings.ReplaceAll(body, "\r\n", "\n"), specMarker)
	if !ok {
		return "", false
	}
	start := strings.LastIndex(spec, planOpen+"\n")
	if start < 0 {
		return "", false
	}
	spec = spec[start:]
	if end := strings.Index(spec, planClose); end >= 0 {
		spec = spec[:end+len(planClose)]
	}
	return spec, true
}

func planBlockDigest(body string) string {
	block, ok := planBlock(body)
	if !ok {
		return ""
	}
	return sha256Hex(block)
}

const reasonPlanInvalid = "O plano de partes da especificação foi alterado ou não é válido. O Lead precisa escrever a especificação de novo."

const planInvalidNote = "The plan of the specification in this issue was edited or is not valid. Write the specification and the plan again."

var errPlanInvalid = errors.New("invalid plan block")

func sha256Hex(text string) string {
	h := sha256.Sum256([]byte(text))
	return hex.EncodeToString(h[:])
}

// approvedPlan reads the plan of the issue. want is the digest of the block the factory wrote. A block that was
// edited, removed or written by someone else is an error: the factory does not guess what was approved.
func approvedPlan(body, want string) (*planSpec, error) {
	block, found := planBlock(body)
	if !found && want == "" {
		return nil, nil
	}
	if !found || sha256Hex(block) != want {
		return nil, errPlanInvalid
	}
	_, data, ok := strings.Cut(block, "\n```json\n")
	if ok {
		data, _, ok = strings.Cut(data, "\n```\n")
	}
	p := &planSpec{}
	dec := json.NewDecoder(strings.NewReader(data))
	dec.DisallowUnknownFields()
	if !ok || dec.Decode(p) != nil || !dividesWork(p) || len(checkParts(p.Parts)) > 0 {
		return nil, errPlanInvalid
	}
	for _, part := range p.Parts {
		if !partIDPattern.MatchString(part.ID) || part.TokenBudget < 1 {
			return nil, errPlanInvalid
		}
	}
	return p, nil
}

// planPrompt tells the Lead how to decide on dividing the work, with which agents and with how much. It is empty
// without an agent runtime. The caller holds s.mu.
func (s *Service) planPrompt(r *record) string {
	if !s.agentMode() {
		return ""
	}
	props := getRoleSchema("lead").raw.Properties
	var b strings.Builder
	b.WriteString("\n\nDividing the work (\"division_reason\" required, \"plan\" optional):\n")
	b.WriteString(s.divisionPrompt(r))
	b.WriteString("Divide when work splits into independent pieces with a clear contract (parallel progress and focused diffs). Keep a single agent when work is small, sequential, or tightly coupled. In both cases, explain why in \"division_reason\" in Brazilian Portuguese (1 to 400 characters). In a plan, \"contract\" is the interfaces between the parts and every part receives it. Each part has an id, a title, the task of its agent, the files (paths or globs) it may change, its acceptance criteria, the ids it depends_on (it starts when they are joined), an agent or null for the configured order, and a token_budget. Parts that can run at the same time must not change the same file. The parts end in one branch and one pull request.\n")
	fmt.Fprintf(&b, "- division_reason: %s (required)\n", describeSchema(props["division_reason"]))
	fmt.Fprintf(&b, "- plan: %s\n", describeSchema(props["plan"]))
	fmt.Fprintf(&b, "Budget: %d tokens are left for this task. The token_budget of all parts must fit in it, together with your later decisions and the review. A run stops at its budget; the factory reserves %d tokens for a run of unknown size.\n",
		max(s.cfg.TaskTokenLimit-r.taskTokens(s.cfg.RunTokenReserve), 0), s.cfg.RunTokenReserve)
	b.WriteString(s.agentsPrompt(r))
	return b.String()
}

// agentsPrompt lists the allowed engineering team members for a part, with their state, what fits now and what
// each does best. The caller holds s.mu.
func (s *Service) agentsPrompt(r *record) string {
	var b strings.Builder
	b.WriteString("Agents of a part, as they are now:\n")
	list, _ := s.cliState.snapshot()
	team := s.teamFor(r, "engineer")
	var order []string
	for _, m := range team {
		e := m.AgentEntry
		state := "ready"
		if s.notEligible(e.CLI) != "" {
			state = "not available"
		}
		if e.CLI == cliHermes {
			state += ", one run at a time"
		} else if n := slices.IndexFunc(list, func(c cliStatus) bool { return c.CLI == e.CLI }); n >= 0 && list[n].MaxRuns > 0 {
			state += fmt.Sprintf(", %d of %d runs in use", list[n].Running, list[n].MaxRuns)
		}
		if h, held := s.heldLocked(e); held {
			state += fmt.Sprintf(", provider %s held until %s", e.Provider, h.Until.UTC().Format("2006-01-02 15:04 UTC"))
		}
		if len(m.GoodAt) > 0 {
			state += ", good at: " + strings.Join(m.GoodAt, ", ")
		}
		entryDesc := fmt.Sprintf("cli %q, provider %q", e.CLI, e.Provider)
		if e.Model != "" {
			entryDesc += fmt.Sprintf(", model %q", e.Model)
		}
		fmt.Fprintf(&b, "- %s: %s\n", entryDesc, state)
		order = append(order, strings.TrimSpace(e.CLI+" "+e.Provider+" "+e.Model))
	}
	fmt.Fprintf(&b, "Configured order, used by a part whose agent is null: %s. An empty model means the default of the CLI.", strings.Join(order, "; "))
	return b.String()
}
