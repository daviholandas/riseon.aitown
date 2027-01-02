package dispatch

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func writeStaticTestFiles(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string][]byte{
		"index.html":                 []byte("<!doctype html><html><body>" + strings.Repeat("AI Town Software Factory ", 40) + "</body></html>"),
		"manifest.webmanifest":       []byte(`{"name":"AI Town","short_name":"AI Town","display":"standalone","icons":[{"src":"icons/icon-192.png","sizes":"192x192","type":"image/png"}]}` + strings.Repeat(" ", 120)),
		"favicon.svg":                []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64">` + strings.Repeat(`<rect width="10" height="10"/>`, 20) + `</svg>`),
		"assets/index-B6Ved9UC.js":   []byte("console.log('ok');\n" + strings.Repeat("export const v = 12345;\n", 40)),
		"assets/index-D54RERal.css":  []byte(strings.Repeat(".panel { color: #f3f6fc; background: #0e121b; }\n", 30)),
		"assets/font-D8GKaX3O.woff2": bytes.Repeat([]byte{0x77, 0x4f, 0x46, 0x32, 0x91, 0x3c, 0xa5, 0x11}, 32),
		"icons/icon-192.png":         append([]byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}, bytes.Repeat([]byte{0xde, 0xad, 0xbe, 0xef}, 32)...),
		"tiny.txt":                   []byte("hi"),
		"assets/unhashed.js":         []byte("console.log('unhashed');"),
		"nested/page.html":           []byte("<!doctype html><p>nested</p>" + strings.Repeat("x", 100)),
	}
	for rel, content := range files {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func gunzipAll(t *testing.T, data []byte) []byte {
	t.Helper()
	gr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer gr.Close()
	out, err := io.ReadAll(gr)
	if err != nil {
		t.Fatalf("gunzip: %v", err)
	}
	return out
}

func assertSecurityHeaders(t *testing.T, h http.Header) {
	t.Helper()
	want := map[string]string{
		"X-Content-Type-Options":  "nosniff",
		"Referrer-Policy":         "no-referrer",
		"Content-Security-Policy": "default-src 'self'; object-src 'none'; frame-ancestors 'none'; form-action 'self'; base-uri 'none'",
	}
	for k, v := range want {
		if got := h.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
}

func TestStaticHandlerCompressionAndHeaders(t *testing.T) {
	f := newFixture(t)
	f.s.cfg.StaticDir = writeStaticTestFiles(t)
	h := f.s.Handler()

	// Compressible hashed JS asset with Accept-Encoding: gzip.
	req := httptest.NewRequest(http.MethodGet, "/assets/index-B6Ved9UC.js", nil)
	req.Header.Set("Accept-Encoding", "gzip, br")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("js status = %d, want 200", rec.Code)
	}
	assertSecurityHeaders(t, rec.Header())
	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("js Content-Encoding = %q, want gzip", got)
	}
	if got := rec.Header().Get("Vary"); !strings.Contains(got, "Accept-Encoding") {
		t.Fatalf("js Vary = %q, want Accept-Encoding", got)
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/javascript") {
		t.Fatalf("js Content-Type = %q, want text/javascript", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != staticImmutableCache {
		t.Fatalf("js Cache-Control = %q, want %q", got, staticImmutableCache)
	}
	rawJS, err := os.ReadFile(filepath.Join(f.s.cfg.StaticDir, "assets/index-B6Ved9UC.js"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gunzipAll(t, rec.Body.Bytes()), rawJS) {
		t.Fatalf("gunzipped JS does not match source file")
	}
	if cl, err := strconv.Atoi(rec.Header().Get("Content-Length")); err != nil || cl != rec.Body.Len() {
		t.Fatalf("js Content-Length = %q, body len = %d", rec.Header().Get("Content-Length"), rec.Body.Len())
	}
	gzETag := rec.Header().Get("ETag")

	// Same asset without gzip: uncompressed, still has Vary: Accept-Encoding, distinct ETag.
	reqPlain := httptest.NewRequest(http.MethodGet, "/assets/index-B6Ved9UC.js", nil)
	recPlain := httptest.NewRecorder()
	h.ServeHTTP(recPlain, reqPlain)
	if recPlain.Code != http.StatusOK {
		t.Fatalf("plain js status = %d", recPlain.Code)
	}
	if got := recPlain.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("plain js Content-Encoding = %q, want empty", got)
	}
	if got := recPlain.Header().Get("Vary"); !strings.Contains(got, "Accept-Encoding") {
		t.Fatalf("plain js Vary = %q, want Accept-Encoding", got)
	}
	if !bytes.Equal(recPlain.Body.Bytes(), rawJS) {
		t.Fatalf("plain JS does not match source file")
	}
	plainETag := recPlain.Header().Get("ETag")
	if plainETag == "" || plainETag == gzETag {
		t.Fatalf("expected distinct ETags: plain=%q gz=%q", plainETag, gzETag)
	}

	// gzip;q=0 must NOT compress.
	reqQ0 := httptest.NewRequest(http.MethodGet, "/assets/index-B6Ved9UC.js", nil)
	reqQ0.Header.Set("Accept-Encoding", "*, gzip;q=0")
	recQ0 := httptest.NewRecorder()
	h.ServeHTTP(recQ0, reqQ0)
	if got := recQ0.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("q=0 Content-Encoding = %q, want empty", got)
	}

	// index.html (via /) and manifest.webmanifest must be revalidated and compressed.
	for _, tc := range []struct {
		path string
		mime string
	}{
		{"/", "text/html"},
		{"/index.html", "text/html"},
		{"/manifest.webmanifest", "application/manifest+json"},
		{"/favicon.svg", "image/svg+xml"},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d", tc.path, rec.Code)
		}
		assertSecurityHeaders(t, rec.Header())
		if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
			t.Errorf("%s Content-Encoding = %q, want gzip", tc.path, got)
		}
		if got := rec.Header().Get("Cache-Control"); got != staticRevalidate {
			t.Errorf("%s Cache-Control = %q, want %q", tc.path, got, staticRevalidate)
		}
		if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, tc.mime) {
			t.Errorf("%s Content-Type = %q, want prefix %q", tc.path, got, tc.mime)
		}
		if got := rec.Header().Get("Vary"); !strings.Contains(got, "Accept-Encoding") {
			t.Errorf("%s Vary = %q, want Accept-Encoding", tc.path, got)
		}
	}

	// Unhashed file under assets/ must revalidate, not be marked immutable.
	reqUH := httptest.NewRequest(http.MethodGet, "/assets/unhashed.js", nil)
	recUH := httptest.NewRecorder()
	h.ServeHTTP(recUH, reqUH)
	if got := recUH.Header().Get("Cache-Control"); got != staticRevalidate {
		t.Fatalf("unhashed asset Cache-Control = %q, want %q", got, staticRevalidate)
	}

	// Tiny file where gzip would inflate it stays uncompressed.
	reqTiny := httptest.NewRequest(http.MethodGet, "/tiny.txt", nil)
	reqTiny.Header.Set("Accept-Encoding", "gzip")
	recTiny := httptest.NewRecorder()
	h.ServeHTTP(recTiny, reqTiny)
	if got := recTiny.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("tiny.txt Content-Encoding = %q, want empty", got)
	}
	if recTiny.Body.String() != "hi" {
		t.Fatalf("tiny.txt body = %q, want hi", recTiny.Body.String())
	}
}

