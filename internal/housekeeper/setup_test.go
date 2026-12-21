package housekeeper

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVerifyBotTokenAndDiscoverChat(t *testing.T) {
	tok := "123456789:" + strings.Repeat("x", 24)
	polls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":123456,"is_bot":true,"username":"hk_test_bot","first_name":"HK"}}`))
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			polls++
			if polls == 1 {
				// Bot-authored message must be ignored.
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok": true,
					"result": []map[string]any{
						{"update_id": 1, "message": map[string]any{"from": map[string]any{"id": 99, "is_bot": true}, "chat": map[string]any{"id": 99}}},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"result": []map[string]any{
					{"update_id": 2, "message": map[string]any{"from": map[string]any{"id": 4242, "is_bot": false, "username": "op"}, "chat": map[string]any{"id": -100777, "type": "supergroup"}}},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/setMyCommands"):
			_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	ident, err := VerifyBotToken(ctx, srv.Client(), srv.URL, tok)
	if err != nil || ident.Username != "hk_test_bot" || ident.ID != 123456 {
		t.Fatalf("unexpected VerifyBotToken result: %+v err=%v", ident, err)
	}

	disc, err := DiscoverOperatorChat(ctx, srv.Client(), srv.URL, tok, 5*time.Second)
	if err != nil || disc.ChatID != -100777 || disc.ChatType != "group" || disc.UserID != 4242 {
		t.Fatalf("unexpected DiscoverOperatorChat result: %+v err=%v", disc, err)
	}

	if err := RegisterBotCommands(ctx, srv.Client(), srv.URL, tok); err != nil {
		t.Fatalf("RegisterBotCommands failed: %v", err)
	}

	// Token must be redacted from API errors.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("bad token " + tok))
	}))
	defer errSrv.Close()
	if _, err := VerifyBotToken(ctx, errSrv.Client(), errSrv.URL, tok); err == nil || strings.Contains(err.Error(), tok) {
		t.Fatalf("VerifyBotToken must fail and redact token, got: %v", err)
	}
	if err := RegisterBotCommands(ctx, errSrv.Client(), errSrv.URL, tok); err == nil || strings.Contains(err.Error(), tok) {
		t.Fatalf("RegisterBotCommands must fail and redact token, got: %v", err)
	}
}

