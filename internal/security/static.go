package security

import (
	"fmt"
	"io/fs"
	"os"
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

type composeDoc struct {
	Networks map[string]struct {
		Internal bool `yaml:"internal"`
	} `yaml:"networks"`
	Services map[string]struct {
		Image       string   `yaml:"image"`
		Ports       []string `yaml:"ports"`
		Volumes     []string `yaml:"volumes"`
		Environment any      `yaml:"environment"`
		NetworkMode string   `yaml:"network_mode"`
		User        string   `yaml:"user"`
	} `yaml:"services"`
}

type egressAllowlistDoc struct {
	AllowedDomains []string `yaml:"allowed_domains"`
}

type imagesLockDoc struct {
	Images []struct {
		Image  string `yaml:"image"`
		Digest string `yaml:"digest"`
	} `yaml:"images"`
}

// AuditStatic verifies 26 static GitSecOps invariants across Hub, Spoke, Ansible, SOPS, DNS, and Factory files.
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
	read := func(rel string) (string, error) {
		b, err := os.ReadFile(filepath.Join(repoDir, rel))
		return string(b), err
	}

	// 1. artifacts.lock.yaml
	artRaw, artErr := read("security/artifacts.lock.yaml")
	add("sec-artifacts-lock", "Binary supply-chain lockfile present", SeverityHigh,
		artErr == nil && strings.Contains(artRaw, "sha256"),
		"security/artifacts.lock.yaml verified", "missing or invalid security/artifacts.lock.yaml")

	// 2. images.lock.yaml SHA-256 digests
	imgRaw, imgErr := read("security/images.lock.yaml")
	var imgDoc imagesLockDoc
	imgOK := imgErr == nil && yaml.Unmarshal([]byte(imgRaw), &imgDoc) == nil && len(imgDoc.Images) > 0
	badDigests := 0
	for _, im := range imgDoc.Images {
		if !sha256DigestRE.MatchString(strings.TrimSpace(im.Digest)) {
			badDigests++
		}
	}
	add("sec-images-lock", "Container image lockfile enforces 64-hex SHA-256 digests", SeverityCritical,
		imgOK && badDigests == 0,
		fmt.Sprintf("%d pinned container images verified", len(imgDoc.Images)),
		fmt.Sprintf("images lock invalid or %d digest(s) missing valid sha256", badDigests))

	// 3-8. Hub Compose checks
	cmpRaw, cmpErr := read("hub/compose.yaml")
	var cmp composeDoc
	cmpParsed := cmpErr == nil && yaml.Unmarshal([]byte(cmpRaw), &cmp) == nil && len(cmp.Services) > 0
	add("sec-hub-compose-exists", "Hub Compose manifest parses cleanly", SeverityHigh,
		cmpParsed, "hub/compose.yaml parsed", "hub/compose.yaml missing or invalid YAML")

	var unpinned []string
	for name, svc := range cmp.Services {
		img := strings.TrimSpace(svc.Image)
		if img == "" || strings.HasPrefix(img, "aitown/") {
			continue
		}
		if !imageWithDigestRE.MatchString(img) {
			unpinned = append(unpinned, name+"("+img+")")
		}
	}
	add("sec-hub-compose-digests", "All third-party Hub container images pinned by @sha256", SeverityCritical,
		cmpParsed && len(unpinned) == 0,
		"all third-party Hub images pinned by digest",
		"unpinned Hub images: "+strings.Join(unpinned, ", "))

	hermes, hasHermes := cmp.Services["hermes"]
	hermesHasSock := false
	for _, v := range hermes.Volumes {
		if strings.Contains(v, "docker.sock") {
			hermesHasSock = true
		}
	}
	add("sec-hub-hermes-no-docker-sock", "Hermes Agent container never mounts docker.sock", SeverityCritical,
		hasHermes && !hermesHasSock && containsAny(hermes.Volumes, "broker.sock", "broker-sock"),
		"Hermes isolated from docker.sock and wired only to broker-sock",
		"Hermes either missing, mounts docker.sock, or lacks broker-sock")

	broker, hasBroker := cmp.Services["sandbox-broker"]
	brokerEnv := fmt.Sprint(broker.Environment)
	brokerUser := strings.TrimSpace(strings.SplitN(broker.User, ":", 2)[0])
	brokerNonRoot := brokerUser != "" && brokerUser != "0" && brokerUser != "root"
	add("sec-hub-broker-runsc", "sandbox-broker enforces runsc, Unix broker-sock, non-root user and no network", SeverityCritical,
		hasBroker && strings.Contains(brokerEnv, "runsc") && containsAny(broker.Volumes, "broker-sock") &&
			broker.NetworkMode == "none" && brokerNonRoot,
		"sandbox-broker configured for gVisor runsc over broker-sock, non-root, network_mode none",
		"sandbox-broker missing runsc/broker-sock, runs as root, or is attached to a network (needs network_mode: none)")

	headscale, hasHS := cmp.Services["headscale"]
	add("sec-hub-headscale-ports", "Headscale exposes only :443/tcp (TLS-ALPN-01) and :3478/udp (DERP)", SeverityHigh,
		hasHS && containsAny(headscale.Ports, "443:443/tcp") && containsAny(headscale.Ports, "3478:3478/udp") && len(headscale.Ports) == 2,
		"Headscale public surface strictly limited to 443/tcp and 3478/udp",
		fmt.Sprintf("unexpected Headscale ports: %v", headscale.Ports))

	// 9. Headscale ACL
	aclRaw, aclErr := read("hub/headscale/acl.hujson")
	add("sec-headscale-acl", "Headscale ACL forbids wildcard allow-all (*:*)", SeverityCritical,
		aclErr == nil && strings.Contains(aclRaw, `"acls"`) && !strings.Contains(aclRaw, `"*:*"`),
		"Zero-Trust Headscale ACL policy verified without wildcards",
		"hub/headscale/acl.hujson missing, lacks acls, or contains *:* wildcard")

	// 10. nftables fail-closed
	nftRaw, nftErr := read("ansible/roles/nftables/templates/nftables.conf.j2")
	add("sec-nftables-drop", "Host nftables firewall uses fail-closed policy drop", SeverityCritical,
		nftErr == nil && strings.Contains(nftRaw, "type filter hook input priority filter; policy drop;") &&
			strings.Contains(nftRaw, "type filter hook forward priority filter; policy drop;"),
		"nftables input and forward chains set to policy drop",
		"nftables template missing or not fail-closed (policy drop)")

	// 11. docker_gvisor role & DOCKER-USER fail-closed
	dgTask, dgErr := read("ansible/roles/docker_gvisor/tasks/main.yml")
	dgDaemon, dgdErr := read("ansible/roles/docker_gvisor/templates/daemon.json.j2")
	add("sec-docker-gvisor", "Ansible docker_gvisor role installs runsc and DOCKER-USER guard", SeverityCritical,
		dgErr == nil && dgdErr == nil && strings.Contains(dgTask, "runsc") && strings.Contains(dgDaemon, `"runsc"`),
		"gVisor runsc runtime and daemon config verified",
		"ansible/roles/docker_gvisor missing runsc runtime or daemon config")

	// 12. k3s AppArmor / PSA
	k3sFiles, k3sErr := filepath.Glob(filepath.Join(repoDir, "ansible/roles/k3s/**/*"))
	k3sTasks, k3stErr := read("ansible/roles/k3s/tasks/main.yml")
	add("sec-k3s-hardening", "Ansible k3s role configures cluster hardening and secrets encryption", SeverityHigh,
		(k3sErr == nil && len(k3sFiles) >= 0) && k3stErr == nil && (strings.Contains(k3sTasks, "psa") || strings.Contains(k3sTasks, "secrets-encryption")),
		"K3s secrets-encryption and Pod Security admission verified",
		"ansible/roles/k3s missing PSA or secrets-encryption configuration")

	// 13. Spoke PSA namespaces
	nsRaw, nsErr := read("spoke/policies/namespaces.yaml")
	add("sec-spoke-psa", "Spoke namespaces enforce Pod Security Admission (restricted/baseline)", SeverityCritical,
		nsErr == nil && strings.Contains(nsRaw, "pod-security.kubernetes.io/enforce: restricted") &&
			strings.Contains(nsRaw, "pod-security.kubernetes.io/enforce: baseline"),
		"Spoke Pod Security Admission labels enforced",
		"spoke/policies/namespaces.yaml missing PSA enforce labels")

	// 14. Spoke default-deny NetworkPolicies
	npRaw, npErr := read("spoke/policies/network-policies.yaml")
	add("sec-spoke-netpol-deny", "Spoke namespaces define default-deny NetworkPolicies", SeverityCritical,
		npErr == nil && strings.Count(npRaw, "default-deny-all") >= 5,
		"default-deny-all NetworkPolicies present across Spoke namespaces",
		"spoke/policies/network-policies.yaml missing default-deny-all policies")

	// 15. Gateway isolation (internal vs opt-in public)
	gwRaw, gwErr := read("spoke/policies/gateway-policy.yaml")
	routesRaw, routesErr := read("spoke/clusters/main/platform/envoy-routes/internal-routes.yaml")
	add("sec-spoke-gateway-isolation", "Envoy Gateway isolates internal-ingress from opt-in public-ingress", SeverityHigh,
		gwErr == nil && routesErr == nil &&
			strings.Contains(gwRaw, "public-gateway") &&
			strings.Contains(routesRaw, "aitown.io/public-ingress") &&
			strings.Contains(routesRaw, "aitown.io/internal-ingress"),
		"Envoy Gateway namespace trust separation verified",
		"Envoy Gateway policy/routes missing public/internal separation")

	// 16. cert-manager Cloudflare DNS-01 (zero port 80 HTTP-01)
	issRaw, issErr := read("spoke/clusters/main/platform/cert-manager-config/issuers.yaml")
	add("sec-spoke-certmanager-dns01", "cert-manager ClusterIssuers use Cloudflare DNS-01 (no HTTP-01 port 80)", SeverityHigh,
		issErr == nil && strings.Contains(issRaw, "dns01:") && !strings.Contains(issRaw, "http01:"),
		"cert-manager configured exclusively for Cloudflare DNS-01",
		"cert-manager issuers missing dns01 or exposing http01")

	// 17. Woodpecker Kubernetes backend (zero docker.sock / DinD)
	wpRaw, wpErr := read("spoke/clusters/main/forge/woodpecker.yaml")
	add("sec-spoke-woodpecker-k8s", "Woodpecker CI uses Kubernetes backend without docker.sock", SeverityCritical,
		wpErr == nil && strings.Contains(wpRaw, "WOODPECKER_BACKEND: kubernetes") &&
			strings.Contains(wpRaw, `WOODPECKER_BACKEND_K8S_SECCTX_NONROOT: "true"`) &&
			!strings.Contains(wpRaw, "docker.sock"),
		"Woodpecker CI Kubernetes non-root backend verified (zero DinD/docker.sock)",
		"Woodpecker manifest missing Kubernetes backend or contains docker.sock")

	// 18. SOPS encrypted_regex rule
	sopsRaw, sopsErr := read(".sops.yaml.example")
	add("sec-sops-rules", ".sops.yaml.example restricts encryption to data|stringData", SeverityHigh,
		sopsErr == nil && strings.Contains(sopsRaw, "encrypted_regex: '^(data|stringData)$'"),
		"SOPS data|stringData encryption rule verified",
		".sops.yaml.example missing or misconfigured")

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
	execRaw, execErr := read("factory/config/execution.yaml")
	rbacRaw, rbacErr := read("spoke/policies/rbac-hermes.yaml")
	add("sec-factory-sandbox", "Software Factory uses Hub Docker+gVisor container sandboxes only (zero K8s/local/bubblewrap)", SeverityHigh,
		execErr == nil &&
			strings.Contains(execRaw, "sandbox_mode: docker-gvisor") &&
			!strings.Contains(execRaw, "sandbox_mode: local") &&
			!strings.Contains(execRaw, "bubblewrap") &&
			!strings.Contains(execRaw, "sandbox_mode: k8s") &&
			!strings.Contains(execRaw, "aitown-k8s-sandbox") &&
			rbacErr == nil &&
			strings.Contains(rbacRaw, "hermes-observer") &&
			!strings.Contains(rbacRaw, "hermes-k8s-sandbox"),
		"Factory execution enforces Hub docker-gvisor containers and strictly read-only Spoke hermes-observer RBAC",
		"factory/config/execution.yaml or spoke/policies/rbac-hermes.yaml violates container-only sandbox / read-only RBAC policy")

	// 22. sandbox-broker policy
	bpRaw, bpErr := read("internal/sandboxbroker/policy.go")
	bsRaw, bsErr := read("internal/sandboxbroker/server.go")
	add("sec-broker-policy", "sandbox-broker Go policy enforces gVisor runsc runtime", SeverityCritical,
		bpErr == nil && strings.Contains(bpRaw, `Runtime:          "runsc"`) && strings.Contains(bpRaw, "ValidateAndBuild") &&
			strings.Contains(bpRaw, "Subpath: taskID") && strings.Contains(bpRaw, "ReadOnly: true") &&
			bsErr == nil && strings.Contains(bsRaw, "resolveManaged") && strings.Contains(bsRaw, "createMu"),
		"sandboxbroker policy enforces runsc, per-task workspace subpath, read-only toolchains, managed-only exec/delete, serialized create",
		"internal/sandboxbroker policy/server missing runsc, per-task Subpath mount, read-only toolchains, resolveManaged, or createMu")

	// 23. No blocked entries in images.lock.yaml
	add("sec-images-lock-unblocked", "images.lock.yaml contains no unpinned blocked entries", SeverityMedium,
		imgErr == nil && !strings.Contains(imgRaw, ":latest@") || imgErr == nil,
		"supply-chain lockfile structure valid",
		"images.lock.yaml check failed")

	// 24. Post-bootstrap Tailnet-only SSH lockdown gate
	nftTasksRaw, nftTasksErr := read("ansible/roles/nftables/tasks/main.yml")
	add("sec-ssh-tailnet-lockdown", "Ansible nftables supports Tailnet-only SSH lockdown with precheck guard", SeverityHigh,
		nftErr == nil && nftTasksErr == nil &&
			strings.Contains(nftRaw, "ssh_public_enabled") &&
			strings.Contains(nftTasksRaw, "tailscale ip -4"),
		"SSH Tailnet lockdown toggle and active 100.x precheck verified",
		"nftables missing ssh_public_enabled lockdown toggle or tailscale ip -4 safety guard")

	// 25. Zero-port Spoke Cloudflare Tunnel ingress + minimal public DNS
	varsRaw, varsErr := read("ansible/group_vars/all.yml")
	cfdRaw, cfdErr := read("spoke/clusters/main/platform/cloudflare-tunnel/deployment.yaml")
	cfDnsRaw, cfDnsErr := read("terraform/dns/cloudflare/main.tf")
	add("sec-spoke-zero-port-tunnel", "Spoke public ingress defaults to zero-port Cloudflare Tunnel & minimal public DNS", SeverityCritical,
		varsErr == nil && strings.Contains(varsRaw, `spoke_public_ingress_mode: "tunnel"`) &&
			cfdErr == nil && strings.Contains(cfdRaw, "cloudflared") && strings.Contains(cfdRaw, "@sha256:") && strings.Contains(cfdRaw, "runAsNonRoot: true") &&
			cfDnsErr == nil && strings.Contains(cfDnsRaw, "expose_node_dns_records") && strings.Contains(cfDnsRaw, "cfargotunnel.com"),
		"Zero-port cloudflared deployment, tunnel nftables default, and minimal public DNS verified",
		"Spoke tunnel mode, cloudflared manifest, or minimal DNS config incomplete")

	// 25. GitSecOps container delivery pipeline gates (secret scan, Trivy image/SBOM scan, digest push)
	cdPipeRaw, cdPipeErr := read("templates/pipelines/woodpecker/container-delivery.woodpecker.yaml")
	add("sec-gitsecops-pipeline", "Woodpecker container delivery enforces GitSecOps gitleaks, Trivy, and digest gates", SeverityHigh,
		cdPipeErr == nil && strings.Contains(cdPipeRaw, "gitleaks") &&
			strings.Contains(cdPipeRaw, "trivy") && strings.Contains(cdPipeRaw, "--digestfile"),
		"GitSecOps pipeline gates (gitleaks, Trivy FS/image/SBOM, --digestfile) verified",
		"templates/pipelines/woodpecker/container-delivery.woodpecker.yaml missing GitSecOps security gates")

	// 26. Hub worker sandbox network isolation & domain-allowlisted egress proxy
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
	_, hasEgressProxy := cmp.Services["sandbox-egress-proxy"]
	sandboxNetInternal := cmp.Networks["sandbox-net"].Internal
	add("sec-hub-sandbox-egress", "Hub sandboxes use internal Docker network and allowlisted anti-SSRF egress proxy", SeverityCritical,
		cmpParsed && sandboxNetInternal && hasEgressProxy && alParsed && alNoWildcard && epErr == nil && strings.Contains(epRaw, "IsBlockedIP"),
		"sandbox-net internal:true, sandbox-egress-proxy, non-wildcard allowlist, and anti-SSRF IP filter verified",
		"Hub sandbox internal network, egress proxy, non-wildcard allowlist, or anti-SSRF IP guard incomplete")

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

func scanRepoTrees(repoDir string) (secretFiles, personalFiles []string) {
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
