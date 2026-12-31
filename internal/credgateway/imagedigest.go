package credgateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// imageDigestMaxReqBytes bounds the caller JSON body ({image, tag}).
	imageDigestMaxReqBytes = 4 << 10
	// imageDigestMaxManifestBytes bounds the manifest/index response read from a registry.
	imageDigestMaxManifestBytes = 2 << 20
	// imageDigestMaxTokenBytes bounds an anonymous registry token response.
	imageDigestMaxTokenBytes = 64 << 10
	// imageDigestMaxTokenLen bounds the extracted bearer token string.
	imageDigestMaxTokenLen = 8 << 10
	// imageDigestMaxImageLen bounds the full image input string to limit the outbound name channel.
	imageDigestMaxImageLen = 200
	// imageDigestMaxRepoLen bounds the normalized repository name.
	imageDigestMaxRepoLen = 128
	// imageDigestMaxRepoSegments bounds slash-separated segments in a repository name.
	imageDigestMaxRepoSegments = 4
	// imageDigestMaxTagLen bounds the tag length (OCI distribution spec maximum).
	imageDigestMaxTagLen = 128
	// imageDigestTimeout bounds one complete lookup (token exchange + redirect + manifest fetch).
	imageDigestTimeout = 10 * time.Second
	// imageDigestCacheTTL caches successful lookups briefly to avoid hammering registries.
	imageDigestCacheTTL = 5 * time.Minute
	// imageDigestCacheMax caps cached entries.
	imageDigestCacheMax = 256
	// imageDigestRateBurst and imageDigestRateInterval enforce a small gateway-wide rate limit.
	imageDigestRateBurst    = 6
	imageDigestRateInterval = time.Second

	// imageDigestAccept asks registries for OCI indexes and Docker manifest lists first,
	// falling back to single-platform OCI and Docker v2 manifests.
	imageDigestAccept = "application/vnd.oci.image.index.v1+json, " +
		"application/vnd.docker.distribution.manifest.list.v2+json, " +
		"application/vnd.oci.image.manifest.v1+json, " +
		"application/vnd.docker.distribution.manifest.v2+json"
)

var (
	repoSegmentRE = regexp.MustCompile(`^[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*$`)
	imageTagRE    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
	sha256RE      = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
	ridRE         = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	authParamRE   = regexp.MustCompile(`([A-Za-z0-9_-]+)="([^"\r\n]*)"`)

	allowedManifestMediaTypes = map[string]bool{
		"application/vnd.oci.image.index.v1+json":                   true,
		"application/vnd.docker.distribution.manifest.list.v2+json": true,
		"application/vnd.oci.image.manifest.v1+json":                true,
		"application/vnd.docker.distribution.manifest.v2+json":      true,
	}

	// k8sRedirectHosts is the fixed set of regional Google Artifact Registry hosts used by registry.k8s.io.
	k8sRedirectHosts = map[string]bool{
		"us-central1-docker.pkg.dev":          true,
		"us-east1-docker.pkg.dev":             true,
		"us-west1-docker.pkg.dev":             true,
		"us-west2-docker.pkg.dev":             true,
		"europe-west1-docker.pkg.dev":         true,
		"europe-west2-docker.pkg.dev":         true,
		"europe-west3-docker.pkg.dev":         true,
		"europe-west4-docker.pkg.dev":         true,
		"europe-north1-docker.pkg.dev":        true,
		"asia-east1-docker.pkg.dev":           true,
		"asia-northeast1-docker.pkg.dev":      true,
		"asia-south1-docker.pkg.dev":          true,
		"australia-southeast1-docker.pkg.dev": true,
		"southamerica-west1-docker.pkg.dev":   true,
	}
)

type publicRegistry struct {
	canonicalHost      string
	manifestHost       string
	authHost           string
	authPath           string
	authService        string
	allowAWSScope      bool
	requiredRepoPrefix string
	redirectHosts      map[string]bool
	redirectPathPrefix string
	defaultLibraryNS   bool
}

