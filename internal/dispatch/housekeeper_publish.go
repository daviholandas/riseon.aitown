package dispatch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// What a change of the Housekeeper has to pass before anything leaves the server. The repository of the factory
// is public, and the text the agent read may have been written by an attacker. When in doubt, refuse.

const (
	hkMaxFiles     = 8
	hkMaxLines     = 300
	hkMaxPatch     = 48 << 10
	hkMaxLineBytes = 1000
)

// hkAllowedDirs is where a change may go. Anything else is refused, also folders that appear later.
var hkAllowedDirs = []string{
	"cmd/agent-runtime/", "cmd/dispatcher/", "docs/", "internal/agentrt/", "internal/board/", "internal/dispatch/",
	"internal/fsx/", "internal/tgview/", "nodes/bright/images/", "nodes/bright/watchdog/", "web/dashboard/",
}

// hkRefusedWords refuses a path inside the allowed folders: security boundaries, credentials, network,
// dependencies and the rules of the agents, the Housekeeper's own among them.
var hkRefusedWords = []string{
	"agents.md", "allowlist", "auth", "claude.md", "codeowners", "compose", "connector", "coordinator", "cosign",
	"credential", "dockerfile", "egress", "factory.yaml", "firewall", "gateway", "guard", "harden", "health_feed",
	"housekeeper", "lock.sh", "login", "makefile", "network", "nftables", "package-lock.json", "package.json",
	"passw", "proxy", "redact", "requirements", "sandbox", "secret", "security", "signature", "signer", "signing",
	"skill.md", "sops", "soul.md", "ssh", "token",
}

// hkRefusedFiles are the files that these rules or the authentication of the owner stand on.
var hkRefusedFiles = []string{
	"internal/dispatch/agents_config.go", "internal/dispatch/github.go", "internal/dispatch/http.go",
	"internal/dispatch/prepare_github.go", "internal/dispatch/schema.go", "internal/dispatch/service.go",
	"internal/dispatch/telegram.go", "internal/dispatch/trace.go", "internal/dispatch/worktree.go",
}

// hkRefusedPath says why a changed file stops the publication, or nothing.
func hkRefusedPath(name string) string {
	refused := "O caminho " + strconv.Quote(name) + " não pode ser alterado pelo Housekeeper."
	if !safeTreePath(name) || !sensitivePath.MatchString(name) {
		return "Um arquivo tem um nome que não é aceito."
	}
	lower := strings.ToLower(name)
	for part := range strings.SplitSeq(lower, "/") {
		if strings.HasPrefix(part, ".") {
			return refused
		}
	}
	// The case matters here: a folder that only looks like an allowed one is not it.
	if !slices.ContainsFunc(hkAllowedDirs, func(dir string) bool { return strings.HasPrefix(name, dir) }) ||
		slices.Contains(hkRefusedFiles, lower) ||
		slices.ContainsFunc(hkRefusedWords, func(w string) bool { return strings.Contains(lower, w) }) {
		return refused
	}
	switch path.Ext(lower) {
	case ".lock", ".pem", ".key", ".pub", ".mod", ".sum":
		return refused
	}
	return ""
}

// hkPrivate is what identifies this installation.
type hkPrivate struct {
	domains []string // matched anywhere
	names   []string // matched as a whole word
}

