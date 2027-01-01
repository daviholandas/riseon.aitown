package dispatch

import (
	"crypto/rand"
	"fmt"
	"html"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/daviholandas/riseon.aitown/internal/tgview"
)

// A new task by questions (docs/v2/telegram-ui.md). The draft lives in memory: nothing is written before the owner
// confirms, through the same path as the text form of /nova.

const (
	telegramDraftTTL = 30 * time.Minute
	telegramAskTTL   = 30 * time.Minute
	telegramDrafts   = 8
	// Limits of the answers, so that the confirmation shows all of them in both forms of a message.
	telegramAnswerRunes  = 1000
	telegramAnswersRunes = 2800
)

var telegramKinds = []struct{ key, label string }{
	{"funcionalidade", "✨ Funcionalidade"},
	{"erro", "🐞 Erro"},
	{"melhoria", "🔧 Melhoria"},
	{"debito", "🧹 Débito técnico"},
	{"seguranca", "🔒 Segurança"},
}

func telegramKindLabel(kind string) string {
	for _, k := range telegramKinds {
		if k.key == kind {
			return k.label
		}
	}
	return kind
}

var telegramQuestions = map[string]string{
	"problem":       "Que problema resolver, e com que objetivo?",
	"acceptance":    "Como saber que ficou pronto? Escreva os critérios de aceite.",
	"out_of_scope":  "O que fica fora do escopo?",
	"description":   "O que aconteceu, e o que deveria acontecer?",
	"reproduction":  "Como reproduzir o erro?",
	"summary":       "Que melhoria você quer?",
	"context":       "Qual é o problema, e por que resolver?",
	"vulnerability": "Que vulnerabilidade ou proteção tratar?",
}

// The switches of the sensitive areas, in the order of telegramSensitiveFields.
var telegramAreas = []string{"Login", "Pagamento", "Banco", "Segredos"}

type telegramDraft struct {
	expires time.Time
	// update is the press that started the draft: confirming it twice creates one issue.
	update  int64
	kind    string
	repo    string
	title   string
	answers []telegramSection
	step    int // index of the next section of the form
	// A sensitive area is never assumed: nil is a switch without an answer.
	areas    [4]*bool
	priority string
	buttons  []string // the choices of the screen in front of the owner
}

func (a *telegramAPI) dropDraft(id string) {
	if d := a.drafts[id]; d != nil {
		for _, token := range d.buttons {
			delete(a.choices, token)
		}
		delete(a.drafts, id)
	}
}

// draftButton makes a button, or a question when ask is true, of the screen in front of the owner.
func (a *telegramAPI) draftButton(id string, d *telegramDraft, action, label, style string, ask bool) tgview.Button {
	token, _ := a.newChoice(telegramChoice{expires: d.expires, command: "draft", args: id + " " + action, ask: ask})
	if token != "" {
		d.buttons = append(d.buttons, token)
	}
	return tgview.Button{Label: label, Style: style, Token: token}
}

// newScreen offers the kinds of a new task.
func (a *telegramAPI) newScreen(now time.Time) telegramReply {
	d := tgview.New("➕", "Nova tarefa").Line(tgview.Text("Que tipo de tarefa? Vou perguntar uma coisa de cada vez.")).
		Line(tgview.Text("Ou preencha tudo numa mensagem: /nova funcionalidade, erro, melhoria, debito ou seguranca.")).
		Footer(tgview.Text("Nada é criado antes de você confirmar."))
	var buttons []tgview.Button
	for _, kind := range telegramKinds {
		if b, ok := a.addChoice("draft", "start "+kind.key, kind.label, now); ok {
			buttons = append(buttons, b)
		}
	}
	var rows tgview.Rows
	for pair := range slices.Chunk(buttons, 2) {
		rows = rows.Add(pair...)
	}
	return telegramDocReply(d, telegramFooter(rows, "new", ""))
}

func telegramDraftGone() telegramReply {
	return telegramWarn("Esse rascunho venceu", tgview.Text("Envie /nova para começar de novo."))
}

func (a *telegramAPI) startDraft(req telegramRequest, kind string, now time.Time) telegramReply {
	if _, ok := telegramTemplates[kind]; !ok {
		return telegramDraftGone()
	}
	projects := a.service.projectSnapshot()
	if len(projects) == 0 {
		return telegramSay("📦", "Nenhum projeto conectado", tgview.Text("Envie /projeto para conectar o primeiro."))
	}
	// The oldest draft gives its place.
	for len(a.drafts) >= telegramDrafts {
		oldest := ""
		for id, d := range a.drafts {
			if oldest == "" || d.expires.Before(a.drafts[oldest].expires) {
				oldest = id
			}
		}
		a.dropDraft(oldest)
	}
	id := rand.Text()
	d := &telegramDraft{expires: now.Add(telegramDraftTTL), update: req.Update, kind: kind}
	a.drafts[id] = d
	if len(projects) == 1 {
		d.repo = projects[0].Repo
	}
	return a.draftScreen(id, d, "")
}

