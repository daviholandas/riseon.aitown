package security

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// These tests pin what a from-scratch Spoke deploy needs on the REAL tree: every Argo CD Application must be
// accepted by its AppProject, and Tailnet-only mode (no Cloudflare Tunnel, one K3s node) must become Healthy.

// spokeClusterScoped lists the cluster-scoped kinds the Spoke manifests may declare; anything else is namespaced.
var spokeClusterScoped = map[string]bool{
	"Namespace": true, "ClusterRole": true, "ClusterRoleBinding": true, "CustomResourceDefinition": true,
	"ClusterPolicy": true, "ClusterIssuer": true, "GatewayClass": true,
	"MutatingAdmissionPolicy": true, "MutatingAdmissionPolicyBinding": true,
	"ValidatingAdmissionPolicy": true, "ValidatingAdmissionPolicyBinding": true,
	"MutatingWebhookConfiguration": true, "ValidatingWebhookConfiguration": true,
}

// projectPermitsNamespace mirrors AppProject.IsDestinationPermitted for the in-cluster server: the empty
// namespace is NOT permitted unless a destination pattern matches it (`*`).
func projectPermitsNamespace(proj m, ns string) bool {
	for _, d := range asList(get(proj, "spec", "destinations")) {
		if argoGlob(str(asMap(d)["namespace"])).MatchString(ns) {
			return true
		}
	}
	return false
}

// projectPermitsKind mirrors AppProject.IsGroupKindPermitted: cluster-scoped kinds need an explicit entry, while
// namespaced kinds are all permitted only when `namespaceResourceWhitelist` is absent.
func projectPermitsKind(proj, doc m) bool {
	group := ""
	if g := strings.SplitN(str(doc["apiVersion"]), "/", 2); len(g) == 2 {
		group = g[0]
	}
	key := group + "/" + docKind(doc)
	if spokeClusterScoped[docKind(doc)] {
		return listKinds(get(proj, "spec", "clusterResourceWhitelist"))[key]
	}
	whitelist := get(proj, "spec", "namespaceResourceWhitelist")
	return whitelist == nil || listKinds(whitelist)[key]
}

// Argo CD refuses a whole sync (or the whole Application) for one object outside the project: check every
// Application's destination and, for directory sources, every manifest it selects.
func TestApplicationsArePermittedByTheirProject(t *testing.T) {
	sm := realSpoke(t)
	docsByFile := map[string][]m{}
	for _, d := range sm.Docs {
		docsByFile[filepath.ToSlash(d.File)] = append(docsByFile[filepath.ToSlash(d.File)], d.Doc)
	}
	apps := sm.ofKind("Application")
	if len(apps) == 0 {
		t.Fatal("no Applications found")
	}
	for _, a := range apps {
		name := docName(a.Doc)
		proj := appProject(t, sm, str(get(a.Doc, "spec", "project")))
		destNS := str(get(a.Doc, "spec", "destination", "namespace"))
		if !projectPermitsNamespace(proj, destNS) {
			t.Errorf("%s: destination namespace %q is not permitted by project %s (InvalidSpecError)", name, destNS, docName(proj))
		}
		path := str(get(a.Doc, "spec", "source", "path"))
		if path == "" {
			continue // Helm chart source
		}
		recurse := str(get(a.Doc, "spec", "source", "directory", "recurse")) == "true"
		var checked int
		for _, rel := range relYAMLFiles(t, filepath.Join("..", "..", filepath.FromSlash(path)), recurse) {
			if !argoDirectorySelects(a.Doc, rel) {
				continue
			}
			for _, doc := range docsByFile[path+"/"+rel] {
				checked++
				if !projectPermitsKind(proj, doc) {
					t.Errorf("%s: %s/%s: %s %s is not permitted by project %s", name, path, rel, docKind(doc), docName(doc), docName(proj))
				}
				if spokeClusterScoped[docKind(doc)] {
					continue
				}
				ns := docNS(doc)
				if ns == "" {
					ns = destNS
				}
				if !projectPermitsNamespace(proj, ns) {
					t.Errorf("%s: %s/%s: %s %s namespace %q is not a destination of project %s", name, path, rel, docKind(doc), docName(doc), ns, docName(proj))
				}
			}
		}
		if checked == 0 {
			t.Errorf("%s: selects no manifests under %s", name, path)
		}
	}
}

