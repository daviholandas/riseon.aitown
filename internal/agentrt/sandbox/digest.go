package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// The digest tool is the port of factory/sandbox/image_digest.py: it resolves a public image tag to its
// digest-pinned reference through the credential gateway's read-only lookup. The agent runtime has no network
// on purpose, so the call goes to the gateway's digest Unix socket (CREDENTIAL_GATEWAY_DIGEST_SOCKET there,
// AITOWN_AGENT_IMAGE_DIGEST_SOCKET here). The three roles the Python toolset serves get it: lead, engineer and
// reviewer.
const (
	digestRoute = "/image-digest/resolve"
)

// digestRegistriesText is the registries text of the tool description and of the refusal answers.
const digestRegistriesText = "docker.io, mcr.microsoft.com, ghcr.io, quay.io, " +
	"registry.k8s.io, gcr.io/distroless, public.ecr.aws"

var digestAllowedRegistries = map[string]bool{
	"docker.io":         true,
	"mcr.microsoft.com": true,
	"ghcr.io":           true,
	"quay.io":           true,
	"registry.k8s.io":   true,
	"gcr.io":            true,
	"public.ecr.aws":    true,
}

var (
	digestTagRE       = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
	digestRepoSegmRE  = regexp.MustCompile(`^[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*$`)
	errDigestTooLarge = errors.New("image digest gateway response exceeded the size limit")
)

// digestTool is what the agent sees: the same name, description and arguments as the Python tool.
var digestTool = agentrt.Tool{
	Name: "resolve_image_digest",
	Description: "Resolve a public container image tag to its canonical digest-pinned reference, media type, " +
		"and supported platforms via the factory gateway (read-only manifest lookup; no image download or " +
		"credentials). Supported registries: " + digestRegistriesText + ".",
	InputSchema: toolSchema(map[string]any{
		"image": stringProp("Public registry and repository without a tag or digest (for example 'alpine', " +
			"'docker.io/library/alpine', 'mcr.microsoft.com/dotnet/runtime', 'ghcr.io/octo-org/example', " +
			"'gcr.io/distroless/static-debian12')."),
		"tag": stringProp("Explicit image tag to resolve (for example '3.21' or '1.0.0')."),
	}, "image", "tag"),
}

// canDigest says which roles get the tool, as the Python toolset does: the lead, the engineer and the reviewer.
func canDigest(role agentrt.Role) bool {
	return role == agentrt.Lead || role == agentrt.Engineer || role == agentrt.Reviewer
}