func TestStaticHandlerNoDoubleCompression(t *testing.T) {
	f := newFixture(t)
	f.s.cfg.StaticDir = writeStaticTestFiles(t)
	h := f.s.Handler()

	for _, tc := range []struct {
		path string
		mime string
		file string
	}{
		{"/assets/font-D8GKaX3O.woff2", "font/woff2", "assets/font-D8GKaX3O.woff2"},
		{"/icons/icon-192.png", "image/png", "icons/icon-192.png"},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d", tc.path, rec.Code)
		}
		assertSecurityHeaders(t, rec.Header())
		if got := rec.Header().Get("Content-Encoding"); got != "" {
			t.Errorf("%s Content-Encoding = %q, want empty (no double compression)", tc.path, got)
		}
		if got := rec.Header().Get("Vary"); strings.Contains(got, "Accept-Encoding") {
			t.Errorf("%s Vary = %q, should not vary on Accept-Encoding", tc.path, got)
		}
		if got := rec.Header().Get("Content-Type"); got != tc.mime {
			t.Errorf("%s Content-Type = %q, want %q", tc.path, got, tc.mime)
		}
		want, err := os.ReadFile(filepath.Join(f.s.cfg.StaticDir, tc.file))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(rec.Body.Bytes(), want) {
			t.Errorf("%s body mismatch", tc.path)
		}
	}
}

