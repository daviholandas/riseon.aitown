package secrets

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"regexp"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/githubintegration"
	"gopkg.in/yaml.v3"
)

// Private GitHub source imports authenticate as a GitHub App (ADR-0010). The gateway profile stores the App
// credentials; Hermes never receives the App id, installation id, private key or any installation token. Repository
// authorization belongs to GitHub: the installation's selected repositories and Contents: read permission decide what
// can be imported, so no repository list is stored or enforced here.
const (
	importAppIDKey          = "AITOWN_IMPORT_GITHUB_APP_ID"
	importInstallationIDKey = "AITOWN_IMPORT_GITHUB_INSTALLATION_ID"
	importAppPrivateKeyKey  = "AITOWN_IMPORT_GITHUB_APP_PRIVATE_KEY" // base64-encoded PEM
	// legacyImportRepositoriesKey was the former exact-repository allowlist. It is never read: bootstrap erases it
	// from stringData and data, and the Hermes env derivation refuses a profile that still carries it.
	legacyImportRepositoriesKey = "AITOWN_IMPORT_GITHUB_REPOSITORIES"
	// obsoleteImportGitHubTokenKey was the former personal-access-token credential. It is never read as a fallback:
	// bootstrap erases it and the Hermes env derivation refuses a profile that still carries it.
	obsoleteImportGitHubTokenKey = "AITOWN_IMPORT_GITHUB_TOKEN"

	// MaxGitHubAppKeyBytes bounds the PEM accepted from a file or stdin.
	MaxGitHubAppKeyBytes = githubintegration.MaxPrivateKeyBytes
)

var importOrgNameRE = regexp.MustCompile(`^[A-Za-z0-9-]{1,40}$`)

// ImportBootstrapInput is the operator-supplied GitHub App configuration. PrivateKeyPEM is the raw PEM.
type ImportBootstrapInput struct {
	AppID          string
	InstallationID string
	PrivateKeyPEM  []byte
}

// ImportBootstrapResult reports what was encrypted; it never contains credential material.
type ImportBootstrapResult struct {
	Changed                   bool // false: the encrypted profile already held exactly these values and was not rewritten
	ObsoleteTokenRemoved      bool // the former AITOWN_IMPORT_GITHUB_TOKEN was present and erased
	LegacyRepositoriesRemoved bool // the former AITOWN_IMPORT_GITHUB_REPOSITORIES allowlist was present and erased
}

// ParseGitHubAppPrivateKey validates one unencrypted RSA private key (PKCS#1 or PKCS#8, 2048..16384 bits) in PEM form
// and returns it as canonical base64-encoded PEM. Every error is generic: it never echoes input or parser details.
func ParseGitHubAppPrivateKey(raw []byte) (string, error) {
	key, err := githubintegration.ParsePrivateKey(raw)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(key.CanonicalPEM()), nil
}

// forgejoImportCredentials returns the Forgejo import organization and dedicated importer token from hub-hermes-env.
func forgejoImportCredentials(ctx context.Context, opts BootstrapObserverOptions) (org, importer string, err error) {
	_, hermes, err := decryptStringData(ctx, opts, "hub-hermes-env")
	if err != nil {
		return "", "", err
	}
	org = strings.TrimSpace(hermes[importOrgKey])
	importer = strings.TrimSpace(hermes[importTokenKey])
	if !importOrgNameRE.MatchString(org) || len(importer) < 8 {
		return "", "", errors.New("provision the Forgejo import organization and dedicated importer token first (aitown configure secrets bootstrap-forgejo)")
	}
	return org, importer, nil
}

// CheckImportPrerequisites verifies, before the operator is asked anything, that both SOPS profiles can be decrypted
// and that the Forgejo import organization and importer token exist. It changes nothing.
func CheckImportPrerequisites(ctx context.Context, run CommandRunner, repo string) error {
	opts := BootstrapObserverOptions{Repo: repo, RunSops: run}
	if _, _, err := decryptStringData(ctx, opts, CredentialGatewayProfile); err != nil {
		return err
	}
	_, _, err := forgejoImportCredentials(ctx, opts)
	return err
}

// BootstrapImport stores the GitHub App credentials in the credential-gateway profile, copies the Forgejo import
// organization/token from hub-hermes-env, and erases the obsolete PAT key and the legacy repository allowlist from
// both stringData and data. It never contacts GitHub or Forgejo and never migrates anything. The profile is left
// byte-identical when it already holds exactly these values.
func BootstrapImport(ctx context.Context, run CommandRunner, repo string, in ImportBootstrapInput) (ImportBootstrapResult, error) {
	appID := strings.TrimSpace(in.AppID)
	installationID := strings.TrimSpace(in.InstallationID)
	if !githubintegration.ValidNumericID(appID) {
		return ImportBootstrapResult{}, errors.New("the GitHub App id must be numeric")
	}
	if !githubintegration.ValidNumericID(installationID) {
		return ImportBootstrapResult{}, errors.New("the GitHub App installation id must be numeric")
	}
	encodedKey, err := ParseGitHubAppPrivateKey(in.PrivateKeyPEM)
	if err != nil {
		return ImportBootstrapResult{}, err
	}
	opts := BootstrapObserverOptions{Repo: repo, RunSops: run}
	path, fields, err := decryptStringData(ctx, opts, CredentialGatewayProfile)
	if err != nil {
		return ImportBootstrapResult{}, err
	}
	org, importer, err := forgejoImportCredentials(ctx, opts)
	if err != nil {
		return ImportBootstrapResult{}, err
	}
	var stored struct {
		Data map[string]string `yaml:"data"`
	}
	ciphertext, err := os.ReadFile(path)
	if err != nil || yaml.Unmarshal(ciphertext, &stored) != nil {
		return ImportBootstrapResult{}, errors.New("cannot inspect encrypted gateway profile")
	}
	_, patInFields := fields[obsoleteImportGitHubTokenKey]
	_, patInData := stored.Data[obsoleteImportGitHubTokenKey]
	_, listInFields := fields[legacyImportRepositoriesKey]
	_, listInData := stored.Data[legacyImportRepositoriesKey]
	res := ImportBootstrapResult{ObsoleteTokenRemoved: patInFields || patInData, LegacyRepositoriesRemoved: listInFields || listInData}
	want := map[string]string{
		importAppIDKey: appID, importInstallationIDKey: installationID, importAppPrivateKeyKey: encodedKey,
		importOrgKey: org, importTokenKey: importer,
	}
	res.Changed = res.ObsoleteTokenRemoved || res.LegacyRepositoriesRemoved
	for key, value := range want {
		if fields[key] != value {
			res.Changed = true
		}
	}
	if !res.Changed {
		return res, nil
	}
	delete(fields, obsoleteImportGitHubTokenKey)
	delete(fields, legacyImportRepositoriesKey)
	for key, value := range want {
		fields[key] = value
	}
	if err := updateEncryptedStringData(ctx, run, path, fields, obsoleteImportGitHubTokenKey, legacyImportRepositoriesKey); err != nil {
		return ImportBootstrapResult{}, err
	}
	return res, nil
}
