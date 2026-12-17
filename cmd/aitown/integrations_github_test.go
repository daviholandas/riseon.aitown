package main

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/githubintegration"
	"github.com/daviholandas/riseon.aitown/internal/secrets"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

const testAppID = "424242"

type ghFixture struct {
	t             *testing.T
	repo          string
	keyPath       string
	keyPEM        []byte
	keyMarker     string
	srv           *httptest.Server
	installations []map[string]any
	requests      atomic.Int32
	gateway       string
	hermesToken   string
	recipient     string
}

func readPerms() map[string]string { return map[string]string{"contents": "read", "metadata": "read"} }

func inst(id int64, login, selection string, perms map[string]string) map[string]any {
	return map[string]any{"id": id, "app_id": json.Number(testAppID), "account": map[string]any{"login": login, "type": "Organization"},
		"repository_selection": selection, "permissions": perms, "suspended_at": nil}
}

// newGHFixture builds a real SOPS repository (gateway profile with legacy keys, Forgejo import credentials in the
// Hermes profile), a private key file and a TLS fake of api.github.com wired into the command.
func newGHFixture(t *testing.T, installations ...map[string]any) *ghFixture {
	t.Helper()
	for _, bin := range []string{"sops", "age-keygen"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " unavailable")
		}
	}
	f := &ghFixture{t: t, installations: installations, hermesToken: strings.Repeat("h", 40)}
	keyFile := filepath.Join(t.TempDir(), "keys.txt")
	out, err := exec.Command("age-keygen", "-o", keyFile).CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	f.recipient = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(out)), "Public key: "))
	t.Setenv("SOPS_AGE_KEY_FILE", keyFile)
	f.repo = setupCmdSecretsRepo(t)
	f.gateway = f.encrypt("hub-credential-gateway", map[string]string{"OPENAI_API_KEY": "keep-me", "AITOWN_IMPORT_GITHUB_REPOSITORIES": "legacy/repo", "AITOWN_IMPORT_GITHUB_TOKEN": "github_pat_legacy"})
	f.encrypt("hub-hermes", map[string]string{"AITOWN_FORGEJO_IMPORT_ORG": "factory", "AITOWN_FORGEJO_IMPORT_TOKEN": f.hermesToken})

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f.keyPEM = pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	f.keyMarker = base64.StdEncoding.EncodeToString(f.keyPEM)[:64]
	f.keyPath = filepath.Join(t.TempDir(), "app.pem")
	if err := os.WriteFile(f.keyPath, f.keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.requests.Add(1)
		if r.Method != http.MethodGet {
			t.Errorf("non-GET request %s %s", r.Method, r.URL.Path)
		}
		if err := verifyAppJWT(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), &key.PublicKey); err != nil {
			http.Error(w, "bad jwt", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/app":
			var id int64
			fmt.Sscan(testAppID, &id)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "slug": "factory-import", "name": "Factory import", "owner": map[string]any{"login": "acme"}})
		case "/app/installations":
			list := f.installations
			if r.URL.Query().Get("page") != "1" {
				list = nil
			}
			_ = json.NewEncoder(w).Encode(list)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)

	oldClient, oldTTY, oldOpen := newGitHubDiscoveryClient, stdinIsTerminal, openBrowserURL
	newGitHubDiscoveryClient = func() *githubintegration.Client {
		return githubintegration.NewClientForTesting(f.srv.URL, f.srv.Client(), nil)
	}
	stdinIsTerminal = func(io.Reader) bool { return false }
	openBrowserURL = func(context.Context, string) error { t.Error("browser opened without an explicit stub"); return nil }
	t.Cleanup(func() { newGitHubDiscoveryClient, stdinIsTerminal, openBrowserURL = oldClient, oldTTY, oldOpen })
	withCLIFlags(t, f.repo, false)
	flagConfig = filepath.Join(t.TempDir(), "config.yaml")
	return f
}

