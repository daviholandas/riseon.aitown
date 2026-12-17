package secrets

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"strings"
)

var importRepositoryRE = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,99}/[A-Za-z0-9_-][A-Za-z0-9_.-]{0,99}$`)
var githubReadTokenRE = regexp.MustCompile(`^github_pat_[A-Za-z0-9_]{20,240}$`)

// BootstrapImport stores dedicated private-source credentials without contacting or mutating any repository.
// The operator must restrict the fine-grained GitHub token to Contents:read on the listed repositories.
func BootstrapImport(ctx context.Context, run CommandRunner, repo string, repositories []string, token string) ([]string, error) {
	token = strings.TrimSpace(token)
	if !githubReadTokenRE.MatchString(token) {
		return nil, errors.New("supply a dedicated GitHub read token on stdin; never pass it as an argument")
	}
	allowed := map[string]bool{}
	for _, name := range repositories {
		if !importRepositoryRE.MatchString(name) || strings.Contains(name, "..") || strings.HasSuffix(strings.ToLower(name), ".git") {
			return nil, errors.New("each --github-repo must be an exact owner/repository name without URL, wildcard or .git suffix")
		}
		allowed[strings.ToLower(name)] = true
	}
	if len(allowed) == 0 {
		return nil, errors.New("at least one --github-repo is required")
	}
	names := make([]string, 0, len(allowed))
	for name := range allowed {
		names = append(names, name)
	}
	sort.Strings(names)
	opts := BootstrapObserverOptions{Repo: repo, RunSops: run}
	path, fields, err := decryptStringData(ctx, opts, CredentialGatewayProfile)
	if err != nil {
		return nil, err
	}
	_, hermes, err := decryptStringData(ctx, opts, "hub-hermes-env")
	if err != nil {
		return nil, err
	}
	org := strings.TrimSpace(hermes["AITOWN_FORGEJO_IMPORT_ORG"])
	importer := strings.TrimSpace(hermes["AITOWN_FORGEJO_IMPORT_TOKEN"])
	if !regexp.MustCompile(`^[A-Za-z0-9-]{1,40}$`).MatchString(org) || len(importer) < 8 {
		return nil, errors.New("provision the Forgejo import organization and dedicated importer token first")
	}
	fields["AITOWN_IMPORT_GITHUB_TOKEN"] = token
	fields["AITOWN_IMPORT_GITHUB_REPOSITORIES"] = strings.Join(names, ",")
	fields["AITOWN_FORGEJO_IMPORT_ORG"] = org
	fields["AITOWN_FORGEJO_IMPORT_TOKEN"] = importer
	if err := updateEncryptedStringData(ctx, run, path, fields); err != nil {
		return nil, err
	}
	return names, nil
}
