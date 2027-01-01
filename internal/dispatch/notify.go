package dispatch

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

const (
	notifyMaxQueue              = 100
	notifyMaxAttempts           = 8
	notifyMaxBadRequestAttempts = 3
	notifyMaxAge                = 24 * time.Hour
	notifyStallThreshold        = 20 * time.Minute
	notifyCauseGroupWindow      = 30 * time.Minute
	notifyCauseGroupMaxList     = 10
	notifyPauseInterval         = 30 * time.Minute
	notifyTitleMaxRunes         = 80
	notifyTextMaxRunes          = 4096
	notifyRequestTimeout        = 15 * time.Second
	notifyMaxRespBytes          = 16 << 10
)

var notifyBadRequestDelay = 5 * time.Second

var notifyBackoffs = []time.Duration{
	5 * time.Second,
	15 * time.Second,
	45 * time.Second,
	2 * time.Minute,
	5 * time.Minute,
	15 * time.Minute,
	30 * time.Minute,
}

// notifyTransport bypasses ambient HTTP(S)_PROXY so the dispatcher calls notify-gateway directly on its private link.
var notifyTransport = func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	return t
}()

type notifyState struct {
	BaselineRepos     map[string]bool            `json:"baseline_repos,omitempty"`
	PendingBaseline   map[string]bool            `json:"pending_baseline,omitempty"`
	Items             map[string]notifiedItem    `json:"items,omitempty"`
	Queue             []queuedMessage            `json:"queue,omitempty"`
	ExpiredProviders  map[string]bool            `json:"expired_providers,omitempty"`
	DailyLimitDay     string                     `json:"daily_limit_day,omitempty"`
	StalledRuns       map[string]bool            `json:"stalled_runs,omitempty"`
	ActiveCauseGroups map[string]causeGroupState `json:"active_cause_groups,omitempty"`
}

type causeGroupState struct {
	Type        string    `json:"type"`
	TypeLabel   string    `json:"type_label,omitempty"`
	CauseKey    string    `json:"cause_key"`
	Actor       string    `json:"actor,omitempty"`
	OwnerAction string    `json:"owner_action,omitempty"`
	FirstAt     time.Time `json:"first_at"`
	LastAt      time.Time `json:"last_at"`
	WindowEnd   time.Time `json:"window_end"`
	Items       []string  `json:"items"`
}

type notifiedItem struct {
	Stage             string `json:"stage,omitempty"`
	Blocked           bool   `json:"blocked,omitempty"`
	BlockedReason     string `json:"blocked_reason,omitempty"`
	OwnerAction       string `json:"owner_action,omitempty"`
	PRNumber          int    `json:"pr_number,omitempty"`
	Merged            bool   `json:"merged,omitempty"`
	ClosedOutcome     string `json:"closed_outcome,omitempty"`
	ProductionPRURL   string `json:"production_pr_url,omitempty"`
	LastFailedRunID   string `json:"last_failed_run_id,omitempty"`
	LastFailedRunRole string `json:"last_failed_run_role,omitempty"`
}

type queuedMessage struct {
	ID          string    `json:"id"`
	Kind        string    `json:"kind"` // needs_owner | problem | done | moved
	Text        string    `json:"text"`
	Silent      bool      `json:"silent"`
	CreatedAt   time.Time `json:"created_at"`
	Attempts    int       `json:"attempts,omitempty"`
	BadRequests int       `json:"bad_requests,omitempty"`
	NextTryAt   time.Time `json:"next_try_at,omitempty"`
}

type notifyDeliveryResult struct {
	ok         bool
	permanent  bool
	errClass   string
	retryAfter time.Duration
}

func (s *Service) notifyEnabled() bool {
	return s.cfg.NotifyURL != "" && s.cfg.NotifyKey != ""
}

func (s *Service) ensureNotifyStateLocked() *notifyState {
	if s.state.data.Notify == nil {
		s.state.data.Notify = &notifyState{}
	}
	ns := s.state.data.Notify
	if ns.BaselineRepos == nil {
		ns.BaselineRepos = map[string]bool{}
	}
	if ns.PendingBaseline == nil {
		ns.PendingBaseline = map[string]bool{}
	}
	if ns.Items == nil {
		ns.Items = map[string]notifiedItem{}
	}
	if ns.ExpiredProviders == nil {
		ns.ExpiredProviders = map[string]bool{}
	}
	if ns.StalledRuns == nil {
		ns.StalledRuns = map[string]bool{}
	}
	if ns.ActiveCauseGroups == nil {
		ns.ActiveCauseGroups = map[string]causeGroupState{}
	}
	return ns
}

func (s *Service) notifyBaselineReadyLocked(repo string) bool {
	ns := s.state.data.Notify
	return ns != nil && ns.BaselineRepos[repo]
}

func (s *Service) notifyStatusLocked() *board.Notifications {
	if !s.notifyEnabled() {
		return &board.Notifications{State: "off"}
	}
	state := s.notifyState
	if state == "" {
		state = "on"
	}
	return &board.Notifications{State: state, Reason: s.notifyReason}
}

func (s *Service) setNotifyStatusLocked(state, reason string) {
	if !s.notifyEnabled() {
		state, reason = "off", ""
	}
	changed := s.notifyState != state || s.notifyReason != reason
	s.notifyState, s.notifyReason = state, reason
	status := &board.Notifications{State: state, Reason: reason}
	s.viewMu.Lock()
	if s.view.Notifications == nil || s.view.Notifications.State != status.State || s.view.Notifications.Reason != status.Reason {
		s.view.Notifications = status
		s.signalView()
	} else if changed {
		s.signalView()
	}
	s.viewMu.Unlock()
}

func (s *Service) signalNotify() {
	if s.notifyWake == nil {
		return
	}
	select {
	case s.notifyWake <- struct{}{}:
	default:
	}
}

func (s *Service) enqueueNotificationLocked(kind, text string, silent bool, now time.Time) bool {
	if !s.notifyEnabled() || text == "" {
		return false
	}
	ns := s.ensureNotifyStateLocked()
	msg := queuedMessage{
		ID:        strings.ToLower(rand.Text()),
		Kind:      kind,
		Text:      truncateRunes(text, notifyTextMaxRunes),
		Silent:    silent,
		CreatedAt: now,
	}
	if len(ns.Queue) >= notifyMaxQueue {
		dropIdx := -1
		for i := range ns.Queue {
			if ns.Queue[i].Silent {
				dropIdx = i
				break
			}
		}
		if dropIdx >= 0 {
			dropped := ns.Queue[dropIdx]
			ns.Queue = append(ns.Queue[:dropIdx], ns.Queue[dropIdx+1:]...)
			slog.Warn("notification dropped", "reason", "queue_full_evict_silent", "id", dropped.ID, "kind", dropped.Kind)
		} else if silent {
			slog.Warn("notification dropped", "reason", "queue_full_silent", "id", msg.ID, "kind", msg.Kind)
			return false
		} else {
			dropped := ns.Queue[0]
			ns.Queue = ns.Queue[1:]
			slog.Warn("notification dropped", "reason", "queue_full_evict_oldest", "id", dropped.ID, "kind", dropped.Kind)
		}
	}
	ns.Queue = append(ns.Queue, msg)
	return true
}

func validateNotifyURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return errors.New("notify_url must be an HTTP(S) URL without userinfo, query or fragment")
	}
	return nil
}

func safeNotifyHTTPSURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n\t ") {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return ""
	}
	return u.String()
}

func (s *Service) dashboardItemURL(repo string, number int) string {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || number < 1 {
		return safeNotifyHTTPSURL(s.cfg.Origin)
	}
	return safeNotifyHTTPSURL(s.cfg.Origin + "/#item/" + url.PathEscape(owner) + "/" + url.PathEscape(name) + "/" + strconv.Itoa(number))
}

var (
	notifyANSIOscRE = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	notifyANSIDcsRE = regexp.MustCompile(`\x1b[P^_X][\s\S]*?\x1b\\`)
	notifyANSICsiRE = regexp.MustCompile(`(?:\x1b\[|\x9b)[0-?]*[ -/]*[@-~]`)
	notifyANSIEscRE = regexp.MustCompile(`\x1b[@-Z\\-_]`)
	notifyBidiRE    = regexp.MustCompile(`[\x{061C}\x{200E}\x{200F}\x{202A}-\x{202E}\x{2066}-\x{2069}\x{FEFF}]`)
	notifyCtrlRE    = regexp.MustCompile(`[\x00-\x1f\x7f-\x9f]+`)
	notifySpaceRE   = regexp.MustCompile(`\s+`)
	notifyMentionRE = regexp.MustCompile(`(^|[\s(\["'])@([A-Za-z0-9_]+)`)
)

func sanitizeNotifyTitle(raw string) string {
	s := notifyANSIOscRE.ReplaceAllString(raw, "")
	s = notifyANSIDcsRE.ReplaceAllString(s, "")
	s = notifyANSICsiRE.ReplaceAllString(s, "")
	s = notifyANSIEscRE.ReplaceAllString(s, "")
	s = notifyBidiRE.ReplaceAllString(s, "")
	s = notifyCtrlRE.ReplaceAllString(s, " ")
	s = notifySpaceRE.ReplaceAllString(s, " ")
	s = strings.TrimSpace(s)
	// Break @mentions so untrusted titles cannot ping Telegram users or groups.
	s = notifyMentionRE.ReplaceAllString(s, "${1}@\u200b${2}")
	return truncateRunes(s, notifyTitleMaxRunes)
}

// cleanOwnerText removes terminal controls and secrets before untrusted agent
// data is persisted or displayed. Schema limits bound the input arrays.
func cleanOwnerText(raw string, maxBytes int) string {
	s := raw
	s = notifyANSIOscRE.ReplaceAllString(s, "")
	s = notifyANSIDcsRE.ReplaceAllString(s, "")
	s = notifyANSICsiRE.ReplaceAllString(s, "")
	s = notifyANSIEscRE.ReplaceAllString(s, "")
	s = notifyBidiRE.ReplaceAllString(s, "")
	s = notifyCtrlRE.ReplaceAllString(s, " ")
	// Strip terminal sequences first so they cannot split a token and evade
	// redaction; redact before bounding the result.
	return strings.TrimSpace(sanitizeTraceText(s, maxBytes))
}

func notifyBlockedData(run *board.Run) string {
	if run == nil || run.BlockedReason == "" {
		return ""
	}
	s := notifyMentionRE.ReplaceAllString("Motivo: "+run.BlockedReason, "${1}@\u200b${2}")
	return truncateRunes(s, 600)
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	if maxRunes == 1 {
		return "…"
	}
	cut := strings.TrimSpace(string(runes[:maxRunes-1]))
	return cut + "…"
}

func notifyStageLabel(stage string) string {
	switch stage {
	case "backlog":
		return "Backlog"
	case "refining":
		return "Refinamento"
	case "ready":
		return "Pronto"
	case "in-progress":
		return "Em desenvolvimento"
	case "review":
		return "Code review"
	case "pull-request":
		return "Pull request"
	case "staging":
		return "Homologação"
	case "done":
		return "Concluído"
	default:
		return "Desconhecida"
	}
}

func notifyRoleLabel(role string) string {
	switch role {
	case "lead":
		return "Lead"
	case "engineer":
		return "Engineer"
	case "reviewer":
		return "Reviewer"
	default:
		return "Agente"
	}
}

func formatNotifyHeader(kind string) string {
	switch kind {
	case "needs_owner":
		return "🔔 <b>Precisa de você</b>"
	case "problem":
		return "🚨 <b>Problema</b>"
	case "done":
		return "✅ <b>Conclusão</b>"
	case "moved":
		return "➡️ <b>Movido</b>"
	default:
		return "<b>Notificação</b>"
	}
}

func formatNotifyMessage(kind, repo string, number int, title, detail, action, linkURL, linkLabel string) string {
	var lines []string
	lines = append(lines, formatNotifyHeader(kind))
	if repo != "" && number > 0 {
		cleanTitle := sanitizeNotifyTitle(title)
		header := html.EscapeString(repo) + " · #" + strconv.Itoa(number)
		if cleanTitle != "" {
			header += " " + html.EscapeString(cleanTitle)
		}
		lines = append(lines, header)
	} else if repo != "" {
		lines = append(lines, html.EscapeString(repo))
	}
	if detail != "" {
		lines = append(lines, html.EscapeString(detail))
	}
	if action != "" {
		lines = append(lines, html.EscapeString(action))
	}
	if safe := safeNotifyHTTPSURL(linkURL); safe != "" {
		label := linkLabel
		if label == "" {
			label = "Abrir no painel"
		}
		lines = append(lines, `<a href="`+html.EscapeString(safe)+`">`+html.EscapeString(label)+`</a>`)
	}
	return truncateRunes(strings.Join(lines, "\n"), notifyTextMaxRunes)
}

