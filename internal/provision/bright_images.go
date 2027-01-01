package provision

// Bright image digest synchronisation: the digests of the six self-built Bright factory images, and of the five agent
// images when the installation enables agents, are not secrets, so they live in a root-owned file
// (DefaultBrightImagesEnvPath) instead of the SOPS-encrypted nodes/bright/.env. SyncBrightImages resolves the digests
// CI published for one commit and writes them only after cosign proved who built them and from which commit.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

const (
	// DefaultBrightImagesEnvPath is the non-secret, root-owned file holding the verified Bright image digests.
	DefaultBrightImagesEnvPath = "/var/lib/aitown/bright-images.env"
	// BrightImagesEnvVar overrides DefaultBrightImagesEnvPath (also honoured by the Makefile).
	BrightImagesEnvVar = "AITOWN_IMAGES_ENV_FILE"

	BrightImagesStatusSynced    = "synced"
	BrightImagesStatusVerified  = "verified"
	BrightImagesStatusWaitingCI = "waiting_ci"

	slsaProvenanceV1     = "https://slsa.dev/provenance/v1"
	manifestAcceptHeader = "application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, " +
		"application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json"
)

// brightImageNames are the self-built factory images of .github/workflows/bright-images.yml (same list as the Makefile).
var brightImageNames = []string{"hermes", "sandbox-broker", "sandbox-egress-proxy", "sandbox-base", "credential-gateway", "dispatcher"}

// BrightAgentImageNames are the self-built agent images of the same workflow. An installation with agents disabled
// never needs their digests, so sync resolves them only when asked (BrightImagesSyncOptions.IncludeAgents).
var BrightAgentImageNames = []string{"agent-runtime", "agent-claude", "agent-codex", "agent-omp", "agent-agy"}

var (
	commitSHARE   = regexp.MustCompile(`^[0-9a-f]{40}$`)
	imageDigestRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	repositoryRE  = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	imagePrefixRE = regexp.MustCompile(`^[a-z0-9.-]+(:[0-9]+)?(/[a-z0-9]+([._-]+[a-z0-9]+)*)+$`)
	authParamRE   = regexp.MustCompile(`([a-zA-Z_]+)="([^"]*)"`)

	placeholderDigest = "sha256:" + strings.Repeat("0", 64)
)

// BrightImagesEnvPath returns the images env file path: AITOWN_IMAGES_ENV_FILE when set, else the default.
func BrightImagesEnvPath() string {
	if p := strings.TrimSpace(os.Getenv(BrightImagesEnvVar)); p != "" {
		return p
	}
	return DefaultBrightImagesEnvPath
}

// BrightImageDigestVar is the dotenv variable nodes/bright/compose.yaml reads for one image.
func BrightImageDigestVar(image string) string {
	return "AITOWN_" + strings.ToUpper(strings.ReplaceAll(image, "-", "_")) + "_DIGEST"
}

// BrightImagesSettings reads AITOWN_REPOSITORY and AITOWN_IMAGE_PREFIX from the Bright dotenv file (never written), falling
// back to the process environment.
func BrightImagesSettings(brightEnvPath string) (repository, imagePrefix string, err error) {
	vals, err := parseDotenvFile(brightEnvPath)
	if err != nil {
		return "", "", fmt.Errorf("read %s: %w", brightEnvPath, err)
	}
	get := func(key string) string {
		if v := strings.TrimSpace(vals[key]); v != "" {
			return v
		}
		return strings.TrimSpace(os.Getenv(key))
	}
	return get("AITOWN_REPOSITORY"), get("AITOWN_IMAGE_PREFIX"), nil
}

