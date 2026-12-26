package credgateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
)

const (
	wpAdminToken = "woodpecker-admin-token-0123456789"
	wpLookup     = "/api/repos/lookup/example-org/app"
	wpList       = "/api/user/repos"
	wpActivate   = "/api/repos"
)

func activateEnv() map[string]string {
	return map[string]string{
		"WP_UPSTREAM":                    "https://example.com",
		"AITOWN_WOODPECKER_ADMIN_TOKEN":  wpAdminToken,
		"AITOWN_WOODPECKER_ACTIVATE_ORG": "example-org",
	}
}

func activateRoute() Route {
	return Route{Name: "woodpecker-activate", UpstreamEnv: "WP_UPSTREAM", CredentialEnv: "AITOWN_WOODPECKER_ADMIN_TOKEN",
		Inject: InjectBearer, Tailnet: true, WoodpeckerActivate: &WoodpeckerActivate{OrganizationEnv: "AITOWN_WOODPECKER_ACTIVATE_ORG"}}
}

func resolveRoutes(env map[string]string, routes ...Route) (*Config, error) {
	cfg := &Config{Routes: routes}
	return cfg, cfg.Resolve(func(k string) string { return env[k] })
}

type wpReply struct {
	status int
	body   string
}

func newActivateGateway(t *testing.T, replies map[string]wpReply, upstreamIP string) (*Gateway, *seen, *bytes.Buffer) {
	t.Helper()
	s := &seen{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.add(r.Clone(context.Background()))
		reply, ok := replies[r.URL.Path]
		if !ok {
			reply = wpReply{status: http.StatusNotFound}
		}
		if reply.status >= 300 && reply.status < 400 {
			w.Header().Set("Location", "/redirected")
		}
		w.WriteHeader(reply.status)
		_, _ = io.WriteString(w, reply.body)
	}))
	t.Cleanup(srv.Close)
	cfg, err := resolveRoutes(activateEnv(), activateRoute())
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	gw, err := New(cfg, &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}
	ip := netip.MustParseAddr(upstreamIP)
	gw.LookupNetIP = func(context.Context, string, string) ([]netip.Addr, error) { return []netip.Addr{ip}, nil }
	target := srv.Listener.Addr().String()
	gw.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, target)
	}
	audit := &bytes.Buffer{}
	gw.Audit = audit
	return gw, s, audit
}

func activate(gw *Gateway, body string) *httptest.ResponseRecorder {
	return serve(gw, http.MethodPost, "/woodpecker-activate/activate", strings.NewReader(body),
		map[string]string{"Authorization": "Bearer caller-placeholder"})
}