// notifyFailureText mirrors web/dashboard/js/format.js KNOWN_FAILURE_REASONS using fixed pt-BR templates.
// Blocked Engineer details are separately sanitized by notifyBlockedData.
func notifyFailureText(item board.Item, run *board.Run) (what, next string) {
	raw := ""
	if item.BlockedReason != nil {
		raw = strings.TrimSpace(*item.BlockedReason)
	} else if run != nil && run.Error != nil {
		raw = strings.TrimSpace(*run.Error)
	}
	lower := strings.ToLower(raw)
	fk := ""
	if run != nil {
		fk = run.FailureKind
	}
	provider := ""
	if run != nil {
		provider = providerLabel(run.Provider)
	}
	defaultWhat := "Item bloqueado."
	if !item.Blocked && run != nil && run.State == "failed" {
		defaultWhat = fmt.Sprintf("Execução do %s falhou.", notifyRoleLabel(run.Role))
	}

	switch {
	case isAgentLimit(raw) && item.Problem != nil:
		return raw, item.Problem.OwnerAction
	case item.OwnerAction != nil && *item.OwnerAction == "accept_history" || strings.Contains(lower, "histórico de labels"):
		return "O histórico de labels não pôde ser determinado.",
			`Confira as labels atuais desta issue no GitHub. Se estiverem corretas, clique em "Aceitar histórico" no painel.`
	case strings.Contains(lower, "aliviou o controle desta issue"):
		return "Outro ator aliviou o controle desta issue.",
			"Revise no GitHub quem alterou as labels ou o controle desta issue. Se estiver correto, desbloqueie e mova o item para continuar."
	case strings.Contains(lower, "mais de 1.000 edições"):
		return "A issue tem mais de 1.000 edições e não pode ser verificada automaticamente.",
			"Abra uma nova issue com o texto atualizado para que a verificação automática possa continuar."
	case fk == "sensitive" || strings.Contains(lower, "caminhos sensíveis") || strings.Contains(lower, "item sensível"):
		return "O diff toca caminhos sensíveis.",
			"Revise as alterações sensíveis no GitHub e, se estiverem corretas, aprove movendo o item para Pronto."
	case strings.Contains(lower, "precisa aprovar o conteúdo atual da issue"):
		return "O conteúdo atual da issue precisa da sua aprovação.",
			"Leia a versão atual da issue e, se estiver correta, mova o item para Pronto."
	case strings.Contains(lower, "mudou fora do despachante"):
		return "A branch ou o PR da fábrica mudou fora do despachante.",
			"Confira a branch e o PR no GitHub para ver o que mudou fora da Factory. Desfaça a alteração externa e tente novamente, ou encerre a task."
	case strings.Contains(lower, "pr foi mesclado durante a revisão"):
		return "O PR foi mesclado durante a revisão.",
			"O PR já foi mesclado e não há nova revisão a executar. Confira o item em Homologação."
	case strings.Contains(lower, "pr foi fechado sem merge"):
		return "O PR foi fechado sem merge.",
			"Reabra o PR no GitHub e tente novamente, ou encerre a task."
	case strings.Contains(lower, "arquivos protegidos") || strings.Contains(lower, "repositório inseguro"):
		return "A execução tentou devolver arquivos protegidos ou um repositório inseguro.",
			`Abra "Ver detalhes técnicos" no painel. Ajuste a tarefa para não alterar arquivos protegidos, links simbólicos ou submódulos e tente novamente.`
	case strings.Contains(lower, "três voltas de ci ou revisão"):
		return "Foram usadas as três voltas de CI ou revisão.",
			"Revise os apontamentos do CI e da revisão no GitHub. Para liberar novas rodadas, mova o item para Refinamento."
	case strings.Contains(lower, "excede 120 kib") || strings.Contains(lower, "excede 120kib"):
		return "O contexto da tarefa excede 120 KiB.",
			"Reduza o texto da issue ou divida a tarefa em issues menores e tente novamente."
	case strings.Contains(lower, "especificação excede o limite"):
		return "A especificação excede o limite de tamanho.",
			"Encurte a issue e tente novamente, ou encerre a task e crie features menores."
	case strings.Contains(lower, "especificação inválida ou a issue mudou"):
		return "A especificação retornada é inválida ou a issue mudou.",
			"Confira se a issue foi editada durante o refinamento. Revise o conteúdo atual e tente novamente."
	case strings.Contains(lower, "limite de execuções deste item atingido"):
		return "Este item atingiu o limite máximo de 50 execuções.",
			"Abra uma nova issue para continuar o trabalho."
	case strings.Contains(lower, "limite rígido de tokens") || strings.Contains(lower, "run_token_limit"):
		return "A execução atingiu o limite rígido de tokens (run_token_limit).",
			"Divida a tarefa em partes menores ou aumente o limite run_token_limit na configuração da Factory antes de tentar novamente."
	case fk == "budget_exceeded" || fk == "usage_missing" || strings.Contains(lower, "excedeu a reserva de tokens"):
		return "O uso de tokens excedeu a reserva ou não foi confirmado.",
			"Verifique o limite de reserva de tokens na configuração da Factory ou divida a tarefa em partes menores antes de tentar novamente."
	case strings.Contains(lower, "limite de memória do ambiente de trabalho"):
		return "A execução ultrapassou o limite de memória do ambiente de trabalho.",
			"Rode testes e builds com menos paralelismo e tente novamente."
	case strings.Contains(lower, "provedor ou modelo inesperado"):
		return "O Hermes informou um provedor ou modelo inesperado.",
			"Confira a configuração de modelos permitidos para este papel na tela Agentes antes de tentar novamente."
	case strings.Contains(lower, "checkout preservado do engineer"):
		return "O checkout preservado do Engineer não pôde ser verificado.",
			`Clique em "Tentar novamente" no painel para iniciar a execução com um checkout novo.`
	case strings.Contains(lower, "engineer relatou um impedimento"):
		return "O Engineer relatou um impedimento.",
			"Leia o resumo do Engineer no painel para entender o impedimento. Resolva a pendência na issue e tente novamente."
	case strings.Contains(lower, "árvore sem alterações"):
		return "O Engineer devolveu uma árvore sem alterações.",
			"Confira se a tarefa já estava resolvida ou se a especificação ficou vaga. Ajuste a issue se preciso e tente novamente."
	case strings.Contains(lower, "política de caminhos sensíveis"):
		return "A política de caminhos sensíveis da branch padrão está indisponível ou inválida.",
			"Corrija ou restaure o arquivo factory.yaml na branch padrão do repositório e tente novamente."
	case strings.Contains(lower, "provedor independente no head esperado"):
		return "A revisão não usou um provedor independente no head esperado.",
			`Confira na tela Agentes se o Reviewer usa um provedor diferente do Engineer e clique em "Tentar novamente".`
	case fk == "invalid_output" || fk == "format" || (run != nil && len(run.Problems) > 0) ||
		strings.Contains(lower, "foi recusada:") || strings.Contains(lower, "violou o contrato") || strings.Contains(lower, "violaram o contrato"):
		return "A resposta do agente foi recusada por estar fora do formato esperado.",
			`Confira os problemas encontrados em "Ver detalhes técnicos" no painel. Depois, tente novamente ou ajuste o texto da issue.`
	case fk == "quota" || strings.Contains(lower, "atingiu a cota") || strings.Contains(lower, "limite de cota") || strings.Contains(lower, "limite de uso"):
		msg := "A cota do provedor foi atingida."
		if provider != "" {
			msg = provider + " atingiu a cota ou o limite de uso."
		}
		if run != nil && run.RetryAt != nil {
			return msg, "Aguarde até " + run.RetryAt.UTC().Format("02/01 às 15:04 UTC") + " ou escolha outro provedor na tela Agentes."
		}
		return msg, "Aguarde a renovação da cota ou escolha outro provedor na tela Agentes."
	case fk == "login" || fk == "auth" || strings.Contains(lower, "login válido") || strings.Contains(lower, "autenticação"):
		if provider != "" {
			return provider + " precisa de um login válido.", "Renove o login de " + provider + " no Hermes antes de tentar novamente."
		}
		return "O provedor precisa de um login válido.", "Renove o login ou a chave desse provedor no Hermes antes de tentar novamente."
	case fk == "unavailable" || strings.Contains(lower, "está indisponível") || strings.Contains(lower, "temporariamente indisponível"):
		if provider != "" {
			return provider + " está indisponível.", "Aguarde alguns minutos ou escolha outro provedor na tela Agentes."
		}
		return "O provedor está indisponível.", "Aguarde alguns minutos ou escolha outro provedor na tela Agentes."
	case fk == "unknown_model" || strings.Contains(lower, "não reconheceu o modelo"):
		if provider != "" {
			return provider + " não reconheceu o modelo.", "Confira o nome do modelo configurado para este papel na tela Agentes antes de tentar novamente."
		}
		return "O provedor não reconheceu o modelo.", "Confira o nome do modelo configurado para este papel na tela Agentes antes de tentar novamente."
	case fk == "timeout" || strings.Contains(lower, "tempo limite") || strings.Contains(lower, "timeout"):
		return "A execução atingiu o tempo limite.",
			`Abra "Ver detalhes técnicos" no painel para ver onde parou e divida a tarefa ou tente novamente.`
	case fk == "human_input" || strings.Contains(lower, "entrada humana"):
		return "O agente pediu entrada humana; o despachante só executa tarefas autônomas.",
			"Responda às dúvidas na própria issue para deixá-la completa e tente novamente."
	case fk == "factory" || strings.Contains(lower, "infraestrutura da factory") || strings.Contains(lower, "recusada pelo launcher"):
		return "A execução falhou na infraestrutura da Factory.",
			"Peça ao operador para verificar os serviços e logs locais da Factory (runner, broker e Hermes) antes de tentar novamente."
	case strings.Contains(lower, "sem confirmar o resultado ou o consumo"):
		return "O Hermes terminou sem confirmar o resultado ou o consumo.",
			"Tente novamente. Se persistir, peça ao operador para verificar os logs locais do Hermes."
	case strings.Contains(lower, "não concluiu a execução") || strings.Contains(lower, "execução falhou no hermes"):
		return "A execução falhou no Hermes.",
			`Tente novamente. Se persistir, abra "Ver detalhes técnicos" ou peça ao operador para verificar os logs locais.`
	case strings.Contains(lower, "foi interrompida"):
		return "A execução foi interrompida.",
			`Clique em "Tentar novamente" no painel para retomar a execução.`
	case strings.Contains(lower, "foi parada"):
		return "A execução foi parada.",
			`Quando quiser retomar o trabalho, clique em "Tentar novamente" no painel.`
	default:
		return defaultWhat,
			`Se o problema persistir, abra "Ver detalhes técnicos" no painel para investigar. Depois de resolver a causa, clique em "Tentar novamente".`
	}
}