// fixedPublicRegistries is the immutable allowlist of public registries supported by image-digest.
// Callers never supply a host, URL, header or HTTP method.
var fixedPublicRegistries = []publicRegistry{
	{
		canonicalHost:    "docker.io",
		manifestHost:     "registry-1.docker.io",
		authHost:         "auth.docker.io",
		authPath:         "/token",
		authService:      "registry.docker.io",
		defaultLibraryNS: true,
	},
	{
		canonicalHost: "mcr.microsoft.com",
		manifestHost:  "mcr.microsoft.com",
	},
	{
		canonicalHost: "ghcr.io",
		manifestHost:  "ghcr.io",
		authHost:      "ghcr.io",
		authPath:      "/token",
		authService:   "ghcr.io",
	},
	{
		canonicalHost: "quay.io",
		manifestHost:  "quay.io",
		authHost:      "quay.io",
		authPath:      "/v2/auth",
		authService:   "quay.io",
	},
	{
		canonicalHost:      "registry.k8s.io",
		manifestHost:       "registry.k8s.io",
		redirectHosts:      k8sRedirectHosts,
		redirectPathPrefix: "/v2/k8s-artifacts-prod/images/",
	},
	{
		canonicalHost:      "gcr.io",
		manifestHost:       "gcr.io",
		authHost:           "gcr.io",
		authPath:           "/v2/token",
		authService:        "gcr.io",
		requiredRepoPrefix: "distroless/",
	},
	{
		canonicalHost: "public.ecr.aws",
		manifestHost:  "public.ecr.aws",
		authHost:      "public.ecr.aws",
		authPath:      "/token/",
		authService:   "public.ecr.aws",
		allowAWSScope: true,
	},
}

var (
	supportedRegistryList = "docker.io, mcr.microsoft.com, ghcr.io, quay.io, registry.k8s.io, gcr.io/distroless, public.ecr.aws"
	registryByHost        = func() map[string]publicRegistry {
		m := make(map[string]publicRegistry, len(fixedPublicRegistries))
		for _, r := range fixedPublicRegistries {
			m[r.canonicalHost] = r
		}
		return m
	}()
)

type imageDigestRequest struct {
	Image string `json:"image"`
	Tag   string `json:"tag"`
}

// ImageDigestResult is the structured answer returned by /image-digest/resolve.
type ImageDigestResult struct {
	Reference  string   `json:"reference"`
	Registry   string   `json:"registry"`
	Repository string   `json:"repository"`
	Tag        string   `json:"tag"`
	Digest     string   `json:"digest"`
	MediaType  string   `json:"media_type"`
	Platforms  []string `json:"platforms"`
	Cached     bool     `json:"cached"`
}

type parsedImageRef struct {
	registry publicRegistry
	repo     string
	tag      string
}

func (p parsedImageRef) canonicalRef(digest string) string {
	return p.registry.canonicalHost + "/" + p.repo + "@" + digest
}

func (p parsedImageRef) cacheKey() string {
	return p.registry.canonicalHost + "/" + p.repo + ":" + p.tag
}

type digestCacheEntry struct {
	result  ImageDigestResult
	expires time.Time
}

type imageDigestService struct {
	client     *http.Client
	registries map[string]publicRegistry
	now        func() time.Time
	timeout    time.Duration

	mu      sync.Mutex
	cache   map[string]digestCacheEntry
	tokens  float64
	lastRef time.Time
	burst   float64
	rate    float64 // tokens per second
}

