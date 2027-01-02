package dispatch

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/tgview"
)

// What the owner sees of the health of the factory: the dashboard page and the Telegram screen.

type healthTaskView struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
}

type healthOpenView struct {
	Fingerprint string           `json:"fingerprint"`
	Kind        string           `json:"kind"`
	Title       string           `json:"title"`
	Since       *time.Time       `json:"since"`
	Detail      string           `json:"detail"`
	Tasks       []healthTaskView `json:"tasks"`
	// Investigation is "", "queued", "running", "diagnosed" or "failed".
	Investigation  string `json:"investigation"`
	CanInvestigate bool   `json:"can_investigate"`
}

type healthCaseView struct {
	Fingerprint    string       `json:"fingerprint"`
	Title          string       `json:"title"`
	Status         string       `json:"status"`
	StartedAt      *time.Time   `json:"started_at"`
	Diagnosis      *hkDiagnosis `json:"diagnosis"`
	Failure        string       `json:"failure"`
	NotPublished   string       `json:"not_published"`
	PullURL        string       `json:"pull_url"`
	PullClosed     bool         `json:"pull_closed"`
	Open           bool         `json:"open"`
	CanInvestigate bool         `json:"can_investigate"`
}

type healthWaitingView struct {
	Fingerprint string `json:"fingerprint"`
	Title       string `json:"title"`
	Action      string `json:"action"`
	PullURL     string `json:"pull_url"`
}

type factoryHealthView struct {
	// FeedKnown is false when the state of the server is unknown, which is not the same as healthy.
	FeedKnown bool                 `json:"feed_known"`
	FeedAt    *time.Time           `json:"feed_at"`
	Open      []healthOpenView     `json:"open"`
	Repaired  []healthRepairedView `json:"repaired"`
	Cases     []healthCaseView     `json:"cases"`
	Waiting   []healthWaitingView  `json:"waiting"`
	// SolvedAlone counts the repairs of the last 30 days; null when the feed was never read.
	SolvedAlone  *int       `json:"solved_alone_30d"`
	SolvedSince  *time.Time `json:"solved_since"`
	Investigator struct {
		Available bool   `json:"available"`
		Reason    string `json:"reason"`
		UsedToday int    `json:"used_today"`
		PerDay    int    `json:"per_day"`
	} `json:"investigator"`
}

func hkTitle(kind, code, target string) string {
	if kind == hkKindStop {
		if target == "" {
			target = code
		}
		return "Tarefa parada: " + truncateRunes(target, 160)
	}
	text := hkProblemText[code]
	switch {
	case text == "" && target == "":
		return code
	case text == "":
		return code + " · " + target
	case strings.HasPrefix(code, "container-"):
		return target + " " + text
	}
	return text
}

// hkProblemText and hkRepairText say the codes of the watchdog in plain words.
var hkProblemText = map[string]string{
	"container-stopped":   "parou",
	"container-missing":   "está ausente",
	"container-unhealthy": "falhou na verificação",
	"container-loop":      "reinicia repetidamente",
	"container-oom":       "parou por falta de memória",
	"container-probe":     "não responde",
	"docker":              "O Docker não responde",
	"disk":                "O disco está quase cheio",
	"memory":              "Há pouca memória livre",
	"oom":                 "Um processo foi encerrado por falta de memória",
	"backup":              "O backup está atrasado",
	"restore":             "O teste de restauração está atrasado",
	"units":               "Há serviços do sistema com falha",
	"certificate":         "O certificado precisa de atenção",
	"tailscale":           "O Tailscale está desconectado",
	"clock":               "O relógio está fora de sincronia",
	"reboot":              "O servidor precisa reiniciar",
}

var hkRepairText = map[string]string{
	"restart":   "serviço reiniciado",
	"prune":     "cache antigo removido",
	"prune-all": "cache removido",
}

type healthRepairedView struct {
	hkSolved
	Title      string `json:"title"`
	RepairText string `json:"repair_text"`
}

func (s *Service) hkPullURL(number int) string {
	if number <= 0 || s.cfg.FactoryRepo == "" {
		return ""
	}
	return "https://github.com/" + s.cfg.FactoryRepo + "/pull/" + strconv.Itoa(number)
}