// BrightImagesSyncOptions configures SyncBrightImages.
type BrightImagesSyncOptions struct {
	KeyPath       string // trusted Bright Cosign public key file
	Repository    string // GitHub <owner>/<repo> that built the images
	ImagePrefix   string // registry namespace, e.g. ghcr.io/<owner>
	TargetRev     string // 40-hex commit SHA
	ImagesEnvPath string // default BrightImagesEnvPath()
	RegistryToken string // optional, private registries; never logged
	// IncludeAgents also resolves and verifies the agent images (bright_agents_enabled).
	IncludeAgents bool
	// IncludeAgy adds agy to IncludeAgents (bright_agy_enabled). CI builds it either way, but an installation
	// needs its digest only when it is enabled.
	IncludeAgy bool
	CheckOnly  bool // verify without writing
	// HTTPClient is a test seam for the registry API.
	HTTPClient *http.Client
	// Cosign is a test seam: runs cosign with args and returns its stdout.
	Cosign func(ctx context.Context, args ...string) ([]byte, error)
}

// BrightImagesSyncReport is the outcome of SyncBrightImages.
type BrightImagesSyncReport struct {
	Status   string            `json:"status"` // synced | verified | waiting_ci
	Revision string            `json:"revision"`
	Path     string            `json:"path"`
	Digests  map[string]string `json:"digests,omitempty"` // AITOWN_*_DIGEST -> sha256:...
	Missing  []string          `json:"missing,omitempty"` // images CI has not published yet
}

var errManifestNotFound = errors.New("manifest not found")

// SyncBrightImages resolves the sha-<TargetRev> tag of every Bright image, verifies the cosign signature and the SLSA
// provenance (including the source commit) of each digest, and only then writes ImagesEnvPath. An image CI has not
// published yet is reported as waiting_ci, not as an error, and nothing is written.
func SyncBrightImages(ctx context.Context, opts BrightImagesSyncOptions) (BrightImagesSyncReport, error) {
	if !repositoryRE.MatchString(opts.Repository) {
		return BrightImagesSyncReport{}, fmt.Errorf("repository %q must look like <owner>/<repo>", opts.Repository)
	}
	if !imagePrefixRE.MatchString(opts.ImagePrefix) {
		return BrightImagesSyncReport{}, fmt.Errorf("image prefix %q must look like <registry>/<namespace> in lower case", opts.ImagePrefix)
	}
	if !commitSHARE.MatchString(opts.TargetRev) {
		return BrightImagesSyncReport{}, fmt.Errorf("target revision %q must be a full 40-hex lowercase commit SHA", opts.TargetRev)
	}
	if opts.ImagesEnvPath == "" {
		opts.ImagesEnvPath = BrightImagesEnvPath()
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: 30 * time.Second}
	}
	if opts.Cosign == nil {
		opts.Cosign = runCosign
	}
	report := BrightImagesSyncReport{Revision: opts.TargetRev, Path: opts.ImagesEnvPath}

	names := brightImageNames
	if opts.IncludeAgents {
		names = append(append([]string{}, brightImageNames...), BrightAgentImageNames...)
		if !opts.IncludeAgy {
			kept := make([]string, 0, len(names))
			for _, name := range names {
				if name != "agent-agy" {
					kept = append(kept, name)
				}
			}
			names = kept
		}
	}
	host, namespace, _ := strings.Cut(opts.ImagePrefix, "/")
	digests := map[string]string{}
	for _, image := range names {
		digest, err := resolveDigest(ctx, opts, host, namespace+"/aitown-"+image)
		if errors.Is(err, errManifestNotFound) {
			report.Missing = append(report.Missing, image)
			continue
		}
		if err != nil {
			return BrightImagesSyncReport{}, fmt.Errorf("resolve %s: %w", image, err)
		}
		digests[image] = digest
	}
	if len(report.Missing) > 0 {
		report.Status = BrightImagesStatusWaitingCI
		return report, nil
	}

	if opts.KeyPath == "" {
		return BrightImagesSyncReport{}, errors.New("set AITOWN_SIGNING_PUBLIC_KEY_FILE to the trusted Bright Cosign public key")
	}
	pin := []string{"--key", opts.KeyPath, "--rekor-threshold=0", "--timestamp-threshold=0"}
	report.Digests = map[string]string{}
	for _, image := range names {
		ref := opts.ImagePrefix + "/aitown-" + image + "@" + digests[image]
		if _, err := opts.Cosign(ctx, append(append([]string{"verify"}, pin...), ref)...); err != nil {
			return BrightImagesSyncReport{}, fmt.Errorf("verify signature of %s: %w", ref, err)
		}
		out, err := opts.Cosign(ctx, append(append([]string{"verify-attestation", "--type", "slsaprovenance1"}, pin...), ref)...)
		if err != nil {
			return BrightImagesSyncReport{}, fmt.Errorf("verify provenance of %s: %w", ref, err)
		}
		if err := checkProvenanceCommit(out, opts.Repository, opts.TargetRev, image); err != nil {
			return BrightImagesSyncReport{}, fmt.Errorf("provenance of %s: %w", ref, err)
		}
		report.Digests[BrightImageDigestVar(image)] = digests[image]
	}

	if opts.CheckOnly {
		report.Status = BrightImagesStatusVerified
		return report, nil
	}
	var body strings.Builder
	body.WriteString("# Verified Bright image digests (not secret). Written by `aitown setup bright-images-sync`; do not edit.\n")
	body.WriteString("AITOWN_IMAGES_REVISION=" + opts.TargetRev + "\n")
	for _, image := range names {
		body.WriteString(BrightImageDigestVar(image) + "=" + digests[image] + "\n")
	}
	if err := atomicWriteFile(opts.ImagesEnvPath, []byte(body.String()), 0o644); err != nil {
		return BrightImagesSyncReport{}, fmt.Errorf("write %s: %w", opts.ImagesEnvPath, err)
	}
	report.Status = BrightImagesStatusSynced
	return report, nil
}

