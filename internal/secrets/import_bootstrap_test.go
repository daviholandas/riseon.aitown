package secrets

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func testRSAKey(t *testing.T, bits int) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func pkcs1PEM(key *rsa.PrivateKey) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
}

func pkcs8PEM(t *testing.T, key *rsa.PrivateKey) []byte {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

func importFields(encodedKey string) map[string]string {
	return map[string]string{
		importAppIDKey: "123456", importInstallationIDKey: "7890123", importAppPrivateKeyKey: encodedKey,
		importRepositoriesKey: "owner/project", importTokenKey: strings.Repeat("b", 40), importOrgKey: "factory",
	}
}

func TestPrivateImportCredentialBoundary(t *testing.T) {
	encodedKey := base64.StdEncoding.EncodeToString(pkcs1PEM(testRSAKey(t, 2048)))
	fields := importFields(encodedKey)
	raw, _ := yaml.Marshal(map[string]any{"stringData": fields})
	env, err := HermesGatewayEnv(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(env, "AITOWN_FORGEJO_IMPORT_GATEWAY_URL="+CredentialGatewayURL+"/forgejo-import\n") {
		t.Fatal("gateway URL missing")
	}
	for _, value := range []string{encodedKey, fields[importTokenKey], "owner/project", "123456", "7890123", "GITHUB_APP", "GITHUB_INSTALLATION", "IMPORT_GITHUB", "AITOWN_FORGEJO_IMPORT_TOKEN=", "AITOWN_FORGEJO_IMPORT_ORG="} {
		if strings.Contains(env, value) {
			t.Fatalf("source or importer credential/policy %q reached Hermes", value)
		}
	}
	for _, key := range sortedKeys(importBindings) {
		if _, wizard := gatewayBindings[key]; wizard {
			t.Fatalf("%s must not be prompted by the setup wizard", key)
		}
		for _, name := range GatewayCredentialNames() {
			if name == key {
				t.Fatalf("%s listed as a wizard credential", key)
			}
		}
	}
	// Any partial configuration fails closed, whichever field is missing.
	for _, key := range sortedKeys(importBindings) {
		partial := importFields(encodedKey)
		delete(partial, key)
		raw, _ = yaml.Marshal(map[string]any{"stringData": partial})
		if _, err := HermesGatewayEnv(string(raw)); err == nil || !strings.Contains(err.Error(), key) {
			t.Fatalf("partial import configuration without %s must fail closed: %v", key, err)
		}
	}
	// Unconfigured imports derive nothing.
	raw, _ = yaml.Marshal(map[string]any{"stringData": map[string]string{"OPENAI_API_KEY": "sk"}})
	env, err = HermesGatewayEnv(string(raw))
	if err != nil || strings.Contains(env, "IMPORT") {
		t.Fatalf("import URL derived without configuration: %v %q", err, env)
	}
}

func TestObsoleteGitHubTokenIsRejected(t *testing.T) {
	encodedKey := base64.StdEncoding.EncodeToString(pkcs1PEM(testRSAKey(t, 2048)))
	secret := "github_pat_" + strings.Repeat("x", 40)
	for name, fields := range map[string]map[string]string{
		"alone": {obsoleteImportGitHubTokenKey: secret},
		"with app": func() map[string]string {
			f := importFields(encodedKey)
			f[obsoleteImportGitHubTokenKey] = secret
			return f
		}(),
		"blank pat key": {obsoleteImportGitHubTokenKey: ""},
	} {
		raw, _ := yaml.Marshal(map[string]any{"stringData": fields})
		env, err := HermesGatewayEnv(string(raw))
		if err == nil || !strings.Contains(err.Error(), obsoleteImportGitHubTokenKey) || strings.Contains(err.Error(), secret) || env != "" {
			t.Fatalf("%s: obsolete PAT config must fail without fallback or leak: %v", name, err)
		}
	}
}

func TestParseGitHubAppPrivateKey(t *testing.T) {
	key := testRSAKey(t, 2048)
	for name, raw := range map[string][]byte{"pkcs1": pkcs1PEM(key), "pkcs8": pkcs8PEM(t, key), "padded": append(append([]byte("\n  "), pkcs1PEM(key)...), "\n\n"...)} {
		encoded, err := ParseGitHubAppPrivateKey(raw)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			t.Fatal(err)
		}
		block, _ := pem.Decode(decoded)
		if block == nil || len(block.Headers) != 0 {
			t.Fatalf("%s: stored value is not base64 PEM", name)
		}
	}
	small := testRSAKey(t, 1024)
	ecKey := func() []byte {
		der, _ := x509.MarshalPKCS8PrivateKey(mustECDSA(t))
		return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	}()
	good := pkcs1PEM(key)
	for name, raw := range map[string][]byte{
		"empty": nil, "garbage": []byte("not a key"), "small pkcs1": pkcs1PEM(small), "small pkcs8": pkcs8PEM(t, small),
		"ecdsa": ecKey, "certificate": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("x")}),
		"encrypted": pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Headers: map[string]string{"Proc-Type": "4,ENCRYPTED", "DEK-Info": "AES-128-CBC,00"}, Bytes: []byte("x")}),
		"trailing":  append(append([]byte{}, good...), pkcs1PEM(key)...), "trailing text": append(append([]byte{}, good...), "extra"...),
		"oversize": append(append([]byte{}, good...), []byte(strings.Repeat(" ", MaxGitHubAppKeyBytes))...),
	} {
		encoded, err := ParseGitHubAppPrivateKey(raw)
		if err == nil || encoded != "" {
			t.Fatalf("%s accepted", name)
		}
		for _, leak := range []string{"extra", "asn1", "x509", "garbage", "Proc-Type"} {
			if strings.Contains(err.Error(), leak) {
				t.Fatalf("%s: error leaks %q: %v", name, leak, err)
			}
		}
	}
	if _, err := ParseGitHubAppPrivateKey(append(append([]byte{}, good...), []byte(strings.Repeat(" ", MaxGitHubAppKeyBytes-len(good)))...)); err != nil {
		t.Fatalf("exactly 64 KiB must be accepted: %v", err)
	}
}