func (g *Gateway) newImageDigestService() *imageDigestService {
	tlsCfg := g.tlsConfig
	if tlsCfg == nil {
		tlsCfg = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	regs := make(map[string]publicRegistry, len(registryByHost))
	for k, v := range registryByHost {
		regs[k] = v
	}
	now := time.Now
	return &imageDigestService{
		client: &http.Client{
			Transport: &http.Transport{
				Proxy: nil, // never chained through an ambient proxy
				DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
					return g.dialChecked(ctx, addr, false)
				},
				TLSClientConfig:       tlsCfg.Clone(),
				ForceAttemptHTTP2:     true,
				MaxIdleConns:          16,
				IdleConnTimeout:       60 * time.Second,
				TLSHandshakeTimeout:   g.dialTO,
				ResponseHeaderTimeout: imageDigestTimeout,
				DisableCompression:    true,
			},
			Timeout: imageDigestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		registries: regs,
		now:        now,
		timeout:    imageDigestTimeout,
		cache:      make(map[string]digestCacheEntry),
		tokens:     float64(imageDigestRateBurst),
		lastRef:    now(),
		burst:      float64(imageDigestRateBurst),
		rate:       float64(time.Second) / float64(imageDigestRateInterval),
	}
}

func (s *imageDigestService) allowRate() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	elapsed := now.Sub(s.lastRef).Seconds()
	if elapsed > 0 {
		s.tokens += elapsed * s.rate
		if s.tokens > s.burst {
			s.tokens = s.burst
		}
		s.lastRef = now
	}
	if s.tokens < 1 {
		return false
	}
	s.tokens -= 1
	return true
}

func (s *imageDigestService) getCached(key string) (ImageDigestResult, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.cache[key]
	if !ok {
		return ImageDigestResult{}, false
	}
	if !s.now().Before(entry.expires) {
		delete(s.cache, key)
		return ImageDigestResult{}, false
	}
	res := entry.result
	res.Cached = true
	return res, true
}

func (s *imageDigestService) putCached(key string, res ImageDigestResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for k, v := range s.cache {
		if !now.Before(v.expires) {
			delete(s.cache, k)
		}
	}
	if len(s.cache) >= imageDigestCacheMax {
		// Evict the entry expiring soonest.
		var oldestKey string
		var oldestExp time.Time
		first := true
		for k, v := range s.cache {
			if first || v.expires.Before(oldestExp) {
				oldestKey, oldestExp, first = k, v.expires, false
			}
		}
		if !first {
			delete(s.cache, oldestKey)
		}
	}
	res.Cached = false
	s.cache[key] = digestCacheEntry{result: res, expires: now.Add(imageDigestCacheTTL)}
}