func runCosign(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "cosign", args...)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("cosign %s failed: %w (%s)", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return []byte(stdout.String()), nil
}

// resolveDigest returns the Docker-Content-Digest of <repoPath>:sha-<TargetRev> (OCI Distribution v2 HEAD).
func resolveDigest(ctx context.Context, opts BrightImagesSyncOptions, host, repoPath string) (string, error) {
	manifestURL := "https://" + host + "/v2/" + repoPath + "/manifests/sha-" + opts.TargetRev
	head := func(token string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, manifestURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", manifestAcceptHeader)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := opts.HTTPClient.Do(req)
		if err != nil {
			return nil, err
		}
		_ = resp.Body.Close()
		return resp, nil
	}
	resp, err := head("")
	if err != nil {
		return "", err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		token, err := registryBearerToken(ctx, opts, host, repoPath, resp.Header.Get("WWW-Authenticate"))
		if err != nil {
			return "", err
		}
		if resp, err = head(token); err != nil {
			return "", err
		}
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return "", errManifestNotFound
	default:
		return "", fmt.Errorf("HEAD %s: %s", manifestURL, resp.Status)
	}
	digest := resp.Header.Get("Docker-Content-Digest")
	if !imageDigestRE.MatchString(digest) {
		return "", fmt.Errorf("registry returned an invalid digest %q", digest)
	}
	if digest == placeholderDigest {
		return "", errors.New("registry returned the all-zero placeholder digest")
	}
	return digest, nil
}