func isHistoricalFailedRunItem(item board.Item, run *board.Run) bool {
	if item.Blocked || run == nil || run.State != "failed" {
		return false
	}
	if item.Stage == "staging" || item.Stage == "done" {
		return true
	}
	roleStage := map[string]string{
		"lead":     "refining",
		"engineer": "in-progress",
		"reviewer": "review",
	}[run.Role]
	if roleStage == "" {
		return false
	}
	return stageRank(item.Stage) > stageRank(roleStage)
}

func snapshotNotifiedItem(item board.Item, merged bool) notifiedItem {
	ni := notifiedItem{
		Stage:   item.Stage,
		Blocked: item.Blocked,
		Merged:  merged,
	}
	if item.BlockedReason != nil {
		ni.BlockedReason = *item.BlockedReason
	}
	if item.OwnerAction != nil {
		ni.OwnerAction = *item.OwnerAction
	}
	if item.PR != nil {
		ni.PRNumber = item.PR.Number
	}
	if item.ProductionPRURL != nil {
		ni.ProductionPRURL = *item.ProductionPRURL
	}
	if item.Closed != nil {
		ni.ClosedOutcome = item.Closed.Outcome
	}
	if item.Run != nil && item.Run.State == "failed" {
		ni.LastFailedRunID = item.Run.ID
		ni.LastFailedRunRole = item.Run.Role
	}
	return ni
}

func (s *Service) observeNotificationsLocked(freshItems []board.Item, mergedByKey, unreadable, priorRecords map[string]bool) {
	if !s.notifyEnabled() {
		return
	}
	ns := s.ensureNotifyStateLocked()
	now := utcNow()
	dirty := false
	queued := false

	// Group freshly read items by repo so we can baseline any newly connected project once without sending alerts.
	newRepos := map[string]bool{}
	for _, p := range s.cfg.Projects {
		if !ns.BaselineRepos[p.Repo] {
			newRepos[p.Repo] = true
		}
	}
	for k := range unreadable {
		repo, _ := splitKey(k)
		if newRepos[repo] && !ns.PendingBaseline[k] {
			ns.PendingBaseline[k] = true
			dirty = true
		}
	}
	for _, item := range freshItems {
		if item.Removed {
			continue
		}
		k := key(item.Repo, item.Number)
		cur := snapshotNotifiedItem(item, mergedByKey[k])
		if newRepos[item.Repo] {
			if ns.Items[k] != cur {
				ns.Items[k] = cur
				dirty = true
			}
			delete(ns.PendingBaseline, k)
			continue
		}
		prev, prevExists := ns.Items[k]
		if !prevExists && (ns.PendingBaseline[k] || priorRecords[k]) {
			delete(ns.PendingBaseline, k)
			ns.Items[k] = cur
			dirty = true
			continue
		}
		if cur.LastFailedRunID == "" && prev.LastFailedRunID != "" {
			// Keep the previous failed run ID only if the latest run hasn't changed; otherwise allow future runs to notify.
			if item.Run != nil && item.Run.ID == prev.LastFailedRunID {
				cur.LastFailedRunID = prev.LastFailedRunID
			}
		}
		if prev == cur && prevExists {
			continue
		}
		r := s.state.data.Items[k]
		if s.emitItemTransitionLocked(item, prev, prevExists, cur, r, now) {
			queued = true
		}
		ns.Items[k] = cur
		dirty = true
	}
	for repo := range newRepos {
		ns.BaselineRepos[repo] = true
		dirty = true
	}
	if flushedDirty, flushedQueued := s.flushExpiredCauseGroupsLocked(now); flushedDirty {
		dirty = true
		if flushedQueued {
			queued = true
		}
	}
	if dirty {
		if err := s.save(); err == nil && queued {
			s.signalNotify()
		}
	}
}