func TestMandatoryDeniedImportRepositories(t *testing.T) {
	for _, name := range []string{"riseon.aitown", "Riseon.AiTown", "any/riseon.aitown", "ACME/RISEON.AITOWNVPS", "x/riseon.governance-hermes-plugin", "riseon.governance-hermes-plugin", ""} {
		if !IsDeniedImportRepository(name) {
			t.Fatalf("%q must be denied", name)
		}
	}
	for _, name := range []string{"acme/widget", "acme/riseon.aitown.docs", "riseon/aitown"} {
		if IsDeniedImportRepository(name) {
			t.Fatalf("%q must be allowed", name)
		}
	}
	for _, repos := range [][]string{{"owner/Riseon.AitownVps"}, {"owner/ok", "owner/riseon.aitown"}, {"o/RISEON.governance-hermes-plugin"}} {
		if _, err := NormalizeImportRepositories(repos); err == nil {
			t.Fatalf("%v accepted", repos)
		}
	}
	names, err := NormalizeImportRepositories([]string{"Owner/Project", "owner/project", "b/a"})
	if err != nil || strings.Join(names, ",") != "b/a,owner/project" {
		t.Fatalf("normalize: %v %v", names, err)
	}
}

func TestImportRepositoryPolicyMatchesGatewayLimits(t *testing.T) {
	for _, name := range []string{"owner_name/project", "_owner/project", strings.Repeat("a", 40) + "/project", "owner/."} {
		if _, err := NormalizeImportRepositories([]string{name}); err == nil {
			t.Fatal("repository outside gateway syntax accepted")
		}
	}
	var repos []string
	for i := 0; i < 256; i++ {
		repos = append(repos, fmt.Sprintf("owner/project-%d", i))
	}
	if _, err := NormalizeImportRepositories(repos); err != nil {
		t.Fatal(err)
	}
	if _, err := NormalizeImportRepositories(append(repos, "owner/extra")); err == nil {
		t.Fatal("repository list larger than gateway capacity accepted")
	}
}

func TestBootstrapImportRejectsBadInputBeforeAnyIO(t *testing.T) {
	pemKey := pkcs1PEM(testRSAKey(t, 2048))
	ok := ImportBootstrapInput{AppID: "1", InstallationID: "2", Repositories: []string{"o/r"}, PrivateKeyPEM: pemKey}
	for name, mutate := range map[string]func(*ImportBootstrapInput){
		"zero app id": func(i *ImportBootstrapInput) { i.AppID = "0" }, "text app id": func(i *ImportBootstrapInput) { i.AppID = "abc" },
		"empty installation": func(i *ImportBootstrapInput) { i.InstallationID = "" }, "signed installation": func(i *ImportBootstrapInput) { i.InstallationID = "-5" },
		"huge id":  func(i *ImportBootstrapInput) { i.AppID = strings.Repeat("9", 30) },
		"no repos": func(i *ImportBootstrapInput) { i.Repositories = nil }, "wildcard": func(i *ImportBootstrapInput) { i.Repositories = []string{"o/*"} },
		"url": func(i *ImportBootstrapInput) { i.Repositories = []string{"https://github.com/o/r"} }, "git": func(i *ImportBootstrapInput) { i.Repositories = []string{"o/r.git"} },
		"denied": func(i *ImportBootstrapInput) { i.Repositories = []string{"o/riseon.aitown"} }, "no key": func(i *ImportBootstrapInput) { i.PrivateKeyPEM = nil },
	} {
		in := ok
		mutate(&in)
		// A nonexistent repository root proves validation happens before any profile is read.
		if _, err := BootstrapImport(context.Background(), nil, filepath.Join(t.TempDir(), "missing"), in); err == nil || strings.Contains(err.Error(), "profile") {
			t.Fatalf("%s: expected input validation error, got %v", name, err)
		}
	}
}