func (s *imageDigestService) parseRef(image, tag string) (parsedImageRef, error) {
	if image == "" {
		return parsedImageRef{}, errors.New("image is required; provide a public registry image name without a tag or digest")
	}
	if len(image) > imageDigestMaxImageLen {
		return parsedImageRef{}, fmt.Errorf("image name exceeds %d characters; shorten the repository path", imageDigestMaxImageLen)
	}
	for i := 0; i < len(image); i++ {
		c := image[i]
		if c <= 0x20 || c >= 0x7f {
			return parsedImageRef{}, errors.New("image name contains whitespace or invalid characters; pass a clean ASCII repository name")
		}
	}
	if strings.Contains(image, "@") {
		return parsedImageRef{}, errors.New("image must not contain a digest (@...); pass the image name and tag separately")
	}
	if strings.Contains(image, "://") {
		return parsedImageRef{}, errors.New("image must not include a URL scheme; pass only registry/repository without https://")
	}
	if strings.ContainsAny(image, "?#\\") {
		return parsedImageRef{}, errors.New("image contains forbidden URL characters (?, # or \\); pass only registry/repository")
	}
	if strings.Contains(image, "%") {
		return parsedImageRef{}, errors.New("image must not contain percent-encoding (%); pass a plain repository name")
	}
	if strings.Contains(image, ":") {
		return parsedImageRef{}, errors.New("image must not contain a port or inline tag (:); pass the tag in the tag field and omit ports")
	}
	if strings.Contains(image, "..") || strings.Contains(image, "//") || strings.HasPrefix(image, "/") || strings.HasSuffix(image, "/") {
		return parsedImageRef{}, errors.New("image contains path traversal or empty segments; pass registry/repository with single slashes")
	}

	// Validate tag strictly.
	if tag == "" {
		return parsedImageRef{}, errors.New("tag is required; pass an explicit image tag (for example, 3.21 or 1.0.0)")
	}
	if len(tag) > imageDigestMaxTagLen {
		return parsedImageRef{}, fmt.Errorf("tag exceeds %d characters", imageDigestMaxTagLen)
	}
	if strings.Contains(tag, "..") || !imageTagRE.MatchString(tag) {
		return parsedImageRef{}, errors.New("invalid tag format; use 1-128 ASCII letters, digits, dots, underscores or hyphens, starting with an alphanumeric or underscore and without '..'")
	}

	first, rest, hasSlash := strings.Cut(image, "/")
	var reg publicRegistry
	var repo string
	if strings.Contains(first, ".") || first == "localhost" {
		host := strings.ToLower(first)
		if first != host {
			return parsedImageRef{}, errors.New("registry hostname must be lowercase")
		}
		found, ok := s.registries[host]
		if !ok {
			return parsedImageRef{}, fmt.Errorf("registry %q is not allowlisted; supported registries are: %s", first, supportedRegistryList)
		}
		if !hasSlash || rest == "" {
			return parsedImageRef{}, fmt.Errorf("image %q is missing a repository name after %s/", image, host)
		}
		reg = found
		repo = rest
	} else {
		reg = s.registries["docker.io"]
		repo = image
	}

	if reg.defaultLibraryNS && !strings.Contains(repo, "/") {
		repo = "library/" + repo
	}
	if len(repo) > imageDigestMaxRepoLen {
		return parsedImageRef{}, fmt.Errorf("repository name exceeds %d characters", imageDigestMaxRepoLen)
	}
	segments := strings.Split(repo, "/")
	if len(segments) == 0 || len(segments) > imageDigestMaxRepoSegments {
		return parsedImageRef{}, fmt.Errorf("repository path must have 1 to %d segments", imageDigestMaxRepoSegments)
	}
	for _, seg := range segments {
		if !repoSegmentRE.MatchString(seg) {
			return parsedImageRef{}, errors.New("invalid repository name; use lowercase letters, digits, dots, underscores or hyphens separated by single slashes")
		}
	}
	if reg.requiredRepoPrefix != "" && !strings.HasPrefix(repo, reg.requiredRepoPrefix) {
		return parsedImageRef{}, fmt.Errorf("only %s%s images are allowlisted on %s; choose a supported registry (%s)",
			reg.canonicalHost+"/", reg.requiredRepoPrefix, reg.canonicalHost, supportedRegistryList)
	}

	return parsedImageRef{registry: reg, repo: repo, tag: tag}, nil
}

type digestHTTPError struct {
	status int
	result string
	msg    string
}

func (e *digestHTTPError) Error() string { return e.msg }