func (s *Service) emitItemTransitionLocked(item board.Item, prev notifiedItem, prevExists bool, cur notifiedItem, r *record, now time.Time) bool {
	dashURL := s.dashboardItemURL(item.Repo, item.Number)
	stageText := notifyStageLabel(cur.Stage)
	prURL := ""
	if item.PR != nil {
		prURL = safeNotifyHTTPSURL(item.PR.URL)
	}
	prodURL := safeNotifyHTTPSURL(cur.ProductionPRURL)
	if prodURL == "" {
		prodURL = dashURL
	}

	// Priority 1: "Precisa de você"
	switch {
	case cur.OwnerAction == "accept_history" && prev.OwnerAction != "accept_history":
		detail := fmt.Sprintf("O histórico de labels não pôde ser determinado. Etapa atual: %s.", stageText)
		action := `Confira as labels atuais desta issue no GitHub e clique em "Aceitar histórico" no painel.`
		return s.enqueueNotificationLocked("needs_owner", formatNotifyMessage("needs_owner", item.Repo, item.Number, item.Title, detail, action, dashURL, "Abrir no painel"), false, now)

	case cur.OwnerAction == "approve_production" && prev.OwnerAction != "approve_production":
		detail := fmt.Sprintf("O PR de produção aguarda sua aprovação. Etapa atual: %s.", stageText)
		action := "Revise e aprove o PR de produção no GitHub."
		linkLabel := "Abrir no painel"
		if prodURL != dashURL {
			linkLabel = "Abrir PR de produção"
		}
		return s.enqueueNotificationLocked("needs_owner", formatNotifyMessage("needs_owner", item.Repo, item.Number, item.Title, detail, action, prodURL, linkLabel), false, now)

	case cur.OwnerAction == "approve_spec" && prev.OwnerAction != "approve_spec":
		var detail, action string
		if cur.Blocked {
			what, next := notifyFailureText(item, item.Run)
			detail = fmt.Sprintf("%s Etapa atual: %s.", what, stageText)
			action = next
		} else {
			detail = fmt.Sprintf("Especificação pronta para aprovação. Etapa atual: %s.", stageText)
			if item.Sensitive {
				detail = fmt.Sprintf("Item sensível aguardando aprovação. Etapa atual: %s.", stageText)
			}
			action = "Revise o item e aprove para Pronto no painel."
		}
		return s.enqueueNotificationLocked("needs_owner", formatNotifyMessage("needs_owner", item.Repo, item.Number, item.Title, detail, action, dashURL, "Abrir no painel"), false, now)

	case cur.Stage == "pull-request" && !cur.Blocked && !item.Removed && cur.PRNumber > 0 &&
		(!prevExists || prev.Stage != "pull-request" || prev.Blocked || prev.PRNumber != cur.PRNumber):
		detail := fmt.Sprintf("O PR #%d está pronto e aguardando seu merge. Etapa atual: %s.", cur.PRNumber, stageText)
		action := "Revise e faça o merge do PR no GitHub."
		link, label := dashURL, "Abrir no painel"
		if prURL != "" {
			link, label = prURL, fmt.Sprintf("Abrir PR #%d", cur.PRNumber)
		}
		return s.enqueueNotificationLocked("needs_owner", formatNotifyMessage("needs_owner", item.Repo, item.Number, item.Title, detail, action, link, label), false, now)
	}

	// Priority 2: "Conclusão"
	if cur.ClosedOutcome == closeOutcomeCancelled && prevExists && prev.ClosedOutcome != closeOutcomeCancelled {
		detail := fmt.Sprintf("Tarefa encerrada pelo dono como cancelada. Etapa: %s.", stageText)
		return s.enqueueNotificationLocked("done", formatNotifyMessage("done", item.Repo, item.Number, item.Title, detail, "", dashURL, "Abrir no painel"), true, now)
	}
	if cur.Stage == "done" && prevExists && prev.Stage != "done" {
		detail := "O item foi concluído. Etapa atual: Concluído."
		return s.enqueueNotificationLocked("done", formatNotifyMessage("done", item.Repo, item.Number, item.Title, detail, "", dashURL, "Abrir no painel"), false, now)
	}
	if cur.Merged && prevExists && !prev.Merged && prev.Stage != "staging" && prev.Stage != "done" && cur.Stage != "done" {
		proj := s.projects[item.Repo]
		detail := fmt.Sprintf("O PR #%d foi mesclado. Etapa atual: %s.", cur.PRNumber, stageText)
		if proj.DeployActor == "" {
			detail = fmt.Sprintf("O PR #%d foi mesclado e aguarda publicação (este projeto ainda não tem homologação configurada). Etapa atual: %s.", cur.PRNumber, stageText)
		}
		link, label := dashURL, "Abrir no painel"
		if prURL != "" {
			link, label = prURL, fmt.Sprintf("Abrir PR #%d", cur.PRNumber)
		}
		return s.enqueueNotificationLocked("done", formatNotifyMessage("done", item.Repo, item.Number, item.Title, detail, "", link, label), false, now)
	}

	// Priority 3: "Problema"
	if cur.Blocked && (!prevExists || !prev.Blocked || (cur.BlockedReason != "" && cur.BlockedReason != prev.BlockedReason)) {
		what, next := notifyFailureText(item, item.Run)
		if data := notifyBlockedData(item.Run); data != "" {
			what = fmt.Sprintf("%s Etapa atual: %s.\n%s", what, stageText, data)
			next = "Abra o painel para responder e continuar."
			return s.emitProblemAlertLocked(item, what, next, dashURL, now, true)
		}
		return s.emitProblemAlertLocked(item, fmt.Sprintf("%s Etapa atual: %s.", what, stageText), next, dashURL, now, false)
	}
	if item.Run != nil && item.Run.State == "failed" && item.Run.ID != prev.LastFailedRunID {
		autoCorrecting := r != nil && r.FormatCorrection != nil && r.Active == nil
		// A run the factory tries again or hands over has its own single message.
		// A part that fails is the Lead's to solve; the item is blocked when nobody can.
		if !autoCorrecting && !r.planning() && item.Run.NextStep == "" && !isHistoricalFailedRunItem(item, item.Run) {
			what, next := notifyFailureText(item, item.Run)
			return s.emitProblemAlertLocked(item, fmt.Sprintf("%s Etapa atual: %s.", what, stageText), next, dashURL, now, false)
		}
		return false
	}

	// Priority 4: plain silent move
	if prevExists && prev.Stage != "" && prev.Stage != cur.Stage {
		detail := fmt.Sprintf("%s → %s", notifyStageLabel(prev.Stage), stageText)
		return s.enqueueNotificationLocked("moved", formatNotifyMessage("moved", item.Repo, item.Number, item.Title, detail, "", dashURL, "Abrir no painel"), true, now)
	}
	return false
}

func (s *Service) emitProblemAlertLocked(item board.Item, detail, fallbackNext, dashURL string, now time.Time, hasBlockedData bool) bool {
	p := item.Problem
	if p == nil {
		raw := ""
		if item.BlockedReason != nil {
			raw = *item.BlockedReason
		} else if item.Run != nil && item.Run.Error != nil {
			raw = *item.Run.Error
		}
		fk, prov, hasProbs := "", "", false
		if item.Run != nil {
			fk = item.Run.FailureKind
			prov = item.Run.Provider
			hasProbs = len(item.Run.Problems) > 0
		}
		if raw != "" || fk != "" || hasProbs {
			p = classifyProblem(raw, fk, prov, hasProbs)
		}
	}

	k := key(item.Repo, item.Number)
	if p != nil && (p.Type == ProblemInfrastructure || p.Type == ProblemProvider) && p.CauseKey != "" {
		ns := s.ensureNotifyStateLocked()
		if g, ok := ns.ActiveCauseGroups[p.CauseKey]; ok {
			if now.Before(g.WindowEnd) {
				if !containsString(g.Items, k) {
					g.Items = append(g.Items, k)
				}
				g.LastAt = now
				ns.ActiveCauseGroups[p.CauseKey] = g
				slog.Info("problem notification grouped", "cause_key", p.CauseKey, "type", p.Type, "item", k, "group_size", len(g.Items))
				return false
			}
			// Previous window expired: flush its summary before opening a new window.
			s.emitCauseGroupSummaryLocked(g, now)
			delete(ns.ActiveCauseGroups, p.CauseKey)
		}
		ns.ActiveCauseGroups[p.CauseKey] = causeGroupState{
			Type:        p.Type,
			TypeLabel:   p.TypeLabel,
			CauseKey:    p.CauseKey,
			Actor:       p.Actor,
			OwnerAction: p.OwnerAction,
			FirstAt:     now,
			LastAt:      now,
			WindowEnd:   now.Add(notifyCauseGroupWindow),
			Items:       []string{k},
		}
	}

	fullDetail := detail
	action := fallbackNext
	if p != nil {
		header := fmt.Sprintf("Tipo: %s · Quem age: %s", p.TypeLabel, p.Actor)
		fullDetail = header + "\n" + detail
		if !hasBlockedData && p.OwnerAction != "" {
			action = p.OwnerAction
		}
	}
	return s.enqueueNotificationLocked("problem", formatNotifyMessage("problem", item.Repo, item.Number, item.Title, fullDetail, action, dashURL, "Abrir no painel"), false, now)
}