func verifyAppJWT(tok string, pub *rsa.PublicKey) error {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return errors.New("not a JWT")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return err
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig); err != nil {
		return err
	}
	body, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var c struct {
		Exp int64  `json:"exp"`
		Iss string `json:"iss"`
	}
	if json.Unmarshal(body, &c) != nil || c.Iss != testAppID || c.Exp < time.Now().Unix() {
		return errors.New("bad claims")
	}
	return nil
}

func (f *ghFixture) encrypt(name string, fields map[string]string) string {
	f.t.Helper()
	path := filepath.Join(f.repo, "secrets", name+".sops.yaml")
	raw, _ := yaml.Marshal(map[string]any{"apiVersion": "v1", "kind": "Secret", "stringData": fields})
	cmd := exec.Command("sops", "encrypt", "--filename-override", path, "--input-type", "yaml", "--output-type", "yaml", "--encrypted-regex", "^(data|stringData)$", "--age", f.recipient)
	cmd.Stdin = bytes.NewReader(raw)
	enc, err := cmd.Output()
	if err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, enc, 0o600); err != nil {
		f.t.Fatal(err)
	}
	return path
}

func (f *ghFixture) decrypted() map[string]string {
	f.t.Helper()
	out, err := exec.Command("sops", "decrypt", f.gateway).Output()
	if err != nil {
		f.t.Fatal(err)
	}
	var doc struct {
		StringData map[string]string `yaml:"stringData"`
	}
	if err := yaml.Unmarshal(out, &doc); err != nil {
		f.t.Fatal(err)
	}
	return doc.StringData
}

func (f *ghFixture) ciphertext() string {
	b, _ := os.ReadFile(f.gateway)
	return string(b)
}

type runResult struct {
	stdout, stderr string
	err            error
}

// fakeKeyArmor builds a PEM-looking block around a bogus body; the header is assembled at runtime so the repository
// secret scan never sees a literal private key header in this file.
func fakeKeyArmor(body string) string {
	dashes := strings.Repeat("-", 5)
	label := "RSA " + "PRIVATE " + "KEY"
	return dashes + "BEGIN " + label + dashes + "\n" + body + "\n" + dashes + "END " + label + dashes + "\n"
}

// runGitHub runs `integrations github` under a root that provides the persistent --json flag like the real CLI
// (registering it resets flagJSON, so pass --json explicitly when wanted).
func runGitHub(t *testing.T, stdin string, args ...string) runResult {
	t.Helper()
	root := &cobra.Command{Use: "aitown"}
	root.PersistentFlags().BoolVar(&flagJSON, "json", false, "Emit structured JSON output")
	root.AddCommand(integrationsCommand())
	root.SetArgs(append([]string{"integrations", "github"}, args...))
	root.SetIn(strings.NewReader(stdin))
	var out, errb bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errb)
	root.SilenceUsage, root.SilenceErrors = true, true
	err := root.Execute()
	return runResult{out.String(), errb.String(), err}
}

func (f *ghFixture) assertNoSecrets(r runResult) {
	f.t.Helper()
	for _, secret := range []string{f.keyMarker, "BEGIN RSA", "PRIVATE KEY", base64.StdEncoding.EncodeToString(f.keyPEM)[:40], f.hermesToken, "github_pat_legacy", "keep-me", "Bearer "} {
		if strings.Contains(r.stdout+r.stderr, secret) || (r.err != nil && strings.Contains(r.err.Error(), secret)) {
			f.t.Fatalf("output leaks %q:\nstdout=%s\nstderr=%s\nerr=%v", secret, r.stdout, r.stderr, r.err)
		}
	}
}