func (g *Gateway) handleImageDigest(w http.ResponseWriter, r *http.Request, start time.Time, route *Route, rest string) {
	if r.URL.RawQuery != "" {
		g.auditImageDigest(route.Name, "-", http.StatusBadRequest, start, "bad_query")
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "query parameters are not allowed; send a JSON body with image and tag"})
		return
	}
	if ce := r.Header.Get("Content-Encoding"); ce != "" && !strings.EqualFold(ce, "identity") {
		g.auditImageDigest(route.Name, "-", http.StatusBadRequest, start, "bad_encoding")
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "encoded request bodies are not allowed; send plain JSON"})
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, imageDigestMaxReqBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			g.auditImageDigest(route.Name, "-", http.StatusRequestEntityTooLarge, start, "body_too_large")
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body too large; send only image and tag as JSON"})
		} else {
			g.auditImageDigest(route.Name, "-", http.StatusBadRequest, start, "bad_body")
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unreadable request body; send a JSON object with image and tag"})
		}
		return
	}
	var req imageDigestRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.Decode(new(any)) != io.EOF {
		g.auditImageDigest(route.Name, "-", http.StatusBadRequest, start, "invalid_json")
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body; send a single JSON object containing only image and tag strings"})
		return
	}

	ref, err := g.digest.parseRef(req.Image, req.Tag)
	if err != nil {
		g.auditImageDigest(route.Name, "-", http.StatusBadRequest, start, "invalid_ref")
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	host := ref.registry.canonicalHost
	if cached, ok := g.digest.getCached(ref.cacheKey()); ok {
		g.auditImageDigest(route.Name, host, http.StatusOK, start, "cache_hit")
		writeJSON(w, http.StatusOK, cached)
		return
	}
	if !g.digest.allowRate() {
		g.auditImageDigest(route.Name, host, http.StatusTooManyRequests, start, "rate_limited")
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many digest lookups; wait a few seconds and retry"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), g.digest.timeout)
	defer cancel()
	res, err := g.digest.resolve(ctx, ref)
	if err != nil {
		var hErr *digestHTTPError
		if errors.As(err, &hErr) {
			g.auditImageDigest(route.Name, host, hErr.status, start, hErr.result)
			writeJSON(w, hErr.status, map[string]string{"error": hErr.msg})
			return
		}
		g.auditImageDigest(route.Name, host, http.StatusBadGateway, start, "upstream_error")
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "failed to reach the container registry; verify the image name and retry later"})
		return
	}
	g.digest.putCached(ref.cacheKey(), res)
	g.auditImageDigest(route.Name, host, http.StatusOK, start, "ok")
	writeJSON(w, http.StatusOK, res)
}

func (g *Gateway) auditImageDigest(route, host string, status int, start time.Time, result string) {
	if g.Audit == nil {
		return
	}
	// Log registry host and outcome only, never the full repository/tag request.
	line, _ := json.Marshal(map[string]any{
		"ts":          time.Now().UTC().Format(time.RFC3339Nano),
		"component":   "credential-gateway",
		"route":       route,
		"host":        host,
		"result":      result,
		"status":      status,
		"duration_ms": time.Since(start).Milliseconds(),
	})
	g.auditMu.Lock()
	defer g.auditMu.Unlock()
	_, _ = g.Audit.Write(append(line, '\n'))
}

