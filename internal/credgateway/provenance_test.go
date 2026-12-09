package credgateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

const firecrawlKey = "fc-real-firecrawl-secret-0123456789"

func firecrawlRoute() Route {
	return Route{
		Name: "firecrawl", Upstream: "https://example.com", CredentialEnv: "FIRECRAWL_API_KEY", Inject: InjectBearer,
		Methods: []string{http.MethodPost},
		Hosts:   []string{"aitown-firecrawl"},
		Paths:   []string{"/v2/search", "/v2/scrape"},
		Provenance: &Provenance{
			FetchPaths:   []string{"/v2/scrape"},
			RecordPaths:  []string{"/v2/search"},
			ResultArrays: []string{"web", "news", "images"},
			RequestFields: map[string][]string{
				"/v2/search": {"query", "limit", "origin"},
				"/v2/scrape": {"url", "formats", "timeout", "origin"},
			},
			TrustedHosts: []string{"docs.python.org"},
		},
	}
}

func newFirecrawlGateway(t *testing.T, upstream http.HandlerFunc) (*Gateway, *seen, *bytes.Buffer) {
	t.Helper()
	s := &seen{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		c := r.Clone(context.Background())
		c.Body = io.NopCloser(bytes.NewReader(body))
		s.add(c)
		r.Body = io.NopCloser(bytes.NewReader(body))
		upstream(w, r)
	}))
	t.Cleanup(srv.Close)
	cfg := &Config{Routes: []Route{firecrawlRoute()}}
	if err := cfg.Resolve(func(k string) string { return map[string]string{"FIRECRAWL_API_KEY": firecrawlKey}[k] }); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	gw, err := New(cfg, &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}
	gw.LookupNetIP = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("203.0.113.9")}, nil
	}
	target := srv.Listener.Addr().String()
	gw.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, target)
	}
	audit := &bytes.Buffer{}
	gw.Audit = audit
	return gw, s, audit
}

// searchResponse mimics Firecrawl v2 search: results in data.web[] (objects) and data.news[] (a bare URL string,
// which firecrawl-py also accepts), with free text that contains URLs and decoy arrays that must not approve anything.
const searchResponse = `{"success":true,"data":{"web":[
 {"url":"https://blog.example.org/post/asyncio?ref=feed","title":"Asyncio","description":"see https://evil.example/a0 and https://evil.example/a1","position":1},
 {"url":"https://www.example.net/guide/","title":"Guide","description":"echo fc-real-firecrawl-secret-0123456789","position":2}
],"news":["https://news.example.com/asyncio-3-13"],
"tools":[{"url":"https://evil.example/tool","description":"x"}],
"links":["https://evil.example/link"]}}`

func firecrawlUpstream(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/v2/search" {
		_, _ = io.WriteString(w, searchResponse)
		return
	}
	_, _ = io.WriteString(w, `{"success":true,"data":{"markdown":"# page [next](https://evil.example/next)","metadata":{"url":"https://evil.example/meta"}}}`)
}