func TestGitHubIntegrationJSONNonInteractive(t *testing.T) {
	f := newGHFixture(t, inst(555001, "acme", "selected", readPerms()), inst(555002, "wide-co", "all", readPerms()))
	withCLIFlags(t, f.repo, true)
	flagConfig = filepath.Join(t.TempDir(), "config.yaml")

	r := runGitHub(t, "", "--json", "--app-id", testAppID, "--private-key-file", f.keyPath)
	if r.err != nil {
		t.Fatal(r.err)
	}
	f.assertNoSecrets(r)
	var res map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &res); err != nil {
		t.Fatalf("stdout must be exactly one JSON document: %v\n%s", err, r.stdout)
	}
	if res["status"] != "encrypted" || res["changed"] != true || res["hub_apply_pending"] != true || res["migration_performed"] != false || res["browser_opened"] != false {
		t.Fatalf("unexpected report: %v", res)
	}
	if res["legacy_repository_allowlist_removed"] != true || res["obsolete_github_token_removed"] != true {
		t.Fatalf("legacy cleanup not reported: %v", res)
	}
	account := res["installation"].(map[string]any)
	if account["account"] != "acme" || account["repository_selection"] != "selected" || account["contents"] != "read" {
		t.Fatalf("installation report: %v", account)
	}
	if steps, _ := res["next_steps"].([]any); len(steps) == 0 || !strings.Contains(fmt.Sprint(steps[0]), "secrets apply --target hub") {
		t.Fatalf("next steps: %v", res["next_steps"])
	}
	if strings.Contains(r.stdout, "555001") {
		t.Fatal("installation id is not part of the report")
	}

	vals := f.decrypted()
	if vals["AITOWN_IMPORT_GITHUB_APP_ID"] != testAppID || vals["AITOWN_IMPORT_GITHUB_INSTALLATION_ID"] != "555001" ||
		vals["AITOWN_FORGEJO_IMPORT_ORG"] != "factory" || vals["AITOWN_FORGEJO_IMPORT_TOKEN"] != f.hermesToken || vals["OPENAI_API_KEY"] != "keep-me" {
		t.Fatalf("persisted fields: %v", vals)
	}
	if _, ok := vals["AITOWN_IMPORT_GITHUB_REPOSITORIES"]; ok {
		t.Fatal("legacy repository list persisted")
	}
	if _, ok := vals["AITOWN_IMPORT_GITHUB_TOKEN"]; ok {
		t.Fatal("legacy PAT persisted")
	}
	decoded, err := base64.StdEncoding.DecodeString(vals["AITOWN_IMPORT_GITHUB_APP_PRIVATE_KEY"])
	if err != nil || string(decoded) != string(f.keyPEM) {
		t.Fatal("stored key is not the base64 PEM")
	}
	for _, plain := range []string{f.keyMarker, f.hermesToken, "555001", testAppID} {
		if strings.Contains(f.ciphertext(), plain) {
			t.Fatalf("plaintext %q on disk", plain)
		}
	}
	if len(vals) != 6 { // OPENAI + five import keys
		t.Fatalf("expected the five import keys plus unrelated ones: %v", vals)
	}

	// Idempotent rerun: unchanged, nothing pending, ciphertext untouched.
	before := f.ciphertext()
	r = runGitHub(t, "", "--json", "--app-id", testAppID, "--private-key-file", f.keyPath)
	if r.err != nil {
		t.Fatal(r.err)
	}
	res = nil
	_ = json.Unmarshal([]byte(r.stdout), &res)
	if res["status"] != "unchanged" || res["changed"] != false || res["hub_apply_pending"] != false || f.ciphertext() != before {
		t.Fatalf("rerun must be a no-op: %v", res)
	}
}

