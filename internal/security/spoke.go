package security

import (
	"fmt"
	"sort"
	"strings"
)

const (
	labelPSAEnforce     = "pod-security.kubernetes.io/enforce"
	labelPublicIngress  = "aitown.io/public-ingress"
	labelInternalIngres = "aitown.io/internal-ingress"
)

// netpolExemptNamespaces are control-plane namespaces documented as not covered by a
// default-deny NetworkPolicy yet (see docs/en/security-model.md). Every other managed
// namespace must have one.
var netpolExemptNamespaces = map[string]bool{"argocd": true, "gateway-system": true, "cert-manager": true}

// psaRestrictedRequired reports namespaces that must enforce `restricted` (no baseline exception).
func psaRestrictedRequired(ns string) bool {
	switch ns {
	case "ci", "renovate", "products", "ci-build":
		return true
	}
	return strings.HasPrefix(ns, "product-")
}

// spokeModel is the parsed Spoke manifest tree.
type spokeModel struct {
	Docs       []srcDoc
	ParseErrs  []string
	Namespaces map[string]map[string]string // name -> labels
}

func loadSpoke(r repo) spokeModel {
	sm := spokeModel{Namespaces: map[string]map[string]string{}}
	sm.Docs, sm.ParseErrs = r.yamlTree("spoke")
	for _, d := range sm.Docs {
		if docKind(d.Doc) != "Namespace" {
			continue
		}
		labels := map[string]string{}
		for k, v := range asMap(get(d.Doc, "metadata", "labels")) {
			labels[k] = str(v)
		}
		sm.Namespaces[docName(d.Doc)] = labels
	}
	return sm
}

func (sm spokeModel) ofKind(kind string) []srcDoc {
	var out []srcDoc
	for _, d := range sm.Docs {
		if docKind(d.Doc) == kind {
			out = append(out, d)
		}
	}
	return out
}