func (s *Service) hkPrivateLocked() hkPrivate {
	var p hkPrivate
	domain := func(raw string) {
		u, err := url.Parse(raw)
		if err != nil {
			return
		}
		host := strings.ToLower(u.Hostname())
		// A name without a dot is a service of the Compose files, which are public.
		if _, err := netip.ParseAddr(host); err == nil || !strings.Contains(host, ".") {
			if err == nil && host != "127.0.0.1" {
				p.domains = append(p.domains, host)
			}
			return
		}
		p.domains = append(p.domains, host)
		// factory.internal.example names the internal domain too.
		if _, parent, ok := strings.Cut(host, "."); ok {
			if first, _, more := strings.Cut(parent, "."); more && (len(first) > 3 || strings.Count(parent, ".") > 1) {
				p.domains = append(p.domains, parent)
			}
		}
	}
	domain(s.cfg.Origin)
	domain(s.cfg.MetricsURL)
	domain(s.cfg.NotifyURL)
	factoryOwner, factoryName, _ := strings.Cut(s.cfg.FactoryRepo, "/")
	repos := map[string]bool{}
	add := func(repo string) {
		if repo = strings.ToLower(repo); repo != "" && repo != s.cfg.FactoryRepo {
			repos[repo] = true
		}
	}
	for repo, project := range s.projects {
		add(repo)
		add(project.DeployRepo)
		domain(project.ProductionURL)
	}
	for k := range s.state.data.Items {
		repo, _ := splitKey(k)
		add(repo)
	}
	if s.prepareStore != nil {
		s.prepareStore.mu.Lock()
		for _, r := range s.prepareStore.data.Records {
			if r != nil {
				add(r.Repo)
			}
		}
		s.prepareStore.mu.Unlock()
	}
	word := func(name string) {
		// A shorter name is found inside ordinary words, and the full name is always matched.
		if len(name) >= 4 && name != factoryName && name != factoryOwner {
			p.names = append(p.names, name)
		}
	}
	for _, repo := range slices.Sorted(maps.Keys(repos)) {
		owner, name, _ := strings.Cut(repo, "/")
		p.names = append(p.names, repo)
		word(owner)
		word(name)
	}
	word(strings.ToLower(strings.TrimSuffix(s.cfg.AppBot, "[bot]")))
	return p
}

