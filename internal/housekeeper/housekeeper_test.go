package housekeeper

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateDefectID(t *testing.T) {
	for _, ok := range []string{"t_2a5edaea", "card-42", "DF_100"} {
		if err := ValidateDefectID(ok); err != nil {
			t.Errorf("expected %q valid, got %v", ok, err)
		}
	}
	for _, bad := range []string{"", "a", "t' OR '1'='1", "../etc", "has space", "bad;cmd"} {
		if err := ValidateDefectID(bad); err == nil {
			t.Errorf("expected %q rejected", bad)
		}
	}
}

func TestParsers(t *testing.T) {
	defs, err := parseDefectsJSON(`[{"id":"t_1","status":"triage","priority":2,"title":"DF — x","body":"b","created_at":100,"last_failure_error":"boom"}]`)
	if err != nil || len(defs) != 1 || defs[0].ID != "t_1" || defs[0].LastFailureError != "boom" {
		t.Fatalf("unexpected defects: %+v err=%v", defs, err)
	}
	empty, err := parseDefectsJSON("[]\n")
	if err != nil || len(empty) != 0 {
		t.Fatalf("expected empty slice, got %+v err=%v", empty, err)
	}
	single, err := parseSingleDefectOutput("t_1", `[{"id":"t_1","status":"triage","priority":1,"title":"DF — x","created_at":1}]`+"\n---COMMENTS---\n"+`[{"author":"engineer","body":"failed","created_at":2}]`)
	if err != nil || single.ID != "t_1" || len(single.Comments) != 1 || single.Comments[0].Author != "engineer" {
		t.Fatalf("unexpected single defect: %+v err=%v", single, err)
	}
	if _, err := parseSingleDefectOutput("t_missing", "[]\n---COMMENTS---\n[]\n"); err == nil {
		t.Fatal("expected not found error")
	}
	cs := parseContainersTSV("aitown-caddy\trunning\tUp 2h\naitown-hermes\texited\tExited (1) 5m ago\n")
	if len(cs) != 2 || cs[1].Name != "aitown-hermes" || cs[1].State != "exited" {
		t.Fatalf("unexpected containers: %+v", cs)
	}
}

func TestResolveTelegramCreds(t *testing.T) {
	ctx := context.Background()
	env := map[string]string{
		EnvTelegramBotToken: "123456:env-bot-token-value-123456",
		EnvTelegramChatID:   "-100999",
	}
	creds, err := ResolveTelegramCreds(ctx, t.TempDir(), nil, func(k string) string { return env[k] })
	if err != nil || creds.Source != "env" || creds.ChatID != "-100999" {
		t.Fatalf("unexpected env creds: %+v err=%v", creds, err)
	}
	if strings.Contains(creds.String(), "env-bot-token") {
		t.Fatalf("String() leaked token: %s", creds.String())
	}

	// Half-configured env must fail closed.
	if _, err := ResolveTelegramCreds(ctx, t.TempDir(), nil, func(k string) string {
		if k == EnvTelegramBotToken {
			return "only-token"
		}
		return ""
	}); err == nil {
		t.Fatal("expected partial env to fail")
	}

	// Alertmanager secret YAML extraction.
	validAM := `apiVersion: v1
kind: Secret
stringData:
  alertmanager.yaml: |
    receivers:
      - name: blackhole
      - name: telegram
        telegram_configs:
          - bot_token: "987654321:real-looking-bot-token-abcdef"
            chat_id: -1001234567890
`
	amCreds, err := ExtractAlertmanagerTelegram(validAM)
	if err != nil || amCreds.Source != "spoke-alertmanager" || amCreds.ChatID != "-1001234567890" {
		t.Fatalf("unexpected alertmanager creds: %+v err=%v", amCreds, err)
	}

	// Placeholder token must be rejected.
	placeholderAM := strings.ReplaceAll(validAM, "987654321:real-looking-bot-token-abcdef", "123456789:replace-dedicated-alerting-bot-token")
	if _, err := ExtractAlertmanagerTelegram(placeholderAM); err == nil {
		t.Fatal("expected placeholder token rejected")
	}
}

