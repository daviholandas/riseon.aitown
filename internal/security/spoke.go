package security

import (
	"fmt"
	"path/filepath"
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
	case "ci", "renovate", "products":
		return true
	}
	return strings.HasPrefix(ns, "product-")
}

// psaBaselineExceptions lists the ONLY namespaces allowed to enforce `baseline` although the pool
// they serve is security sensitive, mapped to the namespace label that identifies the pool.
// `ci-build` runs Buildah step Pods: Buildah needs a nested user namespace, which the
// runtime-default seccomp profile blocks, and `restricted` (root in the container, added
// capabilities, Localhost seccomp) cannot admit it. See
// docs/en/adr/ADR-0007-ci-pod-security-and-registry-path.md. The exception is conditional: the
// namespace must keep `restricted` audit/warn labels and the compensating MutatingAdmissionPolicy
// (checkCIBuildCompensation) must be present.
var psaBaselineExceptions = map[string]string{"ci-build": "aitown.io/ci-pool"}

// psaPrivilegedExceptions lists the ONLY namespaces allowed to enforce `privileged`, mapped to the single
// DaemonSet that may run there. `monitoring-node` hosts node-exporter, which needs read-only hostPath mounts of
// the host root, /proc, /sys and the textfile directory; no Pod Security level below `privileged` admits hostPath.
// The exception is conditional (checkPrivilegedException): labelled with the workload name, audit/warn at
// `baseline`, a default-deny NetworkPolicy (checkSpokeNetpol), and a workload that is non-root, drops every
// capability, never shares host namespaces and only mounts hostPath volumes read-only. See
// docs/en/spoke-cluster.md ("Node-exporter PSA exception").
var psaPrivilegedExceptions = map[string]string{"monitoring-node": "node-exporter"}

const privilegedExceptionLabel = "aitown.io/privileged-exception"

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
		case lvl == "privileged" && psaPrivilegedExceptions[ns] != "":
			problems = append(problems, checkPrivilegedException(sm, ns, psaPrivilegedExceptions[ns])...)
		case lvl != "restricted" && lvl != "baseline":
			problems = append(problems, fmt.Sprintf("%s: enforce=%s (must be restricted or baseline)", ns, lvl))
		case lvl != "restricted" && psaRestrictedRequired(ns):
			problems = append(problems, fmt.Sprintf("%s: enforce=%s (must be restricted)", ns, lvl))
		}
		if _, exception := psaBaselineExceptions[ns]; exception && lvl == "baseline" {
			for _, mode := range []string{"audit", "warn"} {
				if sm.Namespaces[ns]["pod-security.kubernetes.io/"+mode] != "restricted" {
					problems = append(problems, fmt.Sprintf("%s: baseline exception requires pod-security.kubernetes.io/%s=restricted", ns, mode))
				}
			}
			problems = append(problems, checkCIBuildCompensation(sm, ns)...)
		}
	}
	problems = append(problems, checkProductOnboardingNames(sm)...)
	// Namespaces created implicitly by Argo CD must also have a labeled Namespace manifest.
	for _, app := range sm.ofKind("Application") {
		dest := str(get(app.Doc, "spec", "destination", "namespace"))
		if _, ok := sm.Namespaces[dest]; dest != "" && !ok {
			problems = append(problems, fmt.Sprintf("%s: Application %s targets namespace %s without a Namespace manifest", app.File, docName(app.Doc), dest))
		}
	}
	return problems
}