// The cert-manager chart creates its leader-election Role/RoleBinding in `global.leaderElection.namespace`,
// which defaults to kube-system: outside the `platform` project.
func TestCertManagerLeaderElectionStaysInProject(t *testing.T) {
	sm := realSpoke(t)
	app := appByName(t, sm, "cert-manager")
	ns := str(get(app, "spec", "source", "helm", "valuesObject", "global", "leaderElection", "namespace"))
	if ns != str(get(app, "spec", "destination", "namespace")) || !projectPermitsNamespace(appProject(t, sm, "platform"), ns) {
		t.Errorf("cert-manager global.leaderElection.namespace = %q, want the release namespace (chart default is kube-system)", ns)
	}
}

// Without `--cloudflared` there is no `cloudflared-tunnel-token` Secret, so the tunnel must not be scheduled.
// `aitown gitops publish --cloudflared` sets the replica count in the private overlay.
func TestCloudflaredIsOptIn(t *testing.T) {
	sm := realSpoke(t)
	for _, d := range sm.ofKind("Deployment") {
		if docName(d.Doc) == "cloudflared" {
			if got := str(get(d.Doc, "spec", "replicas")); got != "0" {
				t.Errorf("cloudflared replicas = %q, want 0 by default (Tailnet-only)", got)
			}
			return
		}
	}
	t.Fatal("cloudflared Deployment not found")
}

// Single-node K3s ServiceLB binds hostPort 443 for only ONE LoadBalancer Service: it belongs to internal-gateway.
// Every other Gateway must pin a ClusterIP Envoy Service (public traffic arrives through cloudflared in-cluster).
func TestOnlyInternalGatewayClaimsNodePort(t *testing.T) {
	sm := realSpoke(t)
	serviceType := func(gw m) (string, string) {
		ref := str(get(gw, "spec", "infrastructure", "parametersRef", "name"))
		for _, p := range sm.ofKind("EnvoyProxy") {
			if docName(p.Doc) == ref && docNS(p.Doc) == docNS(gw) {
				svc := get(p.Doc, "spec", "provider", "kubernetes", "envoyService")
				return str(get(svc, "name")), str(get(svc, "type"))
			}
		}
		return "", "" // no EnvoyProxy: Envoy Gateway creates a LoadBalancer Service with a hashed name
	}
	seen := map[string]bool{}
	for _, g := range sm.ofKind("Gateway") {
		name := docName(g.Doc)
		seen[name] = true
		svcName, typ := serviceType(g.Doc)
		if svcName != "envoy-"+name {
			t.Errorf("%s: Envoy Service name = %q, want the stable envoy-%s", name, svcName, name)
		}
		if name == "internal-gateway" {
			if typ != "" && typ != "LoadBalancer" {
				t.Errorf("%s: Envoy Service type %q, want LoadBalancer (Tailnet entrypoint)", name, typ)
			}
			continue
		}
		if typ != "ClusterIP" {
			t.Errorf("%s: Envoy Service type %q, want ClusterIP so it never competes for node port 443", name, typ)
		}
	}
	if !seen["internal-gateway"] || !seen["public-gateway"] {
		t.Fatalf("expected internal-gateway and public-gateway, got %v", seen)
	}
}

// With registration closed, only WOODPECKER_ADMIN users can log in; the chart default (`woodpecker,admin`) does
// not include the Forgejo admin created from the `forgejo-admin` Secret.
func TestWoodpeckerAdminIsTheForgejoAdmin(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "secrets", "examples", "forgejo-admin.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	docs, err := decodeYAMLDocs(raw)
	if err != nil || len(docs) != 1 {
		t.Fatalf("parse forgejo-admin example: %v", err)
	}
	admin := str(get(docs[0], "stringData", "username"))
	app := appByName(t, realSpoke(t), "woodpecker")
	got := str(get(app, "spec", "source", "helm", "valuesObject", "server", "env", "WOODPECKER_ADMIN"))
	if admin == "" || got != admin {
		t.Errorf("WOODPECKER_ADMIN = %q, want the Forgejo admin %q", got, admin)
	}
}

func TestForgejoHelmConfigKeysAreShellSafe(t *testing.T) {
	app := appByName(t, realSpoke(t), "forgejo")
	config := asMap(get(app, "spec", "source", "helm", "valuesObject", "gitea", "config"))
	shellSuffix := regexp.MustCompile(`^[A-Za-z0-9_]+$`)
	for section, values := range config {
		for key := range asMap(values) {
			if !shellSuffix.MatchString(key) {
				t.Errorf("Forgejo chart exports [%s].%s as a shell variable; escape punctuation in the key", section, key)
			}
		}
	}
	if got := str(get(config, "git.config", "HTTP_0X2E_FOLLOWREDIRECTS")); got != "false" {
		t.Errorf("Forgejo Git HTTP redirect setting = %q, want false", got)
	}
}