func (s *imageDigestService) resolve(ctx context.Context, ref parsedImageRef) (ImageDigestResult, error) {
	manifestURL := &url.URL{
		Scheme: "https",
		Host:   ref.registry.manifestHost,
		Path:   "/v2/" + ref.repo + "/manifests/" + ref.tag,
	}
	resp, err := s.fetchManifest(ctx, ref, manifestURL, "")
	if err != nil {
		return ImageDigestResult{}, err
	}

	if resp.StatusCode == http.StatusUnauthorized {
		challenge := resp.Header.Get("WWW-Authenticate")
		_ = resp.Body.Close()
		if ref.registry.authHost == "" {
			return ImageDigestResult{}, &digestHTTPError{
				status: http.StatusForbidden,
				result: "auth_required",
				msg:    "registry requires authentication for this image; only public anonymous images are supported",
			}
		}
		token, tokErr := s.fetchAnonymousToken(ctx, ref, challenge)
		if tokErr != nil {
			return ImageDigestResult{}, tokErr
		}
		resp, err = s.fetchManifest(ctx, ref, manifestURL, token)
		if err != nil {
			return ImageDigestResult{}, err
		}
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
		// handled below
	case http.StatusNotFound:
		return ImageDigestResult{}, &digestHTTPError{
			status: http.StatusNotFound,
			result: "not_found",
			msg:    fmt.Sprintf("image %s/%s:%s was not found; check the repository name and tag", ref.registry.canonicalHost, ref.repo, ref.tag),
		}
	case http.StatusUnauthorized, http.StatusForbidden:
		return ImageDigestResult{}, &digestHTTPError{
			status: http.StatusForbidden,
			result: "forbidden",
			msg:    "registry refused anonymous access; verify the image is public",
		}
	case http.StatusTooManyRequests:
		return ImageDigestResult{}, &digestHTTPError{
			status: http.StatusTooManyRequests,
			result: "upstream_rate_limited",
			msg:    "registry rate limit reached; wait briefly and retry",
		}
	default:
		return ImageDigestResult{}, &digestHTTPError{
			status: http.StatusBadGateway,
			result: "upstream_status",
			msg:    fmt.Sprintf("registry returned HTTP %d; verify the image reference and retry later", resp.StatusCode),
		}
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, imageDigestMaxManifestBytes+1))
	if err != nil {
		return ImageDigestResult{}, &digestHTTPError{
			status: http.StatusBadGateway,
			result: "read_failed",
			msg:    "failed to read manifest response from the registry; retry later",
		}
	}
	if len(body) > imageDigestMaxManifestBytes {
		return ImageDigestResult{}, &digestHTTPError{
			status: http.StatusBadGateway,
			result: "manifest_too_large",
			msg:    "registry manifest exceeded the 2 MiB size limit",
		}
	}

	sum := sha256.Sum256(body)
	computed := "sha256:" + hex.EncodeToString(sum[:])
	if hdr := strings.TrimSpace(resp.Header.Get("Docker-Content-Digest")); hdr != "" {
		if !sha256RE.MatchString(hdr) {
			return ImageDigestResult{}, &digestHTTPError{
				status: http.StatusBadGateway,
				result: "invalid_digest_header",
				msg:    "registry returned an unsupported or malformed Docker-Content-Digest header",
			}
		}
		if hdr != computed {
			return ImageDigestResult{}, &digestHTTPError{
				status: http.StatusBadGateway,
				result: "digest_mismatch",
				msg:    "manifest digest mismatch between registry header and response body; refusing unverified result",
			}
		}
	}

	mediaType, platforms, err := parseManifestMetadata(body, resp.Header.Get("Content-Type"))
	if err != nil {
		return ImageDigestResult{}, &digestHTTPError{
			status: http.StatusBadGateway,
			result: "invalid_manifest",
			msg:    err.Error(),
		}
	}

	return ImageDigestResult{
		Reference:  ref.canonicalRef(computed),
		Registry:   ref.registry.canonicalHost,
		Repository: ref.repo,
		Tag:        ref.tag,
		Digest:     computed,
		MediaType:  mediaType,
		Platforms:  platforms,
	}, nil
}

func (s *imageDigestService) fetchManifest(ctx context.Context, ref parsedImageRef, target *url.URL, bearerToken string) (*http.Response, error) {
	current := target
	for hop := 0; hop <= 1; hop++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, current.String(), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", imageDigestAccept)
		req.Header.Set("Accept-Encoding", "identity")
		if bearerToken != "" {
			req.Header.Set("Authorization", "Bearer "+bearerToken)
		}
		resp, err := s.client.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusMovedPermanently ||
			resp.StatusCode == http.StatusFound ||
			resp.StatusCode == http.StatusTemporaryRedirect ||
			resp.StatusCode == http.StatusPermanentRedirect {
			loc := resp.Header.Get("Location")
			_ = resp.Body.Close()
			if hop >= 1 {
				return nil, &digestHTTPError{
					status: http.StatusBadGateway,
					result: "too_many_redirects",
					msg:    "registry returned too many redirects",
				}
			}
			next, rErr := validateManifestRedirect(ref, current, loc)
			if rErr != nil {
				return nil, &digestHTTPError{
					status: http.StatusBadGateway,
					result: "redirect_refused",
					msg:    rErr.Error(),
				}
			}
			current = next
			continue
		}
		return resp, nil
	}
	return nil, errors.New("redirect loop")
}

