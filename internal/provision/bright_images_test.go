package provision

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const testRev = "0123456789abcdef0123456789abcdef01234567"

type fakeRegistry struct {
	*httptest.Server
	digest     string
	missing    map[string]bool
	basicUsers []string
}

func newFakeRegistry(t *testing.T) *fakeRegistry {
	t.Helper()
	r := &fakeRegistry{digest: "sha256:" + strings.Repeat("a", 64), missing: map[string]bool{}}
	r.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/token" {
			if user, pass, ok := req.BasicAuth(); ok {
				r.basicUsers = append(r.basicUsers, user+":"+pass)
			}
			if req.URL.Query().Get("service") != "fake" || !strings.HasPrefix(req.URL.Query().Get("scope"), "repository:example-owner/aitown-") {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"token":"pull-token"}`))
			return
		}
		repo, ok := strings.CutSuffix(strings.TrimPrefix(req.URL.Path, "/v2/"), "/manifests/sha-"+testRev)
		if !ok || req.Method != http.MethodHead || !strings.Contains(req.Header.Get("Accept"), "oci.image.index") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if req.Header.Get("Authorization") != "Bearer pull-token" {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token",service="fake",scope="repository:%s:pull"`, r.URL, repo))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.missing[strings.TrimPrefix(repo, "example-owner/aitown-")] {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Docker-Content-Digest", r.digest)
	}))
	t.Cleanup(r.Close)
	return r
}

func (r *fakeRegistry) options(t *testing.T, cosign func(context.Context, ...string) ([]byte, error)) BrightImagesSyncOptions {
	return BrightImagesSyncOptions{
		KeyPath:       "trusted.pub",
		Repository:    "example-owner/example.repo",
		ImagePrefix:   strings.TrimPrefix(r.URL, "https://") + "/example-owner",
		TargetRev:     testRev,
		ImagesEnvPath: filepath.Join(t.TempDir(), "state", "bright-images.env"),
		HTTPClient:    r.Client(),
		Cosign:        cosign,
	}
}

func dsse(predicate string) string {
	statement := `{"predicateType":"https://slsa.dev/provenance/v1","predicate":` + predicate + `}`
	return `{"payloadType":"application/vnd.in-toto+json","payload":"` + base64.StdEncoding.EncodeToString([]byte(statement)) + `"}` + "\n"
}

// provenance is the SLSA statement CI attests for one image of one commit.
func provenance(image, key, commit string) string {
	return dsse(`{"buildDefinition":{"externalParameters":{"image":"` + image + `"},"resolvedDependencies":[{"uri":"git+https://github.com/example-owner/example.repo","digest":{"` + key +
		`":"` + commit + `"}}]},"runDetails":{"builder":{"id":"https://github.com/example-owner/example.repo/.github/workflows/bright-images.yml"}}}`)
}

// cosignReturning answers `verify-attestation` with the attestation of the image named in the verified reference.
func cosignReturning(attestation func(image string) string, calls *[][]string) func(context.Context, ...string) ([]byte, error) {
	return func(_ context.Context, args ...string) ([]byte, error) {
		if calls != nil {
			*calls = append(*calls, args)
		}
		if args[0] != "verify-attestation" {
			return nil, nil
		}
		ref := args[len(args)-1]
		name := ref[strings.LastIndex(ref, "/")+1 : strings.Index(ref, "@")]
		return []byte(attestation(strings.TrimPrefix(name, "aitown-"))), nil
	}
}

