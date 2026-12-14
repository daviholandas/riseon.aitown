package security

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// These tests pin the product delivery wiring of the REAL repository tree (not the audit fixture):
// the root Argo CD app must pick up the product ApplicationSets but never `_template`, the generated
// Applications must use the right projects, and each project must permit exactly what its owner needs.

func realSpoke(t *testing.T) spokeModel {
	t.Helper()
	sm := loadSpoke(repo{dir: filepath.Join("..", "..")})
	if len(sm.ParseErrs) != 0 {
		t.Fatalf("spoke parse errors: %v", sm.ParseErrs)
	}
	return sm
}

// argoGlob converts an Argo CD `directory.include`/`exclude` pattern to a regexp. Argo CD calls gobwas
// `glob.Match(pattern, relPath)` WITHOUT separators (util/glob, v3.5.3), so `*`, `**` and `?` also match `/`:
// `platform/*.yaml` selects `platform/cloudflare-tunnel/deployment.yaml` too. Character classes are not modelled
// (no manifest pattern uses them).
func argoGlob(pattern string) *regexp.Regexp {
	var b strings.Builder
	b.WriteString("^")
	inAlt := false
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; c {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		case '{':
			inAlt = true
			b.WriteString("(?:")
		case '}':
			inAlt = false
			b.WriteString(")")
		case ',':
			if inAlt {
				b.WriteString("|")
			} else {
				b.WriteString(",")
			}
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return regexp.MustCompile(b.String())
}

// argoDirectorySelects mirrors Argo CD's directory source filter: `exclude` wins over `include`, and an empty
// pattern filters nothing. rel is relative to `spec.source.path`.
func argoDirectorySelects(app m, rel string) bool {
	if exc := str(get(app, "spec", "source", "directory", "exclude")); exc != "" && argoGlob(exc).MatchString(rel) {
		return false
	}
	inc := str(get(app, "spec", "source", "directory", "include"))
	return inc == "" || argoGlob(inc).MatchString(rel)
}

func appProject(t *testing.T, sm spokeModel, name string) m {
	t.Helper()
	for _, p := range sm.ofKind("AppProject") {
		if docName(p.Doc) == name {
			return p.Doc
		}
	}
	t.Fatalf("AppProject %s not found", name)
	return nil
}

func listKinds(v any) map[string]bool {
	out := map[string]bool{}
	for _, e := range asList(v) {
		em := asMap(e)
		out[str(em["group"])+"/"+str(em["kind"])] = true
	}
	return out
}

func TestRootAppIncludesProductApplicationSetsButNotTemplate(t *testing.T) {
	sm := realSpoke(t)
	root := appByName(t, sm, "aitown-spoke-root")
	if str(get(root, "spec", "source", "directory", "include")) == "" {
		t.Fatal("root Application include pattern not found")
	}
	for _, want := range []string{"products/applicationsets.yaml", "projects/projects.yaml", "forge/woodpecker.yaml", "platform/policies.yaml", "platform/kyverno.yaml", "platform/platform-config.yaml"} {
		if !argoDirectorySelects(root, want) {
			t.Errorf("root app must select %s", want)
		}
	}
	for _, deny := range []string{"platform/coredns-custom/coredns-custom.yaml", "platform/envoy-routes/internal-routes.yaml", "platform/cert-manager-config/issuers.yaml", "products/_template/onboarding/namespace.yaml", "products/_template/workload/app.yaml", "products/demo-prod/onboarding/namespace.yaml", "products/demo-prod/workload/app.yaml"} {
		if argoDirectorySelects(root, deny) {
			t.Errorf("root app must NOT select %s (raw manifests belong to platform-config, product dirs to the ApplicationSets)", deny)
		}
	}
}

func TestProductApplicationSets(t *testing.T) {
	sm := realSpoke(t)
	want := map[string]struct{ project, subdir string }{
		"product-onboarding": {"product-onboarding", "/onboarding"},
		"product-workloads":  {"products", "/workload"},
	}
	seen := 0
	for _, as := range sm.ofKind("ApplicationSet") {
		w, ok := want[docName(as.Doc)]
		if !ok {
			continue
		}
		seen++
		gens := asList(get(as.Doc, "spec", "generators"))
		if len(gens) != 1 {
			t.Fatalf("%s: expected one generator", docName(as.Doc))
		}
		dirs := asList(get(gens[0], "git", "directories"))
		var includeProducts, excludeTemplate bool
		for _, d := range dirs {
			dm := asMap(d)
			switch {
			case str(dm["path"]) == "spoke/clusters/main/products/*" && dm["exclude"] != true:
				includeProducts = true
			case str(dm["path"]) == "spoke/clusters/main/products/_template" && dm["exclude"] == true:
				excludeTemplate = true
			}
		}
		if !includeProducts || !excludeTemplate {
			t.Errorf("%s: generator must include products/* and exclude products/_template, got %v", docName(as.Doc), dirs)
		}
		if got := str(get(as.Doc, "spec", "template", "spec", "project")); got != w.project {
			t.Errorf("%s: project %q, want %q", docName(as.Doc), got, w.project)
		}
		if got := str(get(as.Doc, "spec", "template", "spec", "source", "path")); !strings.HasSuffix(got, w.subdir) {
			t.Errorf("%s: source.path %q must end with %s", docName(as.Doc), got, w.subdir)
		}
		if got := str(get(as.Doc, "spec", "template", "spec", "destination", "namespace")); got != "product-{{.path.basename}}" {
			t.Errorf("%s: destination namespace %q must be derived from the directory name", docName(as.Doc), got)
		}
	}
	if seen != len(want) {
		t.Fatalf("expected ApplicationSets %v, found %d", want, seen)
	}
}

func TestProductProjectsSeparateOwnership(t *testing.T) {
	sm := realSpoke(t)
	products := appProject(t, sm, "products")
	if len(asList(get(products, "spec", "clusterResourceWhitelist"))) != 0 {
		t.Error("products project must not allow any cluster-scoped resource")
	}
	allowed := listKinds(get(products, "spec", "namespaceResourceWhitelist"))
	for _, forbidden := range []string{"networking.k8s.io/NetworkPolicy", "/ResourceQuota", "/LimitRange", "/Namespace", "/Secret", "rbac.authorization.k8s.io/Role", "rbac.authorization.k8s.io/RoleBinding"} {
		if allowed[forbidden] {
			t.Errorf("products project must not allow %s", forbidden)
		}
	}
	for _, need := range []string{"apps/Deployment", "/Service", "gateway.networking.k8s.io/HTTPRoute"} {
		if !allowed[need] {
			t.Errorf("products project must allow %s", need)
		}
	}

	onboarding := appProject(t, sm, "product-onboarding")
	if got := listKinds(get(onboarding, "spec", "clusterResourceWhitelist")); len(got) != 1 || !got["/Namespace"] {
		t.Errorf("product-onboarding may create only Namespace at cluster scope, got %v", got)
	}
	nsKinds := listKinds(get(onboarding, "spec", "namespaceResourceWhitelist"))
	for _, need := range []string{"networking.k8s.io/NetworkPolicy", "/ResourceQuota", "/LimitRange"} {
		if !nsKinds[need] {
			t.Errorf("product-onboarding must allow %s", need)
		}
	}
	if nsKinds["apps/Deployment"] || nsKinds["rbac.authorization.k8s.io/RoleBinding"] {
		t.Error("product-onboarding must not allow workloads or RBAC")
	}
	for _, d := range asList(get(onboarding, "spec", "destinations")) {
		if ns := str(asMap(d)["namespace"]); ns != "product-*" {
			t.Errorf("product-onboarding destination %q must be product-*", ns)
		}
	}
}

func TestProductTemplateMatchesProjectBoundaries(t *testing.T) {
	sm := realSpoke(t)
	products := listKinds(get(appProject(t, sm, "products"), "spec", "namespaceResourceWhitelist"))
	onboarding := listKinds(get(appProject(t, sm, "product-onboarding"), "spec", "namespaceResourceWhitelist"))
	digestRef := regexp.MustCompile(`^registry\.internal\.example\.com/<org>/<app>@sha256:<digest>$`)
	var workload, onboard int
	for _, d := range sm.Docs {
		file := filepath.ToSlash(d.File)
		if !strings.Contains(file, "spoke/clusters/main/products/_template/") {
			continue
		}
		key := ""
		if g := strings.SplitN(str(d.Doc["apiVersion"]), "/", 2); len(g) == 2 {
			key = g[0]
		}
		key += "/" + docKind(d.Doc)
		switch {
		case strings.Contains(file, "/_template/workload/"):
			workload++
			if !products[key] {
				t.Errorf("%s: %s is not permitted by the products project", file, key)
			}
			if docKind(d.Doc) == "Deployment" {
				for _, c := range asList(get(d.Doc, "spec", "template", "spec", "containers")) {
					if img := str(asMap(c)["image"]); !digestRef.MatchString(img) {
						t.Errorf("%s: template image %q must be registry.internal.example.com/<org>/<app>@sha256:<digest>", file, img)
					}
				}
			}
		case strings.Contains(file, "/_template/onboarding/"):
			onboard++
			if docKind(d.Doc) != "Namespace" && !onboarding[key] {
				t.Errorf("%s: %s is not permitted by the product-onboarding project", file, key)
			}
		}
	}
	if workload == 0 || onboard == 0 {
		t.Fatalf("template must contain onboarding (%d) and workload (%d) manifests", onboard, workload)
	}
}

// appByName returns the Application with the given name from the real Spoke tree.
func appByName(t *testing.T, sm spokeModel, name string) m {
	t.Helper()
	for _, a := range sm.ofKind("Application") {
		if docName(a.Doc) == name {
			return a.Doc
		}
	}
	t.Fatalf("Application %s not found", name)
	return nil
}

func relYAMLFiles(t *testing.T, dir string, recurse bool) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if !recurse && p != dir {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(p, ".yaml") {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Every raw manifest under platform/ is synced by exactly one Application: Applications by the root app,
// routing/issuer/tunnel/CoreDNS manifests by platform-config (never by the root app with its narrow bootstrap project).
func TestPlatformManifestsHaveExactlyOneOwner(t *testing.T) {
	sm := realSpoke(t)
	root, cfg := appByName(t, sm, "aitown-spoke-root"), appByName(t, sm, "platform-config")
	for _, f := range relYAMLFiles(t, filepath.Join("..", "..", "spoke", "clusters", "main", "platform"), true) {
		inRoot, inCfg := argoDirectorySelects(root, "platform/"+f), argoDirectorySelects(cfg, f)
		if inRoot == inCfg {
			t.Errorf("platform/%s must be synced by exactly one of root (%v) / platform-config (%v)", f, inRoot, inCfg)
		}
	}
}

// Every spoke/policies manifest is reconciled by exactly one of the two policy Applications
// (gateway-policy.yaml needs Envoy Gateway CRDs, so it syncs later); seccomp JSON is not a manifest.
func TestPolicyManifestsHaveExactlyOneApplication(t *testing.T) {
	sm := realSpoke(t)
	early := appByName(t, sm, "platform-policies")
	late := appByName(t, sm, "platform-gateway-policy")
	if str(get(early, "spec", "source", "directory", "recurse")) == "true" {
		t.Error("platform-policies must not recurse (seccomp/*.json are node files, not manifests)")
	}
	files := relYAMLFiles(t, filepath.Join("..", "..", "spoke", "policies"), false)
	if len(files) < 5 {
		t.Fatalf("expected the spoke/policies manifests, got %v", files)
	}
	for _, f := range files {
		inEarly, inLate := argoDirectorySelects(early, f), argoDirectorySelects(late, f)
		if inEarly == inLate {
			t.Errorf("spoke/policies/%s must be reconciled by exactly one Application (early=%v late=%v)", f, inEarly, inLate)
		}
	}
	if !argoDirectorySelects(late, "gateway-policy.yaml") || !argoDirectorySelects(early, "namespaces.yaml") {
		t.Error("gateway-policy.yaml must sync late; namespaces.yaml must sync early")
	}
}