var (
	hkIPv4   = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
	hkIPv6   = regexp.MustCompile(`(?i)[0-9a-f]{0,4}(?::[0-9a-f]{0,4}){2,7}`)
	hkEmail  = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}`)
	hkHome   = regexp.MustCompile(`(?:/home/|/Users/|\\Users\\)[A-Za-z0-9_][A-Za-z0-9_.-]*`)
	tailnet4 = netip.MustParsePrefix("100.64.0.0/10")
	tailnet6 = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
	public6  = netip.MustParsePrefix("2000::/3")
	// Addresses reserved for documentation, which identify nobody.
	hkExampleNets = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("2001:db8::/32")}
)

func privateAddress(raw string) bool {
	ip, err := netip.ParseAddr(raw)
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	if tailnet4.Contains(ip) || tailnet6.Contains(ip) {
		return true
	}
	if slices.ContainsFunc(hkExampleNets, func(n netip.Prefix) bool { return n.Contains(ip) }) {
		return false
	}
	if ip.Is6() {
		return public6.Contains(ip)
	}
	// Loopback, the private ranges of Docker and masks are in the public code.
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && ip.As4()[0] != 255 && ip.As4()[0] != 0
}

func exampleEmail(address string) bool {
	address = strings.ToLower(address)
	if address == "git@github.com" || address == "noreply@anthropic.com" {
		return true
	}
	_, domain, _ := strings.Cut(address, "@")
	for _, ok := range []string{"example.com", "example.org", "example.net", "users.noreply.github.com"} {
		if domain == ok {
			return true
		}
	}
	return strings.HasSuffix(domain, ".example") || strings.HasSuffix(domain, ".invalid") || strings.HasSuffix(domain, ".test")
}

func isWordByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= '0' && b <= '9'
}

// wordAt finds name in lower case text, not as part of a longer word.
func wordAt(text, name string) int {
	for from := 0; ; {
		i := strings.Index(text[from:], name)
		if i < 0 {
			return -1
		}
		i += from
		end := i + len(name)
		if (i == 0 || !isWordByte(text[i-1])) && (end == len(text) || !isWordByte(text[end])) {
			return i
		}
		from = i + 1
	}
}

// find names the kind of private data in a text, never the data.
func (p hkPrivate) find(text string) string {
	lower := strings.ToLower(text)
	for _, d := range p.domains {
		if strings.Contains(lower, d) {
			return "um domínio ou servidor desta instalação"
		}
	}
	for _, n := range p.names {
		if wordAt(lower, n) >= 0 {
			return "o nome de um projeto ou desta instalação"
		}
	}
	for _, m := range append(hkIPv4.FindAllString(text, -1), hkIPv6.FindAllString(text, -1)...) {
		if privateAddress(m) {
			return "um endereço IP"
		}
	}
	for _, m := range hkEmail.FindAllString(text, -1) {
		if !exampleEmail(m) {
			return "um endereço de e-mail"
		}
	}
	if hkHome.MatchString(text) {
		return "um diretório pessoal"
	}
	return ""
}

// redact takes the same data out of what the agent is given.
func (p hkPrivate) redact(text string) string {
	// Longer first, so that a subdomain does not leave its labels behind.
	domains := slices.SortedFunc(slices.Values(p.domains), func(a, b string) int { return len(b) - len(a) })
	for _, d := range domains {
		text = regexp.MustCompile(`(?i)(?:[a-z0-9-]+\.)*`+regexp.QuoteMeta(d)).ReplaceAllString(text, "[domain]")
	}
	names := slices.SortedFunc(slices.Values(p.names), func(a, b string) int { return len(b) - len(a) })
	for _, n := range names {
		re := regexp.MustCompile(`(?i)(^|[^a-z0-9])` + regexp.QuoteMeta(n) + `($|[^a-z0-9])`)
		// Twice: two names side by side share the character between them.
		text = re.ReplaceAllString(re.ReplaceAllString(text, "${1}[project]${2}"), "${1}[project]${2}")
	}
	for _, re := range []*regexp.Regexp{hkIPv4, hkIPv6} {
		text = re.ReplaceAllStringFunc(text, func(m string) string {
			if privateAddress(m) {
				return "[address]"
			}
			return m
		})
	}
	text = hkEmail.ReplaceAllStringFunc(text, func(m string) string {
		if exampleEmail(m) {
			return m
		}
		return "[email]"
	})
	return hkHome.ReplaceAllString(text, "[home]")
}

var (
	// A literal given to a name that looks like a credential. Code such as `token := g.token(ctx)` is not one.
	hkLiteralSecret = regexp.MustCompile(`(?i)(?:key|token|secret|passw(?:or)?d)[a-z0-9_]*["']?\s*(?::=|=|:)\s*["'\x60][^"'\x60\s$<{]{8,}["'\x60]`)
	hkBlob          = regexp.MustCompile(`[A-Za-z0-9+/=]{100,}`)
)

// hkSecret reports a credential, or a long encoded value that could hide one. In files other than code, the
// wider rules of the run history apply too.
func hkSecret(line string, code bool) bool {
	b := []byte(line)
	if len(findDeliverySecrets(b)) > 0 || hkBlob.MatchString(line) || hkLiteralSecret.MatchString(line) ||
		traceKnownTokRE.MatchString(line) || traceJWTRE.MatchString(line) || tracePEMRE.MatchString(line) ||
		traceURLCredsRE.MatchString(line) || traceBearerRE.MatchString(line) {
		return true
	}
	return !code && redactTraceSecrets(line) != line
}

func hkCodeFile(name string) bool {
	switch path.Ext(name) {
	case ".go", ".js", ".mjs", ".css", ".html":
		return true
	}
	return false
}

// hkScan checks one text that would be published.
func hkScan(p hkPrivate, text string, code bool) string {
	for line := range strings.SplitSeq(text, "\n") {
		if hkSecret(line, code) {
			return "uma possível credencial"
		}
	}
	return p.find(text)
}

// hkAddedLines are the new lines of the patch of one file.
func hkAddedLines(patch string) []string {
	var out []string
	hunk := false
	for line := range strings.SplitSeq(patch, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			hunk = false
		case strings.HasPrefix(line, "@@"):
			hunk = true
		// Inside a hunk every "+" is content, also one that reads like the "+++" header.
		case hunk && strings.HasPrefix(line, "+"):
			out = append(out, line[1:])
		}
	}
	return out
}

