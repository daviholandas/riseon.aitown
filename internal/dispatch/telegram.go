package dispatch

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/daviholandas/riseon.aitown/internal/tgview"
)

const telegramConfirmationTTL = 5 * time.Minute
const telegramReadyLimit = 5
const telegramCreateLimit = 20

// Requests a minute on the command socket.
const (
	telegramCommandBudget = 30
	telegramViewBudget    = 60
)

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

// telegramReply is one answer on the command socket. Text is always there; Rich is the same message for clients
// that take rich messages.
type telegramReply struct {
	Text  string      `json:"text"`
	Rich  string      `json:"rich,omitempty"`
	Rows  tgview.Rows `json:"rows,omitempty"`
	Toast string      `json:"toast,omitempty"`
	// Ask is the token of a question: the owner's reply to the message comes back with it.
	Ask    string `json:"ask,omitempty"`
	Digest string `json:"digest,omitempty"`
}

// telegramChoice is a one-time button or question.
type telegramChoice struct {
	expires time.Time
	command string
	args    string
	ask     bool // answered with a text, not pressed
}

type telegramConfirmation struct {
	expires      time.Time
	update       int64
	create       *createItemRequest
	connect      string
	repo         string
	number       int
	to           string
	from         string
	digest       string
	returnReason string
	keepCode     bool
	archive      bool
	refine       bool
	message      *board.Message         // /orientar (messages_telegram.go)
	readiness    []readinessAnswerInput // readiness answers (readiness_telegram.go)
	cancel       string                 // the choice of the Cancel button
}

type telegramAPI struct {
	service *Service
	owner   int64
	key     [32]byte
	busy    chan struct{}
	// Navigation and changes have separate budgets: moving around the panel never keeps the owner from acting.
	window       time.Time
	count, views int
	pending      map[string]telegramConfirmation
	choices      map[string]telegramChoice
	drafts       map[string]*telegramDraft            // telegram_new.go
	readiness    map[string]*telegramReadinessSession // readiness_telegram.go
}

// TelegramHandler is served exclusively on the private command socket.
func (s *Service) TelegramHandler(owner int64, secret string) (http.Handler, error) {
	if owner <= 0 || !telegramKeyPattern.MatchString(secret) || !s.notifyEnabled() {
		return nil, fmt.Errorf("Telegram commands require a positive owner ID, a 32-byte hex key, and notifications")
	}
	s.telegramCommands = true
	return &telegramAPI{
		service: s, owner: owner, key: sha256.Sum256([]byte("Bearer " + secret)),
		busy: make(chan struct{}, 1), pending: make(map[string]telegramConfirmation),
		choices: make(map[string]telegramChoice), drafts: make(map[string]*telegramDraft),
		readiness: make(map[string]*telegramReadinessSession),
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
		a.window, a.count, a.views = now, 0, 0
	}
	var req telegramRequest
	body := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	body.DisallowUnknownFields()
	valid := body.Decode(&req) == nil && body.Decode(new(any)) == io.EOF && req.Update >= 1
	// The move and guide screens read GitHub, so they count as commands.
	used, limit := &a.count, telegramCommandBudget
	if valid && req.Command == "view" && !telegramViewReadsGitHub(req.Args) {
		used, limit = &a.views, telegramViewBudget
	}
	*used++
	if *used > limit {
		w.WriteHeader(429)
		return
	}
	if !valid {
		w.WriteHeader(400)
		return
	}
	if req.Owner != a.owner {
		w.WriteHeader(403)
		return
	}
	reply(w, 200, a.command(withOrigin(r.Context(), actorOwner, sourceTelegram), req, now))
}

// telegramDocReply is the reply of one message.
func telegramDocReply(d *tgview.Doc, rows tgview.Rows) telegramReply {
	return telegramReply{Text: d.Plain(), Rich: d.Rich(), Rows: rows}
}

// telegramHomeRows ends a message that is not a screen of its own.
func telegramHomeRows(rows tgview.Rows) tgview.Rows {
	return rows.Add(tgview.Button{Label: "🏠 Home", View: "home"})
}

