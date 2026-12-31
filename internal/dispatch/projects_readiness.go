package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

const (
	maxContractFileBytes = 64 << 10
	maxAgentsFileBytes   = 256 << 10
	maxCodeownersBytes   = 3_000_000
	maxYAMLDepth         = 10
	maxYAMLNodes         = 2000

	checkStatusOK         = "ok"
	checkStatusMissing    = "missing"
	checkStatusUnverified = "unverified"
)

var (
	validProjectKinds      = []string{"service", "web", "worker", "cli", "library", "mobile", "desktop", "static"}
	validProjectDeliveries = []string{"compose", "release", "package", "none"}
	protectedCodeowners    = []string{
		"/.github/",
		"/factory.yaml",
		".gitleaks.toml",
		".gitleaksignore",
		".semgrepignore",
		".trivyignore",
		".trivyignore.yaml",
		"trivy.yaml",
		"osv-scanner.toml",
	}
	contractSegmentPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	imageNamePattern       = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	codeownerPattern       = regexp.MustCompile(`^@[A-Za-z0-9]+(?:-[A-Za-z0-9]+)*(?:/[A-Za-z0-9][A-Za-z0-9-]*)?$`)
	codeownersCommentSplit = regexp.MustCompile(`(?:^|[ \t])#`)
	pinnedWorkflowPattern  = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+/\.github/workflows/[A-Za-z0-9._-]+\.ya?ml@([0-9a-f]{40})$`)
	placeholderSHA         = strings.Repeat("0", 40)
	tomlBareKeyPattern     = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
)

// ReadinessCheck represents one deterministic repository readiness check.
type ReadinessCheck struct {
	ID       string   `json:"id"`
	Label    string   `json:"label"`
	Status   string   `json:"status"` // "ok" | "missing" | "unverified"
	Blocking bool     `json:"blocking"`
	Detail   string   `json:"detail,omitempty"`
	Action   string   `json:"action,omitempty"`
	Items    []string `json:"items,omitempty"`
}

// ReadinessReport summarizes all deterministic checks for connecting a repository.
type ReadinessReport struct {
	Repo          string           `json:"repo"`
	RepoID        int64            `json:"repo_id,omitempty"`
	DefaultBranch string           `json:"default_branch,omitempty"`
	Kind          string           `json:"kind,omitempty"`
	Delivery      string           `json:"delivery,omitempty"`
	Ready         bool             `json:"ready"`
	CheckedAt     time.Time        `json:"checked_at"`
	Checks        []ReadinessCheck `json:"checks"`
}

type factoryManifest struct {
	Kind           string
	Delivery       string
	Images         []factoryImage
	SensitivePaths []string
}

type factoryImage struct {
	Name       string
	Dockerfile string
	Context    string
}

func formatRenamedRepoMsg(e repoRenamedError) string {
	if e.To != "" {
		return fmt.Sprintf("O repositório %s foi renomeado para %s no GitHub. Atualize a lista antes de continuar.", e.From, e.To)
	}
	return fmt.Sprintf("O repositório %s foi movido ou renomeado no GitHub. Atualize a lista antes de continuar.", e.From)
}

func validContractPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." || !contractSegmentPattern.MatchString(seg) {
			return false
		}
	}
	return true
}

func decodeSafeYAML(raw []byte) (*yaml.Node, error) {
	if bytes.IndexByte(raw, 0) >= 0 {
		return nil, errors.New("arquivo contém bytes nulos")
	}
	if !utf8.Valid(raw) {
		return nil, errors.New("arquivo não está em UTF-8 válido")
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		return nil, errors.New("YAML inválido")
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errors.New("o arquivo deve conter apenas um documento YAML")
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return nil, errors.New("documento YAML vazio ou inválido")
	}
	count := 0
	root := doc.Content[0]
	if err := validateYAMLNode(root, 0, &count); err != nil {
		return nil, err
	}
	return root, nil
}

func validateYAMLNode(n *yaml.Node, depth int, count *int) error {
	if n == nil {
		return errors.New("nó YAML vazio")
	}
	if depth > maxYAMLDepth {
		return errors.New("aninhamento YAML excessivo")
	}
	*count++
	if *count > maxYAMLNodes {
		return errors.New("estrutura YAML excessiva")
	}
	if n.Anchor != "" {
		return errors.New("âncoras YAML não são permitidas")
	}
	if n.Kind == yaml.AliasNode {
		return errors.New("referências (aliases) YAML não são permitidas")
	}
	switch n.Tag {
	case "", "!!map", "!!seq", "!!str", "!!bool", "!!int", "!!null":
	default:
		return errors.New("tags YAML personalizadas não são permitidas")
	}
	switch n.Kind {
	case yaml.MappingNode:
		if len(n.Content)%2 != 0 {
			return errors.New("mapa YAML malformado")
		}
		seen := make(map[string]bool, len(n.Content)/2)
		for i := 0; i < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if k.Kind != yaml.ScalarNode || (k.Tag != "" && k.Tag != "!!str") {
				return errors.New("chaves YAML precisam ser texto simples")
			}
			if k.Value == "<<" {
				return errors.New("chaves de mesclagem YAML (<<) não são permitidas")
			}
			if seen[k.Value] {
				return errors.New("chaves YAML duplicadas não são permitidas")
			}
			seen[k.Value] = true
			if err := validateYAMLNode(v, depth+1, count); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		for _, item := range n.Content {
			if err := validateYAMLNode(item, depth+1, count); err != nil {
				return err
			}
		}
	case yaml.ScalarNode:
	default:
		return errors.New("tipo de nó YAML não suportado")
	}
	return nil
}

func yamlMapLookup(m *yaml.Node, key string) (*yaml.Node, bool) {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil, false
	}
	for i := 0; i < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1], true
		}
	}
	return nil, false
}

func yamlString(n *yaml.Node) (string, bool) {
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
		return "", false
	}
	return n.Value, true
}

func parseAndValidateFactoryYAML(raw []byte) (factoryManifest, []string, error) {
	root, err := decodeSafeYAML(raw)
	if err != nil {
		return factoryManifest{}, nil, err
	}
	if root.Kind != yaml.MappingNode {
		return factoryManifest{}, nil, errors.New("factory.yaml precisa ser um objeto YAML")
	}
	for i := 0; i < len(root.Content); i += 2 {
		k := root.Content[i].Value
		switch k {
		case "kind", "delivery", "images", "sensitive_paths":
		default:
			return factoryManifest{}, nil, errors.New("factory.yaml contém campos desconhecidos")
		}
	}
	var m factoryManifest
	kindNode, ok := yamlMapLookup(root, "kind")
	if !ok {
		return m, nil, errors.New("campo obrigatório kind ausente")
	}
	kindVal, ok := yamlString(kindNode)
	if !ok || !slices.Contains(validProjectKinds, kindVal) {
		return m, nil, errors.New("valor de kind inválido")
	}
	m.Kind = kindVal

	delNode, ok := yamlMapLookup(root, "delivery")
	if !ok {
		return m, nil, errors.New("campo obrigatório delivery ausente")
	}
	delVal, ok := yamlString(delNode)
	if !ok || !slices.Contains(validProjectDeliveries, delVal) {
		return m, nil, errors.New("valor de delivery inválido")
	}
	m.Delivery = delVal

	if imgsNode, hasImgs := yamlMapLookup(root, "images"); hasImgs {
		if m.Delivery != "compose" {
			return m, nil, errors.New("images só pode ser definido quando delivery for compose")
		}
		if imgsNode.Kind != yaml.SequenceNode || len(imgsNode.Content) < 1 || len(imgsNode.Content) > 256 {
			return m, nil, errors.New("images precisa ser uma lista com 1 a 256 itens")
		}
		seenName := map[string]bool{}
		for _, item := range imgsNode.Content {
			if item.Kind != yaml.MappingNode {
				return m, nil, errors.New("cada item de images precisa ser um objeto")
			}
			for i := 0; i < len(item.Content); i += 2 {
				switch item.Content[i].Value {
				case "name", "dockerfile", "context":
				default:
					return m, nil, errors.New("item de images contém campo desconhecido")
				}
			}
			nNode, okN := yamlMapLookup(item, "name")
			dNode, okD := yamlMapLookup(item, "dockerfile")
			cNode, okC := yamlMapLookup(item, "context")
			if !okN || !okD || !okC {
				return m, nil, errors.New("cada item de images precisa de name, dockerfile e context")
			}
			name, ok1 := yamlString(nNode)
			df, ok2 := yamlString(dNode)
			ctxPath, ok3 := yamlString(cNode)
			if !ok1 || len(name) > 63 || !imageNamePattern.MatchString(name) {
				return m, nil, errors.New("nome de imagem inválido em images")
			}
			if seenName[name] {
				return m, nil, errors.New("nomes de imagem duplicados em images")
			}
			seenName[name] = true
			if !ok2 || !validContractPath(df) {
				return m, nil, errors.New("caminho de dockerfile inválido em images")
			}
			if !ok3 || (ctxPath != "." && !validContractPath(ctxPath)) {
				return m, nil, errors.New("caminho de context inválido em images")
			}
			m.Images = append(m.Images, factoryImage{Name: name, Dockerfile: df, Context: ctxPath})
		}
	}

	if spNode, hasSP := yamlMapLookup(root, "sensitive_paths"); hasSP {
		if spNode.Kind != yaml.SequenceNode {
			return m, nil, errors.New("sensitive_paths precisa ser uma lista")
		}
		seenPath := map[string]bool{}
		for _, item := range spNode.Content {
			p, ok := yamlString(item)
			if !ok || !validContractPath(p) {
				return m, nil, errors.New("caminho inválido em sensitive_paths")
			}
			if seenPath[p] {
				return m, nil, errors.New("caminhos duplicados em sensitive_paths")
			}
			seenPath[p] = true
			m.SensitivePaths = append(m.SensitivePaths, p)
		}
	}

	var warnings []string
	if !slices.Contains(m.SensitivePaths, "mise.toml") {
		warnings = append(warnings, "Inclua mise.toml em sensitive_paths para evitar enfraquecer o verify sem revisão.")
	}
	return m, warnings, nil
}

// parseTOMLKey parses one dotted TOML key (supporting bare, basic-quoted, and literal-quoted segments).
func parseTOMLKey(s string) ([]string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, false
	}
	var parts []string
	i := 0
	for {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) {
			return nil, false
		}
		switch s[i] {
		case '"':
			i++
			var b strings.Builder
			closed := false
			for i < len(s) {
				if s[i] == '\\' && i+1 < len(s) {
					i++
					b.WriteByte(s[i])
					i++
					continue
				}
				if s[i] == '"' {
					i++
					closed = true
					break
				}
				b.WriteByte(s[i])
				i++
			}
			if !closed {
				return nil, false
			}
			parts = append(parts, b.String())
		case '\'':
			i++
			end := strings.IndexByte(s[i:], '\'')
			if end < 0 {
				return nil, false
			}
			parts = append(parts, s[i:i+end])
			i += end + 1
		default:
			start := i
			for i < len(s) && s[i] != '.' && s[i] != ' ' && s[i] != '\t' {
				i++
			}
			seg := s[start:i]
			if !tomlBareKeyPattern.MatchString(seg) {
				return nil, false
			}
			parts = append(parts, seg)
		}
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i == len(s) {
			return parts, true
		}
		if s[i] != '.' {
			return nil, false
		}
		i++
	}
}

// stripTOMLLine scans a single line outside multiline strings, updates multiline delimiter state,
// and returns the line content up to any unquoted comment '#'.
func stripTOMLLine(line string, multiline *string) string {
	var out strings.Builder
	i := 0
	for i < len(line) {
		if *multiline != "" {
			delim := *multiline
			if strings.HasPrefix(line[i:], delim) {
				*multiline = ""
				i += len(delim)
				continue
			}
			if delim == `"""` && line[i] == '\\' && i+1 < len(line) {
				i += 2
				continue
			}
			i++
			continue
		}
		if strings.HasPrefix(line[i:], `"""`) {
			*multiline = `"""`
			out.WriteString(`""`)
			i += 3
			continue
		}
		if strings.HasPrefix(line[i:], `'''`) {
			*multiline = `'''`
			out.WriteString(`''`)
			i += 3
			continue
		}
		ch := line[i]
		if ch == '#' {
			break
		}
		if ch == '"' {
			out.WriteByte(ch)
			i++
			for i < len(line) {
				out.WriteByte(line[i])
				if line[i] == '\\' && i+1 < len(line) {
					i++
					out.WriteByte(line[i])
					i++
					continue
				}
				if line[i] == '"' {
					i++
					break
				}
				i++
			}
			continue
		}
		if ch == '\'' {
			out.WriteByte(ch)
			i++
			for i < len(line) {
				out.WriteByte(line[i])
				if line[i] == '\'' {
					i++
					break
				}
				i++
			}
			continue
		}
		out.WriteByte(ch)
		i++
	}
	return out.String()
}

func checkMiseTOML(raw []byte) (hasVerify, hasBundle bool, err error) {
	if bytes.IndexByte(raw, 0) >= 0 {
		return false, false, errors.New("arquivo contém bytes nulos")
	}
	if !utf8.Valid(raw) {
		return false, false, errors.New("arquivo não está em UTF-8 válido")
	}
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	var currentTable []string
	multiline := ""
	for _, rawLine := range lines {
		line := strings.TrimSpace(stripTOMLLine(rawLine, &multiline))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[[") && strings.HasSuffix(line, "]]") {
			inner := strings.TrimSuffix(strings.TrimPrefix(line, "[["), "]]")
			parts, ok := parseTOMLKey(inner)
			if !ok {
				return false, false, errors.New("cabeçalho de tabela TOML inválido")
			}
			currentTable = parts
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inner := strings.TrimSuffix(strings.TrimPrefix(line, "["), "]")
			parts, ok := parseTOMLKey(inner)
			if !ok {
				return false, false, errors.New("cabeçalho de tabela TOML inválido")
			}
			currentTable = parts
			if len(parts) >= 2 && parts[0] == "tasks" {
				switch parts[1] {
				case "verify":
					hasVerify = true
				case "bundle":
					hasBundle = true
				}
			}
			continue
		}
		eqIdx := findTOMLEquals(line)
		if eqIdx <= 0 {
			continue
		}
		keyStr := strings.TrimSpace(line[:eqIdx])
		valStr := strings.TrimSpace(line[eqIdx+1:])
		if valStr == "" {
			continue
		}
		keyParts, ok := parseTOMLKey(keyStr)
		if !ok {
			continue
		}
		full := append(slices.Clone(currentTable), keyParts...)
		if len(full) >= 2 && full[0] == "tasks" {
			switch full[1] {
			case "verify":
				hasVerify = true
			case "bundle":
				hasBundle = true
			}
		}
	}
	if multiline != "" {
		return false, false, errors.New("string multilinhas não fechada em mise.toml")
	}
	return hasVerify, hasBundle, nil
}

func findTOMLEquals(line string) int {
	inBasic, inLiteral := false, false
	for i := 0; i < len(line); i++ {
		if inBasic {
			if line[i] == '\\' && i+1 < len(line) {
				i++
				continue
			}
			if line[i] == '"' {
				inBasic = false
			}
			continue
		}
		if inLiteral {
			if line[i] == '\'' {
				inLiteral = false
			}
			continue
		}
		switch line[i] {
		case '"':
			inBasic = true
		case '\'':
			inLiteral = true
		case '=':
			return i
		}
	}
	return -1
}

func checkPinnedUses(node *yaml.Node) (ok bool, reason string) {
	if node == nil || node.Kind != yaml.MappingNode {
		return false, "ausente"
	}
	usesNode, hasUses := yamlMapLookup(node, "uses")
	if !hasUses {
		return false, "campo uses ausente"
	}
	usesVal, isStr := yamlString(usesNode)
	if !isStr {
		return false, "campo uses inválido"
	}
	match := pinnedWorkflowPattern.FindStringSubmatch(usesVal)
	if match == nil {
		return false, "precisa apontar para um workflow reutilizável fixado por SHA de 40 caracteres"
	}
	if match[1] == placeholderSHA {
		return false, "ainda usa o SHA de exemplo (0000...)"
	}
	return true, ""
}

func checkProjectWorkflowYAML(raw []byte, delivery string) (problems []string, err error) {
	root, err := decodeSafeYAML(raw)
	if err != nil {
		return nil, err
	}
	if root.Kind != yaml.MappingNode {
		return nil, errors.New("project.yml precisa ser um objeto YAML")
	}
	onNode, hasOn := yamlMapLookup(root, "on")
	if !hasOn {
		problems = append(problems, "Gatilho on ausente")
	} else {
		switch onNode.Kind {
		case yaml.MappingNode:
			if _, hasPR := yamlMapLookup(onNode, "pull_request"); !hasPR {
				problems = append(problems, "Gatilho on.pull_request ausente")
			}
			if _, hasPush := yamlMapLookup(onNode, "push"); !hasPush {
				problems = append(problems, "Gatilho on.push ausente")
			}
		default:
			problems = append(problems, "Configure on.pull_request e on.push")
		}
	}
	jobsNode, hasJobs := yamlMapLookup(root, "jobs")
	if !hasJobs || jobsNode.Kind != yaml.MappingNode {
		problems = append(problems, "Seção jobs ausente")
		return problems, nil
	}
	verifyNode, _ := yamlMapLookup(jobsNode, "verify")
	if ok, reason := checkPinnedUses(verifyNode); !ok {
		problems = append(problems, "jobs.verify: "+reason)
	}
	securityNode, _ := yamlMapLookup(jobsNode, "security")
	if ok, reason := checkPinnedUses(securityNode); !ok {
		problems = append(problems, "jobs.security: "+reason)
	}
	if delivery != "" && delivery != "none" {
		delNode, hasDel := yamlMapLookup(jobsNode, "delivery")
		if !hasDel {
			problems = append(problems, "jobs.delivery ausente para delivery "+delivery)
		} else if ok, reason := checkPinnedUses(delNode); !ok {
			problems = append(problems, "jobs.delivery: "+reason)
		}
	}
	return problems, nil
}

func checkCodeownersContent(raw []byte, sensitivePaths []string) (missing []string, placeholder bool, err error) {
	if bytes.IndexByte(raw, 0) >= 0 {
		return nil, false, errors.New("arquivo contém bytes nulos")
	}
	if !utf8.Valid(raw) {
		return nil, false, errors.New("arquivo não está em UTF-8 válido")
	}
	var rules [][]string
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		head := codeownersCommentSplit.Split(line, 2)[0]
		fields := strings.Fields(head)
		if len(fields) > 0 {
			rules = append(rules, fields)
		}
	}
	if len(rules) == 0 {
		return nil, false, errors.New("nenhuma regra encontrada")
	}
	last := rules[len(rules)-1]
	if len(last) != 2 || !codeownerPattern.MatchString(last[1]) {
		return nil, false, errors.New("as regras finais precisam atribuir um @usuario ou @org/equipe válido")
	}
	owner := last[1]
	if strings.HasPrefix(strings.ToUpper(owner), "@YOUR-ORG/") || strings.EqualFold(owner, "@YOUR-ORG") {
		placeholder = true
	}
	covered := map[string]bool{}
	for i := len(rules) - 1; i >= 0; i-- {
		r := rules[i]
		if len(r) != 2 || r[1] != owner {
			break
		}
		covered[r[0]] = true
	}
	if !covered["*"] {
		required := slices.Clone(protectedCodeowners)
		for _, p := range sensitivePaths {
			required = append(required, "/"+p)
		}
		slices.Sort(required)
		for _, req := range slices.Compact(required) {
			if !covered[req] {
				missing = append(missing, req)
			}
		}
	}
	return missing, placeholder, nil
}

func checkBranchRules(rules []ghBranchRule, requiredChecks []string) (missing []string) {
	hasPR := false
	statusContexts := map[string]bool{}
	for _, r := range rules {
		switch r.Type {
		case "pull_request":
			hasPR = true
		case "required_status_checks":
			var params struct {
				RequiredStatusChecks []struct {
					Context string `json:"context"`
				} `json:"required_status_checks"`
			}
			if json.Unmarshal(r.Parameters, &params) == nil {
				for _, sc := range params.RequiredStatusChecks {
					if sc.Context != "" {
						statusContexts[sc.Context] = true
					}
				}
			}
		}
	}
	if !hasPR {
		missing = append(missing, "pull_request")
	}
	for _, req := range requiredChecks {
		if !statusContexts[req] {
			missing = append(missing, req)
		}
	}
	return missing
}

func classifyFileErr(err error, fileName string) (status, detail, action string) {
	switch {
	case err == statusError(http.StatusNotFound):
		return checkStatusMissing, fmt.Sprintf("%s não foi encontrado na branch padrão.", fileName), fmt.Sprintf("Adicione %s conforme o kit de projeto.", fileName)
	case err == statusError(http.StatusForbidden), err == statusError(http.StatusUnauthorized):
		return checkStatusUnverified, fmt.Sprintf("Sem permissão para ler %s.", fileName), "Conceda Contents (read) ao GitHub App neste repositório."
	case errors.Is(err, errNotRegularFile):
		return checkStatusMissing, fmt.Sprintf("%s precisa ser um arquivo comum (não link simbólico, diretório ou submódulo).", fileName), fmt.Sprintf("Substitua %s por um arquivo regular.", fileName)
	case errors.Is(err, errFileTooLarge):
		return checkStatusMissing, fmt.Sprintf("%s ultrapassa o tamanho máximo aceito.", fileName), fmt.Sprintf("Reduza o tamanho de %s.", fileName)
	case errors.Is(err, errFileEncoding):
		return checkStatusUnverified, fmt.Sprintf("Não foi possível decodificar %s com segurança.", fileName), fmt.Sprintf("Verifique o arquivo %s na branch padrão.", fileName)
	default:
		return checkStatusUnverified, fmt.Sprintf("Não foi possível verificar %s no GitHub.", fileName), "Tente novamente em alguns instantes."
	}
}

// CheckProjectReadiness performs deterministic, model-free readiness checks on a repository.
func (s *Service) CheckProjectReadiness(ctx context.Context, rawRepo string, requestedChecks []string) (ReadinessReport, error) {
	repo, err := s.validateOwnerRepo(rawRepo)
	if err != nil {
		return ReadinessReport{}, err
	}
	s.projectStore.mu.Lock()
	allowed := s.projectStore.checkGate.allow(utcNow())
	s.projectStore.mu.Unlock()
	if !allowed {
		return ReadinessReport{}, newProjectError(ErrProjectRateLimited, "Muitas verificações em pouco tempo. Aguarde alguns segundos.")
	}
	return s.checkProjectReadiness(ctx, repo, requestedChecks)
}

func (s *Service) checkProjectReadiness(ctx context.Context, rawRepo string, requestedChecks []string) (ReadinessReport, error) {
	repo, err := s.validateOwnerRepo(rawRepo)
	if err != nil {
		return ReadinessReport{}, err
	}

	requiredChecks := slices.Clone(defaultProjectChecks)
	if len(requestedChecks) > 0 {
		clean := make([]string, 0, len(requestedChecks))
		seen := map[string]bool{}
		for _, c := range requestedChecks {
			c = strings.TrimSpace(c)
			if c == "" || len(c) > 128 || strings.ContainsAny(c, "\r\n\x00") {
				return ReadinessReport{}, newProjectError(ErrProjectValidation, "Nome de check obrigatório inválido.")
			}
			if !seen[c] {
				clean = append(clean, c)
				seen[c] = true
			}
		}
		if len(clean) > 0 {
			requiredChecks = clean
		}
	}

	report := ReadinessReport{
		Repo:      repo,
		CheckedAt: utcNow(),
		Checks:    make([]ReadinessCheck, 0, 9),
	}

	// Ensure repo->installation mapping is loaded if available (best effort).
	if availRepo, found, availErr := s.findAvailableRepo(ctx, repo); availErr == nil && found {
		s.g.setRepoInstallation(repo, availRepo.InstallationID)
	}

	// 1. Repository metadata check (blocking)
	meta, metaErr := s.g.getRepoMetadata(ctx, repo)
	if metaErr != nil {
		var renamed repoRenamedError
		switch {
		case errors.As(metaErr, &renamed):
			report.Checks = append(report.Checks, ReadinessCheck{
				ID:       "repository",
				Label:    "Repositório",
				Status:   checkStatusMissing,
				Blocking: true,
				Detail:   formatRenamedRepoMsg(renamed),
				Action:   "Atualize a lista de repositórios e selecione o nome atual.",
			})
		case metaErr == statusError(http.StatusNotFound):
			report.Checks = append(report.Checks, ReadinessCheck{
				ID:       "repository",
				Label:    "Repositório",
				Status:   checkStatusMissing,
				Blocking: true,
				Detail:   "Repositório não encontrado ou não está acessível ao GitHub App.",
				Action:   "Conceda acesso a este repositório nas configurações do GitHub App.",
			})
		default:
			report.Checks = append(report.Checks, ReadinessCheck{
				ID:       "repository",
				Label:    "Repositório",
				Status:   checkStatusUnverified,
				Blocking: true,
				Detail:   "Não foi possível consultar os dados do repositório no GitHub.",
				Action:   "Verifique as permissões do GitHub App e tente novamente.",
			})
		}
		report.Ready = false
		return report, nil
	}

	report.RepoID = meta.ID
	report.DefaultBranch = meta.DefaultBranch
	switch {
	case meta.Owner.Login != "" && !strings.EqualFold(meta.Owner.Login, s.cfg.Owner):
		report.Checks = append(report.Checks, ReadinessCheck{
			ID:       "repository",
			Label:    "Repositório",
			Status:   checkStatusMissing,
			Blocking: true,
			Detail:   fmt.Sprintf("Este repositório pertence a %s, não a %s.", meta.Owner.Login, s.cfg.Owner),
			Action:   "Selecione um repositório do dono configurado.",
		})
	case meta.Archived:
		report.Checks = append(report.Checks, ReadinessCheck{
			ID:       "repository",
			Label:    "Repositório",
			Status:   checkStatusMissing,
			Blocking: true,
			Detail:   "O repositório está arquivado (somente leitura).",
			Action:   "Desarquive o repositório no GitHub ou escolha outro repositório.",
		})
	case meta.Disabled:
		report.Checks = append(report.Checks, ReadinessCheck{
			ID:       "repository",
			Label:    "Repositório",
			Status:   checkStatusMissing,
			Blocking: true,
			Detail:   "O repositório está desabilitado no GitHub.",
			Action:   "Verifique o status do repositório no GitHub.",
		})
	case !branchPattern.MatchString(meta.DefaultBranch) || strings.HasPrefix(meta.DefaultBranch, "factory/"):
		report.Checks = append(report.Checks, ReadinessCheck{
			ID:       "repository",
			Label:    "Repositório",
			Status:   checkStatusMissing,
			Blocking: true,
			Detail:   "A branch padrão do repositório é inválida ou reservada pela fábrica.",
			Action:   "Configure uma branch padrão válida no GitHub.",
		})
	default:
		report.Checks = append(report.Checks, ReadinessCheck{
			ID:       "repository",
			Label:    "Repositório",
			Status:   checkStatusOK,
			Blocking: true,
			Detail:   fmt.Sprintf("Acessível na branch padrão %s.", meta.DefaultBranch),
		})
	}

	if report.Checks[0].Status != checkStatusOK {
		report.Ready = false
		return report, nil
	}
	branch := meta.DefaultBranch

	// 2. factory.yaml (blocking)
	var manifest factoryManifest
	var hasManifest bool
	if raw, _, err := s.g.getRepoFile(ctx, repo, branch, "factory.yaml", maxContractFileBytes); err != nil {
		st, detail, action := classifyFileErr(err, "factory.yaml")
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "factory_yaml", Label: "factory.yaml", Status: st, Blocking: true, Detail: detail, Action: action,
		})
	} else if parsed, warnings, valErr := parseAndValidateFactoryYAML(raw); valErr != nil {
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "factory_yaml", Label: "factory.yaml", Status: checkStatusMissing, Blocking: true,
			Detail: fmt.Sprintf("factory.yaml inválido: %s.", valErr.Error()),
			Action: "Corrija factory.yaml segundo o contrato do projeto (project-kit/schema/factory.schema.json).",
		})
	} else {
		manifest = parsed
		hasManifest = true
		report.Kind = manifest.Kind
		report.Delivery = manifest.Delivery
		detail := fmt.Sprintf("Válido (%s · delivery: %s).", manifest.Kind, manifest.Delivery)
		action := ""
		if len(warnings) > 0 {
			action = strings.Join(warnings, " ")
		}
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "factory_yaml", Label: "factory.yaml", Status: checkStatusOK, Blocking: true, Detail: detail, Action: action,
		})
	}

	// 3. AGENTS.md (blocking)
	if raw, _, err := s.g.getRepoFile(ctx, repo, branch, "AGENTS.md", maxAgentsFileBytes); err != nil {
		st, detail, action := classifyFileErr(err, "AGENTS.md")
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "agents_md", Label: "AGENTS.md", Status: st, Blocking: true, Detail: detail, Action: action,
		})
	} else if len(bytes.TrimSpace(raw)) == 0 {
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "agents_md", Label: "AGENTS.md", Status: checkStatusMissing, Blocking: true,
			Detail: "AGENTS.md está vazio.",
			Action: "Adicione instruções curtas de onde trabalhar e como rodar a verificação.",
		})
	} else {
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "agents_md", Label: "AGENTS.md", Status: checkStatusOK, Blocking: true,
			Detail: "Encontrado na raiz do repositório.",
		})
	}

	// 4. mise.toml with tasks.verify (and tasks.bundle for release/package) (blocking)
	if raw, _, err := s.g.getRepoFile(ctx, repo, branch, "mise.toml", maxContractFileBytes); err != nil {
		st, detail, action := classifyFileErr(err, "mise.toml")
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "mise_toml", Label: "mise.toml", Status: st, Blocking: true, Detail: detail, Action: action,
		})
	} else if hasVerify, hasBundle, parseErr := checkMiseTOML(raw); parseErr != nil {
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "mise_toml", Label: "mise.toml", Status: checkStatusMissing, Blocking: true,
			Detail: fmt.Sprintf("mise.toml inválido: %s.", parseErr.Error()),
			Action: "Corrija a sintaxe do mise.toml e defina tasks.verify.",
		})
	} else if !hasVerify {
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "mise_toml", Label: "mise.toml", Status: checkStatusMissing, Blocking: true,
			Detail: "tasks.verify não foi encontrada em mise.toml.",
			Action: "Defina tasks.verify em mise.toml para instalar dependências, checar o código e rodar testes reais.",
		})
	} else if hasManifest && (manifest.Delivery == "release" || manifest.Delivery == "package") && !hasBundle {
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "mise_toml", Label: "mise.toml", Status: checkStatusMissing, Blocking: true,
			Detail: fmt.Sprintf("delivery %s exige tasks.bundle em mise.toml.", manifest.Delivery),
			Action: "Defina tasks.bundle gerando os artefatos finais em dist/.",
		})
	} else {
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "mise_toml", Label: "mise.toml", Status: checkStatusOK, Blocking: true,
			Detail: "tasks.verify definida.",
		})
	}

	// 5. .github/workflows/project.yml (blocking)
	if raw, _, err := s.g.getRepoFile(ctx, repo, branch, ".github/workflows/project.yml", maxContractFileBytes); err != nil {
		st, detail, action := classifyFileErr(err, ".github/workflows/project.yml")
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "workflow_project_yml", Label: "Workflow project.yml", Status: st, Blocking: true, Detail: detail, Action: action,
		})
	} else if problems, parseErr := checkProjectWorkflowYAML(raw, manifest.Delivery); parseErr != nil {
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "workflow_project_yml", Label: "Workflow project.yml", Status: checkStatusMissing, Blocking: true,
			Detail: fmt.Sprintf("project.yml inválido: %s.", parseErr.Error()),
			Action: "Use o modelo project-kit/workflows/project.yml com workflows reutilizáveis fixados por SHA.",
		})
	} else if len(problems) > 0 {
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "workflow_project_yml", Label: "Workflow project.yml", Status: checkStatusMissing, Blocking: true,
			Detail: "O workflow project.yml precisa de ajustes.",
			Action: "Atualize .github/workflows/project.yml conforme o kit de projeto.",
			Items:  problems,
		})
	} else {
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "workflow_project_yml", Label: "Workflow project.yml", Status: checkStatusOK, Blocking: true,
			Detail: "Caller configurado com SHA fixo para verify e security.",
		})
	}

	// 6. .github/CODEOWNERS (blocking)
	if raw, _, err := s.g.getRepoFile(ctx, repo, branch, ".github/CODEOWNERS", maxCodeownersBytes); err != nil {
		st, detail, action := classifyFileErr(err, ".github/CODEOWNERS")
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "codeowners", Label: "CODEOWNERS", Status: st, Blocking: true, Detail: detail, Action: action,
		})
	} else if missing, placeholder, parseErr := checkCodeownersContent(raw, manifest.SensitivePaths); parseErr != nil {
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "codeowners", Label: "CODEOWNERS", Status: checkStatusMissing, Blocking: true,
			Detail: fmt.Sprintf("CODEOWNERS inválido: %s.", parseErr.Error()),
			Action: "Copie project-kit/CODEOWNERS para .github/CODEOWNERS e configure seu @usuario ou @org/equipe.",
		})
	} else if placeholder {
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "codeowners", Label: "CODEOWNERS", Status: checkStatusMissing, Blocking: true,
			Detail: "CODEOWNERS ainda usa o placeholder @YOUR-ORG/factory-owners.",
			Action: "Substitua pelo seu login do GitHub ou equipe visível com acesso de escrita.",
		})
	} else if len(missing) > 0 {
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "codeowners", Label: "CODEOWNERS", Status: checkStatusMissing, Blocking: true,
			Detail: "As regras finais do CODEOWNERS não cobrem todos os caminhos protegidos ou sensíveis.",
			Action: "Adicione as entradas faltantes no final de .github/CODEOWNERS com o dono responsável.",
			Items:  missing,
		})
	} else {
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "codeowners", Label: "CODEOWNERS", Status: checkStatusOK, Blocking: true,
			Detail: "Cobre os caminhos protegidos e sensíveis.",
		})
	}

	// 7. Required board labels (blocking, fixable via confirmed label creation)
	if existing, err := s.g.listRepoLabels(ctx, repo); err != nil {
		st := checkStatusUnverified
		detail := "Não foi possível consultar as labels do repositório."
		action := "Tente novamente ou verifique as permissões do GitHub App."
		if err == statusError(http.StatusForbidden) || err == statusError(http.StatusUnauthorized) {
			detail = "Sem permissão para ler labels do repositório."
			action = "Conceda Issues (read/write) ao GitHub App neste repositório."
		}
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "labels", Label: "Labels do quadro", Status: st, Blocking: true, Detail: detail, Action: action,
		})
	} else {
		existingSet := make(map[string]bool, len(existing))
		for _, l := range existing {
			existingSet[strings.ToLower(l.Name)] = true
		}
		var missingLabels []string
		for _, spec := range boardLabels {
			if !existingSet[strings.ToLower(spec.Name)] {
				missingLabels = append(missingLabels, spec.Name)
			}
		}
		if len(missingLabels) > 0 {
			report.Checks = append(report.Checks, ReadinessCheck{
				ID: "labels", Label: "Labels do quadro", Status: checkStatusMissing, Blocking: true,
				Detail: fmt.Sprintf("Faltam %d labels obrigatórias.", len(missingLabels)),
				Action: "Use o botão Criar labels faltantes ou crie-as no GitHub.",
				Items:  missingLabels,
			})
		} else {
			report.Checks = append(report.Checks, ReadinessCheck{
				ID: "labels", Label: "Labels do quadro", Status: checkStatusOK, Blocking: true,
				Detail: fmt.Sprintf("Todas as %d labels estão criadas.", len(boardLabels)),
			})
		}
	}

	// 8. Default branch rulesets (pull_request + required checks) (blocking)
	if rules, err := s.g.getBranchRules(ctx, repo, branch); err != nil {
		detail := "Não foi possível verificar as regras da branch padrão."
		action := "Confira se o repositório suporta rulesets no plano atual e se o GitHub App tem acesso."
		if err == statusError(http.StatusForbidden) || err == statusError(http.StatusUnauthorized) {
			detail = "Sem permissão (ou plano sem rulesets) para ler as regras da branch padrão."
			action = "Em repositórios privados no plano gratuito o GitHub não expõe rulesets. Confirme as regras ou ajuste o plano."
		} else if err == statusError(http.StatusNotFound) {
			detail = "O GitHub não retornou rulesets para a branch padrão."
			action = "Crie um ruleset ativo exigindo pull request e os checks obrigatórios."
		}
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "branch_rules", Label: "Regras da branch padrão", Status: checkStatusUnverified, Blocking: true,
			Detail: detail, Action: action,
		})
	} else if missing := checkBranchRules(rules, requiredChecks); len(missing) > 0 {
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "branch_rules", Label: "Regras da branch padrão", Status: checkStatusMissing, Blocking: true,
			Detail: fmt.Sprintf("Regras obrigatórias ausentes na branch %s.", branch),
			Action: "Ative um ruleset na branch padrão exigindo pull request e os status checks listados.",
			Items:  missing,
		})
	} else {
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "branch_rules", Label: "Regras da branch padrão", Status: checkStatusOK, Blocking: true,
			Detail: fmt.Sprintf("Ruleset ativo exige pull request e checks (%s).", strings.Join(requiredChecks, ", ")),
		})
	}

	// 9. specs/ directory (recommended, non-blocking)
	if exists, err := s.g.repoDirExists(ctx, repo, branch, "specs"); err != nil {
		if errors.Is(err, errNotRegularFile) {
			report.Checks = append(report.Checks, ReadinessCheck{
				ID: "specs_dir", Label: "Pasta specs/", Status: checkStatusMissing, Blocking: false,
				Detail: "specs na raiz não é um diretório.",
				Action: "Crie a pasta specs/ para especificações aprovadas.",
			})
		} else {
			report.Checks = append(report.Checks, ReadinessCheck{
				ID: "specs_dir", Label: "Pasta specs/", Status: checkStatusUnverified, Blocking: false,
				Detail: "Não foi possível verificar a pasta specs/.",
				Action: "Verifique a pasta specs/ manualmente.",
			})
		}
	} else if !exists {
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "specs_dir", Label: "Pasta specs/", Status: checkStatusMissing, Blocking: false,
			Detail: "Pasta specs/ não encontrada (recomendada pelo contrato).",
			Action: "Crie specs/ com um índice inicial para especificações aprovadas.",
		})
	} else {
		report.Checks = append(report.Checks, ReadinessCheck{
			ID: "specs_dir", Label: "Pasta specs/", Status: checkStatusOK, Blocking: false,
			Detail: "Diretório specs/ encontrado.",
		})
	}

	ready := true
	for _, c := range report.Checks {
		if c.Blocking && c.Status != checkStatusOK {
			ready = false
			break
		}
	}
	report.Ready = ready
	return report, nil
}