// hkOwnerActionLocked says what waits for the owner after an investigation.
func (s *Service) hkOwnerActionLocked(c *hkCase) (needed bool, action string) {
	d := c.Diagnosis
	own := ""
	if d != nil {
		own = d.OwnerAction
	}
	or := func(text string) string {
		if own != "" {
			return own
		}
		return text
	}
	switch {
	case c.Status == hkFailed:
		return true, "Confira o problema no servidor ou peça uma nova investigação."
	case c.PR > 0 && !c.PRClosed:
		return true, "Revise o pull request e faça o merge se concordar."
	case c.Status != hkDiagnosed || d == nil:
		return false, ""
	case c.PR > 0:
		return false, or("O pull request foi fechado. Se o problema continuar, peça uma nova investigação.")
	case c.NotPublished != "":
		return true, or("Leia o diagnóstico e corrija a causa.")
	case d.Fix == "none":
		return true, or("O agente não achou o que mudar no repositório. Confira o problema no servidor.")
	}
	return true, or("Leia o diagnóstico e corrija a causa.")
}

func (s *Service) factoryHealth(now time.Time) factoryHealthView {
	feed, known := s.readHealth(now)
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.hkStateLocked()
	facts := s.hkFactsLocked(feed, known)
	v := factoryHealthView{FeedKnown: known, Open: []healthOpenView{}, Repaired: []healthRepairedView{}, Cases: []healthCaseView{}, Waiting: []healthWaitingView{}}
	if known {
		v.FeedAt = &feed.At
	}
	_, why := s.hkAgentLocked()
	v.Investigator.Available, v.Investigator.Reason = why == "", why
	v.Investigator.UsedToday, v.Investigator.PerDay = h.today(now), hkPerDay
	room := why == "" && h.today(now)+h.queued() < hkPerDay
	running := func(fp string) bool { return h.Run != nil && h.Run.Fingerprint == fp }
	investigation := func(fp string) string {
		c := h.Cases[fp]
		switch {
		case running(fp):
			return "running"
		case c == nil:
			return ""
		case c.Queued:
			return "queued"
		}
		return c.Status
	}
	canAsk := func(fp string) bool {
		state := investigation(fp)
		return room && state != "running" && state != "queued"
	}
	open := map[string]bool{}
	for _, f := range facts {
		if !f.Open {
			continue
		}
		open[f.Fingerprint] = true
		row := healthOpenView{Fingerprint: f.Fingerprint, Kind: f.Kind, Title: hkTitle(f.Kind, f.Code, f.Target), Tasks: []healthTaskView{},
			Investigation: investigation(f.Fingerprint), CanInvestigate: canAsk(f.Fingerprint)}
		if !f.Since.IsZero() {
			row.Since = &f.Since
		}
		action := ""
		if p := f.Problem; p != nil {
			switch {
			case p.GaveUp:
				row.Detail = fmt.Sprintf("O reparo automático desistiu depois de %d tentativa(s).", p.Attempts)
				action = "Confira o servidor: o reparo automático não resolveu."
			case !p.Repairable:
				row.Detail = "Não há reparo automático para este problema."
				action = "Confira o servidor: não há reparo automático."
			default:
				row.Detail = fmt.Sprintf("Reparo automático em andamento (%d tentativa(s)).", p.Attempts)
			}
			if p.Occurrences > 1 {
				row.Detail += fmt.Sprintf(" Aconteceu %d vezes em 7 dias.", p.Occurrences)
			}
		} else {
			for _, stop := range f.Stops {
				repo, n := splitKey(stop.Key)
				row.Tasks = append(row.Tasks, healthTaskView{repo, n})
			}
			row.Detail = fmt.Sprintf("%d tarefa(s) parada(s) por esta causa.", len(f.Stops))
			action = classifyProblem(f.Stops[0].Reason, "", "", false).OwnerAction
		}
		v.Open = append(v.Open, row)
		// A finished investigation says what to do better than the general text, and is listed below.
		if state := row.Investigation; action != "" && state == "" {
			v.Waiting = append(v.Waiting, healthWaitingView{Fingerprint: f.Fingerprint, Title: row.Title, Action: action})
		}
	}
	for _, fp := range slices.SortedFunc(maps.Keys(h.Cases), func(a, b string) int { return h.Cases[b].StartedAt.Compare(h.Cases[a].StartedAt) }) {
		c := h.Cases[fp]
		row := healthCaseView{Fingerprint: fp, Title: hkTitle(c.Kind, c.Code, c.Target), Status: investigation(fp), Diagnosis: c.Diagnosis,
			Failure: c.Failure, NotPublished: c.NotPublished, PullURL: s.hkPullURL(c.PR), PullClosed: c.PRClosed, Open: open[fp],
			CanInvestigate: open[fp] && canAsk(fp)}
		if !c.StartedAt.IsZero() {
			row.StartedAt = &c.StartedAt
		}
		if row.Status == "" {
			continue
		}
		v.Cases = append(v.Cases, row)
		pending := c.PR > 0 && !c.PRClosed
		if needed, action := s.hkOwnerActionLocked(c); needed && (open[fp] || pending) && row.Status != "running" && row.Status != "queued" {
			v.Waiting = append(v.Waiting, healthWaitingView{Fingerprint: fp, Title: row.Title, Action: action, PullURL: row.PullURL})
		}
	}
	for i := len(h.Solved) - 1; i >= 0; i-- {
		if h.Solved[i].At.After(now.Add(-hkSolvedKept)) {
			solved := h.Solved[i]
			v.Repaired = append(v.Repaired, healthRepairedView{solved, hkTitle(hkKindHealth, solved.Code, solved.Target),
				cmp.Or(hkRepairText[solved.Repair], solved.Repair)})
		}
	}
	if !h.Since.IsZero() {
		count := len(v.Repaired)
		v.SolvedAlone, v.SolvedSince = &count, &h.Since
	}
	return v
}