// telegramSay is a short message: what happened in the title and the rest in lines.
func telegramSay(icon, title string, lines ...tgview.HTML) telegramReply {
	d := tgview.New(icon, title)
	for _, line := range lines {
		d.Line(line)
	}
	return telegramDocReply(d, telegramHomeRows(nil))
}

// telegramWarn says why something was not done.
func telegramWarn(title string, lines ...tgview.HTML) telegramReply {
	return telegramSay("⚠️", title, lines...)
}

// telegramCopy is a message the owner copies and completes.
func telegramCopy(icon, title, line, text string) telegramReply {
	d := tgview.New(icon, title).Line(tgview.Text(line)).Pre(text)
	return telegramDocReply(d, telegramHomeRows(nil))
}

// telegramURL is a button to a page, left out of the keyboard when the address is not HTTPS.
func telegramURL(label, address string) tgview.Button {
	return tgview.Button{Label: label, URL: tgview.SafeURL(address)}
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
	for id, d := range a.drafts {
		if !now.Before(d.expires) {
			a.dropDraft(id)
		}
	}
	for id, d := range a.readiness {
		if !now.Before(d.expires) {
			a.dropReadiness(id)
		}
	}
	switch req.Command {
	case "ajuda":
		return s.telegramHelp()
	case "view":
		return a.view(ctx, strings.TrimSpace(req.Args), now)
	case "token":
		return a.press(ctx, req, now)
	case "answer":
		return a.answer(ctx, req, now)
	case "projeto":
		return a.project(ctx, strings.TrimSpace(req.Args), now)
	case "nova":
		return a.newItem(req, now)
	case "mover":
		return a.prepareMove(ctx, strings.Fields(req.Args), now)
	case "orientar":
		return a.orient(ctx, req, now)
	case "painel", "status":
		return a.view(ctx, "home", now)
	case "board", "quadro": // quadro is the former name
		return a.view(ctx, "board", now)
	case "metricas":
		return a.telegramMetrics(now, strings.Fields(req.Args))
	default:
		return telegramSay("❔", "Comando desconhecido", tgview.Text("Use /ajuda."))
	}
}

// press runs the one-time button the owner pressed.
func (a *telegramAPI) press(ctx context.Context, req telegramRequest, now time.Time) telegramReply {
	id := strings.TrimSpace(req.Args)
	if p, ok := a.pending[id]; ok {
		delete(a.pending, id)
		delete(a.choices, p.cancel)
		return a.confirm(ctx, p, now)
	}
	ch, ok := a.choices[id]
	if !ok || ch.ask {
		return telegramWarn("Opção vencida ou já usada", tgview.Text("Envie o comando de novo."))
	}
	delete(a.choices, id)
	// These commands exist only behind a button the dispatcher made.
	switch ch.command {
	case "cancel":
		delete(a.pending, ch.args)
		out := telegramSay("✖️", "Cancelado. Nada mudou.")
		out.Toast = "Cancelado"
		return out
	case "preparar":
		return a.startPreparation(ctx, ch.args)
	case "draft":
		return a.draftPress(req, ch.args, now)
	case "readiness":
		return a.readinessPress(ch.args, now)
	case "return_to":
		return a.returnAskReason(ctx, ch.args, "", now)
	}
	return a.command(ctx, telegramRequest{Owner: req.Owner, Update: req.Update, Command: ch.command, Args: ch.args}, now)
}

// answer takes the text the owner wrote in reply to a question.
func (a *telegramAPI) answer(ctx context.Context, req telegramRequest, now time.Time) telegramReply {
	id, text := cutWord(req.Args)
	ch, ok := a.choices[id]
	if !ok || !ch.ask {
		return telegramWarn("Essa pergunta venceu ou já foi respondida", tgview.Text("Abra a tela de novo. A mensagem não foi usada."))
	}
	delete(a.choices, id)
	switch ch.command {
	case "orientar":
		return a.orient(ctx, telegramRequest{Owner: req.Owner, Update: req.Update, Command: ch.command,
			Args: ch.args + " " + text}, now)
	case "draft":
		return a.draftAnswer(ch.args, text, now)
	case "readiness":
		return a.readinessAnswer(ch.args, text, now)
	case "return_reason":
		return a.returnConfirm(ctx, ch.args, text, now)
	}
	return telegramWarn("Essa pergunta não vale mais")
}