// hkCheckChange applies the fixed rules to the commit of the agent. An empty reason allows it.
func hkCheckChange(ctx context.Context, ck checkout, parent, commit string, private hkPrivate) ([]string, string, error) {
	raw, err := git(ctx, ck.private, "", nil, "diff-tree", "-r", "-z", "--no-renames", parent, commit)
	if err != nil {
		return nil, "", err
	}
	fields := bytes.Split(bytes.TrimSuffix(raw, []byte{0}), []byte{0})
	if len(raw) == 0 || len(fields)%2 != 0 {
		return nil, "A mudança proposta está vazia ou não pôde ser lida.", nil
	}
	if len(fields)/2 > hkMaxFiles {
		return nil, fmt.Sprintf("A mudança altera mais de %d arquivos.", hkMaxFiles), nil
	}
	var files []string
	var added []string
	total := 0
	for i := 0; i < len(fields); i += 2 {
		meta, name := strings.Fields(strings.TrimPrefix(string(fields[i]), ":")), string(fields[i+1])
		if len(meta) != 5 {
			return nil, "A mudança proposta não pôde ser lida.", nil
		}
		if reason := hkRefusedPath(name); reason != "" {
			return nil, reason, nil
		}
		// Only a changed file, or a new ordinary one: no deletion, link, submodule or mode change.
		if !(meta[4] == "M" && meta[0] == meta[1] && (meta[1] == "100644" || meta[1] == "100755")) && !(meta[4] == "A" && meta[1] == "100644") {
			return nil, "A mudança apaga um arquivo, muda permissões ou cria algo que não é um arquivo comum.", nil
		}
		blob, err := git(ctx, ck.private, "", nil, "cat-file", "blob", meta[3])
		if err != nil {
			return nil, "", err
		}
		if bytes.IndexByte(blob, 0) >= 0 || !utf8.Valid(blob) {
			return nil, "A mudança contém um arquivo binário.", nil
		}
		patch, err := git(ctx, ck.private, "", nil, "diff", "--no-renames", "--no-ext-diff", "--no-textconv", "--text", parent, commit, "--", name)
		if err != nil {
			return nil, "", err
		}
		if total += len(patch); total > hkMaxPatch {
			return nil, "A mudança é grande demais.", nil
		}
		lines := hkAddedLines(string(patch))
		for _, line := range lines {
			if len(line) > hkMaxLineBytes {
				return nil, "A mudança tem uma linha longa demais para revisar.", nil
			}
			// Invisible characters can make a reviewer read something else than what runs.
			if strings.ContainsFunc(line, func(r rune) bool {
				return r != '\t' && r != '\r' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r))
			}) {
				return nil, "A mudança tem caracteres invisíveis ou de controle.", nil
			}
		}
		if what := hkScan(private, name+"\n"+strings.Join(lines, "\n"), hkCodeFile(name)); what != "" {
			return nil, "A mudança em " + strconv.Quote(name) + " contém " + what + ".", nil
		}
		files, added = append(files, name), append(added, lines...)
	}
	stat, err := git(ctx, ck.private, "", nil, "diff", "--no-renames", "--text", "--numstat", parent, commit)
	if err != nil {
		return nil, "", err
	}
	changed := 0
	for row := range strings.SplitSeq(strings.TrimSpace(string(stat)), "\n") {
		cols := strings.Fields(row)
		if len(cols) < 3 {
			return nil, "A mudança proposta não pôde ser lida.", nil
		}
		plus, e1 := strconv.Atoi(cols[0])
		minus, e2 := strconv.Atoi(cols[1])
		if e1 != nil || e2 != nil {
			return nil, "A mudança contém um arquivo binário.", nil
		}
		changed += plus + minus
	}
	if changed > hkMaxLines {
		return nil, fmt.Sprintf("A mudança tem mais de %d linhas.", hkMaxLines), nil
	}
	return files, "", nil
}

// hkPullText is the fixed text of the pull request. Only the cause and the fix come from the agent, each in a
// block where a link, a mention or "closes #1" does nothing.
func hkPullText(code, fingerprint string, d hkDiagnosis, files []string) (string, string) {
	block := func(text string) string {
		return "~~~text\n" + strings.NewReplacer("~", "-", "`", "'").Replace(text) + "\n~~~\n"
	}
	title := fmt.Sprintf("fix: proposal of the Housekeeper for %s (%s)", code, fingerprint)
	var b strings.Builder
	b.WriteString("The Housekeeper of the factory proposes this change. A program wrote the cause, the fix and the code: review all of it before merging.\n\n")
	fmt.Fprintf(&b, "Problem code: `%s`\nConfidence: %s\n\n", code, d.Confidence)
	b.WriteString("### Cause\n\n" + block(d.Cause) + "\n### Fix\n\n" + block(d.FixSummary) + "\n### Files\n\n")
	for _, f := range files {
		b.WriteString("- `" + f + "`\n")
	}
	b.WriteString("\nThe evidence stays on the dashboard of the installation.\n")
	return title, b.String()
}

