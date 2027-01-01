package credgateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	testNotifyToken  = "123456789:TEST_BOT_TOKEN_SECRET_VALUE"
	testNotifyChatID = "-100987654321"
)

var testNotifyKey = strings.Repeat("test-key", 4)

func newNotifyTestGateway(t *testing.T, handler http.Handler, env map[string]string) (*Gateway, *bytes.Buffer, *atomic.Int32) {
	t.Helper()
	var upstreamHits atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(upstream.Close)

	cfg := &Config{
		MaxRequestBodyMB:             1,
		MaxConcurrent:                8,
		DialTimeoutSeconds:           5,
		ResponseHeaderTimeoutSeconds: 5,
		Routes: []Route{{
			Name:          "notify",
			Upstream:      "https://example.com",
			CredentialEnv: "TELEGRAM_BOT_TOKEN",
			CallerKeyEnv:  "NOTIFY_CALLER_KEY",
			ChatIDEnv:     "TELEGRAM_CHAT_ID",
			Inject:        InjectTelegramNotify,
			Methods:       []string{http.MethodPost},
			Paths:         []string{"/send"},
		}},
	}
	if err := cfg.Resolve(func(k string) string { return env[k] }); err != nil {
		t.Fatalf("resolve notify config: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(upstream.Certificate())
	gw, err := New(cfg, &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatalf("new gateway: %v", err)
	}
	gw.LookupNetIP = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("198.51.100.10")}, nil
	}
	gw.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
	}
	var audit bytes.Buffer
	gw.Audit = &audit
	return gw, &audit, &upstreamHits
}

func defaultNotifyEnv() map[string]string {
	return map[string]string{
		"TELEGRAM_BOT_TOKEN": testNotifyToken,
		"NOTIFY_CALLER_KEY":  testNotifyKey,
		"TELEGRAM_CHAT_ID":   testNotifyChatID,
	}
}

func TestShippedNotifyRoutesFileValidates(t *testing.T) {
	path := filepath.Join("..", "..", "nodes", "bright", "credential-gateway", "notify-routes.yaml")
	cfg, err := LoadConfig(path, func(string) string { return "" })
	if err != nil {
		t.Fatalf("load notify-routes.yaml: %v", err)
	}
	if len(cfg.Routes) != 1 || cfg.Routes[0].Name != "notify" || cfg.Routes[0].Inject != InjectTelegramNotify {
		t.Fatalf("unexpected notify routes: %+v", cfg.Routes)
	}
	if cfg.Routes[0].Enabled() {
		t.Fatal("route must be disabled when env vars are unset")
	}
}