func TestCheckNotHermesBotTokenAndPrecedence(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	hermesTok := "111111111:" + strings.Repeat("h", 24)
	hkTok := "222222222:" + strings.Repeat("k", 24)
	amTok := "333333333:" + strings.Repeat("a", 24)

	// Missing gateway file is a no-op.
	if err := CheckNotHermesBotToken(ctx, repo, nil, hkTok); err != nil {
		t.Fatalf("expected nil when gateway file absent, got %v", err)
	}

	secDir := filepath.Join(repo, "secrets")
	if err := os.MkdirAll(secDir, 0o700); err != nil {
		t.Fatal(err)
	}
	gwPath := filepath.Join(secDir, "hub-credential-gateway.sops.yaml")
	botPath := filepath.Join(secDir, "housekeeper-bot.sops.yaml")
	amPath := filepath.Join(secDir, "spoke-alertmanager.sops.yaml")
	for _, p := range []string{gwPath, botPath, amPath} {
		if err := os.WriteFile(p, []byte("placeholder"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	fakeRun := func(_ context.Context, _ string, args []string, _ io.Reader) (string, string, error) {
		target := args[len(args)-1]
		switch {
		case strings.HasSuffix(target, "hub-credential-gateway.sops.yaml"):
			return "apiVersion: v1\nkind: Secret\nstringData:\n  TELEGRAM_BOT_TOKEN: \"" + hermesTok + "\"\n", "", nil
		case strings.HasSuffix(target, "housekeeper-bot.sops.yaml"):
			return "apiVersion: v1\nkind: Secret\nstringData:\n  TELEGRAM_BOT_TOKEN: \"" + hkTok + "\"\n  TELEGRAM_CHAT_ID: \"-100999\"\n  TELEGRAM_ALLOWED_USERS: \"11,22\"\n", "", nil
		case strings.HasSuffix(target, "spoke-alertmanager.sops.yaml"):
			return "apiVersion: v1\nkind: Secret\nstringData:\n  alertmanager.yaml: |\n    receivers:\n      - name: telegram\n        telegram_configs:\n          - bot_token: \"" + amTok + "\"\n            chat_id: 555\n", "", nil
		}
		return "", "", os.ErrNotExist
	}

	if err := CheckNotHermesBotToken(ctx, repo, fakeRun, hermesTok); err == nil {
		t.Fatal("expected matching Hermes bot token to be rejected")
	}
	if err := CheckNotHermesBotToken(ctx, repo, fakeRun, hkTok); err != nil {
		t.Fatalf("expected distinct token accepted, got %v", err)
	}

	// housekeeper-bot takes precedence over spoke-alertmanager.
	creds, err := ResolveTelegramCreds(ctx, repo, fakeRun, func(string) string { return "" })
	if err != nil || creds.Source != "housekeeper-bot" || creds.BotToken != hkTok {
		t.Fatalf("expected housekeeper-bot precedence, got %+v err=%v", creds, err)
	}

	// Malformed housekeeper-bot must fail closed instead of falling back to Alertmanager.
	badRun := func(c context.Context, name string, args []string, r io.Reader) (string, string, error) {
		if strings.HasSuffix(args[len(args)-1], "housekeeper-bot.sops.yaml") {
			return "apiVersion: v1\nkind: Secret\nstringData:\n  TELEGRAM_BOT_TOKEN: \"bad\"\n", "", nil
		}
		return fakeRun(c, name, args, r)
	}
	if _, err := ResolveTelegramCreds(ctx, repo, badRun, func(string) string { return "" }); err == nil {
		t.Fatal("expected malformed housekeeper-bot to fail closed")
	}

	// hub-housekeeper beats housekeeper-bot and spoke-alertmanager.
	hubPath := filepath.Join(secDir, "hub-housekeeper.sops.yaml")
	if err := os.WriteFile(hubPath, []byte("placeholder"), 0o600); err != nil {
		t.Fatal(err)
	}
	hubTok := "555555555:" + strings.Repeat("m", 24)
	hubRun := func(c context.Context, name string, args []string, r io.Reader) (string, string, error) {
		if strings.HasSuffix(args[len(args)-1], "hub-housekeeper.sops.yaml") {
			return "apiVersion: v1\nkind: Secret\nstringData:\n  TELEGRAM_BOT_TOKEN: \"" + hubTok + "\"\n  TELEGRAM_CHAT_ID: \"-100888\"\n  TELEGRAM_ALLOWED_USERS: \"77\"\n", "", nil
		}
		return fakeRun(c, name, args, r)
	}
	hubCreds, err := ResolveTelegramCreds(ctx, repo, hubRun, func(string) string { return "" })
	if err != nil || hubCreds.Source != "hub-housekeeper" || hubCreds.BotToken != hubTok {
		t.Fatalf("expected hub-housekeeper precedence, got %+v err=%v", hubCreds, err)
	}

	// CREDENTIALS_DIRECTORY/housekeeper.env beats env and SOPS files.
	credDir := t.TempDir()
	credTok := "666666666:" + strings.Repeat("c", 24)
	credContent := "TELEGRAM_BOT_TOKEN='" + credTok + "'\nTELEGRAM_CHAT_ID=-100321\nTELEGRAM_ALLOWED_USERS=12,34\nHOUSEKEEPER_REPO_URL=https://github.com/org/repo.git\n"
	if err := os.WriteFile(filepath.Join(credDir, HubCredentialFileName), []byte(credContent), 0o600); err != nil {
		t.Fatal(err)
	}
	loadedCreds, err := ResolveTelegramCreds(ctx, repo, hubRun, func(k string) string {
		if k == "CREDENTIALS_DIRECTORY" {
			return credDir
		}
		return ""
	})
	if err != nil || loadedCreds.Source != "hub-credential" || loadedCreds.BotToken != credTok || loadedCreds.ChatID != "-100321" {
		t.Fatalf("expected hub-credential precedence, got %+v err=%v", loadedCreds, err)
	}
}

func TestValidateRepoURLAndGHTokenAndDotenv(t *testing.T) {
	if err := ValidateRepoURL("https://github.com/org/repo.git"); err != nil {
		t.Fatalf("expected valid https URL, got %v", err)
	}
	for _, bad := range []string{"", "http://github.com/org/repo.git", "https://user:pass@github.com/org/repo.git", "git@github.com:org/repo.git"} {
		if err := ValidateRepoURL(bad); err == nil {
			t.Errorf("expected %q rejected", bad)
		}
	}

	fakePAT := "ghp" + "_" + strings.Repeat("p", 24)
	srvAdmin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"permissions":{"admin":true,"push":true}}`))
	}))
	defer srvAdmin.Close()
	if err := ValidateHousekeeperGHToken(context.Background(), srvAdmin.Client(), srvAdmin.URL, "https://github.com/org/repo.git", fakePAT); err == nil {
		t.Fatal("expected admin PAT rejected")
	}

	srvScoped := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/org/repo" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"permissions":{"admin":false,"push":true}}`))
	}))
	defer srvScoped.Close()
	if err := ValidateHousekeeperGHToken(context.Background(), srvScoped.Client(), srvScoped.URL, "https://github.com/org/repo.git", fakePAT); err != nil {
		t.Fatalf("expected scoped non-admin PAT accepted, got %v", err)
	}

	parsed := ParseDotenv("# comment\nA=1\nB='two words'\nC=\"quoted \\\"val\\\"\"\n")
	if parsed["A"] != "1" || parsed["B"] != "two words" || parsed["C"] != `quoted "val"` {
		t.Fatalf("unexpected ParseDotenv output: %+v", parsed)
	}
}

