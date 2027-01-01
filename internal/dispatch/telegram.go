package dispatch

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

const telegramConfirmationTTL = 5 * time.Minute
const telegramReadyLimit = 5
const telegramCreateLimit = 20

var telegramKeyPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

type telegramState struct {
	Day           string
	Ready, Create int
	Guide         int                 `json:",omitempty"`
	Created       map[int64]time.Time // Original /nova update, including uncertain GitHub POSTs.
}

type telegramRequest struct {
	Owner   int64  `json:"owner"`
	Update  int64  `json:"update"`
	Command string `json:"command"`
	Args    string `json:"args"`
}

type telegramButton struct {
	Label string `json:"label"`
	Token string `json:"token"`
}

type telegramReply struct {
	Text         string           `json:"text"`
	Confirmation string           `json:"confirmation,omitempty"`
	Digest       string           `json:"digest,omitempty"`
	Buttons      []telegramButton `json:"buttons,omitempty"`
}

type telegramChoice struct {
	expires time.Time
	command string
	args    string
}

type telegramConfirmation struct {
	expires time.Time
	update  int64
	create  *createItemRequest
	connect string
	repo    string
	number  int
	to      string
	from    string
	digest  string
	message *board.Message // /orientar (messages_telegram.go)
}

type telegramAPI struct {
	service *Service
	owner   int64
	key     [32]byte
	busy    chan struct{}
	window  time.Time
	count   int
	pending map[string]telegramConfirmation
	choices map[string]telegramChoice
}

// TelegramHandler is served exclusively on the private command socket.
func (s *Service) TelegramHandler(owner int64, secret string) (http.Handler, error) {
	if owner <= 0 || !telegramKeyPattern.MatchString(secret) || !s.notifyEnabled() {
		return nil, fmt.Errorf("Telegram commands require a positive owner ID, a 32-byte hex key, and notifications")
	}
	return &telegramAPI{
		service: s, owner: owner, key: sha256.Sum256([]byte("Bearer " + secret)),
		busy: make(chan struct{}, 1), pending: make(map[string]telegramConfirmation),
		choices: make(map[string]telegramChoice),
	}, nil
}

func (a *telegramAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.EscapedPath() != "/v1/command" || r.URL.RawQuery != "" || r.URL.ForceQuery || r.Method != "POST" {
		w.WriteHeader(404)
		return
	}
	key := sha256.Sum256([]byte(r.Header.Get("Authorization")))
	if subtle.ConstantTimeCompare(key[:], a.key[:]) != 1 || len(r.Header.Values("Authorization")) != 1 {
		w.WriteHeader(403)
		return
	}
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || kind != "application/json" || r.Header.Get("Content-Encoding") != "" {
		w.WriteHeader(415)
		return
	}
	select {
	case a.busy <- struct{}{}:
		defer func() { <-a.busy }()
	default:
		w.WriteHeader(429)
		return
	}
	now := utcNow()
	if now.Sub(a.window) >= time.Minute {
		a.window, a.count = now, 0
	}
	a.count++
	if a.count > 30 {
		w.WriteHeader(429)
		return
	}
	var req telegramRequest
	body := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	body.DisallowUnknownFields()
	if body.Decode(&req) != nil || body.Decode(new(any)) != io.EOF || req.Update < 1 {
		w.WriteHeader(400)
		return
	}
	if req.Owner != a.owner {
		w.WriteHeader(403)
		return
	}
	reply(w, 200, a.command(r.Context(), req, now))
}

func telegramText(text string) telegramReply { return telegramReply{Text: text} }

func telegramLink(raw, label string) string {
	if safe := safeNotifyHTTPSURL(raw); safe != "" {
		return fmt.Sprintf(`<a href="%s">%s</a>`, html.EscapeString(safe), html.EscapeString(label))
	}
	return html.EscapeString(label)
}

func telegramTitle(title string) string {
	return html.EscapeString(sanitizeNotifyTitle(title))
}