// draftPress handles a button of the wizard. args is "start <kind>" or "<draft> <action> [value]".
func (a *telegramAPI) draftPress(req telegramRequest, args string, now time.Time) telegramReply {
	first, rest := cutWord(args)
	if first == "start" {
		return a.startDraft(req, rest, now)
	}
	d := a.drafts[first]
	if d == nil {
		return telegramDraftGone()
	}
	action, value := cutWord(rest)
	switch action {
	case "repo":
		d.repo = value
	case "skip":
		d.step++
	case "cancel":
		a.dropDraft(first)
		out := telegramSay("✖️", "Cancelado. Nada mudou.")
		out.Toast = "Cancelado"
		return out
	case "area":
		n := slices.Index(telegramAreas, value)
		if n < 0 {
			return telegramDraftGone()
		}
		// The first press says yes: who touches an area means it, and a wrong yes only asks for more care.
		next := d.areas[n] == nil || !*d.areas[n]
		d.areas[n] = &next
		out := a.draftScreen(first, d, "")
		out.Toast = value + ": " + yesNo(next)
		return out
	case "none":
		no := false
		for n := range d.areas {
			if d.areas[n] == nil {
				d.areas[n] = &no
			}
		}
		return a.draftScreen(first, d, "")
	case "priority":
		if telegramPriorityPT[value] == "" {
			return telegramDraftGone()
		}
		d.priority = value
		out := a.draftScreen(first, d, "")
		out.Toast = "Prioridade " + strings.ToLower(telegramPriorityPT[value])
		return out
	case "review":
		return a.reviewDraft(first, d, now)
	}
	return a.draftScreen(first, d, "")
}

// draftAnswer takes the text of a question. args is "<draft> title" or "<draft> field <id>".
func (a *telegramAPI) draftAnswer(args, text string, now time.Time) telegramReply {
	id, rest := cutWord(args)
	d := a.drafts[id]
	if d == nil {
		return telegramDraftGone()
	}
	text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) || strings.Contains(text, strings.TrimSpace(specMarker)) {
		return a.draftScreen(id, d, "O texto tem caracteres que não posso usar.")
	}
	if text == "" {
		return a.draftScreen(id, d, "Preciso de um texto.")
	}
	fields := telegramTemplates[d.kind].fields
	switch action, field := cutWord(rest); {
	case action == "title" && d.title == "":
		if strings.Contains(text, "\n") || len(text) > 256 {
			return a.draftScreen(id, d, "O título é uma linha só, e curta.")
		}
		d.title = text
	case action == "field" && d.step < len(fields) && fields[d.step].id == field:
		if utf8.RuneCountInString(text) > telegramAnswerRunes {
			return a.draftScreen(id, d, fmt.Sprintf("Use até %d caracteres. O resto você completa no item.", telegramAnswerRunes))
		}
		// Counted as it is sent, so that no part is left out of the confirmation.
		total := utf8.RuneCountInString(html.EscapeString(text))
		for _, s := range d.answers {
			total += utf8.RuneCountInString(html.EscapeString(s.text))
		}
		if total > telegramAnswersRunes {
			return a.draftScreen(id, d, "As respostas juntas ficaram longas demais. Resuma esta; o resto você completa no item.")
		}
		d.answers = append(d.answers, telegramSection{fields[d.step], text})
		d.step++
	}
	return a.draftScreen(id, d, "")
}