// registryBearerToken performs the `WWW-Authenticate: Bearer` token exchange. The registry token is only ever sent to
// the registry's own host over https.
func registryBearerToken(ctx context.Context, opts BrightImagesSyncOptions, host, repoPath, challenge string) (string, error) {
	scheme, rest, _ := strings.Cut(challenge, " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return "", fmt.Errorf("registry %s requires unsupported authentication %q", host, scheme)
	}
	params := map[string]string{}
	for _, m := range authParamRE.FindAllStringSubmatch(rest, -1) {
		params[strings.ToLower(m[1])] = m[2]
	}
	realm, err := url.Parse(params["realm"])
	if err != nil || realm.Scheme != "https" || realm.Host == "" {
		return "", fmt.Errorf("registry %s sent an unusable token realm %q", host, params["realm"])
	}
	q := realm.Query()
	if params["service"] != "" {
		q.Set("service", params["service"])
	}
	scope := params["scope"]
	if scope == "" {
		scope = "repository:" + repoPath + ":pull"
	}
	q.Set("scope", scope)
	realm.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return "", err
	}
	if opts.RegistryToken != "" && realm.Host == host {
		req.SetBasicAuth("token", opts.RegistryToken)
	}
	resp, err := opts.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token request to %s: %s", realm.Host, resp.Status)
	}
	var out struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return "", fmt.Errorf("decode token response: %w", err)
	}
	if out.Token == "" {
		out.Token = out.AccessToken
	}
	if out.Token == "" {
		return "", fmt.Errorf("token request to %s returned no token", realm.Host)
	}
	return out.Token, nil
}

// checkProvenanceCommit parses the DSSE envelopes printed by `cosign verify-attestation` (one JSON document per
// attestation) and requires at least one SLSA v1 statement built from commit rev for image. A digest can carry
// several attestations when unchanged content was rebuilt at another commit, so the others are not an error.
// The statement must also name the image it was built for: all images of one commit share the signing key, the
// builder and the commit, so without that name anyone able to write to the registry could republish a less
// privileged image of the same commit under a more privileged name.
func checkProvenanceCommit(output []byte, repository, rev, image string) error {
	source := "https://github.com/" + repository
	dec := json.NewDecoder(strings.NewReader(string(output)))
	var commits, builtAs []string
	for {
		var envelope struct {
			Payload string `json:"payload"`
		}
		if err := dec.Decode(&envelope); err == io.EOF {
			break
		} else if err != nil {
			return fmt.Errorf("parse attestation: %w", err)
		}
		raw, err := base64.StdEncoding.DecodeString(envelope.Payload)
		if err != nil {
			return fmt.Errorf("decode attestation payload: %w", err)
		}
		var statement struct {
			PredicateType string `json:"predicateType"`
			Predicate     struct {
				BuildDefinition struct {
					ExternalParameters struct {
						Image string `json:"image"`
					} `json:"externalParameters"`
					ResolvedDependencies []struct {
						URI    string            `json:"uri"`
						Digest map[string]string `json:"digest"`
					} `json:"resolvedDependencies"`
				} `json:"buildDefinition"`
				RunDetails struct {
					Builder struct {
						ID string `json:"id"`
					} `json:"builder"`
				} `json:"runDetails"`
			} `json:"predicate"`
		}
		if err := json.Unmarshal(raw, &statement); err != nil {
			return fmt.Errorf("parse in-toto statement: %w", err)
		}
		if statement.PredicateType != slsaProvenanceV1 || statement.Predicate.RunDetails.Builder.ID != source+"/.github/workflows/bright-images.yml" {
			continue
		}
		if statement.Predicate.BuildDefinition.ExternalParameters.Image != image {
			builtAs = append(builtAs, "aitown-"+statement.Predicate.BuildDefinition.ExternalParameters.Image)
			continue
		}
		for _, dep := range statement.Predicate.BuildDefinition.ResolvedDependencies {
			if dep.URI != "git+"+source {
				continue
			}
			for _, key := range []string{"gitCommit", "sha1"} {
				if commit := dep.Digest[key]; commit != "" {
					if commit == rev {
						return nil
					}
					commits = append(commits, commit)
				}
			}
		}
	}
	switch {
	case len(commits) == 0 && len(builtAs) == 0:
		return errors.New("no SLSA v1 provenance with a source commit digest")
	case len(builtAs) > 0:
		return fmt.Errorf("attested as %s, not aitown-%s", strings.Join(builtAs, ", "), image)
	default:
		return fmt.Errorf("built from commit %s, not %s", strings.Join(commits, ", "), rev)
	}
}