func validateManifestRedirect(ref parsedImageRef, base *url.URL, location string) (*url.URL, error) {
	if len(ref.registry.redirectHosts) == 0 || ref.registry.redirectPathPrefix == "" {
		return nil, errors.New("registry returned an unexpected redirect")
	}
	if location == "" {
		return nil, errors.New("registry redirect had no Location header")
	}
	u, err := base.Parse(location)
	if err != nil {
		return nil, errors.New("registry redirect Location is invalid")
	}
	if u.Scheme != "https" || u.User != nil || u.Fragment != "" {
		return nil, errors.New("registry redirect must use plain https without userinfo or fragment")
	}
	port := u.Port()
	if port != "" && port != "443" {
		return nil, errors.New("registry redirect must use port 443")
	}
	host := strings.ToLower(u.Hostname())
	if !ref.registry.redirectHosts[host] {
		return nil, errors.New("registry redirected to a host outside the fixed allowlist")
	}
	wantPath := ref.registry.redirectPathPrefix + ref.repo + "/manifests/" + ref.tag
	if u.Path != wantPath || u.RawPath != "" {
		return nil, errors.New("registry redirected to an unexpected manifest path")
	}
	cleanQuery := url.Values{}
	for k, vals := range u.Query() {
		if k != "rid" || len(vals) != 1 || !ridRE.MatchString(vals[0]) {
			return nil, errors.New("registry redirect contained unexpected query parameters")
		}
		cleanQuery.Set(k, vals[0])
	}
	return &url.URL{
		Scheme:   "https",
		Host:     host,
		Path:     wantPath,
		RawQuery: cleanQuery.Encode(),
	}, nil
}

func (s *imageDigestService) fetchAnonymousToken(ctx context.Context, ref parsedImageRef, wwwAuth string) (string, error) {
	realm, service, scope, err := parseBearerChallenge(wwwAuth)
	if err != nil {
		return "", &digestHTTPError{
			status: http.StatusForbidden,
			result: "bad_auth_challenge",
			msg:    "registry returned an unsupported authentication challenge; only public anonymous images are supported",
		}
	}
	realmURL, err := url.Parse(realm)
	if err != nil || realmURL.Scheme != "https" || realmURL.User != nil || realmURL.Fragment != "" || realmURL.RawQuery != "" {
		return "", &digestHTTPError{
			status: http.StatusBadGateway,
			result: "auth_host_refused",
			msg:    "registry token realm URL was refused by policy",
		}
	}
	port := realmURL.Port()
	if (port != "" && port != "443") ||
		!strings.EqualFold(realmURL.Hostname(), ref.registry.authHost) ||
		realmURL.Path != ref.registry.authPath {
		return "", &digestHTTPError{
			status: http.StatusBadGateway,
			result: "auth_host_refused",
			msg:    "registry token endpoint is not in the fixed auth allowlist",
		}
	}
	if ref.registry.authService != "" && service != "" && service != ref.registry.authService {
		return "", &digestHTTPError{
			status: http.StatusBadGateway,
			result: "auth_service_refused",
			msg:    "registry authentication service did not match the expected value",
		}
	}
	// Never forward arbitrary or elevated scopes; lock to pull on the exact requested repo.
	allowedScope := "repository:" + ref.repo + ":pull"
	reqScope := allowedScope
	if scope != "" {
		if scope == allowedScope {
			reqScope = allowedScope
		} else if ref.registry.allowAWSScope && scope == "aws" {
			reqScope = "aws"
		} else {
			return "", &digestHTTPError{
				status: http.StatusBadGateway,
				result: "auth_scope_refused",
				msg:    "registry requested an unexpected token scope; only read-only pull is allowed",
			}
		}
	}
	tokService := ref.registry.authService
	if tokService == "" {
		tokService = service
	}
	q := url.Values{}
	if tokService != "" {
		q.Set("service", tokService)
	}
	q.Set("scope", reqScope)
	tokenURL := &url.URL{
		Scheme:   "https",
		Host:     ref.registry.authHost,
		Path:     ref.registry.authPath,
		RawQuery: q.Encode(),
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, tokenURL.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := s.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", &digestHTTPError{
			status: http.StatusForbidden,
			result: "token_denied",
			msg:    "registry refused to issue an anonymous pull token; verify the image is public",
		}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, imageDigestMaxTokenBytes+1))
	if err != nil || len(raw) > imageDigestMaxTokenBytes {
		return "", &digestHTTPError{
			status: http.StatusBadGateway,
			result: "token_too_large",
			msg:    "registry token response could not be read safely",
		}
	}
	var tokResp struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(raw, &tokResp); err != nil {
		return "", &digestHTTPError{
			status: http.StatusBadGateway,
			result: "token_invalid",
			msg:    "registry returned an invalid token payload",
		}
	}
	tok := tokResp.Token
	if tok == "" {
		tok = tokResp.AccessToken
	}
	if tok == "" || len(tok) > imageDigestMaxTokenLen || strings.ContainsAny(tok, " \t\r\n\x00") {
		return "", &digestHTTPError{
			status: http.StatusBadGateway,
			result: "token_invalid",
			msg:    "registry returned an empty or malformed anonymous token",
		}
	}
	return tok, nil
}