func (sm spokeModel) namespaceNames() []string {
	var out []string
	for n := range sm.Namespaces {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func checkSpokePSA(sm spokeModel) []string {
	problems := append([]string(nil), sm.ParseErrs...)
	if _, ok := sm.Namespaces["ci"]; !ok {
		problems = append(problems, "namespace ci missing")
	}
	for _, req := range []string{"renovate", "products"} {
		if _, ok := sm.Namespaces[req]; !ok {
			problems = append(problems, "namespace "+req+" missing")
		}
	}
	for _, ns := range sm.namespaceNames() {
		lvl, ok := sm.Namespaces[ns][labelPSAEnforce]
		switch {
		case !ok || lvl == "":
			problems = append(problems, ns+": missing "+labelPSAEnforce)
		case lvl != "restricted" && lvl != "baseline":
			problems = append(problems, fmt.Sprintf("%s: enforce=%s (must be restricted or baseline)", ns, lvl))
		case lvl != "restricted" && psaRestrictedRequired(ns):
			problems = append(problems, fmt.Sprintf("%s: enforce=%s (must be restricted)", ns, lvl))
		}
	}
	// Namespaces created implicitly by Argo CD must also have a labeled Namespace manifest.
	for _, app := range sm.ofKind("Application") {
		dest := str(get(app.Doc, "spec", "destination", "namespace"))
		if _, ok := sm.Namespaces[dest]; dest != "" && !ok {
			problems = append(problems, fmt.Sprintf("%s: Application %s targets namespace %s without a Namespace manifest", app.File, docName(app.Doc), dest))
		}
	}
	return problems
}

// isDefaultDeny reports whether a NetworkPolicy selects every pod, covers Ingress and Egress and
// allows nothing.
func isDefaultDeny(np m) bool {
	spec := asMap(np["spec"])
	if sel := asMap(spec["podSelector"]); len(sel) != 0 {
		return false
	}
	types := map[string]bool{}
	for _, t := range asList(spec["policyTypes"]) {
		types[str(t)] = true
	}
	return types["Ingress"] && types["Egress"] && len(asList(spec["ingress"])) == 0 && len(asList(spec["egress"])) == 0
}

func checkSpokeNetpol(sm spokeModel) []string {
	problems := append([]string(nil), sm.ParseErrs...)
	covered := map[string]bool{}
	for _, np := range sm.ofKind("NetworkPolicy") {
		if isDefaultDeny(np.Doc) {
			covered[docNS(np.Doc)] = true
		}
	}
	if len(sm.Namespaces) == 0 {
		problems = append(problems, "no Namespace manifests found")
	}
	for _, ns := range sm.namespaceNames() {
		if !covered[ns] && !netpolExemptNamespaces[ns] {
			problems = append(problems, ns+": no default-deny NetworkPolicy (empty podSelector, Ingress+Egress, no rules)")
		}
	}
	return problems
}

// parentRefs returns the Gateway names an HTTPRoute attaches to.
func parentRefs(route m) []string {
	var out []string
	for _, p := range asList(get(route, "spec", "parentRefs")) {
		out = append(out, str(asMap(p)["name"]))
	}
	return out
}

func gatewayListenersSelect(gw m, label string) bool {
	ls := asList(get(gw, "spec", "listeners"))
	if len(ls) == 0 {
		return false
	}
	for _, l := range ls {
		an := get(l, "allowedRoutes", "namespaces")
		if str(get(an, "from")) != "Selector" || str(get(an, "selector", "matchLabels", label)) != "allowed" {
			return false
		}
	}
	return true
}

func checkSpokeGateway(sm spokeModel) []string {
	var problems []string
	gws := map[string]m{}
	for _, g := range sm.ofKind("Gateway") {
		gws[docName(g.Doc)] = g.Doc
	}
	if gw, ok := gws["public-gateway"]; !ok || !gatewayListenersSelect(gw, labelPublicIngress) {
		problems = append(problems, "public-gateway must select namespaces by "+labelPublicIngress+"=allowed")
	}
	if gw, ok := gws["internal-gateway"]; !ok || !gatewayListenersSelect(gw, labelInternalIngres) {
		problems = append(problems, "internal-gateway must select namespaces by "+labelInternalIngres+"=allowed")
	}
	routes := sm.ofKind("HTTPRoute")
	if len(routes) == 0 {
		problems = append(problems, "no HTTPRoute manifests found")
	}
	for _, rt := range routes {
		for _, parent := range parentRefs(rt.Doc) {
			label := ""
			switch parent {
			case "public-gateway":
				label = labelPublicIngress
			case "internal-gateway":
				label = labelInternalIngres
			}
			if label != "" && sm.Namespaces[docNS(rt.Doc)][label] != "allowed" {
				problems = append(problems, fmt.Sprintf("%s: HTTPRoute %s attaches to %s but namespace %s lacks %s=allowed", rt.File, docName(rt.Doc), parent, docNS(rt.Doc), label))
			}
		}
	}
	return problems
}

func checkCertManagerDNS01(sm spokeModel) []string {
	var problems []string
	issuers := append(sm.ofKind("ClusterIssuer"), sm.ofKind("Issuer")...)
	if len(issuers) == 0 {
		return []string{"no cert-manager Issuer/ClusterIssuer found"}
	}
	for _, is := range issuers {
		solvers := asList(get(is.Doc, "spec", "acme", "solvers"))
		if len(solvers) == 0 {
			problems = append(problems, docName(is.Doc)+": no ACME solvers")
		}
		for _, s := range solvers {
			sm := asMap(s)
			if sm["dns01"] == nil || sm["http01"] != nil {
				problems = append(problems, docName(is.Doc)+": solver must be dns01 only")
			}
		}
		walk(is.Doc, func(k string, _ any) {
			if k == "http01" {
				problems = append(problems, docName(is.Doc)+": contains http01")
			}
		})
	}
	return problems
}

func checkWoodpeckerK8s(sm spokeModel) []string {
	var app *srcDoc
	for _, a := range sm.ofKind("Application") {
		a := a
		src := asMap(get(a.Doc, "spec", "source"))
		if str(src["chart"]) == "woodpecker" || docName(a.Doc) == "woodpecker" {
			app = &a
			break
		}
	}
	if app == nil {
		return []string{"woodpecker Application not found"}
	}
	var problems []string
	helm := asMap(get(app.Doc, "spec", "source", "helm"))
	values := asMap(helm["valuesObject"])
	if values == nil {
		if raw := str(helm["values"]); raw != "" {
			if docs, err := decodeYAMLDocs([]byte(raw)); err == nil && len(docs) > 0 {
				values = docs[0]
			}
		}
	}
	if values == nil {
		return []string{"woodpecker helm values missing"}
	}
	env := asMap(get(values, "agent", "env"))
	if str(env["WOODPECKER_BACKEND"]) != "kubernetes" {
		problems = append(problems, "agent.env.WOODPECKER_BACKEND must be kubernetes")
	}
	if str(env["WOODPECKER_BACKEND_K8S_SECCTX_NONROOT"]) != "true" {
		problems = append(problems, "agent.env.WOODPECKER_BACKEND_K8S_SECCTX_NONROOT must be \"true\"")
	}
	walk(app.Doc, func(k string, v any) {
		if strings.Contains(k, "docker.sock") || strings.Contains(str(v), "docker.sock") {
			problems = append(problems, "docker.sock referenced in woodpecker values")
		}
	})
	return problems
}