func (a *telegramAPI) command(ctx context.Context, req telegramRequest, now time.Time) telegramReply {
	s := a.service
	for id, p := range a.pending {
		if !now.Before(p.expires) {
			delete(a.pending, id)
		}
	}
	for id, ch := range a.choices {
		if !now.Before(ch.expires) {
			delete(a.choices, id)
		}
	}
	switch req.Command {
	case "ajuda":
		orient := ""
		if s.agentMode() {
			orient = "\n/orientar [projeto] número texto — falar com o agente de uma tarefa"
		}
		return telegramText("/projeto — conectar um projeto\n/nova — criar um item\n/mover — mudar a etapa" + orient + "\n/quadro — ver os itens\n/status — ver o que está rodando\n/metricas [hoje|7d|30d] [projeto] — uso da fábrica")
	case "pick":
		id := strings.TrimSpace(req.Args)
		ch, ok := a.choices[id]
		delete(a.choices, id)
		if !ok {
			return telegramText("Opção vencida ou já usada. Envie o comando de novo.")
		}
		return a.command(ctx, telegramRequest{Owner: req.Owner, Update: req.Update, Command: ch.command, Args: ch.args}, now)
	case "projeto":
		return a.project(ctx, strings.TrimSpace(req.Args), now)
	case "nova":
		return a.newItem(req, now)
	case "preparar":
		if _, err := s.StartPreparation(ctx, req.Args); err != nil {
			return telegramText("Não foi possível iniciar a preparação.\n" + telegramLink(s.cfg.Origin+"/#projects", "Abrir projetos no painel"))
		}
		return telegramText("Preparação iniciada.\n" + telegramLink(s.cfg.Origin+"/#projects", "Acompanhar no painel"))
	case "mover":
		return a.prepareMove(ctx, strings.Fields(req.Args), now)
	case "confirm":
		id := strings.TrimSpace(req.Args)
		p, ok := a.pending[id]
		delete(a.pending, id)
		if !ok {
			return telegramText("Confirmação vencida ou já usada. Envie o comando de novo.")
		}
		return a.confirm(ctx, p, now)
	case "orientar":
		return a.orient(ctx, req, now)
	case "quadro":
		return s.telegramBoard()
	case "status":
		return s.telegramStatus(ctx)
	case "metricas":
		return a.telegramMetrics(now, strings.Fields(req.Args))
	default:
		return telegramText("Use /ajuda.")
	}
}

func (a *telegramAPI) addChoice(command, args, label string, now time.Time) (telegramButton, bool) {
	if len(a.choices) >= 128 {
		return telegramButton{}, false
	}
	id := rand.Text()
	a.choices[id] = telegramChoice{expires: now.Add(telegramConfirmationTTL), command: command, args: args}
	return telegramButton{Label: truncateRunes(label, 48), Token: id}, true
}

func repoShortName(repo string) string {
	if _, name, ok := strings.Cut(repo, "/"); ok && name != "" {
		return name
	}
	return repo
}

// resolveProject resolves an omitted repo (when exactly one project is connected),
// a full owner/repo, or a unique short repo name. Ambiguous short names return candidates.
func (a *telegramAPI) resolveProject(raw string) (string, []string, bool) {
	projects := a.service.projectSnapshot()
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" {
		if len(projects) == 1 {
			return projects[0].Repo, nil, true
		}
		return "", nil, false
	}
	if strings.Contains(trimmed, "/") {
		return trimmed, nil, true
	}
	var matches []string
	for _, p := range projects {
		if strings.EqualFold(repoShortName(p.Repo), trimmed) {
			matches = append(matches, p.Repo)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil, true
	}
	if len(matches) > 1 {
		return "", matches, false
	}
	return "", nil, false
}

func (a *telegramAPI) projectChoicesReply(text, command string, argsFor func(repo string) string, repos []string, now time.Time) telegramReply {
	var buttons []telegramButton
	for _, repo := range repos {
		if btn, ok := a.addChoice(command, argsFor(repo), repo, now); ok {
			buttons = append(buttons, btn)
		}
	}
	return telegramReply{Text: text, Buttons: buttons}
}

func (a *telegramAPI) prepare(p telegramConfirmation, now time.Time, text string) telegramReply {
	if len(a.pending) >= 64 {
		return telegramText("Há confirmações demais. Aguarde cinco minutos e tente de novo.")
	}
	id := rand.Text()
	p.expires = now.Add(telegramConfirmationTTL)
	a.pending[id] = p
	return telegramReply{Text: text, Confirmation: id, Digest: p.digest}
}

func formatTelegramApprovalMessage(repo string, number int, title, digest, linkURL string) string {
	lines := []string{"✅ <b>Aprovação pelo Telegram</b>"}
	header := html.EscapeString(repo) + " · #" + strconv.Itoa(number)
	if clean := sanitizeNotifyTitle(title); clean != "" {
		header += " " + html.EscapeString(clean)
	}
	lines = append(lines, header, "Aprovação registrada pelo Telegram · versão "+html.EscapeString(digest[:min(len(digest), 12)]))
	if safe := safeNotifyHTTPSURL(linkURL); safe != "" {
		lines = append(lines, `<a href="`+html.EscapeString(safe)+`">Abrir item</a>`)
	}
	return truncateRunes(strings.Join(lines, "\n"), notifyTextMaxRunes)
}