func TestNotifyConfigValidation(t *testing.T) {
	base := func() Route {
		return Route{
			Name:          "notify",
			Upstream:      "https://api.telegram.org",
			CredentialEnv: "TELEGRAM_BOT_TOKEN",
			CallerKeyEnv:  "NOTIFY_CALLER_KEY",
			ChatIDEnv:     "TELEGRAM_CHAT_ID",
			Inject:        InjectTelegramNotify,
			Methods:       []string{http.MethodPost},
			Paths:         []string{"/send"},
		}
	}
	bad := []struct {
		name string
		mut  func(*Route)
		env  map[string]string
	}{
		{"missing caller key env", func(r *Route) { r.CallerKeyEnv = "" }, nil},
		{"missing chat id env", func(r *Route) { r.ChatIDEnv = "" }, nil},
		{"two paths", func(r *Route) { r.Paths = []string{"/send", "/other"} }, nil},
		{"get method", func(r *Route) { r.Methods = []string{http.MethodGet} }, nil},
		{"direct oauth", func(r *Route) { r.DirectOAuth = true }, nil},
		{"tailnet", func(r *Route) { r.Tailnet = true }, nil},
		{"header inject", func(r *Route) { r.Header = "X-Test" }, nil},
		{"query params", func(r *Route) { r.QueryParams = []string{"a"} }, nil},
		{"host alias", func(r *Route) { r.Hosts = []string{"alias"} }, nil},
		{"zero chat id", func(*Route) {}, map[string]string{"TELEGRAM_BOT_TOKEN": testNotifyToken, "NOTIFY_CALLER_KEY": testNotifyKey, "TELEGRAM_CHAT_ID": "0"}},
		{"alpha chat id", func(*Route) {}, map[string]string{"TELEGRAM_BOT_TOKEN": testNotifyToken, "NOTIFY_CALLER_KEY": testNotifyKey, "TELEGRAM_CHAT_ID": "@mychannel"}},
		{"short caller key", func(*Route) {}, map[string]string{"TELEGRAM_BOT_TOKEN": testNotifyToken, "NOTIFY_CALLER_KEY": "short", "TELEGRAM_CHAT_ID": testNotifyChatID}},
		{"caller key below 32 chars", func(*Route) {}, map[string]string{"TELEGRAM_BOT_TOKEN": testNotifyToken, "NOTIFY_CALLER_KEY": strings.Repeat("k", MinNotifyCallerKeyLength-1), "TELEGRAM_CHAT_ID": testNotifyChatID}},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			r := base()
			tc.mut(&r)
			cfg := &Config{Routes: []Route{r}}
			if err := cfg.Resolve(func(k string) string { return tc.env[k] }); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestNotifyDisabledWhenAnySecretMissing(t *testing.T) {
	for _, missing := range []string{"TELEGRAM_BOT_TOKEN", "NOTIFY_CALLER_KEY", "TELEGRAM_CHAT_ID"} {
		t.Run("missing_"+missing, func(t *testing.T) {
			env := defaultNotifyEnv()
			delete(env, missing)
			gw, _, hits := newNotifyTestGateway(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			}), env)
			rec := serve(gw, http.MethodPost, "/notify/send", strings.NewReader(`{"text":"hi","silent":false}`), map[string]string{
				"Authorization": "Bearer " + testNotifyKey,
				"Content-Type":  "application/json",
			})
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want 503", rec.Code)
			}
			if hits.Load() != 0 {
				t.Fatalf("upstream called %d times", hits.Load())
			}
		})
	}
}