// newChoice keeps a one-time choice. A choice with the same meaning replaces the older one, so that showing a
// screen again does not fill the memory.
func (a *telegramAPI) newChoice(ch telegramChoice) (string, bool) {
	for id, old := range a.choices {
		if old.command == ch.command && old.args == ch.args {
			delete(a.choices, id)
		}
	}
	if len(a.choices) >= 128 {
		return "", false
	}
	id := rand.Text()
	a.choices[id] = ch
	return id, true
}

// addChoice is a button that does something. Without room it has no target and the keyboard leaves it out.
func (a *telegramAPI) addChoice(command, args, label string, now time.Time) (tgview.Button, bool) {
	id, ok := a.newChoice(telegramChoice{expires: now.Add(telegramConfirmationTTL), command: command, args: args})
	return tgview.Button{Label: truncateRunes(label, 48), Token: id}, ok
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

// choiceRows puts one button of each row.
func choiceRows(buttons []tgview.Button) tgview.Rows {
	var rows tgview.Rows
	for _, b := range buttons {
		rows = rows.Add(b)
	}
	return rows
}

func (a *telegramAPI) projectChoicesReply(text, command string, argsFor func(repo string) string, repos []string, now time.Time) telegramReply {
	var buttons []tgview.Button
	for _, repo := range repos {
		if btn, ok := a.addChoice(command, argsFor(repo), repo, now); ok {
			buttons = append(buttons, btn)
		}
	}
	return telegramDocReply(tgview.New("❓", "Qual projeto?").Line(tgview.Text(text)), telegramHomeRows(choiceRows(buttons)))
}

// prepare keeps a change for the owner to confirm and asks for it with the message d.
func (a *telegramAPI) prepare(p telegramConfirmation, now time.Time, d *tgview.Doc) telegramReply {
	if len(a.pending) >= 64 {
		return telegramWarn("Há confirmações demais", tgview.Text("Aguarde cinco minutos e tente de novo."))
	}
	id := rand.Text()
	p.expires = now.Add(telegramConfirmationTTL)
	cancel, ok := a.addChoice("cancel", id, "Cancelar", now)
	cancel.Style, p.cancel = tgview.Danger, cancel.Token
	a.pending[id] = p
	d.Footer(tgview.Text("A confirmação vence em 5 minutos."))
	buttons := []tgview.Button{{Label: "Confirmar", Style: tgview.Success, Token: id}}
	if ok {
		buttons = append(buttons, cancel)
	}
	out := telegramDocReply(d, tgview.Rows{}.Add(buttons...))
	out.Digest = p.digest
	return out
}

func formatTelegramApprovalMessage(repo string, number int, title, digest string) *tgview.Doc {
	return tgview.New("✅", "Aprovação pelo Telegram").
		Fields(
			tgview.Field{Name: "Projeto", Value: tgview.Text(repo)},
			tgview.Field{Name: "Task", Value: tgview.Text("#" + strconv.Itoa(number) + " " + sanitizeNotifyTitle(title))},
			tgview.Field{Name: "Versão aprovada", Value: tgview.Code(digest[:min(len(digest), 12)])},
		).
		Line(tgview.Text("Aprovação registrada pelo Telegram."))
}

func (s *Service) telegramProjectsLink(label string) tgview.HTML {
	return tgview.Link(label, s.cfg.Origin+"/#projects")
}

func (a *telegramAPI) startPreparation(ctx context.Context, repo string) telegramReply {
	s := a.service
	if _, err := s.StartPreparation(ctx, repo); err != nil {
		return telegramWarn("Não foi possível iniciar a preparação", s.telegramProjectsLink("Abrir projetos no painel"))
	}
	return telegramSay("🛠️", "Preparação iniciada", s.telegramProjectsLink("Acompanhar no painel"))
}

func (a *telegramAPI) project(ctx context.Context, repo string, now time.Time) telegramReply {
	s := a.service
	if repo == "" {
		avail, err := s.ListAvailableRepositories(ctx, false)
		if err != nil {
			return telegramSay("📦", "Conectar projeto", tgview.Text("Envie /projeto organização/repositório."),
				s.telegramProjectsLink("Ver projetos no painel"))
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
			return telegramSay("📦", "Nenhum repositório novo disponível para conectar", s.telegramProjectsLink("Ver projetos no painel"))
		}
		shown := min(len(unconnected), 8)
		var buttons []tgview.Button
		for _, r := range unconnected[:shown] {
			label := repoShortName(r.Repo)
			if shortCounts[strings.ToLower(label)] > 1 {
				label = r.Repo
			}
			if btn, ok := a.addChoice("projeto", r.Repo, label, now); ok {
				buttons = append(buttons, btn)
			}
		}
		d := tgview.New("📦", "Conectar projeto").Line(tgview.Text("Escolha um repositório para conectar."))
		if len(unconnected) > shown {
			d.Line(tgview.Join(" ", tgview.Text(fmt.Sprintf("Mostrando %d de %d disponíveis.", shown, len(unconnected))),
				s.telegramProjectsLink("Ver todos no painel")))
		} else {
			d.Line(s.telegramProjectsLink("Abrir projetos no painel"))
		}
		return telegramDocReply(d, telegramHomeRows(choiceRows(buttons)))
	}
	report, err := s.CheckProjectReadiness(ctx, repo, nil)
	if err != nil {
		return telegramWarn("Não foi possível verificar o projeto", s.telegramProjectsLink("Abrir projetos"))
	}
	if !report.Ready {
		d := tgview.New("🛠️", "O projeto precisa de ajustes").
			Line(tgview.Text("Prepare-o para iniciar o diagnóstico.")).Line(s.telegramProjectsLink("Ver no painel"))
		var rows tgview.Rows
		if button, ok := a.addChoice("preparar", report.Repo, "Preparar projeto", now); ok {
			button.Style = tgview.Primary
			rows = rows.Add(button)
		}
		return telegramDocReply(d, telegramHomeRows(rows))
	}
	return a.prepare(telegramConfirmation{connect: report.Repo}, now,
		tgview.New("📦", "Conectar este projeto?").Fields(tgview.Field{Name: "Projeto", Value: tgview.Bold(report.Repo)}))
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
		return a.newScreen(now)
	}
	templateKey := normalizeTelegramTemplate(fields[0])
	template, ok := telegramTemplates[templateKey]
	if !ok {
		return telegramCopy("⚠️", "Modelo desconhecido", "Envie /nova para ver as opções.", "/nova "+req.Args)
	}
	if !filled {
		header := "/nova " + templateKey
		if len(a.service.projectSnapshot()) != 1 {
			header += " organização/repositório"
		}
		out := telegramCopy("📝", "Nova task: "+telegramKindLabel(templateKey), "Copie a mensagem e preencha os campos.",
			header+"\nTítulo: \n"+telegramTemplateFields(template))
		if button, ok := a.addChoice("draft", "start "+templateKey, "💬 Preencher por perguntas", now); ok {
			out.Rows = telegramHomeRows(tgview.Rows{}.Add(button))
		}
		return out
	}
	again := "/nova " + req.Args
	if len(fields) > 2 {
		return telegramCopy("⚠️", "Falta o projeto", "Informe o projeto na primeira linha, depois do modelo.", again)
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
			return telegramCopy("⚠️", "Falta o projeto", "Informe o projeto na primeira linha, depois do modelo.", again)
		}
		return telegramCopy("⚠️", "Projeto não encontrado", "Confira a primeira linha.", again)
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
	var sections []telegramSection
	for _, field := range template.fields {
		value := strings.TrimSpace(values[field.label])
		if field.required && value == "" {
			missing = append(missing, field.label)
		}
		if value != "" {
			sections = append(sections, telegramSection{field, value})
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
		return telegramCopy("⚠️", "Faltam informações", "Confira os campos: "+strings.Join(missing, ", ")+".", again)
	}
	create := telegramCreateRequest(repo, values["Título"], template, sections, priority, sensitive)
	if failure := a.service.validateCreateItem(create); failure != nil {
		return telegramCopy("⚠️", "Task não aceita", failure.message, again)
	}
	d := tgview.New("📝", "Criar esta task?").Fields(
		tgview.Field{Name: "Projeto", Value: tgview.Bold(create.Repo)},
		tgview.Field{Name: "Título", Value: tgview.Text(sanitizeNotifyTitle(create.Title))},
		tgview.Field{Name: "Prioridade", Value: tgview.Text(telegramPriorityPT[priority])},
		tgview.Field{Name: "Sensível", Value: tgview.Text(yesNo(sensitive))},
	).Details("Descrição", tgview.Text(truncateRunes(create.Body, 1200)))
	return a.prepare(telegramConfirmation{create: &create, update: req.Update}, now, d)
}

// telegramSection is a section of the form with what the owner wrote.
type telegramSection struct {
	field telegramField
	text  string
}

// telegramCreateRequest is the issue of a form, the same from the text form and from the questions.
func telegramCreateRequest(repo, title string, template telegramTemplate, sections []telegramSection, priority string, sensitive bool) createItemRequest {
	parts := make([]string, 0, len(sections))
	for _, s := range sections {
		parts = append(parts, "## "+s.field.heading+"\n\n"+s.text)
	}
	return createItemRequest{Repo: repo, Title: strings.TrimSpace(title), Body: strings.Join(parts, "\n\n"),
		Type: template.kind, Priority: priority, Sensitive: sensitive}
}

var telegramPriorityPT = map[string]string{"high": "Alta", "medium": "Média", "low": "Baixa"}

func yesNo(v bool) string {
	if v {
		return "Sim"
	}
	return "Não"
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
			return telegramSay("↔️", "Mover uma task", tgview.Text("Use /mover número [etapa]."), tgview.Text("Etapas: backlog, refinamento ou pronto."))
		}
		return telegramSay("↔️", "Mover uma task", tgview.Text("Use /mover projeto número [etapa]."), tgview.Text("Etapas: backlog, refinamento ou pronto."))
	}
	number, err := strconv.Atoi(strings.TrimPrefix(rawNum, "#"))
	if err != nil || number < 1 {
		return telegramWarn("Informe um número de task válido")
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
			return telegramWarn("Informe o projeto", tgview.Text("/mover projeto número [etapa]"))
		}
		return telegramWarn("Informe um projeto válido")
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
	if failure != nil {
		return *failure
	}
	digest := contentVersion(c.issue)
	d := tgview.New("↔️", fmt.Sprintf("Mover #%d para %s?", number, notifyStageLabel(to))).Fields(
		tgview.Field{Name: "Task", Value: tgview.Text(sanitizeNotifyTitle(c.issue.Title))},
		tgview.Field{Name: "De", Value: tgview.Text(notifyStageLabel(c.item.Stage))},
		tgview.Field{Name: "Para", Value: tgview.Bold(notifyStageLabel(to))},
		tgview.Field{Name: "Versão", Value: tgview.Code(digest[:12])},
	).Line(tgview.Link("Ler a task no painel", s.dashboardItemURL(repo, number)))
	if to == "ready" && s.isProjectPausedLocked(repo) {
		d.Quote(tgview.Text(telegramPausedNote))
	}
	return a.prepare(telegramConfirmation{repo: repo, number: number, from: c.item.Stage, to: to, digest: digest}, now, d)
}