func TestStaticHandlerHeadAndConditionalRequests(t *testing.T) {
	f := newFixture(t)
	f.s.cfg.StaticDir = writeStaticTestFiles(t)
	h := f.s.Handler()

	// GET compressed to obtain headers.
	getReq := httptest.NewRequest(http.MethodGet, "/assets/index-D54RERal.css", nil)
	getReq.Header.Set("Accept-Encoding", "gzip")
	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET status = %d", getRec.Code)
	}
	gzETag := getRec.Header().Get("ETag")
	lastMod := getRec.Header().Get("Last-Modified")

	// HEAD compressed: matching headers, empty body.
	headReq := httptest.NewRequest(http.MethodHead, "/assets/index-D54RERal.css", nil)
	headReq.Header.Set("Accept-Encoding", "gzip")
	headRec := httptest.NewRecorder()
	h.ServeHTTP(headRec, headReq)
	if headRec.Code != http.StatusOK {
		t.Fatalf("HEAD status = %d", headRec.Code)
	}
	if headRec.Body.Len() != 0 {
		t.Fatalf("HEAD body len = %d, want 0", headRec.Body.Len())
	}
	for _, hdr := range []string{"Content-Encoding", "Content-Type", "Content-Length", "ETag", "Cache-Control", "Vary"} {
		if got, want := headRec.Header().Get(hdr), getRec.Header().Get(hdr); got != want {
			t.Errorf("HEAD %s = %q, GET = %q", hdr, got, want)
		}
	}
	assertSecurityHeaders(t, headRec.Header())

	// If-None-Match with gzipped ETag returns 304.
	inmReq := httptest.NewRequest(http.MethodGet, "/assets/index-D54RERal.css", nil)
	inmReq.Header.Set("Accept-Encoding", "gzip")
	inmReq.Header.Set("If-None-Match", gzETag)
	inmRec := httptest.NewRecorder()
	h.ServeHTTP(inmRec, inmReq)
	if inmRec.Code != http.StatusNotModified {
		t.Fatalf("If-None-Match status = %d, want 304", inmRec.Code)
	}
	if inmRec.Body.Len() != 0 {
		t.Fatalf("304 body len = %d, want 0", inmRec.Body.Len())
	}
	if got := inmRec.Header().Get("ETag"); got != gzETag {
		t.Errorf("304 ETag = %q, want %q", got, gzETag)
	}
	if got := inmRec.Header().Get("Vary"); !strings.Contains(got, "Accept-Encoding") {
		t.Errorf("304 Vary = %q, want Accept-Encoding", got)
	}
	if got := inmRec.Header().Get("Content-Encoding"); got != "" {
		t.Errorf("304 Content-Encoding = %q, want empty", got)
	}
	assertSecurityHeaders(t, inmRec.Header())

	// If-None-Match with the gzipped ETag on an identity request does NOT match (200).
	mismatchReq := httptest.NewRequest(http.MethodGet, "/assets/index-D54RERal.css", nil)
	mismatchReq.Header.Set("If-None-Match", gzETag)
	mismatchRec := httptest.NewRecorder()
	h.ServeHTTP(mismatchRec, mismatchReq)
	if mismatchRec.Code != http.StatusOK {
		t.Fatalf("mismatched encoding If-None-Match status = %d, want 200", mismatchRec.Code)
	}

	// If-Modified-Since returns 304.
	imsReq := httptest.NewRequest(http.MethodGet, "/assets/index-D54RERal.css", nil)
	imsReq.Header.Set("Accept-Encoding", "gzip")
	imsReq.Header.Set("If-Modified-Since", lastMod)
	imsRec := httptest.NewRecorder()
	h.ServeHTTP(imsRec, imsReq)
	if imsRec.Code != http.StatusNotModified {
		t.Fatalf("If-Modified-Since status = %d, want 304", imsRec.Code)
	}
}