// checkPrivilegedException verifies the compensating controls of the `privileged` namespace exception: the
// namespace is labelled with the workload it exists for and keeps `baseline` audit/warn labels, nothing but
// that one DaemonSet (and no Argo CD Application, which could deploy anything) targets it, and the DaemonSet is
// hardened as far as hostPath access allows.
func checkPrivilegedException(sm spokeModel, ns, workload string) []string {
	var problems []string
	labels := sm.Namespaces[ns]
	if labels[privilegedExceptionLabel] != workload {
		problems = append(problems, fmt.Sprintf("%s: privileged exception requires label %s=%s", ns, privilegedExceptionLabel, workload))
	}
	for _, mode := range []string{"audit", "warn"} {
		if labels["pod-security.kubernetes.io/"+mode] != "baseline" {
			problems = append(problems, fmt.Sprintf("%s: privileged exception requires pod-security.kubernetes.io/%s=baseline", ns, mode))
		}
	}
	for _, app := range sm.ofKind("Application") {
		if str(get(app.Doc, "spec", "destination", "namespace")) == ns {
			problems = append(problems, fmt.Sprintf("%s: Application %s must not deploy into privileged namespace %s", app.File, docName(app.Doc), ns))
		}
	}
	var found bool
	for _, d := range sm.Docs {
		if docNS(d.Doc) != ns {
			continue
		}
		switch kind := docKind(d.Doc); kind {
		case "Deployment", "StatefulSet", "ReplicaSet", "ReplicationController", "Job", "CronJob", "Pod":
			problems = append(problems, fmt.Sprintf("%s: %s %s is not allowed in privileged namespace %s (only DaemonSet %s)", d.File, kind, docName(d.Doc), ns, workload))
		case "DaemonSet":
			if docName(d.Doc) != workload {
				problems = append(problems, fmt.Sprintf("%s: DaemonSet %s is not allowed in privileged namespace %s (only %s)", d.File, docName(d.Doc), ns, workload))
				continue
			}
			found = true
			problems = append(problems, checkPrivilegedDaemonSet(d)...)
		}
	}
	if !found {
		problems = append(problems, fmt.Sprintf("%s: privileged exception requires DaemonSet %s (otherwise remove the exception)", ns, workload))
	}
	return problems
}

func checkPrivilegedDaemonSet(d srcDoc) []string {
	var problems []string
	pod := asMap(get(d.Doc, "spec", "template", "spec"))
	bad := func(msg string) {
		problems = append(problems, fmt.Sprintf("%s: DaemonSet %s %s", d.File, docName(d.Doc), msg))
	}
	for _, k := range []string{"hostNetwork", "hostPID", "hostIPC"} {
		if str(pod[k]) == "true" {
			bad("must not set " + k)
		}
	}
	podNonRoot := str(get(pod, "securityContext", "runAsNonRoot")) == "true"
	var containers []any
	containers = append(containers, asList(pod["containers"])...)
	containers = append(containers, asList(pod["initContainers"])...)
	if len(asList(pod["containers"])) == 0 {
		bad("has no containers")
	}
	readOnlyMounts := map[string]bool{} // mount name -> every mount is readOnly
	for _, raw := range containers {
		c := asMap(raw)
		name := str(c["name"])
		sc := asMap(c["securityContext"])
		if str(sc["privileged"]) == "true" {
			bad("container " + name + " must not be privileged")
		}
		if str(sc["allowPrivilegeEscalation"]) != "false" {
			bad("container " + name + " must set allowPrivilegeEscalation=false")
		}
		if str(sc["runAsNonRoot"]) != "true" && !podNonRoot {
			bad("container " + name + " must run as non-root")
		}
		if str(sc["runAsUser"]) == "0" {
			bad("container " + name + " must not run as uid 0")
		}
		dropAll := false
		for _, cp := range asList(get(sc, "capabilities", "drop")) {
			if str(cp) == "ALL" {
				dropAll = true
			}
		}
		if !dropAll {
			bad("container " + name + " must drop ALL capabilities")
		}
		if len(asList(get(sc, "capabilities", "add"))) != 0 {
			bad("container " + name + " must not add capabilities")
		}
		for _, vm := range asList(c["volumeMounts"]) {
			mm := asMap(vm)
			vn := str(mm["name"])
			ro := str(mm["readOnly"]) == "true"
			if prev, seen := readOnlyMounts[vn]; seen {
				ro = ro && prev
			}
			readOnlyMounts[vn] = ro
		}
	}
	for _, raw := range asList(pod["volumes"]) {
		v := asMap(raw)
		hp := asMap(v["hostPath"])
		if hp == nil {
			continue
		}
		name := str(v["name"])
		path := str(hp["path"])
		if strings.Contains(path, "docker.sock") || strings.Contains(path, "containerd.sock") || strings.Contains(path, "crio.sock") {
			bad("volume " + name + " must not expose a container runtime socket")
		}
		if ro, mounted := readOnlyMounts[name]; !mounted || !ro {
			bad("hostPath volume " + name + " must be mounted readOnly")
		}
	}
	return problems
}