func (h *housekeeperState) queued() int {
	n := 0
	for _, c := range h.Cases {
		if c.Queued {
			n++
		}
	}
	return n
}

func (s *Service) getFactoryHealth(w http.ResponseWriter, _ *http.Request) {
	reply(w, 200, s.factoryHealth(utcNow()))
}

// postInvestigate queues an investigation the owner asked for again. The limit of the day still holds.
func (s *Service) postInvestigate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Fingerprint string `json:"fingerprint"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	now := utcNow()
	feed, known := s.readHealth(now)
	status, message := func() (int, string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		h := s.hkStateLocked()
		facts := s.hkFactsLocked(feed, known)
		i := slices.IndexFunc(facts, func(f hkFact) bool { return f.Open && f.Fingerprint == req.Fingerprint })
		if i < 0 {
			return 404, "Este problema não está aberto agora."
		}
		if _, why := s.hkAgentLocked(); why != "" {
			return 409, why
		}
		f, c := facts[i], h.Cases[req.Fingerprint]
		if h.Run != nil && h.Run.Fingerprint == f.Fingerprint || c != nil && c.Queued {
			return 409, "Este problema já está na fila de investigação."
		}
		if h.today(now)+h.queued() >= hkPerDay {
			return 409, fmt.Sprintf("O limite de %d investigações por dia foi atingido. Tente amanhã.", hkPerDay)
		}
		if c == nil {
			c = &hkCase{Kind: f.Kind, Code: f.Code, Target: f.Target}
			h.Cases[f.Fingerprint] = c
		}
		c.Queued, c.Gone = true, false
		if s.save() != nil {
			return 500, "Não foi possível salvar o pedido."
		}
		return 202, ""
	}()
	if status != 202 {
		fail(w, status, message)
		return
	}
	s.signalWake()
	reply(w, 202, s.factoryHealth(utcNow()))
}

func (s *Service) telegramHealth(now time.Time) telegramReply {
	v := s.factoryHealth(now)
	d := tgview.New("🩺", "Saúde da factory")
	if !v.FeedKnown {
		d.Quote(tgview.Text("⚪ Estado do servidor desconhecido: o watchdog não enviou dados recentes."))
	}
	solved := "sem dados"
	if v.SolvedAlone != nil {
		solved = strconv.Itoa(*v.SolvedAlone)
	}
	d.Line(tgview.Text(fmt.Sprintf("Abertos: %d · Aguardam você: %d · Resolvidos sem você (30 dias): %s", len(v.Open), len(v.Waiting), solved)))
	var lines []tgview.HTML
	for _, row := range v.Open[:min(len(v.Open), telegramPageSize)] {
		lines = append(lines, tgview.Join(" · ", tgview.Text(truncateRunes(notifyText(row.Title, 120), 100)), tgview.Text(row.Detail)))
	}
	if len(lines) > 0 {
		d.Section("🔴", "Abertos agora").List(lines...)
	} else if v.FeedKnown {
		d.Line(tgview.Text("Nenhum problema aberto."))
	}
	lines = nil
	for _, row := range v.Waiting[:min(len(v.Waiting), telegramPageSize)] {
		line := tgview.Join(": ", tgview.Text(truncateRunes(notifyText(row.Title, 120), 100)), tgview.Text(truncateRunes(notifyText(row.Action, 400), 200)))
		if row.PullURL != "" {
			line = tgview.Join(" · ", line, tgview.Link("pull request", row.PullURL))
		}
		lines = append(lines, line)
	}
	if len(lines) > 0 {
		d.Section("🔔", "Aguardam você").List(lines...)
	}
	d.Footer(tgview.Join(" ", tgview.Text("Atualizado"), tgview.At(now)))
	rows := tgview.Rows{}.Add(telegramURL("🌐 Saúde no painel", strings.TrimSuffix(s.cfg.Origin, "/")+"/#health"))
	return telegramDocReply(d, telegramFooter(rows, "health", ""))
}