func TestSyncBrightImagesHappyPath(t *testing.T) {
	reg := newFakeRegistry(t)
	var calls [][]string
	// Newline-delimited: an unrelated older build of the same digest, then the one for the target commit.
	att := func(image string) string {
		return provenance(image, "gitCommit", strings.Repeat("f", 40)) + provenance(image, "gitCommit", testRev)
	}
	opts := reg.options(t, cosignReturning(att, &calls))
	opts.RegistryToken = "registry-secret"

	report, err := SyncBrightImages(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != BrightImagesStatusSynced || len(report.Digests) != 6 {
		t.Fatalf("unexpected report %+v", report)
	}
	if len(calls) != 12 {
		t.Fatalf("expected verify + verify-attestation per image, got %d calls", len(calls))
	}
	for _, c := range calls {
		if !slices.Contains(c, opts.KeyPath) || !slices.Contains(c, "--rekor-threshold=0") || !strings.HasSuffix(c[len(c)-1], "@"+reg.digest) {
			t.Fatalf("cosign call not pinned: %v", c)
		}
	}
	if len(reg.basicUsers) == 0 || reg.basicUsers[0] != "token:registry-secret" {
		t.Fatalf("registry token not used for the token exchange: %v", reg.basicUsers)
	}
	raw, err := os.ReadFile(opts.ImagesEnvPath)
	if err != nil {
		t.Fatal(err)
	}
	vals, err := parseDotenvFile(opts.ImagesEnvPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(vals) != 7 || vals["AITOWN_IMAGES_REVISION"] != testRev || vals["AITOWN_SANDBOX_EGRESS_PROXY_DIGEST"] != reg.digest {
		t.Fatalf("unexpected file:\n%s", raw)
	}
	if st, _ := os.Stat(opts.ImagesEnvPath); st.Mode().Perm() != 0o644 {
		t.Fatalf("mode = %v, want 0644", st.Mode().Perm())
	}

	// A second run replaces the file atomically and leaves no temporary files behind.
	if _, err := SyncBrightImages(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	again, _ := os.ReadFile(opts.ImagesEnvPath)
	entries, _ := os.ReadDir(filepath.Dir(opts.ImagesEnvPath))
	if string(again) != string(raw) || len(entries) != 1 {
		t.Fatalf("rewrite changed contents or left temp files: %v\n%s", entries, again)
	}
}

func TestSyncBrightImagesWaitingCI(t *testing.T) {
	reg := newFakeRegistry(t)
	reg.missing["hermes"] = true
	reg.missing["sandbox-base"] = true
	var calls [][]string
	opts := reg.options(t, cosignReturning(func(image string) string { return provenance(image, "sha1", testRev) }, &calls))
	report, err := SyncBrightImages(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != BrightImagesStatusWaitingCI || !slices.Equal(report.Missing, []string{"hermes", "sandbox-base"}) || len(calls) != 0 {
		t.Fatalf("unexpected report %+v calls=%v", report, calls)
	}
	if _, err := os.Stat(opts.ImagesEnvPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("nothing may be written while waiting for CI: %v", err)
	}
}

func TestSyncBrightImagesFailsClosed(t *testing.T) {
	failSignature := func(context.Context, ...string) ([]byte, error) { return nil, errors.New("no matching signatures") }
	same := func(image string) string { return provenance(image, "sha1", testRev) }
	cases := map[string]struct {
		cosign func(context.Context, ...string) ([]byte, error)
		digest string
		want   string
	}{
		"signature": {cosign: failSignature, want: "no matching signatures"},
		"commit mismatch": {cosign: cosignReturning(func(image string) string {
			return provenance(image, "gitCommit", strings.Repeat("b", 40))
		}, nil), want: "not " + testRev},
		"missing commit": {cosign: cosignReturning(func(string) string { return dsse(`{"buildDefinition":{}}`) }, nil),
			want: "no SLSA v1 provenance"},
		"no attestation": {cosign: cosignReturning(func(string) string { return "" }, nil), want: "no SLSA v1 provenance"},
		"invalid digest": {cosign: cosignReturning(same, nil), digest: "sha256:abc", want: "invalid digest"},
		"placeholder":    {cosign: cosignReturning(same, nil), digest: placeholderDigest, want: "placeholder"},
		// The signature and the commit of another image of the same commit: the image name must match too.
		"swapped image": {cosign: cosignReturning(func(string) string { return provenance("sandbox-base", "gitCommit", testRev) }, nil),
			want: "attested as aitown-sandbox-base, not aitown-hermes"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			reg := newFakeRegistry(t)
			if tc.digest != "" {
				reg.digest = tc.digest
			}
			opts := reg.options(t, tc.cosign)
			_, err := SyncBrightImages(context.Background(), opts)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if _, err := os.Stat(opts.ImagesEnvPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("file written despite failure: %v", err)
			}
		})
	}
}

func TestSyncBrightImagesCheckOnlyDoesNotWrite(t *testing.T) {
	reg := newFakeRegistry(t)
	opts := reg.options(t, cosignReturning(func(image string) string { return provenance(image, "sha1", testRev) }, nil))
	opts.CheckOnly = true
	report, err := SyncBrightImages(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != BrightImagesStatusVerified || len(report.Digests) != 6 {
		t.Fatalf("unexpected report %+v", report)
	}
	if _, err := os.Stat(opts.ImagesEnvPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("check-only wrote the file: %v", err)
	}
}

func TestSyncBrightImagesValidatesInput(t *testing.T) {
	valid := BrightImagesSyncOptions{Repository: "o/r", ImagePrefix: "ghcr.io/o", TargetRev: testRev}
	for name, mutate := range map[string]func(*BrightImagesSyncOptions){
		"repository": func(o *BrightImagesSyncOptions) { o.Repository = "o/r/x" },
		"prefix":     func(o *BrightImagesSyncOptions) { o.ImagePrefix = "https://ghcr.io/o" },
		"short sha":  func(o *BrightImagesSyncOptions) { o.TargetRev = testRev[:12] },
		"upper sha":  func(o *BrightImagesSyncOptions) { o.TargetRev = strings.ToUpper(testRev) },
	} {
		opts := valid
		mutate(&opts)
		if _, err := SyncBrightImages(context.Background(), opts); err == nil {
			t.Errorf("%s: expected a validation error", name)
		}
	}
}

// An installation with agents disabled never needs the agent digests: they are neither resolved nor written. One
// with agents enabled verifies all eleven images, and an agent image CI has not published yet keeps the whole
// sync waiting instead of writing a partial file.
func TestSyncBrightImagesAgents(t *testing.T) {
	reg := newFakeRegistry(t)
	att := func(image string) string { return provenance(image, "gitCommit", testRev) }

	// Without IncludeAgents the agent images are never asked for.
	var calls [][]string
	opts := reg.options(t, cosignReturning(att, &calls))
	report, err := SyncBrightImages(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != BrightImagesStatusSynced || len(report.Digests) != 6 {
		t.Fatalf("unexpected report %+v", report)
	}
	for _, name := range BrightAgentImageNames {
		if _, ok := report.Digests[BrightImageDigestVar(name)]; ok {
			t.Errorf("agent digest %s resolved without IncludeAgents", name)
		}
	}
	if len(calls) != 12 {
		t.Fatalf("expected 2 cosign calls per factory image only, got %d", len(calls))
	}

	// With IncludeAgents and without IncludeAgy the four other agent images are verified and written: agy is
	// built by CI either way, but an installation needs its digest only when it is enabled.
	calls = nil
	opts.IncludeAgents = true
	opts.ImagesEnvPath = filepath.Join(t.TempDir(), "bright-images.env")
	report, err = SyncBrightImages(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != BrightImagesStatusSynced || len(report.Digests) != 10 {
		t.Fatalf("unexpected report %+v", report)
	}
	if _, ok := report.Digests[BrightImageDigestVar("agent-agy")]; ok {
		t.Error("agent-agy digest resolved without IncludeAgy")
	}
	if len(calls) != 20 {
		t.Fatalf("expected 2 cosign calls per factory and enabled agent image, got %d", len(calls))
	}

	// With IncludeAgy all eleven images are verified and written.
	calls = nil
	opts.IncludeAgy = true
	opts.ImagesEnvPath = filepath.Join(t.TempDir(), "bright-images.env")
	report, err = SyncBrightImages(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != BrightImagesStatusSynced || len(report.Digests) != 11 {
		t.Fatalf("unexpected report %+v", report)
	}
	if len(calls) != 22 {
		t.Fatalf("expected 2 cosign calls per agent image too, got %d", len(calls))
	}
	for _, name := range BrightAgentImageNames {
		if got := report.Digests[BrightImageDigestVar(name)]; got != reg.digest {
			t.Errorf("%s digest = %q, want %q", name, got, reg.digest)
		}
	}
	vals, err := parseDotenvFile(opts.ImagesEnvPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(vals) != 12 {
		t.Fatalf("images env must hold the revision and 11 digests, got %d entries", len(vals))
	}
	if vals["AITOWN_AGENT_CLAUDE_DIGEST"] != reg.digest || vals["AITOWN_HERMES_DIGEST"] != reg.digest {
		t.Fatalf("unexpected file:\n%v", vals)
	}

	// An unpublished enabled agent image blocks the whole installation, not just that image.
	reg.missing["agent-agy"] = true
	opts.ImagesEnvPath = filepath.Join(t.TempDir(), "bright-images.env")
	report, err = SyncBrightImages(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != BrightImagesStatusWaitingCI || !slices.Equal(report.Missing, []string{"agent-agy"}) {
		t.Fatalf("unexpected report %+v", report)
	}
	if _, err := os.Stat(opts.ImagesEnvPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("nothing may be written while an agent image is missing: %v", err)
	}
}
