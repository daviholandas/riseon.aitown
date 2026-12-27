package security

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

var (
	nftHookRE      = regexp.MustCompile(`type\s+filter\s+hook\s+(\w+)\s+priority\s+[^;]+;(?:\s*policy\s+(\w+)\s*;)?`)
	k3sAdmissionRE = regexp.MustCompile(`^--kube-apiserver-arg=admission-control-config-file=\S+psa-config\.yaml$`)
	sshToggleRE    = regexp.MustCompile(`(?m)^\s*\{%-?\s*if\s+not?\s*\(?\s*ssh_public_enabled|^\s*\{%-?\s*if\s+\(?\s*ssh_public_enabled`)
	portVarRE      = composeVarRE
	chainsSplitRE  = regexp.MustCompile(`\s+`)
)

// ---- Compose ----

// selfBuiltEnvImageRE matches `<prefix>/aitown-<name>@${<VAR>:?<message>}`: a self-built Hub image
// consumed by a digest that the deployer must supply (the `:?` form fails compose when unset).
var selfBuiltEnvImageRE = regexp.MustCompile(`^(.+)/aitown-([a-z0-9]+(?:-[a-z0-9]+)*)@\$\{([A-Z][A-Z0-9_]*):\?[^}]*\}$`)

// checkComposeImageDigests enforces the Hub image pinning policy and returns the problems found:
//   - no service may carry a `build:` key (images are built, signed and attested in CI);
//   - self-built images (`.../aitown-<name>`) are referenced either by a literal @sha256 digest or by
//     `<prefix>/aitown-<name>@${AITOWN_<NAME>_DIGEST:?...}` (mandatory, tag-less), and every such
//     variable must hold a 64-hex sha256 digest in hub/.env.example;
//   - every other image must carry a literal @sha256 digest.
func checkComposeImageDigests(r repo, services m) []string {
	var problems []string
	envVars := map[string]string{} // variable -> service that needs it
	for name, raw := range services {
		s := asMap(raw)
		img := strings.TrimSpace(str(s["image"]))
		if s["build"] != nil {
			problems = append(problems, name+"(has a build: key; Hub images are built in CI and pulled by digest)")
			continue
		}
		if img == "" {
			continue
		}
		if isSelfBuiltName(img) {
			if imageWithDigestRE.MatchString(img) {
				continue
			}
			mt := selfBuiltEnvImageRE.FindStringSubmatch(img)
			want := ""
			if mt != nil {
				want = "AITOWN_" + strings.ToUpper(strings.ReplaceAll(mt[2], "-", "_")) + "_DIGEST"
			}
			if mt == nil || mt[3] != want {
				problems = append(problems, name+"("+img+")")
				continue
			}
			envVars[mt[3]] = name
			continue
		}
		if !imageWithDigestRE.MatchString(img) {
			problems = append(problems, name+"("+img+")")
		}
	}
	if len(envVars) > 0 {
		values := map[string]string{}
		raw, err := r.read("hub/.env.example")
		for _, line := range strings.Split(raw, "\n") {
			k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
			if ok {
				values[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
			}
		}
		for v, svcName := range envVars {
			if err != nil {
				problems = append(problems, svcName+"(hub/.env.example unreadable)")
			} else if !sha256DigestRE.MatchString(values[v]) {
				problems = append(problems, svcName+"(hub/.env.example "+v+" is not a sha256 digest)")
			}
		}
	}
	sort.Strings(problems)
	return problems
}

type portSpec struct{ Host, Container, Proto string }

// parsePorts normalizes Compose short and long port syntax.
func parsePorts(v any) []portSpec {
	var out []portSpec
	for _, it := range asList(v) {
		if mm := asMap(it); mm != nil {
			proto := str(mm["protocol"])
			if proto == "" {
				proto = "tcp"
			}
			out = append(out, portSpec{str(mm["published"]), str(mm["target"]), proto})
			continue
		}
		s := portVarRE.ReplaceAllString(str(it), "VAR")
		proto := "tcp"
		if base, p, ok := strings.Cut(s, "/"); ok {
			s, proto = base, p
		}
		parts := strings.Split(s, ":")
		switch len(parts) {
		case 1:
			out = append(out, portSpec{"", parts[0], proto})
		default:
			out = append(out, portSpec{parts[len(parts)-2], parts[len(parts)-1], proto})
		}
	}
	return out
}

func headscalePortsOK(v any) bool {
	ps := parsePorts(v)
	if len(ps) != 2 {
		return false
	}
	have := map[string]bool{}
	for _, p := range ps {
		if p.Host != p.Container {
			return false
		}
		have[p.Container+"/"+p.Proto] = true
	}
	return have["443/tcp"] && have["3478/udp"]
}

func nonRootUser(u string) bool {
	u, _, _ = strings.Cut(strings.TrimSpace(u), ":")
	return u != "" && u != "0" && u != "root"
}

// ---- ACL ----

func checkHeadscaleACL(raw string) []string {
	doc, err := parseHuJSON(raw)
	if err != nil {
		return []string{"hub/headscale/acl.hujson does not parse: " + err.Error()}
	}
	acls := asList(doc["acls"])
	if len(acls) == 0 {
		return []string{"no acls defined"}
	}
	var problems []string
	for i, a := range acls {
		for _, field := range []string{"src", "dst"} {
			for _, e := range asList(asMap(a)[field]) {
				if strings.Contains(str(e), "*") {
					problems = append(problems, field+" contains wildcard "+str(e))
				}
			}
		}
		if len(asList(asMap(a)["src"])) == 0 || len(asList(asMap(a)["dst"])) == 0 {
			problems = append(problems, "acl "+fmt.Sprint(i)+" lacks src or dst")
		}
	}
	return problems
}

// ---- nftables ----

func checkNftablesDrop(tpl string) []string {
	hooks := map[string][]string{}
	for _, line := range strings.Split(tpl, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "{%") || strings.HasPrefix(t, "{#") {
			continue
		}
		if i := strings.Index(t, "#"); i >= 0 {
			t = t[:i]
		}
		if mt := nftHookRE.FindStringSubmatch(t); mt != nil {
			pol := mt[2]
			if pol == "" {
				pol = "accept"
			}
			hooks[mt[1]] = append(hooks[mt[1]], pol)
		}
	}
	var problems []string
	for _, h := range []string{"input", "forward"} {
		if len(hooks[h]) == 0 {
			problems = append(problems, "no "+h+" hook chain")
		}
		for _, p := range hooks[h] {
			if p != "drop" {
				problems = append(problems, h+" chain policy is "+p)
			}
		}
	}
	return problems
}

