package credgateway

import (
	"bytes"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/daviholandas/riseon.aitown/internal/tgview"
)

const (
	// notifyMaxBodyBytes bounds the caller JSON body ({text, silent, rich, rows}). It holds both forms at their
	// longest in UTF-8.
	notifyMaxBodyBytes = 160 << 10
	// notifyMaxTextRunes matches the Telegram Bot API sendMessage text limit.
	notifyMaxTextRunes = 4096
	// notifyMaxRichRunes matches the limit of a Telegram rich message.
	notifyMaxRichRunes = 32768
	// notifyMaxResponseBytes bounds how much of Telegram's response is read.
	notifyMaxResponseBytes = 64 << 10
	// notifyTimeout bounds the outbound Telegram calls of one notification.
	notifyTimeout = 15 * time.Second
)

var telegramChatIDRE = regexp.MustCompile(`^-?[0-9]{1,20}$`)

func validTelegramChatID(id string) bool {
	return telegramChatIDRE.MatchString(id) && id != "0" && id != "-0"
}

type notifyRequest struct {
	Text   string      `json:"text"`
	Silent bool        `json:"silent"`
	Rich   string      `json:"rich"`
	Rows   tgview.Rows `json:"rows"`
}

// telegramResult is what the gateway reads of an answer of the Bot API. The rest is never kept.
type telegramResult struct {
	status     int
	ok         bool
	errorCode  int
	retryAfter int
}

// code is the error_code of the answer, or its HTTP status when there is none.
func (t telegramResult) code() int {
	if t.errorCode > 0 {
		return t.errorCode
	}
	return t.status
}

// refusedForm tells if Telegram may accept the same message written another way.
func (t telegramResult) refusedForm() bool {
	refused := func(c int) bool { return c == http.StatusBadRequest || c == http.StatusNotFound }
	return !t.ok && (refused(t.status) || refused(t.errorCode))
}

func (g *Gateway) notifyClient() *http.Client {
	tlsCfg := g.tlsConfig
	if tlsCfg == nil {
		tlsCfg = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	return &http.Client{
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
				return g.dialChecked(ctx, addr, false)
			},
			TLSClientConfig:       tlsCfg.Clone(),
			ResponseHeaderTimeout: notifyTimeout,
			TLSHandshakeTimeout:   g.dialTO,
			IdleConnTimeout:       90 * time.Second,
		},
		Timeout: notifyTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (g *Gateway) handleTelegramNotify(w http.ResponseWriter, r *http.Request, start time.Time, route *Route, rest string) {
	if r.URL.RawQuery != "" {
		g.reject(w, r, start, route.Name, http.StatusBadRequest, "query parameters are not allowed on this route")
		return
	}
	if ce := r.Header.Get("Content-Encoding"); ce != "" && !strings.EqualFold(ce, "identity") {
		g.reject(w, r, start, route.Name, http.StatusBadRequest, "encoded request bodies are not allowed on this route")
		return
	}
	auth := r.Header.Get("Authorization")
	const bearerPrefix = "Bearer "
	if len(auth) <= len(bearerPrefix) || !strings.HasPrefix(auth, bearerPrefix) {
		g.reject(w, r, start, route.Name, http.StatusUnauthorized, "missing caller bearer key")
		return
	}
	provided := auth[len(bearerPrefix):]
	if subtle.ConstantTimeCompare([]byte(provided), []byte(route.callerKey)) != 1 {
		g.reject(w, r, start, route.Name, http.StatusUnauthorized, "invalid caller bearer key")
		return
	}

	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, notifyMaxBodyBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			g.reject(w, r, start, route.Name, http.StatusRequestEntityTooLarge, "request body too large")
		} else {
			g.reject(w, r, start, route.Name, http.StatusBadRequest, "unreadable request body")
		}
		return
	}
	var req notifyRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if !utf8.Valid(raw) || dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
		g.reject(w, r, start, route.Name, http.StatusBadRequest, "invalid notification body")
		return
	}
	if strings.TrimSpace(req.Text) == "" || utf8.RuneCountInString(req.Text) > notifyMaxTextRunes {
		g.reject(w, r, start, route.Name, http.StatusBadRequest, "invalid notification text")
		return
	}
	if req.Rich != "" && (strings.TrimSpace(req.Rich) == "" || utf8.RuneCountInString(req.Rich) > notifyMaxRichRunes) {
		g.reject(w, r, start, route.Name, http.StatusBadRequest, "invalid notification rich text")
		return
	}
	// A notification stays in the chat for a long time: it only opens pages and screens, never changes anything.
	if req.Rows.Validate() != nil || !req.Rows.ReadOnly() {
		g.reject(w, r, start, route.Name, http.StatusBadRequest, "invalid notification buttons")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), notifyTimeout)
	defer cancel()
	resp, err := g.sendNotification(ctx, route, req)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "upstream_error"})
		g.audit(route.Name, r.Method, rest, http.StatusBadGateway, start, "upstream request failed")
		return
	}

	if resp.status == http.StatusOK && resp.ok {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		g.audit(route.Name, r.Method, rest, http.StatusOK, start, "sent")
		return
	}

	status, errClass := http.StatusBadGateway, "upstream_error"
	payload := map[string]any{"ok": false}
	switch resp.code() {
	case http.StatusTooManyRequests:
		status, errClass = http.StatusTooManyRequests, "rate_limited"
		if resp.retryAfter > 0 {
			payload["retry_after"] = min(resp.retryAfter, 86400)
		}
	case http.StatusUnauthorized:
		status, errClass = http.StatusUnauthorized, "auth_failed"
	case http.StatusForbidden:
		status, errClass = http.StatusForbidden, "forbidden"
	case http.StatusBadRequest:
		status, errClass = http.StatusBadRequest, "bad_request"
	}
	payload["error"] = errClass
	writeJSON(w, status, payload)
	g.audit(route.Name, r.Method, rest, status, start, fmt.Sprintf("upstream %s", errClass))
}