func TestBootstrapImportRealSops(t *testing.T) {
	for _, bin := range []string{"sops", "age-keygen"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " unavailable")
		}
	}
	keyFile := filepath.Join(t.TempDir(), "keys.txt")
	out, err := exec.Command("age-keygen", "-o", keyFile).CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	recipient := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(out)), "Public key: "))
	t.Setenv("SOPS_AGE_KEY_FILE", keyFile)
	repo := setupPrepareRepo(t)
	write := func(name string, fields map[string]string) string {
		path := filepath.Join(repo, "secrets", name+".sops.yaml")
		raw, _ := yaml.Marshal(map[string]any{"apiVersion": "v1", "kind": "Secret", "stringData": fields})
		enc, _, err := defaultRunner(context.Background(), "sops", []string{"encrypt", "--filename-override", path, "--input-type", "yaml", "--output-type", "yaml", "--encrypted-regex", "^(data|stringData)$", "--age", recipient}, strings.NewReader(string(raw)))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(enc), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	oldPAT := "github_pat_" + strings.Repeat("x", 40)
	gateway := write(CredentialGatewayProfile, map[string]string{"OPENAI_API_KEY": "keep-existing", obsoleteImportGitHubTokenKey: oldPAT})
	legacyData, _ := json.Marshal(map[string]string{
		obsoleteImportGitHubTokenKey: base64.StdEncoding.EncodeToString([]byte(oldPAT)),
		"FIRECRAWL_API_KEY":          base64.StdEncoding.EncodeToString([]byte("keep-data-value")),
	})
	if _, _, err := defaultRunner(context.Background(), "sops", []string{"set", "--value-stdin", gateway, `["data"]`}, bytes.NewReader(legacyData)); err != nil {
		t.Fatal(err)
	}
	hermesTok := strings.Repeat("b", 40)
	hermes := write("hub-hermes", map[string]string{importOrgKey: "factory", importTokenKey: hermesTok})
	hermesBefore, _ := os.ReadFile(hermes)
	read := func() map[string]string {
		t.Helper()
		plain, err := Decrypt(context.Background(), nil, gateway)
		if err != nil {
			t.Fatal(err)
		}
		vals, err := hubEnvMap(plain)
		if err != nil || vals == nil {
			t.Fatalf("gateway profile unreadable: %v", err)
		}
		return vals
	}
	firstKey := testRSAKey(t, 2048)
	firstPEM := pkcs1PEM(firstKey)
	pemMarker := base64.StdEncoding.EncodeToString(firstPEM)[:64]

	// An invalid request must leave the encrypted file byte-identical.
	snapshot, _ := os.ReadFile(gateway)
	bad := ImportBootstrapInput{AppID: "123456", InstallationID: "7890123", Repositories: []string{"owner/riseon.aitown"}, PrivateKeyPEM: firstPEM}
	if _, err := BootstrapImport(context.Background(), nil, repo, bad); err == nil {
		t.Fatal("denied repository accepted")
	}
	if after, _ := os.ReadFile(gateway); string(after) != string(snapshot) {
		t.Fatal("rejected bootstrap modified the profile")
	}

	// First bootstrap persists encrypted fields, preserves unrelated ones, erases the obsolete PAT.
	res, err := BootstrapImport(context.Background(), nil, repo, ImportBootstrapInput{AppID: "123456", InstallationID: "7890123", Repositories: []string{"Owner/Project", "owner/project", "Org/Other"}, PrivateKeyPEM: firstPEM})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(res.Repositories, ",") != "org/other,owner/project" || !res.ObsoleteTokenRemoved {
		t.Fatalf("unexpected result %+v", res)
	}
	if after, _ := os.ReadFile(hermes); string(after) != string(hermesBefore) {
		t.Fatal("Hermes credential profile changed")
	}
	encrypted, _ := os.ReadFile(gateway)
	for _, plain := range []string{oldPAT, "keep-existing", pemMarker, "123456", "7890123", "owner/project", hermesTok} {
		if strings.Contains(string(encrypted), plain) {
			t.Fatalf("plaintext %q written", plain)
		}
	}
	vals := read()
	if _, present := vals[obsoleteImportGitHubTokenKey]; present || vals["OPENAI_API_KEY"] != "keep-existing" || vals["FIRECRAWL_API_KEY"] != "keep-data-value" {
		t.Fatal("PAT not erased or unrelated field lost")
	}
	if vals[importAppIDKey] != "123456" || vals[importInstallationIDKey] != "7890123" || vals[importRepositoriesKey] != "org/other,owner/project" || vals[importOrgKey] != "factory" || vals[importTokenKey] != hermesTok {
		t.Fatalf("import fields not persisted: %v", vals)
	}
	decoded, err := base64.StdEncoding.DecodeString(vals[importAppPrivateKeyKey])
	if err != nil {
		t.Fatal("stored key is not base64")
	}
	if block, _ := pem.Decode(decoded); block == nil || string(decoded) != string(firstPEM) {
		t.Fatal("stored key is not the base64-encoded PEM")
	}

	// Reprovision: re-render the Hermes env from the persisted profile; only the fixed gateway URL is derived.
	plain, err := Decrypt(context.Background(), nil, gateway)
	if err != nil {
		t.Fatal(err)
	}
	env, err := HermesGatewayEnv(plain)
	if err != nil {
		t.Fatalf("persisted profile must render: %v", err)
	}
	if !strings.Contains(env, "AITOWN_FORGEJO_IMPORT_GATEWAY_URL="+CredentialGatewayURL+"/forgejo-import\n") || !strings.Contains(env, "OPENAI_API_KEY="+CredentialPlaceholder) {
		t.Fatalf("Hermes env incomplete: %q", env)
	}
	for _, secret := range []string{vals[importAppPrivateKeyKey], pemMarker, "123456", "7890123", hermesTok, "keep-existing", "owner/project"} {
		if strings.Contains(env, secret) {
			t.Fatalf("Hermes env leaks %q", secret)
		}
	}

	// Reprovision with a rotated key (PKCS#8), new ids and fewer repositories replaces every field idempotently.
	secondPEM := pkcs8PEM(t, testRSAKey(t, 3072))
	res, err = BootstrapImport(context.Background(), nil, repo, ImportBootstrapInput{AppID: "654321", InstallationID: "3210987", Repositories: []string{"owner/project"}, PrivateKeyPEM: secondPEM})
	if err != nil || res.ObsoleteTokenRemoved {
		t.Fatalf("rebootstrap: %+v %v", res, err)
	}
	vals = read()
	decoded, _ = base64.StdEncoding.DecodeString(vals[importAppPrivateKeyKey])
	if string(decoded) != string(secondPEM) || vals[importAppIDKey] != "654321" || vals[importInstallationIDKey] != "3210987" || vals[importRepositoriesKey] != "owner/project" || vals["OPENAI_API_KEY"] != "keep-existing" {
		t.Fatalf("reprovision did not replace fields: %v", vals)
	}
	if _, err := HermesGatewayEnv(mustDecrypt(t, gateway)); err != nil {
		t.Fatal(err)
	}
	// A leftover PAT in the profile (hand-edited) fails the Hermes derivation until bootstrap erases it.
	vals[obsoleteImportGitHubTokenKey] = oldPAT
	if err := updateEncryptedStringData(context.Background(), nil, gateway, vals); err != nil {
		t.Fatal(err)
	}
	if _, err := HermesGatewayEnv(mustDecrypt(t, gateway)); err == nil {
		t.Fatal("obsolete PAT must block the Hermes env")
	}
	if res, err = BootstrapImport(context.Background(), nil, repo, ImportBootstrapInput{AppID: "654321", InstallationID: "3210987", Repositories: []string{"owner/project"}, PrivateKeyPEM: secondPEM}); err != nil || !res.ObsoleteTokenRemoved {
		t.Fatalf("bootstrap must erase a leftover PAT: %+v %v", res, err)
	}
	if _, err := HermesGatewayEnv(mustDecrypt(t, gateway)); err != nil {
		t.Fatal(err)
	}
	report, _ := json.Marshal(res)
	for _, secret := range []string{oldPAT, pemMarker, "654321"} {
		if strings.Contains(string(report), secret) {
			t.Fatal("credential in report")
		}
	}
}

func mustDecrypt(t *testing.T, path string) string {
	t.Helper()
	plain, err := Decrypt(context.Background(), nil, path)
	if err != nil {
		t.Fatal(err)
	}
	return plain
}

func mustECDSA(t *testing.T) any {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}