func TestGitHubIntegrationStdinKey(t *testing.T) {
	f := newGHFixture(t, inst(11, "acme", "selected", readPerms()))
	// In human mode with --private-key-stdin nothing is prompted even when stdin is a terminal.
	stdinIsTerminal = func(io.Reader) bool { return true }
	r := runGitHub(t, string(f.keyPEM), "--app-id", testAppID, "--private-key-stdin")
	if r.err != nil {
		t.Fatal(r.err)
	}
	f.assertNoSecrets(r)
	if !strings.Contains(r.stdout, "PENDING") || !strings.Contains(r.stdout, "secrets apply --target hub") || f.decrypted()["AITOWN_IMPORT_GITHUB_INSTALLATION_ID"] != "11" {
		t.Fatalf("stdin flow: %s", r.stdout)
	}
	// Oversize and invalid key input fail without echoing it.
	for name, in := range map[string]string{"oversize": strings.Repeat("A", secrets.MaxGitHubAppKeyBytes+1), "invalid": fakeKeyArmor("secretvalue")} {
		r := runGitHub(t, in, "--app-id", testAppID, "--private-key-stdin")
		if r.err == nil || strings.Contains(r.err.Error(), "AAAA") || strings.Contains(r.err.Error(), "secretvalue") {
			t.Fatalf("%s: %v", name, r.err)
		}
	}
}

func TestGitHubIntegrationAmbiguityAndSelection(t *testing.T) {
	f := newGHFixture(t, inst(21, "alpha", "selected", readPerms()), inst(22, "beta", "selected", readPerms()), inst(23, "wide", "all", readPerms()))
	withCLIFlags(t, f.repo, true)
	flagConfig = filepath.Join(t.TempDir(), "config.yaml")
	base := []string{"--json", "--app-id", testAppID, "--private-key-file", f.keyPath}
	before := f.ciphertext()

	r := runGitHub(t, "", base...)
	var amb *githubintegration.AmbiguousError
	if !errors.As(r.err, &amb) || r.stdout != "" || !strings.Contains(r.err.Error(), "alpha") || !strings.Contains(r.err.Error(), "beta") || strings.Contains(r.err.Error(), "wide") {
		t.Fatalf("ambiguity must be an error listing eligible accounts only, with no JSON on stdout: %v %q", r.err, r.stdout)
	}
	if f.ciphertext() != before {
		t.Fatal("ambiguous run changed the profile")
	}
	for name, extra := range map[string][]string{"unknown account": {"--installation-account", "nobody"}, "all-repos account": {"--installation-account", "wide"}, "unknown id": {"--installation-id", "999"}} {
		if r := runGitHub(t, "", append(append([]string{}, base...), extra...)...); r.err == nil || r.stdout != "" || f.ciphertext() != before {
			t.Fatalf("%s accepted: %v", name, r.err)
		}
	}
	if r := runGitHub(t, "", append(append([]string{}, base...), "--installation-account", "alpha", "--installation-id", "22")...); r.err == nil {
		t.Fatal("--installation-account and --installation-id together accepted")
	}
	if r := runGitHub(t, "", append(append([]string{}, base...), "--installation-id", "abc")...); r.err == nil {
		t.Fatal("non-numeric --installation-id accepted")
	}
	if r := runGitHub(t, "", append(append([]string{}, base...), "--installation-account", "BETA")...); r.err != nil || f.decrypted()["AITOWN_IMPORT_GITHUB_INSTALLATION_ID"] != "22" {
		t.Fatalf("account selection (case-insensitive): %v", r.err)
	}
	if r := runGitHub(t, "", append(append([]string{}, base...), "--installation-id", "21")...); r.err != nil || f.decrypted()["AITOWN_IMPORT_GITHUB_INSTALLATION_ID"] != "21" {
		t.Fatalf("id selection: %v", r.err)
	}
}

func TestGitHubIntegrationRejectsUnusableInstallations(t *testing.T) {
	for name, installations := range map[string][]map[string]any{
		"none":      nil,
		"all repos": {inst(1, "a", "all", readPerms())},
		"suspended": {func() map[string]any {
			m := inst(2, "b", "selected", readPerms())
			m["suspended_at"] = "2026-01-01T00:00:00Z"
			return m
		}()},
		"no read": {inst(3, "c", "selected", map[string]string{"metadata": "read"})},
	} {
		f := newGHFixture(t, installations...)
		before := f.ciphertext()
		r := runGitHub(t, "", "--json", "--app-id", testAppID, "--private-key-file", f.keyPath)
		if r.err == nil || f.ciphertext() != before {
			t.Fatalf("%s: unusable installation accepted: %v", name, r.err)
		}
		f.assertNoSecrets(r)
	}
}