func TestNotifySuccessBuildsSendMessage(t *testing.T) {
	var gotPath string
	var gotMethod string
	var gotBody map[string]any
	gw, audit, _ := newNotifyTestGateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotMethod = r.Method
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":42,"chat":{"id":-100987654321},"token":"` + testNotifyToken + `"}}`))
	}), defaultNotifyEnv())

	rec := serve(gw, http.MethodPost, "/notify/send", strings.NewReader(`{"text":"<b>Oi</b>","silent":true}`), map[string]string{
		"Authorization": "Bearer " + testNotifyKey,
		"Content-Type":  "application/json",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if gotMethod != http.MethodPost || gotPath != "/bot"+testNotifyToken+"/sendMessage" {
		t.Fatalf("upstream = %s %s", gotMethod, gotPath)
	}
	if gotBody["chat_id"] != testNotifyChatID || gotBody["text"] != "<b>Oi</b>" ||
		gotBody["parse_mode"] != "HTML" || gotBody["disable_notification"] != true {
		t.Fatalf("unexpected telegram payload: %+v", gotBody)
	}
	preview, _ := gotBody["link_preview_options"].(map[string]any)
	if preview["is_disabled"] != true {
		t.Fatalf("link preview not disabled: %+v", gotBody)
	}
	resp := rec.Body.String()
	for _, secret := range []string{testNotifyToken, testNotifyKey, testNotifyChatID, "message_id"} {
		if strings.Contains(resp, secret) || strings.Contains(audit.String(), secret) {
			t.Fatalf("secret or upstream detail %q leaked (resp=%q audit=%q)", secret, resp, audit.String())
		}
	}
}

func TestNotifyRefusals(t *testing.T) {
	gw, _, hits := newNotifyTestGateway(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), defaultNotifyEnv())

	authHeader := map[string]string{"Authorization": "Bearer " + testNotifyKey, "Content-Type": "application/json"}
	cases := []struct {
		name    string
		method  string
		path    string
		body    string
		headers map[string]string
		want    int
	}{
		{"no key", http.MethodPost, "/notify/send", `{"text":"ok"}`, map[string]string{"Content-Type": "application/json"}, http.StatusUnauthorized},
		{"wrong key", http.MethodPost, "/notify/send", `{"text":"ok"}`, map[string]string{"Authorization": "Bearer wrong-key-value", "Content-Type": "application/json"}, http.StatusUnauthorized},
		{"extra chat_id field", http.MethodPost, "/notify/send", `{"text":"ok","chat_id":"999"}`, authHeader, http.StatusBadRequest},
		{"extra method field", http.MethodPost, "/notify/send", `{"text":"ok","method":"getUpdates"}`, authHeader, http.StatusBadRequest},
		{"empty text", http.MethodPost, "/notify/send", `{"text":"   "}`, authHeader, http.StatusBadRequest},
		{"oversize text", http.MethodPost, "/notify/send", `{"text":"` + strings.Repeat("a", notifyMaxTextRunes+1) + `"}`, authHeader, http.StatusBadRequest},
		{"oversize body", http.MethodPost, "/notify/send", `{"text":"` + strings.Repeat("a", notifyMaxBodyBytes+10) + `"}`, authHeader, http.StatusRequestEntityTooLarge},
		{"trailing json", http.MethodPost, "/notify/send", `{"text":"ok"}{}`, authHeader, http.StatusBadRequest},
		{"query string", http.MethodPost, "/notify/send?chat_id=999", `{"text":"ok"}`, authHeader, http.StatusBadRequest},
		{"encoded body", http.MethodPost, "/notify/send", `{"text":"ok"}`, map[string]string{"Authorization": "Bearer " + testNotifyKey, "Content-Encoding": "gzip"}, http.StatusBadRequest},
		{"other path getUpdates", http.MethodPost, "/notify/getUpdates", `{"text":"ok"}`, authHeader, http.StatusNotFound},
		{"raw bot path", http.MethodPost, "/notify/bot123/sendMessage", `{"text":"ok"}`, authHeader, http.StatusNotFound},
		{"get method", http.MethodGet, "/notify/send", "", authHeader, http.StatusMethodNotAllowed},
		{"put method", http.MethodPut, "/notify/send", `{"text":"ok"}`, authHeader, http.StatusMethodNotAllowed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var reader io.Reader
			if tc.body != "" {
				reader = strings.NewReader(tc.body)
			}
			rec := serve(gw, tc.method, tc.path, reader, tc.headers)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (body=%s)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("refused requests hit upstream %d times", hits.Load())
	}
}

func TestNotifyUpstreamPathAndGithubAppClientSideEffectFree(t *testing.T) {
	gw, _, _ := newNotifyTestGateway(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), defaultNotifyEnv())

	p, err := gw.routes["notify"].upstreamPath("/send")
	if err != nil || p != "" {
		t.Fatalf("upstreamPath(/send) = (%q, %v), want (\"\", nil)", p, err)
	}
	if _, err := gw.routes["notify"].upstreamPath("/other"); err == nil {
		t.Fatal("expected error for disallowed path")
	}

	origTLS := gw.tlsConfig
	origClient := gw.notifyHTTP
	_ = gw.githubAppClient(&tls.Config{MinVersion: tls.VersionTLS13})
	if gw.tlsConfig != origTLS || gw.notifyHTTP != origClient {
		t.Fatal("githubAppClient mutated gateway TLS config or notify HTTP client")
	}
}

