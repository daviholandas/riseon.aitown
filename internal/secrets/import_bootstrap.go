package secrets

import (
	"bytes"
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"os"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Private GitHub source imports authenticate as a GitHub App (ADR-0010). The gateway profile stores the App
// credentials; Hermes never receives the App id, installation id, private key or any installation token.
const (
	importAppIDKey          = "AITOWN_IMPORT_GITHUB_APP_ID"
	importInstallationIDKey = "AITOWN_IMPORT_GITHUB_INSTALLATION_ID"
	importAppPrivateKeyKey  = "AITOWN_IMPORT_GITHUB_APP_PRIVATE_KEY" // base64-encoded PEM
	importRepositoriesKey   = "AITOWN_IMPORT_GITHUB_REPOSITORIES"    // exact lowercase owner/repo, comma-separated
	// obsoleteImportGitHubTokenKey was the former personal-access-token credential. It is never read as a fallback:
	// bootstrap erases it and the Hermes env derivation refuses a profile that still carries it.
	obsoleteImportGitHubTokenKey = "AITOWN_IMPORT_GITHUB_TOKEN"

	// MaxGitHubAppKeyBytes bounds the PEM accepted on stdin.
	MaxGitHubAppKeyBytes = 64 << 10
	minGitHubAppKeyBits  = 2048
	maxGitHubAppKeyBits  = 16384
)

var (
	importRepositoryRE = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})/[A-Za-z0-9._-]{1,100}$`)
	importNumericIDRE  = regexp.MustCompile(`^[1-9][0-9]{0,17}$`)
	importOrgNameRE    = regexp.MustCompile(`^[A-Za-z0-9-]{1,40}$`)
)

// mandatoryDeniedImportRepositories are infrastructure and governance repositories that must never be imported or
// receive an installation token, whatever the operator asks for. Matched case-insensitively on the repository name
// (any owner), mirroring the workstation GitHub App refresh helper.
var mandatoryDeniedImportRepositories = map[string]bool{
	"riseon.aitown":                   true,
	"riseon.aitownvps":                true,
	"riseon.governance-hermes-plugin": true,
}

// IsDeniedImportRepository reports whether an `owner/repo` (or bare repo) name is a mandatory-deny infrastructure
// repository, compared case-insensitively on both the full and the short name.
func IsDeniedImportRepository(name string) bool {
	full := strings.ToLower(strings.TrimSpace(name))
	if full == "" {
		return true
	}
	short := full[strings.LastIndex(full, "/")+1:]
	return mandatoryDeniedImportRepositories[full] || mandatoryDeniedImportRepositories[short]
}

// ImportBootstrapInput is the operator-supplied GitHub App configuration. PrivateKeyPEM is the raw PEM read from stdin.
type ImportBootstrapInput struct {
	AppID          string
	InstallationID string
	Repositories   []string
	PrivateKeyPEM  []byte
}

// ImportBootstrapResult reports what was encrypted; it never contains credential material.
type ImportBootstrapResult struct {
	Repositories         []string // normalized exact lowercase owner/repo allowlist
	ObsoleteTokenRemoved bool     // the former AITOWN_IMPORT_GITHUB_TOKEN was present and erased
}

// ParseGitHubAppPrivateKey validates one unencrypted RSA private key (PKCS#1 or PKCS#8, 2048..16384 bits) in PEM form
// and returns it as canonical base64-encoded PEM. Every error is generic: it never echoes input or parser details.
func ParseGitHubAppPrivateKey(raw []byte) (string, error) {
	invalid := errors.New("invalid GitHub App private key: supply exactly one unencrypted RSA private key (PKCS#1 or PKCS#8, at least 2048 bits) as PEM on stdin, at most 64 KiB")
	if len(raw) == 0 || len(raw) > MaxGitHubAppKeyBytes {
		return "", invalid
	}
	block, rest := pem.Decode(bytes.TrimSpace(raw))
	if block == nil || len(block.Headers) != 0 || strings.TrimSpace(string(rest)) != "" {
		return "", invalid
	}
	var key *rsa.PrivateKey
	switch block.Type {
	case "RSA PRIVATE KEY":
		parsed, err := x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return "", invalid
		}
		key = parsed
	case "PRIVATE KEY":
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return "", invalid
		}
		rsaKey, ok := parsed.(*rsa.PrivateKey)
		if !ok {
			return "", invalid
		}
		key = rsaKey
	default:
		return "", invalid
	}
	if bits := key.N.BitLen(); bits < minGitHubAppKeyBits || bits > maxGitHubAppKeyBits || key.Validate() != nil {
		return "", invalid
	}
	canonical := pem.EncodeToMemory(&pem.Block{Type: block.Type, Bytes: block.Bytes})
	return base64.StdEncoding.EncodeToString(canonical), nil
}

// NormalizeImportRepositories validates the exact `owner/repo` allowlist, lowercases and de-duplicates it, and
// rejects every mandatory-deny repository (the command fails; nothing is silently dropped).
func NormalizeImportRepositories(repositories []string) ([]string, error) {
	allowed := map[string]bool{}
	for _, name := range repositories {
		if !importRepositoryRE.MatchString(name) || strings.Contains(name, "..") || strings.HasSuffix(name, "/.") || strings.HasSuffix(strings.ToLower(name), ".git") {
			return nil, errors.New("each --github-repo must be an exact owner/repository name without URL, wildcard or .git suffix")
		}
		if IsDeniedImportRepository(name) {
			return nil, errors.New("a --github-repo names a mandatory-deny infrastructure repository; it can never be imported")
		}
		allowed[strings.ToLower(name)] = true
		if len(allowed) > 256 {
			return nil, errors.New("at most 256 distinct --github-repo entries are supported")
		}
	}
	if len(allowed) == 0 {
		return nil, errors.New("at least one --github-repo is required")
	}
	names := make([]string, 0, len(allowed))
	for name := range allowed {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

// BootstrapImport stores the GitHub App credentials and the exact repository allowlist in the credential-gateway
// profile, copies the Forgejo import organization/token from hub-hermes-env, and erases the obsolete PAT key. It never
// contacts GitHub or Forgejo and never migrates anything. The App must be installed on the listed repositories only,
// with the narrowest read permission (Contents: read, Metadata: read).
func BootstrapImport(ctx context.Context, run CommandRunner, repo string, in ImportBootstrapInput) (ImportBootstrapResult, error) {
	appID := strings.TrimSpace(in.AppID)
	installationID := strings.TrimSpace(in.InstallationID)
	if !importNumericIDRE.MatchString(appID) {
		return ImportBootstrapResult{}, errors.New("--github-app-id must be the numeric GitHub App id")
	}
	if !importNumericIDRE.MatchString(installationID) {
		return ImportBootstrapResult{}, errors.New("--github-installation-id must be the numeric GitHub App installation id")
	}
	names, err := NormalizeImportRepositories(in.Repositories)
	if err != nil {
		return ImportBootstrapResult{}, err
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
	_, hermes, err := decryptStringData(ctx, opts, "hub-hermes-env")
	if err != nil {
		return ImportBootstrapResult{}, err
	}
	org := strings.TrimSpace(hermes[importOrgKey])
	importer := strings.TrimSpace(hermes[importTokenKey])
	if !importOrgNameRE.MatchString(org) || len(importer) < 8 {
		return ImportBootstrapResult{}, errors.New("provision the Forgejo import organization and dedicated importer token first")
	}
	_, hadObsolete := fields[obsoleteImportGitHubTokenKey]
	var stored struct {
		Data map[string]string `yaml:"data"`
	}
	ciphertext, err := os.ReadFile(path)
	if err != nil || yaml.Unmarshal(ciphertext, &stored) != nil {
		return ImportBootstrapResult{}, errors.New("cannot inspect encrypted gateway profile")
	}
	_, obsoleteData := stored.Data[obsoleteImportGitHubTokenKey]
	delete(fields, obsoleteImportGitHubTokenKey)
	fields[importAppIDKey] = appID
	fields[importInstallationIDKey] = installationID
	fields[importAppPrivateKeyKey] = encodedKey
	fields[importRepositoriesKey] = strings.Join(names, ",")
	fields[importOrgKey] = org
	fields[importTokenKey] = importer
	if err := updateEncryptedStringData(ctx, run, path, fields, obsoleteImportGitHubTokenKey); err != nil {
		return ImportBootstrapResult{}, err
	}
	return ImportBootstrapResult{Repositories: names, ObsoleteTokenRemoved: hadObsolete || obsoleteData}, nil
}