// draftScreen shows the next thing the draft needs: project, title, the sections of the form, then the switches.
func (a *telegramAPI) draftScreen(id string, d *telegramDraft, problem string) telegramReply {
	for _, token := range d.buttons {
		delete(a.choices, token)
	}
	d.buttons = nil
	fields := telegramTemplates[d.kind].fields
	cancel := func() tgview.Button { return a.draftButton(id, d, "cancel", "Cancelar", tgview.Danger, false) }
	question := func(action, title, text string, step int, skip bool) telegramReply {
		m := tgview.New("✏️", title)
		if problem != "" {
			m.Line(tgview.Join(" ", "⚠️", tgview.Text(problem)))
		}
		m.Quote(tgview.Text(text)).Line(tgview.Text("Responda a esta mensagem.")).
			Footer(tgview.Text(fmt.Sprintf("%s · pergunta %d de %d · o rascunho vale 30 minutos",
				telegramKindLabel(d.kind), step, len(fields)+1)))
		var rows tgview.Rows
		if skip {
			rows = rows.Add(a.draftButton(id, d, "skip", "Pular", "", false), cancel())
		}
		out := telegramDocReply(m, rows)
		out.Ask = a.draftButton(id, d, action, "?", "", true).Token
		return out
	}
	switch {
	case d.repo == "":
		var buttons []tgview.Button
		// A keyboard has room for so many; the text form of /nova takes any other.
		projects := a.service.projectSnapshot()
		for _, p := range projects[:min(len(projects), 20)] {
			buttons = append(buttons, a.draftButton(id, d, "repo "+p.Repo, truncateRunes(p.Repo, 48), "", false))
		}
		var rows tgview.Rows
		for pair := range slices.Chunk(buttons, 2) {
			rows = rows.Add(pair...)
		}
		rows = rows.Add(cancel())
		return telegramDocReply(tgview.New("📦", "Em qual projeto?").Footer(tgview.Text(telegramKindLabel(d.kind))), rows)
	case d.title == "":
		return question("title", "Título da tarefa", "Escreva o título, em uma linha.", 1, false)
	case d.step < len(fields):
		f := fields[d.step]
		title := f.label
		if !f.required {
			title += " (opcional)"
		}
		return question("field "+f.id, title, telegramQuestions[f.id], d.step+2, !f.required)
	}

	m := tgview.New("🛡️", "Áreas sensíveis e prioridade").
		Line(tgview.Text("A tarefa mexe em alguma destas áreas? Toque nas que ela muda; depois, em Nenhuma outra."))
	var switches []tgview.Button
	var state []tgview.Field
	complete, unanswered, touched := d.priority != "", false, false
	for i, area := range telegramAreas {
		label, value := "▫️ "+area, "▫️ sem resposta"
		if v := d.areas[i]; v != nil {
			value = "❌ Não"
			if *v {
				value, touched = "✅ Sim", true
			}
			label = value[:strings.IndexByte(value, ' ')] + " " + area + ": " + yesNo(*v)
		} else {
			complete, unanswered = false, true
		}
		state = append(state, tgview.Field{Name: area, Value: tgview.Text(value)})
		switches = append(switches, a.draftButton(id, d, "area "+area, label, "", false))
	}
	priority := "▫️ sem resposta"
	var priorities3 []tgview.Button
	for _, p := range priorities {
		label, style := "▫️ "+telegramPriorityPT[p], ""
		if d.priority == p {
			label, style, priority = "✅ "+telegramPriorityPT[p], tgview.Primary, telegramPriorityPT[p]
		}
		priorities3 = append(priorities3, a.draftButton(id, d, "priority "+p, label, style, false))
	}
	m.Fields(append(state, tgview.Field{Name: "Prioridade", Value: tgview.Text(priority)})...)
	rows := tgview.Rows{}.Add(switches[:2]...).Add(switches[2:]...)
	if unanswered {
		label := "Nenhuma destas"
		if touched {
			label = "Nenhuma outra"
		}
		rows = rows.Add(a.draftButton(id, d, "none", label, "", false))
	}
	rows = rows.Add(priorities3...)
	if complete {
		rows = rows.Add(a.draftButton(id, d, "review", "➡️ Revisar e criar", tgview.Primary, false))
	} else {
		m.Footer(tgview.Text("A revisão aparece quando todas tiverem resposta."))
	}
	return telegramDocReply(m, rows.Add(cancel()))
}

// reviewDraft shows everything that will be written and asks for the confirmation.
func (a *telegramAPI) reviewDraft(id string, d *telegramDraft, now time.Time) telegramReply {
	template := telegramTemplates[d.kind]
	sensitive := false
	for _, v := range d.areas {
		if v == nil {
			return a.draftScreen(id, d, "")
		}
		sensitive = sensitive || *v
	}
	if d.priority == "" || d.title == "" || d.repo == "" || d.step < len(template.fields) {
		return a.draftScreen(id, d, "")
	}
	create := telegramCreateRequest(d.repo, d.title, template, d.answers, d.priority, sensitive)
	if failure := a.service.validateCreateItem(create); failure != nil {
		a.dropDraft(id)
		return telegramWarn("Item não aceito", tgview.Text(failure.message))
	}
	m := tgview.New("📝", "Criar este item?")
	fields := []tgview.Field{
		{Name: "Projeto", Value: tgview.Bold(create.Repo)},
		{Name: "Tipo", Value: tgview.Text(telegramKindLabel(d.kind))},
		{Name: "Título", Value: tgview.Text(create.Title)},
		{Name: "Prioridade", Value: tgview.Text(telegramPriorityPT[d.priority])},
	}
	for i, area := range telegramAreas {
		fields = append(fields, tgview.Field{Name: area, Value: tgview.Text(yesNo(*d.areas[i]))})
	}
	fields = append(fields, tgview.Field{Name: "Sensível", Value: tgview.Text(yesNo(sensitive))})
	m.Fields(fields...)
	for _, s := range d.answers {
		m.Section("", s.field.label).Quote(tgview.Text(s.text))
	}
	update := d.update
	a.dropDraft(id)
	return a.prepare(telegramConfirmation{create: &create, update: update}, now, m)
}