func TestNotifyUpstreamErrorsHideDetails(t *testing.T) {
	cases := []struct {
		name       string
		tgStatus   int
		tgBody     string
		wantStatus int
		wantError  string
		wantRetry  int
	}{
		{"429", 429, `{"ok":false,"error_code":429,"description":"Too Many Requests ` + testNotifyToken + `","parameters":{"retry_after":37}}`, 429, "rate_limited", 37},
		{"401", 401, `{"ok":false,"error_code":401,"description":"Unauthorized ` + testNotifyChatID + `"}`, 401, "auth_failed", 0},
		{"403", 403, `{"ok":false,"error_code":403,"description":"Forbidden by user ` + testNotifyChatID + `"}`, 403, "forbidden", 0},
		{"400", 400, `{"ok":false,"error_code":400,"description":"Bad Request: chat not found ` + testNotifyChatID + `"}`, 400, "bad_request", 0},
		{"500", 500, `{"ok":false,"error_code":500,"description":"boom ` + testNotifyToken + `"}`, 502, "upstream_error", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gw, audit, _ := newNotifyTestGateway(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.tgStatus)
				_, _ = w.Write([]byte(tc.tgBody))
			}), defaultNotifyEnv())
			rec := serve(gw, http.MethodPost, "/notify/send", strings.NewReader(`{"text":"alert"}`), map[string]string{
				"Authorization": "Bearer " + testNotifyKey,
				"Content-Type":  "application/json",
			})
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body=%s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			var out struct {
				OK         bool   `json:"ok"`
				Error      string `json:"error"`
				RetryAfter int    `json:"retry_after"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if out.OK || out.Error != tc.wantError || out.RetryAfter != tc.wantRetry {
				t.Fatalf("unexpected response: %+v", out)
			}
			raw := rec.Body.String() + audit.String()
			for _, forbidden := range []string{testNotifyToken, testNotifyKey, testNotifyChatID, "chat not found", "Too Many Requests", "boom"} {
				if strings.Contains(raw, forbidden) {
					t.Fatalf("leaked %q in %q", forbidden, raw)
				}
			}
		})
	}
}

const testRichBody = `{"text":"<b>Oi</b>","silent":true,"rich":"<h3>Oi</h3>","rows":[[{"label":"Abrir","url":"https://example.com/x","style":"primary"}],[{"label":"Ver tarefa","view":"open-item:0123456789"}]]}`

type telegramSent struct {
	method string
	body   map[string]any
}

// serveRich answers the rich method with status and body, and sendMessage with the second pair.
func serveRich(t *testing.T, body string, rich, plain func() (int, string)) (int, string, []telegramSent) {
	t.Helper()
	var sent []telegramSent
	gw, audit, _ := newNotifyTestGateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := telegramSent{method: strings.TrimPrefix(r.URL.Path, "/bot"+testNotifyToken+"/")}
		_ = json.NewDecoder(r.Body).Decode(&s.body)
		sent = append(sent, s)
		answer := plain
		if s.method == "sendRichMessage" {
			answer = rich
		}
		status, out := answer()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(out))
	}), defaultNotifyEnv())
	rec := serve(gw, http.MethodPost, "/notify/send", strings.NewReader(body), map[string]string{
		"Authorization": "Bearer " + testNotifyKey,
		"Content-Type":  "application/json",
	})
	for _, content := range []string{"Oi", "Abrir", "example.com/x", testNotifyToken} {
		if strings.Contains(audit.String(), content) {
			t.Fatalf("content %q in the audit: %s", content, audit.String())
		}
	}
	return rec.Code, rec.Body.String(), sent
}

func telegramAnswer(status int, body string) func() (int, string) {
	return func() (int, string) { return status, body }
}

var telegramOK = telegramAnswer(200, `{"ok":true}`)

func TestNotifyRichPayload(t *testing.T) {
	code, _, sent := serveRich(t, testRichBody, telegramOK, telegramOK)
	if code != http.StatusOK || len(sent) != 1 || sent[0].method != "sendRichMessage" {
		t.Fatalf("status %d, sent %+v", code, sent)
	}
	got, err := json.Marshal(sent[0].body)
	if err != nil {
		t.Fatal(err)
	}
	var want, have any
	_ = json.Unmarshal([]byte(`{"chat_id":"`+testNotifyChatID+`","disable_notification":true,
		"rich_message":{"html":"<h3>Oi</h3>","skip_entity_detection":true},
		"reply_markup":{"inline_keyboard":[[{"text":"Abrir","url":"https://example.com/x","style":"primary"}],
		[{"text":"Ver tarefa","callback_data":"aitown:v:open-item:0123456789"}]]}}`), &want)
	_ = json.Unmarshal(got, &have)
	if !reflect.DeepEqual(have, want) {
		t.Fatalf("payload: %s", got)
	}
}

func TestNotifyRichFallsBackToPlain(t *testing.T) {
	for name, rich := range map[string]func() (int, string){
		"400":             telegramAnswer(400, `{"ok":false,"error_code":400}`),
		"404":             telegramAnswer(404, `{"ok":false,"error_code":404}`),
		"400 status only": telegramAnswer(400, `not json`),
		"400 error_code":  telegramAnswer(200, `{"ok":false,"error_code":400}`),
	} {
		t.Run(name, func(t *testing.T) {
			code, out, sent := serveRich(t, testRichBody, rich, telegramOK)
			if code != http.StatusOK || len(sent) != 2 || sent[1].method != "sendMessage" {
				t.Fatalf("status %d %s, sent %+v", code, out, sent)
			}
			plain := sent[1].body
			preview, _ := plain["link_preview_options"].(map[string]any)
			if plain["text"] != "<b>Oi</b>" || plain["parse_mode"] != "HTML" || plain["chat_id"] != testNotifyChatID ||
				plain["disable_notification"] != true || preview["is_disabled"] != true || plain["reply_markup"] == nil || plain["rich_message"] != nil {
				t.Fatalf("plain payload: %+v", plain)
			}
		})
	}
}

func TestNotifyRichNoFallback(t *testing.T) {
	for status, want := range map[int]int{429: 429, 401: 401, 403: 403, 500: 502, 502: 502} {
		code, _, sent := serveRich(t, testRichBody, telegramAnswer(status, `{"ok":false}`), telegramOK)
		if code != want || len(sent) != 1 {
			t.Fatalf("status %d: answered %d after %d calls", status, code, len(sent))
		}
	}
}

// A refused plain form is reported, without another try.
func TestNotifyPlainRefusalIsReported(t *testing.T) {
	refused := telegramAnswer(400, `{"ok":false,"error_code":400}`)
	code, out, sent := serveRich(t, testRichBody, refused, refused)
	if code != http.StatusBadRequest || len(sent) != 2 || !strings.Contains(out, "bad_request") {
		t.Fatalf("status %d %s, calls %d", code, out, len(sent))
	}
}

func TestNotifyWithoutRichKeepsPayload(t *testing.T) {
	_, _, sent := serveRich(t, `{"text":"<b>Oi</b>","silent":false,"rows":[]}`, telegramOK, telegramOK)
	if len(sent) != 1 || sent[0].method != "sendMessage" || len(sent[0].body) != 5 {
		t.Fatalf("sent %+v", sent)
	}
}

func TestNotifyRichAndRowsRefusals(t *testing.T) {
	row := func(button string) string { return `{"text":"ok","rich":"ok","rows":[[` + button + `]]}` }
	for name, body := range map[string]string{
		"token button":   row(`{"label":"x","token":"` + strings.Repeat("A", 26) + `"}`),
		"http url":       row(`{"label":"x","url":"http://example.com"}`),
		"url with user":  row(`{"label":"x","url":"https://u@example.com"}`),
		"javascript url": row(`{"label":"x","url":"javascript:alert(1)"}`),
		"two targets":    row(`{"label":"x","url":"https://example.com","view":"home"}`),
		"no target":      row(`{"label":"x"}`),
		"callback field": row(`{"label":"x","callback_data":"aitown:t:x"}`),
		"empty row":      `{"text":"ok","rows":[[]]}`,
		"long rich":      `{"text":"ok","rich":"` + strings.Repeat("a", notifyMaxRichRunes+1) + `"}`,
		"blank rich":     `{"text":"ok","rich":"  "}`,
		"invalid utf-8":  "{\"text\":\"ok\",\"rich\":\"\xff\"}",
	} {
		code, _, sent := serveRich(t, body, telegramOK, telegramOK)
		if code != http.StatusBadRequest || len(sent) != 0 {
			t.Errorf("%s: status %d, calls %d", name, code, len(sent))
		}
	}
}

func TestNotifyAcceptsLongestRich(t *testing.T) {
	code, out, _ := serveRich(t, `{"text":"ok","rich":"`+strings.Repeat("é", notifyMaxRichRunes)+`"}`, telegramOK, telegramOK)
	if code != http.StatusOK {
		t.Fatalf("status %d %s", code, out)
	}
}