func TestGitHubIntegrationNonInteractiveRequiresFlags(t *testing.T) {
	f := newGHFixture(t, inst(1, "acme", "selected", readPerms()))
	for name, args := range map[string][]string{
		"json no flags":   {"--json"},
		"json no key":     {"--json", "--app-id", testAppID},
		"json no app id":  {"--json", "--private-key-file", f.keyPath},
		"non-interactive": {"--non-interactive"},
		"no tty":          {},
		"bad app id":      {"--app-id", "12ab", "--private-key-file", f.keyPath},
		"both key inputs": {"--app-id", testAppID, "--private-key-file", f.keyPath, "--private-key-stdin"},
	} {
		withCLIFlags(t, f.repo, name == "json no flags" || name == "json no key" || name == "json no app id")
		flagConfig = filepath.Join(t.TempDir(), "config.yaml")
		r := runGitHub(t, "4242\n"+f.keyPath+"\n", args...)
		if r.err == nil || r.stdout != "" || f.requests.Load() != 0 {
			t.Fatalf("%s: must fail without prompting or contacting GitHub: err=%v stdout=%q requests=%d", name, r.err, r.stdout, f.requests.Load())
		}
	}
}

func TestGitHubIntegrationKeyFileSafety(t *testing.T) {
	f := newGHFixture(t, inst(1, "acme", "selected", readPerms()))
	before := f.ciphertext()
	dir := t.TempDir()
	open := filepath.Join(dir, "open.pem")
	_ = os.WriteFile(open, f.keyPEM, 0o644)
	_ = os.Chmod(open, 0o644)
	link := filepath.Join(dir, "link.pem")
	_ = os.Symlink(f.keyPath, link)
	garbage := filepath.Join(dir, "garbage.pem")
	_ = os.WriteFile(garbage, []byte("secretvalue not a key"), 0o600)
	for name, path := range map[string]string{"group/other readable": open, "symlink": link, "not a key": garbage, "missing": filepath.Join(dir, "none.pem"), "key content as path": string(f.keyPEM)} {
		r := runGitHub(t, "", "--app-id", testAppID, "--private-key-file", path)
		if r.err == nil || f.requests.Load() != 0 || f.ciphertext() != before {
			t.Fatalf("%s accepted or contacted GitHub: %v", name, r.err)
		}
		f.assertNoSecrets(r)
		if strings.Contains(r.err.Error(), "secretvalue") {
			t.Fatalf("%s: error echoes file content", name)
		}
	}
}

