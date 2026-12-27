package security

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Static audit of the product pipeline templates (check `sec-gitsecops-pipeline`).
//
// Woodpecker (default forge): for every `<kind>.woodpecker.yaml` there must be a `<kind>.security.woodpecker.yaml`
// (installed as `.woodpecker/security.yaml`, status context `ci/woodpecker/pr/security`) that runs the four gates on pull
// requests and pushes; `container-delivery.woodpecker.yaml` must build+scan on PRs and, only on push/tag, push by digest, sign,
// attest, verify and promote. GitHub (optional): the same gates with SHA-pinned actions and keyless cosign.
// Every image of every template must be pinned by digest.

var (
	digestPinnedRE = regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)
	sha40RE        = regexp.MustCompile(`^[0-9a-f]{40}$`)
	// swallowedRE matches constructs that make a failing gate command exit 0.
	swallowedRE = regexp.MustCompile(`\|\||;\s*(true|:|exit\s+0)\b|\bset\s+\+e\b`)
	contLineRE  = regexp.MustCompile(`\\\n\s*`)
)

const pipelineDir = "templates/pipelines"

// secretsNeverOnPR are Woodpecker secrets that must only be exposed to steps that cannot run on pull requests.
var secretsNeverOnPR = []string{"forgejo_registry_user", "forgejo_registry_token", "cosign_private_key", "cosign_password", "gitops_bot_token"}

type wpStep struct {
	Name  string
	Image string
	Cmds  []string
	When  any
	Env   m
	Raw   m
}

