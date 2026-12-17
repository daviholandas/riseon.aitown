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
		importTokenKey: strings.Repeat("b", 40), importOrgKey: "factory",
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
	for _, value := range []string{encodedKey, fields[importTokenKey], "123456", "7890123", "GITHUB_APP", "GITHUB_INSTALLATION", "IMPORT_GITHUB", "AITOWN_FORGEJO_IMPORT_TOKEN=", "AITOWN_FORGEJO_IMPORT_ORG="} {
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

func TestLegacyRepositoryAllowlistIsRejected(t *testing.T) {
	encodedKey := base64.StdEncoding.EncodeToString(pkcs1PEM(testRSAKey(t, 2048)))
	for name, fields := range map[string]map[string]string{
		"alone": {legacyImportRepositoriesKey: "owner/project"},
		"with app": func() map[string]string {
			f := importFields(encodedKey)
			f[legacyImportRepositoriesKey] = "owner/project"
			return f
		}(),
		"blank": {legacyImportRepositoriesKey: ""},
	} {
		raw, _ := yaml.Marshal(map[string]any{"stringData": fields})
		env, err := HermesGatewayEnv(string(raw))
		if err == nil || !strings.Contains(err.Error(), legacyImportRepositoriesKey) || !strings.Contains(err.Error(), "integrations github") || env != "" {
			t.Fatalf("%s: legacy allowlist must fail closed with migration instructions: %v", name, err)
		}
	}
	// The same key supplied through `data` (base64) is rejected too.
	raw, _ := yaml.Marshal(map[string]any{"data": map[string]string{legacyImportRepositoriesKey: base64.StdEncoding.EncodeToString([]byte("owner/project"))}})
	if _, err := HermesGatewayEnv(string(raw)); err == nil {
		t.Fatal("legacy allowlist in data accepted")
	}
}

func TestImportGroupHasFiveKeysAndNoRepositoryList(t *testing.T) {
	keys := sortedKeys(importBindings)
	want := []string{importAppIDKey, importAppPrivateKeyKey, importInstallationIDKey, importOrgKey, importTokenKey}
	if len(keys) != 5 {
		t.Fatalf("import group must have exactly five keys, got %v", keys)
	}
	for _, k := range want {
		if _, ok := importBindings[k]; !ok {
			t.Fatalf("missing %s", k)
		}
	}
	if _, ok := importBindings[legacyImportRepositoriesKey]; ok {
		t.Fatal("legacy repository list must not be part of the group")
	}
}

func TestBootstrapImportRejectsBadInputBeforeAnyIO(t *testing.T) {
	pemKey := pkcs1PEM(testRSAKey(t, 2048))
	ok := ImportBootstrapInput{AppID: "1", InstallationID: "2", PrivateKeyPEM: pemKey}
	for name, mutate := range map[string]func(*ImportBootstrapInput){
		"zero app id": func(i *ImportBootstrapInput) { i.AppID = "0" }, "text app id": func(i *ImportBootstrapInput) { i.AppID = "abc" },
		"empty installation": func(i *ImportBootstrapInput) { i.InstallationID = "" }, "signed installation": func(i *ImportBootstrapInput) { i.InstallationID = "-5" },
		"huge id": func(i *ImportBootstrapInput) { i.AppID = strings.Repeat("9", 30) },
		"no key":  func(i *ImportBootstrapInput) { i.PrivateKeyPEM = nil },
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
	legacyList := "legacy-owner/legacy-repo"
	gateway := write(CredentialGatewayProfile, map[string]string{"OPENAI_API_KEY": "keep-existing", obsoleteImportGitHubTokenKey: oldPAT, legacyImportRepositoriesKey: legacyList})
	legacyData, _ := json.Marshal(map[string]string{
		obsoleteImportGitHubTokenKey: base64.StdEncoding.EncodeToString([]byte(oldPAT)),
		legacyImportRepositoriesKey:  base64.StdEncoding.EncodeToString([]byte(legacyList)),
		"FIRECRAWL_API_KEY":          base64.StdEncoding.EncodeToString([]byte("keep-data-value")),
	})
	if _, _, err := defaultRunner(context.Background(), "sops", []string{"set", "--value-stdin", gateway, `["data"]`}, bytes.NewReader(legacyData)); err != nil {
		t.Fatal(err)
	}
	// Before bootstrap the legacy PAT and allowlist block the Hermes derivation.
	if _, err := HermesGatewayEnv(mustDecrypt(t, gateway)); err == nil {
		t.Fatal("legacy keys must block the Hermes env until bootstrap erases them")
	}
	hermesTok := strings.Repeat("b", 40)
	hermes := write("hub-hermes", map[string]string{importOrgKey: "factory", importTokenKey: hermesTok})
	hermesBefore, _ := os.ReadFile(hermes)
	read := func() map[string]string {
		t.Helper()
		vals, err := hubEnvMap(mustDecrypt(t, gateway))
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
	if _, err := BootstrapImport(context.Background(), nil, repo, ImportBootstrapInput{AppID: "abc", InstallationID: "7890123", PrivateKeyPEM: firstPEM}); err == nil {
		t.Fatal("non-numeric app id accepted")
	}
	if after, _ := os.ReadFile(gateway); string(after) != string(snapshot) {
		t.Fatal("rejected bootstrap modified the profile")
	}
	if err := CheckImportPrerequisites(context.Background(), nil, repo); err != nil {
		t.Fatal(err)
	}

	// First bootstrap persists the five encrypted fields, preserves unrelated ones, erases the PAT and the legacy list from stringData AND data.
	res, err := BootstrapImport(context.Background(), nil, repo, ImportBootstrapInput{AppID: "123456", InstallationID: "7890123", PrivateKeyPEM: firstPEM})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Changed || !res.ObsoleteTokenRemoved || !res.LegacyRepositoriesRemoved {
		t.Fatalf("unexpected result %+v", res)
	}
	if after, _ := os.ReadFile(hermes); string(after) != string(hermesBefore) {
		t.Fatal("Hermes credential profile changed")
	}
	encrypted, _ := os.ReadFile(gateway)
	for _, plain := range []string{oldPAT, legacyList, "keep-existing", pemMarker, "123456", "7890123", hermesTok} {
		if strings.Contains(string(encrypted), plain) {
			t.Fatalf("plaintext %q written", plain)
		}
	}
	vals := read()
	if _, present := vals[obsoleteImportGitHubTokenKey]; present {
		t.Fatal("PAT not erased")
	}
	if _, present := vals[legacyImportRepositoriesKey]; present {
		t.Fatal("legacy repository allowlist not erased from stringData and data")
	}
	var onDisk struct {
		Data map[string]string `yaml:"data"`
	}
	if err := yaml.Unmarshal(encrypted, &onDisk); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{obsoleteImportGitHubTokenKey, legacyImportRepositoriesKey} {
		if _, present := onDisk.Data[key]; present {
			t.Fatalf("%s remains in encrypted data", key)
		}
	}
	if vals["OPENAI_API_KEY"] != "keep-existing" || vals["FIRECRAWL_API_KEY"] != "keep-data-value" {
		t.Fatal("unrelated field lost")
	}
	if vals[importAppIDKey] != "123456" || vals[importInstallationIDKey] != "7890123" || vals[importOrgKey] != "factory" || vals[importTokenKey] != hermesTok {
		t.Fatalf("import fields not persisted: %v", vals)
	}
	decoded, err := base64.StdEncoding.DecodeString(vals[importAppPrivateKeyKey])
	if err != nil {
		t.Fatal("stored key is not base64")
	}
	if block, _ := pem.Decode(decoded); block == nil || string(decoded) != string(firstPEM) {
		t.Fatal("stored key is not the base64-encoded PEM")
	}

	// The persisted profile renders; only the fixed gateway URL is derived for Hermes.
	env, err := HermesGatewayEnv(mustDecrypt(t, gateway))
	if err != nil {
		t.Fatalf("persisted profile must render: %v", err)
	}
	if !strings.Contains(env, "AITOWN_FORGEJO_IMPORT_GATEWAY_URL="+CredentialGatewayURL+"/forgejo-import\n") || !strings.Contains(env, "OPENAI_API_KEY="+CredentialPlaceholder) {
		t.Fatalf("Hermes env incomplete: %q", env)
	}
	for _, secret := range []string{vals[importAppPrivateKeyKey], pemMarker, "123456", "7890123", hermesTok, "keep-existing", legacyList} {
		if strings.Contains(env, secret) {
			t.Fatalf("Hermes env leaks %q", secret)
		}
	}

	// Repeating the same request is idempotent: reported unchanged and the ciphertext is not rewritten.
	before, _ := os.ReadFile(gateway)
	res, err = BootstrapImport(context.Background(), nil, repo, ImportBootstrapInput{AppID: "123456", InstallationID: "7890123", PrivateKeyPEM: firstPEM})
	if err != nil || res.Changed || res.ObsoleteTokenRemoved || res.LegacyRepositoriesRemoved {
		t.Fatalf("identical rebootstrap must be a no-op: %+v %v", res, err)
	}
	if after, _ := os.ReadFile(gateway); string(after) != string(before) {
		t.Fatal("unchanged bootstrap rewrote the profile")
	}

	// Rotation (PKCS#8 key, new ids) replaces every field.
	secondPEM := pkcs8PEM(t, testRSAKey(t, 3072))
	res, err = BootstrapImport(context.Background(), nil, repo, ImportBootstrapInput{AppID: "654321", InstallationID: "3210987", PrivateKeyPEM: secondPEM})
	if err != nil || !res.Changed || res.ObsoleteTokenRemoved || res.LegacyRepositoriesRemoved {
		t.Fatalf("rotation: %+v %v", res, err)
	}
	vals = read()
	decoded, _ = base64.StdEncoding.DecodeString(vals[importAppPrivateKeyKey])
	if string(decoded) != string(secondPEM) || vals[importAppIDKey] != "654321" || vals[importInstallationIDKey] != "3210987" || vals["OPENAI_API_KEY"] != "keep-existing" {
		t.Fatalf("rotation did not replace fields: %v", vals)
	}
	// A leftover PAT or legacy list (hand-edited) blocks the Hermes derivation until bootstrap erases it.
	for _, leftover := range []string{obsoleteImportGitHubTokenKey, legacyImportRepositoriesKey} {
		vals = read()
		vals[leftover] = "left-over"
		if err := updateEncryptedStringData(context.Background(), nil, gateway, vals); err != nil {
			t.Fatal(err)
		}
		if _, err := HermesGatewayEnv(mustDecrypt(t, gateway)); err == nil {
			t.Fatalf("%s must block the Hermes env", leftover)
		}
		if res, err = BootstrapImport(context.Background(), nil, repo, ImportBootstrapInput{AppID: "654321", InstallationID: "3210987", PrivateKeyPEM: secondPEM}); err != nil || !res.Changed {
			t.Fatalf("bootstrap must erase a leftover %s: %+v %v", leftover, res, err)
		}
		if _, err := HermesGatewayEnv(mustDecrypt(t, gateway)); err != nil {
			t.Fatal(err)
		}
	}
	report, _ := json.Marshal(res)
	for _, secret := range []string{oldPAT, pemMarker, "654321", legacyList} {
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
