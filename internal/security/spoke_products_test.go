package security

import (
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

// argoGlob converts an Argo CD `directory.include` pattern (gobwas glob with {a,b} alternation) to a regexp.
func argoGlob(pattern string) *regexp.Regexp {
	var b strings.Builder
	b.WriteString("^")
	inAlt := false
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; c {
		case '*':
			if i+1 < len(pattern) && pattern[i+1] == '*' {
				b.WriteString(".*")
				i++
			} else {
				b.WriteString("[^/]*")
			}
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
		case '.', '+', '?', '(', ')', '[', ']', '^', '$', '|', '\\':
			b.WriteString("\\" + string(c))
		default:
			b.WriteByte(c)
		}
	}
	b.WriteString("$")
	return regexp.MustCompile(b.String())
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
	var include string
	for _, a := range sm.ofKind("Application") {
		if docName(a.Doc) == "aitown-spoke-root" {
			include = str(get(a.Doc, "spec", "source", "directory", "include"))
		}
	}
	if include == "" {
		t.Fatal("root Application include pattern not found")
	}
	re := argoGlob(include)
	for _, want := range []string{"products/applicationsets.yaml", "projects/projects.yaml", "forge/woodpecker.yaml", "platform/coredns-custom/coredns-custom.yaml"} {
		if !re.MatchString(want) {
			t.Errorf("root include %q must match %s", include, want)
		}
	}
	for _, deny := range []string{"products/_template/onboarding/namespace.yaml", "products/_template/workload/app.yaml", "products/demo-prod/onboarding/namespace.yaml", "products/demo-prod/workload/app.yaml"} {
		if re.MatchString(deny) {
			t.Errorf("root include %q must NOT match %s (product dirs are synced only through the ApplicationSets)", include, deny)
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