// checkCIBuildCompensation requires the admission controls that justify the baseline exception: a
// MutatingAdmissionPolicyBinding selecting the pool namespace label and a policy that pins
// allowPrivilegeEscalation=false, privileged=false, dropped capabilities and a Localhost seccomp profile.
func checkCIBuildCompensation(sm spokeModel, ns string) []string {
	poolLabel := psaBaselineExceptions[ns]
	poolValue := sm.Namespaces[ns][poolLabel]
	if poolValue == "" {
		return []string{fmt.Sprintf("%s: baseline exception requires label %s", ns, poolLabel)}
	}
	policyName := ""
	for _, b := range sm.ofKind("MutatingAdmissionPolicyBinding") {
		if str(get(b.Doc, "spec", "matchResources", "namespaceSelector", "matchLabels", poolLabel)) == poolValue {
			policyName = str(get(b.Doc, "spec", "policyName"))
		}
	}
	if policyName == "" {
		return []string{fmt.Sprintf("%s: baseline exception requires a MutatingAdmissionPolicyBinding selecting %s=%s", ns, poolLabel, poolValue)}
	}
	for _, p := range sm.ofKind("MutatingAdmissionPolicy") {
		if docName(p.Doc) != policyName {
			continue
		}
		var body strings.Builder
		walk(p.Doc, func(_ string, v any) {
			if t, ok := v.(string); ok {
				body.WriteString(t)
				body.WriteString("\n")
			}
		})
		text := body.String()
		var problems []string
		for _, want := range []string{"allowPrivilegeEscalation: false", "privileged: false", `drop: ["ALL"]`, `type: "Localhost"`} {
			if !strings.Contains(text, want) {
				problems = append(problems, fmt.Sprintf("%s: MutatingAdmissionPolicy %s must pin %s", ns, policyName, want))
			}
		}
		return problems
	}
	return []string{fmt.Sprintf("%s: MutatingAdmissionPolicy %s not found", ns, policyName)}
}

// checkProductOnboardingNames makes the namespace derived from a product directory
// (`products/<dir>/` -> `product-<dir>`, see the product ApplicationSets) the only one an
// onboarding directory can declare, and keeps Namespace manifests out of product workload
// directories (which the `products` Argo CD project could not create anyway).
func checkProductOnboardingNames(sm spokeModel) []string {
	var problems []string
	const prefix = "spoke/clusters/main/products/"
	for _, d := range sm.Docs {
		file := filepath.ToSlash(d.File)
		i := strings.Index(file, prefix)
		if i < 0 || docKind(d.Doc) != "Namespace" {
			continue
		}
		parts := strings.Split(file[i+len(prefix):], "/")
		if parts[0] == "_template" || len(parts) < 2 {
			continue
		}
		if len(parts) < 3 || parts[1] != "onboarding" {
			problems = append(problems, fmt.Sprintf("%s: Namespace manifests belong in products/<dir>/onboarding/ (platform-owned)", d.File))
			continue
		}
		if want := "product-" + parts[0]; docName(d.Doc) != want {
			problems = append(problems, fmt.Sprintf("%s: Namespace %s must be named %s (derived from its directory)", d.File, docName(d.Doc), want))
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
	var apps []srcDoc
	for _, a := range sm.ofKind("Application") {
		src := asMap(get(a.Doc, "spec", "source"))
		if str(src["chart"]) == "woodpecker" {
			apps = append(apps, a)
		}
	}
	if len(apps) == 0 {
		for _, a := range sm.ofKind("Application") {
			if docName(a.Doc) == "woodpecker" {
				apps = append(apps, a)
			}
		}
	}
	if len(apps) == 0 {
		return []string{"woodpecker Application not found"}
	}
	var problems []string
	for _, app := range apps {
		name := docName(app.Doc)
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
			problems = append(problems, name+": woodpecker helm values missing")
			continue
		}
		env := asMap(get(values, "agent", "env"))
		if str(env["WOODPECKER_BACKEND"]) != "kubernetes" {
			problems = append(problems, name+": agent.env.WOODPECKER_BACKEND must be kubernetes")
		}
		// Documented exception (ADR-0007): the dedicated build-pool agent schedules Buildah Pods into
		// the `ci-build` namespace and cannot force non-root; every other agent must.
		buildPool := str(env["WOODPECKER_BACKEND_K8S_NAMESPACE"]) == "ci-build" && str(env["WOODPECKER_AGENT_LABELS"]) == "pool=build"
		if !buildPool && str(env["WOODPECKER_BACKEND_K8S_SECCTX_NONROOT"]) != "true" {
			problems = append(problems, name+": agent.env.WOODPECKER_BACKEND_K8S_SECCTX_NONROOT must be \"true\"")
		}
		walk(app.Doc, func(k string, v any) {
			if strings.Contains(k, "docker.sock") || strings.Contains(str(v), "docker.sock") {
				problems = append(problems, name+": docker.sock referenced in woodpecker values")
			}
		})
	}
	return problems
}