func wpSteps(doc m, key string) []wpStep {
	var out []wpStep
	for _, s := range asList(doc[key]) {
		mm := asMap(s)
		st := wpStep{Name: str(mm["name"]), Image: str(mm["image"]), When: mm["when"], Env: asMap(mm["environment"]), Raw: mm}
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

// whenEvents returns the events a `when` filter admits. `all` is true when some entry has no event filter.
func whenEvents(when any) (events map[string]bool, all bool) {
	events = map[string]bool{}
	var entries []m
	switch w := when.(type) {
	case nil:
		return events, true
	case map[string]any:
		entries = []m{w}
	case []any:
		for _, e := range w {
			entries = append(entries, asMap(e))
		}
	}
	for _, e := range entries {
		ev, ok := e["event"]
		if !ok {
			all = true
			continue
		}
		switch v := ev.(type) {
		case string:
			events[v] = true
		case []any:
			for _, x := range v {
				events[str(x)] = true
			}
		}
	}
	return events, all
}

func admits(when any, event string) bool {
	ev, all := whenEvents(when)
	return all || ev[event]
}

func usesFromSecret(env m, names ...string) bool {
	for _, v := range env {
		if sec := str(asMap(v)["from_secret"]); sec != "" {
			for _, n := range names {
				if sec == n {
					return true
				}
			}
		}
	}
	return false
}

func swallowed(cmd string) bool { return swallowedRE.MatchString(cmd) }

// gateCmd returns the whitespace tokens of cmd when it is a real, non-swallowed command.
func gateCmd(cmd string) []string {
	if swallowed(cmd) {
		return nil
	}
	return cmdTokens(cmd)
}

func checkWoodpeckerImages(file string, doc m) []string {
	var problems []string
	imgs := wpSteps(doc, "steps")
	imgs = append(imgs, wpSteps(doc, "services")...)
	if clone := asMap(asMap(doc["clone"])["git"]); clone != nil {
		imgs = append(imgs, wpStep{Name: "clone", Image: str(clone["image"])})
	} else {
		problems = append(problems, file+": clone.git must be declared so the plugin-git image is pinned")
	}
	for _, st := range imgs {
		if !digestPinnedRE.MatchString(st.Image) {
			problems = append(problems, fmt.Sprintf("%s: step %q image %q is not pinned by sha256 digest", file, st.Name, st.Image))
		}
	}
	return problems
}

func checkPool(file string, doc m, want string) []string {
	if str(asMap(doc["labels"])["pool"]) != want {
		return []string{fmt.Sprintf("%s: labels.pool must be %q", file, want)}
	}
	return nil
}

// isStatusOnlyContinueWhen reports whether when is exactly `status: [success, failure]` (map or 1-element list): it only
// keeps a step running after an earlier one failed and can never filter the step out by event, branch or path.
func isStatusOnlyContinueWhen(when any) bool {
	if l, ok := when.([]any); ok {
		if len(l) != 1 {
			return false
		}
		when = l[0]
	}
	w, ok := when.(map[string]any)
	if !ok || len(w) != 1 {
		return false
	}
	status, ok := w["status"].([]any)
	if !ok || len(status) != 2 {
		return false
	}
	a, b := str(status[0]), str(status[1])
	return (a == "success" && b == "failure") || (a == "failure" && b == "success")
}

// checkSecurityWorkflow verifies a Woodpecker `security` workflow: PR+push, four gates, no step filters other than
// `status: [success, failure]`.
func checkSecurityWorkflow(file string, doc m) []string {
	problems := checkWoodpeckerImages(file, doc)
	problems = append(problems, checkPool(file, doc, "steps")...)
	for _, ev := range []string{"pull_request", "push"} {
		if !admits(doc["when"], ev) {
			problems = append(problems, fmt.Sprintf("%s: security gates must run on %s events", file, ev))
		}
	}
	gitleaks, trivyFS, sast, sca := false, false, false, false
	for _, st := range wpSteps(doc, "steps") {
		isGate := false
		for _, c := range st.Cmds {
			toks := gateCmd(c)
			if len(toks) < 2 {
				continue
			}
			switch {
			case toks[0] == "gitleaks" && (toks[1] == "git" || toks[1] == "dir"):
				if v, ok := flagValue(toks, "--exit-code"); !ok || v != "0" {
					gitleaks, isGate = true, true
				}
			case toks[0] == "trivy" && toks[1] == "fs":
				sc, _ := flagValue(toks, "--scanners")
				set := map[string]bool{}
				for _, s := range strings.Split(sc, ",") {
					set[s] = true
				}
				if trivyGates(toks) && set["vuln"] && set["secret"] && set["misconfig"] {
					trivyFS, isGate = true, true
				}
			case (toks[0] == "semgrep" || toks[0] == "opengrep") && toks[1] == "scan":
				hasErr, hasCfg := false, false
				for _, t := range toks {
					hasErr = hasErr || t == "--error"
					hasCfg = hasCfg || t == "--config" || strings.HasPrefix(t, "--config=")
				}
				if hasErr && hasCfg {
					if !sha40RE.MatchString(str(st.Env["SAST_RULES_SHA"])) {
						problems = append(problems, fmt.Sprintf("%s: SAST ruleset must be pinned by a 40-hex commit in SAST_RULES_SHA", file))
					}
					sast, isGate = true, true
				}
			case toks[0] == "/osv-scanner" && toks[1] == "scan":
				sca, isGate = true, true
			case toks[0] == "osv-scanner" && toks[1] == "scan":
				if strings.Contains(st.Image, "osv-scanner") {
					problems = append(problems, fmt.Sprintf("%s: step %q must invoke /osv-scanner (binary lives at / outside $PATH in ghcr.io/google/osv-scanner)", file, st.Name))
				} else {
					sca, isGate = true, true
				}
			case toks[0] == "govulncheck", toks[0] == "pip-audit",
				toks[0] == "npm" && toks[1] == "audit":
				sca, isGate = true, true
			}
		}
		if isGate {
			if st.Raw["when"] != nil && !isStatusOnlyContinueWhen(st.Raw["when"]) {
				problems = append(problems, fmt.Sprintf("%s: gate step %q may only carry `when: status: [success, failure]` (no event/branch/path/ref/evaluate filters, no single-status filter)", file, st.Name))
			}
			if f := str(st.Raw["failure"]); f == "ignore" {
				problems = append(problems, fmt.Sprintf("%s: gate step %q must not use failure: ignore", file, st.Name))
			}
		}
	}
	for gate, ok := range map[string]bool{
		"gitleaks git|dir (not --exit-code 0)":                      gitleaks,
		"trivy fs --scanners vuln,secret,misconfig HIGH,CRITICAL":   trivyFS,
		"semgrep/opengrep scan --error --config <pinned ruleset>":   sast,
		"SCA (osv-scanner scan, govulncheck, pip-audit, npm audit)": sca,
	} {
		if !ok {
			problems = append(problems, fmt.Sprintf("%s: missing gate: %s", file, gate))
		}
	}
	sort.Strings(problems)
	return problems
}

// checkDeliveryWorkflow verifies build+scan on PRs and sign/attest/verify/promote only on push/tag, in order.
func checkDeliveryWorkflow(file string, doc m) []string {
	problems := checkWoodpeckerImages(file, doc)
	problems = append(problems, checkPool(file, doc, "build")...)
	for _, ev := range []string{"pull_request", "push"} {
		if !admits(doc["when"], ev) {
			problems = append(problems, fmt.Sprintf("%s: delivery must run on %s events (PRs build and scan)", file, ev))
		}
	}
	dependsOnSecurity := false
	for _, d := range asList(doc["depends_on"]) {
		dependsOnSecurity = dependsOnSecurity || str(d) == "security"
	}
	if !dependsOnSecurity {
		problems = append(problems, file+": depends_on must include the `security` workflow")
	}

	imageGate, push, sign, attest, verify, verifyAtt, promote := -1, -1, -1, -1, -1, -1, -1
	sbom := false
	steps := wpSteps(doc, "steps")
	set := func(slot *int, i int) {
		if *slot < 0 {
			*slot = i
		}
	}
	for i, st := range steps {
		for _, c := range st.Cmds {
			toks := gateCmd(c)
			if len(toks) < 2 {
				continue
			}
			switch toks[0] {
			case "trivy":
				if toks[1] == "image" {
					if trivyGates(toks) {
						set(&imageGate, i)
					}
					format, _ := flagValue(toks, "--format")
					_, o1 := flagValue(toks, "--output")
					_, o2 := flagValue(toks, "-o")
					if strings.HasPrefix(format, "cyclonedx") && (o1 || o2) {
						sbom = true
					}
				}
			case "cosign":
				_, hasKey := flagValue(toks, "--key")
				switch toks[1] {
				case "sign":
					if hasKey {
						set(&sign, i)
					}
				case "attest":
					typ, _ := flagValue(toks, "--type")
					_, pred := flagValue(toks, "--predicate")
					if hasKey && typ == "cyclonedx" && pred {
						set(&attest, i)
					}
				case "verify":
					if hasKey {
						set(&verify, i)
					}
				case "verify-attestation":
					typ, _ := flagValue(toks, "--type")
					if hasKey && typ == "cyclonedx" {
						set(&verifyAtt, i)
					}
				}
			}
			if _, ok := flagValue(toks, "--digestfile"); ok {
				set(&push, i)
			}
		}
		if usesFromSecret(st.Env, "gitops_bot_token") {
			set(&promote, i)
		}
		// Secrets and the publishing steps must never be reachable from a pull request.
		publishes := i == push || i == sign || i == attest || i == promote || usesFromSecret(st.Env, secretsNeverOnPR...)
		if publishes && admits(st.When, "pull_request") {
			problems = append(problems, fmt.Sprintf("%s: step %q pushes/signs/promotes or uses a secret but can run on pull_request", file, st.Name))
		}
	}
	require := func(ok bool, msg string) {
		if !ok {
			problems = append(problems, file+": "+msg)
		}
	}
	require(imageGate >= 0, "no gating `trivy image` scan (--severity HIGH,CRITICAL --exit-code 1)")
	require(sbom, "no CycloneDX SBOM output (trivy image --format cyclonedx --output)")
	require(push >= 0, "no push with --digestfile")
	require(push < 0 || imageGate < 0 || push > imageGate, "digest push must run after the image scan")
	require(sign >= 0, "no `cosign sign --key` step")
	require(attest >= 0, "no `cosign attest --key --type cyclonedx --predicate` step")
	require(sign < 0 || push < 0 || sign > push, "cosign sign must run after the digest push")
	require(attest < 0 || push < 0 || attest > push, "cosign attest must run after the digest push")
	require(verify >= 0, "no in-pipeline `cosign verify --key`")
	require(verify < 0 || sign < 0 || verify > sign, "cosign verify must run after cosign sign")
	require(verifyAtt >= 0, "no in-pipeline `cosign verify-attestation --type cyclonedx`")
	require(verifyAtt < 0 || attest < 0 || verifyAtt > attest, "cosign verify-attestation must run after cosign attest")
	require(promote >= 0, "no promotion step using secret gitops_bot_token")
	require(promote < 0 || (verify >= 0 && promote > verify && promote > verifyAtt), "promotion must run after the signature is verified")
	return problems
}

// checkGitHubWorkflow verifies SHA-pinned actions, least-privilege token and checkout without persisted credentials.
func checkGitHubWorkflow(file string, doc m, runs string) []string {
	var problems []string
	perms := asMap(doc["permissions"])
	if str(perms["contents"]) != "read" {
		problems = append(problems, file+": workflow-level permissions must set contents: read")
	}
	for k, v := range perms {
		if str(v) == "write" && k != "contents" {
			problems = append(problems, file+": workflow-level permissions must not grant "+k+": write")
		}
	}
	if str(doc["permissions"]) == "write-all" {
		problems = append(problems, file+": permissions: write-all is forbidden")
	}
	events := asMap(doc["on"])
	if _, ok := events["pull_request"]; !ok {
		problems = append(problems, file+": must run on pull_request")
	}
	for jn, jv := range asMap(doc["jobs"]) {
		job := asMap(jv)
		if str(job["permissions"]) == "write-all" {
			problems = append(problems, fmt.Sprintf("%s: job %s uses write-all", file, jn))
		}
		for _, sv := range asList(job["steps"]) {
			st := asMap(sv)
			if u := str(st["uses"]); u != "" {
				if strings.HasPrefix(u, "./") {
					continue
				}
				if _, ref, ok := strings.Cut(u, "@"); !ok || !sha40RE.MatchString(ref) {
					problems = append(problems, fmt.Sprintf("%s: action %q is not pinned by a 40-hex commit SHA", file, u))
				}
				if strings.HasPrefix(u, "actions/checkout@") && asMap(st["with"])["persist-credentials"] != false {
					problems = append(problems, file+": actions/checkout must set persist-credentials: false")
				}
			}
		}
	}
	for k, v := range asMap(doc["env"]) {
		if strings.HasSuffix(k, "_IMAGE") && !digestPinnedRE.MatchString(str(v)) {
			problems = append(problems, fmt.Sprintf("%s: %s is not pinned by sha256 digest", file, k))
		}
	}
	if swallowed(runs) {
		problems = append(problems, file+": a run script swallows failures (`|| ...`, `; true`, `set +e`)")
	}
	return problems
}

func ghRunText(doc m) string {
	var b strings.Builder
	for _, jv := range asMap(doc["jobs"]) {
		for _, sv := range asList(asMap(jv)["steps"]) {
			if r := str(asMap(sv)["run"]); r != "" {
				b.WriteString(contLineRE.ReplaceAllString(r, " "))
				b.WriteString("\n")
			}
		}
	}
	return b.String()
}

func checkGitHubTemplates(r repo) []string {
	var problems []string
	load := func(name string) (m, string, bool) {
		rel := pipelineDir + "/github/" + name
		doc, err := r.yamlDoc(rel)
		if err != nil {
			problems = append(problems, rel+" missing or invalid")
			return nil, "", false
		}
		return doc, ghRunText(doc), true
	}
	for _, name := range []string{"ci.yml", "security.yml", "container-delivery.yml"} {
		if doc, runs, ok := load(name); ok {
			problems = append(problems, checkGitHubWorkflow("github/"+name, doc, runs)...)
		}
	}
	has := func(file, runs string, wants ...string) {
		for _, w := range wants {
			if !regexp.MustCompile(w).MatchString(runs) {
				problems = append(problems, fmt.Sprintf("%s: missing %s", file, w))
			}
		}
	}
	if doc, runs, ok := load("security.yml"); ok {
		if str(asMap(asMap(doc["jobs"])["security"])["name"]) != "security" {
			problems = append(problems, "github/security.yml: job `security` (name: security) is the required status check")
		}
		if _, ok := asMap(doc["on"])["push"]; !ok {
			problems = append(problems, "github/security.yml: must run on push")
		}
		has("github/security.yml", runs,
			`"\$GITLEAKS_IMAGE"\s+git `,
			`"\$TRIVY_IMAGE"\s+fs --scanners vuln,secret,misconfig --severity HIGH,CRITICAL --exit-code 1`,
			`semgrep scan [^\n]*--error`,
			`"\$OSV_IMAGE"\s+scan source`)
		if !sha40RE.MatchString(str(asMap(doc["env"])["SAST_RULES_SHA"])) {
			problems = append(problems, "github/security.yml: SAST_RULES_SHA must be a 40-hex commit")
		}
	}
	if doc, runs, ok := load("container-delivery.yml"); ok {
		has("github/container-delivery.yml", runs,
			`--severity HIGH,CRITICAL --exit-code 1`,
			`--format cyclonedx --output`,
			`cosign sign --yes`,
			`cosign attest --yes --type cyclonedx --predicate`,
			`cosign verify --certificate-identity-regexp`,
			`cosign verify-attestation --type cyclonedx --certificate-identity-regexp`)
		for jn, jv := range asMap(doc["jobs"]) {
			for _, sv := range asList(asMap(jv)["steps"]) {
				st := asMap(sv)
				publishes := strings.Contains(str(st["run"]), "docker push") || strings.Contains(str(st["run"]), "cosign sign") ||
					strings.HasPrefix(str(st["uses"]), "sigstore/cosign-installer@")
				if publishes && !strings.Contains(str(st["if"]), "!= 'pull_request'") {
					problems = append(problems, fmt.Sprintf("github/container-delivery.yml: job %s step %q publishes/signs without `if: github.event_name != 'pull_request'`", jn, str(st["name"])))
				}
			}
		}
	}
	return problems
}

const catalogFile = pipelineDir + "/woodpecker/catalog.yaml"

// privilegedRE also catches `privileged: true` inside the recipe text blocks, which parse as plain strings.
var privilegedRE = regexp.MustCompile(`(?i)\bprivileged["']?\s*:\s*["']?(true|yes|on)\b`)

func hasPrivileged(v any) bool {
	switch t := v.(type) {
	case map[string]any:
		for k, x := range t {
			if (k == "privileged" && x != false) || hasPrivileged(x) {
				return true
			}
		}
	case []any:
		for _, x := range t {
			if hasPrivileged(x) {
				return true
			}
		}
	case string:
		return privilegedRE.MatchString(t)
	}
	return false
}

func positiveInt(v any) bool {
	switch n := v.(type) {
	case int:
		return n > 0
	case int64:
		return n > 0
	case uint64:
		return n > 0
	}
	return false
}

// checkWoodpeckerCatalog verifies the composition catalog: pinned images, non-root services, nothing privileged.
func checkWoodpeckerCatalog(r repo) []string {
	docs, err := r.yamlDocs(catalogFile)
	if err != nil {
		return []string{catalogFile + " missing or invalid: " + err.Error()}
	}
	if len(docs) != 1 {
		return []string{catalogFile + ": must contain exactly one YAML document"}
	}
	doc := docs[0]
	var problems []string
	for _, section := range []string{"runtimes", "security_scanners", "services"} {
		entries := asMap(doc[section])
		if len(entries) == 0 {
			problems = append(problems, fmt.Sprintf("%s: %s must be a non-empty map", catalogFile, section))
		}
		for name, v := range entries {
			entry := asMap(v)
			if !digestPinnedRE.MatchString(str(entry["image"])) {
				problems = append(problems, fmt.Sprintf("%s: %s.%s image %q is not pinned by sha256 digest", catalogFile, section, name, str(entry["image"])))
			}
			if section != "services" {
				continue
			}
			sc := asMap(asMap(asMap(entry["backend_options"])["kubernetes"])["securityContext"])
			if sc["runAsNonRoot"] != true {
				problems = append(problems, fmt.Sprintf("%s: service %s must set securityContext.runAsNonRoot: true", catalogFile, name))
			}
			if !positiveInt(sc["runAsUser"]) {
				problems = append(problems, fmt.Sprintf("%s: service %s must set a non-root integer securityContext.runAsUser", catalogFile, name))
			}
			if str(asMap(sc["seccompProfile"])["type"]) != "RuntimeDefault" {
				problems = append(problems, fmt.Sprintf("%s: service %s must set seccompProfile.type: RuntimeDefault", catalogFile, name))
			}
		}
	}
	if hasPrivileged(doc) {
		problems = append(problems, catalogFile+": privileged: true is forbidden")
	}
	sort.Strings(problems)
	return problems
}

// checkPipelineTemplates is the whole `sec-gitsecops-pipeline` check.
func checkPipelineTemplates(r repo) []string {
	var problems []string
	wpDir := filepath.Join(r.dir, pipelineDir, "woodpecker")
	entries, err := os.ReadDir(wpDir)
	if err != nil {
		return []string{pipelineDir + "/woodpecker missing"}
	}
	kinds := map[string]bool{}
	for _, e := range entries {
		n := e.Name()
		if strings.HasSuffix(n, ".woodpecker.yaml") && !strings.HasSuffix(n, ".security.woodpecker.yaml") && n != "container-delivery.woodpecker.yaml" {
			kinds[strings.TrimSuffix(n, ".woodpecker.yaml")] = true
		}
	}
	if len(kinds) == 0 {
		problems = append(problems, "no ecosystem pipeline templates found")
	}
	for kind := range kinds {
		ci := kind + ".woodpecker.yaml"
		if doc, err := r.yamlDoc(pipelineDir + "/woodpecker/" + ci); err != nil {
			problems = append(problems, ci+" invalid: "+err.Error())
		} else {
			problems = append(problems, checkWoodpeckerImages(ci, doc)...)
			problems = append(problems, checkPool(ci, doc, "steps")...)
		}
		secFile := kind + ".security.woodpecker.yaml"
		if doc, err := r.yamlDoc(pipelineDir + "/woodpecker/" + secFile); err != nil {
			problems = append(problems, secFile+" missing or invalid (every pipeline set needs the mandatory security workflow)")
		} else {
			problems = append(problems, checkSecurityWorkflow(secFile, doc)...)
		}
	}
	const delivery = "container-delivery.woodpecker.yaml"
	if doc, err := r.yamlDoc(pipelineDir + "/woodpecker/" + delivery); err != nil {
		problems = append(problems, delivery+" missing or invalid")
	} else {
		problems = append(problems, checkDeliveryWorkflow(delivery, doc)...)
	}
	problems = append(problems, checkWoodpeckerCatalog(r)...)
	return append(problems, checkGitHubTemplates(r)...)
}
