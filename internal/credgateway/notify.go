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
)

const (
	// notifyMaxBodyBytes bounds the caller JSON body ({text, silent}).
	notifyMaxBodyBytes = 16 << 10
	// notifyMaxTextRunes matches the Telegram Bot API sendMessage text limit.
	notifyMaxTextRunes = 4096
	// notifyMaxResponseBytes bounds how much of Telegram's response is read.
	notifyMaxResponseBytes = 64 << 10
	// notifyTimeout bounds each outbound Telegram sendMessage call.
	notifyTimeout = 15 * time.Second
)

var telegramChatIDRE = regexp.MustCompile(`^-?[0-9]{1,20}$`)

func validTelegramChatID(id string) bool {
	return telegramChatIDRE.MatchString(id) && id != "0" && id != "-0"
}

type notifyRequest struct {
	Text   string `json:"text"`
	Silent bool   `json:"silent"`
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
	if err := dec.Decode(&req); err != nil || dec.Decode(new(any)) != io.EOF {
		g.reject(w, r, start, route.Name, http.StatusBadRequest, "invalid notification body")
		return
	}
	if strings.TrimSpace(req.Text) == "" || !utf8.ValidString(req.Text) || utf8.RuneCountInString(req.Text) > notifyMaxTextRunes {
		g.reject(w, r, start, route.Name, http.StatusBadRequest, "invalid notification text")
		return
	}

	tgBody, err := json.Marshal(map[string]any{
		"chat_id":              route.chatID,
		"text":                 req.Text,
		"parse_mode":           "HTML",
		"disable_notification": req.Silent,
		"link_preview_options": map[string]bool{"is_disabled": true},
	})
	if err != nil {
		g.reject(w, r, start, route.Name, http.StatusInternalServerError, "encode failed")
		return
	}

	endpoint := route.upstreamURL.String() + "/bot" + route.secret + "/sendMessage"
	outReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, endpoint, bytes.NewReader(tgBody))
	if err != nil {
		g.reject(w, r, start, route.Name, http.StatusBadGateway, "upstream unavailable")
		return
	}
	outReq.Header.Set("Content-Type", "application/json")
	outReq.Header.Set("Accept-Encoding", "identity")

	resp, err := g.notifyHTTP.Do(outReq)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "upstream_error"})
		g.audit(route.Name, r.Method, rest, http.StatusBadGateway, start, "upstream request failed")
		return
	}
	defer resp.Body.Close()

	respRaw, readErr := io.ReadAll(io.LimitReader(resp.Body, notifyMaxResponseBytes))
	var tgResp struct {
		OK         bool `json:"ok"`
		ErrorCode  int  `json:"error_code"`
		Parameters struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	parsed := readErr == nil && json.Unmarshal(respRaw, &tgResp) == nil

	if resp.StatusCode == http.StatusOK && parsed && tgResp.OK {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		g.audit(route.Name, r.Method, rest, http.StatusOK, start, "sent")
		return
	}

	code := resp.StatusCode
	if parsed && tgResp.ErrorCode > 0 {
		code = tgResp.ErrorCode
	}
	status, errClass := http.StatusBadGateway, "upstream_error"
	payload := map[string]any{"ok": false}
	switch code {
	case http.StatusTooManyRequests:
		status, errClass = http.StatusTooManyRequests, "rate_limited"
		if parsed && tgResp.Parameters.RetryAfter > 0 {
			ra := tgResp.Parameters.RetryAfter
			if ra > 86400 {
				ra = 86400
			}
			payload["retry_after"] = ra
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
