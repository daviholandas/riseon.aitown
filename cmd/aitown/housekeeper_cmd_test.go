package main

import (
	"bytes"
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

	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func TestSecretFromSource(t *testing.T) {
	t.Setenv("HK_TEST_SECRET", "  value-from-env \n")
	cases := []struct {
		name  string
		stdin bool
		env   string
		in    string
		want  string
		fail  bool
	}{
		{"none", false, "", "", "", false},
		{"stdin", true, "", "token-from-stdin\n", "token-from-stdin", false},
		{"env", false, "HK_TEST_SECRET", "", "value-from-env", false},
		{"both", true, "HK_TEST_SECRET", "x\n", "", true},
		{"unset env", false, "HK_TEST_UNSET", "", "", true},
		{"empty stdin", true, "", "\n", "", true},
		{"multi-line stdin", true, "", "a\nb\n", "", true},
		{"oversized stdin", true, "", strings.Repeat("a", 9000), "", true},
	}
	for _, c := range cases {
		got, err := secretFromSource("x", c.stdin, c.env, strings.NewReader(c.in))
		if (err != nil) != c.fail || got != c.want {
			t.Errorf("%s: got %q, %v", c.name, got, err)
		}
		if err != nil && (strings.Contains(err.Error(), "token-from-stdin") || strings.Contains(err.Error(), "value-from-env")) {
			t.Errorf("%s: error leaks the value: %v", c.name, err)
		}
	}
}

func TestHousekeeperInitFlagValidation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cases := map[string]hkInitFlags{
		"two stdin readers":       {botStdin: true, minimaxStdin: true},
		"two provider stdin":      {minimaxStdin: true, zaiStdin: true},
		"skip with token":         {skipRead: true, readEnv: "X"},
		"bad reconfigure":         {reconfigure: []string{"everything"}},
		"removed llm reconfigure": {reconfigure: []string{"llm"}},
	}
	for name, f := range cases {
		c := &cobra.Command{}
		if _, err := f.initOptions(c); err == nil {
			t.Errorf("%s must be rejected", name)
		}
	}
}

func TestHousekeeperCommandTree(t *testing.T) {
	hk := housekeeperCommand()
	var names []string
	for _, c := range hk.Commands() {
		names = append(names, c.Name())
	}
	for _, want := range []string{"setup", "init", "protect"} {
		if !strings.Contains(strings.Join(names, " "), want) {
			t.Fatalf("missing subcommand %s in %v", want, names)
		}
	}
	var configure *cobra.Command
	for _, c := range rootCmd.Commands() {
		if c.Name() == "configure" {
			configure = c
		}
	}
	if found, _, err := configure.Find([]string{"housekeeper", "init"}); err != nil || found.Name() != "init" {
		t.Fatalf("aitown configure housekeeper init is not registered: %v", err)
	}
}

// setup shares its flagset with protect, so a flag of init and of protect with one name would silently split.
func TestHousekeeperSetupSharesEveryProtectAndInitFlag(t *testing.T) {
	setup, _, err := housekeeperCommand().Find([]string{"setup"})
	if err != nil {
		t.Fatal(err)
	}
	init, _, _ := housekeeperCommand().Find([]string{"init"})
	init.Flags().VisitAll(func(f *pflag.Flag) {
		if setup.Flags().Lookup(f.Name) == nil {
			t.Errorf("setup lacks init flag --%s", f.Name)
		}
	})
	protect := housekeeperProtectCommand()
	protect.Flags().VisitAll(func(f *pflag.Flag) {
		if setup.Flags().Lookup(f.Name) == nil {
			t.Errorf("setup lacks protect flag --%s", f.Name)
		}
		// --forge-repo is deliberately shared: setup registers init's flag and copies its value into protect's.
		if f.Name != "forge-repo" && init.Flags().Lookup(f.Name) != nil {
			t.Errorf("flag --%s exists on both init and protect: setup would not be able to feed both", f.Name)
		}
	})
}