// ServiceLB publishes LoadBalancer Services by DNAT through the nftables `forward` chain, which does not filter the
// public interface, so Tailnet-only Services restrict their sources themselves. The node's pod subnet must be listed
// too: once tailscaled's rules sit above kube-router's (tailscaled restart or upgrade), Tailnet clients are SNATed to
// the cni0 address before ServiceLB sees them. Public clients keep their own source address.
func TestTailnetOnlyLoadBalancersRestrictSources(t *testing.T) {
	sm := realSpoke(t)
	want := []string{"100.64.0.0/10", "10.42.0.0/24"}
	found := 0
	check := func(name string, raw any) {
		found++
		var got []string
		ranges, _ := raw.([]any)
		for _, r := range ranges {
			got = append(got, str(r))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s loadBalancerSourceRanges = %v, want %v", name, got, want)
		}
	}
	for _, p := range sm.ofKind("EnvoyProxy") {
		if docName(p.Doc) == "internal-gateway-proxy" {
			check(docName(p.Doc), get(p.Doc, "spec", "provider", "kubernetes", "envoyService", "loadBalancerSourceRanges"))
		}
	}
	for _, s := range sm.ofKind("Service") {
		if docName(s.Doc) == "vmauth-ingest" {
			check(docName(s.Doc), get(s.Doc, "spec", "loadBalancerSourceRanges"))
		}
	}
	if found != 2 {
		t.Fatalf("expected internal-gateway-proxy and vmauth-ingest, found %d", found)
	}
}

func TestVmauthIngestSecretReadableByPodGroup(t *testing.T) {
	sm := realSpoke(t)
	var found bool
	for _, d := range sm.ofKind("Deployment") {
		if docName(d.Doc) != "vmauth-ingest" {
			continue
		}
		found = true
		sc := get(d.Doc, "spec", "template", "spec", "securityContext")
		if got := str(get(sc, "runAsGroup")); got != "65532" {
			t.Fatalf("vmauth-ingest runAsGroup = %q, want 65532", got)
		}
		if got := str(get(sc, "fsGroup")); got != "65532" {
			t.Fatalf("vmauth-ingest fsGroup = %q, want 65532 (required for Secret defaultMode 0440)", got)
		}
	}
	if !found {
		t.Fatal("vmauth-ingest Deployment not found")
	}
}

func TestKyvernoApplicationIgnoresEmptyCRDLabels(t *testing.T) {
	sm := realSpoke(t)
	app := appByName(t, sm, "kyverno")
	compareOpts := str(get(app, "metadata", "annotations", "argocd.argoproj.io/compare-options"))
	if !strings.Contains(compareOpts, "ServerSideDiff=true") {
		t.Fatalf("kyverno Application compare-options = %q, want ServerSideDiff=true", compareOpts)
	}
	for _, entry := range asList(get(app, "spec", "ignoreDifferences")) {
		m := asMap(entry)
		if str(m["group"]) == "apiextensions.k8s.io" && str(m["kind"]) == "CustomResourceDefinition" {
			if slices.Contains(asListStrings(m["jqPathExpressions"]), ".metadata.labels") ||
				slices.Contains(asListStrings(m["jsonPointers"]), "/metadata/labels") {
				return
			}
		}
	}
	t.Fatal("kyverno Application must ignore empty .metadata.labels differences on CustomResourceDefinition")
}

func TestGrafanaHTTPRouteTargetsChartService(t *testing.T) {
	sm := realSpoke(t)
	for _, r := range sm.ofKind("HTTPRoute") {
		if docName(r.Doc) != "grafana-internal" || docNS(r.Doc) != "monitoring" {
			continue
		}
		for _, rule := range asList(get(r.Doc, "spec", "rules")) {
			for _, ref := range asList(get(rule, "backendRefs")) {
				if str(get(ref, "name")) == "victoria-metrics-grafana" && str(get(ref, "port")) == "80" {
					return
				}
			}
		}
		t.Fatalf("grafana-internal HTTPRoute must target victoria-metrics-grafana:80, got %+v", r.Doc)
	}
	t.Fatal("monitoring/grafana-internal HTTPRoute not found")
}