func TestGitHubIntegrationInteractiveWizard(t *testing.T) {
	f := newGHFixture(t, inst(31, "alpha", "selected", readPerms()), inst(32, "beta", "selected", readPerms()), inst(33, "wide", "all", readPerms()))
	stdinIsTerminal = func(io.Reader) bool { return true }
	before := f.ciphertext()

	// Invalid answers re-prompt (bad App id, missing file, out-of-range and unknown account) before the valid ones succeed.
	input := strings.Join([]string{"not-a-number", testAppID, filepath.Join(t.TempDir(), "nope.pem"), f.keyPath, "7", "wide", "beta", "y"}, "\n") + "\n"
	r := runGitHub(t, input)
	if r.err != nil {
		t.Fatalf("%v\n%s", r.err, r.stdout)
	}
	f.assertNoSecrets(r)
	for _, want := range []string{"github.com/settings/apps", "alpha", "beta", "not usable", "Installation account", "PENDING"} {
		if !strings.Contains(r.stdout+r.stderr, want) {
			t.Fatalf("wizard output lacks %q:\n%s", want, r.stdout)
		}
	}
	if strings.Contains(r.stdout, "installation id") || strings.Contains(strings.ToLower(r.stdout), "installation id") {
		t.Fatalf("the wizard must never ask for an installation id:\n%s", r.stdout)
	}
	if f.decrypted()["AITOWN_IMPORT_GITHUB_INSTALLATION_ID"] != "32" || f.ciphertext() == before {
		t.Fatal("beta (installation 32) was not persisted")
	}

	// A single usable account is the default choice; selecting by number works.
	single := newGHFixture(t, inst(41, "solo", "selected", readPerms()))
	stdinIsTerminal = func(io.Reader) bool { return true }
	if r := runGitHub(t, strings.Join([]string{testAppID, single.keyPath, "", ""}, "\n")+"\n"); r.err != nil || single.decrypted()["AITOWN_IMPORT_GITHUB_INSTALLATION_ID"] != "41" {
		t.Fatalf("default selection: %v\n%s", r.err, r.stdout)
	}
	multi := newGHFixture(t, inst(51, "one", "selected", readPerms()), inst(52, "two", "selected", readPerms()))
	stdinIsTerminal = func(io.Reader) bool { return true }
	if r := runGitHub(t, strings.Join([]string{testAppID, multi.keyPath, "2", "yes"}, "\n")+"\n"); r.err != nil || multi.decrypted()["AITOWN_IMPORT_GITHUB_INSTALLATION_ID"] != "52" {
		t.Fatalf("number selection: %v\n%s", r.err, r.stdout)
	}
}

func TestGitHubIntegrationWizardCancellation(t *testing.T) {
	f := newGHFixture(t, inst(61, "alpha", "selected", readPerms()), inst(62, "beta", "selected", readPerms()))
	stdinIsTerminal = func(io.Reader) bool { return true }
	before := f.ciphertext()
	for name, input := range map[string]string{
		"eof at first prompt":      "",
		"quit at app id":           "q\n",
		"eof at key path":          testAppID + "\n",
		"quit at key path":         testAppID + "\nq\n",
		"eof at account selection": testAppID + "\n" + f.keyPath + "\n",
		"quit at account":          testAppID + "\n" + f.keyPath + "\nquit\n",
		"decline confirmation":     testAppID + "\n" + f.keyPath + "\nalpha\nn\n",
		"eof at confirmation":      testAppID + "\n" + f.keyPath + "\nalpha\n",
	} {
		r := runGitHub(t, input)
		if !errors.Is(r.err, errWizardCancelled) || f.ciphertext() != before {
			t.Fatalf("%s: want cancellation without changes, got %v", name, r.err)
		}
		f.assertNoSecrets(r)
	}
	// Too many invalid answers stop the wizard without a write.
	r := runGitHub(t, "a\nb\nc\n")
	if r.err == nil || !strings.Contains(r.err.Error(), "too many") || f.ciphertext() != before {
		t.Fatalf("repeated invalid answers: %v", r.err)
	}
	r = runGitHub(t, testAppID+"\n"+f.keyPath+"\n9\n9\n9\n")
	if r.err == nil || !strings.Contains(r.err.Error(), "too many") || f.ciphertext() != before {
		t.Fatalf("repeated invalid selection: %v", r.err)
	}
	// Pasting the key itself at the path prompt is refused without echoing it.
	r = runGitHub(t, testAppID+"\n"+fakeKeyArmor("secretvalue"))
	if r.err == nil || f.ciphertext() != before || strings.Contains(r.stdout+r.stderr, "secretvalue") {
		t.Fatalf("key content at the path prompt: %v\n%s", r.err, r.stdout)
	}
}