func TestHousekeeperNextSteps(t *testing.T) {
	ready := strings.Join(housekeeperNextSteps(secrets.HousekeeperInitReport{Status: "ready", ForgeRepo: "acme/factory", TelegramBot: "hk_bot"}, false), "\n")
	for _, want := range []string{hubApplyCommand + " --dry-run", "aitown setup --role hub", "make hub-images-verify AITOWN_REPOSITORY=acme/factory",
		"make hub-images-pull AITOWN_REPOSITORY=acme/factory", "docker compose -f hub/compose.yaml up -d", "/status"} {
		if !strings.Contains(ready, want) {
			t.Errorf("next steps lack %q:\n%s", want, ready)
		}
	}
	pending := strings.Join(housekeeperNextSteps(secrets.HousekeeperInitReport{Status: "pending-images", ForgeRepo: "acme/factory"}, true), "\n")
	if strings.Contains(pending, "docker compose") || strings.Contains(pending, hubApplyCommand) || !strings.Contains(pending, "rerun") {
		t.Errorf("pending steps wrong:\n%s", pending)
	}
}

func TestHousekeeperInitCommandEndToEndJSON(t *testing.T) {
	for _, bin := range []string{"sops", "age-keygen"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s unavailable", bin)
		}
	}
	const (
		botToken   = "4242:AAH-cmd_bot_secret"
		pushToken  = "github_pat_cmd_push_secret"
		readToken  = "github_pat_cmd_read_secret"
		minimaxKey = "fixture-cmd-minimax-credential"
		zaiKey     = "fixture-cmd-zai-credential"
	)
	home := t.TempDir()
	t.Setenv("HOME", home)
	keyFile := filepath.Join(home, "keys.txt")
	if out, err := exec.Command("age-keygen", "-o", keyFile).CombinedOutput(); err != nil {
		t.Fatalf("age-keygen: %v %s", err, out)
	}
	t.Setenv("SOPS_AGE_KEY_FILE", keyFile)
	keyText, _ := os.ReadFile(keyFile)
	recipient := ""
	for _, line := range strings.Split(string(keyText), "\n") {
		if v, ok := strings.CutPrefix(line, "# public key: "); ok {
			recipient = strings.TrimSpace(v)
		}
	}

	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, "secrets"), 0o750); err != nil {
		t.Fatal(err)
	}
	prof, _ := secrets.FindProfile(repo, "hub-core")
	core := "apiVersion: v1\nkind: Secret\nmetadata:\n  name: hub-core\ntype: Opaque\nstringData:\n  DOMAIN: acme.test\n  AITOWN_REPOSITORY: acme/factory\n"
	if err := secrets.EncryptYAMLProfile(context.Background(), nil, prof, recipient, []byte(core)); err != nil {
		t.Fatal(err)
	}

	// A `gh` stand-in that reports a Hub Images run which publishes every image.
	bin := t.TempDir()
	omp := `#!/bin/sh
[ "$1" = models ] && [ "$3" = --json ] || exit 2
case "$2" in
minimax-code) echo '{"models":[{"selector":"minimax-code/MiniMax-M4"},{"selector":"minimax-code/MiniMax-M3"}]}';;
zai) echo '{"models":[{"selector":"zai/glm-5.4"},{"selector":"zai/glm-5.3"}]}';;
*) exit 2;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "omp"), []byte(omp), 0o755); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
if [ "$1 $2" = "run list" ]; then echo '[{"databaseId":42,"url":"https://github.com/acme/factory/actions/runs/42"}]'; exit 0; fi
if [ "$4" = "--json" ]; then echo '{"url":"https://github.com/acme/factory/actions/runs/42","jobs":[{"databaseId":7,"name":"publish + sign (x)","conclusion":"success"}]}'; exit 0; fi
for k in HERMES SANDBOX_BROKER SANDBOX_EGRESS_PROXY SANDBOX_BASE CREDENTIAL_GATEWAY HOUSEKEEPER HOUSEKEEPER_HUB; do
  echo "AITOWN_${k}_DIGEST=sha256:$(printf '%064d' 1 | tr 0 a)"
done
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/bot"+botToken+"/getMe":
			_, _ = io.WriteString(w, `{"ok":true,"result":{"is_bot":true,"username":"cmd_hk_bot"}}`)
		case r.URL.Path == "/repos/acme/factory":
			push := strings.HasSuffix(r.Header.Get("Authorization"), pushToken)
			_, _ = io.WriteString(w, `{"permissions":{"admin":false,"maintain":false,"push":`+map[bool]string{true: "true", false: "false"}[push]+`,"pull":true}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Setenv("HK_TEST_BOT", botToken)
	t.Setenv("HK_TEST_FORGE", pushToken)
	t.Setenv("HK_TEST_READ", readToken)
	t.Setenv("HK_TEST_ZAI", zaiKey)
	oldRepo, oldConfig, oldJSON := flagRepoDir, flagConfig, flagJSON
	flagRepoDir, flagConfig, flagJSON = repo, filepath.Join(home, "config.yaml"), true
	defer func() { flagRepoDir, flagConfig, flagJSON = oldRepo, oldConfig, oldJSON }()

	run := func(extra ...string) (map[string]any, string) {
		root := &cobra.Command{Use: "aitown", SilenceUsage: true, SilenceErrors: true}
		root.AddCommand(housekeeperCommand())
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(io.Discard)
		root.SetIn(strings.NewReader(minimaxKey + "\n"))
		root.SetArgs(append([]string{"housekeeper", "init",
			"--age", recipient, "--forge-repo", "acme/factory", "--operator-user-id", "1001",
			"--telegram-api", srv.URL, "--github-api", srv.URL,
			"--telegram-bot-token-env", "HK_TEST_BOT", "--forge-token-env", "HK_TEST_FORGE", "--forge-read-token-env", "HK_TEST_READ",
			"--minimax-key-stdin", "--zai-key-env", "HK_TEST_ZAI",
		}, extra...))
		if err := root.Execute(); err != nil {
			t.Fatalf("init: %v\n%s", err, out.String())
		}
		var doc map[string]any
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
			t.Fatalf("stdout is not one JSON document: %v\n%s", err, out.String())
		}
		return doc, out.String()
	}

	doc, raw := run()
	for _, secret := range []string{botToken, pushToken, readToken, minimaxKey, zaiKey} {
		if strings.Contains(raw, secret) {
			t.Fatalf("JSON output leaks a credential: %q", secret)
		}
	}
	if doc["status"] != "ready" || doc["telegram_bot"] != "cmd_hk_bot" || doc["hub_core"] != "updated" ||
		doc["model"] != secrets.DefaultHousekeeperModel || doc["fallback_model"] != secrets.DefaultHousekeeperFallbackModel {
		t.Fatalf("unexpected result: %s", raw)
	}
	if rem, _ := doc["manual_remainder"].([]any); len(rem) != 2 {
		t.Fatalf("expected one spend-limit reminder per provider: %s", raw)
	}
	steps, _ := doc["next_steps"].([]any)
	if len(steps) == 0 {
		t.Fatal("no next steps")
	}
	for _, p := range secrets.Catalog(repo) {
		if secrets.IsHousekeeperProfile(p.Name) {
			if b, err := os.ReadFile(p.FilePath); err != nil || !strings.Contains(string(b), "ENC[") {
				t.Fatalf("profile %s missing or plaintext: %v", p.Name, err)
			}
		}
	}

	// Rerun: nothing changes; --apply --dry-run verifies the whole set locally without SSH.
	doc, raw = run("--apply", "--dry-run")
	if doc["hub_core"] != "unchanged" || doc["apply_dry_run"] != true {
		t.Fatalf("rerun: %s", raw)
	}
	applied, _ := doc["apply"].([]any)
	if len(applied) == 0 {
		t.Fatalf("dry-run apply reported nothing: %s", raw)
	}
	var housekeeperApplied int
	for _, a := range applied {
		m := a.(map[string]any)
		if strings.HasPrefix(m["profile"].(string), "hub-housekeeper-") && m["status"] == "dry-run" {
			housekeeperApplied++
		}
	}
	if housekeeperApplied != 5 {
		t.Fatalf("expected the five housekeeper profiles in the dry-run apply: %s", raw)
	}
}