func (s *Service) emitCauseGroupSummaryLocked(g causeGroupState, now time.Time) bool {
	if len(g.Items) <= 1 {
		return false
	}
	typeLabel := g.TypeLabel
	if typeLabel == "" {
		typeLabel = problemTypeLabel(g.Type)
	}
	actor := g.Actor
	if actor == "" {
		actor = "Operador / Dono"
	}
	shown := g.Items
	extra := 0
	if len(shown) > notifyCauseGroupMaxList {
		extra = len(shown) - notifyCauseGroupMaxList
		shown = shown[:notifyCauseGroupMaxList]
	}
	listText := strings.Join(shown, ", ")
	if extra > 0 {
		listText += fmt.Sprintf(" e mais %d", extra)
	}
	detail := fmt.Sprintf("Tipo: %s · Quem age: %s\nResumo: %d tarefas pararam pela mesma causa: %s.",
		typeLabel, actor, len(g.Items), listText)
	action := g.OwnerAction
	if action == "" {
		action = "Abra o painel para revisar as tarefas afetadas."
	}
	return s.enqueueNotificationLocked("problem", formatNotifyMessage("problem", "", 0, "", detail, action, s.cfg.Origin, "Abrir painel"), false, now)
}

func (s *Service) flushExpiredCauseGroupsLocked(now time.Time) (dirty, queued bool) {
	ns := s.state.data.Notify
	if ns == nil || len(ns.ActiveCauseGroups) == 0 {
		return false, false
	}
	for ck, g := range ns.ActiveCauseGroups {
		if !now.Before(g.WindowEnd) {
			if s.emitCauseGroupSummaryLocked(g, now) {
				queued = true
			}
			delete(ns.ActiveCauseGroups, ck)
			dirty = true
		}
	}
	return dirty, queued
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

// notifyProviderKey maps a provider id to the one used for its alerts; an unknown provider gives "".
func notifyProviderKey(provider string) string {
	switch provider {
	case "anthropic", "claude-subscription-directsdk", "claude-subscription-directsdk-experimental":
		return claudeProvider
	case "openai-codex", "minimax", "zai", "kilo":
		return provider
	default:
		return ""
	}
}

func (s *Service) configuredRunProviders(x *execution) map[string]bool {
	allowed := map[string]bool{}
	if x == nil {
		return allowed
	}
	if len(x.Models) > 0 {
		for _, m := range x.Models {
			if k := notifyProviderKey(m.Provider); k != "" {
				allowed[k] = true
			}
		}
		return allowed
	}
	if policy, ok := policyForRole(x.Role); ok {
		for _, p := range policy.allowedProviders {
			if k := notifyProviderKey(p); k != "" {
				allowed[k] = true
			}
		}
	}
	return allowed
}

// recordFallbackLoginExpiredLocked inspects structured provider_switch steps from a finished run trace.
// When a known configured provider refused for login and Hermes continued on another provider, it sends
// one "Precisa de você" alert per provider until a run completes with that provider again.
// Only fixed provider labels are used; no trace text is ever included in the message.
func (s *Service) recordFallbackLoginExpiredLocked(c card, x *execution, run board.Run, runnerSteps []TraceStep) {
	if !s.notifyEnabled() || run.State != "succeeded" || len(runnerSteps) == 0 {
		return
	}
	if !s.notifyBaselineReadyLocked(c.repo) {
		return
	}
	allowed := s.configuredRunProviders(x)
	if len(allowed) == 0 {
		return
	}
	completedKey := notifyProviderKey(run.Provider)
	ns := s.ensureNotifyStateLocked()
	seen := map[string]bool{}
	dirty, queued := false, false
	now := utcNow()
	for _, step := range runnerSteps {
		if step.Kind != "provider_switch" || step.ReasonClass != "login" || step.FromProvider == "" {
			continue
		}
		fromKey := notifyProviderKey(step.FromProvider)
		if fromKey == "" || !allowed[fromKey] || fromKey == completedKey || seen[fromKey] {
			continue
		}
		seen[fromKey] = true
		if ns.ExpiredProviders[fromKey] {
			continue
		}
		label := providerLabel(fromKey)
		if label == "" {
			continue
		}
		ns.ExpiredProviders[fromKey] = true
		dirty = true
		detail := fmt.Sprintf("O login de %s expirou, mas o trabalho continuou com outro provedor. Etapa atual: %s.", label, notifyStageLabel(c.item.Stage))
		action := fmt.Sprintf("Renove o login de %s no Hermes quando puder. Não é necessário tentar novamente.", label)
		if s.enqueueNotificationLocked("needs_owner", formatNotifyMessage("needs_owner", c.repo, c.issue.Number, c.issue.Title, detail, action, s.dashboardItemURL(c.repo, c.issue.Number), "Abrir no painel"), false, now) {
			queued = true
		}
	}
	if dirty {
		if err := s.save(); err == nil && queued {
			s.signalNotify()
		}
	}
}

// recordLoginExpiredLocked sends one "Precisa de você" alert per provider until that provider succeeds again.
// It updates the item's notified snapshot so publishView does not emit a duplicate problem/blocked alert for the same run.
func (s *Service) recordLoginExpiredLocked(c card, r *record, run *board.Run, reason string, blocked bool) bool {
	if !s.notifyEnabled() || run == nil || run.FailureKind != "login" || run.Provider == "" {
		return false
	}
	if !s.notifyBaselineReadyLocked(c.repo) {
		return false
	}
	providerKey := notifyProviderKey(run.Provider)
	if providerKey == "" {
		return false
	}
	ns := s.ensureNotifyStateLocked()
	if ns.ExpiredProviders[providerKey] {
		return false
	}
	ns.ExpiredProviders[providerKey] = true
	label := providerLabel(providerKey)
	if label == "" {
		label = "o provedor"
	}
	k := key(c.repo, c.issue.Number)
	ni := ns.Items[k]
	ni.Stage = c.item.Stage
	ni.LastFailedRunID = run.ID
	ni.LastFailedRunRole = run.Role
	if blocked {
		ni.Blocked = true
		ni.BlockedReason = reason
	}
	ns.Items[k] = ni

	detail := fmt.Sprintf("O login de %s expirou. Etapa atual: %s.", label, notifyStageLabel(c.item.Stage))
	action := fmt.Sprintf("Renove o login de %s no Hermes e tente novamente.", label)
	return s.enqueueNotificationLocked("needs_owner", formatNotifyMessage("needs_owner", c.repo, c.issue.Number, c.issue.Title, detail, action, s.dashboardItemURL(c.repo, c.issue.Number), "Abrir no painel"), false, utcNow())
}

func (s *Service) recordProviderRecoveredLocked(provider string) {
	if provider == "" || s.state.data.Notify == nil {
		return
	}
	if providerKey := notifyProviderKey(provider); providerKey != "" {
		delete(s.state.data.Notify.ExpiredProviders, providerKey)
		suffix := ":" + providerKey
		now := utcNow()
		for ck, g := range s.state.data.Notify.ActiveCauseGroups {
			if strings.HasPrefix(ck, "provider:") && strings.HasSuffix(ck, suffix) {
				s.emitCauseGroupSummaryLocked(g, now)
				delete(s.state.data.Notify.ActiveCauseGroups, ck)
			}
		}
	}
}

func (s *Service) clearStalledRunLocked(runID string) {
	if runID == "" || s.state.data.Notify == nil {
		return
	}
	delete(s.state.data.Notify.StalledRuns, runID)
}

func (s *Service) dailyLimitStatus(day string) (runsReached, tokensReached bool) {
	var carry int64
	for _, item := range s.state.data.Items {
		for _, current := range item.units() {
			if current.Active != nil && len(current.Runs) > 0 {
				last := current.Runs[len(current.Runs)-1]
				if last.StartedAt.Format(time.DateOnly) != day {
					carry += s.reserveOf(current.Active)
				}
			}
		}
	}
	b := s.state.data.Days[day]
	return !s.agentMode() && b.Runs >= s.cfg.DailyRuns, b.Tokens+carry > s.cfg.DailyTokens-s.cfg.RunTokenReserve
}

func (s *Service) recordDailyLimitLocked() bool {
	if !s.notifyEnabled() {
		return false
	}
	now := utcNow()
	day := now.Format(time.DateOnly)
	runsReached, tokensReached := s.dailyLimitStatus(day)
	if !runsReached && !tokensReached {
		return false
	}
	ns := s.ensureNotifyStateLocked()
	if ns.DailyLimitDay == day {
		return false
	}
	ns.DailyLimitDay = day
	detail := "O limite diário de execuções foi atingido."
	switch {
	case runsReached && tokensReached:
		detail = "Os limites diários de execuções e de tokens foram atingidos."
	case tokensReached:
		detail = "O limite diário de tokens foi atingido."
	}
	action := "Novas execuções ficam pausadas até 00:00 UTC. Ajuste os limites na configuração apenas se necessário."
	return s.enqueueNotificationLocked("problem", formatNotifyMessage("problem", "", 0, "", detail, action, s.cfg.Origin, "Abrir painel"), false, now)
}

func (s *Service) latestLocalTraceStepTime(runID string) time.Time {
	s.state.traceMu.Lock()
	st := s.readStoredTrace(runID)
	s.state.traceMu.Unlock()
	if st == nil {
		return time.Time{}
	}
	return latestStepTime(st.LocalSteps)
}

func latestStepTime(steps []TraceStep) time.Time {
	var latest time.Time
	for _, step := range steps {
		t, err := time.Parse(time.RFC3339Nano, step.At)
		if err != nil {
			t, err = time.Parse(time.RFC3339, step.At)
			if err != nil {
				continue
			}
		}
		if t.After(latest) {
			latest = t
		}
	}
	return latest
}

// checkStalledRuns alerts once per active run that has no new trace step for notifyStallThreshold.
// It queries the runner trace without holding s.mu and only after local state looks stale.
func (s *Service) checkStalledRuns(ctx context.Context) {
	if !s.notifyEnabled() {
		return
	}
	type candidate struct {
		k         string
		repo      string
		number    int
		runID     string
		role      string
		startedAt time.Time
	}
	now := utcNow()
	var candidates []candidate
	s.mu.Lock()
	ns := s.state.data.Notify
	for k, item := range s.state.data.Items {
		repo, num := splitKey(k)
		if item == nil || ns == nil || !ns.BaselineRepos[repo] {
			continue
		}
		for _, r := range item.units() {
			if r.Active == nil || r.Active.Phase != "running" || len(r.Runs) == 0 || ns.StalledRuns[r.Active.ID] {
				continue
			}
			lastRun := r.Runs[len(r.Runs)-1]
			if now.Sub(lastRun.StartedAt) < notifyStallThreshold {
				continue
			}
			candidates = append(candidates, candidate{
				k:         k,
				repo:      repo,
				number:    num,
				runID:     r.Active.ID,
				role:      r.Active.Role,
				startedAt: lastRun.StartedAt,
			})
		}
	}
	s.mu.Unlock()

	for _, cand := range candidates {
		if ctx.Err() != nil {
			return
		}
		latest := cand.startedAt
		if local := s.latestLocalTraceStepTime(cand.runID); local.After(latest) {
			latest = local
		}
		if now.Sub(latest) < notifyStallThreshold {
			continue
		}
		payload, err := s.runnerFor(cand.runID).trace(ctx, cand.runID)
		if err != nil {
			// Runner trace is unreadable (e.g. Hermes restarting or down): progress is unknown, retry next tick.
			continue
		}
		if rt := latestStepTime(payload.Steps); rt.After(latest) {
			latest = rt
		}
		if now.Sub(latest) < notifyStallThreshold {
			continue
		}
		s.mu.Lock()
		r := s.state.data.Items[cand.k]
		var unit *record
		if r != nil {
			if n := slices.IndexFunc(r.units(), func(u *record) bool { return u.Active != nil && u.Active.ID == cand.runID }); n >= 0 {
				unit = r.units()[n]
			}
		}
		if unit == nil || unit.Active.Phase != "running" {
			s.mu.Unlock()
			continue
		}
		ns := s.ensureNotifyStateLocked()
		if ns.StalledRuns[cand.runID] {
			s.mu.Unlock()
			continue
		}
		title := ""
		stage := ""
		if r.LastItem != nil {
			title = r.LastItem.Title
			stage = r.LastItem.Stage
		}
		ns.StalledRuns[cand.runID] = true
		detail := fmt.Sprintf("A execução do %s não registra progresso há mais de 20 minutos. Etapa atual: %s.", notifyRoleLabel(cand.role), notifyStageLabel(stage))
		action := `Abra "Ver detalhes técnicos" no painel ou pare a execução se ela estiver travada.`
		queued := s.enqueueNotificationLocked("problem", formatNotifyMessage("problem", cand.repo, cand.number, title, detail, action, s.dashboardItemURL(cand.repo, cand.number), "Abrir no painel"), false, now)
		err = s.save()
		s.mu.Unlock()
		if err == nil && queued {
			s.signalNotify()
		}
	}
}

func notifyBackoff(attempts int) time.Duration {
	if attempts <= 0 {
		return notifyBackoffs[0]
	}
	idx := attempts - 1
	if idx >= len(notifyBackoffs) {
		idx = len(notifyBackoffs) - 1
	}
	return notifyBackoffs[idx]
}

func (s *Service) sendNotificationHTTP(ctx context.Context, msg queuedMessage) notifyDeliveryResult {
	body, err := json.Marshal(map[string]any{
		"text":   msg.Text,
		"silent": msg.Silent,
	})
	if err != nil {
		return notifyDeliveryResult{permanent: true, errClass: "bad_request"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.NotifyURL, bytes.NewReader(body))
	if err != nil {
		return notifyDeliveryResult{permanent: true, errClass: "bad_request"}
	}
	req.Header.Set("Authorization", "Bearer "+s.cfg.NotifyKey)
	req.Header.Set("Content-Type", "application/json")
	client := s.notifyClient
	if client == nil {
		client = &http.Client{
			Timeout:       notifyRequestTimeout,
			Transport:     notifyTransport,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return notifyDeliveryResult{errClass: "unavailable"}
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, notifyMaxRespBytes))
	var out struct {
		OK         bool   `json:"ok"`
		Error      string `json:"error"`
		RetryAfter int    `json:"retry_after"`
	}
	_ = json.Unmarshal(raw, &out)

	if resp.StatusCode == http.StatusOK && out.OK {
		return notifyDeliveryResult{ok: true}
	}
	switch resp.StatusCode {
	case http.StatusTooManyRequests:
		var ra time.Duration
		if out.RetryAfter > 0 {
			ra = time.Duration(min(out.RetryAfter, 86400)) * time.Second
		}
		return notifyDeliveryResult{errClass: "rate_limited", retryAfter: ra}
	case http.StatusUnauthorized:
		return notifyDeliveryResult{permanent: true, errClass: "auth_failed"}
	case http.StatusForbidden:
		return notifyDeliveryResult{permanent: true, errClass: "forbidden"}
	case http.StatusBadRequest:
		return notifyDeliveryResult{errClass: "bad_request"}
	default:
		return notifyDeliveryResult{errClass: "unavailable"}
	}
}

func (s *Service) runNotifier(ctx context.Context) {
	if !s.notifyEnabled() {
		return
	}
	var pauseUntil time.Time
	var pausedClass string

	for {
		if ctx.Err() != nil {
			return
		}
		now := utcNow()
		var (
			msg       queuedMessage
			haveMsg   bool
			waitUntil time.Time
			dirty     bool
		)
		s.mu.Lock()
		if s.fatal != nil {
			s.mu.Unlock()
			return
		}
		ns := s.state.data.Notify
		if ns != nil && len(ns.Queue) > 0 {
			// Drop messages older than 24 hours before attempting delivery.
			kept := ns.Queue[:0]
			for _, q := range ns.Queue {
				if now.Sub(q.CreatedAt) > notifyMaxAge {
					slog.Warn("notification dropped", "reason", "expired", "id", q.ID, "kind", q.Kind, "attempts", q.Attempts)
					dirty = true
					continue
				}
				kept = append(kept, q)
			}
			ns.Queue = kept
			if dirty {
				_ = s.save()
			}
			if len(ns.Queue) > 0 {
				head := ns.Queue[0]
				readyAt := head.NextTryAt
				if pauseUntil.After(readyAt) {
					readyAt = pauseUntil
				}
				if readyAt.After(now) {
					waitUntil = readyAt
				} else {
					msg = head
					haveMsg = true
				}
			}
		}
		s.mu.Unlock()

		if !haveMsg {
			if waitUntil.IsZero() {
				select {
				case <-ctx.Done():
					return
				case <-s.notifyWake:
				}
			} else {
				wait := time.Until(waitUntil)
				if wait < 0 {
					wait = 0
				}
				timer := time.NewTimer(wait)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-s.notifyWake:
					timer.Stop()
				case <-timer.C:
				}
			}
			continue
		}

		// Never hold s.mu or s.viewMu during the outbound HTTP call.
		res := s.sendNotificationHTTP(ctx, msg)
		if ctx.Err() != nil {
			return
		}
		now = utcNow()

		s.mu.Lock()
		if s.fatal != nil {
			s.mu.Unlock()
			return
		}
		ns = s.ensureNotifyStateLocked()
		idx := -1
		for i := range ns.Queue {
			if ns.Queue[i].ID == msg.ID {
				idx = i
				break
			}
		}
		switch {
		case res.ok:
			if idx >= 0 {
				ns.Queue = append(ns.Queue[:idx], ns.Queue[idx+1:]...)
				_ = s.save()
			}
			pauseUntil, pausedClass = time.Time{}, ""
			s.setNotifyStatusLocked("on", "")
		case res.permanent:
			pauseUntil = now.Add(notifyPauseInterval)
			if pausedClass != res.errClass {
				pausedClass = res.errClass
				slog.Error("telegram notifications paused after permanent refusal", "error_class", res.errClass, "retry_in", notifyPauseInterval.String())
			}
			if idx >= 0 {
				ns.Queue[idx].Attempts++
				ns.Queue[idx].NextTryAt = pauseUntil
				_ = s.save()
			}
			s.setNotifyStatusLocked("failing", res.errClass)
		case res.errClass == "bad_request":
			if idx >= 0 {
				ns.Queue[idx].Attempts++
				ns.Queue[idx].BadRequests++
				if ns.Queue[idx].BadRequests >= notifyMaxBadRequestAttempts {
					dropped := ns.Queue[idx]
					ns.Queue = append(ns.Queue[:idx], ns.Queue[idx+1:]...)
					slog.Warn("notification dropped", "reason", "bad_request_limit", "id", dropped.ID, "kind", dropped.Kind, "attempts", dropped.Attempts, "error_class", res.errClass)
				} else {
					ns.Queue[idx].NextTryAt = now.Add(notifyBadRequestDelay)
					slog.Warn("notification retry scheduled", "id", msg.ID, "kind", msg.Kind, "attempts", ns.Queue[idx].Attempts, "error_class", res.errClass, "retry_in", notifyBadRequestDelay.String())
				}
				_ = s.save()
			}
			s.setNotifyStatusLocked("failing", res.errClass)
		default:
			if idx >= 0 {
				ns.Queue[idx].Attempts++
				if ns.Queue[idx].Attempts >= notifyMaxAttempts {
					dropped := ns.Queue[idx]
					ns.Queue = append(ns.Queue[:idx], ns.Queue[idx+1:]...)
					slog.Warn("notification dropped", "reason", "max_attempts", "id", dropped.ID, "kind", dropped.Kind, "attempts", dropped.Attempts, "error_class", res.errClass)
				} else {
					delay := res.retryAfter
					if delay <= 0 {
						delay = notifyBackoff(ns.Queue[idx].Attempts)
					}
					ns.Queue[idx].NextTryAt = now.Add(delay)
					slog.Warn("notification retry scheduled", "id", msg.ID, "kind", msg.Kind, "attempts", ns.Queue[idx].Attempts, "error_class", res.errClass, "retry_in", delay.String())
				}
				_ = s.save()
			}
			s.setNotifyStatusLocked("failing", res.errClass)
		}
		s.mu.Unlock()
	}
}