func TestRedactAndFormatAndSendTelegram(t *testing.T) {
	fakeAgeKey := "AGE-SECRET-" + "KEY-1ABCDEF"
	dirty := "err Bearer supersecrettoken12345 and " + fakeAgeKey + " and 987654321:abcdefghijklmnopqrstuv and <script>x</script>"
	htmlMsg := FormatTelegramHTML(NotifyMessage{
		Event: EventPR,
		Title: "fix <hub>",
		Body:  dirty,
		PRURL: "https://github.com/org/repo/pull/42",
	})
	for _, leak := range []string{"supersecrettoken12345", fakeAgeKey, "987654321:abcdefghijklmnopqrstuv", "<script>"} {
		if strings.Contains(htmlMsg, leak) {
			t.Errorf("formatted HTML leaked %q:\n%s", leak, htmlMsg)
		}
	}
	if !strings.Contains(htmlMsg, "não aprova nem faz merge") || !strings.Contains(htmlMsg, "https://github.com/org/repo/pull/42") {
		t.Errorf("missing PR footer or link:\n%s", htmlMsg)
	}

	var gotPayload map[string]any
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotPayload)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	tok := "111222333:secretBotTokenValueXYZ"
	if err := SendTelegram(context.Background(), srv.Client(), srv.URL, TelegramCreds{BotToken: tok, ChatID: "-1001"}, NotifyMessage{
		Event: EventSolution, Title: "Caddy recovered", Body: "ok",
	}); err != nil {
		t.Fatalf("SendTelegram: %v", err)
	}
	if gotPath != "/bot"+tok+"/sendMessage" || gotPayload["chat_id"] != "-1001" || gotPayload["parse_mode"] != "HTML" {
		t.Fatalf("unexpected request: path=%s payload=%+v", gotPath, gotPayload)
	}

	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("upstream failed with " + tok))
	}))
	defer failSrv.Close()
	err := SendTelegram(context.Background(), failSrv.Client(), failSrv.URL, TelegramCreds{BotToken: tok, ChatID: "-1001"}, NotifyMessage{Event: EventProblem, Title: "down"})
	if err == nil || strings.Contains(err.Error(), tok) {
		t.Fatalf("error must exist and redact bot token, got: %v", err)
	}
	errHTML := SendTelegramHTML(context.Background(), failSrv.Client(), failSrv.URL, TelegramCreds{BotToken: tok, ChatID: "-1001"}, "<b>hi</b>")
	if errHTML == nil || strings.Contains(errHTML.Error(), tok) {
		t.Fatalf("SendTelegramHTML error must exist and redact bot token, got: %v", errHTML)
	}
}

func TestResolveAllowedUsers(t *testing.T) {
	// Positive DM chat_id authorizes that single user by default.
	dm, err := ResolveAllowedUsers(TelegramCreds{ChatID: "123456789"}, nil)
	if err != nil || len(dm) != 1 {
		t.Fatalf("expected DM allowlist size 1, got %+v err=%v", dm, err)
	}
	if _, ok := dm[123456789]; !ok {
		t.Fatalf("expected DM user ID present: %+v", dm)
	}

	// Negative group/channel chat_id fails closed without EnvTelegramAllowedUsers.
	if _, err := ResolveAllowedUsers(TelegramCreds{ChatID: "-1001234567890"}, func(string) string { return "" }); err == nil {
		t.Fatal("expected group chat_id without allowlist env to fail closed")
	}

	// Explicit multi-ID env works for groups and overrides DM default.
	multi, err := ResolveAllowedUsers(TelegramCreds{ChatID: "-1001234567890"}, func(k string) string {
		if k == EnvTelegramAllowedUsers {
			return "111, 222 ,333"
		}
		return ""
	})
	if err != nil || len(multi) != 3 {
		t.Fatalf("expected 3 allowed users, got %+v err=%v", multi, err)
	}

	// Reject invalid/non-positive IDs and empty-only lists.
	for _, bad := range []string{"abc", "0", "-5", "111,-2", " , "} {
		if _, err := ResolveAllowedUsers(TelegramCreds{ChatID: "-1001"}, func(k string) string {
			if k == EnvTelegramAllowedUsers {
				return bad
			}
			return ""
		}); err == nil {
			t.Errorf("expected %q rejected", bad)
		}
	}
	if _, err := ResolveAllowedUsers(TelegramCreds{ChatID: "0"}, nil); err == nil {
		t.Fatal("expected zero chat_id rejected")
	}
	if _, err := ResolveAllowedUsers(TelegramCreds{ChatID: "not-a-number"}, nil); err == nil {
		t.Fatal("expected invalid chat_id rejected")
	}

	// creds.AllowedUsersRaw works for negative group chat_id; env var overrides it.
	fromSecret, err := ResolveAllowedUsers(TelegramCreds{ChatID: "-100555", AllowedUsersRaw: "10, 20"}, nil)
	if err != nil || len(fromSecret) != 2 {
		t.Fatalf("expected 2 allowed users from AllowedUsersRaw, got %+v err=%v", fromSecret, err)
	}
	overridden, err := ResolveAllowedUsers(TelegramCreds{ChatID: "-100555", AllowedUsersRaw: "10, 20"}, func(k string) string {
		if k == EnvTelegramAllowedUsers {
			return "99"
		}
		return ""
	})
	if err != nil || len(overridden) != 1 {
		t.Fatalf("expected env override with 1 user, got %+v err=%v", overridden, err)
	}
	if _, ok := overridden[99]; !ok {
		t.Fatalf("expected user 99 from env override, got %+v", overridden)
	}
}