const telegramPausedNote = "O projeto está pausado; o trabalho começa quando ele for retomado."

// telegramItemRows leads back to the task after a message about it.
func telegramItemRows(repo string, number int, rows tgview.Rows) tgview.Rows {
	return rows.Add(tgview.Button{Label: "🧩 Ver task", View: "item:" + itemRef(repo, number)}, tgview.Button{Label: "🏠 Home", View: "home"})
}

func (a *telegramAPI) moveStageButtons(ctx context.Context, repo string, number int, now time.Time) telegramReply {
	s := a.service
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fatal != nil || s.projects[strings.ToLower(repo)].Repo == "" {
		return telegramWarn("Projeto indisponível")
	}
	c, err := s.readCard(ctx, repo, number)
	if err != nil {
		return telegramWarn("Não foi possível ler a task no GitHub")
	}
	r := s.state.data.Items[key(repo, number)]
	if !c.accepted {
		return s.telegramItemWarn(repo, number, "A task ainda não foi aceita")
	}
	allowed := moves(c, r)
	var buttons []tgview.Button
	readyNeedsDashboard := false
	for _, stage := range []string{"backlog", "refining", "ready"} {
		if !slices.Contains(allowed, stage) {
			continue
		}
		if failure := s.telegramMoveAllowed(ctx, c, r, stage); failure != nil {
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
		return s.telegramItemWarn(repo, number, "Nenhum movimento disponível pelo Telegram")
	}
	d := tgview.New("↔️", fmt.Sprintf("Mover #%d para qual etapa?", number)).Fields(
		tgview.Field{Name: "Task", Value: tgview.Text(sanitizeNotifyTitle(c.issue.Title))},
		tgview.Field{Name: "Etapa atual", Value: tgview.Bold(notifyStageLabel(c.item.Stage))},
	)
	if readyNeedsDashboard {
		d.Line(tgview.Join(" ", tgview.Text("Aprovar para Pronto exige revisão no painel:"),
			tgview.Link("Abrir task", s.dashboardItemURL(repo, number))))
	}
	return telegramDocReply(d, telegramItemRows(repo, number, choiceRows(buttons)))
}

func (s *Service) telegramItemWarn(repo string, number int, title string) telegramReply {
	d := tgview.New("⚠️", title).Line(tgview.Link("Abrir task", s.dashboardItemURL(repo, number)))
	return telegramDocReply(d, telegramItemRows(repo, number, nil))
}

func (s *Service) telegramDashboardMove(repo string, number int) telegramReply {
	return s.telegramItemWarn(repo, number, "Esse movimento precisa ser feito no painel.")
}

// telegramMoveAllowed is nil when Telegram may do the move, or the reply that refuses it.
func (s *Service) telegramMoveAllowed(ctx context.Context, c card, r *record, to string) *telegramReply {
	if to == "ready" {
		if !readinessPassed(c, r) {
			refused := s.telegramItemWarn(c.repo, c.issue.Number, reasonReadinessRequired)
			return &refused
		}
		// Refuse re-approvals of changes, production approvals and uncertain sensitive data.
		// The workflow also checks the actual diff before any branch is pushed.
		if c.item.Sensitive || c.item.Blocked || c.item.Type == nil || *c.item.Type == "security" ||
			(c.item.OwnerAction != nil && *c.item.OwnerAction == "approve_production") ||
			(approvalType(*c.item.Type) && (r == nil || !r.LeadDone || !hasSpec(c))) ||
			(r != nil && (r.Head != "" || r.Pull != 0 || r.BlockPending || r.ProductionPR != "")) ||
			s.telegramSensitive(ctx, c) {
			refused := s.telegramDashboardMove(c.repo, c.issue.Number)
			return &refused
		}
	}
	if !c.accepted || !slices.Contains(moves(c, r), to) {
		refused := s.telegramItemWarn(c.repo, c.issue.Number, "A task mudou ou esse movimento não é permitido")
		return &refused
	}
	return nil
}

func (s *Service) telegramMoveCard(ctx context.Context, repo string, number int, to string) (card, *record, *telegramReply) {
	refuse := func(title string) (card, *record, *telegramReply) {
		out := telegramWarn(title)
		return card{}, nil, &out
	}
	if s.fatal != nil || s.projects[strings.ToLower(repo)].Repo == "" {
		return refuse("Projeto indisponível")
	}
	c, err := s.readCard(ctx, repo, number)
	if err != nil {
		return refuse("Não foi possível ler a task no GitHub")
	}
	r := s.state.data.Items[key(repo, number)]
	if failure := s.telegramMoveAllowed(ctx, c, r, to); failure != nil {
		return card{}, nil, failure
	}
	return c, r, nil
}

var telegramPathToken = regexp.MustCompile(`[a-zA-Z0-9_./-]+`)

func (s *Service) telegramSensitive(ctx context.Context, c card) bool {
	return s.telegramSensitiveChecked(ctx, c, true)
}

func (s *Service) telegramSensitiveChecked(ctx context.Context, c card, includeBlocked bool) bool {
	for _, label := range c.issue.Labels {
		if strings.EqualFold(label.Name, "sensitive") || (includeBlocked && strings.EqualFold(label.Name, "blocked")) {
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
			return telegramWarn("Esta mensagem já foi processada", tgview.Text("Veja /board."))
		}
		if st.Create >= telegramCreateLimit {
			s.mu.Unlock()
			return telegramWarn("Limite diário de criações pelo Telegram atingido")
		}
		st.Created[p.update] = now
		st.Create++
		err := s.save()
		s.mu.Unlock()
		if err != nil {
			return telegramWarn("Não foi possível registrar a criação")
		}
		item, failure := s.createItem(ctx, *p.create)
		if failure != nil {
			return telegramWarn("A task não foi criada", tgview.Text(failure.message+" Confira /board antes de enviar de novo."))
		}
		d := tgview.New("✅", fmt.Sprintf("Task #%d criada", item.Number)).Line(tgview.Link("Abrir no GitHub", item.URL))
		return telegramDocReply(d, telegramItemRows(p.create.Repo, item.Number, nil))
	case p.connect != "":
		project, err := s.ConnectProject(ctx, ConnectProjectRequest{Repo: p.connect})
		if err != nil {
			if errors.Is(err, ErrProjectConflict) {
				return telegramWarn("Este projeto já está conectado", s.telegramProjectsLink("Ver projetos no painel"))
			}
			return telegramWarn("O projeto não foi conectado", s.telegramProjectsLink("Ver projetos no painel"))
		}
		return telegramSay("✅", "Projeto conectado", tgview.Text(project.Repo))
	case p.message != nil:
		return s.confirmTelegramMessage(ctx, p, now)
	case len(p.readiness) > 0:
		return s.confirmTelegramReadiness(ctx, p)
	case p.returnReason != "":
		return s.confirmTelegramReturn(ctx, p)
	case p.refine:
		return s.confirmTelegramRefine(ctx, p)
	case p.archive:
		return a.confirmTelegramArchive(ctx, p, now)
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
	if failure != nil {
		return *failure
	}
	if p.digest != contentVersion(c.issue) || p.from != c.item.Stage {
		return s.telegramItemWarn(p.repo, p.number, "A task mudou. Envie /mover de novo para conferir a versão atual.")
	}
	approving := p.to == "ready"
	r := s.record(p.repo, p.number)
	var st *telegramState
	var prevReady int
	var prevTelegramReady string
	if approving {
		st = s.telegramStateLocked(now)
		if st.Ready >= telegramReadyLimit {
			return s.telegramItemWarn(p.repo, p.number, "Limite diário de aprovações pelo Telegram atingido")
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
		return s.telegramItemWarn(p.repo, p.number, err.message)
	}
	if approving {
		msg := formatTelegramApprovalMessage(p.repo, p.number, item.Title, p.digest)
		rows := s.notifyRows(notice{repo: p.repo, number: p.number, link: s.dashboardItemURL(p.repo, p.number)})
		if s.enqueueViewLocked("telegram_approval", msg, rows, false, now) && s.save() == nil {
			s.signalNotify()
		}
	}
	d := tgview.New("✅", fmt.Sprintf("Task #%d em %s", item.Number, notifyStageLabel(p.to))).
		Line(tgview.Link("Abrir task", s.dashboardItemURL(p.repo, p.number)))
	if approving && s.isProjectPausedLocked(p.repo) {
		d.Quote(tgview.Text(telegramPausedNote))
	}
	return telegramDocReply(d, telegramItemRows(p.repo, p.number, nil))
}