// sendNotification tries the rich form and, when Telegram does not take it, sends the plain one: an alert is never
// lost because of its look.
func (g *Gateway) sendNotification(ctx context.Context, route *Route, req notifyRequest) (telegramResult, error) {
	message := func(fields map[string]any) map[string]any {
		fields["chat_id"] = route.chatID
		fields["disable_notification"] = req.Silent
		if markup := req.Rows.Markup(); markup != nil {
			fields["reply_markup"] = markup
		}
		return fields
	}
	if req.Rich != "" {
		resp, err := g.telegramCall(ctx, route, "sendRichMessage", message(map[string]any{
			"rich_message": map[string]any{"html": req.Rich, "skip_entity_detection": true},
		}))
		if err != nil || !resp.refusedForm() {
			return resp, err
		}
	}
	return g.telegramCall(ctx, route, "sendMessage", message(map[string]any{
		"text":                 req.Text,
		"parse_mode":           "HTML",
		"link_preview_options": map[string]bool{"is_disabled": true},
	}))
}

func (g *Gateway) telegramCall(ctx context.Context, route *Route, method string, payload map[string]any) (telegramResult, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return telegramResult{}, err
	}
	endpoint := route.upstreamURL.String() + "/bot" + route.secret + "/" + method
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return telegramResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Encoding", "identity")

	resp, err := g.notifyHTTP.Do(req)
	if err != nil {
		return telegramResult{}, err
	}
	defer resp.Body.Close()

	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, notifyMaxResponseBytes))
	var answer struct {
		OK         bool `json:"ok"`
		ErrorCode  int  `json:"error_code"`
		Parameters struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	out := telegramResult{status: resp.StatusCode}
	if readErr == nil && json.Unmarshal(raw, &answer) == nil {
		out.ok, out.errorCode, out.retryAfter = answer.OK, answer.ErrorCode, answer.Parameters.RetryAfter
	}
	return out, nil
}