func hkBranch(fingerprint string) string { return "housekeeper/" + fingerprint }

// hkVerify turns the checkout into a commit and checks everything that would be published.
func (s *Service) hkVerify(ctx context.Context, run *hkRun, d hkAnswer, raw string) (string, string, error) {
	ck := s.checkout(card{repo: s.cfg.FactoryRepo}, run.ID)
	commit, err := ck.importCommit(ctx, run.Parent, "Housekeeper: proposed fix "+run.Fingerprint)
	var secret secretChangeError
	switch {
	case errors.Is(err, errEmptyChange):
		return "", "O agente disse que corrigiu, mas nenhum arquivo mudou.", nil
	case errors.As(err, &secret):
		return "", "A mudança contém uma possível credencial.", nil
	case errors.Is(err, errUnsafeTree):
		return "", "A mudança toca um caminho protegido ou deixou um arquivo inseguro (um link, por exemplo).", nil
	case err != nil:
		return "", "", err
	}
	s.mu.Lock()
	private := s.hkPrivateLocked()
	var code string
	if c := s.hkStateLocked().Cases[run.Fingerprint]; c != nil {
		code = c.Code
	}
	s.mu.Unlock()
	files, reason, err := hkCheckChange(ctx, ck, run.Parent, commit, private)
	if err != nil || reason != "" {
		return "", reason, err
	}
	title, body := hkPullText(code, run.Fingerprint, d.hkDiagnosis, files)
	// Also what the agent wrote before it was cleaned: data it should not have is a reason to stop.
	if what := hkScan(private, strings.Join([]string{d.rawCause, d.rawFix, title, body}, "\n"), false); what != "" {
		return "", "O texto do diagnóstico contém " + what + ".", nil
	}
	return commit, "", nil
}

func (g *GitHub) hkDefaultBranch(ctx context.Context, repo, token string) (string, error) {
	var metadata struct {
		Default string `json:"default_branch"`
	}
	if err := g.gitDataRequest(ctx, repo, token, "GET", "", nil, &metadata); err != nil {
		return "", err
	}
	if !branchPattern.MatchString(metadata.Default) || strings.HasPrefix(metadata.Default, "factory/") || strings.HasPrefix(metadata.Default, "housekeeper/") {
		return "", errors.New("invalid default branch")
	}
	return metadata.Default, nil
}

// hkPublished is how a publication ended: a pull request, one that was already open, or why there is none.
type hkPublished struct {
	number int
	commit string
	reason string
}

