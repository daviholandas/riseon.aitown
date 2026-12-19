package security

import (
	"fmt"
	"go/ast"
	"go/token"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Static checks of the Factory Housekeeper (ADR-0013 §7). The housekeeper is an opt-in Hub feature (compose profile
// `housekeeper`), so its services are validated statically whether or not the profile is enabled: a missing file or
// service is a failure, never a silent pass. The audit is evidence, not the control; every property below is also
// enforced by the broker policy, the defect API, the network topology and branch protection.

const (
	hkPrefix      = "housekeeper-"
	hkNet         = "housekeeper-net"
	hkOpsNet      = "housekeeper-ops-net"
	hkProfile     = "housekeeper"
	hkBrokerSock  = "housekeeper-broker-sock"
	hkAPI         = "housekeeper-api"
	hkPoller      = "housekeeper-poller"
	hkGateway     = "housekeeper-gateway"
	hkEgress      = "housekeeper-egress-proxy"
	hkScheduler   = "housekeeper-scheduler"
	hkRunnerImage = "housekeeper-runner-image"
)

// hkServices are the compose services of the feature; every one must exist and sit in the opt-in profile.
var hkServices = []string{hkRunnerImage, hkAPI, hkPoller, hkGateway, hkEgress, hkScheduler}

// hkEnvFileOwner maps every housekeeper env file to the only service that may load it.
var hkEnvFileOwner = map[string]string{
	"housekeeper/api.env":           hkAPI,
	"housekeeper/poller.env":        hkPoller,
	"housekeeper/agent.env":         hkScheduler,
	"housekeeper/gateway.env":       hkGateway,
	"hermes/housekeeper-writer.env": "hermes",
}

// hkCredentialNameRE matches names that carry a credential. Housekeeper services receive credentials through their
// own env_file only, never through compose `environment:` or an image ENV.
var hkCredentialNameRE = regexp.MustCompile(`(?i)(_API_KEY|_TOKEN$|_TOKEN_SHA256$|SECRET|PASSWORD|PASSKEY|PRIVATE_KEY|TELEGRAM|SESSION|SOPS|AGE_KEY)`)

// hkForbiddenEnvAllowlistRE matches names the broker must never accept from the scheduler for a run: LLM keys,
// Telegram, SOPS/age, dashboard sessions and administrative or merge-capable credentials.
var hkForbiddenEnvAllowlistRE = regexp.MustCompile(`(?i)(API_KEY|TELEGRAM|ANTHROPIC|OPENAI|GEMINI|GOOGLE|WOODPECKER|SOPS|AGE_?KEY|SESSION|DASHBOARD|PRIVATE|SECRET|PASSWORD|ADMIN|APP_TOKEN|LEAD)`)

// hkAllowedEnvTokens are the only credential-shaped names the runner may receive from the scheduler.
var hkAllowedEnvTokens = map[string]bool{"HOUSEKEEPER_AGENT_TOKEN": true, "HOUSEKEEPER_FORGE_TOKEN": true}

// hkExpectedRunEnv is the exact set of names the broker may accept for a run: the non-LLM runner inputs, the two
// model names and the two gateway base URLs. A provider key is never a runner input; adding a name here is a
// reviewed change of this audit.
var hkExpectedRunEnv = []string{
	"HOUSEKEEPER_API_URL", "HOUSEKEEPER_AGENT_TOKEN", "HOUSEKEEPER_FORGE_TOKEN", "HOUSEKEEPER_FORGE_REPO",
	"HOUSEKEEPER_MODEL", "HOUSEKEEPER_FALLBACK_MODEL", "HOUSEKEEPER_MINIMAX_BASE_URL", "HOUSEKEEPER_ZAI_BASE_URL",
}

// hkGatewayRoutes is the exact housekeeper gateway route table: the only two LLM providers, each with its own
// dedicated key variable, fixed public https upstream host and runner-facing base URL. Neither host may ever appear
// in the runner's egress allowlist (the runner reaches the providers only through the gateway).
var hkGatewayRoutes = map[string]struct{ credentialEnv, host string }{
	"minimax": {"HOUSEKEEPER_MINIMAX_API_KEY", "api.minimax.io"},
	"zai":     {"HOUSEKEEPER_ZAI_API_KEY", "api.z.ai"},
}

// hkGatewayKeys are the only keys of the hub-housekeeper-gateway secret profile.
var hkGatewayKeys = []string{"HOUSEKEEPER_MINIMAX_API_KEY", "HOUSEKEEPER_ZAI_API_KEY"}

// hkEgressExpected is the exact superset of hosts the runner's egress proxy may reach: the forge over HTTPS, the Go
// module proxy with its checksum database, and the Python index. Adding a host is a reviewed change to this audit.
var hkEgressExpected = map[string]bool{
	"github.com":                    true,
	"api.github.com":                true,
	"codeload.github.com":           true,
	"objects.githubusercontent.com": true,
	"proxy.golang.org":              true,
	"sum.golang.org":                true,
	"storage.googleapis.com":        true,
	"pypi.org":                      true,
	"files.pythonhosted.org":        true,
}

// hkForbiddenVolumeSources are volumes no housekeeper service may mount (substring match on the source), plus the
// exact product socket volume.
var hkForbiddenVolumeSources = []string{"docker.sock", "containerd.sock", "hermes-home", "hermes-workspaces", "sandbox-toolchains", "keys.txt", "age.key"}

// hkPayloadForbiddenKeys are Docker create keys the broker's housekeeper payload must never set: any of them would
// add a mount, a published port, a device, a capability or a namespace to the one-shot runner.
var hkPayloadForbiddenKeys = []string{
	"Binds", "Mounts", "Volumes", "VolumesFrom", "PortBindings", "PublishAllPorts", "ExposedPorts", "Devices", "CapAdd",
	"PidMode", "IpcMode", "UtsMode", "UsernsMode", "CgroupnsMode", "Cmd", "Entrypoint", "Links", "Sysctls", "DeviceCgroupRules",
}

var (
	hkNonRootUserRE = regexp.MustCompile(`^[1-9][0-9]*(:[0-9]+)?$`)
	// hkLimitFieldRE matches field names or JSON tags that would let a caller (or the defect, which the agent writes)
	// widen a run: only policy may set limits, image, network, mounts and runtime.
	hkLimitFieldRE = regexp.MustCompile(`(?i)(limit|ttl|timeout|max_?time|max_?cost|budget|cost|memory|cpu|pids|image|network|mount|runtime|priority|concurren|wall|quota|deadline)`)
	hkEnvNameRE    = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)=`)
	hkDockerUserRE = regexp.MustCompile(`(?i)^\s*USER\s+(\S+)`)
)

// ---- compose helpers ----

func composeSvc(services m, name string) m { return asMap(services[name]) }

// svcNetworks returns the sorted network keys of a service (list or map form).
func svcNetworks(s m) []string {
	var out []string
	if mm := asMap(s["networks"]); mm != nil {
		for k := range mm {
			out = append(out, k)
		}
	} else {
		out = stringList(s["networks"])
	}
	sort.Strings(out)
	return out
}

// svcEnvFiles returns the env_file paths of a service (string, list of strings or list of {path}).
func svcEnvFiles(s m) []string {
	var out []string
	if p, ok := s["env_file"].(string); ok {
		return []string{p}
	}
	for _, it := range asList(s["env_file"]) {
		if mm := asMap(it); mm != nil {
			out = append(out, str(mm["path"]))
		} else {
			out = append(out, str(it))
		}
	}
	return out
}

// svcVolumeSources returns the source of every volume of a service (short and long syntax).
func svcVolumeSources(s m) []string {
	var out []string
	for _, it := range asList(s["volumes"]) {
		if mm := asMap(it); mm != nil {
			out = append(out, str(mm["source"]))
			continue
		}
		src, _, _ := strings.Cut(str(it), ":")
		out = append(out, strings.TrimSpace(src))
	}
	return out
}

func hasCapDropAll(s m) bool {
	for _, c := range asListStrings(s["cap_drop"]) {
		if strings.EqualFold(c, "ALL") {
			return true
		}
	}
	return false
}

func hasNoNewPrivileges(s m) bool {
	for _, o := range asListStrings(s["security_opt"]) {
		if strings.EqualFold(strings.TrimSpace(o), "no-new-privileges:true") {
			return true
		}
	}
	return false
}

// dockerAccess reports every way a service can reach the Docker API.
func dockerAccess(s m) bool {
	return containsAny(volumeStrings(s["volumes"]), "docker.sock", "containerd.sock") || hasRootBind(s["volumes"]) ||
		s["privileged"] == true || envMap(s["environment"])["DOCKER_HOST"] != ""
}

// normEnvPath turns `./housekeeper/api.env` or `housekeeper/api.env` into `housekeeper/api.env`.
func normEnvPath(p string) string {
	return strings.TrimPrefix(filepath.ToSlash(filepath.Clean(p)), "./")
}

func sortedKeys[V any](mm map[string]V) []string {
	out := make([]string, 0, len(mm))
	for k := range mm {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func composeMembers(services m, network string) []string {
	var out []string
	for name, raw := range services {
		for _, n := range svcNetworks(asMap(raw)) {
			if n == network {
				out = append(out, name)
			}
		}
	}
	sort.Strings(out)
	return out
}

func sameSet(got, want []string) bool {
	g, w := append([]string(nil), got...), append([]string(nil), want...)
	sort.Strings(g)
	sort.Strings(w)
	return strings.Join(g, ",") == strings.Join(w, ",")
}

// ---- Go AST helpers ----

func findFunc(f *ast.File, name string) *ast.FuncDecl {
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == name {
			return fd
		}
	}
	return nil
}

func litString(e ast.Expr) (string, bool) {
	bl, ok := e.(*ast.BasicLit)
	if !ok || bl.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(bl.Value)
	return s, err == nil
}

func isLitString(want string) func(ast.Expr) bool {
	return func(e ast.Expr) bool { s, ok := litString(e); return ok && s == want }
}

// keyValueIn reports a composite-literal field `key: value` (identifier key) inside n whose value satisfies match.
func keyValueIn(n ast.Node, key string, match func(ast.Expr) bool) bool {
	found := false
	ast.Inspect(n, func(x ast.Node) bool {
		if kv, ok := x.(*ast.KeyValueExpr); ok {
			if id, ok := kv.Key.(*ast.Ident); ok && id.Name == key && match(kv.Value) {
				found = true
			}
		}
		return !found
	})
	return found
}

// stringKeyValues collects `"key": value` entries of every composite literal inside n.
func stringKeyValues(n ast.Node) map[string][]ast.Expr {
	out := map[string][]ast.Expr{}
	ast.Inspect(n, func(x ast.Node) bool {
		if kv, ok := x.(*ast.KeyValueExpr); ok {
			if k, ok := litString(kv.Key); ok {
				out[k] = append(out[k], kv.Value)
			}
		}
		return true
	})
	return out
}

// packageVarMapKeys returns the string keys of the package-level `var name = map[...]...{...}`.
func packageVarMapKeys(f *ast.File, name string) ([]string, bool) {
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		for _, sp := range gd.Specs {
			vs, ok := sp.(*ast.ValueSpec)
			if !ok || len(vs.Names) != 1 || vs.Names[0].Name != name || len(vs.Values) != 1 {
				continue
			}
			cl, ok := vs.Values[0].(*ast.CompositeLit)
			if !ok {
				return nil, false
			}
			var keys []string
			for _, el := range cl.Elts {
				kv, ok := el.(*ast.KeyValueExpr)
				if !ok {
					return nil, false
				}
				k, ok := litString(kv.Key)
				if !ok {
					return nil, false
				}
				keys = append(keys, k)
			}
			return keys, true
		}
	}
	return nil, false
}

// structFields returns `Field -> json tag` of the named struct type.
func structFields(f *ast.File, typeName string) (map[string]string, bool) {
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.TYPE {
			continue
		}
		for _, sp := range gd.Specs {
			ts, ok := sp.(*ast.TypeSpec)
			if !ok || ts.Name.Name != typeName {
				continue
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok {
				return nil, false
			}
			out := map[string]string{}
			for _, fld := range st.Fields.List {
				tag := ""
				if fld.Tag != nil {
					if t, err := strconv.Unquote(fld.Tag.Value); err == nil {
						tag = t
					}
				}
				if len(fld.Names) == 0 {
					out["(embedded)"] = tag
				}
				for _, nm := range fld.Names {
					out[nm.Name] = tag
				}
			}
			return out, true
		}
	}
	return nil, false
}

func selectorChain(e ast.Expr) []string {
	var chain []string
	for {
		switch t := e.(type) {
		case *ast.SelectorExpr:
			chain = append([]string{t.Sel.Name}, chain...)
			e = t.X
		case *ast.Ident:
			return append([]string{t.Name}, chain...)
		default:
			return nil
		}
	}
}

func isSelector(want ...string) func(ast.Expr) bool {
	return func(e ast.Expr) bool {
		c := selectorChain(e)
		return len(c) == len(want) && strings.Join(c, ".") == strings.Join(want, ".")
	}
}

func stringElts(e ast.Expr) ([]string, bool) {
	cl, ok := e.(*ast.CompositeLit)
	if !ok {
		return nil, false
	}
	var out []string
	for _, el := range cl.Elts {
		s, ok := litString(el)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

// callsSelector reports a call `<x>.<name>(...)` anywhere inside n, optionally restricted to receiver identifier recv.
func callsSelector(n ast.Node, recv, name string) bool {
	found := false
	ast.Inspect(n, func(x ast.Node) bool {
		if call, ok := x.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == name {
				if id, ok := sel.X.(*ast.Ident); recv == "" || (ok && id.Name == recv) {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

func parseRepoGo(r repo, rel string, problems *[]string) *ast.File {
	raw, err := r.read(rel)
	if err != nil {
		*problems = append(*problems, rel+" missing")
		return nil
	}
	f := parseGoFile(raw)
	if f == nil {
		*problems = append(*problems, rel+" does not parse")
	}
	return f
}

// ---- Dockerfile helpers ----

type dockerfile struct {
	lines []string // instructions with continuations joined
}

func loadDockerfile(r repo, rel string) (dockerfile, bool) {
	raw, err := r.read(rel)
	if err != nil {
		return dockerfile{}, false
	}
	var out []string
	var cur strings.Builder
	for _, line := range strings.Split(raw, "\n") {
		t := strings.TrimSpace(line)
		if cur.Len() == 0 && (t == "" || strings.HasPrefix(t, "#")) {
			continue
		}
		if strings.HasSuffix(t, "\\") {
			cur.WriteString(strings.TrimSuffix(t, "\\") + " ")
			continue
		}
		cur.WriteString(t)
		out = append(out, cur.String())
		cur.Reset()
	}
	return dockerfile{lines: out}, true
}

// problems checks base images pinned by digest, a numeric non-root final USER and no credential-shaped ENV/ARG.
func (d dockerfile) problems(rel string) []string {
	var problems []string
	stages := map[string]bool{}
	user := ""
	for _, l := range d.lines {
		if mt := dockerFromRE.FindStringSubmatch(l); mt != nil {
			ref := mt[1]
			if !stages[ref] && !imageWithDigestRE.MatchString(ref) {
				problems = append(problems, rel+": FROM "+ref+" is not pinned by @sha256 digest")
			}
			if mt[2] != "" {
				stages[mt[2]] = true
			}
			user = "" // USER is per stage: the final stage must set its own
			continue
		}
		if mt := hkDockerUserRE.FindStringSubmatch(l); mt != nil {
			user = mt[1]
		}
		u := strings.ToUpper(l)
		if strings.HasPrefix(u, "ENV ") || strings.HasPrefix(u, "ARG ") {
			for _, mt := range hkEnvNameRE.FindAllStringSubmatch(l, -1) {
				if hkCredentialNameRE.MatchString(mt[1]) {
					problems = append(problems, rel+": "+mt[1]+" is credential-shaped; credentials are never baked into the image")
				}
			}
		}
	}
	if !hkNonRootUserRE.MatchString(user) {
		problems = append(problems, rel+": final USER must be a numeric non-root uid, got "+strconv.Quote(user))
	}
	return problems
}

// ---- 1. broker housekeeper profile ----

func checkHousekeeperBrokerProfile(r repo) []string {
	var problems []string
	hs := parseRepoGo(r, "internal/sandboxbroker/housekeeper.go", &problems)
	ds := parseRepoGo(r, "internal/sandboxbroker/housekeeper_docker.go", &problems)
	if hs == nil || ds == nil {
		return problems
	}

	if def := findFunc(hs, "DefaultHousekeeperPolicy"); def == nil {
		problems = append(problems, "DefaultHousekeeperPolicy missing")
	} else {
		if !keyValueIn(def, "Runtime", isLitString("runsc")) {
			problems = append(problems, "default housekeeper policy runtime is not \"runsc\"")
		}
		if !keyValueIn(def, "Network", isLitString("aitown-housekeeper-net")) {
			problems = append(problems, "default housekeeper policy network is not aitown-housekeeper-net")
		}
	}
	if vr := findFunc(hs, "ValidateRun"); vr == nil {
		problems = append(problems, "HousekeeperPolicy.ValidateRun missing")
	} else {
		refuses := false
		ast.Inspect(vr, func(x ast.Node) bool {
			if be, ok := x.(*ast.BinaryExpr); ok && be.Op == token.NEQ && (isLitString("runsc")(be.X) || isLitString("runsc")(be.Y)) {
				refuses = true
			}
			return !refuses
		})
		if !refuses {
			problems = append(problems, "ValidateRun does not refuse a runtime other than runsc")
		}
		if !keyValueIn(vr, "Runtime", isLitString("runsc")) {
			problems = append(problems, "ValidateRun does not pin the container runtime to runsc")
		}
	}

	keys, ok := packageVarMapKeys(hs, "housekeeperEnvAllowlist")
	if !ok || len(keys) == 0 {
		problems = append(problems, "housekeeperEnvAllowlist missing or not a literal map")
	}
	if ok && len(keys) > 0 && !sameSet(keys, hkExpectedRunEnv) {
		problems = append(problems, fmt.Sprintf("housekeeperEnvAllowlist must be exactly %v (no provider key, no other name), got %v", hkExpectedRunEnv, keys))
	}
	for _, k := range keys {
		switch {
		case !strings.HasPrefix(k, "HOUSEKEEPER_"):
			problems = append(problems, "env allowlist name "+k+" is outside the HOUSEKEEPER_ namespace")
		case hkForbiddenEnvAllowlistRE.MatchString(k):
			problems = append(problems, "env allowlist admits credential-shaped name "+k+" (LLM key, Telegram, age or session secret)")
		case strings.HasSuffix(k, "_TOKEN") && !hkAllowedEnvTokens[k]:
			problems = append(problems, "env allowlist admits token "+k+"; only the agent and forge tokens may reach the runner")
		}
	}
	if be := findFunc(hs, "buildEnv"); be == nil || !callsSelector(be, "secretEnvRegexp", "MatchString") {
		problems = append(problems, "buildEnv does not apply the shared credential-name refusal (secretEnvRegexp)")
	}
	if !callsSelector(hs, "", "DisallowUnknownFields") {
		problems = append(problems, "run request decoder does not reject unknown fields")
	}

	pl := findFunc(ds, "housekeeperPayload")
	if pl == nil {
		return append(problems, "housekeeperPayload missing")
	}
	kv := stringKeyValues(pl)
	one := func(key string, match func(ast.Expr) bool, msg string) {
		vals := kv[key]
		if len(vals) != 1 || !match(vals[0]) {
			problems = append(problems, "container payload: "+msg)
		}
	}
	one("Runtime", isSelector("spec", "Runtime"), "Runtime must come from the policy-resolved spec (runsc)")
	one("NetworkMode", isSelector("spec", "Network"), "NetworkMode must come from the policy-resolved spec")
	one("Image", isSelector("spec", "Image"), "Image must come from the policy-resolved spec")
	one("ReadonlyRootfs", func(e ast.Expr) bool { return isIdentNamed(e, "true") }, "ReadonlyRootfs must be true")
	one("Privileged", func(e ast.Expr) bool { return isIdentNamed(e, "false") }, "Privileged must be false")
	one("CapDrop", func(e ast.Expr) bool { v, ok := stringElts(e); return ok && len(v) == 1 && v[0] == "ALL" }, "CapDrop must be exactly [ALL]")
	one("SecurityOpt", func(e ast.Expr) bool {
		v, ok := stringElts(e)
		return ok && containsAny(v, "no-new-privileges:true")
	}, "SecurityOpt must set no-new-privileges:true")
	one("User", func(e ast.Expr) bool { s, ok := litString(e); return ok && hkNonRootUserRE.MatchString(s) }, "User must be a numeric non-root uid")
	for _, k := range hkPayloadForbiddenKeys {
		if len(kv[k]) > 0 {
			problems = append(problems, "container payload sets forbidden key "+k+" (mount, port, device, capability, namespace or command)")
		}
	}
	for _, f := range []*ast.File{hs, ds} {
		ast.Inspect(f, func(x ast.Node) bool {
			if s, ok := litString2(x); ok && (strings.Contains(s, "docker.sock") || strings.Contains(s, "hermes-home")) {
				problems = append(problems, "housekeeper broker source references "+strconv.Quote(s))
			}
			return true
		})
	}
	return problems
}

func isIdentNamed(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}

func litString2(n ast.Node) (string, bool) {
	e, ok := n.(ast.Expr)
	if !ok {
		return "", false
	}
	return litString(e)
}

// ---- 2. runner image ----

// checkHousekeeperRunnerImage verifies the runner and hub images follow the self-built image convention: consumed
// by a mandatory env digest (never a tag), the broker runs exactly the image the puller service fetches, the
// Dockerfiles pin their bases and drop root, `omp` matches artifacts.lock.yaml, both images are in the Hub image
// workflow matrix, and neither is a third-party entry of images.lock.yaml.
func checkHousekeeperRunnerImage(r repo, services m, lock imagesLock) []string {
	var problems []string
	envFile, _ := r.read("hub/.env.example")
	wantVars := map[string]bool{}
	check := func(where, img, name, variable string, gated bool) (string, string) {
		n, v, ok := hkImageRef(strings.TrimSpace(img), gated)
		if !ok || n != name || (v != "" && v != variable) {
			problems = append(problems, where+" must use <prefix>/aitown-"+name+" pinned by the digest variable "+variable+" (or a literal @sha256), got "+strconv.Quote(img))
			return "", ""
		}
		if v != "" {
			wantVars[v] = true
		}
		return n, v
	}
	runner := composeSvc(services, hkRunnerImage)
	rn, rv := check("service "+hkRunnerImage, str(runner["image"]), "housekeeper", "AITOWN_HOUSEKEEPER_DIGEST", len(asList(runner["profiles"])) > 0)
	brokerImg := envMap(composeSvc(services, "sandbox-broker")["environment"])["BROKER_HOUSEKEEPER_IMAGE"]
	bn, bv := check("sandbox-broker BROKER_HOUSEKEEPER_IMAGE", brokerImg, "housekeeper", "AITOWN_HOUSEKEEPER_DIGEST", true)
	if rn != bn || rv != bv {
		problems = append(problems, "sandbox-broker BROKER_HOUSEKEEPER_IMAGE must be the exact image the "+hkRunnerImage+" service pulls")
	}
	for _, name := range []string{hkAPI, hkPoller} {
		s := composeSvc(services, name)
		check("service "+name, str(s["image"]), "housekeeper-hub", "AITOWN_HOUSEKEEPER_HUB_DIGEST", len(asList(s["profiles"])) > 0)
	}
	for variable := range wantVars {
		if !regexp.MustCompile(`(?m)^` + variable + `=sha256:[0-9a-f]{64}\s*$`).MatchString(envFile) {
			problems = append(problems, "hub/.env.example lacks "+variable+"=sha256:<64 hex>")
		}
	}

	for _, rel := range []string{"hub/images/housekeeper/Dockerfile", "hub/images/housekeeper-hub/Dockerfile"} {
		d, ok := loadDockerfile(r, rel)
		if !ok {
			problems = append(problems, rel+" missing")
			continue
		}
		problems = append(problems, d.problems(rel)...)
	}
	// omp is baked into the runner: its pin must be the one in artifacts.lock.yaml.
	artDoc, _ := r.yamlDoc("security/artifacts.lock.yaml")
	ompSHA := ""
	for _, it := range asList(artDoc["artifacts"]) {
		if a := asMap(it); str(a["name"]) == "omp" {
			ompSHA = str(a["sha256"])
		}
	}
	if d, ok := loadDockerfile(r, "hub/images/housekeeper/Dockerfile"); ok {
		arg := ""
		for _, l := range d.lines {
			if mt := dockerArgRE.FindStringSubmatch(l); mt != nil && mt[1] == "OMP_SHA256" {
				arg = mt[2]
			}
		}
		if ompSHA == "" || !sha256HexRE.MatchString(ompSHA) || arg != ompSHA {
			problems = append(problems, "the runner's ARG OMP_SHA256 must match the omp entry of security/artifacts.lock.yaml")
		}
	}

	wf, err := r.yamlDoc(".github/workflows/hub-images.yml")
	if err != nil {
		problems = append(problems, ".github/workflows/hub-images.yml missing or invalid")
	} else {
		matrices := 0
		for job, raw := range asMap(wf["jobs"]) {
			imgs := asListStrings(get(raw, "strategy", "matrix", "image"))
			if len(imgs) == 0 {
				continue
			}
			matrices++
			for _, want := range []string{"housekeeper", "housekeeper-hub"} {
				if !containsExact(imgs, want) {
					problems = append(problems, "hub-images workflow job "+job+" does not build "+want)
				}
			}
		}
		if matrices == 0 {
			problems = append(problems, "hub-images workflow has no image matrix")
		}
	}

	for _, e := range lock.Entries {
		if strings.Contains(e.Ref, "aitown-housekeeper") || strings.Contains(e.Ref, "/aitown/housekeeper") {
			problems = append(problems, "images.lock.yaml lists self-built "+e.Ref+"; self-built Hub images are pinned by the compose env digest, not by the third-party lock")
		}
	}
	sort.Strings(problems)
	return problems
}

// hkBrokerImageRE matches the broker's optional-profile form `${VAR:+<prefix>/aitown-<name>@${VAR}}`: unset leaves the
// image empty, which keeps the housekeeper profile disabled (fail closed).
var hkBrokerImageRE = regexp.MustCompile(`^\$\{([A-Z][A-Z0-9_]*):\+\$\{AITOWN_IMAGE_PREFIX:\?[^}]*\}/aitown-([a-z0-9]+(?:-[a-z0-9]+)*)@\$\{([A-Z][A-Z0-9_]*)\}\}$`)

// hkImageRef parses a self-built image reference into its name and digest variable ("" for a literal digest).
// The all-zero placeholder default is accepted only on profile-gated services (gated), like the compose digest check.
func hkImageRef(img string, gated bool) (name, variable string, ok bool) {
	if mt := selfBuiltEnvImageRE.FindStringSubmatch(img); mt != nil {
		return mt[2], mt[3], true
	}
	if mt := selfBuiltProfileImageRE.FindStringSubmatch(img); mt != nil && gated {
		return mt[2], mt[3], true
	}
	if mt := hkBrokerImageRE.FindStringSubmatch(img); mt != nil && mt[1] == mt[3] {
		return mt[2], mt[1], true
	}
	if n, _, d := splitImage(img); imageWithDigestRE.MatchString(img) && d != "" {
		if i := strings.LastIndex(n, "/aitown-"); i >= 0 {
			return n[i+len("/aitown-"):], "", true
		}
	}
	return "", "", false
}

func containsExact(items []string, want string) bool {
	for _, it := range items {
		if it == want {
			return true
		}
	}
	return false
}

// ---- 3. secret scope ----

func checkHousekeeperSecretScope(r repo, services m) []string {
	var problems []string
	profiles := []string{"api", "writer", "poller", "agent", "gateway"}
	for _, p := range profiles {
		name := "hub-housekeeper-" + p
		rel := "secrets/examples/" + name + ".example.yaml"
		doc, err := r.yamlDoc(rel)
		if err != nil {
			problems = append(problems, rel+" missing or invalid")
			continue
		}
		keys := sortedKeys(asMap(doc["stringData"]))
		for _, k := range keys {
			switch {
			case hkAgeOrSessionRE.MatchString(k):
				problems = append(problems, name+" carries age/SOPS/session/dashboard secret "+k)
			case strings.Contains(k, "TELEGRAM") && p != "poller":
				problems = append(problems, "Telegram secret "+k+" appears outside hub-housekeeper-poller (in "+name+")")
			case (strings.HasSuffix(k, "_API_KEY") || strings.Contains(k, "MINIMAX") || strings.Contains(k, "ZAI")) && p != "gateway":
				problems = append(problems, "LLM credential "+k+" appears outside hub-housekeeper-gateway (in "+name+")")
			case k == "HOUSEKEEPER_FORGE_TOKEN" && p != "agent":
				problems = append(problems, "forge push credential "+k+" appears outside hub-housekeeper-agent (in "+name+")")
			case k == "HOUSEKEEPER_AGENT_TOKEN" && p != "agent":
				problems = append(problems, "agent token appears outside hub-housekeeper-agent (in "+name+")")
			}
		}
		if p == "writer" && !sameSet(keys, []string{"HOUSEKEEPER_WRITER_TOKEN"}) {
			problems = append(problems, "hub-housekeeper-writer (the only secret Hermes holds) must contain exactly HOUSEKEEPER_WRITER_TOKEN")
		}
		if p == "gateway" && !sameSet(keys, hkGatewayKeys) {
			problems = append(problems, "hub-housekeeper-gateway must contain exactly the dedicated HOUSEKEEPER_MINIMAX_API_KEY and HOUSEKEEPER_ZAI_API_KEY")
		}
		if p == "agent" && !sameSet(keys, []string{"HOUSEKEEPER_AGENT_TOKEN", "HOUSEKEEPER_FORGE_TOKEN"}) {
			problems = append(problems, "hub-housekeeper-agent must contain exactly the agent token and the forge credential")
		}
	}

	loaded := map[string]map[string]bool{} // owner -> env files it loads
	for name, raw := range services {
		s := asMap(raw)
		for _, p := range svcEnvFiles(s) {
			np := normEnvPath(p)
			owner, known := hkEnvFileOwner[np]
			switch {
			case known && owner != name:
				problems = append(problems, "service "+name+" loads "+np+", which belongs to "+owner)
			case !known && strings.Contains(np, "housekeeper"):
				problems = append(problems, "service "+name+" loads unknown housekeeper env file "+np)
			case known:
				if loaded[name] == nil {
					loaded[name] = map[string]bool{}
				}
				loaded[name][np] = true
			}
		}
	}
	for file, owner := range hkEnvFileOwner {
		if !loaded[owner][file] {
			problems = append(problems, "service "+owner+" must load "+file)
		}
	}
	for _, name := range hkServices {
		for k := range envMap(composeSvc(services, name)["environment"]) {
			if hkCredentialNameRE.MatchString(k) {
				problems = append(problems, "service "+name+" carries credential "+k+" in its compose environment (use its env_file profile)")
			}
		}
	}
	sort.Strings(problems)
	return problems
}

var hkAgeOrSessionRE = regexp.MustCompile(`(?i)(SOPS|AGE_?KEY|AGE_SECRET|SESSION|DASHBOARD|PASSWORD|PRIVATE)`)

// ---- 4. network and egress ----

func checkHousekeeperNetwork(r repo, cmpDoc m) []string {
	var problems []string
	services := asMap(cmpDoc["services"])
	networks := asMap(cmpDoc["networks"])
	for _, n := range []string{hkNet, hkOpsNet} {
		if get(networks, n, "internal") != true {
			problems = append(problems, "networks."+n+" must be internal: true")
		}
	}
	if got, want := composeMembers(services, hkNet), []string{hkAPI, hkEgress, hkGateway}; !sameSet(got, want) {
		problems = append(problems, fmt.Sprintf("%s members must be exactly the defect API, the credential gateway and the egress proxy, got %v", hkNet, got))
	}
	if got, want := composeMembers(services, hkOpsNet), []string{hkAPI, hkPoller, hkScheduler}; !sameSet(got, want) {
		problems = append(problems, fmt.Sprintf("%s members must be exactly the defect API, the poller and the scheduler, got %v", hkOpsNet, got))
	}
	for _, name := range hkServices {
		s := composeSvc(services, name)
		if nm := str(s["network_mode"]); nm != "" && nm != "none" {
			problems = append(problems, "service "+name+" must not set network_mode "+nm)
		}
		for _, n := range svcNetworks(s) {
			if n == "hermes-net" || n == "sandbox-net" {
				problems = append(problems, "service "+name+" must not join "+n)
			}
		}
	}

	// The runner is created by the broker on housekeeper-net and nothing else.
	members := map[string]bool{}
	for _, name := range composeMembers(services, hkNet) {
		members[str(composeSvc(services, name)["container_name"])] = true
	}
	brokerEnv := envMap(composeSvc(services, "sandbox-broker")["environment"])
	netName := str(get(networks, hkNet, "name"))
	if netName == "" || brokerEnv["BROKER_HOUSEKEEPER_NETWORK"] != netName {
		problems = append(problems, "BROKER_HOUSEKEEPER_NETWORK must be the name of networks."+hkNet+" (the runner's only network)")
	}
	if rt := brokerEnv["BROKER_HOUSEKEEPER_RUNTIME"]; rt != "" && rt != "runsc" {
		problems = append(problems, "BROKER_HOUSEKEEPER_RUNTIME must be runsc")
	}
	for _, key := range []string{"BROKER_HOUSEKEEPER_PIN_HOSTS", "BROKER_HOUSEKEEPER_NO_PROXY"} {
		for _, h := range strings.Split(brokerEnv[key], ",") {
			if h = strings.TrimSpace(h); h != "" && h != "localhost" && h != "127.0.0.1" && !members[h] {
				problems = append(problems, key+" names "+h+", which is not a housekeeper-net service")
			}
		}
	}
	if u, err := url.Parse(brokerEnv["BROKER_HOUSEKEEPER_EGRESS_PROXY_URL"]); err != nil || u.Hostname() != str(composeSvc(services, hkEgress)["container_name"]) {
		problems = append(problems, "BROKER_HOUSEKEEPER_EGRESS_PROXY_URL must point at the housekeeper egress proxy")
	}
	if hs := parseRepoGo(r, "internal/sandboxbroker/housekeeper.go", &problems); hs != nil {
		if def := findFunc(hs, "DefaultHousekeeperPolicy"); def != nil {
			if kv := stringKeyValuesIdent(def, "PinHosts"); kv == nil {
				problems = append(problems, "DefaultHousekeeperPolicy has no PinHosts literal")
			} else {
				for _, h := range kv {
					if !members[h] {
						problems = append(problems, "default PinHosts names "+h+", which is not a housekeeper-net service")
					}
				}
			}
		}
	}

	// Egress allowlist: exactly the mounted file, only expected hosts, nothing private.
	eg := composeSvc(services, hkEgress)
	allowRel := ""
	for _, v := range volumeStrings(eg["volumes"]) {
		src, tgt, _ := strings.Cut(v, ":")
		if strings.HasSuffix(tgt, "egress-allowlist.yaml") || strings.Contains(tgt, "egress-allowlist.yaml") {
			allowRel = "hub/" + normEnvPath(src)
		}
	}
	if allowRel != "hub/housekeeper/egress-allowlist.yaml" {
		problems = append(problems, hkEgress+" must mount hub/housekeeper/egress-allowlist.yaml (got "+strconv.Quote(allowRel)+")")
	}
	raw, err := r.read("hub/housekeeper/egress-allowlist.yaml")
	var al struct {
		AllowedPorts struct {
			Connect []int `yaml:"connect"`
			HTTP    []int `yaml:"http"`
		} `yaml:"allowed_ports"`
		AllowedDomains []string `yaml:"allowed_domains"`
		TailnetHosts   []string `yaml:"allowed_tailnet_hosts"`
	}
	if err != nil || yaml.Unmarshal([]byte(raw), &al) != nil || len(al.AllowedDomains) == 0 {
		problems = append(problems, "hub/housekeeper/egress-allowlist.yaml missing, invalid or empty")
	}
	for _, d := range al.AllowedDomains {
		h := strings.ToLower(strings.TrimSpace(d))
		switch {
		case !hkEgressExpected[h]:
			problems = append(problems, "egress allowlist contains unexpected host "+strconv.Quote(d))
		case hkPrivateHost(h):
			problems = append(problems, "egress allowlist contains private, internal or IP-literal host "+d)
		}
	}
	if len(al.TailnetHosts) > 0 {
		problems = append(problems, "egress allowlist must not allow Tailnet hosts")
	}
	if len(al.AllowedPorts.Connect) != 1 || al.AllowedPorts.Connect[0] != 443 {
		problems = append(problems, "egress allowlist CONNECT ports must be exactly [443]")
	}
	for _, p := range al.AllowedPorts.HTTP {
		if p != 80 {
			problems = append(problems, "egress allowlist plain-HTTP ports may only be [80]")
		}
	}

	// Gateway: exactly the minimax and zai routes, each with a fixed public https upstream host, its own dedicated key,
	// POST on the one Anthropic Messages path, mounted from its own file; the runner reaches the providers only here.
	gw := composeSvc(services, hkGateway)
	if env := envMap(gw["environment"])["CREDENTIAL_GATEWAY_ROUTES"]; !strings.HasSuffix(env, "housekeeper/gateway-routes.yaml") {
		problems = append(problems, hkGateway+" must load hub/housekeeper/gateway-routes.yaml, not another route table")
	}
	mounted := false
	for _, v := range volumeStrings(gw["volumes"]) {
		if strings.HasPrefix(normEnvPath(strings.SplitN(v, ":", 2)[0]), "housekeeper/gateway-routes.yaml") {
			mounted = true
		}
	}
	if !mounted {
		problems = append(problems, hkGateway+" must mount ./housekeeper/gateway-routes.yaml")
	}
	rraw, err := r.read("hub/housekeeper/gateway-routes.yaml")
	var routes struct {
		Routes []struct {
			Name          string   `yaml:"name"`
			Upstream      string   `yaml:"upstream"`
			UpstreamEnv   string   `yaml:"upstream_env"`
			CredentialEnv string   `yaml:"credential_env"`
			Tailnet       bool     `yaml:"tailnet"`
			DirectOAuth   bool     `yaml:"direct_oauth"`
			Inject        string   `yaml:"inject"`
			Header        string   `yaml:"header"`
			Methods       []string `yaml:"methods"`
			Paths         []string `yaml:"paths"`
			Hosts         []string `yaml:"hosts"`
		} `yaml:"routes"`
	}
	if err != nil || yaml.Unmarshal([]byte(rraw), &routes) != nil {
		problems = append(problems, "hub/housekeeper/gateway-routes.yaml missing or invalid")
	} else {
		var names []string
		for _, rt := range routes.Routes {
			names = append(names, rt.Name)
		}
		if want := sortedKeys(hkGatewayRoutes); !sameSet(names, want) {
			problems = append(problems, fmt.Sprintf("housekeeper gateway must expose exactly the LLM routes %v, got %v", want, names))
		}
	}
	for _, rt := range routes.Routes {
		u, perr := url.Parse(rt.Upstream)
		exp, known := hkGatewayRoutes[rt.Name]
		switch {
		case perr != nil || u.Scheme != "https" || u.Hostname() == "" || hkPrivateHost(strings.ToLower(u.Hostname())):
			problems = append(problems, "housekeeper gateway route "+rt.Name+" must have a fixed public https upstream")
		case rt.UpstreamEnv != "" || rt.Tailnet || rt.DirectOAuth:
			problems = append(problems, "housekeeper gateway route "+rt.Name+" must not use a dynamic, Tailnet or direct-OAuth upstream")
		case !known:
			// reported once by the route-set check above
		case strings.ToLower(u.Hostname()) != exp.host:
			problems = append(problems, "housekeeper gateway route "+rt.Name+" must have the upstream host "+exp.host)
		case rt.CredentialEnv != exp.credentialEnv:
			problems = append(problems, "housekeeper gateway route "+rt.Name+" must use the dedicated "+exp.credentialEnv)
		case rt.Inject != "bearer" || rt.Header != "":
			problems = append(problems, "housekeeper gateway route "+rt.Name+" must inject the key as a bearer token")
		case !sameSet(rt.Methods, []string{"POST"}):
			problems = append(problems, "housekeeper gateway route "+rt.Name+" must allow POST only")
		case !sameSet(rt.Paths, []string{"/v1/messages"}):
			problems = append(problems, "housekeeper gateway route "+rt.Name+" must allow exactly the path /v1/messages")
		case len(rt.Hosts) > 0:
			problems = append(problems, "housekeeper gateway route "+rt.Name+" must not serve a root-path host alias")
		}
	}
	// The runner is pointed at the gateway routes and nowhere else: its provider base URLs name the gateway.
	if sch := composeSvc(services, hkScheduler); sch != nil {
		senv := envMap(sch["environment"])
		for route, name := range map[string]string{"minimax": "HOUSEKEEPER_MINIMAX_BASE_URL", "zai": "HOUSEKEEPER_ZAI_BASE_URL"} {
			if got, want := senv[name], "http://aitown-housekeeper-gateway:8080/"+route; got != want {
				problems = append(problems, fmt.Sprintf("%s must set %s to %s (the runner reaches the provider only through the gateway), got %q", hkScheduler, name, want, got))
			}
		}
	}
	sort.Strings(problems)
	return problems
}

// stringKeyValuesIdent returns the string elements of the `<key>: []string{...}` composite field inside n.
func stringKeyValuesIdent(n ast.Node, key string) []string {
	var out []string
	found := false
	ast.Inspect(n, func(x ast.Node) bool {
		if kv, ok := x.(*ast.KeyValueExpr); ok {
			if id, ok := kv.Key.(*ast.Ident); ok && id.Name == key {
				if v, ok := stringElts(kv.Value); ok {
					out, found = v, true
				}
			}
		}
		return !found
	})
	if !found {
		return nil
	}
	return out
}

// hkPrivateHost flags IP literals (any address: the allowlist is names only, so no private, CGNAT, link-local or
// metadata range can be written down), wildcards and internal-only name spaces.
func hkPrivateHost(h string) bool {
	h = strings.Trim(strings.ToLower(h), "[]")
	if net.ParseIP(h) != nil || strings.ContainsAny(h, "*/ ") || !strings.Contains(h, ".") {
		return true
	}
	for _, suf := range []string{".internal", ".local", ".localhost", ".lan", ".home.arpa", ".ts.net", ".consul", ".cluster.local", ".svc"} {
		if strings.HasSuffix(h, suf) {
			return true
		}
	}
	return h == "localhost" || h == "metadata.google.internal" || h == "instance-data"
}

// ---- 5. API exposure ----

func checkHousekeeperAPIExposure(r repo, services m) []string {
	var problems []string
	for name, raw := range services {
		s := asMap(raw)
		if !strings.HasPrefix(name, hkPrefix) {
			continue
		}
		if len(asList(s["ports"])) > 0 {
			problems = append(problems, "service "+name+" publishes ports "+fmt.Sprint(s["ports"])+"; housekeeper services are reachable on internal networks only")
		}
		if str(s["network_mode"]) == "host" {
			problems = append(problems, "service "+name+" uses host networking")
		}
		for _, n := range svcNetworks(s) {
			if name == hkAPI && n == "edge-net" {
				problems = append(problems, hkAPI+" must not join edge-net")
			}
		}
		for k := range asMap(s["labels"]) {
			if strings.HasPrefix(strings.ToLower(k), "caddy") || strings.HasPrefix(strings.ToLower(k), "traefik") {
				problems = append(problems, "service "+name+" is exposed through a reverse-proxy label "+k)
			}
		}
	}
	// No other service publishes the defect API's port or proxies to it.
	for name, raw := range services {
		if strings.HasPrefix(name, hkPrefix) {
			continue
		}
		for _, p := range parsePorts(asMap(raw)["ports"]) {
			if p.Container == "8080" && containsAny(asListStrings(asMap(raw)["command"]), "housekeeper") {
				problems = append(problems, "service "+name+" publishes port 8080 for the housekeeper")
			}
		}
	}
	for _, rel := range []string{"hub/caddy/Caddyfile", "hub/headscale/acl.hujson", "hub/komodo/resources.toml"} {
		raw, err := r.read(rel)
		if err != nil {
			if rel == "hub/caddy/Caddyfile" {
				problems = append(problems, rel+" missing: cannot prove the defect API is not proxied")
			}
			continue
		}
		for _, line := range strings.Split(raw, "\n") {
			t := strings.TrimSpace(line)
			if strings.HasPrefix(t, "#") || strings.HasPrefix(t, "//") {
				continue
			}
			if strings.Contains(strings.ToLower(t), "housekeeper") {
				problems = append(problems, rel+" exposes the housekeeper: "+t)
			}
		}
	}
	sort.Strings(problems)
	return problems
}

// ---- 6. service hardening ----

func checkHousekeeperHardening(r repo, cmpDoc m) []string {
	var problems []string
	services := asMap(cmpDoc["services"])
	for _, name := range hkServices {
		s := composeSvc(services, name)
		if s == nil {
			problems = append(problems, "compose service "+name+" missing")
			continue
		}
		if !containsExact(asListStrings(s["profiles"]), hkProfile) {
			problems = append(problems, name+" must be in the opt-in `"+hkProfile+"` compose profile")
		}
		if s["read_only"] != true {
			problems = append(problems, name+" must run read_only")
		}
		if !hasCapDropAll(s) {
			problems = append(problems, name+" must set cap_drop: [ALL]")
		}
		if s["privileged"] == true {
			problems = append(problems, name+" must not be privileged")
		}
		if dockerAccess(s) {
			problems = append(problems, name+" reaches the Docker API (docker.sock, host root bind, privileged or DOCKER_HOST)")
		}
		for _, src := range svcVolumeSources(s) {
			if src == "broker-sock" {
				problems = append(problems, name+" mounts the product broker socket")
			}
			for _, bad := range hkForbiddenVolumeSources {
				if strings.Contains(src, bad) {
					problems = append(problems, name+" mounts "+src)
				}
			}
			if src == hkBrokerSock && name != hkScheduler {
				problems = append(problems, name+" mounts the housekeeper broker socket; only the scheduler may")
			}
		}
		if name != hkRunnerImage && !hasNoNewPrivileges(s) {
			problems = append(problems, name+" must set no-new-privileges")
		}
	}

	api := composeSvc(services, hkAPI)
	if api != nil {
		if got := svcVolumeSources(api); !sameSet(got, []string{"housekeeper-data"}) {
			problems = append(problems, hkAPI+" volumes must be exactly its own housekeeper-data state volume, got "+fmt.Sprint(got))
		}
		for _, src := range svcVolumeSources(api) {
			if strings.HasPrefix(src, "/") || strings.HasPrefix(src, ".") {
				problems = append(problems, hkAPI+" has a host bind mount "+src)
			}
		}
		if !sameSet(svcNetworks(api), []string{hkNet, hkOpsNet, "internal-net"}) {
			problems = append(problems, hkAPI+" networks must be exactly housekeeper-net, housekeeper-ops-net and internal-net, got "+fmt.Sprint(svcNetworks(api)))
		}
		if v := str(api["user"]); v != "" && !hkNonRootUserRE.MatchString(v) {
			problems = append(problems, hkAPI+" must not run as root")
		}
	}
	networks := asMap(cmpDoc["networks"])
	for _, n := range []string{hkNet, hkOpsNet} {
		if get(networks, n, "internal") != true {
			problems = append(problems, "networks."+n+" must be internal: true")
		}
	}
	sort.Strings(problems)
	return problems
}

// ---- 7. scheduler admission ----

func checkHousekeeperScheduler(r repo, services m) []string {
	var problems []string
	hs := parseRepoGo(r, "internal/sandboxbroker/housekeeper.go", &problems)
	api := parseRepoGo(r, "internal/housekeeper/api.go", &problems)
	sch := parseRepoGo(r, "internal/housekeeper/scheduler.go", &problems)

	if hs != nil {
		fields, ok := structFields(hs, "HousekeeperRunRequest")
		if !ok {
			problems = append(problems, "HousekeeperRunRequest missing")
		}
		for f, tag := range fields {
			if f != "RunID" && f != "DefectID" && f != "Env" {
				problems = append(problems, "broker run request carries caller-controlled field "+f+"; limits, image, network and mounts are policy only")
			}
			if hkLimitFieldRE.MatchString(f + " " + tag) {
				problems = append(problems, "broker run request field "+f+" looks like a limit")
			}
		}
	}
	if api != nil {
		for _, typ := range []string{"Defect", "Lease", "DefectList"} {
			fields, ok := structFields(api, typ)
			if !ok {
				if typ == "Defect" {
					problems = append(problems, "scheduler Defect view missing")
				}
				continue
			}
			for f, tag := range fields {
				if hkLimitFieldRE.MatchString(f + " " + tag) {
					problems = append(problems, "scheduler "+typ+" view reads "+f+", which looks like an agent-suppliable limit")
				}
			}
		}
	}
	if sch != nil {
		allowed := map[string]bool{}
		if hs != nil {
			keys, _ := packageVarMapKeys(hs, "housekeeperEnvAllowlist")
			for _, k := range keys {
				allowed[k] = true
			}
		}
		if re := findFunc(sch, "runEnv"); re == nil {
			problems = append(problems, "scheduler runEnv missing")
		} else {
			for k, vals := range stringKeyValues(re) {
				if !allowed[k] {
					problems = append(problems, "scheduler runEnv sets "+k+", which the broker does not allow")
				}
				for _, v := range vals {
					if c := selectorChain(v); len(c) < 3 || c[0] != "s" || c[1] != "Cfg" {
						problems = append(problems, "scheduler runEnv value of "+k+" must come from the scheduler's own configuration (s.Cfg), not from a defect")
					}
				}
			}
		}
		problems = append(problems, checkSchedulerStart(sch)...)
	}

	s := composeSvc(services, hkScheduler)
	if s != nil {
		if !sameSet(svcNetworks(s), []string{hkOpsNet}) {
			problems = append(problems, hkScheduler+" must be attached to housekeeper-ops-net only, got "+fmt.Sprint(svcNetworks(s)))
		}
		if dockerAccess(s) {
			problems = append(problems, hkScheduler+" must hold no Docker API access; it asks the broker")
		}
	}
	sort.Strings(problems)
	return problems
}

// checkSchedulerStart asserts that the only container-creating call (Broker.Start) sits behind the admission
// refusal, whose body returns: a deferred run never reaches it, and the request is the fixed three-field literal.
func checkSchedulerStart(f *ast.File) []string {
	var problems []string
	type site struct {
		fn   *ast.FuncDecl
		call *ast.CallExpr
	}
	var starts []site
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		ast.Inspect(fd, func(x ast.Node) bool {
			if call, ok := x.(*ast.CallExpr); ok {
				if c := selectorChain(call.Fun); len(c) >= 3 && c[len(c)-1] == "Start" && c[len(c)-2] == "Broker" {
					starts = append(starts, site{fd, call})
				}
			}
			return true
		})
	}
	if len(starts) != 1 {
		return []string{fmt.Sprintf("scheduler must have exactly one container start (Broker.Start), found %d", len(starts))}
	}
	st := starts[0]
	gated := false
	ast.Inspect(st.fn, func(x ast.Node) bool {
		ifs, ok := x.(*ast.IfStmt)
		if !ok || ifs.End() > st.call.Pos() {
			return true
		}
		as, ok := ifs.Init.(*ast.AssignStmt)
		if !ok || len(as.Rhs) != 1 || !callsSelector(as.Rhs[0], "", "refusal") {
			return true
		}
		if n := len(ifs.Body.List); n > 0 {
			if _, ret := ifs.Body.List[n-1].(*ast.ReturnStmt); ret {
				gated = true
			}
		}
		return true
	})
	if !gated {
		problems = append(problems, "Broker.Start is not preceded by the admission refusal that returns before creating a container")
	}
	if len(st.call.Args) != 2 {
		return append(problems, "Broker.Start call shape changed")
	}
	cl, ok := st.call.Args[1].(*ast.CompositeLit)
	if !ok {
		return append(problems, "Broker.Start must receive a literal HousekeeperRunRequest")
	}
	for _, el := range cl.Elts {
		kv, ok := el.(*ast.KeyValueExpr)
		id, isID := kv.Key.(*ast.Ident)
		if !ok || !isID || (id.Name != "RunID" && id.Name != "DefectID" && id.Name != "Env") {
			problems = append(problems, "Broker.Start request may only set RunID, DefectID and Env")
		}
	}
	return problems
}

// ---- 8. no Hermes profile or plugin ----

func checkHousekeeperNoHermesProfile(r repo) []string {
	var problems []string
	for _, rel := range []string{"factory/config/profiles.yaml", "factory/config/plugins.yaml"} {
		raw, err := r.read(rel)
		if err != nil {
			problems = append(problems, rel+" missing: cannot prove no housekeeper profile or plugin exists")
			continue
		}
		var doc any
		if yaml.Unmarshal([]byte(raw), &doc) != nil {
			problems = append(problems, rel+" is not valid YAML")
			continue
		}
		walk(doc, func(k string, v any) {
			if strings.Contains(strings.ToLower(k), "housekeeper") || strings.Contains(strings.ToLower(str(v)), "housekeeper") {
				problems = append(problems, rel+" references the housekeeper ("+k+"); it is never a Hermes profile or plugin")
			}
		})
	}
	entries, _ := os.ReadDir(filepath.Join(r.dir, "factory", "profiles"))
	for _, e := range entries {
		if strings.Contains(strings.ToLower(e.Name()), "housekeeper") {
			problems = append(problems, "factory/profiles/"+e.Name()+" is a housekeeper Hermes profile")
		}
	}
	sort.Strings(problems)
	return problems
}

// ---- 9. Docker socket holders ----

// hkDockerSockHolders are the only Hub services that may reach the Docker API.
var hkDockerSockHolders = map[string]bool{"sandbox-broker": true, "komodo-periphery": true}

func checkHousekeeperDockerSock(services m) []string {
	var problems []string
	for name, raw := range services {
		if dockerAccess(asMap(raw)) && !hkDockerSockHolders[name] {
			problems = append(problems, name)
		}
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		problems = []string{"docker.sock (or equivalent Docker API access) held outside sandbox-broker and komodo-periphery: " + strings.Join(problems, ", ")}
	}
	if !dockerAccess(composeSvc(services, "sandbox-broker")) {
		problems = append(problems, "sandbox-broker is expected to be the docker.sock holder")
	}
	return problems
}

// ---- 10. Hermes boundary ----

func checkHousekeeperHermesBoundary(r repo, services m) []string {
	var problems []string
	hermes := composeSvc(services, "hermes")
	if hermes == nil {
		return []string{"hermes service missing"}
	}
	for k := range envMap(hermes["environment"]) {
		if strings.HasPrefix(k, "HOUSEKEEPER_") || strings.Contains(k, "TELEGRAM_OPERATOR") {
			problems = append(problems, "hermes environment carries "+k+"; Hermes holds only the writer token (hermes/housekeeper-writer.env)")
		}
	}
	for _, n := range svcNetworks(hermes) {
		if strings.HasPrefix(n, hkPrefix) {
			problems = append(problems, "hermes must not join "+n)
		}
	}
	for name, raw := range services {
		if strings.HasPrefix(name, hkPrefix) {
			continue
		}
		for _, src := range svcVolumeSources(asMap(raw)) {
			if strings.HasPrefix(src, hkPrefix) && !(name == "sandbox-broker" && src == hkBrokerSock) {
				problems = append(problems, name+" mounts housekeeper volume "+src)
			}
		}
		for _, n := range svcNetworks(asMap(raw)) {
			if strings.HasPrefix(n, hkPrefix) {
				problems = append(problems, name+" joins "+n)
			}
		}
	}
	// The GitHub-free allowlists stay GitHub-free: the forge is reachable only through the housekeeper proxy.
	for _, rel := range []string{"hub/hermes/egress-allowlist.yaml", "hub/sandbox/egress-allowlist.yaml"} {
		raw, err := r.read(rel)
		var doc egressAllowlistDoc
		if err != nil || yaml.Unmarshal([]byte(raw), &doc) != nil || len(doc.AllowedDomains) == 0 {
			problems = append(problems, rel+" missing or invalid")
			continue
		}
		for _, p := range egressDefaultDenyProblems(doc.AllowedDomains) {
			problems = append(problems, rel+": "+p)
		}
		for _, d := range doc.AllowedDomains {
			if hkEgressExpected[strings.ToLower(strings.TrimSpace(d))] && strings.Contains(d, "github") {
				problems = append(problems, rel+" contains housekeeper-only forge host "+d)
			}
		}
	}
	sort.Strings(problems)
	return problems
}
