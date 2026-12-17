package credgateway

import (
	"context"
	"encoding/base64"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const observerTok = "observer-real-serviceaccount-token-0123"

// shippedRoute returns the named route exactly as deployed (hub/credential-gateway/routes.yaml).
func shippedRoute(t *testing.T, name string) Route {
	t.Helper()
	raw, err := os.ReadFile("../../hub/credential-gateway/routes.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var cfg Config
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	for _, r := range cfg.Routes {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("route %s not shipped", name)
	return Route{}
}

// observerGateway runs the shipped routes against a TLS upstream whose certificate is NOT in the system roots.
func observerGateway(t *testing.T, env map[string]string) (*Gateway, *seen) {
	t.Helper()
	s := &seen{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.add(r.Clone(context.Background()))
		_, _ = io.WriteString(w, `{"items":[],"echo":"`+observerTok+`"}`)
	}))
	t.Cleanup(srv.Close)
	ca := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	full := map[string]string{
		"AITOWN_OBSERVER_TOKEN": observerTok, "AITOWN_OBSERVER_CA": ca, "AITOWN_KUBE_UPSTREAM": "https://example.com:6443",
		"AITOWN_VM_READ_TOKEN": strings.Repeat("b", 64), "AITOWN_VICTORIAMETRICS_UPSTREAM": "https://example.com",
	}
	for k, v := range env {
		full[k] = v
	}
	cfg := &Config{Routes: []Route{shippedRoute(t, "kube"), shippedRoute(t, "victoriametrics")}}
	if err := cfg.Resolve(func(k string) string { return full[k] }); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	gw, err := New(cfg, nil) // system roots: only a route's own CA can make the test upstream trusted
	if err != nil {
		t.Fatal(err)
	}
	gw.LookupNetIP = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("100.64.0.9")}, nil
	}
	target := srv.Listener.Addr().String()
	gw.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, target)
	}
	gw.Audit = io.Discard
	return gw, s
}

func TestObserverRouteUsesItsOwnCAAndToken(t *testing.T) {
	gw, s := observerGateway(t, nil)
	rec := serve(gw, http.MethodGet, "/kube/api/v1/namespaces/renovate/pods?watch=true&limit=5", nil,
		map[string]string{"Authorization": "Bearer caller"})
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
	got := s.last(t)
	if got.Header.Get("Authorization") != "Bearer "+observerTok {
		t.Error("observer token not injected")
	}
	if got.URL.RawQuery != "limit=5" {
		t.Errorf("query must be allowlisted, got %q", got.URL.RawQuery)
	}
	if strings.Contains(rec.Body.String(), observerTok) {
		t.Error("token echoed back to the caller")
	}

	// The kube CA is scoped to the kube route: the same upstream is untrusted on the route using system roots.
	before := s.count()
	if rec := serve(gw, http.MethodGet, "/victoriametrics/api/v1/query?query=up", nil, nil); rec.Code != http.StatusBadGateway {
		t.Fatalf("route CA leaked into another route: %d", rec.Code)
	}
	if s.count() != before {
		t.Fatal("request reached an untrusted upstream")
	}
}

func TestObserverRouteRefusesEverythingButTheListedReads(t *testing.T) {
	gw, s := observerGateway(t, nil)
	for _, c := range []struct{ method, path string }{
		{http.MethodPost, "/kube/api/v1/namespaces/products/pods"},
		{http.MethodDelete, "/kube/api/v1/namespaces/products/pods"},
		{http.MethodGet, "/kube/api/v1/namespaces/monitoring/secrets"},
		{http.MethodGet, "/kube/api/v1/pods"},
		{http.MethodGet, "/kube/api/v1/namespaces/kube-system/pods"},
		{http.MethodGet, "/kube/api/v1/namespaces/products/pods/x/log"},
		{http.MethodGet, "/kube/api/v1/namespaces/products/pods/../secrets"},
		{http.MethodGet, "/victoriametrics/api/v1/admin/tsdb/delete_series"},
		{http.MethodGet, "/victoriametrics/api/v1/export"},
		{http.MethodPost, "/victoriametrics/api/v1/query"},
	} {
		if rec := serve(gw, c.method, c.path, nil, nil); rec.Code < 400 {
			t.Errorf("%s %s allowed (%d)", c.method, c.path, rec.Code)
		}
	}
	if s.count() != 0 {
		t.Fatalf("%d refused requests reached the upstream", s.count())
	}
}

func TestRouteCAValidation(t *testing.T) {
	for name, ca := range map[string]string{"not base64": "%%%", "not a certificate": base64.StdEncoding.EncodeToString([]byte("x"))} {
		cfg := &Config{Routes: []Route{shippedRoute(t, "kube")}}
		env := map[string]string{"AITOWN_OBSERVER_TOKEN": observerTok, "AITOWN_OBSERVER_CA": ca, "AITOWN_KUBE_UPSTREAM": "https://example.com"}
		if err := cfg.Resolve(func(k string) string { return env[k] }); err == nil {
			t.Errorf("%s CA accepted", name)
		}
	}
	// Not provisioned: the route stays disabled and the other routes keep working.
	cfg := &Config{Routes: []Route{shippedRoute(t, "kube")}}
	if err := cfg.Resolve(func(string) string { return "" }); err != nil || cfg.Routes[0].Enabled() {
		t.Fatalf("unprovisioned observer must be disabled, err=%v", err)
	}
}