func (s *Service) hkPublish(ctx context.Context, run *hkRun, code string, d hkDiagnosis, previous string) (hkPublished, error) {
	repo := s.cfg.FactoryRepo
	denied := hkPublished{reason: hkNoAccess}
	token, err := s.g.factoryToken(ctx, repo)
	if noAccess(err) {
		return denied, nil
	}
	if err != nil {
		return hkPublished{}, err
	}
	owner, _, _ := strings.Cut(repo, "/")
	branchName := hkBranch(run.Fingerprint)
	var open []pull
	err = s.g.gitDataRequest(ctx, repo, token, "GET", "/pulls?state=open&head="+url.QueryEscape(owner+":"+branchName), nil, &open)
	if noAccess(err) {
		return denied, nil
	}
	if err != nil {
		return hkPublished{}, err
	}
	for _, p := range open {
		if p.Head.matches(repo, branchName) && p.Number > 0 {
			out := hkPublished{number: p.Number}
			// A lost answer to the creation leaves the pull request there.
			if p.Head.SHA == run.Commit {
				out.commit = run.Commit
			} else {
				out.reason = "Já havia um pull request aberto para este problema; nenhum outro foi aberto."
			}
			return out, nil
		}
	}
	ck := s.checkout(card{repo: repo}, run.ID)
	files, _, err := ck.changes(ctx, run.Parent, run.Commit)
	if err != nil {
		return hkPublished{}, err
	}
	remote, err := ck.remote(ctx, token, branchName)
	if err != nil {
		return hkPublished{}, err
	}
	// Only a branch the factory left there is overwritten.
	if remote != "" && remote != run.Commit && remote != previous {
		return hkPublished{reason: "A branch " + branchName + " tem um conteúdo que a factory não enviou."}, nil
	}
	if err := ck.push(ctx, token, branchName, remote, run.Commit, ""); err != nil {
		return hkPublished{}, err
	}
	title, body := hkPullText(code, run.Fingerprint, d, files)
	var created pull
	err = s.g.gitDataRequest(ctx, repo, token, "POST", "/pulls",
		map[string]any{"title": title, "head": branchName, "base": run.Base, "body": body, "draft": true}, &created)
	if noAccess(err) {
		// Never a pull request that is not a draft.
		return hkPublished{commit: run.Commit, reason: "O GitHub recusou o pull request em rascunho."}, nil
	}
	if err != nil {
		return hkPublished{}, err
	}
	if created.Number <= 0 {
		return hkPublished{}, errors.New("invalid pull request response from GitHub")
	}
	return hkPublished{number: created.Number, commit: run.Commit}, nil
}

func (s *Service) hkPublishStep(ctx context.Context, run *hkRun) error {
	s.mu.Lock()
	var code, previous string
	var d *hkDiagnosis
	if c := s.hkStateLocked().Cases[run.Fingerprint]; c != nil {
		code, previous, d = c.Code, c.Commit, c.Diagnosis
	}
	s.mu.Unlock()
	if d == nil {
		return s.hkFinish(run, "O diagnóstico se perdeu antes da publicação.")
	}
	out, err := s.hkPublish(ctx, run, code, *d, previous)
	const failed = "Não foi possível abrir o pull request no GitHub."
	if err != nil {
		if saveErr := s.hkSet(func(*housekeeperState) { run.Errors++ }); saveErr != nil {
			return saveErr
		}
		if run.Errors < hkMaxErrors {
			return err
		}
		out = hkPublished{reason: failed}
	}
	if err := s.hkSet(func(h *housekeeperState) {
		if c := h.Cases[run.Fingerprint]; c != nil {
			c.NotPublished = out.reason
			if out.number > 0 {
				c.PR, c.PRClosed = out.number, false
			}
			if out.commit != "" {
				c.Commit = out.commit
			}
		}
	}); err != nil {
		return err
	}
	slog.Info("housekeeper publication", "run_id", run.ID, "pull", out.number, "reason", out.reason)
	return s.hkFinish(run, "")
}

// hkRefreshPulls notices, once in a while, which pull requests the owner merged or closed.
func (s *Service) hkRefreshPulls(ctx context.Context, now time.Time) {
	s.mu.Lock()
	h := s.hkStateLocked()
	open := map[string]int{}
	if now.Sub(h.Checked) >= hkPullInterval {
		for fp, c := range h.Cases {
			if c.PR > 0 && !c.PRClosed {
				open[fp] = c.PR
			}
		}
	}
	if len(open) > 0 {
		h.Checked = now
	}
	s.mu.Unlock()
	if len(open) == 0 || s.cfg.FactoryRepo == "" {
		return
	}
	token, err := s.g.factoryToken(ctx, s.cfg.FactoryRepo)
	if err != nil {
		return
	}
	for fp, number := range open {
		var p pull
		if err := s.g.gitDataRequest(ctx, s.cfg.FactoryRepo, token, "GET", pullPath(number), nil, &p); err != nil || p.State != "closed" {
			continue
		}
		if err := s.hkSet(func(h *housekeeperState) {
			if c := h.Cases[fp]; c != nil && c.PR == number {
				c.PRClosed = true
			}
		}); err != nil {
			return
		}
	}
}