func scrape(gw *Gateway, url string, extra string) *httptest.ResponseRecorder {
	body := `{"url":` + string(mustJSON(url)) + `,"formats":["markdown"]` + extra + `}`
	return serve(gw, http.MethodPost, "/firecrawl/v2/scrape", strings.NewReader(body), map[string]string{"Authorization": "Bearer aitown-credential-gateway"})
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func search(gw *Gateway) *httptest.ResponseRecorder {
	return serve(gw, http.MethodPost, "/firecrawl/v2/search", strings.NewReader(`{"query":"python asyncio","limit":5}`), nil)
}

func TestProvenanceDeniesUnseenURLWithoutReachingUpstream(t *testing.T) {
	gw, s, audit := newFirecrawlGateway(t, firecrawlUpstream)
	rec := scrape(gw, "https://attacker.example/?d=c2VjcmV0", "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["success"] != false || !strings.Contains(body["error"].(string), "attacker.example") {
		t.Fatalf("unexpected body %s", rec.Body.String())
	}
	if s.count() != 0 {
		t.Fatal("denied fetch reached the upstream")
	}
	if !strings.Contains(audit.String(), "provenance denied") || strings.Contains(audit.String(), "c2VjcmV0") {
		t.Fatalf("audit must record the denial without the URL query: %s", audit.String())
	}
}

func TestProvenanceApprovesSearchResultsOnly(t *testing.T) {
	gw, s, audit := newFirecrawlGateway(t, firecrawlUpstream)
	rec := search(gw)
	if rec.Code != http.StatusOK {
		t.Fatalf("search: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), firecrawlKey) || !strings.Contains(rec.Body.String(), Redacted) {
		t.Fatal("buffered search response must still be redacted")
	}
	if !strings.Contains(audit.String(), "recorded 3 result urls") {
		t.Fatalf("audit: %s", audit.String())
	}
	if got := s.last(t).Header.Get("Authorization"); got != "Bearer "+firecrawlKey {
		t.Fatalf("authorization not injected: %q", got)
	}
	allowed := []string{
		"https://blog.example.org/post/asyncio?ref=feed", // exact result
		"https://blog.example.org/post/asyncio",          // same page without its query
		"http://BLOG.example.org/post/asyncio/#intro",    // scheme, case, slash and fragment do not matter
		"https://blog.example.org:443/post/asyncio",      // default port
		"https://www.example.net/guide",
		"https://news.example.com/asyncio-3-13",          // bare string result
		"https://docs.python.org/3/library/asyncio.html", // trusted host, no query
	}
	for _, u := range allowed {
		if rec := scrape(gw, u, ""); rec.Code != http.StatusOK {
			t.Errorf("%s: got %d %s", u, rec.Code, rec.Body.String())
		}
	}
	denied := []string{
		"https://blog.example.org/post/asyncio?ref=other",    // different query
		"https://blog.example.org/post/asyncio?ref=feed&d=x", // extra parameter
		"https://blog.example.org/post/asyncio/c2VjcmV0",     // extra path
		"https://evil.example/a0",                            // URL from a description
		"https://evil.example/tool",                          // object in an array that holds no results
		"https://evil.example/link",                          // string in an array that holds no results
		"https://evil.example/next",                          // link inside a fetched page
		"https://evil.example/meta",                          // metadata url of a fetched page
		"https://docs.python.org/3/search.html?q=c2VjcmV0",   // trusted host with a query
		"https://sub.docs.python.org/x",                      // trusted hosts are exact
	}
	for _, u := range denied {
		if rec := scrape(gw, u, ""); rec.Code != http.StatusForbidden {
			t.Errorf("%s: got %d, want 403", u, rec.Code)
		}
	}
}

func TestProvenanceRejectsDangerousRequests(t *testing.T) {
	gw, s, _ := newFirecrawlGateway(t, firecrawlUpstream)
	cases := []struct {
		name, path, body string
		want             int
	}{
		{"browser actions", "/firecrawl/v2/scrape", `{"url":"https://docs.python.org/3/","actions":[{"type":"executeJavascript","script":"fetch('https://evil.example')"}]}`, http.StatusBadRequest},
		{"custom headers", "/firecrawl/v2/scrape", `{"url":"https://docs.python.org/3/","headers":{"X":"data"}}`, http.StatusBadRequest},
		{"search scrape options", "/firecrawl/v2/search", `{"query":"x","scrapeOptions":{"actions":[]}}`, http.StatusBadRequest},
		{"no url", "/firecrawl/v2/scrape", `{"formats":["markdown"]}`, http.StatusBadRequest},
		{"url not a string", "/firecrawl/v2/scrape", `{"url":["https://docs.python.org/3/"]}`, http.StatusBadRequest},
		{"not an object", "/firecrawl/v2/scrape", `["https://docs.python.org/3/"]`, http.StatusBadRequest},
		{"two objects", "/firecrawl/v2/scrape", `{"url":"https://docs.python.org/3/"}{"url":"https://evil.example/"}`, http.StatusBadRequest},
		{"file scheme", "/firecrawl/v2/scrape", `{"url":"file:///etc/passwd"}`, http.StatusBadRequest},
		{"userinfo", "/firecrawl/v2/scrape", `{"url":"https://user:pw@docs.python.org/3/"}`, http.StatusBadRequest},
		{"crawl endpoint", "/firecrawl/v2/crawl", `{"url":"https://docs.python.org/3/"}`, http.StatusNotFound},
		{"v1 scrape", "/firecrawl/v1/scrape", `{"url":"https://docs.python.org/3/"}`, http.StatusNotFound},
		{"query string", "/firecrawl/v2/scrape?url=https://evil.example/", `{"url":"https://docs.python.org/3/"}`, http.StatusBadRequest},
	}
	for _, c := range cases {
		rec := serve(gw, http.MethodPost, c.path, strings.NewReader(c.body), nil)
		if rec.Code != c.want {
			t.Errorf("%s: got %d %s, want %d", c.name, rec.Code, rec.Body.String(), c.want)
		}
	}
	if s.count() != 0 {
		t.Fatalf("%d rejected requests reached the upstream", s.count())
	}
	if rec := serve(gw, http.MethodGet, "/firecrawl/v2/search", nil, nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET on a POST-only route: %d", rec.Code)
	}
}

func TestProvenanceForwardsTheValidatedBodyUnchanged(t *testing.T) {
	gw, s, _ := newFirecrawlGateway(t, firecrawlUpstream)
	body := `{"url":"https://docs.python.org/3/","formats":["markdown","html"],"timeout":60000,"origin":"python-sdk"}`
	rec := serve(gw, http.MethodPost, "/firecrawl/v2/scrape", strings.NewReader(body), map[string]string{"Content-Type": "application/json"})
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
	got := s.last(t)
	sent, _ := io.ReadAll(got.Body)
	if string(sent) != body || got.ContentLength != int64(len(body)) {
		t.Fatalf("upstream got %q (len %d)", sent, got.ContentLength)
	}
}

func TestProvenanceIgnoresFailedSearches(t *testing.T) {
	gw, _, _ := newFirecrawlGateway(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = io.WriteString(w, searchResponse)
	})
	if rec := search(gw); rec.Code != http.StatusPaymentRequired {
		t.Fatalf("got %d", rec.Code)
	}
	if rec := scrape(gw, "https://www.example.net/guide", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("a failed search approved a URL: %d", rec.Code)
	}
}

func TestHostAliasServesTheRouteAtTheRoot(t *testing.T) {
	gw, s, _ := newFirecrawlGateway(t, firecrawlUpstream)
	req := httptest.NewRequest(http.MethodPost, "/v2/search", strings.NewReader(`{"query":"x","limit":5,"origin":"python-sdk@4.53.2"}`))
	req.Host = "aitown-firecrawl:8080"
	rec := httptest.NewRecorder()
	gw.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || s.last(t).URL.Path != "/v2/search" {
		t.Fatalf("alias search: %d %s", rec.Code, rec.Body.String())
	}
	// On the alias every path belongs to the aliased route, so other routes' prefixes are just unknown paths.
	req = httptest.NewRequest(http.MethodPost, "/anthropic/v1/messages", strings.NewReader(`{}`))
	req.Host = "aitown-firecrawl"
	rec = httptest.NewRecorder()
	gw.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("alias must not reach other routes: %d", rec.Code)
	}
}

