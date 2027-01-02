package dispatch

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	staticImmutableCache = "public, max-age=31536000, immutable"
	staticRevalidate     = "no-cache"
)

// Matches Vite's content-hashed asset names inside assets/ (for example index-B6Ved9UC.js).
var hashedAssetRe = regexp.MustCompile(`^assets/.+-[A-Za-z0-9_-]{8,}\.[a-z0-9]+$`)

var staticMimeTypes = map[string]string{
	".css":         "text/css; charset=utf-8",
	".html":        "text/html; charset=utf-8",
	".ico":         "image/x-icon",
	".js":          "text/javascript; charset=utf-8",
	".json":        "application/json; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".png":         "image/png",
	".svg":         "image/svg+xml",
	".txt":         "text/plain; charset=utf-8",
	".webmanifest": "application/manifest+json",
	".woff2":       "font/woff2",
	".xml":         "application/xml; charset=utf-8",
}

var compressibleExts = map[string]bool{
	".css":         true,
	".html":        true,
	".js":          true,
	".json":        true,
	".mjs":         true,
	".svg":         true,
	".txt":         true,
	".webmanifest": true,
	".xml":         true,
}

type staticEntry struct {
	modTime      time.Time
	size         int64
	contentType  string
	cacheControl string
	compressible bool
	raw          []byte
	gz           []byte
	etag         string
	gzETag       string
}

type staticHandler struct {
	fsys  fs.FS
	mu    sync.RWMutex
	cache map[string]*staticEntry
}

func newStaticHandler(fsys fs.FS) http.Handler {
	return &staticHandler{
		fsys:  fsys,
		cache: make(map[string]*staticEntry),
	}
}

func (h *staticHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if name == "" || name == "." {
		name = "index.html"
	}
	if !fs.ValidPath(name) {
		http.NotFound(w, r)
		return
	}
	entry, ok := h.load(name)
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", entry.contentType)
	w.Header().Set("Cache-Control", entry.cacheControl)
	body := entry.raw
	etag := entry.etag
	if entry.compressible {
		w.Header().Add("Vary", "Accept-Encoding")
		if len(entry.gz) < len(entry.raw) && acceptsGzip(r.Header.Get("Accept-Encoding")) && r.Header.Get("Range") == "" {
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Length", strconv.Itoa(len(entry.gz)))
			body = entry.gz
			etag = entry.gzETag
		}
	}
	w.Header().Set("ETag", etag)
	http.ServeContent(w, r, path.Base(name), entry.modTime, bytes.NewReader(body))
}

func (h *staticHandler) load(name string) (*staticEntry, bool) {
	info, err := fs.Stat(h.fsys, name)
	if err != nil || info.IsDir() {
		return nil, false
	}
	h.mu.RLock()
	cached := h.cache[name]
	h.mu.RUnlock()
	if cached != nil && cached.size == info.Size() && cached.modTime.Equal(info.ModTime()) {
		return cached, true
	}
	f, err := h.fsys.Open(name)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	raw, err := io.ReadAll(f)
	if err != nil {
		return nil, false
	}
	ext := strings.ToLower(path.Ext(name))
	contentType := staticMimeTypes[ext]
	if contentType == "" {
		contentType = mime.TypeByExtension(ext)
	}
	if contentType == "" {
		contentType = http.DetectContentType(raw)
	}
	cacheControl := staticRevalidate
	if hashedAssetRe.MatchString(name) {
		cacheControl = staticImmutableCache
	}
	sum := sha256.Sum256(raw)
	tag := hex.EncodeToString(sum[:16])
	entry := &staticEntry{
		modTime:      info.ModTime(),
		size:         info.Size(),
		contentType:  contentType,
		cacheControl: cacheControl,
		compressible: compressibleExts[ext],
		raw:          raw,
		etag:         `"` + tag + `"`,
		gzETag:       `"` + tag + `-gz"`,
	}
	if entry.compressible && len(raw) > 0 {
		var buf bytes.Buffer
		gw := gzip.NewWriter(&buf)
		if _, err := gw.Write(raw); err == nil && gw.Close() == nil {
			entry.gz = buf.Bytes()
		}
	}
	h.mu.Lock()
	h.cache[name] = entry
	h.mu.Unlock()
	return entry, true
}

func acceptsGzip(header string) bool {
	if header == "" {
		return false
	}
	var gzipQ, wildQ float64
	var sawGzip, sawWild bool
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		enc, params, hasParams := strings.Cut(part, ";")
		enc = strings.ToLower(strings.TrimSpace(enc))
		q := 1.0
		if hasParams {
			for _, p := range strings.Split(params, ";") {
				k, v, ok := strings.Cut(strings.TrimSpace(p), "=")
				if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
					parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
					if err != nil || parsed < 0 || parsed > 1 {
						q = 0
					} else {
						q = parsed
					}
				}
			}
		}
		switch enc {
		case "gzip", "x-gzip":
			sawGzip = true
			if q > gzipQ {
				gzipQ = q
			}
		case "*":
			sawWild = true
			if q > wildQ {
				wildQ = q
			}
		}
	}
	if sawGzip {
		return gzipQ > 0
	}
	return sawWild && wildQ > 0
}