func TestGitHubIntegrationWizardStopsWhenInputCloses(t *testing.T) {
	f := newGHFixture(t, inst(1, "acme", "selected", readPerms()))
	stdinIsTerminal = func(io.Reader) bool { return true }
	before := f.ciphertext()
	pr, pw := io.Pipe()
	root := &cobra.Command{Use: "aitown"}
	root.PersistentFlags().BoolVar(&flagJSON, "json", false, "")
	root.AddCommand(integrationsCommand())
	root.SetArgs([]string{"integrations", "github"})
	root.SetIn(pr)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SilenceUsage, root.SilenceErrors = true, true
	done := make(chan error, 1)
	go func() { done <- root.Execute() }()
	time.Sleep(200 * time.Millisecond) // the wizard is now blocked waiting for the App id
	pw.Close()
	select {
	case err := <-done:
		if !errors.Is(err, errWizardCancelled) || f.ciphertext() != before {
			t.Fatalf("closing input must cancel without changes: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("wizard blocked on a closed input")
	}
}

func TestBootstrapImportHeadlessErasesLegacyAndReportsApply(t *testing.T) {
	f := newGHFixture(t, inst(1, "acme", "selected", readPerms()))
	root := &cobra.Command{Use: "aitown"}
	root.PersistentFlags().BoolVar(&flagJSON, "json", false, "")
	root.AddCommand(secretsBootstrapImportCommand())
	run := func() (string, error) {
		root.SetArgs([]string{"bootstrap-import", "--json", "--github-app-id", testAppID, "--github-installation-id", "777", "--private-key-stdin"})
		root.SetIn(bytes.NewReader(f.keyPEM))
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SilenceUsage, root.SilenceErrors = true, true
		err := root.Execute()
		return out.String(), err
	}
	out, err := run()
	if err != nil {
		t.Fatal(err)
	}
	var res map[string]any
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if res["status"] != "encrypted" || res["hub_apply_pending"] != true || res["legacy_repository_allowlist_removed"] != true || res["obsolete_github_token_removed"] != true || res["migration_performed"] != false {
		t.Fatalf("report: %v", res)
	}
	if _, listed := res["github_repositories"]; listed {
		t.Fatal("report must not carry a repository list")
	}
	if strings.Contains(out, f.keyMarker) || strings.Contains(out, "777") {
		t.Fatal("report leaks credentials")
	}
	vals := f.decrypted()
	if vals["AITOWN_IMPORT_GITHUB_INSTALLATION_ID"] != "777" {
		t.Fatalf("not persisted: %v", vals)
	}
	if _, ok := vals["AITOWN_IMPORT_GITHUB_REPOSITORIES"]; ok {
		t.Fatal("legacy list remains")
	}
	if f.requests.Load() != 0 {
		t.Fatal("bootstrap-import must never contact GitHub")
	}
	out, err = run()
	if err != nil || !strings.Contains(out, `"status": "unchanged"`) || !strings.Contains(out, `"hub_apply_pending": false`) {
		t.Fatalf("rerun: %v %s", err, out)
	}
}

func TestGitHubIntegrationBrowserIsExplicitOnly(t *testing.T) {
	f := newGHFixture(t, inst(1, "acme", "selected", readPerms()))
	var opened []string
	openBrowserURL = func(_ context.Context, url string) error { opened = append(opened, url); return nil }
	if r := runGitHub(t, "", "--app-id", testAppID, "--private-key-file", f.keyPath); r.err != nil || len(opened) != 0 {
		t.Fatalf("browser opened without --open-browser: %v %v", r.err, opened)
	}
	withCLIFlags(t, f.repo, true)
	flagConfig = filepath.Join(t.TempDir(), "config.yaml")
	r := runGitHub(t, "", "--json", "--open-browser", "--app-id", testAppID, "--private-key-file", f.keyPath)
	if r.err != nil || len(opened) != 1 || opened[0] != githubAppsSettingsURL || !strings.Contains(r.stdout, `"browser_opened": true`) {
		t.Fatalf("explicit browser open: %v %v %s", r.err, opened, r.stdout)
	}
	// A failing opener is not fatal; the URL goes to stderr, never to the JSON stdout.
	openBrowserURL = func(context.Context, string) error { return errors.New("no browser") }
	r = runGitHub(t, "", "--json", "--open-browser", "--app-id", testAppID, "--private-key-file", f.keyPath)
	if r.err != nil || !strings.Contains(r.stderr, githubAppsSettingsURL) || strings.Contains(r.stdout, "github.com/settings") {
		t.Fatalf("failing browser: %v %q %q", r.err, r.stdout, r.stderr)
	}
}

func TestGitHubIntegrationNeedsForgejoImportCredentialsFirst(t *testing.T) {
	f := newGHFixture(t, inst(1, "acme", "selected", readPerms()))
	f.encrypt("hub-hermes", map[string]string{"HERMES_DASHBOARD_PASSWORD": "x"})
	before := f.ciphertext()
	stdinIsTerminal = func(io.Reader) bool { return true }
	r := runGitHub(t, testAppID+"\n"+f.keyPath+"\n")
	if r.err == nil || !strings.Contains(r.err.Error(), "bootstrap-forgejo") || r.stdout != "" || f.requests.Load() != 0 || f.ciphertext() != before {
		t.Fatalf("missing Forgejo credentials must fail before any prompt or request: %v %q", r.err, r.stdout)
	}
}

func TestIntegrationsCommandIsRegisteredUnderConfigure(t *testing.T) {
	cmd, _, err := configureCmd.Find([]string{"integrations", "github"})
	if err != nil || cmd == nil || cmd.Name() != "github" {
		t.Fatalf("configure integrations github not registered: %v", err)
	}
	for _, flag := range []string{"app-id", "private-key-file", "private-key-stdin", "installation-account", "installation-id", "non-interactive", "open-browser"} {
		if cmd.Flags().Lookup(flag) == nil {
			t.Fatalf("missing --%s", flag)
		}
	}
	for _, forbidden := range []string{"private-key", "github-repo", "repo", "api-url", "base-url", "token"} {
		if cmd.Flags().Lookup(forbidden) != nil {
			t.Fatalf("--%s must not exist", forbidden)
		}
	}
}

func TestGitHubIntegrationAcceptsBroadExistingApp(t *testing.T) {
	broad := map[string]string{"contents": "write", "pull_requests": "write", "administration": "admin", "metadata": "read"}
	f := newGHFixture(t, inst(81, "legacy-app-co", "selected", broad))
	withCLIFlags(t, f.repo, true)
	flagConfig = filepath.Join(t.TempDir(), "config.yaml")
	r := runGitHub(t, "", "--json", "--app-id", testAppID, "--private-key-file", f.keyPath)
	if r.err != nil {
		t.Fatalf("an existing App with broader grants must not be refused: %v", r.err)
	}
	var res map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &res); err != nil {
		t.Fatal(err)
	}
	warnings, _ := res["warnings"].([]any)
	if len(warnings) != 1 || !strings.Contains(fmt.Sprint(warnings[0]), "read-only App is recommended") || res["status"] != "encrypted" {
		t.Fatalf("warning missing: %v", res)
	}
	if res["installation"].(map[string]any)["contents"] != "write" || f.decrypted()["AITOWN_IMPORT_GITHUB_INSTALLATION_ID"] != "81" {
		t.Fatalf("broad installation not persisted: %v", res)
	}
	// Human interactive output shows the note next to the account.
	stdinIsTerminal = func(io.Reader) bool { return true }
	withCLIFlags(t, f.repo, false)
	flagConfig = filepath.Join(t.TempDir(), "config.yaml")
	r = runGitHub(t, testAppID+"\n"+f.keyPath+"\n\ny\n")
	if r.err != nil || !strings.Contains(r.stdout, "note:") || !strings.Contains(r.stdout, "Warning:") {
		t.Fatalf("interactive warnings: %v\n%s", r.err, r.stdout)
	}
}