func TestSaveHubSecretRealSopsRoundTrip(t *testing.T) {
	if _, err := exec.LookPath("sops"); err != nil {
		t.Skip("sops unavailable")
	}
	if _, err := exec.LookPath("age-keygen"); err != nil {
		t.Skip("age-keygen unavailable")
	}
	keyFile := filepath.Join(t.TempDir(), "keys.txt")
	if out, err := exec.Command("age-keygen", "-o", keyFile).CombinedOutput(); err != nil {
		t.Fatalf("age-keygen failed: %v (%s)", err, string(out))
	}
	t.Setenv("SOPS_AGE_KEY_FILE", keyFile)
	keyBytes, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	recipient := ""
	for _, line := range strings.Split(string(keyBytes), "\n") {
		if strings.HasPrefix(line, "# public key: ") {
			recipient = strings.TrimSpace(strings.TrimPrefix(line, "# public key: "))
		}
	}

	repo := t.TempDir()
	fakeTok := "444555666:" + strings.Repeat("z", 24)
	fakePAT := "github" + "_pat_" + strings.Repeat("q", 24)

	// Negative group chat_id without allowed_users must fail closed.
	if _, err := BuildHubSecretYAML(HubSecretInput{BotToken: fakeTok, ChatID: "-100123"}); err == nil {
		t.Fatal("expected negative group chat_id without allowlist rejected")
	}
	// Credential-bearing repo URL must fail closed.
	if _, err := BuildHubSecretYAML(HubSecretInput{BotToken: fakeTok, ChatID: "123", RepoURL: "https://u:p@github.com/o/r.git"}); err == nil {
		t.Fatal("expected credentialed repo URL rejected")
	}

	path, err := SaveHubSecret(context.Background(), repo, nil, recipient, HubSecretInput{
		BotToken:     fakeTok,
		ChatID:       "-100123",
		AllowedUsers: "77, 88",
		RepoURL:      "https://github.com/example-owner/riseon.aitown.git",
		GHToken:      fakePAT,
	})
	if err != nil {
		t.Fatalf("SaveHubSecret failed: %v", err)
	}
	if filepath.Base(path) != "hub-housekeeper.sops.yaml" {
		t.Fatalf("unexpected secret path: %s", path)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected mode 0600, got %v err=%v", info.Mode().Perm(), err)
	}
	cipher, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cipher), fakeTok) || strings.Contains(string(cipher), fakePAT) {
		t.Fatal("encrypted file leaked plaintext secret")
	}

	creds, err := ResolveTelegramCreds(context.Background(), repo, nil, func(string) string { return "" })
	if err != nil || creds.Source != "hub-housekeeper" || creds.BotToken != fakeTok || creds.ChatID != "-100123" {
		t.Fatalf("round-trip decrypt mismatch: %+v err=%v", creds, err)
	}
	allowed, err := ResolveAllowedUsers(creds, nil)
	if err != nil || len(allowed) != 2 {
		t.Fatalf("expected 2 allowed users, got %+v err=%v", allowed, err)
	}

	// Regression: optional empty GHToken/RepoURL (--no-gh-token) must still encrypt cleanly with real sops.
	repoNoGH := t.TempDir()
	noGHPath, err := SaveHubSecret(context.Background(), repoNoGH, nil, recipient, HubSecretInput{
		BotToken:     fakeTok,
		ChatID:       "-100123",
		AllowedUsers: "77",
	})
	if err != nil {
		t.Fatalf("SaveHubSecret without optional fields failed: %v", err)
	}
	noGHCipher, err := os.ReadFile(noGHPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(noGHCipher), fakeTok) || strings.Contains(string(noGHCipher), "HOUSEKEEPER_GH_TOKEN") {
		t.Fatalf("expected no plaintext token or empty HOUSEKEEPER_GH_TOKEN key:\n%s", string(noGHCipher))
	}
}