func parseBearerChallenge(header string) (realm, service, scope string, err error) {
	trimmed := strings.TrimSpace(header)
	if len(trimmed) < 7 || !strings.EqualFold(trimmed[:7], "Bearer ") {
		return "", "", "", errors.New("not a Bearer challenge")
	}
	params := trimmed[7:]
	matches := authParamRE.FindAllStringSubmatch(params, -1)
	if len(matches) == 0 {
		return "", "", "", errors.New("empty Bearer parameters")
	}
	for _, m := range matches {
		switch strings.ToLower(m[1]) {
		case "realm":
			realm = m[2]
		case "service":
			service = m[2]
		case "scope":
			scope = m[2]
		}
	}
	if realm == "" {
		return "", "", "", errors.New("missing realm")
	}
	return realm, service, scope, nil
}

func parseManifestMetadata(body []byte, contentType string) (string, []string, error) {
	var doc struct {
		MediaType string `json:"mediaType"`
		Manifests []struct {
			Platform *struct {
				OS           string `json:"os"`
				Architecture string `json:"architecture"`
				Variant      string `json:"variant"`
			} `json:"platform"`
		} `json:"manifests"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return "", nil, errors.New("registry returned invalid manifest JSON")
	}
	mediaType := strings.TrimSpace(doc.MediaType)
	if mediaType == "" {
		mediaType, _, _ = strings.Cut(contentType, ";")
		mediaType = strings.TrimSpace(mediaType)
	}
	if !allowedManifestMediaTypes[mediaType] {
		return "", nil, errors.New("registry returned an unsupported manifest media type")
	}
	seen := make(map[string]bool)
	platforms := make([]string, 0, len(doc.Manifests))
	for _, m := range doc.Manifests {
		if m.Platform == nil {
			continue
		}
		osName := strings.TrimSpace(m.Platform.OS)
		arch := strings.TrimSpace(m.Platform.Architecture)
		if osName == "" || arch == "" || (osName == "unknown" && arch == "unknown") {
			continue
		}
		p := osName + "/" + arch
		if v := strings.TrimSpace(m.Platform.Variant); v != "" {
			p += "/" + v
		}
		if !seen[p] {
			seen[p] = true
			platforms = append(platforms, p)
		}
	}
	sort.Strings(platforms)
	return mediaType, platforms, nil
}