// validateImageDigest is the port of validate_inputs of factory/sandbox/image_digest.py: the same checks, in
// the same order, with the same answers. It returns the error for the agent, or "" when the input is valid.
func validateImageDigest(image, tag string) string {
	if image == "" {
		return "image must be a non-empty string without a tag or digest."
	}
	if tag == "" {
		return "tag must be a non-empty string (for example, '3.21' or '1.0.0')."
	}
	if len(image) > digestMaxImageLen {
		return fmt.Sprintf("image exceeds %d characters; shorten the repository path.", digestMaxImageLen)
	}
	for _, ch := range image {
		if ch <= 0x20 || ch >= 0x7F {
			return "image contains whitespace or invalid characters; pass a clean ASCII repository name."
		}
	}
	if strings.Contains(image, "@") {
		return "image must not contain a digest (@...); pass the image name and tag separately."
	}
	if strings.Contains(image, "://") {
		return "image must not include a URL scheme; pass only registry/repository without https://."
	}
	if strings.ContainsAny(image, "?#\\") {
		return "image contains forbidden URL characters (?, # or \\); pass only registry/repository."
	}
	if strings.Contains(image, "%") {
		return "image must not contain percent-encoding (%); pass a plain repository name."
	}
	if strings.Contains(image, ":") {
		return "image must not contain a port or inline tag (:); pass the tag in the tag field and omit ports."
	}
	if strings.Contains(image, "..") || strings.Contains(image, "//") ||
		strings.HasPrefix(image, "/") || strings.HasSuffix(image, "/") {
		return "image contains path traversal or empty segments; pass registry/repository with single slashes."
	}
	if len(tag) > digestMaxTagLen || strings.Contains(tag, "..") || !digestTagRE.MatchString(tag) {
		return "invalid tag format; use 1-128 ASCII letters, digits, dots, underscores or hyphens, starting " +
			"with an alphanumeric or underscore and without '..'."
	}

	first, rest, found := strings.Cut(image, "/")
	var registry, repo string
	if strings.Contains(first, ".") || first == "localhost" {
		if first != strings.ToLower(first) {
			return "registry hostname must be lowercase."
		}
		if !digestAllowedRegistries[first] {
			return fmt.Sprintf("registry '%s' is not allowlisted; supported registries are: %s.",
				first, digestRegistriesText)
		}
		if !found || rest == "" {
			return fmt.Sprintf("image '%s' is missing a repository name after '%s/'.", image, first)
		}
		registry, repo = first, rest
	} else {
		registry, repo = "docker.io", image
	}
	if registry == "docker.io" && !strings.Contains(repo, "/") {
		repo = "library/" + repo
	}
	if len(repo) > digestMaxRepoLen {
		return fmt.Sprintf("repository name exceeds %d characters.", digestMaxRepoLen)
	}
	segments := strings.Split(repo, "/")
	if len(segments) < 1 || len(segments) > digestMaxRepoSegments {
		return "invalid repository name; use lowercase letters, digits, dots, underscores or hyphens " +
			"separated by single slashes."
	}
	for _, seg := range segments {
		if !digestRepoSegmRE.MatchString(seg) {
			return "invalid repository name; use lowercase letters, digits, dots, underscores or hyphens " +
				"separated by single slashes."
		}
	}
	if registry == "gcr.io" && !strings.HasPrefix(repo, "distroless/") {
		return "only gcr.io/distroless images are allowlisted on gcr.io; supported registries are: " +
			digestRegistriesText + "."
	}
	return ""
}

// digestResolved is the answer of a successful lookup, in the field order of the Python tool.
type digestResolved struct {
	Reference  string   `json:"reference"`
	Registry   string   `json:"registry"`
	Repository string   `json:"repository"`
	Tag        string   `json:"tag"`
	Digest     string   `json:"digest"`
	MediaType  string   `json:"media_type"`
	Platforms  []string `json:"platforms"`
	Cached     bool     `json:"cached"`
}

// digestErrorResult answers one error of the digest tool in the JSON shape of the Python tool.
func digestErrorResult(message string) agentrt.ToolResult {
	data, _ := json.Marshal(map[string]string{"error": message})
	return errResult(string(data))
}