func TestWoodpeckerActivateHandler(t *testing.T) {
	const ok = `{"repo":"example-org/app"}`
	inactive := wpReply{200, `[{"id":0,"forge_remote_id":"42","full_name":"Example-Org/App","active":false}]`}
	tests := []struct {
		name    string
		body    string
		replies map[string]wpReply
		status  int
		want    string
		calls   []string
	}{
		{name: "already active from lookup", body: ok, status: 200, calls: []string{"GET " + wpLookup},
			replies: map[string]wpReply{wpLookup: {200, `{"id":7,"forge_remote_id":42,"active":true}`}},
			want:    `{"repo":"example-org/app","id":7,"forge_remote_id":"42","active":true,"already_active":true}`},
		{name: "already active from list", body: ok, status: 200, calls: []string{"GET " + wpLookup, "GET " + wpList},
			replies: map[string]wpReply{wpList: {200, `[{"id":8,"forge_remote_id":"42","full_name":"example-org/app","active":true}]`}},
			want:    `"id":8,"forge_remote_id":"42","active":true,"already_active":true`},
		{name: "activates with string id", body: ok, status: 201, calls: []string{"GET " + wpLookup, "GET " + wpList, "POST " + wpActivate},
			replies: map[string]wpReply{wpList: inactive, wpActivate: {200, `{"id":9,"forge_remote_id":"42","active":true,"hook":"secret-hook"}`}},
			want:    `{"repo":"example-org/app","id":9,"forge_remote_id":"42","active":true,"already_active":false}`},
		{name: "activates with numeric id after inactive lookup", body: ok, status: 201, calls: []string{"GET " + wpLookup, "GET " + wpList, "POST " + wpActivate},
			replies: map[string]wpReply{wpLookup: {200, `{"id":9,"forge_remote_id":42,"active":false}`},
				wpList: {200, `[{"forge_remote_id":42,"full_name":"example-org/app"}]`}, wpActivate: {201, `{"id":9,"active":true}`}},
			want: `"forge_remote_id":"42"`},
		{name: "foreign org", body: `{"repo":"other/app"}`, status: 403, want: `"code":"org_not_allowed"`},
		{name: "not visible", body: ok, status: 404, want: `"code":"repo_not_found"`, calls: []string{"GET " + wpLookup, "GET " + wpList},
			replies: map[string]wpReply{wpList: {200, `[]`}}},
		{name: "unknown field", body: `{"repo":"example-org/app","x":1}`, status: 400, want: `"code":"invalid_request"`},
		{name: "duplicate field", body: `{"repo":"example-org/app","repo":"example-org/app"}`, status: 400, want: `"code":"invalid_request"`},
		{name: "trailing data", body: ok + `{}`, status: 400, want: `"code":"invalid_request"`},
		{name: "non-string repo", body: `{"repo":1}`, status: 400, want: `"code":"invalid_request"`},
		{name: "traversal slug", body: `{"repo":"example-org/.."}`, status: 400, want: "repo must be owner/name"},
		{name: "extra segment", body: `{"repo":"example-org/app/x"}`, status: 400, want: "repo must be owner/name"},
		{name: "oversized body", body: `{"repo":"` + strings.Repeat("a", activateMaxBody) + `"}`, status: 413, want: `"code":"invalid_request"`},
		{name: "lookup auth", body: ok, status: 502, want: `"code":"woodpecker_auth"`, calls: []string{"GET " + wpLookup},
			replies: map[string]wpReply{wpLookup: {401, wpAdminToken}}},
		{name: "list auth", body: ok, status: 502, want: `"code":"woodpecker_auth"`, calls: []string{"GET " + wpLookup, "GET " + wpList},
			replies: map[string]wpReply{wpList: {403, ""}}},
		{name: "activation auth", body: ok, status: 502, want: `"code":"woodpecker_auth"`, calls: []string{"GET " + wpLookup, "GET " + wpList, "POST " + wpActivate},
			replies: map[string]wpReply{wpList: inactive, wpActivate: {403, ""}}},
		{name: "lookup error body is not echoed", body: ok, status: 502, want: `"code":"woodpecker_error"`, calls: []string{"GET " + wpLookup},
			replies: map[string]wpReply{wpLookup: {500, "upstream-private " + wpAdminToken}}},
		{name: "activation error body is not echoed", body: ok, status: 502, want: `"code":"woodpecker_error"`, calls: []string{"GET " + wpLookup, "GET " + wpList, "POST " + wpActivate},
			replies: map[string]wpReply{wpList: inactive, wpActivate: {409, "upstream-private " + wpAdminToken}}},
		{name: "redirect refused", body: ok, status: 502, want: `"code":"woodpecker_error"`, calls: []string{"GET " + wpLookup},
			replies: map[string]wpReply{wpLookup: {302, ""}}},
		{name: "token echoed as remote id", body: ok, status: 502, want: `"code":"woodpecker_error"`, calls: []string{"GET " + wpLookup},
			replies: map[string]wpReply{wpLookup: {200, `{"id":7,"forge_remote_id":"` + wpAdminToken + `","active":true}`}}},
		{name: "missing remote id", body: ok, status: 502, want: `"code":"woodpecker_error"`, calls: []string{"GET " + wpLookup, "GET " + wpList},
			replies: map[string]wpReply{wpList: {200, `[{"full_name":"example-org/app"}]`}}},
		{name: "not reported active", body: ok, status: 502, want: `"code":"woodpecker_error"`, calls: []string{"GET " + wpLookup, "GET " + wpList, "POST " + wpActivate},
			replies: map[string]wpReply{wpList: inactive, wpActivate: {200, `{"id":9,"active":false}`}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gw, s, audit := newActivateGateway(t, tc.replies, "100.64.0.10")
			rec := activate(gw, tc.body)
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("got %d %s, want %d %s", rec.Code, rec.Body, tc.status, tc.want)
			}
			var calls []string
			for _, r := range s.reqs {
				calls = append(calls, r.Method+" "+r.URL.Path)
				if got := r.Header.Get("Authorization"); got != "Bearer "+wpAdminToken {
					t.Fatalf("upstream Authorization = %q", got)
				}
				if r.Method == http.MethodPost && r.URL.RawQuery != "forge_remote_id=42" {
					t.Fatalf("activation query = %q", r.URL.RawQuery)
				}
			}
			if !slices.Equal(calls, tc.calls) {
				t.Fatalf("upstream calls = %v, want %v", calls, tc.calls)
			}
			for _, leak := range []string{wpAdminToken, "upstream-private", "secret-hook"} {
				if strings.Contains(rec.Body.String(), leak) || strings.Contains(audit.String(), leak) {
					t.Fatalf("%q leaked: body=%s audit=%s", leak, rec.Body, audit)
				}
			}
			if strings.Count(audit.String(), "\n") != 1 {
				t.Fatalf("want one audit line, got %q", audit)
			}
		})
	}
}

