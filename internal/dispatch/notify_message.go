package dispatch

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/tgview"
)

const (
	// notifyHeadlineMaxRunes keeps the title short enough for the notification of the phone.
	notifyHeadlineMaxRunes = 80
	// notifyNoteMaxRunes bounds each free text of a message.
	notifyNoteMaxRunes = 1200
)

// notice is one notification before it is written. Every message of the queue has the same order: title, facts,
// context, what the owner does, long text, time and buttons. Empty parts are left out.
type notice struct {
	icon     string
	headline string // what happened
	repo     string
	number   int
	task     string // title of the item
	stage    string
	fields   []tgview.Field // after project, task and stage
	note     string
	action   string // what the owner does
	// detailTitle names the long text, given as one string or as a list.
	detailTitle string
	detail      string
	list        []string
	external    tgview.Button // where the action happens, when it is not the panel
	link        string        // the item or the dashboard
}

// notifyText cleans a text that may come from an agent: no terminal controls, secrets or mentions.
func notifyText(raw string, maxRunes int) string {
	s := cleanOwnerText(raw, 8*maxRunes)
	return truncateRunes(notifyMentionRE.ReplaceAllString(s, "${1}@\u200b${2}"), maxRunes)
}

func notifyStageField(stage string) tgview.HTML {
	n := slices.Index(stages, stage)
	if n < 0 {
		return ""
	}
	return tgview.Text(tgview.Bar(int64(n+1), int64(len(stages)), len(stages)) + " " + notifyStageLabel(stage))
}

func (s *Service) notifyRows(n notice) tgview.Rows {
	var view tgview.Button
	if s.telegramCommands && n.repo != "" && n.number > 0 {
		view = tgview.Button{Label: "Ver tarefa", View: "open-item:" + itemRef(n.repo, n.number)}
	}
	external := n.external
	external.Style = tgview.Primary
	return tgview.Rows(nil).Add(external).Add(view, tgview.Button{Label: "Abrir no painel", URL: n.link})
}

func (s *Service) enqueueNoticeLocked(kind string, n notice, silent bool, now time.Time) bool {
	// A headline that does not fit is repeated in full below it.
	full := notifyText(n.headline, notifyNoteMaxRunes)
	headline := truncateRunes(full, notifyHeadlineMaxRunes)
	note := notifyText(n.note, notifyNoteMaxRunes)
	if headline != full {
		note = strings.TrimSpace(full + "\n" + note)
	}
	d := tgview.New(n.icon, strings.TrimSuffix(headline, "."))

	var task tgview.HTML
	if n.number > 0 {
		task = tgview.Text(strings.TrimSpace("#" + strconv.Itoa(n.number) + " " + sanitizeNotifyTitle(n.task)))
	}
	d.Fields(append([]tgview.Field{
		{Name: "Projeto", Value: tgview.Text(n.repo)},
		{Name: "Tarefa", Value: task},
		{Name: "Etapa", Value: notifyStageField(n.stage)},
	}, n.fields...)...)
	d.Line(tgview.Text(note))
	d.Quote(tgview.Text(notifyText(n.action, notifyNoteMaxRunes)))
	items := make([]tgview.HTML, 0, len(n.list)+1)
	if n.detail != "" {
		items = append(items, tgview.Text(notifyText(n.detail, notifyNoteMaxRunes)))
	}
	for _, item := range n.list {
		items = append(items, tgview.Text("• "+notifyText(item, 200)))
	}
	d.Details(n.detailTitle, tgview.Join("\n", items...))
	d.Footer(tgview.At(now))
	return s.enqueueViewLocked(kind, d, s.notifyRows(n), silent, now)
}

// itemNotice starts a notification about a task.
func (s *Service) itemNotice(repo string, number int, title, stage string) notice {
	return notice{repo: repo, number: number, task: title, stage: stage, link: s.dashboardItemURL(repo, number)}
}