// ---- K3s ----

func checkK3sHardening(r repo) []string {
	var problems []string
	tasks, err := r.yamlTasks("ansible/roles/k3s/tasks/main.yml")
	if err != nil {
		return []string{err.Error()}
	}
	secrets, admission := false, false
	for _, t := range tasks {
		walk(t, func(k string, v any) {
			s, ok := v.(string)
			if !ok || (k != "cmd" && k != "shell" && k != "command") {
				return
			}
			for _, tok := range chainsSplitRE.Split(strings.TrimSpace(s), -1) {
				if tok == "--secrets-encryption" {
					secrets = true
				}
				if k3sAdmissionRE.MatchString(tok) {
					admission = true
				}
			}
		})
	}
	if !secrets {
		problems = append(problems, "K3s server install lacks --secrets-encryption")
	}
	if !admission {
		problems = append(problems, "K3s server install lacks admission-control-config-file=<psa-config.yaml>")
	}
	cfg, err := r.read("ansible/roles/k3s/templates/psa-config.yaml.j2")
	if err != nil {
		return append(problems, "psa-config.yaml.j2 missing")
	}
	docs, err := decodeYAMLDocs([]byte(cfg))
	if err != nil || len(docs) == 0 {
		return append(problems, "psa-config.yaml.j2 does not parse")
	}
	pssOK := false
	for _, p := range asList(docs[0]["plugins"]) {
		if str(asMap(p)["name"]) != "PodSecurity" {
			continue
		}
		lvl := str(get(p, "configuration", "defaults", "enforce"))
		pssOK = lvl == "baseline" || lvl == "restricted"
	}
	if !pssOK {
		problems = append(problems, "PodSecurity admission default enforce must be baseline or restricted")
	}
	return problems
}

// yamlTasks returns Ansible task mappings (flattening nested blocks).
func (r repo) yamlTasks(rel string) ([]m, error) {
	raw, err := r.read(rel)
	if err != nil {
		return nil, err
	}
	var doc any
	if err := yamlUnmarshal(raw, &doc); err != nil {
		return nil, err
	}
	var out []m
	var collect func(list []any)
	collect = func(list []any) {
		for _, it := range list {
			mm := asMap(it)
			if mm == nil {
				continue
			}
			out = append(out, mm)
			if b := asList(mm["block"]); b != nil {
				collect(b)
			}
		}
	}
	collect(asList(doc))
	return out, nil
}

func checkSSHLockdown(r repo, nftTpl string) []string {
	var problems []string
	if !sshToggleRE.MatchString(nftTpl) {
		problems = append(problems, "nftables template lacks an ssh_public_enabled conditional")
	}
	tasks, err := r.yamlTasks("ansible/roles/nftables/tasks/main.yml")
	if err != nil {
		return append(problems, err.Error())
	}
	guard := false
	for _, t := range tasks {
		for _, key := range []string{"ansible.builtin.command", "ansible.builtin.shell", "command", "shell"} {
			v := t[key]
			if s := str(v); s == "tailscale ip -4" || strings.TrimSpace(str(get(v, "cmd"))) == "tailscale ip -4" {
				guard = true
			}
		}
	}
	if !guard {
		problems = append(problems, "no `tailscale ip -4` precheck task")
	}
	return problems
}

func checkDockerGVisor(r repo) []string {
	var problems []string
	tasks, err := r.yamlTasks("ansible/roles/docker_gvisor/tasks/main.yml")
	if err != nil {
		return []string{err.Error()}
	}
	runsc, dockerUser := false, false
	for _, t := range tasks {
		walk(t, func(_ string, v any) {
			if s, ok := v.(string); ok {
				if s == "runsc" {
					runsc = true
				}
				if strings.Contains(s, "DOCKER-USER") {
					dockerUser = true
				}
			}
		})
	}
	if !runsc {
		problems = append(problems, "tasks do not install runsc")
	}
	if !dockerUser {
		problems = append(problems, "tasks lack the DOCKER-USER guard")
	}
	raw, err := r.read("ansible/roles/docker_gvisor/templates/daemon.json.j2")
	if err != nil {
		return append(problems, "daemon.json.j2 missing")
	}
	doc, err := parseHuJSON(raw)
	if err != nil || str(get(doc, "runtimes", "runsc", "path")) == "" {
		problems = append(problems, "daemon.json.j2 lacks runtimes.runsc.path")
	}
	return problems
}

// ---- Pipeline ----

type pipeStep struct {
	Name string
	Cmds []string
}

func pipelineSteps(doc m) []pipeStep {
	var out []pipeStep
	for _, s := range asList(doc["steps"]) {
		mm := asMap(s)
		st := pipeStep{Name: str(mm["name"])}
		switch c := mm["commands"].(type) {
		case []any:
			for _, x := range c {
				st.Cmds = append(st.Cmds, str(x))
			}
		case string:
			st.Cmds = append(st.Cmds, c)
		}
		out = append(out, st)
	}
	return out
}

// neutralized reports commands whose failure is swallowed (`|| true`).
func neutralized(cmd string) bool {
	return regexp.MustCompile(`\|\|\s*(true|:|exit\s+0)\b`).MatchString(cmd)
}

func cmdTokens(cmd string) []string { return chainsSplitRE.Split(strings.TrimSpace(cmd), -1) }

// hasFlagValue reports whether tokens contain `--flag value` or `--flag=value` and returns the value.
func flagValue(toks []string, flag string) (string, bool) {
	for i, t := range toks {
		if t == flag && i+1 < len(toks) {
			return toks[i+1], true
		}
		if v, ok := strings.CutPrefix(t, flag+"="); ok {
			return v, true
		}
	}
	return "", false
}

func trivyGates(toks []string) bool {
	if v, ok := flagValue(toks, "--exit-code"); !ok || v != "1" {
		return false
	}
	sev, _ := flagValue(toks, "--severity")
	set := map[string]bool{}
	for _, s := range strings.Split(strings.ToUpper(sev), ",") {
		set[s] = true
	}
	return set["HIGH"] && set["CRITICAL"]
}

// ---- Go source ----

func parseGoFile(raw string) *ast.File {
	f, err := parser.ParseFile(token.NewFileSet(), "", raw, 0)
	if err != nil {
		return nil
	}
	return f
}

func hasFunc(f *ast.File, name string) bool {
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == name {
			return true
		}
	}
	return false
}