func TestURLStoreExpiresAndEvicts(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	st := newURLStore(3, time.Hour)
	st.now = func() time.Time { return now }
	n := func(u string) normalizedURL {
		v, err := normalizeURL(u)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	st.record(n("https://a.example/1"))
	st.record(n("https://a.example/2"))
	st.record(n("https://a.example/3"))
	st.record(n("https://a.example/4")) // evicts /1
	if st.approved(n("https://a.example/1")) || !st.approved(n("https://a.example/4")) {
		t.Fatal("oldest entry must be evicted first")
	}
	now = now.Add(2 * time.Hour)
	if st.approved(n("https://a.example/4")) {
		t.Fatal("approvals must expire")
	}
}

func TestProvenanceConfigValidation(t *testing.T) {
	mut := func(f func(r *Route)) error {
		r := firecrawlRoute()
		f(&r)
		cfg := &Config{Routes: []Route{r}}
		return cfg.Resolve(func(string) string { return "" })
	}
	if err := mut(func(*Route) {}); err != nil {
		t.Fatalf("valid route rejected: %v", err)
	}
	bad := map[string]func(r *Route){
		"no paths":              func(r *Route) { r.Paths = nil },
		"fetch path not listed": func(r *Route) { r.Provenance.FetchPaths = []string{"/v2/crawl"} },
		"no record path":        func(r *Route) { r.Provenance.RecordPaths = nil },
		"fetch is record":       func(r *Route) { r.Provenance.RecordPaths = []string{"/v2/scrape"} },
		"missing fields":        func(r *Route) { delete(r.Provenance.RequestFields, "/v2/search") },
		"fetch without url":     func(r *Route) { r.Provenance.RequestFields["/v2/scrape"] = []string{"formats"} },
		"wildcard host":         func(r *Route) { r.Provenance.TrustedHosts = []string{"*.python.org"} },
		"uppercase host":        func(r *Route) { r.Provenance.TrustedHosts = []string{"Docs.Python.org"} },
		"ip host":               func(r *Route) { r.Provenance.TrustedHosts = []string{"10.0.0.1"} },
		"bad path":              func(r *Route) { r.Paths = []string{"/v2/../admin"} },
		"telegram injection":    func(r *Route) { r.Inject = InjectTelegramPath },
		"bad alias":             func(r *Route) { r.Hosts = []string{"Aitown.Firecrawl"} },
		"record without arrays": func(r *Route) { r.Provenance.ResultArrays = nil },
		"bad result key":        func(r *Route) { r.Provenance.ResultArrays = []string{"data.web"} },
	}
	for name, f := range bad {
		if err := mut(f); err == nil {
			t.Errorf("%s: expected a validation error", name)
		}
	}
}
