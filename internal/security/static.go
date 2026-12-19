package security

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

var (
	sha256DigestRE     = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	imageWithDigestRE  = regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)
	ageSecretRE        = regexp.MustCompile(`AGE-SECRET-KEY-1[0-9A-Z]{20,}`)
	privateKeyHeaderRE = regexp.MustCompile(`-----BEGIN (RSA|OPENSSH|EC|DSA) PRIVATE KEY-----`)
	leakLiterals       = []string{
		"177.7.60.159",
		"2017695",
		"riseonit.io",
		"TwoMoney",
		"age12yf4",
		"riseon.aitownVps",
	}
)

type egressAllowlistDoc struct {
	AllowedDomains []string `yaml:"allowed_domains"`
}

func yamlUnmarshal(raw string, out any) error { return yaml.Unmarshal([]byte(raw), out) }

// AuditStatic verifies 41 static GitSecOps invariants across Hub, Spoke, Ansible, SOPS, DNS, and Factory files.
// Structured inputs (YAML, JSON/HuJSON, Compose, Go source) are parsed and asserted semantically
// rather than grepped, so comments and look-alike strings cannot satisfy a check.
func AuditStatic(repoDir string) AuditReport {
	var findings []Finding
	add := func(id, title string, sev Severity, ok bool, okMsg, failMsg string) {
		st := StatusPass
		detail := okMsg
		if !ok {
			st = StatusFail
			detail = failMsg
		}
		findings = append(findings, Finding{ID: id, Title: title, Status: st, Severity: sev, Detail: detail})
	}
	// addP records a pass when problems is empty and a failure listing them otherwise.
	addP := func(id, title string, sev Severity, problems []string, okMsg string) {
		add(id, title, sev, len(problems) == 0, okMsg, strings.Join(problems, "; "))
	}
	r := repo{dir: repoDir}
	read := r.read

	// 1. artifacts.lock.yaml
	var artProblems []string
	artDoc, artErr := r.yamlDoc("security/artifacts.lock.yaml")
	if artErr != nil {
		artProblems = append(artProblems, "missing or invalid security/artifacts.lock.yaml")
	} else if len(asList(artDoc["artifacts"])) == 0 {
		artProblems = append(artProblems, "no artifacts listed")
	}
	for _, it := range asList(artDoc["artifacts"]) {
		a := asMap(it)
		if str(a["name"]) == "" || !strings.HasPrefix(str(a["url"]), "https://") || !sha256HexRE.MatchString(str(a["sha256"])) {
			artProblems = append(artProblems, "invalid artifact entry "+str(a["name"]))
		}
		if d := str(a["dockerfile_sha256"]); d != "" && !sha256HexRE.MatchString(d) {
			artProblems = append(artProblems, "invalid dockerfile_sha256 for "+str(a["name"]))
		}
	}
	addP("sec-artifacts-lock", "Binary supply-chain lockfile present", SeverityHigh, artProblems,
		"security/artifacts.lock.yaml verified")

	// 2. images.lock.yaml SHA-256 digests
	lock := loadImagesLock(r)
	badDigests := 0
	for _, im := range lock.Entries {
		if !sha256DigestRE.MatchString(im.Digest) || im.Ref == "" {
			badDigests++
		}
	}
	add("sec-images-lock", "Container image lockfile enforces 64-hex SHA-256 digests", SeverityCritical,
		lock.Err == nil && len(lock.Entries) > 0 && badDigests == 0,
		fmt.Sprintf("%d pinned container images verified", len(lock.Entries)),
		fmt.Sprintf("images lock invalid or %d digest(s) missing valid sha256", badDigests))

	// 3-8. Hub Compose checks
	cmpDoc, cmpErr := r.yamlDoc("hub/compose.yaml")
	services := asMap(cmpDoc["services"])
	cmpParsed := cmpErr == nil && len(services) > 0
	add("sec-hub-compose-exists", "Hub Compose manifest parses cleanly", SeverityHigh,
		cmpParsed, "hub/compose.yaml parsed", "hub/compose.yaml missing or invalid YAML")
	svc := func(name string) (m, bool) {
		s := asMap(services[name])
		return s, s != nil
	}

	unpinned := checkComposeImageDigests(r, services)
	add("sec-hub-compose-digests", "Hub images pinned by digest (third-party @sha256; self-built via mandatory env digest) with no build: keys", SeverityCritical,
		cmpParsed && len(unpinned) == 0,
		"all Hub images pinned by digest and none built on the host",
		"unpinned Hub images: "+strings.Join(unpinned, ", "))

	hermes, hasHermes := svc("hermes")
	hermesVols := volumeStrings(hermes["volumes"])
	hermesHasSock := containsAny(hermesVols, "docker.sock") || hermes["privileged"] == true ||
		envMap(hermes["environment"])["DOCKER_HOST"] != ""
	// Day-2 monitoring/backup services (node-exporter, vmagent, backup) get host metrics and staged copies through
	// dedicated mounts; none may reach the Docker API (docker.sock, a bind of the host root, DOCKER_HOST, privileged).
	var opsViolations []string
	for _, name := range []string{"node-exporter", "vmagent", "backup"} {
		if o, ok := svc(name); ok {
			ov := volumeStrings(o["volumes"])
			if containsAny(ov, "docker.sock", "containerd.sock") || hasRootBind(o["volumes"]) || o["privileged"] == true ||
				envMap(o["environment"])["DOCKER_HOST"] != "" {
				opsViolations = append(opsViolations, name)
			}
		}
	}
	add("sec-hub-hermes-no-docker-sock", "Hermes Agent container never mounts docker.sock", SeverityCritical,
		hasHermes && !hermesHasSock && containsAny(hermesVols, "broker.sock", "broker-sock") && len(opsViolations) == 0,
		"Hermes isolated from docker.sock and wired only to broker-sock; monitoring/backup services have no Docker API access",
		"Hermes either missing, mounts docker.sock, or lacks broker-sock; or a monitoring/backup service reaches the Docker API: "+strings.Join(opsViolations, ", "))

	broker, hasBroker := svc("sandbox-broker")
	brokerEnv := envMap(broker["environment"])
	add("sec-hub-broker-runsc", "sandbox-broker enforces runsc, Unix broker-sock, non-root user and no network", SeverityCritical,
		hasBroker && brokerEnv["BROKER_RUNTIME"] == "runsc" && containsAny(volumeStrings(broker["volumes"]), "broker-sock") &&
			str(broker["network_mode"]) == "none" && nonRootUser(str(broker["user"])),
		"sandbox-broker configured for gVisor runsc over broker-sock, non-root, network_mode none",
		"sandbox-broker missing runsc/broker-sock, runs as root, or is attached to a network (needs network_mode: none)")

	headscale, hasHS := svc("headscale")
	add("sec-hub-headscale-ports", "Headscale exposes only :443/tcp (TLS-ALPN-01) and :3478/udp (DERP)", SeverityHigh,
		hasHS && headscalePortsOK(headscale["ports"]),
		"Headscale public surface strictly limited to 443/tcp and 3478/udp",
		fmt.Sprintf("unexpected Headscale ports: %v", headscale["ports"]))

	// 9. Headscale ACL
	aclRaw, aclErr := read("hub/headscale/acl.hujson")
	aclProblems := []string{"hub/headscale/acl.hujson missing"}
	if aclErr == nil {
		aclProblems = checkHeadscaleACL(aclRaw)
	}
	addP("sec-headscale-acl", "Headscale ACL forbids wildcard allow-all (*:*)", SeverityCritical, aclProblems,
		"Zero-Trust Headscale ACL policy verified without wildcards")

	// 10. nftables fail-closed
	nftRaw, nftErr := read("ansible/roles/nftables/templates/nftables.conf.j2")
	nftProblems := []string{"nftables template missing"}
	if nftErr == nil {
		nftProblems = checkNftablesDrop(nftRaw)
	}
	addP("sec-nftables-drop", "Host nftables firewall uses fail-closed policy drop", SeverityCritical, nftProblems,
		"nftables input and forward chains set to policy drop")

	// 11. docker_gvisor role & DOCKER-USER fail-closed
	addP("sec-docker-gvisor", "Ansible docker_gvisor role installs runsc and DOCKER-USER guard", SeverityCritical,
		checkDockerGVisor(r), "gVisor runsc runtime, daemon config and DOCKER-USER guard verified")

	// 12. k3s secrets encryption AND Pod Security admission
	addP("sec-k3s-hardening", "Ansible k3s role configures cluster hardening and secrets encryption", SeverityHigh,
		checkK3sHardening(r), "K3s secrets-encryption and Pod Security admission verified")

	sm := loadSpoke(r)
	_, nsErr := os.Stat(filepath.Join(repoDir, "spoke/policies/namespaces.yaml"))
	psaProblems := checkSpokePSA(sm)
	if nsErr != nil {
		psaProblems = append(psaProblems, "spoke/policies/namespaces.yaml missing")
	}
	// 13. Spoke PSA namespaces
	addP("sec-spoke-psa", "Spoke namespaces enforce Pod Security Admission (restricted/baseline)", SeverityCritical,
		psaProblems, fmt.Sprintf("Pod Security Admission enforced on %d Spoke namespaces", len(sm.Namespaces)))

	// 14. Spoke default-deny NetworkPolicies
	addP("sec-spoke-netpol-deny", "Spoke namespaces define default-deny NetworkPolicies", SeverityCritical,
		checkSpokeNetpol(sm), "default-deny-all NetworkPolicies (Ingress+Egress) present across Spoke namespaces")

	// 14b. Argo CD least privilege, reconciled policies and signed-image admission (ADR-0008)
	addP("sec-spoke-gitops-admission", "Argo CD least privilege, reconciled security policies and fail-closed signed-image admission", SeverityCritical,
		checkSpokeGitOps(sm), "Argo CD projects least-privilege, policies reconciled, signed-image admission enforced")

	// 15. Gateway isolation (internal vs opt-in public)
	addP("sec-spoke-gateway-isolation", "Envoy Gateway isolates internal-ingress from opt-in public-ingress", SeverityHigh,
		checkSpokeGateway(sm), "Envoy Gateway namespace trust separation verified")

	// 16. cert-manager Cloudflare DNS-01 (zero port 80 HTTP-01)
	addP("sec-spoke-certmanager-dns01", "cert-manager ClusterIssuers use Cloudflare DNS-01 (no HTTP-01 port 80)", SeverityHigh,
		checkCertManagerDNS01(sm), "cert-manager configured exclusively for Cloudflare DNS-01")

	// 17. Woodpecker Kubernetes backend (zero docker.sock / DinD)
	addP("sec-spoke-woodpecker-k8s", "Woodpecker CI uses Kubernetes backend without docker.sock", SeverityCritical,
		checkWoodpeckerK8s(sm), "Woodpecker CI Kubernetes non-root backend verified (zero DinD/docker.sock)")

	// 18. SOPS encrypted_regex rule
	var sopsProblems []string
	sopsDoc, sopsErr := r.yamlDoc(".sops.yaml.example")
	rules := asList(sopsDoc["creation_rules"])
	if sopsErr != nil || len(rules) == 0 {
		sopsProblems = append(sopsProblems, ".sops.yaml.example missing or without creation_rules")
	}
	for _, rule := range rules {
		if str(asMap(rule)["encrypted_regex"]) != "^(data|stringData)$" {
			sopsProblems = append(sopsProblems, "creation rule without encrypted_regex '^(data|stringData)$'")
		}
	}
	addP("sec-sops-rules", ".sops.yaml.example restricts encryption to data|stringData", SeverityHigh, sopsProblems,
		"SOPS data|stringData encryption rule verified")

	// 19-20. Repo secret & personal data scan
	secretLeaks, personalLeaks := scanRepoTrees(repoDir)
	add("sec-no-plaintext-keys", "No plaintext private or age keys committed in repository", SeverityCritical,
		len(secretLeaks) == 0,
		"zero plaintext age/SSH private keys detected",
		"potential key material in: "+strings.Join(secretLeaks, ", "))
	add("sec-no-personal-data", "No personal IPs, IDs, domains, or legacy project identifiers committed", SeverityHigh,
		len(personalLeaks) == 0,
		"zero personal infrastructure identifiers detected",
		"personal identifier occurrences in: "+strings.Join(personalLeaks, ", "))

	// 21. Factory sandbox isolation
	var factProblems []string
	execDoc, execErr := r.yamlDoc("factory/config/execution.yaml")
	if execErr != nil || str(execDoc["sandbox_mode"]) != "docker-gvisor" {
		factProblems = append(factProblems, "factory/config/execution.yaml must set sandbox_mode: docker-gvisor")
	}
	walk(execDoc, func(k string, v any) {
		s := str(v)
		if (k == "sandbox_mode" && s != "docker-gvisor") || strings.Contains(s, "bubblewrap") || strings.Contains(s, "aitown-k8s-sandbox") {
			factProblems = append(factProblems, "forbidden sandbox configuration: "+k+"="+s)
		}
	})
	factProblems = append(factProblems, checkHermesRBAC(r)...)
	factProblems = append(factProblems, checkFactoryTerminals(r)...)
	addP("sec-factory-sandbox", "Software Factory uses Hub Docker+gVisor container sandboxes only (zero K8s/local/bubblewrap)", SeverityHigh,
		factProblems, "Factory execution enforces Hub docker-gvisor containers and strictly read-only Spoke hermes-observer RBAC")

	// 22. sandbox-broker policy
	bpRaw, bpErr := read("internal/sandboxbroker/policy.go")
	bsRaw, bsErr := read("internal/sandboxbroker/server.go")
	brokerProblems := []string{"internal/sandboxbroker policy/server missing"}
	if bpErr == nil && bsErr == nil {
		brokerProblems = checkBrokerPolicy(bpRaw, bsRaw)
	}
	addP("sec-broker-policy", "sandbox-broker Go policy enforces gVisor runsc runtime", SeverityCritical, brokerProblems,
		"sandboxbroker policy enforces runsc, per-task workspace subpath, read-only toolchains, managed-only exec/delete, serialized create")

	// 23. No blocked / floating entries in images.lock.yaml
	addP("sec-images-lock-unblocked", "images.lock.yaml contains no unpinned blocked entries", SeverityMedium,
		checkImagesLockUnblocked(lock), "no blocked, floating-tag or duplicate entries in images.lock.yaml")

	// 24. Post-bootstrap Tailnet-only SSH lockdown gate
	addP("sec-ssh-tailnet-lockdown", "Ansible nftables supports Tailnet-only SSH lockdown with precheck guard", SeverityHigh,
		checkSSHLockdown(r, nftRaw), "SSH Tailnet lockdown toggle and active 100.x precheck verified")

	// 25. Zero-port Spoke Cloudflare Tunnel ingress + minimal public DNS
	var tunnelProblems []string
	varsDoc, varsErr := r.yamlDoc("ansible/group_vars/all.yml")
	if varsErr != nil || str(varsDoc["spoke_public_ingress_mode"]) != "tunnel" {
		tunnelProblems = append(tunnelProblems, "spoke_public_ingress_mode must default to tunnel")
	}
	tunnelProblems = append(tunnelProblems, checkCloudflared(sm)...)
	cfDnsRaw, cfDnsErr := read("terraform/dns/cloudflare/main.tf")
	cfDns := stripHCLComments(cfDnsRaw)
	if cfDnsErr != nil || !strings.Contains(cfDns, "expose_node_dns_records") || !strings.Contains(cfDns, "cfargotunnel.com") {
		tunnelProblems = append(tunnelProblems, "terraform/dns/cloudflare/main.tf lacks minimal DNS records")
	}
	addP("sec-spoke-zero-port-tunnel", "Spoke public ingress defaults to zero-port Cloudflare Tunnel & minimal public DNS", SeverityCritical,
		tunnelProblems, "Zero-port cloudflared deployment, tunnel nftables default, and minimal public DNS verified")

	// 26. GitSecOps pipeline templates: mandatory security workflow (gitleaks, Trivy fs+misconfig, SAST, SCA) on PR+push, delivery
	// that signs, attests and verifies by digest, digest-pinned images, SHA-pinned GitHub actions
	addP("sec-gitsecops-pipeline", "Pipeline templates enforce mandatory GitSecOps gates, signed+attested digest delivery and pinned images", SeverityHigh,
		checkPipelineTemplates(r), "GitSecOps pipelines (security workflow on PR+push, Trivy image gate, digest push, cosign sign/attest/verify, pinned images) verified")

	// 27. Hub worker sandbox network isolation & domain-allowlisted egress proxy
	alRaw, alErr := read("hub/sandbox/egress-allowlist.yaml")
	var alDoc egressAllowlistDoc
	alParsed := alErr == nil && yaml.Unmarshal([]byte(alRaw), &alDoc) == nil && len(alDoc.AllowedDomains) > 0
	alNoWildcard := true
	for _, d := range alDoc.AllowedDomains {
		td := strings.TrimSpace(d)
		if td == "*" || td == "*." || td == "" {
			alNoWildcard = false
		}
	}
	epRaw, epErr := read("internal/egressproxy/policy.go")
	epFile := parseGoFile(epRaw)
	_, hasEgressProxy := svc("sandbox-egress-proxy")
	sandboxNetInternal := get(cmpDoc, "networks", "sandbox-net", "internal") == true
	add("sec-hub-sandbox-egress", "Hub sandboxes use internal Docker network and allowlisted anti-SSRF egress proxy", SeverityCritical,
		cmpParsed && sandboxNetInternal && hasEgressProxy && alParsed && alNoWildcard && len(egressDefaultDenyProblems(alDoc.AllowedDomains)) == 0 && epErr == nil && epFile != nil && hasFunc(epFile, "IsBlockedIP"),
		"sandbox-net internal:true, sandbox-egress-proxy, non-wildcard allowlist without GitHub domains, and anti-SSRF IP filter verified",
		"Hub sandbox internal network, egress proxy, non-wildcard/GitHub-free allowlist, or anti-SSRF IP guard incomplete")

	// 28. Hermes credential boundary (ADR-0010): no direct egress, no credentials in its environment, hardened gateway
	addP("sec-hub-hermes-credential-boundary", "Hermes holds no provider credentials and reaches the internet only via the credential gateway and an allowlisted proxy", SeverityCritical,
		checkHermesCredentialBoundary(r, cmpDoc), "Hermes on internal networks only, no credentials in its environment, hardened credential gateway with https routes, GitHub-free egress allowlist")

	// 29-31. Lockfile cross-checks
	refs := collectImageRefs(r, cmpDoc)
	addP("sec-images-lock-crossref", "Every pinned third-party image digest matches images.lock.yaml", SeverityCritical,
		checkImagesCrossRef(lock, refs), fmt.Sprintf("%d referenced image digests match images.lock.yaml", len(refs)))
	addP("sec-images-lock-used", "Every images.lock.yaml entry is used or marked indirect", SeverityMedium,
		checkImagesLockUsed(lock, refs), "all lock entries referenced or explicitly marked indirect")
	addP("sec-artifacts-lock-crossref", "Dockerfile ARG *_VERSION/*_SHA256 pairs match artifacts.lock.yaml", SeverityHigh,
		checkArtifactsCrossRef(r), "Dockerfile artifact pins match artifacts.lock.yaml")

	// 32-41. Factory Housekeeper (ADR-0013 §7): opt-in compose profile, always validated statically.
	addHK := func(id, title string, sev Severity, problems []string, okMsg string) {
		if !cmpParsed {
			problems = append(problems, "hub/compose.yaml missing or invalid")
		}
		addP(id, title, sev, problems, okMsg)
	}
	addHK("sec-hk-broker-profile", "Housekeeper broker profile is one-shot runsc, cap_drop ALL, read-only, non-root, mount-free and credential-free", SeverityCritical,
		checkHousekeeperBrokerProfile(r), "housekeeper broker policy: runsc, cap_drop ALL, read-only rootfs, non-root, no mounts or docker.sock, env allowlist without LLM/Telegram names")
	addHK("sec-hk-runner-image", "Housekeeper runner and hub images are digest-pinned, built by the Hub image workflow and consistent with self-built images", SeverityCritical,
		checkHousekeeperRunnerImage(r, services, lock), "housekeeper images pinned by env digest, broker runs the pulled image, Dockerfiles pinned and non-root, omp matches artifacts.lock.yaml, both in the hub-images matrix")
	addHK("sec-hk-secret-scope", "Housekeeper secrets stay in their own profile and service (Telegram: poller; forge+agent: scheduler; LLM key: gateway only)", SeverityCritical,
		checkHousekeeperSecretScope(r, services), "Telegram only in the poller, forge and agent tokens only in the scheduler, LLM key only in the housekeeper gateway, no age/session secret in any housekeeper profile")
	addHK("sec-hk-network-egress", "Housekeeper networks are internal and the runner egress allowlist holds only the forge and registries (no private, CGNAT, link-local or metadata)", SeverityCritical,
		checkHousekeeperNetwork(r, cmpDoc), "housekeeper-net/-ops-net internal with exact members, runner on housekeeper-net only, expected-host egress allowlist, single-route gateway")
	addHK("sec-hk-api-unpublished", "Housekeeper defect API is not published on Caddy, the Tailnet or any host port", SeverityCritical,
		checkHousekeeperAPIExposure(r, services), "no housekeeper service publishes a port; Caddy, Headscale ACL and Komodo do not reference it")
	addHK("sec-hk-service-hardening", "Housekeeper services are opt-in, read-only, cap_drop ALL, Docker-free, and the API mounts only its own state volume", SeverityCritical,
		checkHousekeeperHardening(r, cmpDoc), "housekeeper services hardened; defect API on its own volume, no hermes-home or docker.sock")
	addHK("sec-hk-scheduler-admission", "Housekeeper scheduler reads no agent-supplied limit and a refused admission creates no container", SeverityHigh,
		checkHousekeeperScheduler(r, services), "broker run request is run id, defect id and allowlisted env only; scheduler env comes from its own config; start sits behind the admission refusal")
	addP("sec-hk-no-hermes-profile", "No Hermes profile or plugin exists for the housekeeper", SeverityHigh,
		checkHousekeeperNoHermesProfile(r), "factory profiles.yaml, plugins.yaml and profile directories reference no housekeeper")
	addHK("sec-hk-docker-sock-holders", "docker.sock is held only by sandbox-broker and komodo-periphery", SeverityCritical,
		checkHousekeeperDockerSock(services), "only sandbox-broker and komodo-periphery reach the Docker API")
	addHK("sec-hk-hermes-boundary", "Hermes holds no housekeeper secret but the writer token and the GitHub-free allowlists stay GitHub-free", SeverityHigh,
		checkHousekeeperHermesBoundary(r, services), "Hermes has only the writer token, joins no housekeeper network or volume; Hermes and sandbox allowlists are GitHub-free")

	return summarize("static", repoDir, findings)
}