// hasKeyValue finds `key: <value>` composite literal fields where value renders via match.
func hasKeyValue(f *ast.File, key string, match func(ast.Expr) bool) bool {
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		if kv, ok := n.(*ast.KeyValueExpr); ok {
			if id, ok := kv.Key.(*ast.Ident); ok && id.Name == key && match(kv.Value) {
				found = true
			}
		}
		return !found
	})
	return found
}

func isStringLit(want string) func(ast.Expr) bool {
	return func(e ast.Expr) bool {
		bl, ok := e.(*ast.BasicLit)
		return ok && bl.Kind == token.STRING && strings.Trim(bl.Value, "\"`") == want
	}
}

func isIdent(want string) func(ast.Expr) bool {
	return func(e ast.Expr) bool { id, ok := e.(*ast.Ident); return ok && id.Name == want }
}

// callsMethod reports whether f contains `<x>.<field>.<method>()`.
func callsMethod(f *ast.File, field, method string) bool {
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == method {
				if inner, ok := sel.X.(*ast.SelectorExpr); ok && inner.Sel.Name == field {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

func checkBrokerPolicy(policySrc, serverSrc string) []string {
	var problems []string
	pf := parseGoFile(policySrc)
	if pf == nil {
		return []string{"internal/sandboxbroker/policy.go does not parse"}
	}
	if !hasKeyValue(pf, "Runtime", isStringLit("runsc")) {
		problems = append(problems, "default Policy.Runtime is not \"runsc\"")
	}
	if !hasFunc(pf, "ValidateAndBuild") {
		problems = append(problems, "ValidateAndBuild missing")
	}
	if !hasKeyValue(pf, "Subpath", isIdent("taskID")) {
		problems = append(problems, "per-task workspace Subpath mount missing")
	}
	if !hasKeyValue(pf, "ReadOnly", isIdent("true")) {
		problems = append(problems, "read-only toolchains mount missing")
	}
	sf := parseGoFile(serverSrc)
	if sf == nil {
		return append(problems, "internal/sandboxbroker/server.go does not parse")
	}
	if !hasFunc(sf, "resolveManaged") {
		problems = append(problems, "resolveManaged missing")
	}
	if !callsMethod(sf, "createMu", "Lock") {
		problems = append(problems, "createMu serialization missing")
	}
	return problems
}

// stripHCLComments drops `#` and `//` line comments so commented-out Terraform cannot satisfy a check.
func stripHCLComments(src string) string {
	var out []string
	for _, line := range strings.Split(src, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "#") || strings.HasPrefix(t, "//") {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func checkHermesRBAC(r repo) []string {
	docs, err := r.yamlDocs("spoke/policies/rbac-hermes.yaml")
	if err != nil {
		return []string{"spoke/policies/rbac-hermes.yaml missing or invalid"}
	}
	var problems []string
	found := false
	for _, d := range docs {
		kind, name := docKind(d), docName(d)
		if strings.Contains(name, "hermes-k8s-sandbox") {
			problems = append(problems, "forbidden hermes-k8s-sandbox RBAC object")
		}
		if kind == "ClusterRoleBinding" {
			problems = append(problems, "ClusterRoleBinding not allowed for hermes-observer")
		}
		if (kind != "ClusterRole" && kind != "Role") || !strings.HasPrefix(name, "hermes-observer") {
			continue
		}
		found = true
		for _, rule := range asList(d["rules"]) {
			for _, v := range stringList(asMap(rule)["verbs"]) {
				if v != "get" && v != "list" && v != "watch" {
					problems = append(problems, name+" grants non-read verb "+v)
				}
			}
			for _, res := range stringList(asMap(rule)["resources"]) {
				if res == "*" || strings.Contains(res, "exec") || strings.Contains(res, "attach") || strings.Contains(res, "portforward") || res == "secrets" {
					problems = append(problems, name+" grants access to "+res)
				}
			}
		}
	}
	if !found {
		problems = append(problems, "hermes-observer role missing")
	}
	return problems
}

func checkCloudflared(sm spokeModel) []string {
	for _, d := range sm.ofKind("Deployment") {
		if docName(d.Doc) != "cloudflared" {
			continue
		}
		podSpec := asMap(get(d.Doc, "spec", "template", "spec"))
		nonRoot := get(podSpec, "securityContext", "runAsNonRoot") == true
		for _, c := range asList(podSpec["containers"]) {
			if get(c, "securityContext", "runAsNonRoot") == true {
				nonRoot = true
			}
			img := str(asMap(c)["image"])
			if strings.Contains(img, "cloudflared") && imageWithDigestRE.MatchString(img) && nonRoot {
				return nil
			}
		}
		return []string{"cloudflared Deployment must use a digest-pinned image and runAsNonRoot: true"}
	}
	return []string{"cloudflared Deployment not found"}
}

// ---- Factory profile execution isolation ----

var (
	// Hermes runs terminal tools on the Hub container itself unless a sandbox backend is selected, and that
	// container holds every secret and has open egress: `local` (or an omitted backend) is never acceptable.
	allowedFactoryTerminalBackends = map[string]bool{"aitown-sandbox": true, "aitown-docker-gvisor": true}
	secretLikeEnvNameRE            = regexp.MustCompile(`(?i)(TOKEN|SECRET|PASSWORD|PASSKEY|API_KEY|PRIVATE_KEY)`)
)

// checkFactoryTerminals asserts that no factory profile (or the Lead's merge-mode config policy) runs its
// terminal on the Hermes host, and that profiles neither list secret-looking names in terminal.env_passthrough
// nor carry the dead `terminal.sandbox_forward_env` key (Hermes never honors it for plugin providers).
func checkFactoryTerminals(r repo) []string {
	var problems []string
	profiles, _ := filepath.Glob(filepath.Join(r.dir, "factory", "profiles", "*", "config.yaml"))
	if len(profiles) == 0 {
		return []string{"factory/profiles/*/config.yaml missing: cannot prove terminal.backend isolation"}
	}
	sort.Strings(profiles)
	for _, abs := range profiles {
		rel, _ := filepath.Rel(r.dir, abs)
		rel = filepath.ToSlash(rel)
		doc, err := r.yamlDoc(rel)
		if err != nil {
			problems = append(problems, rel+": unreadable: "+err.Error())
			continue
		}
		term := asMap(doc["terminal"])
		backend := str(term["backend"])
		if !allowedFactoryTerminalBackends[backend] {
			problems = append(problems, fmt.Sprintf("%s: terminal.backend must be aitown-sandbox or aitown-docker-gvisor, got %q (never local)", rel, backend))
		}
		if str(term["degraded_mode"]) != "fail" {
			problems = append(problems, rel+": terminal.degraded_mode must be fail")
		}
		if _, dead := term["sandbox_forward_env"]; dead {
			problems = append(problems, rel+": terminal.sandbox_forward_env is not honored by Hermes; credentials are forwarded by factory/sandbox only")
		}
		for _, n := range asList(term["env_passthrough"]) {
			if secretLikeEnvNameRE.MatchString(str(n)) {
				problems = append(problems, fmt.Sprintf("%s: terminal.env_passthrough must not list secret %q", rel, str(n)))
			}
		}
	}
	policies, _ := filepath.Glob(filepath.Join(r.dir, "factory", "config", "config-policy", "*.yaml"))
	sort.Strings(policies)
	for _, abs := range policies {
		rel, _ := filepath.Rel(r.dir, abs)
		rel = filepath.ToSlash(rel)
		doc, err := r.yamlDoc(rel)
		if err != nil {
			problems = append(problems, rel+": unreadable: "+err.Error())
			continue
		}
		if b := str(get(doc, "enforce", "terminal", "backend")); !allowedFactoryTerminalBackends[b] {
			problems = append(problems, fmt.Sprintf("%s: enforce.terminal.backend must be aitown-sandbox or aitown-docker-gvisor, got %q", rel, b))
		}
		if b := str(get(doc, "defaults", "terminal", "backend")); b != "" && !allowedFactoryTerminalBackends[b] {
			problems = append(problems, fmt.Sprintf("%s: defaults.terminal.backend must not be %q", rel, b))
		}
	}
	return problems
}

// egressDefaultDenyProblems flags general-purpose exfiltration channels in the default sandbox egress
// allowlist. GitHub is a bidirectional channel (issues, gists, releases, pushes); toolchains are pre-synced
// read-only, so it is a per-deployment opt-in documented in docs/en/security-model.md, never a default.
func egressDefaultDenyProblems(domains []string) []string {
	var problems []string
	for _, d := range domains {
		host := strings.ToLower(strings.TrimSpace(d))
		if host == "github.com" || strings.HasSuffix(host, ".github.com") || strings.HasSuffix(host, "githubusercontent.com") ||
			strings.HasSuffix(host, "githubassets.com") {
			problems = append(problems, "default sandbox egress allowlist must not include GitHub domain "+host)
		}
	}
	return problems
}

// hasRootBind reports a compose volume that binds the host root (`/`, `/:/host`, long form source "/"), which would
// expose /var/run/docker.sock inside the container without the path ever being written down.
func hasRootBind(v any) bool {
	for _, it := range asList(v) {
		if mm := asMap(it); mm != nil {
			if str(mm["type"]) == "bind" && strings.TrimRight(str(mm["source"]), "/") == "" && str(mm["source"]) != "" {
				return true
			}
			continue
		}
		src, _, _ := strings.Cut(str(it), ":")
		if strings.TrimSpace(src) == "/" {
			return true
		}
	}
	return false
}

// hermesSecretEnvRE matches environment names that carry a credential. Hermes must receive none of them through
// compose `environment:` (ADR-0010): provider/platform credentials live only in the credential gateway, and the
// per-role forge tokens reach Hermes through hermes/.env.
var hermesSecretEnvRE = regexp.MustCompile(`(?i)(_API_KEY$|_TOKEN$|PRIVATE_KEY|PASSWORD|SECRET|PASSKEY)`)

// checkHermesCredentialBoundary verifies the credential boundary around the long-running Hermes container:
// it has no route out except the internal hermes-net (credential gateway + allowlisted egress proxy), carries no
// credential in its compose environment, never loads the gateway's env file, and the gateway itself is hardened
// and forwards only to fixed https upstreams.
func checkHermesCredentialBoundary(r repo, cmpDoc m) []string {
	var problems []string
	services := asMap(cmpDoc["services"])
	networks := asMap(cmpDoc["networks"])
	hermes := asMap(services["hermes"])
	gw := asMap(services["credential-gateway"])
	proxy := asMap(services["hermes-egress-proxy"])
	if hermes == nil || gw == nil || proxy == nil {
		return []string{"hub/compose.yaml must define hermes, credential-gateway and hermes-egress-proxy"}
	}
	if get(networks, "hermes-net", "internal") != true {
		problems = append(problems, "networks.hermes-net must be internal: true")
	}
	hermesNets := asList(hermes["networks"])
	if mm := asMap(hermes["networks"]); mm != nil {
		hermesNets = nil
		for k := range mm {
			hermesNets = append(hermesNets, k)
		}
	}
	onHermesNet := false
	for _, n := range hermesNets {
		name := str(n)
		if name == "hermes-net" {
			onHermesNet = true
		}
		if get(networks, name, "internal") != true {
			problems = append(problems, "hermes is attached to non-internal network "+name+" (direct egress)")
		}
	}
	if !onHermesNet {
		problems = append(problems, "hermes must be attached to hermes-net")
	}
	if str(hermes["network_mode"]) != "" {
		problems = append(problems, "hermes must not set network_mode")
	}
	env := envMap(hermes["environment"])
	for k := range env {
		if hermesSecretEnvRE.MatchString(k) {
			problems = append(problems, "hermes environment carries credential "+k+" (move it to the credential gateway or hermes/.env)")
		}
	}
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY"} {
		if !strings.Contains(env[k], "aitown-hermes-egress-proxy") {
			problems = append(problems, "hermes "+k+" must point at aitown-hermes-egress-proxy")
		}
	}
	for _, f := range asList(hermes["env_file"]) {
		path := str(f)
		if mm := asMap(f); mm != nil {
			path = str(mm["path"])
		}
		if strings.Contains(path, "credential-gateway/") {
			problems = append(problems, "hermes must not load the credential gateway env file "+path)
		}
	}
	if gw["read_only"] != true || !containsAny(asListStrings(gw["cap_drop"]), "ALL") {
		problems = append(problems, "credential-gateway must be read_only with cap_drop: [ALL]")
	}
	if len(asList(gw["ports"])) > 0 || len(asList(proxy["ports"])) > 0 {
		problems = append(problems, "credential-gateway and hermes-egress-proxy must not publish ports")
	}
	if containsAny(volumeStrings(gw["volumes"]), "docker.sock") {
		problems = append(problems, "credential-gateway must not mount docker.sock")
	}
	routesRaw, err := r.read("hub/credential-gateway/routes.yaml")
	var routes struct {
		Routes []struct {
			Name          string   `yaml:"name"`
			Upstream      string   `yaml:"upstream"`
			DirectOAuth   bool     `yaml:"direct_oauth"`
			UpstreamEnv   string   `yaml:"upstream_env"`
			CredentialEnv string   `yaml:"credential_env"`
			Inject        string   `yaml:"inject"`
			Methods       []string `yaml:"methods"`
			Paths         []string `yaml:"paths"`
			Hosts         []string `yaml:"hosts"`
			Tailnet       bool     `yaml:"tailnet"`
			Migration     *struct {
				LegacyToken string `yaml:"github_token_env"`
				GitHubApp   *struct {
					AppID          string `yaml:"app_id_env"`
					InstallationID string `yaml:"installation_id_env"`
					PrivateKey     string `yaml:"private_key_env"`
				} `yaml:"github_app"`
				Repositories string `yaml:"repositories_env"`
				Organization string `yaml:"organization_env"`
			} `yaml:"migration"`
			WoodpeckerActivate *struct {
				Organization string `yaml:"organization_env"`
			} `yaml:"woodpecker_activate"`
			Provenance *struct {
				FetchPaths    []string            `yaml:"fetch_paths"`
				RecordPaths   []string            `yaml:"record_paths"`
				RequestFields map[string][]string `yaml:"request_fields"`
			} `yaml:"provenance"`
		} `yaml:"routes"`
	}
	if err != nil || yaml.Unmarshal([]byte(routesRaw), &routes) != nil || len(routes.Routes) == 0 {
		problems = append(problems, "hub/credential-gateway/routes.yaml missing or invalid")
	}
	routeHosts := map[string]string{}
	directOAuthAllowed := map[string]bool{}
	for _, rt := range routes.Routes {
		if rt.Upstream != "" && !strings.HasPrefix(rt.Upstream, "https://") {
			problems = append(problems, "credential gateway route "+rt.Name+" upstream must be https")
		}
		host := ""
		if u, err := url.Parse(rt.Upstream); err == nil {
			host = strings.ToLower(u.Hostname())
			routeHosts[host] = rt.Name
		}
		// A clone-capable route must enforce operator-approved source provenance, never arbitrary fetch URLs.
		if rt.Name == "forgejo-import" {
			m := rt.Migration
			if m == nil || m.LegacyToken != "" || m.GitHubApp == nil || m.GitHubApp.AppID != "AITOWN_IMPORT_GITHUB_APP_ID" || m.GitHubApp.InstallationID != "AITOWN_IMPORT_GITHUB_INSTALLATION_ID" || m.GitHubApp.PrivateKey != "AITOWN_IMPORT_GITHUB_APP_PRIVATE_KEY" || m.Repositories != "" || m.Organization != "AITOWN_FORGEJO_IMPORT_ORG" || rt.Inject != "token" || rt.CredentialEnv != "AITOWN_FORGEJO_IMPORT_TOKEN" || rt.UpstreamEnv != "AITOWN_FORGEJO_IMPORT_UPSTREAM" || rt.Upstream != "" || !rt.Tailnet || len(rt.Methods) != 2 || rt.Methods[0] != "GET" || rt.Methods[1] != "POST" || len(rt.Paths) != 5 || rt.Paths[0] != "/api/v1/repos/migrate" || rt.Paths[1] != "/api/v1/repos/snapshot" || rt.Paths[2] != "/source-refs" || rt.Paths[3] != "/integration" || rt.Paths[4] != "/refresh" || len(rt.Hosts) != 0 || rt.DirectOAuth {
				problems = append(problems, "private imports must enforce the fixed Forgejo migration route and exact source repository provenance")
			}
		}
		// The Woodpecker admin token is only usable through the gateway's own activation handler, never a proxy.
		if rt.Name == "woodpecker-activate" {
			wa := rt.WoodpeckerActivate
			if wa == nil || wa.Organization != "AITOWN_WOODPECKER_ACTIVATE_ORG" || rt.CredentialEnv != "AITOWN_WOODPECKER_ADMIN_TOKEN" || rt.UpstreamEnv != "AITOWN_WOODPECKER_UPSTREAM" || rt.Upstream != "" || rt.Inject != "bearer" || !rt.Tailnet || len(rt.Methods) != 1 || rt.Methods[0] != "POST" || len(rt.Paths) != 1 || rt.Paths[0] != "/activate" || len(rt.Hosts) != 0 || rt.DirectOAuth {
				problems = append(problems, "Woodpecker activation must be the fixed Tailnet POST /activate route restricted to AITOWN_WOODPECKER_ACTIVATE_ORG")
			}
		} else if rt.WoodpeckerActivate != nil {
			problems = append(problems, "credential gateway route "+rt.Name+" must not set woodpecker_activate (only woodpecker-activate may)")
		}
		if rt.DirectOAuth {
			if !directOAuthCapableUpstreams[host] {
				problems = append(problems, "credential gateway route "+rt.Name+" ("+host+") must not set direct_oauth")
			} else {
				directOAuthAllowed[host] = true
			}
		}
		// A service that fetches arbitrary URLs for the caller is an exfiltration channel unless the gateway
		// enforces URL provenance and refuses the request fields that run code or send data (ADR-0011).
		if fetchCapableUpstreams[host] {
			pv := rt.Provenance
			if pv == nil || len(pv.FetchPaths) == 0 || len(pv.RecordPaths) == 0 || len(pv.RequestFields) == 0 {
				problems = append(problems, "credential gateway route "+rt.Name+" ("+host+") must enforce provenance (fetch_paths, record_paths, request_fields)")
				continue
			}
			for path, fields := range pv.RequestFields {
				for _, f := range fields {
					if dangerousFetchFields[f] {
						problems = append(problems, "credential gateway route "+rt.Name+" must not accept field "+f+" on "+path)
					}
				}
			}
		}
	}
	alRaw, err := r.read("hub/hermes/egress-allowlist.yaml")
	var al egressAllowlistDoc
	if err != nil || yaml.Unmarshal([]byte(alRaw), &al) != nil || len(al.AllowedDomains) == 0 {
		problems = append(problems, "hub/hermes/egress-allowlist.yaml missing or invalid")
	}
	for _, d := range al.AllowedDomains {
		td := strings.ToLower(strings.TrimSpace(d))
		if td == "" || strings.HasPrefix(td, "*") {
			problems = append(problems, "Hermes egress allowlist must not use wildcards ("+td+")")
		}
		// Reaching a gateway upstream directly would bypass injection and provenance (e.g. keyless Firecrawl).
		if name, ok := routeHosts[td]; ok && !directOAuthAllowed[td] {
			problems = append(problems, "Hermes egress allowlist must not contain "+td+" (served by credential gateway route "+name+")")
		}
	}
	problems = append(problems, egressDefaultDenyProblems(al.AllowedDomains)...)
	return problems
}

// directOAuthCapableUpstreams are the only gateway-routed hosts where direct OAuth subscription clients
// (`claude-subscription-directsdk`, `google-ai-ultra`) may also connect through the egress allowlist.
var directOAuthCapableUpstreams = map[string]bool{
	"api.anthropic.com":                 true,
	"generativelanguage.googleapis.com": true,
}

// fetchCapableUpstreams fetch caller-chosen URLs server-side; their gateway routes must enforce provenance.
var fetchCapableUpstreams = map[string]bool{"api.firecrawl.dev": true}

// dangerousFetchFields make a fetch service run browser code, send caller data, or fetch beyond the approved URL.
var dangerousFetchFields = map[string]bool{
	"actions": true, "headers": true, "scrapeOptions": true, "webhook": true, "jsonOptions": true,
	"includePaths": true, "excludePaths": true, "crawlEntireDomain": true, "allowExternalLinks": true,
}

func asListStrings(v any) []string {
	var out []string
	for _, it := range asList(v) {
		out = append(out, str(it))
	}
	return out
}

var (
	housekeeperArtifacts = []string{"omp", "gh", "herdr", "herdr-core"}

	opsForbiddenREs = []*regexp.Regexp{
		regexp.MustCompile(`\bdocker\b[^;|&]*\s(run|create)(\s|$)`),
		regexp.MustCompile(`COMPOSE\[@\]\}"?[^;|&]*\s(run|create|exec)(\s|$)`),
		regexp.MustCompile(`\beval\b`),
		regexp.MustCompile(`\b(ba)?sh\s+-c\b`),
		regexp.MustCompile(`headscale`),
	}
)

// shellCode drops comment lines and joins backslash continuations of a shell script.
func shellCode(raw string) []string {
	var out []string
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\\\n", " "), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			out = append(out, trimmed)
		}
	}
	return out
}

// checkHousekeeperOps audits the fixed-action ops socket and script and the multiplexer used by the launcher.
func checkHousekeeperOps(r repo) []string {
	var problems []string
	sockRaw, err := r.read("ansible/roles/hub_ops/templates/aitown-hk-ops.socket.j2")
	if err != nil {
		problems = append(problems, "aitown-hk-ops.socket.j2 missing")
	} else {
		lines := shellCode(sockRaw)
		for _, want := range []string{"SocketMode=0660", "SocketUser=root", "SocketGroup=aitown-hk", "MaxConnections=2"} {
			if !slices.Contains(lines, want) {
				problems = append(problems, "aitown-hk-ops.socket.j2 missing "+want)
			}
		}
	}
	opsRaw, err := r.read("ansible/roles/hub_ops/files/aitown-hk-ops")
	if err != nil {
		problems = append(problems, "aitown-hk-ops missing")
	} else {
		lines := shellCode(opsRaw)
		for _, want := range []string{
			`hermes|sandbox-broker|sandbox-egress-proxy|hermes-egress-proxy|credential-gateway|caddy|vmagent|komodo-core|komodo-periphery) ;;`,
			`unblock|archive|approve_gate|promote|reopen) ;;`,
			`die "unsupported ops command" 2`,
			`toolchains-sync)`,
			`reprobe-capabilities)`,
			`spoke-prune-failed-pods)`,
			`spoke-rollout-restart)`,
			`spoke-argocd-refresh)`,
			`spoke-trigger-renovate)`,
			`forge|ci|ci-build|renovate|products) ;;`,
			`forge|ci|monitoring|products) ;;`,
			`deployments|statefulsets) ;;`,
		} {
			if !slices.Contains(lines, want) {
				problems = append(problems, "aitown-hk-ops missing fixed allowlist line "+want)
			}
		}
		for _, line := range lines {
			for _, re := range opsForbiddenREs {
				if m := re.FindString(line); m != "" {
					problems = append(problems, "aitown-hk-ops contains forbidden construct: "+m)
				}
			}
		}
	}
	shellRaw, err := r.read("ansible/roles/hub_ops/files/aitown-housekeeper-shell")
	if err != nil {
		problems = append(problems, "aitown-housekeeper-shell missing")
	} else if strings.Contains(strings.Join(shellCode(shellRaw), "\n"), "tmux") {
		problems = append(problems, "aitown-housekeeper-shell must not use tmux")
	}
	return problems
}

const housekeeperSpokeOpsRBACPath = "spoke/policies/rbac-housekeeper-ops.yaml"

var (
	spokeOpsNamespaces       = []string{"forge", "ci", "ci-build", "renovate", "products", "monitoring", "argocd"}
	spokeOpsForbiddenTargets = []string{
		"*", "secrets", "configmaps", "serviceaccounts", "roles", "clusterroles", "rolebindings",
		"clusterrolebindings", "pods/exec", "pods/attach", "pods/portforward", "pods/log", "nodes",
	}
)

// spokeOpsVerbAllowed is the complete grant table of the housekeeper-ops ServiceAccount.
func spokeOpsVerbAllowed(ns, group, resource, verb string) bool {
	in := func(names ...string) bool { return slices.Contains(names, ns) }
	read := verb == "get" || verb == "list"
	switch group + "/" + resource {
	case "/pods":
		return in("forge", "ci", "ci-build", "renovate", "products") && (read || verb == "delete")
	case "apps/deployments", "apps/statefulsets":
		return in("forge", "ci", "monitoring", "products") && (read || verb == "patch")
	case "batch/cronjobs":
		return ns == "renovate" && read
	case "batch/jobs":
		return ns == "renovate" && (read || verb == "create")
	case "argoproj.io/applications":
		return ns == "argocd" && (read || verb == "patch")
	}
	return false
}

// checkHousekeeperSpokeOpsRBAC verifies the Spoke identity behind the `aitown-hk-ops spoke-*` actions: a single
// ServiceAccount with per-namespace Roles limited to the grant table above.
func checkHousekeeperSpokeOpsRBAC(r repo) []string {
	docs, err := r.yamlDocs(housekeeperSpokeOpsRBACPath)
	if err != nil {
		return []string{housekeeperSpokeOpsRBACPath + " missing or unparseable"}
	}
	var problems []string
	bad := func(format string, args ...any) {
		problems = append(problems, "housekeeper-ops RBAC: "+fmt.Sprintf(format, args...))
	}
	serviceAccount := false
	for _, doc := range docs {
		kind, meta := str(doc["kind"]), asMap(doc["metadata"])
		name, ns := str(meta["name"]), str(meta["namespace"])
		switch kind {
		case "ServiceAccount":
			if name != "housekeeper-ops" || ns != "monitoring" || doc["automountServiceAccountToken"] != false {
				bad("only monitoring/housekeeper-ops with automountServiceAccountToken: false is allowed")
				continue
			}
			serviceAccount = true
		case "Role":
			if !slices.Contains(spokeOpsNamespaces, ns) {
				bad("Role in namespace %q is not allowed", ns)
			}
			for _, raw := range asList(doc["rules"]) {
				rule := asMap(raw)
				groups, resources, verbs := asListStrings(rule["apiGroups"]), asListStrings(rule["resources"]), asListStrings(rule["verbs"])
				if len(groups) == 0 || len(resources) == 0 || len(verbs) == 0 || rule["nonResourceURLs"] != nil {
					bad("rule in %s must list apiGroups, resources and verbs", ns)
				}
				for _, res := range resources {
					if slices.Contains(spokeOpsForbiddenTargets, res) {
						bad("forbidden resource %q in %s", res, ns)
						continue
					}
					for _, g := range groups {
						for _, v := range verbs {
							if !spokeOpsVerbAllowed(ns, g, res, v) {
								bad("verb %q on %s/%s is not allowed in %s", v, g, res, ns)
							}
						}
					}
				}
			}
		case "RoleBinding":
			if !slices.Contains(spokeOpsNamespaces, ns) {
				bad("RoleBinding in namespace %q is not allowed", ns)
			}
			ref := asMap(doc["roleRef"])
			if str(ref["kind"]) != "Role" || str(ref["name"]) != "housekeeper-ops" {
				bad("RoleBinding in %s must reference Role/housekeeper-ops", ns)
			}
			subjects := asList(doc["subjects"])
			if len(subjects) != 1 {
				bad("RoleBinding in %s must have exactly one subject", ns)
			}
			for _, raw := range subjects {
				s := asMap(raw)
				if str(s["kind"]) != "ServiceAccount" || str(s["name"]) != "housekeeper-ops" || str(s["namespace"]) != "monitoring" {
					bad("RoleBinding in %s must bind only ServiceAccount monitoring/housekeeper-ops", ns)
				}
			}
		default:
			bad("kind %q is not allowed", kind)
		}
	}
	if !serviceAccount {
		bad("ServiceAccount monitoring/housekeeper-ops is missing")
	}
	return problems
}

// checkHubHousekeeperIsolation enforces the security boundaries of the Hub-hosted lean Housekeeper (ADR-0013):
// pinned omp/gh binaries, unprivileged nologin aitown-hk user (zero sudo/docker groups), hardened systemd bot unit
// with LoadCredential, root:aitown-hk 0660 read-only inspector socket, zero mutating Docker verbs in aitown-hk-inspect,
// and scrubbed child environment in cmd/aitown/housekeeper_ops.go.
var hkTierBEscalationRE = regexp.MustCompile(`(acl\.hujson|routes\.yaml)\)\s*add_unique HUB_CONFIG_SERVICES`)

func checkHubHousekeeperIsolation(r repo) []string {
	var problems []string

	// 1. Pinned omp, gh, herdr and herdr-core artifacts.
	artDoc, err := r.yamlDoc("security/artifacts.lock.yaml")
	if err != nil {
		problems = append(problems, "security/artifacts.lock.yaml unreadable")
	} else {
		seen := map[string]bool{}
		for _, it := range asList(artDoc["artifacts"]) {
			a := asMap(it)
			name := str(a["name"])
			if !slices.Contains(housekeeperArtifacts, name) {
				continue
			}
			if strings.HasPrefix(str(a["url"]), "https://") && sha256HexRE.MatchString(str(a["sha256"])) {
				seen[name] = true
			} else {
				problems = append(problems, "artifact "+name+" must use https:// and 64-hex sha256")
			}
		}
		for _, req := range housekeeperArtifacts {
			if !seen[req] {
				problems = append(problems, "security/artifacts.lock.yaml missing pinned artifact "+req)
			}
		}
	}

	// 2. Ansible aitown-hk account boundaries.
	hkRaw, err := r.read("ansible/roles/hub_ops/tasks/housekeeper.yml")
	if err != nil {
		problems = append(problems, "ansible/roles/hub_ops/tasks/housekeeper.yml missing")
	} else {
		var tasks []map[string]any
		if uerr := yaml.Unmarshal([]byte(hkRaw), &tasks); uerr != nil || len(tasks) == 0 {
			problems = append(problems, "housekeeper.yml invalid YAML task list")
		} else {
			// Re-marshalled so comments do not count.
			if rendered, merr := yaml.Marshal(tasks); merr != nil || strings.Contains(string(rendered), "tmux") {
				problems = append(problems, "housekeeper.yml must not install or use tmux")
			}
			foundUser := false
			foundSudoersAbsent := false
			for _, t := range tasks {
				if u := asMap(t["ansible.builtin.user"]); u != nil && str(u["name"]) == "aitown-hk" {
					foundUser = true
					if str(u["shell"]) != "/usr/sbin/nologin" {
						problems = append(problems, "aitown-hk must use /usr/sbin/nologin shell")
					}
					for _, g := range asListStrings(u["groups"]) {
						if g == "docker" || g == "sudo" || g == "ops" || g == "root" {
							problems = append(problems, "aitown-hk must not join privileged group "+g)
						}
					}
				}
				if f := asMap(t["ansible.builtin.file"]); f != nil && str(f["path"]) == "/etc/sudoers.d/aitown-hk" && str(f["state"]) == "absent" {
					foundSudoersAbsent = true
				}
			}
			if !foundUser {
				problems = append(problems, "housekeeper.yml missing aitown-hk user task")
			}
			if !foundSudoersAbsent {
				problems = append(problems, "housekeeper.yml must ensure /etc/sudoers.d/aitown-hk is absent")
			}
		}
	}

	// 3. Systemd bot unit hardening + LoadCredential.
	svcRaw, err := r.read("ansible/roles/hub_ops/templates/aitown-housekeeper-bot.service.j2")
	if err != nil {
		problems = append(problems, "aitown-housekeeper-bot.service.j2 missing")
	} else {
		for _, want := range []string{
			"User=aitown-hk",
			"NoNewPrivileges=yes",
			"CapabilityBoundingSet=",
			"ProtectSystem=strict",
			"ProtectHome=yes",
			"PrivateDevices=yes",
			"PrivateTmp=yes",
			"ProtectProc=invisible",
			"RestrictSUIDSGID=yes",
			"RestrictNamespaces=yes",
			"LoadCredential=housekeeper.env:/opt/aitown/hub/housekeeper/.env",
			"MemoryMax=",
		} {
			if !strings.Contains(svcRaw, want) {
				problems = append(problems, "aitown-housekeeper-bot.service.j2 missing "+want)
			}
		}
		// Every aitown-hk process (omp included) can read the unit's credentials, so no approval key may live there.
		if strings.Contains(svcRaw, "apply-approval") || strings.Contains(svcRaw, "approver.env") {
			problems = append(problems, "aitown-housekeeper-bot.service.j2 must not load an approval key or approver.env")
		}
	}

	// 4. Socket-activated inspector permissions.
	sockRaw, err := r.read("ansible/roles/hub_ops/templates/aitown-hk-inspect.socket.j2")
	if err != nil {
		problems = append(problems, "aitown-hk-inspect.socket.j2 missing")
	} else {
		for _, want := range []string{"SocketMode=0660", "SocketUser=root", "SocketGroup=aitown-hk"} {
			if !strings.Contains(sockRaw, want) {
				problems = append(problems, "aitown-hk-inspect.socket.j2 missing "+want)
			}
		}
	}

	// 5. Read-only inspector must never run mutating Docker verbs.
	inspRaw, err := r.read("ansible/roles/hub_ops/files/aitown-hk-inspect")
	if err != nil {
		problems = append(problems, "aitown-hk-inspect missing")
	} else {
		mutatingRE := regexp.MustCompile(`\bdocker\s+(exec|run|rm|stop|start|restart|compose|kill|cp)\b`)
		for _, line := range strings.Split(inspRaw, "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "#") {
				continue
			}
			if m := mutatingRE.FindString(trimmed); m != "" {
				problems = append(problems, "aitown-hk-inspect contains forbidden mutating command: "+m)
			}
		}
	}

	// 6. Fixed-action post-merge applier socket and script boundaries.
	applySockRaw, err := r.read("ansible/roles/hub_ops/templates/aitown-hk-apply.socket.j2")
	if err != nil {
		problems = append(problems, "aitown-hk-apply.socket.j2 missing")
	} else {
		for _, want := range []string{"SocketMode=0660", "SocketUser=root", "SocketGroup=aitown-hk"} {
			if !strings.Contains(applySockRaw, want) {
				problems = append(problems, "aitown-hk-apply.socket.j2 missing "+want)
			}
		}
	}
	applyRaw, err := r.read("ansible/roles/hub_ops/files/aitown-hk-apply")
	if err != nil {
		problems = append(problems, "aitown-hk-apply missing")
	} else {
		var code strings.Builder // comments do not count
		for _, line := range strings.Split(applyRaw, "\n") {
			if t := strings.TrimSpace(line); !strings.HasPrefix(t, "#") {
				code.WriteString(t + "\n")
			}
		}
		for _, want := range []string{
			`DEPLOY_REPO="/var/lib/aitown/deploy-repo"`,
			`merge-base --is-ancestor`,
			`plan|apply)`,
			`BLOCKED_FILES`,
			// Tier D: operator only (no socket, sudo), refused otherwise, and audited before any mutation.
			`[[ "$VIA_STDIO" == "false" && -n "${SUDO_USER:-}" && "${SUDO_USER}" != "$HK_USER" ]]`,
			`VIA_STDIO="true"`,
			`&& ! tier_d_allowed; then`,
			`preflight_audit "$TARGET_REV"`,
			`aitown security audit --static --json`,
			// Tier E keeps the Headscale ACL and the credential gateway routes fail closed.
			`hub/headscale/acl.hujson|hub/credential-gateway/routes.yaml|`,
			// Phone approval: root's own bot with a distinct root-only token, explicit users, constant-time nonce.
			`apply-with-approval)`,
			`approver.env}"`,
			`APPROVER_TELEGRAM_BOT_TOKEN`,
			`if token == env_file(hk_env).get("TELEGRAM_BOT_TOKEN"):`,
			`cfg.get("APPROVER_TELEGRAM_ALLOWED_USERS", "")`,
			`if sender not in allowed or where != chat`,
			`hmac.compare_digest(`,
			`[[ "$APPROVER_APPROVED" == "true" ]] || return 0`,
		} {
			if !strings.Contains(code.String(), want) {
				problems = append(problems, "aitown-hk-apply missing "+want)
			}
		}
		if hkTierBEscalationRE.MatchString(code.String()) {
			problems = append(problems, "aitown-hk-apply must not allow the Headscale ACL or gateway routes in Tier B")
		}
		if strings.Contains(applyRaw, `archive --format=tar "$TARGET_REV"`) && strings.Contains(applyRaw, `-C "$HK_REPO" archive`) {
			problems = append(problems, "aitown-hk-apply must never archive from aitown-housekeeper repo")
		}
		if !strings.Contains(applyRaw, `-C "$DEPLOY_REPO" archive --format=tar "$TARGET_REV"`) {
			problems = append(problems, "aitown-hk-apply must archive exclusively from /var/lib/aitown/deploy-repo")
		}
	}

	// 7. Fixed-action Factory operations socket and script boundaries, and a tmux-free launcher.
	problems = append(problems, checkHousekeeperOps(r)...)
	problems = append(problems, checkHousekeeperSpokeOpsRBAC(r)...)

	// 8. CLI child env scrubbing (never expose secrets to omp; the fixed-action socket paths are permitted).
	cliRaw, err := r.read("cmd/aitown/housekeeper_ops.go")
	if err != nil {
		problems = append(problems, "cmd/aitown/housekeeper_ops.go missing")
	} else {
		if !strings.Contains(cliRaw, "func buildOMPChildEnv(") {
			problems = append(problems, "cmd/aitown/housekeeper_ops.go missing buildOMPChildEnv")
		} else if start := strings.Index(cliRaw, "func buildOMPChildEnv("); start >= 0 {
			body := cliRaw[start:]
			if end := strings.Index(body, "\n}\n"); end >= 0 {
				body = body[:end]
			}
			for _, secret := range []string{"TELEGRAM_BOT_TOKEN", "CREDENTIALS_DIRECTORY", "SOPS_AGE_KEY_FILE", "EnvBotToken"} {
				if strings.Contains(body, secret) {
					problems = append(problems, "buildOMPChildEnv must not forward "+secret+" to omp")
				}
			}
		}
		if strings.Contains(cliRaw, "os.Environ()") {
			problems = append(problems, "cmd/aitown/housekeeper_ops.go must not inherit os.Environ() into omp child processes")
		}
	}

	return problems
}