// resolveImageDigest answers one resolve_image_digest call: the arguments are validated before anything is
// sent, and the time and the size of the answer are bounded.
func (t *toolset) resolveImageDigest(ctx context.Context, callID string, raw json.RawMessage) agentrt.ToolResult {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return digestErrorResult("arguments must be an object with image and tag strings.")
	}
	unexpected := make([]string, 0, len(fields))
	for name := range fields {
		if name != "image" && name != "tag" {
			unexpected = append(unexpected, name)
		}
	}
	if len(unexpected) > 0 {
		sort.Strings(unexpected)
		return digestErrorResult(fmt.Sprintf("unexpected argument(s): %s; pass only image and tag.",
			strings.Join(unexpected, ", ")))
	}
	image, imageOK := jsonStringValue(fields["image"])
	if !imageOK {
		return digestErrorResult("image must be a non-empty string without a tag or digest.")
	}
	tag, tagOK := jsonStringValue(fields["tag"])
	if !tagOK {
		return digestErrorResult("tag must be a non-empty string (for example, '3.21' or '1.0.0').")
	}
	if message := validateImageDigest(image, tag); message != "" {
		return digestErrorResult(message)
	}

	callCtx, cancel := context.WithTimeout(ctx, digestTimeout)
	dc := &digestCall{cancel: cancel}
	t.mu.Lock()
	t.digests[callID] = dc
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		delete(t.digests, callID)
		t.mu.Unlock()
		cancel()
	}()

	status, body, err := t.box.sb.postDigest(callCtx, image, tag)
	if err != nil {
		if ctx.Err() != nil || dc.stopped.Load() {
			return cancelledResult()
		}
		if errors.Is(err, errDigestTooLarge) {
			return digestErrorResult("image digest gateway response exceeded the size limit; retry later.")
		}
		return digestErrorResult("could not reach the image digest gateway; wait briefly and retry.")
	}

	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		return digestErrorResult(fmt.Sprintf(
			"image digest gateway returned an unreadable response (HTTP %d); retry later.", status))
	}
	obj, ok := value.(map[string]any)
	if !ok {
		return digestErrorResult("image digest gateway returned an invalid JSON payload; retry later.")
	}
	if status < 200 || status >= 300 {
		if message, ok := obj["error"].(string); ok && strings.TrimSpace(message) != "" {
			return digestErrorResult(strings.TrimSpace(message))
		}
		return digestErrorResult(fmt.Sprintf(
			"image digest lookup failed (HTTP %d); verify the image name and tag.", status))
	}
	digest, digestOK := obj["digest"].(string)
	reference, referenceOK := obj["reference"].(string)
	if !digestOK || !referenceOK {
		return digestErrorResult("image digest gateway response is missing digest or reference.")
	}
	res := digestResolved{
		Reference:  reference,
		Registry:   jsonString(obj["registry"]),
		Repository: jsonString(obj["repository"]),
		Tag:        tag,
		Digest:     digest,
		MediaType:  jsonString(obj["media_type"]),
		Platforms:  make([]string, 0),
		Cached:     false,
	}
	if tagValue, ok := obj["tag"].(string); ok && tagValue != "" {
		res.Tag = tagValue
	}
	if platforms, ok := obj["platforms"].([]any); ok {
		for _, platform := range platforms {
			if text, ok := platform.(string); ok {
				res.Platforms = append(res.Platforms, text)
			}
		}
	}
	if cached, ok := obj["cached"].(bool); ok {
		res.Cached = cached
	}
	data, err := json.Marshal(res)
	if err != nil {
		return digestErrorResult("image digest gateway returned an invalid JSON payload; retry later.")
	}
	return okResult(string(data))
}

// jsonStringValue decodes one JSON argument that must be a string; anything else is a type error.
func jsonStringValue(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", false
	}
	return value, true
}

// jsonString reads a string field of the gateway answer with "" for anything else, as the Python tool does.
func jsonString(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

// postDigest sends one lookup to the credential gateway on its digest socket. It returns the HTTP status and
// the body, and bounds the answer to digestMaxResponseBytes.
func (s *Sandboxes) postDigest(ctx context.Context, image, tag string) (int, []byte, error) {
	if s.digestHTTP == nil {
		return 0, nil, errors.New("no image digest socket is configured")
	}
	payload, err := json.Marshal(map[string]string{"image": image, "tag": tag})
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"http://aitown-credential-gateway"+digestRoute, bytes.NewReader(payload))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.digestHTTP.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, digestMaxResponseBytes+1))
	if err != nil {
		return 0, nil, err
	}
	if len(data) > digestMaxResponseBytes {
		return resp.StatusCode, nil, errDigestTooLarge
	}
	return resp.StatusCode, data, nil
}

// newDigestClient builds the HTTP client of the digest socket, or nil when no socket is configured: then the
// tool is not offered at all.
func newDigestClient(socket string) *http.Client {
	if socket == "" {
		return nil
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}
	return &http.Client{Transport: transport}
}