func TestWoodpeckerActivateNeverProxies(t *testing.T) {
	gw, s, _ := newActivateGateway(t, nil, "100.64.0.10")
	rec := serve(gw, http.MethodGet, "/woodpecker-activate/activate", nil, nil)
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET: %d Allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
	for _, p := range []string{"/woodpecker-activate/api/repos", "/woodpecker-activate/", "/woodpecker-activate/activate/x"} {
		if rec := serve(gw, http.MethodPost, p, strings.NewReader("{}"), nil); rec.Code != http.StatusNotFound {
			t.Fatalf("%s: %d", p, rec.Code)
		}
	}
	if s.count() != 0 {
		t.Fatalf("upstream reached %d times", s.count())
	}
}

func TestWoodpeckerActivateSSRF(t *testing.T) {
	gw, s, _ := newActivateGateway(t, nil, "127.0.0.1")
	if rec := activate(gw, `{"repo":"example-org/app"}`); rec.Code != http.StatusBadGateway || s.count() != 0 {
		t.Fatalf("loopback upstream: %d, %d calls", rec.Code, s.count())
	}
}

func TestWoodpeckerActivateDisabled(t *testing.T) {
	cfg, err := resolveRoutes(map[string]string{}, activateRoute())
	if err != nil {
		t.Fatalf("both unset must start: %v", err)
	}
	gw, err := New(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	gw.Audit = io.Discard
	if rec := activate(gw, `{"repo":"example-org/app"}`); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("disabled route: %d", rec.Code)
	}
}

func TestWoodpeckerActivateEnvironment(t *testing.T) {
	for name, set := range map[string]map[string]string{
		"token only":         {"AITOWN_WOODPECKER_ACTIVATE_ORG": ""},
		"org only":           {"AITOWN_WOODPECKER_ADMIN_TOKEN": ""},
		"bad org":            {"AITOWN_WOODPECKER_ACTIVATE_ORG": "a/b"},
		"short token":        {"AITOWN_WOODPECKER_ADMIN_TOKEN": "short"},
		"no upstream":        {"WP_UPSTREAM": ""},
		"http upstream":      {"WP_UPSTREAM": "http://example.com"},
		"upstream with path": {"WP_UPSTREAM": "https://example.com/woodpecker"},
	} {
		env := activateEnv()
		for k, v := range set {
			env[k] = v
		}
		_, err := resolveRoutes(env, activateRoute())
		if err == nil {
			t.Fatalf("%s: must fail", name)
		}
		if strings.Contains(err.Error(), wpAdminToken) {
			t.Fatalf("%s: error echoes the token: %v", name, err)
		}
	}
}