func (a *telegramAPI) project(ctx context.Context, repo string, now time.Time) telegramReply {
	s := a.service
	if repo == "" {
		avail, err := s.ListAvailableRepositories(ctx, false)
		if err != nil {
			return telegramText("Envie /projeto organização/repositório.\n" + telegramLink(s.cfg.Origin+"/#projects", "Ver projetos no painel"))
		}
		var unconnected []availableRepoView
		shortCounts := map[string]int{}
		for _, r := range avail.Repositories {
			if r.Connected || r.Archived || r.Disabled {
				continue
			}
			unconnected = append(unconnected, r)
			shortCounts[strings.ToLower(repoShortName(r.Repo))]++
		}
		if len(unconnected) == 0 {
			return telegramText("Nenhum repositório novo disponível para conectar.\n" + telegramLink(s.cfg.Origin+"/#projects", "Ver projetos no painel"))
		}
		shown := min(len(unconnected), 8)
		var buttons []telegramButton
		for _, r := range unconnected[:shown] {
			label := repoShortName(r.Repo)
			if shortCounts[strings.ToLower(label)] > 1 {
				label = r.Repo
			}
			if btn, ok := a.addChoice("projeto", r.Repo, label, now); ok {
				buttons = append(buttons, btn)
			}
		}
		text := "Escolha um repositório para conectar."
		if len(unconnected) > shown {
			text += fmt.Sprintf("\nMostrando %d de %d disponíveis. %s", shown, len(unconnected), telegramLink(s.cfg.Origin+"/#projects", "Ver todos no painel"))
		} else {
			text += "\n" + telegramLink(s.cfg.Origin+"/#projects", "Abrir projetos no painel")
		}
		return telegramReply{Text: text, Buttons: buttons}
	}
	report, err := s.CheckProjectReadiness(ctx, repo, nil)
	if err != nil {
		return telegramText("Não foi possível verificar o projeto.\n" + telegramLink(s.cfg.Origin+"/#projects", "Abrir projetos"))
	}
	if !report.Ready {
		text := "O projeto precisa de ajustes. Prepare-o para iniciar o diagnóstico.\n" + telegramLink(s.cfg.Origin+"/#projects", "Ver no painel")
		button, ok := a.addChoice("preparar", report.Repo, "Preparar projeto", now)
		if !ok {
			return telegramText(text)
		}
		return telegramReply{Text: text, Buttons: []telegramButton{button}}
	}
	return a.prepare(telegramConfirmation{connect: report.Repo}, now,
		"Conectar <b>"+html.EscapeString(report.Repo)+"</b>?\nA confirmação vence em 5 minutos.")
}

type telegramField struct {
	id, label, heading string
	required           bool
}
type telegramTemplate struct {
	kind   string
	fields []telegramField
}

var telegramTemplates = map[string]telegramTemplate{
	"funcionalidade": {"feature", []telegramField{{"problem", "Descrição", "Problem & Goal", true}, {"acceptance", "Aceite", "Initial Acceptance Criteria", true}, {"out_of_scope", "Fora do escopo", "Non-Goals / Constraints", false}}},
	"erro":           {"bug", []telegramField{{"description", "Descrição", "Summary", true}, {"reproduction", "Reprodução", "Steps to Reproduce", true}, {"acceptance", "Aceite", "Acceptance Criteria", true}}},
	"melhoria":       {"improvement", []telegramField{{"summary", "Descrição", "Desired Improvement", true}, {"acceptance", "Aceite", "Acceptance Criteria", true}}},
	"debito":         {"tech-debt", []telegramField{{"context", "Descrição", "Problem & Motivation", true}, {"acceptance", "Aceite", "Acceptance Criteria", true}}},
	"seguranca":      {"security", []telegramField{{"vulnerability", "Descrição", "Vulnerability or Hardening Target", true}, {"acceptance", "Aceite", "Acceptance Criteria", true}}},
}

var telegramSensitiveFields = []struct{ label, github string }{
	{"Login (sim/não)", "Touches login, authentication, or authorization"},
	{"Pagamento (sim/não)", "Touches payments or billing"},
	{"Banco (sim/não)", "Touches database schema, migrations, or data access"},
	{"Segredos (sim/não)", ""},
}

func telegramTemplateFields(t telegramTemplate) string {
	var lines []string
	for _, f := range t.fields {
		lines = append(lines, f.label+":")
	}
	for _, field := range telegramSensitiveFields {
		lines = append(lines, field.label+":")
	}
	return strings.Join(append(lines, "Prioridade (alta/média/baixa):"), "\n")
}