func TestStaticHandlerMethodTraversalAndMissing(t *testing.T) {
	f := newFixture(t)
	f.s.cfg.StaticDir = writeStaticTestFiles(t)
	h := f.s.Handler()

	postReq := httptest.NewRequest(http.MethodPost, "/", nil)
	postRec := httptest.NewRecorder()
	h.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST / status = %d, want 405", postRec.Code)
	}

	// Directory listing is not served.
	dirReq := httptest.NewRequest(http.MethodGet, "/assets/", nil)
	dirRec := httptest.NewRecorder()
	h.ServeHTTP(dirRec, dirReq)
	if dirRec.Code != http.StatusNotFound {
		t.Fatalf("GET /assets/ status = %d, want 404", dirRec.Code)
	}

	// Traversal outside root cannot read files (ServeMux cleans with 307; direct handler rejects).
	travReq := httptest.NewRequest(http.MethodGet, "/../etc/passwd", nil)
	travRec := httptest.NewRecorder()
	h.ServeHTTP(travRec, travReq)
	if travRec.Code != http.StatusTemporaryRedirect && travRec.Code != http.StatusMovedPermanently && travRec.Code != http.StatusNotFound {
		t.Fatalf("traversal status = %d", travRec.Code)
	}
	if strings.Contains(travRec.Body.String(), "root:") {
		t.Fatalf("traversal leaked /etc/passwd")
	}

	direct := newStaticHandler(os.DirFS(f.s.cfg.StaticDir))
	directRec := httptest.NewRecorder()
	direct.ServeHTTP(directRec, httptest.NewRequest(http.MethodGet, "/../etc/passwd", nil))
	if directRec.Code != http.StatusNotFound {
		t.Fatalf("direct traversal status = %d, want 404", directRec.Code)
	}
}

func TestAPIRoutesAndSSEStreamAreNeverCompressed(t *testing.T) {
	f := newFixture(t)
	f.s.cfg.StaticDir = writeStaticTestFiles(t)
	srv := httptest.NewUnstartedServer(nil)
	var err error
	f.s.auth, err = newAuth("https://"+srv.Listener.Addr().String(), f.cfg.PasswordHash)
	if err != nil {
		srv.Close()
		t.Fatal(err)
	}
	srv.Config.Handler = f.s.Handler()
	srv.StartTLS()
	defer srv.Close()

	// Create session directly.
	f.s.auth.mu.Lock()
	f.s.auth.sessions["test-session"] = utcNow().Add(time.Hour)
	f.s.auth.mu.Unlock()

	client := srv.Client()

	// /api/v1/board must never be gzip-compressed.
	boardReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/board", nil)
	boardReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: "test-session"})
	boardReq.Header.Set("Accept-Encoding", "gzip")
	boardRes, err := client.Do(boardReq)
	if err != nil {
		t.Fatal(err)
	}
	boardRes.Body.Close()
	if boardRes.StatusCode != http.StatusOK {
		t.Fatalf("board status = %d", boardRes.StatusCode)
	}
	if got := boardRes.Header.Get("Content-Encoding"); got != "" {
		t.Fatalf("/api/v1/board Content-Encoding = %q, want empty", got)
	}

	// /api/v1/stream must never be gzip-compressed and must deliver the first event immediately.
	streamReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/stream", nil)
	streamReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: "test-session"})
	streamReq.Header.Set("Accept-Encoding", "gzip")
	start := time.Now()
	streamRes, err := client.Do(streamReq)
	if err != nil {
		t.Fatal(err)
	}
	defer streamRes.Body.Close()
	if got := streamRes.Header.Get("Content-Encoding"); got != "" {
		t.Fatalf("/api/v1/stream Content-Encoding = %q, want empty", got)
	}
	if got := streamRes.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("/api/v1/stream Content-Type = %q, want text/event-stream", got)
	}
	line, err := bufio.NewReader(streamRes.Body).ReadString('\n')
	if err != nil {
		t.Fatalf("reading first SSE line: %v", err)
	}
	if !strings.HasPrefix(line, "event: board") {
		t.Fatalf("first SSE line = %q, want event: board", line)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("first SSE event took %v, want immediate delivery", elapsed)
	}
}

func TestAcceptsGzipParsing(t *testing.T) {
	cases := []struct {
		header string
		want   bool
	}{
		{"", false},
		{"br, deflate", false},
		{"gzip", true},
		{"GZIP", true},
		{"x-gzip", true},
		{"deflate, gzip;q=0.5", true},
		{"gzip;q=0", false},
		{"gzip;q=0.0", false},
		{"*, gzip;q=0", false},
		{"*", true},
		{"*;q=0", false},
		{"gzip;q=invalid", false},
	}
	for _, tc := range cases {
		if got := acceptsGzip(tc.header); got != tc.want {
			t.Errorf("acceptsGzip(%q) = %v, want %v", tc.header, got, tc.want)
		}
	}
}