func TestWoodpeckerActivateStaticConstraints(t *testing.T) {
	for name, tweak := range map[string]func(*Route){
		"bad org env":      func(r *Route) { r.WoodpeckerActivate.OrganizationEnv = "bad-name" },
		"org env is token": func(r *Route) { r.WoodpeckerActivate.OrganizationEnv = r.CredentialEnv },
		"token injection":  func(r *Route) { r.Inject = InjectToken },
		"no tailnet":       func(r *Route) { r.Tailnet = false },
		"provenance":       func(r *Route) { r.Provenance = &Provenance{} },
		"migration":        func(r *Route) { m := migrationRoute(); r.Migration = m.Migration },
		"direct oauth":     func(r *Route) { r.DirectOAuth = true },
		"query params":     func(r *Route) { r.QueryParams = []string{"a"} },
		"hosts":            func(r *Route) { r.Hosts = []string{"alias"} },
		"ca env":           func(r *Route) { r.CAEnv = "WP_CA" },
		"extra method":     func(r *Route) { r.Methods = []string{http.MethodGet, http.MethodPost} },
		"extra path":       func(r *Route) { r.Paths = []string{WoodpeckerActivatePath, "/api"} },
	} {
		r := activateRoute()
		tweak(&r)
		if _, err := resolveRoutes(activateEnv(), r); err == nil {
			t.Fatalf("%s: must fail", name)
		}
	}
	cfg, err := resolveRoutes(activateEnv(), activateRoute())
	if err != nil {
		t.Fatal(err)
	}
	r := cfg.Routes[0]
	if !slices.Equal(r.Methods, []string{http.MethodPost}) || !slices.Equal(r.Paths, []string{WoodpeckerActivatePath}) {
		t.Fatalf("not normalised: %v %v", r.Methods, r.Paths)
	}
	if !slices.Contains(r.SecretEnvNames(), "AITOWN_WOODPECKER_ACTIVATE_ORG") {
		t.Fatalf("organization env must be unset after load: %v", r.SecretEnvNames())
	}
}

func TestWoodpeckerActivateEnvIsolation(t *testing.T) {
	other := func(cred, upstreamEnv string) Route {
		return Route{Name: "other", UpstreamEnv: upstreamEnv, CredentialEnv: cred, Inject: InjectBearer}
	}
	second := activateRoute()
	second.Name, second.CredentialEnv = "second", "OTHER_TOKEN"
	second.WoodpeckerActivate = &WoodpeckerActivate{OrganizationEnv: "OTHER_ORG"}
	for name, route := range map[string]Route{
		"token reused":      other("AITOWN_WOODPECKER_ADMIN_TOKEN", "WP_UPSTREAM"),
		"org reused":        other("AITOWN_WOODPECKER_ACTIVATE_ORG", "WP_UPSTREAM"),
		"token as upstream": other("OTHER_TOKEN", "AITOWN_WOODPECKER_ADMIN_TOKEN"),
		"second activation": second,
	} {
		if _, err := resolveRoutes(activateEnv(), activateRoute(), route); err == nil {
			t.Fatalf("%s: must fail", name)
		}
	}
	if _, err := resolveRoutes(activateEnv(), activateRoute(), other("OTHER_TOKEN", "WP_UPSTREAM")); err != nil {
		t.Fatalf("sharing the upstream is allowed: %v", err)
	}
}