func normalizeTelegramTemplate(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "débito":
		return "debito"
	case "segurança":
		return "seguranca"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func (a *telegramAPI) newItem(req telegramRequest, now time.Time) telegramReply {
	header, templateBody, filled := strings.Cut(strings.TrimSpace(req.Args), "\n")
	fields := strings.Fields(header)
	if len(fields) == 0 {
		return telegramText("Escolha um modelo com /nova funcionalidade, /nova erro, /nova melhoria, /nova debito ou /nova seguranca.")
	}
	templateKey := normalizeTelegramTemplate(fields[0])
	template, ok := telegramTemplates[templateKey]
	if !ok {
		return telegramText("Modelo desconhecido. Envie /nova para ver as opções.\n\n<pre>/nova " + html.EscapeString(req.Args) + "</pre>")
	}
	if !filled {
		if len(a.service.projectSnapshot()) == 1 {
			return telegramText("Copie a mensagem e preencha os campos.\n\n<pre>/nova " + templateKey +
				"\nTítulo: \n" + telegramTemplateFields(template) + "</pre>")
		}
		return telegramText("Copie a mensagem e preencha os campos.\n\n<pre>/nova " + templateKey +
			" organização/repositório\nTítulo: \n" + telegramTemplateFields(template) + "</pre>")
	}
	if len(fields) > 2 {
		return telegramText("Informe o projeto na primeira linha, depois do modelo.\n\n<pre>/nova " + html.EscapeString(req.Args) + "</pre>")
	}
	rawRepo := ""
	if len(fields) == 2 {
		rawRepo = fields[1]
	}
	repo, ambiguous, ok := a.resolveProject(rawRepo)
	if len(ambiguous) > 1 {
		return a.projectChoicesReply("Mais de um projeto tem esse nome. Escolha qual:", "nova",
			func(r string) string { return templateKey + " " + r + "\n" + templateBody }, ambiguous, now)
	}
	if !ok {
		if rawRepo == "" {
			return telegramText("Informe o projeto na primeira linha, depois do modelo.\n\n<pre>/nova " + html.EscapeString(req.Args) + "</pre>")
		}
		return telegramText("Projeto não encontrado.\n\n<pre>/nova " + html.EscapeString(req.Args) + "</pre>")
	}
	values := map[string]string{}
	labels := []string{"Título"}
	for _, field := range template.fields {
		labels = append(labels, field.label)
	}
	for _, field := range telegramSensitiveFields {
		labels = append(labels, field.label)
	}
	labels = append(labels, "Prioridade (alta/média/baixa)")
	current := ""
	for _, line := range strings.Split(templateBody, "\n") {
		matched := false
		for _, label := range labels {
			if value, found := strings.CutPrefix(line, label+":"); found {
				current = label
				values[label] = strings.TrimSpace(value)
				matched = true
				break
			}
		}
		if !matched && current != "" {
			values[current] += "\n" + line
		}
	}
	var missing []string
	if strings.TrimSpace(values["Título"]) == "" {
		missing = append(missing, "Título")
	}
	var sections []string
	for _, field := range template.fields {
		value := strings.TrimSpace(values[field.label])
		if field.required && value == "" {
			missing = append(missing, field.label)
		}
		if value != "" {
			sections = append(sections, "## "+field.heading+"\n\n"+value)
		}
	}
	sensitive := false
	for _, field := range telegramSensitiveFields {
		label := field.label
		switch strings.ToLower(strings.TrimSpace(values[label])) {
		case "sim":
			sensitive = true
		case "não", "nao":
		default:
			missing = append(missing, label)
		}
	}
	priority := map[string]string{"alta": "high", "média": "medium", "media": "medium", "baixa": "low"}[strings.ToLower(strings.TrimSpace(values["Prioridade (alta/média/baixa)"]))]
	if priority == "" {
		missing = append(missing, "Prioridade (alta/média/baixa)")
	}
	if len(missing) != 0 || strings.ContainsRune(templateBody, 0) {
		return telegramText("Confira os campos: " + html.EscapeString(strings.Join(missing, ", ")) + ".\n\n<pre>/nova " + html.EscapeString(req.Args) + "</pre>")
	}
	body := strings.Join(sections, "\n\n")
	create := createItemRequest{Repo: repo, Title: strings.TrimSpace(values["Título"]), Body: body, Type: template.kind, Priority: priority, Sensitive: sensitive}
	if failure := a.service.validateCreateItem(create); failure != nil {
		return telegramText(html.EscapeString(failure.message) + "\n\n<pre>/nova " + html.EscapeString(req.Args) + "</pre>")
	}
	return a.prepare(telegramConfirmation{create: &create, update: req.Update}, now,
		fmt.Sprintf("Criar este item em <b>%s</b>?\n%s\n\n%s\nPrioridade: %s · Sensível: %t\n\nA confirmação vence em 5 minutos.",
			html.EscapeString(create.Repo), telegramTitle(create.Title), html.EscapeString(truncateRunes(body, 1200)), html.EscapeString(priority), sensitive))
}

var telegramStagePT = map[string]string{
	"backlog":  "backlog",
	"refining": "refinamento",
	"ready":    "pronto",
}

func (a *telegramAPI) prepareMove(ctx context.Context, args []string, now time.Time) telegramReply {
	s := a.service
	var rawRepo, rawNum, rawStage string
	switch len(args) {
	case 1:
		rawNum = args[0]
	case 2:
		if _, err := strconv.Atoi(strings.TrimPrefix(args[0], "#")); err == nil {
			rawNum, rawStage = args[0], args[1]
		} else {
			rawRepo, rawNum = args[0], args[1]
		}
	case 3:
		rawRepo, rawNum, rawStage = args[0], args[1], args[2]
	default:
		if len(s.projectSnapshot()) == 1 {
			return telegramText("Use /mover número [etapa].\nEtapas: backlog, refinamento ou pronto.")
		}
		return telegramText("Use /mover projeto número [etapa].\nEtapas: backlog, refinamento ou pronto.")
	}
	number, err := strconv.Atoi(strings.TrimPrefix(rawNum, "#"))
	if err != nil || number < 1 {
		return telegramText("Informe um número de item válido.")
	}
	repo, ambiguous, ok := a.resolveProject(rawRepo)
	if len(ambiguous) > 1 {
		suffix := ""
		if rawStage != "" {
			suffix = " " + rawStage
		}
		return a.projectChoicesReply("Mais de um projeto tem esse nome. Escolha qual:", "mover",
			func(r string) string { return r + " " + strconv.Itoa(number) + suffix }, ambiguous, now)
	}
	if !ok || !validRepo(repo) {
		if rawRepo == "" {
			return telegramText("Informe o projeto: /mover projeto número [etapa].")
		}
		return telegramText("Informe um projeto válido.")
	}
	if rawStage == "" {
		return a.moveStageButtons(ctx, repo, number, now)
	}
	to := map[string]string{"backlog": "backlog", "refinamento": "refining", "pronto": "ready"}[strings.ToLower(rawStage)]
	if to == "" {
		return s.telegramDashboardMove(repo, number)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, _, failure := s.telegramMoveCard(ctx, repo, number, to)
	if failure != "" {
		return telegramText(failure)
	}
	digest := contentVersion(c.issue)
	pausedNote := ""
	if to == "ready" && s.isProjectPausedLocked(repo) {
		pausedNote = "\nO projeto está pausado; o trabalho começa quando ele for retomado."
	}
	return a.prepare(telegramConfirmation{repo: repo, number: number, from: c.item.Stage, to: to, digest: digest}, now,
		fmt.Sprintf("Mover #%d para <b>%s</b>?\n%s\nVersão <code>%s</code> · %s%s\nA confirmação vence em 5 minutos.",
			number, notifyStageLabel(to), telegramTitle(c.issue.Title), digest[:12],
			telegramLink(s.dashboardItemURL(repo, number), "Ler item no painel"), pausedNote))
}

func (a *telegramAPI) moveStageButtons(ctx context.Context, repo string, number int, now time.Time) telegramReply {
	s := a.service
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fatal != nil || s.projects[strings.ToLower(repo)].Repo == "" {
		return telegramText("Projeto indisponível.")
	}
	c, err := s.readCard(ctx, repo, number)
	if err != nil {
		return telegramText("Não foi possível ler o item no GitHub.")
	}
	r := s.state.data.Items[key(repo, number)]
	if !c.accepted {
		return telegramText("O item ainda não foi aceito.\n" + telegramLink(s.dashboardItemURL(repo, number), "Abrir item"))
	}
	allowed := moves(c, r)
	var buttons []telegramButton
	readyNeedsDashboard := false
	for _, stage := range []string{"backlog", "refining", "ready"} {
		if !slices.Contains(allowed, stage) {
			continue
		}
		if failure := s.telegramMoveAllowed(ctx, c, r, stage); failure != "" {
			if stage == "ready" {
				readyNeedsDashboard = true
			}
			continue
		}
		ptStage := telegramStagePT[stage]
		if btn, ok := a.addChoice("mover", repo+" "+strconv.Itoa(number)+" "+ptStage, notifyStageLabel(stage), now); ok {
			buttons = append(buttons, btn)
		}
	}
	if len(buttons) == 0 {
		return telegramText("Nenhum movimento disponível pelo Telegram.\n" + telegramLink(s.dashboardItemURL(repo, number), "Abrir item"))
	}
	text := fmt.Sprintf("Mover #%d (%s) de <b>%s</b> para qual etapa?", number, telegramTitle(c.issue.Title), notifyStageLabel(c.item.Stage))
	if readyNeedsDashboard {
		text += "\nAprovar para Pronto exige revisão no painel: " + telegramLink(s.dashboardItemURL(repo, number), "Abrir item")
	}
	return telegramReply{Text: text, Buttons: buttons}
}

func (s *Service) telegramDashboardMove(repo string, number int) telegramReply {
	return telegramText("Esse movimento precisa ser feito no painel.\n" + telegramLink(s.dashboardItemURL(repo, number), "Abrir item"))
}

func (s *Service) telegramMoveAllowed(ctx context.Context, c card, r *record, to string) string {
	if to == "ready" {
		// Refuse re-approvals of changes, production approvals and uncertain sensitive data.
		// The workflow also checks the actual diff before any branch is pushed.
		if c.item.Sensitive || c.item.Blocked || c.item.Type == nil || *c.item.Type == "security" ||
			(c.item.OwnerAction != nil && *c.item.OwnerAction == "approve_production") ||
			(approvalType(*c.item.Type) && (r == nil || !r.LeadDone || !hasSpec(c))) ||
			(r != nil && (r.Head != "" || r.Pull != 0 || r.BlockPending || r.ProductionPR != "")) ||
			s.telegramSensitive(ctx, c) {
			return s.telegramDashboardMove(c.repo, c.issue.Number).Text
		}
	}
	if !c.accepted || !slices.Contains(moves(c, r), to) {
		return "O item mudou ou esse movimento não é permitido.\n" +
			telegramLink(s.dashboardItemURL(c.repo, c.issue.Number), "Abrir item")
	}
	return ""
}

func (s *Service) telegramMoveCard(ctx context.Context, repo string, number int, to string) (card, *record, string) {
	if s.fatal != nil || s.projects[strings.ToLower(repo)].Repo == "" {
		return card{}, nil, "Projeto indisponível."
	}
	c, err := s.readCard(ctx, repo, number)
	if err != nil {
		return card{}, nil, "Não foi possível ler o item no GitHub."
	}
	r := s.state.data.Items[key(repo, number)]
	if failure := s.telegramMoveAllowed(ctx, c, r, to); failure != "" {
		return card{}, nil, failure
	}
	return c, r, ""
}

var telegramPathToken = regexp.MustCompile(`[a-zA-Z0-9_./-]+`)

func (s *Service) telegramSensitive(ctx context.Context, c card) bool {
	for _, label := range c.issue.Labels {
		if strings.EqualFold(label.Name, "sensitive") || strings.EqualFold(label.Name, "blocked") {
			return true
		}
	}
	text := c.issue.Title + "\n" + c.issue.Body
	if strings.Contains(strings.ToLower(text), "## sensitive paths and risks") {
		return true
	}
	base, err := s.g.defaultBranch(ctx, c.repo)
	if err != nil {
		return true
	}
	raw, _, err := s.g.getRepoFile(ctx, c.repo, base, "factory.yaml", 1<<20)
	if err != nil {
		return true
	}
	manifest, _, err := parseAndValidateFactoryYAML(raw)
	if err != nil {
		return true
	}
	for _, token := range telegramPathToken.FindAllString(text, -1) {
		cleaned := path.Clean(strings.TrimPrefix(token, "./"))
		candidate := strings.Trim(cleaned, "/.")
		if candidate == "" {
			continue
		}
		for _, sensitive := range manifest.SensitivePaths {
			sensitive = strings.Trim(path.Clean(strings.TrimPrefix(sensitive, "./")), "/")
			if candidate == sensitive || strings.HasPrefix(candidate, sensitive+"/") || strings.HasPrefix(sensitive, candidate+"/") {
				return true
			}
		}
	}
	return false
}

func (a *telegramAPI) confirm(ctx context.Context, p telegramConfirmation, now time.Time) telegramReply {
	s := a.service
	switch {
	case p.create != nil:
		s.mu.Lock()
		st := s.telegramStateLocked(now)
		if _, duplicate := st.Created[p.update]; duplicate {
			s.mu.Unlock()
			return telegramText("Esta mensagem já foi processada. Veja /quadro.")
		}
		if st.Create >= telegramCreateLimit {
			s.mu.Unlock()
			return telegramText("Limite diário de criações pelo Telegram atingido.")
		}
		st.Created[p.update] = now
		st.Create++
		err := s.save()
		s.mu.Unlock()
		if err != nil {
			return telegramText("Não foi possível registrar a criação.")
		}
		item, failure := s.createItem(ctx, *p.create)
		if failure != nil {
			return telegramText(failure.message + " Confira /quadro antes de enviar de novo.")
		}
		return telegramText(fmt.Sprintf("Item #%d criado. %s", item.Number, telegramLink(item.URL, "Abrir no GitHub")))
	case p.connect != "":
		project, err := s.ConnectProject(ctx, ConnectProjectRequest{Repo: p.connect})
		if err != nil {
			if errors.Is(err, ErrProjectConflict) {
				return telegramText("Este projeto já está conectado.\n" + telegramLink(s.cfg.Origin+"/#projects", "Ver projetos no painel"))
			}
			return telegramText("O projeto não foi conectado.\n" + telegramLink(s.cfg.Origin+"/#projects", "Ver projetos no painel"))
		}
		return telegramText("Projeto conectado: " + html.EscapeString(project.Repo))
	case p.message != nil:
		return s.confirmTelegramMessage(ctx, p, now)
	default:
		return s.confirmTelegramMove(ctx, p, now)
	}
}

func (s *Service) telegramStateLocked(now time.Time) *telegramState {
	st := s.state.data.Telegram
	if st == nil {
		st = &telegramState{Created: make(map[int64]time.Time)}
		s.state.data.Telegram = st
	}
	for id, seen := range st.Created {
		if now.Sub(seen) >= 48*time.Hour {
			delete(st.Created, id)
		}
	}
	if day := now.Format(time.DateOnly); day != st.Day {
		st.Day, st.Ready, st.Create, st.Guide = day, 0, 0, 0
	}
	return st
}

func (s *Service) confirmTelegramMove(ctx context.Context, p telegramConfirmation, now time.Time) telegramReply {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, _, failure := s.telegramMoveCard(ctx, p.repo, p.number, p.to)
	if failure != "" {
		return telegramText(failure)
	}
	if p.digest != contentVersion(c.issue) || p.from != c.item.Stage {
		return telegramText("O item mudou. Envie /mover de novo para conferir a versão atual.")
	}
	approving := p.to == "ready"
	r := s.record(p.repo, p.number)
	var st *telegramState
	var prevReady int
	var prevTelegramReady string
	if approving {
		st = s.telegramStateLocked(now)
		if st.Ready >= telegramReadyLimit {
			return telegramText("Limite diário de aprovações pelo Telegram atingido.\n" +
				telegramLink(s.dashboardItemURL(p.repo, p.number), "Abrir item"))
		}
		prevReady, prevTelegramReady = st.Ready, r.TelegramReady
		st.Ready++
		r.TelegramReady = p.digest
	}
	item, err := s.moveItemLocked(ctx, c, r, p.to, approving)
	if err != nil {
		if approving && err.status != 502 {
			st.Ready = prevReady
			r.TelegramReady = prevTelegramReady
		}
		return telegramText(err.message)
	}
	if approving {
		msg := formatTelegramApprovalMessage(p.repo, p.number, item.Title, p.digest, s.dashboardItemURL(p.repo, p.number))
		if s.enqueueNotificationLocked("telegram_approval", msg, false, now) && s.save() == nil {
			s.signalNotify()
		}
	}
	pausedNote := ""
	if approving && s.isProjectPausedLocked(p.repo) {
		pausedNote = "\nO projeto está pausado; o trabalho começa quando ele for retomado."
	}
	return telegramText(fmt.Sprintf("Item #%d em %s. %s%s", item.Number, notifyStageLabel(p.to),
		telegramLink(s.dashboardItemURL(p.repo, p.number), "Abrir item"), pausedNote))
}

func (s *Service) telegramBoard() telegramReply {
	multiple := len(s.projectSnapshot()) > 1
	s.viewMu.RLock()
	items := slices.Clone(s.view.Items)
	s.viewMu.RUnlock()
	var lines []string
	for _, stage := range stages {
		var group []string
		for _, item := range items {
			if !item.Removed && item.Stage == stage {
				group = append(group, telegramItemLine(item, multiple))
			}
		}
		if len(group) == 0 {
			continue
		}
		shown := min(len(group), 3)
		lines = append(lines, "<b>"+notifyStageLabel(stage)+"</b>\n"+strings.Join(group[:shown], "\n"))
		if shown < len(group) {
			lines = append(lines, fmt.Sprintf("Mais %d nesta etapa.", len(group)-shown))
		}
	}
	footer := "\n\n" + telegramLink(s.cfg.Origin, "Abrir quadro")
	if len(lines) == 0 {
		return telegramText("O quadro está vazio." + footer)
	}
	out := lines[0]
	for idx, block := range lines[1:] {
		next := out + "\n\n" + block
		if len([]rune(next+footer)) > notifyTextMaxRunes {
			more := fmt.Sprintf("\n\nMais %d etapa(s) no painel.", len(lines)-idx-1)
			if len([]rune(out+more+footer)) <= notifyTextMaxRunes {
				out += more
			}
			break
		}
		out = next
	}
	return telegramText(out + footer)
}

func telegramItemLine(item board.Item, multiple bool) string {
	prefix := ""
	if multiple {
		if _, name, ok := strings.Cut(item.Repo, "/"); ok && name != "" {
			prefix = html.EscapeString(name) + " "
		} else {
			prefix = html.EscapeString(item.Repo) + " "
		}
	}
	return telegramLink(item.URL, fmt.Sprintf("#%d", item.Number)) + " " + prefix +
		html.EscapeString(truncateRunes(sanitizeNotifyTitle(item.Title), 60))
}

type telegramCLIStatus struct{ Name, State string }
type telegramCLIStatusProvider interface{ telegramCLIStates() []telegramCLIStatus }

func telegramAgentLines(source any) []string {
	provider, ok := source.(telegramCLIStatusProvider)
	if !ok {
		return nil
	}
	var lines []string
	for _, cli := range provider.telegramCLIStates() {
		lines = append(lines, html.EscapeString(cli.Name)+": "+html.EscapeString(cli.State))
	}
	return lines
}

func (s *Service) telegramStatus(ctx context.Context) telegramReply {
	s.mu.Lock()
	ok := s.fatal == nil
	s.mu.Unlock()
	multiple := len(s.projectSnapshot()) > 1
	s.viewMu.RLock()
	health := "Fábrica disponível."
	if !ok || !s.view.GitHubOK || s.view.Stale {
		health = "Fábrica com dados indisponíveis ou desatualizados."
	}
	lines := []string{health}
	total := 0
	for _, item := range s.view.Items {
		if item.Run != nil && item.Run.FinishedAt == nil {
			total++
			if total <= 6 {
				lines = append(lines, telegramItemLine(item, multiple)+" · "+notifyRoleLabel(item.Run.Role))
			}
		}
	}
	if total == 0 {
		lines = append(lines, "Nenhuma execução em andamento.")
	}
	if total > 6 {
		lines = append(lines, fmt.Sprintf("Mais %d em andamento.", total-6))
	}
	problems, waiting := 0, 0
	var problemLines, waitingLines []string
	for _, item := range s.view.Items {
		if item.Closed == nil && !item.Removed && (item.Problem != nil || item.Blocked) {
			problems++
			if problems <= 3 {
				line := telegramItemLine(item, multiple)
				if item.Problem != nil && item.Problem.Reason != "" {
					line += " · " + html.EscapeString(truncateRunes(item.Problem.Reason, 100))
				}
				problemLines = append(problemLines, line)
			}
		}
		awaitingMerge := item.Stage == "pull-request" && !item.Blocked && !item.Removed && item.PR != nil && item.PR.Number > 0
		if item.Closed == nil && !item.Removed && (item.NeedsOwner || awaitingMerge) {
			waiting++
			if waiting <= 3 {
				waitingLines = append(waitingLines, telegramItemLine(item, multiple))
			}
		}
	}
	s.viewMu.RUnlock()
	lines = append(lines, fmt.Sprintf("Problemas abertos: %d · Aguardam você: %d", problems, waiting))
	if problems > 0 {
		lines = append(lines, "Problemas:")
		lines = append(lines, problemLines...)
	}
	if waiting > 0 {
		lines = append(lines, "Aguardam você:")
		lines = append(lines, waitingLines...)
	}
	lines = append(lines, telegramAgentLines(s)...)
	if s.cfg.MetricsURL != "" {
		up, err := s.queryMetric(ctx, `max by(node_role)(up{job="node-exporter"})`)
		if err == nil {
			for _, node := range []string{"bright", "handover"} {
				state := "sem dados"
				if value, ok := up[node]; ok {
					if value > 0 {
						state = "disponível"
					} else {
						state = "indisponível"
					}
				}
				lines = append(lines, html.EscapeString(node)+": "+state)
			}
		} else {
			lines = append(lines, "Servidores: sem dados")
		}
	} else {
		lines = append(lines, "Servidores: sem dados")
	}
	return telegramText(strings.Join(lines, "\n") + "\n\n" + telegramLink(s.cfg.Origin, "Abrir painel"))
}

func (a *telegramAPI) telegramMetrics(now time.Time, args []string) telegramReply {
	s := a.service
	if len(args) == 0 {
		return s.telegramMetricsToday(now)
	}
	if len(args) > 2 {
		return telegramText("Use /metricas hoje|7d|30d [projeto].")
	}
	var since time.Time
	var period string
	switch strings.ToLower(args[0]) {
	case "hoje":
		since, period = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC), "Hoje (UTC)"
	case "7d":
		since, period = now.AddDate(0, 0, -7), "Últimos 7 dias"
	case "30d":
		since, period = now.AddDate(0, 0, -30), "Últimos 30 dias"
	default:
		return telegramText("Use /metricas hoje|7d|30d [projeto].")
	}
	repo := ""
	if len(args) == 2 {
		var ambiguous []string
		var ok bool
		repo, ambiguous, ok = a.resolveProject(args[1])
		if len(ambiguous) > 1 {
			return telegramText("Nome de projeto ambíguo. Use organização/repositório.")
		}
		if !ok {
			return telegramText("Projeto não encontrado.")
		}
	}
	var runs, completed int
	var tokens int64
	var duration time.Duration
	s.mu.Lock()
	for key, rec := range s.state.data.Items {
		if repo != "" && !strings.HasPrefix(key, repo+"#") {
			continue
		}
		for _, run := range rec.allRuns() {
			if run.StartedAt.Before(since) || run.StartedAt.After(now) {
				continue
			}
			runs++
			tokens += run.InputTokens + run.OutputTokens
			if run.FinishedAt != nil && run.FinishedAt.After(run.StartedAt) {
				completed++
				duration += run.FinishedAt.Sub(run.StartedAt)
			}
		}
	}
	s.mu.Unlock()
	done, interventions := s.metricOperations(since, repo)
	if repo != "" {
		period += " · " + repo
	}
	return telegramText(fmt.Sprintf("<b>%s</b>\nExecuções: %d\nTokens: %d\nTempo médio (%d concluídas): %s\nConcluídos: %d · Intervenções: %d\n\n%s", html.EscapeString(period), runs, tokens, completed, (duration / time.Duration(max(completed, 1))).Round(time.Second), done, interventions, telegramLink(s.cfg.Origin+"/#metrics", "Abrir métricas")))
}

func (s *Service) telegramMetricsToday(now time.Time) telegramReply {
	s.mu.Lock()
	defer s.mu.Unlock()
	day := now.Format(time.DateOnly)
	used := s.state.data.Days[day]
	var count int
	var total time.Duration
	for _, rec := range s.state.data.Items {
		for _, run := range rec.allRuns() {
			if run.FinishedAt != nil && run.StartedAt.UTC().Format(time.DateOnly) == day && run.FinishedAt.After(run.StartedAt) {
				count++
				total += run.FinishedAt.Sub(run.StartedAt)
			}
		}
	}
	// With the agent runtime there is no daily number of runs.
	runs := fmt.Sprintf("%d de %d", used.Runs, s.cfg.DailyRuns)
	if s.agentMode() {
		runs = strconv.Itoa(used.Runs)
	}
	return telegramText(fmt.Sprintf("<b>Hoje (UTC)</b>\nExecuções: %s\nTokens: %d de %d\nTempo médio (%d concluídas): %s\n\n%s",
		runs, used.Tokens, s.cfg.DailyTokens, count, (total / time.Duration(max(count, 1))).Round(time.Second),
		telegramLink(s.cfg.Origin, "Abrir painel")))
}