func TestExtractAndResolveHousekeeperBotPrecedence(t *testing.T) {
	ctx := context.Background()
	fakeTok := "111222333:" + strings.Repeat("a", 24)
	validBot := "apiVersion: v1\nkind: Secret\nmetadata:\n  name: housekeeper-bot\nstringData:\n  TELEGRAM_BOT_TOKEN: \"" + fakeTok + "\"\n  TELEGRAM_CHAT_ID: \"-100999\"\n  TELEGRAM_ALLOWED_USERS: \"111,222\"\n"
	parsed, err := ExtractHousekeeperBotTelegram(validBot)
	if err != nil || parsed.Source != "housekeeper-bot" || parsed.ChatID != "-100999" || parsed.AllowedUsersRaw != "111,222" {
		t.Fatalf("unexpected housekeeper-bot creds: %+v err=%v", parsed, err)
	}
	if _, err := ExtractHousekeeperBotTelegram(strings.ReplaceAll(validBot, fakeTok, "123456789:replace-dedicated-housekeeper-bot-token")); err == nil {
		t.Fatal("expected placeholder token rejected")
	}
	if _, err := ExtractHousekeeperBotTelegram(strings.ReplaceAll(validBot, "-100999", "0")); err == nil {
		t.Fatal("expected zero chat_id rejected")
	}

	repo := t.TempDir()
	secDir := filepath.Join(repo, "secrets")
	if err := os.MkdirAll(secDir, 0o700); err != nil {
		t.Fatal(err)
	}
	botFile := filepath.Join(secDir, "housekeeper-bot.sops.yaml")
	amFile := filepath.Join(secDir, "spoke-alertmanager.sops.yaml")
	if err := os.WriteFile(botFile, []byte("enc-bot"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(amFile, []byte("enc-am"), 0o600); err != nil {
		t.Fatal(err)
	}
	validAM := "apiVersion: v1\nkind: Secret\nstringData:\n  alertmanager.yaml: |\n    receivers:\n      - name: telegram\n        telegram_configs:\n          - bot_token: \"987654321:" + strings.Repeat("b", 24) + "\"\n            chat_id: 555\n"

	// 1. env beats housekeeper-bot and alertmanager.
	envCreds, err := ResolveTelegramCreds(ctx, repo, nil, func(k string) string {
		if k == EnvTelegramBotToken {
			return "env-tok"
		}
		if k == EnvTelegramChatID {
			return "777"
		}
		return ""
	})
	if err != nil || envCreds.Source != "env" {
		t.Fatalf("expected env precedence, got %+v err=%v", envCreds, err)
	}

	// Precedence and fail-closed tests with CommandRunner live in setup_test.go.
	if err := os.Remove(botFile); err != nil {
		t.Fatal(err)
	}
	_ = validAM
}

func TestBuildPromptModes(t *testing.T) {
	p1 := BuildPrompt(PromptOptions{
		Defect:          &Defect{ID: "t_2a5edaea", Status: "triage", Priority: 2, Title: "DF — writable_workspace"},
		Containers:      []ContainerStatus{{Name: "aitown-hermes", State: "exited", Status: "Exited (1)"}},
		TelegramEnabled: true,
	})
	for _, want := range []string{"t_2a5edaea", "non-running containers detected", "aitown-hermes", "housekeeper notify --event problem", "never approve or merge"} {
		if !strings.Contains(p1, want) {
			t.Errorf("defect prompt missing %q:\n%s", want, p1)
		}
	}

	p2 := BuildPrompt(PromptOptions{Problem: "container hermes parou", Auto: true, TelegramEnabled: false})
	for _, want := range []string{"Non-interactive (`--auto`)", "container hermes parou", "NEVER mutate live Hub/Spoke", "disabled for this run"} {
		if !strings.Contains(p2, want) {
			t.Errorf("auto prompt missing %q:\n%s", want, p2)
		}
	}

	p3 := BuildPrompt(PromptOptions{Problem: "caddy exited", Auto: true, LocalHub: true})
	for _, want := range []string{"Hub-hosted non-interactive (`aitown-hk`, `--auto`)", "status --local --json", "logs <container> --local --tail 80", "Do NOT attempt `ssh`, `sudo`", "refs/heads/housekeeper/*"} {
		if !strings.Contains(p3, want) {
			t.Errorf("local hub prompt missing %q:\n%s", want, p3)
		}
	}
}