func containsAny(items []string, substrs ...string) bool {
	for _, it := range items {
		for _, sub := range substrs {
			if strings.Contains(it, sub) {
				return true
			}
		}
	}
	return false
}

// gitTracked returns the set of files git tracks in repoDir, or nil when repoDir is not a git work tree (or git is
// missing), in which case every file counts as committed.
func gitTracked(repoDir string) map[string]bool {
	out, err := exec.Command("git", "-C", repoDir, "ls-files", "-z").Output()
	if err != nil {
		return nil
	}
	set := map[string]bool{}
	for _, name := range strings.Split(string(out), "\x00") {
		if name != "" {
			set[name] = true
		}
	}
	return set
}

// scanRepoTrees looks for plaintext keys in every file under repoDir, but for personal identifiers only in files
// that can be committed: generated, gitignored files (terraform.tfvars, .sops.yaml written by `aitown configure`)
// legitimately hold the operator's own domain and never leave the workstation.
func scanRepoTrees(repoDir string) (secretFiles, personalFiles []string) {
	tracked := gitTracked(repoDir)
	skipDirs := map[string]bool{
		".git": true, ".venv": true, ".terraform": true,
		".pytest_cache": true, "__pycache__": true, "bin": true,
		"node_modules": true,
	}
	_ = filepath.WalkDir(repoDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		info, stErr := d.Info()
		if stErr != nil || info.Size() > 1<<20 {
			return nil
		}
		rel, _ := filepath.Rel(repoDir, path)
		if filepath.ToSlash(rel) == "internal/security/static.go" || filepath.ToSlash(rel) == "internal/security/security_test.go" {
			return nil
		}
		raw, rErr := os.ReadFile(path)
		if rErr != nil {
			return nil
		}
		txt := string(raw)
		if ageSecretRE.MatchString(txt) || privateKeyHeaderRE.MatchString(txt) {
			secretFiles = append(secretFiles, rel)
		}
		if tracked != nil && !tracked[filepath.ToSlash(rel)] {
			return nil
		}
		for _, lit := range leakLiterals {
			if strings.Contains(txt, lit) {
				personalFiles = append(personalFiles, rel+"("+lit+")")
				break
			}
		}
		return nil
	})
	return secretFiles, personalFiles
}
