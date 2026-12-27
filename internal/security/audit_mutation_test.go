package security

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

const fixtureDir = "testdata/valid"

// copyFixture copies the minimal valid fixture repository into a fresh temp dir.
func copyFixture(t *testing.T) string {
	t.Helper()
	dst := t.TempDir()
	copyDir(t, fixtureDir, dst)
	copyDir(t, filepath.Join("..", "..", "templates", "pipelines"), filepath.Join(dst, "templates", "pipelines"))
	return dst
}

func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o750)
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		return os.WriteFile(target, b, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
}

type edit struct {
	file, old, new string
	all            bool
	regex          bool
}

func applyEdit(t *testing.T, dir string, e edit) {
	t.Helper()
	p := filepath.Join(dir, e.file)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if e.regex {
		re := regexp.MustCompile(e.old)
		loc := re.FindStringIndex(s)
		if loc == nil {
			t.Fatalf("mutation regex %q not found in %s", e.old, e.file)
		}
		s = s[:loc[0]] + re.ReplaceAllString(s[loc[0]:loc[1]], e.new) + s[loc[1]:]
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	if !strings.Contains(s, e.old) {
		t.Fatalf("mutation anchor %q not found in %s", e.old, e.file)
	}
	n := 1
	if e.all {
		n = -1
	}
	if err := os.WriteFile(p, []byte(strings.Replace(s, e.old, e.new, n)), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func failedIDs(rep AuditReport) []string {
	var ids []string
	for _, f := range rep.Findings {
		if f.Status == StatusFail {
			ids = append(ids, f.ID)
		}
	}
	sort.Strings(ids)
	return ids
}

const (
	otherDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	headscale   = "sha256:8833f828b414c0907b7e5c71da76473216fe17cce0818a166b536ec552c0903f"
)

type mutation struct {
	name  string
	id    string   // check that must fail
	also  []string // unavoidable cascade failures (documented per case)
	edits []edit
	extra func(t *testing.T, dir string)
}

func mutations() []mutation {
	// Match the SCA step independently of scanner version and digest.
	const scaWhen = `(  - name: sca
    image: [^\n]+
    backend_options: \*nonroot
    when:
)      status: \[success, failure\]`

	composeAll := []string{"sec-hub-hermes-no-docker-sock", "sec-hub-broker-runsc", "sec-hub-headscale-ports", "sec-hub-sandbox-egress", "sec-hub-compose-digests", "sec-images-lock-used", "sec-hub-hermes-credential-boundary"}
	ageKey := "AGE-SECRET-KEY-" + "1" + strings.Repeat("A", 30)
	return []mutation{
		{name: "malformed artifact checksum", id: "sec-artifacts-lock",
			edits: []edit{{file: "security/artifacts.lock.yaml", old: `sha256: "46177d4c99440b4c0311b67233823a8e8a2fc09693f6c89af1a7161e152fbfad"`, new: `sha256: "nothex"`}}},
		{name: "housekeeper aitown-hk joins docker group", id: "sec-hub-housekeeper-isolation",
			edits: []edit{{file: "ansible/roles/hub_ops/tasks/housekeeper.yml", old: "groups: []", new: "groups: [docker]"}}},
		{name: "artifacts lock without artifacts", id: "sec-artifacts-lock", also: []string{"sec-hub-housekeeper-isolation"}, extra: func(t *testing.T, d string) { writeFile(t, d, "security/artifacts.lock.yaml", "artifacts: []\n") }},
		{name: "invalid image digest", id: "sec-images-lock",
			edits: []edit{{file: "security/images.lock.yaml", old: "sha256:aed7274ed7007d8be144253978807453391d2b8b3a634ef9a6eb4e720f866239", new: "sha256:short"}}},
		{name: "broken compose yaml", id: "sec-hub-compose-exists", also: composeAll,
			extra: func(t *testing.T, d string) { writeFile(t, d, "hub/compose.yaml", "services: [unterminated\n") }},
		{name: "third-party image by tag only", id: "sec-hub-compose-digests",
			edits: []edit{{file: "hub/compose.yaml", old: "ghcr.io/caddybuilds/caddy-cloudflare:2.10.0-alpine@sha256:7f58fd7dfe381b17edbac0fdbab88d97f3429e44533cfdf01828bee681dc7d93", new: "ghcr.io/caddybuilds/caddy-cloudflare:2.10.0-alpine"}}},
		{name: "self-built image with a tag instead of an env digest", id: "sec-hub-compose-digests",
			edits: []edit{{file: "hub/compose.yaml", old: "${AITOWN_IMAGE_PREFIX:?set AITOWN_IMAGE_PREFIX}/aitown-hermes@${AITOWN_HERMES_DIGEST:?set digest}", new: "ghcr.io/example-owner/aitown-hermes:1.0.0"}}},
		{name: "self-built image with an optional env digest", id: "sec-hub-compose-digests",
			edits: []edit{{file: "hub/compose.yaml", old: "${AITOWN_HERMES_DIGEST:?set digest}", new: "${AITOWN_HERMES_DIGEST:-sha256:0000000000000000000000000000000000000000000000000000000000000000}"}}},
		{name: "self-built image using the wrong digest variable", id: "sec-hub-compose-digests",
			edits: []edit{{file: "hub/compose.yaml", old: "${AITOWN_HERMES_DIGEST:?set digest}", new: "${AITOWN_BROKER_DIGEST:?set digest}"}}},
		{name: "build key back in compose", id: "sec-hub-compose-digests",
			edits: []edit{{file: "hub/compose.yaml", old: "  hermes:\n", new: "  hermes:\n    build:\n      context: ..\n      dockerfile: hub/images/hermes/Dockerfile\n"}}},
		{name: "malformed digest in .env.example", id: "sec-hub-compose-digests",
			edits: []edit{{file: "hub/.env.example", old: "AITOWN_HERMES_DIGEST=sha256:0000000000000000000000000000000000000000000000000000000000000000", new: "AITOWN_HERMES_DIGEST=sha256:abc"}}},
		{name: "missing digest variable in .env.example", id: "sec-hub-compose-digests",
			edits: []edit{{file: "hub/.env.example", old: "AITOWN_HERMES_DIGEST=sha256:0000000000000000000000000000000000000000000000000000000000000000\n", new: ""}}},
		{name: "Dockerfile FROM not pinned by digest", id: "sec-images-lock-crossref",
			edits: []edit{{file: "hub/images/sandbox-base/Dockerfile", old: "debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e", new: "debian:bookworm-slim"}}},
		{name: "hermes mounts docker.sock", id: "sec-hub-hermes-no-docker-sock",
			edits: []edit{{file: "hub/compose.yaml", old: "      - ../factory:/opt/aitown/factory:ro", new: "      - /var/run/docker.sock:/var/run/docker.sock\n      - ../factory:/opt/aitown/factory:ro"}}},
		{name: "hermes long-form docker.sock bind", id: "sec-hub-hermes-no-docker-sock",
			edits: []edit{{file: "hub/compose.yaml", old: "      - ../factory:/opt/aitown/factory:ro", new: "      - type: bind\n        source: /var/run/docker.sock\n        target: /var/run/docker.sock\n      - ../factory:/opt/aitown/factory:ro"}}},
		{name: "monitoring service mounts docker.sock", id: "sec-hub-hermes-no-docker-sock", also: []string{"sec-images-lock-crossref"},
			edits: []edit{{file: "hub/compose.yaml", old: "  hermes:\n", new: "  vmagent:\n    image: docker.io/victoriametrics/vmagent:v1.120.0@sha256:9061bf157f8541102d4352c963a726cb6a666c947da0d143e02e5d997dfd187f\n    volumes:\n      - /var/run/docker.sock:/var/run/docker.sock:ro\n  hermes:\n"}}},
		{name: "monitoring service binds the host root", id: "sec-hub-hermes-no-docker-sock", also: []string{"sec-images-lock-crossref"},
			edits: []edit{{file: "hub/compose.yaml", old: "  hermes:\n", new: "  node-exporter:\n    image: quay.io/prometheus/node-exporter:v1.9.1@sha256:d00a542e409ee618a4edc67da14dd48c5da66726bbd5537ab2af9c1dfc442c8a\n    volumes:\n      - /:/host:ro\n  hermes:\n"}}},
		{name: "backup service gets DOCKER_HOST", id: "sec-hub-hermes-no-docker-sock", also: []string{"sec-images-lock-crossref"},
			edits: []edit{{file: "hub/compose.yaml", old: "  hermes:\n", new: "  backup:\n    image: docker.io/restic/restic:0.18.1@sha256:39d9072fb5651c80d75c7a811612eb60b4c06b32ffe87c2e9f3c7222e1797e76\n    environment:\n      DOCKER_HOST: tcp://x:2375\n  hermes:\n"}}},
		{name: "broker runtime runc", id: "sec-hub-broker-runsc",
			edits: []edit{{file: "hub/compose.yaml", old: "BROKER_RUNTIME: runsc", new: "BROKER_RUNTIME: runc"}}},
		{name: "broker runs as root", id: "sec-hub-broker-runsc",
			edits: []edit{{file: "hub/compose.yaml", old: `user: "1000:1000"`, new: `user: "0:0"`}}},
		{name: "broker attached to network", id: "sec-hub-broker-runsc",
			edits: []edit{{file: "hub/compose.yaml", old: "network_mode: none", new: "networks: [sandbox-net]"}}},
		{name: "headscale extra published port", id: "sec-hub-headscale-ports",
			edits: []edit{{file: "hub/compose.yaml", old: `      - "${HUB_PUBLIC_IP:-203.0.113.10}:3478:3478/udp"`, new: `      - "${HUB_PUBLIC_IP:-203.0.113.10}:3478:3478/udp"` + "\n      - \"8080:8080/tcp\""}}},
		{name: "wildcard ACL dst", id: "sec-headscale-acl",
			edits: []edit{{file: "hub/headscale/acl.hujson", old: `"dst": ["tag:hub:22,443"]`, new: `"dst": ["*:*"]`}}},
		{name: "wildcard ACL src", id: "sec-headscale-acl",
			edits: []edit{{file: "hub/headscale/acl.hujson", old: `"src": ["tag:workstation"],
      "dst": ["tag:hub:22,443"]`, new: `"src": ["*"],
      "dst": ["tag:hub:22,443"]`}}},
		{name: "ACL wildcard only in comment is fine to ignore but acls removed", id: "sec-headscale-acl",
			extra: func(t *testing.T, d string) {
				writeFile(t, d, "hub/headscale/acl.hujson", "{ \"tagOwners\": {} } // acls\n")
			}},
		{name: "input chain policy accept", id: "sec-nftables-drop",
			edits: []edit{{file: "ansible/roles/nftables/templates/nftables.conf.j2", old: "hook input priority filter; policy drop;", new: "hook input priority filter; policy accept;"}}},
		{name: "forward chain policy removed", id: "sec-nftables-drop",
			edits: []edit{{file: "ansible/roles/nftables/templates/nftables.conf.j2", old: "hook forward priority filter; policy drop;", new: "hook forward priority filter;"}}},
		{name: "policy drop only in comment", id: "sec-nftables-drop",
			edits: []edit{{file: "ansible/roles/nftables/templates/nftables.conf.j2", old: "type filter hook forward priority filter; policy drop;", new: "type filter hook forward priority filter; policy accept; # policy drop;"}}},
		{name: "daemon without runsc path", id: "sec-docker-gvisor",
			edits: []edit{{file: "ansible/roles/docker_gvisor/templates/daemon.json.j2", old: `"/usr/bin/runsc"`, new: `""`}}},
		{name: "DOCKER-USER guard removed", id: "sec-docker-gvisor",
			edits: []edit{{file: "ansible/roles/docker_gvisor/tasks/main.yml", old: "DOCKER-USER", new: "OTHER", all: true}}},
		{name: "k3s without secrets encryption", id: "sec-k3s-hardening",
			edits: []edit{{file: "ansible/roles/k3s/tasks/main.yml", old: "      --secrets-encryption\n", new: ""}}},
		{name: "k3s without PSA admission config", id: "sec-k3s-hardening",
			edits: []edit{{file: "ansible/roles/k3s/tasks/main.yml", old: "      --kube-apiserver-arg=admission-control-config-file=/etc/rancher/k3s/psa-config.yaml\n", new: ""}}},
		{name: "k3s PSA default privileged", id: "sec-k3s-hardening",
			edits: []edit{{file: "ansible/roles/k3s/templates/psa-config.yaml.j2", old: `enforce: "baseline"`, new: `enforce: "privileged"`}}},
		{name: "ci namespace downgraded to baseline", id: "sec-spoke-psa",
			edits: []edit{{file: "spoke/policies/namespaces.yaml", old: "  name: ci\n  labels:\n    aitown.io/internal-ingress: \"allowed\"\n    pod-security.kubernetes.io/enforce: restricted", new: "  name: ci\n  labels:\n    aitown.io/internal-ingress: \"allowed\"\n    pod-security.kubernetes.io/enforce: baseline"}}},
		{name: "namespace without enforce label", id: "sec-spoke-psa",
			edits: []edit{{file: "spoke/policies/namespaces.yaml", old: "  name: monitoring\n  labels:\n    aitown.io/internal-ingress: \"allowed\"\n    pod-security.kubernetes.io/enforce: baseline", new: "  name: monitoring\n  labels:\n    aitown.io/internal-ingress: \"allowed\""}}},
		{name: "new product namespace not restricted", id: "sec-spoke-psa", also: []string{"sec-spoke-netpol-deny", "sec-spoke-gitops-admission"},
			extra: func(t *testing.T, d string) {
				writeFile(t, d, "spoke/clusters/main/products/extra.yaml", "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: product-extra\n  labels:\n    pod-security.kubernetes.io/enforce: baseline\n")
			}},
		{name: "argo destination namespace without Namespace manifest", id: "sec-spoke-psa",
			edits: []edit{{file: "spoke/clusters/main/forge/woodpecker.yaml", old: "    namespace: ci\n  syncPolicy", new: "    namespace: ci-unmanaged\n  syncPolicy"}}},
		{name: "ci-build baseline without audit/warn restricted", id: "sec-spoke-psa",
			extra: func(t *testing.T, d string) {
				writeFile(t, d, "spoke/clusters/main/ci-build.yaml", ciBuildFiles("baseline", "baseline", "privileged", ciBuildPolicy))
			}},
		{name: "ci-build baseline without hardening policy", id: "sec-spoke-psa",
			extra: func(t *testing.T, d string) {
				writeFile(t, d, "spoke/clusters/main/ci-build.yaml", ciBuildFiles("baseline", "restricted", "restricted", ""))
			}},
		{name: "ci-build hardening policy without Localhost seccomp", id: "sec-spoke-psa",
			extra: func(t *testing.T, d string) {
				writeFile(t, d, "spoke/clusters/main/ci-build.yaml", ciBuildFiles("baseline", "restricted", "restricted", strings.Replace(ciBuildPolicy, "type: \"Localhost\"", "type: \"Unconfined\"", 1)))
			}},
		{name: "ci-build privileged", id: "sec-spoke-psa",
			extra: func(t *testing.T, d string) {
				writeFile(t, d, "spoke/clusters/main/ci-build.yaml", ciBuildFiles("privileged", "restricted", "restricted", ciBuildPolicy))
			}},
		{name: "product onboarding namespace not derived from directory", id: "sec-spoke-psa", also: []string{"sec-spoke-netpol-deny", "sec-spoke-gitops-admission"},
			extra: func(t *testing.T, d string) {
				writeFile(t, d, "spoke/clusters/main/products/demo-prod/onboarding/namespace.yaml", "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: kube-system-shadow\n  labels:\n    pod-security.kubernetes.io/enforce: restricted\n")
			}},
		{name: "namespace declared in product workload directory", id: "sec-spoke-psa", also: []string{"sec-spoke-netpol-deny", "sec-spoke-gitops-admission"},
			extra: func(t *testing.T, d string) {
				writeFile(t, d, "spoke/clusters/main/products/other-x/workload/ns.yaml", "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: product-other-x\n  labels:\n    pod-security.kubernetes.io/enforce: restricted\n")
			}},
		{name: "second woodpecker agent without non-root", id: "sec-spoke-woodpecker-k8s",
			extra: func(t *testing.T, d string) {
				writeFile(t, d, "spoke/clusters/main/forge/woodpecker-build.yaml", fmt.Sprintf(woodpeckerBuildApp, "ci", "pool=steps", ""))
			}},
		{name: "build-pool exception does not cover pool label spoofing", id: "sec-spoke-woodpecker-k8s",
			extra: func(t *testing.T, d string) {
				writeFile(t, d, "spoke/clusters/main/forge/woodpecker-build.yaml", fmt.Sprintf(woodpeckerBuildApp, "ci-build", "pool=steps", ""))
			}},
		{name: "argocd namespace without default-deny", id: "sec-spoke-netpol-deny",
			edits: []edit{{file: "spoke/policies/network-policies.yaml", old: "  namespace: argocd\nspec:", new: "  namespace: argocd-unmanaged\nspec:"}}},
		{name: "gateway-system namespace without default-deny", id: "sec-spoke-netpol-deny",
			edits: []edit{{file: "spoke/policies/network-policies.yaml", old: "  namespace: gateway-system\nspec:", new: "  namespace: gateway-system-unmanaged\nspec:"}}},
		{name: "cert-manager namespace without default-deny", id: "sec-spoke-netpol-deny",
			edits: []edit{{file: "spoke/policies/network-policies.yaml", old: "  namespace: cert-manager\nspec:", new: "  namespace: cert-manager-unmanaged\nspec:"}}},
		{name: "kyverno namespace without default-deny", id: "sec-spoke-netpol-deny",
			edits: []edit{{file: "spoke/policies/network-policies.yaml", old: "  namespace: kyverno\nspec:", new: "  namespace: kyverno-unmanaged\nspec:"}}},
		{name: "root app back on the default project", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/clusters/main/root-application.yaml", old: "  project: bootstrap\n", new: "  project: default\n"}}},
		{name: "bootstrap project may create cluster resources", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/clusters/main/projects/projects.yaml", old: "  clusterResourceWhitelist: []\n  namespaceResourceWhitelist:\n    - group: argoproj.io\n      kind: Application\n", new: "  clusterResourceWhitelist:\n    - group: rbac.authorization.k8s.io\n      kind: ClusterRoleBinding\n  namespaceResourceWhitelist:\n    - group: argoproj.io\n      kind: Application\n"}}},
		{name: "default project not locked", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/clusters/main/projects/projects.yaml", old: "  description: Locked. Nothing may be deployed through the built-in default project\n  sourceRepos: []\n", new: "  description: Locked. Nothing may be deployed through the built-in default project\n  sourceRepos:\n    - \"https://example.org/x.git\"\n"}}},
		{name: "project source repositories open to any repo", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/clusters/main/projects/projects.yaml", old: "    - https://charts.jetstack.io\n", new: "    - \"*\"\n"}}},
		{name: "platform project with wildcard cluster resources", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/clusters/main/projects/projects.yaml", old: "    - group: apiextensions.k8s.io\n      kind: CustomResourceDefinition\n", new: "    - group: \"*\"\n      kind: \"*\"\n"}}},
		{name: "project destination with wildcard namespace", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/clusters/main/projects/projects.yaml", old: "    - namespace: kyverno\n      server: https://kubernetes.default.svc\n  # Exactly", new: "    - namespace: \"*\"\n      server: https://kubernetes.default.svc\n  # Exactly"}}},
		{name: "application source outside its project's sourceRepos", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/clusters/main/platform/kyverno.yaml", old: "    repoURL: https://kyverno.github.io/kyverno/\n", new: "    repoURL: https://charts.example.org/kyverno\n"}}},
		{name: "application in the default project", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/clusters/main/platform/kyverno.yaml", old: "  project: platform\n", new: "  project: default\n"}}},
		{name: "policies application without selfHeal", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/clusters/main/platform/policies.yaml", old: "      prune: true\n      selfHeal: true\n    syncOptions:", new: "      prune: true\n      selfHeal: false\n    syncOptions:"}}},
		{name: "policies application with a cascading finalizer", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/clusters/main/platform/policies.yaml", old: "  name: platform-policies\n  namespace: argocd\n", new: "  name: platform-policies\n  namespace: argocd\n  finalizers:\n    - resources-finalizer.argocd.argoproj.io\n"}}},
		{name: "policies not reconciled by any application", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/clusters/main/platform/policies.yaml", old: "    path: spoke/policies\n    directory:\n      recurse: false\n      include: '*.yaml'", new: "    path: spoke/elsewhere\n    directory:\n      recurse: false\n      include: '*.yaml'"}}},
		{name: "platform namespace without prune protection", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/policies/namespaces.yaml", old: "enforce: restricted\n  annotations:\n    argocd.argoproj.io/sync-options: Prune=false,Delete=false\n---\napiVersion: v1\nkind: Namespace\nmetadata:\n  name: ci\n", new: "enforce: restricted\n---\napiVersion: v1\nkind: Namespace\nmetadata:\n  name: ci\n"}}},
		{name: "admission policy in audit mode", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/admission/image-policy.yaml", old: "  validationActions: [Deny]\n", new: "  validationActions: [Audit]\n"}}},
		{name: "admission policy skips a controller", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/admission/image-policy.yaml", old: "controllers: [deployments, daemonsets, statefulsets, jobs, cronjobs]", new: "controllers: [daemonsets, statefulsets, jobs, cronjobs]"}}},
		{name: "admission policy skips non-registry images", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/admission/image-policy.yaml", old: `glob: "*"`, new: `glob: "registry.internal.example.com/*"`}}},
		{name: "admission policy skips image signature validation", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/admission/image-policy.yaml", old: "verifyImageSignatures(image, [attestors.platform]) > 0", new: "true"}}},
		{name: "admission policy drops namespace label", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/admission/image-policy.yaml", old: "        aitown.io/image-admission: enforced", new: "        aitown.io/other: enforced"}}},
		{name: "admission policy fails open", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/admission/image-policy.yaml", old: "  failurePolicy: Fail\n", new: "  failurePolicy: Ignore\n"}}},
		{name: "admission policy no longer requires signatures", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/admission/image-policy.yaml", old: "    required: true\n", new: "    required: false\n"}}},
		{name: "admission policy trusts another key secret", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/admission/image-policy.yaml", old: `resource.get("v1", "secrets", "kyverno", "cosign-public-key")`, new: `resource.get("v1", "secrets", "kyverno", "other-key")`}}},
		{name: "admission policy accepts any registry", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/admission/image-policy.yaml", old: "registry.internal.example.com/", new: "external.example.com/"}}},
		{name: "admission policy narrowed to product-* only", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/admission/image-policy.yaml", old: "request.namespace == 'products' || request.namespace.startsWith('product-')", new: "request.namespace.startsWith('product-')", all: true}}},
		{name: "admission policy drops the registry/digest rule", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/admission/image-policy.yaml", old: "@sha256:[a-f0-9]{64}$", new: "[a-f0-9]{64}$"}, {file: "spoke/admission/image-policy.yaml", old: "image.startsWith('registry.internal.example.com/')", new: "image.startsWith('x/')"}}},
		{name: "kyverno images not pinned by digest", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/clusters/main/platform/kyverno.yaml", old: "tag: v1.20.0@sha256:9de49c5416ea536f00a205527197ac048abdf32c5a75d633cd9afff8928f359d", new: "tag: v1.20.0"}}},
		{name: "kyverno webhooks no longer scoped by namespace label", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/clusters/main/platform/kyverno.yaml", old: "                aitown.io/image-admission: enforced", new: "                aitown.io/other: enforced"}}},
		{name: "product namespace without the image-admission label", id: "sec-spoke-gitops-admission",
			edits: []edit{{file: "spoke/policies/namespaces.yaml", old: "    aitown.io/image-admission: enforced\n", new: ""}}},
		{name: "default-deny without Egress", id: "sec-spoke-netpol-deny",
			edits: []edit{{file: "spoke/policies/network-policies.yaml", old: "  namespace: ci\nspec:\n  podSelector: {}\n  policyTypes:\n    - Ingress\n    - Egress\n", new: "  namespace: ci\nspec:\n  podSelector: {}\n  policyTypes:\n    - Ingress\n"}}},
		{name: "default-deny with non-empty podSelector", id: "sec-spoke-netpol-deny",
			edits: []edit{{file: "spoke/policies/network-policies.yaml", old: "  namespace: forge\nspec:\n  podSelector: {}", new: "  namespace: forge\nspec:\n  podSelector:\n    matchLabels:\n      app: x"}}},
		{name: "default-deny that allows all ingress", id: "sec-spoke-netpol-deny",
			edits: []edit{{file: "spoke/policies/network-policies.yaml", old: "  namespace: renovate\nspec:\n  podSelector: {}\n  policyTypes:\n    - Ingress\n    - Egress\n", new: "  namespace: renovate\nspec:\n  podSelector: {}\n  policyTypes:\n    - Ingress\n    - Egress\n  ingress:\n    - {}\n"}}},
		{name: "namespace added without default-deny", id: "sec-spoke-netpol-deny",
			extra: func(t *testing.T, d string) {
				writeFile(t, d, "spoke/clusters/main/ci-build.yaml", "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: ci-build\n  labels:\n    pod-security.kubernetes.io/enforce: restricted\n")
			}},
		{name: "public-gateway selector label changed", id: "sec-spoke-gateway-isolation",
			edits: []edit{{file: "spoke/clusters/main/platform/envoy-routes/internal-routes.yaml", old: `              aitown.io/public-ingress: "allowed"`, new: `              aitown.io/other: "allowed"`}}},
		{name: "public-gateway accepts all namespaces", id: "sec-spoke-gateway-isolation",
			edits: []edit{{file: "spoke/clusters/main/platform/envoy-routes/internal-routes.yaml", old: "          from: Selector\n          selector:\n            matchLabels:\n              aitown.io/public-ingress: \"allowed\"", new: "          from: All"}}},
		{name: "route attaches to public-gateway without namespace opt-in", id: "sec-spoke-gateway-isolation",
			edits: []edit{{file: "spoke/clusters/main/products/_template/app.yaml", old: `    aitown.io/public-ingress: "allowed"` + "\n    pod-security", new: "    pod-security"}}},
		{name: "cert-manager http01 solver", id: "sec-spoke-certmanager-dns01",
			edits: []edit{{file: "spoke/clusters/main/platform/cert-manager-config/issuers.yaml", old: "dns01:", new: "http01:", all: true}}},
		{name: "woodpecker docker backend", id: "sec-spoke-woodpecker-k8s",
			edits: []edit{{file: "spoke/clusters/main/forge/woodpecker.yaml", old: "WOODPECKER_BACKEND: kubernetes", new: "WOODPECKER_BACKEND: docker"}}},
		{name: "woodpecker root pods", id: "sec-spoke-woodpecker-k8s",
			edits: []edit{{file: "spoke/clusters/main/forge/woodpecker.yaml", old: `WOODPECKER_BACKEND_K8S_SECCTX_NONROOT: "true"`, new: `WOODPECKER_BACKEND_K8S_SECCTX_NONROOT: "false"`}}},
		{name: "woodpecker docker.sock mount", id: "sec-spoke-woodpecker-k8s",
			edits: []edit{{file: "spoke/clusters/main/forge/woodpecker.yaml", old: "            WOODPECKER_MAX_WORKFLOWS: \"2\"", new: "            WOODPECKER_MAX_WORKFLOWS: \"2\"\n          extraVolumes:\n            - name: sock\n              hostPath:\n                path: /var/run/docker.sock"}}},
		{name: "sops regex widened", id: "sec-sops-rules",
			edits: []edit{{file: ".sops.yaml.example", old: "'^(data|stringData)$'", new: "'.*'"}}},
		{name: "age key committed", id: "sec-no-plaintext-keys",
			extra: func(t *testing.T, d string) { writeFile(t, d, "notes.txt", ageKey+"\n") }},
		{name: "ssh private key committed", id: "sec-no-plaintext-keys",
			extra: func(t *testing.T, d string) {
				writeFile(t, d, "id.txt", "-----BEGIN OPENSSH"+" PRIVATE KEY-----\n")
			}},
		{name: "legacy identifier committed", id: "sec-no-personal-data",
			extra: func(t *testing.T, d string) { writeFile(t, d, "notes.md", "see "+"riseon"+"it.io\n") }},
		{name: "factory sandbox mode local", id: "sec-factory-sandbox",
			edits: []edit{{file: "factory/config/execution.yaml", old: "sandbox_mode: docker-gvisor\ndocker_gvisor", new: "sandbox_mode: local\ndocker_gvisor"}}},
		{name: "factory k8s sandbox reintroduced", id: "sec-factory-sandbox",
			edits: []edit{{file: "factory/config/execution.yaml", old: "ttl_seconds: 3600", new: "ttl_seconds: 3600\nlegacy:\n  sandbox_mode: k8s"}}},
		{name: "hermes-observer can create pods", id: "sec-factory-sandbox",
			edits: []edit{{file: "spoke/policies/rbac-hermes.yaml", old: `    resources: ["pods", "events"]
    verbs: ["get", "list", "watch"]`, new: `    resources: ["pods", "events"]
    verbs: ["get", "list", "watch", "create"]`}}},
		{name: "hermes-observer reads pods/exec", id: "sec-factory-sandbox",
			edits: []edit{{file: "spoke/policies/rbac-hermes.yaml", old: `resources: ["pods", "events"]`, new: `resources: ["pods", "pods/exec"]`}}},
		{name: "lead profile terminal back on local", id: "sec-factory-sandbox",
			edits: []edit{{file: "factory/profiles/architect-lead/config.yaml", old: "backend: aitown-sandbox", new: "backend: local"}}},
		{name: "worker profile terminal backend omitted", id: "sec-factory-sandbox",
			edits: []edit{{file: "factory/profiles/engineer/config.yaml", old: "  backend: aitown-sandbox\n", new: ""}}},
		{name: "profile degraded_mode no longer fail", id: "sec-factory-sandbox",
			edits: []edit{{file: "factory/profiles/reviewer/config.yaml", old: "degraded_mode: fail", new: "degraded_mode: local"}}},
		{name: "config policy enforces local terminal", id: "sec-factory-sandbox",
			edits: []edit{{file: "factory/config/config-policy/architect-lead.yaml", old: "backend: aitown-sandbox", new: "backend: local"}}},
		{name: "config policy defaults local terminal", id: "sec-factory-sandbox",
			edits: []edit{{file: "factory/config/config-policy/architect-lead.yaml", old: "    cwd: /workspaces", new: "    backend: local"}}},
		{name: "config policy loses terminal enforcement", id: "sec-factory-sandbox",
			edits: []edit{{file: "factory/config/config-policy/architect-lead.yaml", old: "  terminal:\n    backend: aitown-sandbox\n    degraded_mode: fail\n", new: "  model: {}\n"}}},
		{name: "profile lists a secret for env passthrough", id: "sec-factory-sandbox",
			edits: []edit{{file: "factory/profiles/engineer/config.yaml", old: "    - MISE_YES", new: "    - AITOWN_WOODPECKER_TOKEN"}}},
		{name: "profile reintroduces dead sandbox_forward_env", id: "sec-factory-sandbox",
			edits: []edit{{file: "factory/profiles/reviewer/config.yaml", old: "  env_passthrough:", new: "  sandbox_forward_env: [AITOWN_FORGEJO_TOKEN]\n  env_passthrough:"}}},
		{name: "profiles directory removed", id: "sec-factory-sandbox",
			extra: func(t *testing.T, d string) {
				if err := os.RemoveAll(filepath.Join(d, "factory", "profiles")); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "github added to default sandbox egress", id: "sec-hub-sandbox-egress",
			edits: []edit{{file: "hub/sandbox/egress-allowlist.yaml", old: "  - registry.npmjs.org", new: "  - registry.npmjs.org\n  - github.com"}}},
		{name: "githubusercontent added to default sandbox egress", id: "sec-hub-sandbox-egress",
			edits: []edit{{file: "hub/sandbox/egress-allowlist.yaml", old: "  - registry.npmjs.org", new: "  - registry.npmjs.org\n  - raw.githubusercontent.com"}}},
		{name: "hermes regains direct egress", id: "sec-hub-hermes-credential-boundary",
			edits: []edit{{file: "hub/compose.yaml", old: "    networks: [internal-net, hermes-net]", new: "    networks: [internal-net, hermes-net, edge-net]"}}},
		{name: "hermes-net no longer internal", id: "sec-hub-hermes-credential-boundary",
			edits: []edit{{file: "hub/compose.yaml", old: "  hermes-net:\n    name: aitown-hermes-net\n    internal: true", new: "  hermes-net:\n    name: aitown-hermes-net"}}},
		{name: "LLM key back in the hermes environment", id: "sec-hub-hermes-credential-boundary",
			edits: []edit{{file: "hub/compose.yaml", old: "      HERMES_HOME: /var/lib/aitown/hermes-home", new: "      HERMES_HOME: /var/lib/aitown/hermes-home\n      ANTHROPIC_API_KEY: ${ANTHROPIC_API_KEY:-}"}}},
		{name: "telegram token back in the hermes environment", id: "sec-hub-hermes-credential-boundary",
			edits: []edit{{file: "hub/compose.yaml", old: "      HERMES_HOME: /var/lib/aitown/hermes-home", new: "      HERMES_HOME: /var/lib/aitown/hermes-home\n      TELEGRAM_BOT_TOKEN: ${TELEGRAM_BOT_TOKEN:-}"}}},
		{name: "hermes loads the gateway env file", id: "sec-hub-hermes-credential-boundary",
			edits: []edit{{file: "hub/compose.yaml", old: "      - path: ./hermes/credential-gateway.env", new: "      - path: ./credential-gateway/.env"}}},
		{name: "hermes bypasses the egress proxy", id: "sec-hub-hermes-credential-boundary",
			edits: []edit{{file: "hub/compose.yaml", old: "      HTTPS_PROXY: http://aitown-hermes-egress-proxy:3128", new: "      HTTPS_PROXY: \"\""}}},
		{name: "credential gateway writable", id: "sec-hub-hermes-credential-boundary",
			edits: []edit{{file: "hub/compose.yaml", old: "    read_only: true\n    env_file:\n      - path: ./credential-gateway/.env", new: "    env_file:\n      - path: ./credential-gateway/.env"}}},
		{name: "credential gateway plain-http upstream", id: "sec-hub-hermes-credential-boundary",
			edits: []edit{{file: "hub/credential-gateway/routes.yaml", old: "upstream: https://api.anthropic.com", new: "upstream: http://api.anthropic.com"}}},
		{name: "github added to hermes egress", id: "sec-hub-hermes-credential-boundary",
			edits: []edit{{file: "hub/hermes/egress-allowlist.yaml", old: "  - chatgpt.com", new: "  - chatgpt.com\n  - codeload.github.com"}}},
		{name: "wildcard in hermes egress", id: "sec-hub-hermes-credential-boundary",
			edits: []edit{{file: "hub/hermes/egress-allowlist.yaml", old: "  - chatgpt.com", new: "  - \"*.openai.com\""}}},
		{name: "credential gateway removed", id: "sec-hub-hermes-credential-boundary",
			edits: []edit{{file: "hub/compose.yaml", old: "  credential-gateway:", new: "  unused-gateway:"}}},
		{name: "private import without source provenance", id: "sec-hub-hermes-credential-boundary",
			edits: []edit{{file: "hub/credential-gateway/routes.yaml", old: "      organization_env: AITOWN_FORGEJO_IMPORT_ORG", new: "      organization_env: AITOWN_FORGEJO_IMPORT_ORG\n      repositories_env: UNRESTRICTED_SOURCES"}}},
		{name: "private import with another app key", id: "sec-hub-hermes-credential-boundary",
			edits: []edit{{file: "hub/credential-gateway/routes.yaml", old: "        private_key_env: AITOWN_IMPORT_GITHUB_APP_PRIVATE_KEY", new: "        private_key_env: SHARED_APP_PRIVATE_KEY"}}},
		{name: "GitHub App key in Hermes", id: "sec-hub-hermes-credential-boundary",
			edits: []edit{{file: "hub/compose.yaml", old: "      HERMES_HOME: /var/lib/aitown/hermes-home", new: "      HERMES_HOME: /var/lib/aitown/hermes-home\n      AITOWN_IMPORT_GITHUB_APP_PRIVATE_KEY: ${AITOWN_IMPORT_GITHUB_APP_PRIVATE_KEY:-}"}}},
		{name: "private import widened API paths", id: "sec-hub-hermes-credential-boundary",
			edits: []edit{{file: "hub/credential-gateway/routes.yaml", old: "    paths: [/api/v1/repos/migrate, /api/v1/repos/snapshot, /integration, /refresh]", new: "    paths: []"}}},
		{name: "private import drops the snapshot path", id: "sec-hub-hermes-credential-boundary",
			edits: []edit{{file: "hub/credential-gateway/routes.yaml", old: "    paths: [/api/v1/repos/migrate, /api/v1/repos/snapshot, /integration, /refresh]", new: "    paths: [/api/v1/repos/migrate, /integration, /refresh]"}}},
		{name: "firecrawl route without provenance", id: "sec-hub-hermes-credential-boundary",
			edits: []edit{{file: "hub/credential-gateway/routes.yaml", old: "    provenance:\n      record_paths: [/v2/search]", new: "    unchecked:\n      record_paths: [/v2/search]"}}},
		{name: "firecrawl route accepts browser actions", id: "sec-hub-hermes-credential-boundary",
			edits: []edit{{file: "hub/credential-gateway/routes.yaml", old: "/v2/scrape: [url, formats, timeout, origin]", new: "/v2/scrape: [url, formats, timeout, origin, actions]"}}},
		{name: "firecrawl reachable directly from hermes", id: "sec-hub-hermes-credential-boundary",
			edits: []edit{{file: "hub/hermes/egress-allowlist.yaml", old: "  - chatgpt.com", new: "  - chatgpt.com\n  - api.firecrawl.dev"}}},
		{name: "firecrawl route marks direct_oauth", id: "sec-hub-hermes-credential-boundary",
			edits: []edit{{file: "hub/credential-gateway/routes.yaml", old: "    upstream: https://api.firecrawl.dev", new: "    upstream: https://api.firecrawl.dev\n    direct_oauth: true"}}},
		{name: "anthropic in hermes egress without direct_oauth", id: "sec-hub-hermes-credential-boundary",
			edits: []edit{{file: "hub/hermes/egress-allowlist.yaml", old: "  - chatgpt.com", new: "  - chatgpt.com\n  - api.anthropic.com"}}},
		{name: "broker default runtime runc", id: "sec-broker-policy",
			edits: []edit{{file: "internal/sandboxbroker/policy.go", old: `Runtime: "runsc"`, new: `Runtime: "runc"`}}},
		{name: "broker runsc only in comment", id: "sec-broker-policy",
			edits: []edit{{file: "internal/sandboxbroker/policy.go", old: `Runtime: "runsc"`, new: `Runtime: "runc", // "runsc"`}}},
		{name: "broker toolchains writable", id: "sec-broker-policy",
			edits: []edit{{file: "internal/sandboxbroker/policy.go", old: "{ReadOnly: true}", new: "{ReadOnly: false}"}}},
		{name: "broker create no longer serialized", id: "sec-broker-policy",
			edits: []edit{{file: "internal/sandboxbroker/server.go", old: "s.createMu.Lock()", new: "// s.createMu.Lock()"}}},
		{name: "lock with blocked entries", id: "sec-images-lock-unblocked",
			edits: []edit{{file: "security/images.lock.yaml", old: "blocked: []", new: `blocked: ["example.com/bad:1"]`}}},
		{name: "lock with floating tag", id: "sec-images-lock-unblocked",
			edits: []edit{{file: "security/images.lock.yaml", old: "blocked: []", new: "  - image: \"docker.io/library/floating:latest\"\n    digest: \"" + otherDigest + "\"\n    indirect: true\n\nblocked: []"}}},
		{name: "tailscale precheck removed", id: "sec-ssh-tailnet-lockdown",
			edits: []edit{{file: "ansible/roles/nftables/tasks/main.yml", old: "tailscale ip -4", new: "tailscale ip -6"}}},
		{name: "ssh toggle removed from template", id: "sec-ssh-tailnet-lockdown",
			edits: []edit{{file: "ansible/roles/nftables/templates/nftables.conf.j2", old: "ssh_public_enabled", new: "ssh_enabled", all: true}}},
		{name: "tunnel mode switched to direct", id: "sec-spoke-zero-port-tunnel",
			edits: []edit{{file: "ansible/group_vars/all.yml", old: `"tunnel"`, new: `"direct"`}}},
		{name: "cloudflared unpinned", id: "sec-spoke-zero-port-tunnel", also: []string{"sec-images-lock-used"},
			edits: []edit{{file: "spoke/clusters/main/platform/cloudflare-tunnel/deployment.yaml", old: "@sha256:eb5c9324efe3b8e8a48612423dd912f76fa93cf138923e7eda5d1a9805057757", new: ""}}},
		{name: "terraform tunnel record only in comment", id: "sec-spoke-zero-port-tunnel",
			edits: []edit{{file: "terraform/dns/cloudflare/main.tf", old: `  tunnel       = "example.cfargotunnel.com"`, new: `  # tunnel = "example.cfargotunnel.com"`}}},
		{name: "trivy image scan moved into a comment", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/container-delivery.woodpecker.yaml", old: "      - trivy image --input image.tar --scanners vuln,secret --severity HIGH,CRITICAL --exit-code 1 --no-progress", new: "      # trivy image --input image.tar --scanners vuln,secret --severity HIGH,CRITICAL --exit-code 1 --no-progress"}}},
		{name: "trivy image gate swallowed with || true", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/container-delivery.woodpecker.yaml", old: "--exit-code 1 --no-progress\n", new: "--exit-code 1 --no-progress || true\n"}}},
		{name: "trivy fs gate swallowed with || true", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/go-cli.security.woodpecker.yaml", old: "--exit-code 1 --no-progress .", new: "--exit-code 1 --no-progress . || true"}}},
		{name: "trivy only gates MEDIUM", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/container-delivery.woodpecker.yaml", old: "--severity HIGH,CRITICAL", new: "--severity MEDIUM", all: true}}},
		{name: "trivy fs without misconfig scanner", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/go-cli.security.woodpecker.yaml", old: "--scanners vuln,secret,misconfig --severity", new: "--scanners vuln,secret --severity"}}},
		{name: "trivy fs only gates MEDIUM", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/go-cli.security.woodpecker.yaml", old: "--severity HIGH,CRITICAL", new: "--severity MEDIUM"}}},
		{name: "SBOM output dropped", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/container-delivery.woodpecker.yaml", old: "--format cyclonedx --output sbom.cdx.json", new: "--format json"}}},
		{name: "digestfile dropped", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/container-delivery.woodpecker.yaml", old: "--digestfile image.digest", new: ""}}},
		{name: "gitleaks only echoed", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/go-cli.security.woodpecker.yaml", old: "      - gitleaks git --no-banner --redact --exit-code 1 \"$CI_WORKSPACE\"", new: "      - echo gitleaks"}}},
		{name: "gitleaks exit code forced to 0", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/go-cli.security.woodpecker.yaml", old: "--redact --exit-code 1", new: "--redact --exit-code 0"}}},
		{name: "SAST step replaced by echo", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/go-cli.security.woodpecker.yaml", old: "semgrep scan --metrics=off", new: "echo semgrep scan --metrics=off"}}},
		{name: "SAST ruleset not pinned to a commit", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/go-cli.security.woodpecker.yaml", old: "SAST_RULES_SHA: f1d2b562b414783763fd02a6ed2736eaed622efa", new: "SAST_RULES_SHA: main"}}},
		{name: "SAST does not fail on findings", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/go-cli.security.woodpecker.yaml", old: " --error --severity ERROR", new: " --severity ERROR"}}},
		{name: "SCA step replaced by echo", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/go-cli.security.woodpecker.yaml", old: "/osv-scanner scan source --recursive .", new: "echo sca"}}},
		{name: "SCA invokes bare osv-scanner outside PATH", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/go-cli.security.woodpecker.yaml", old: "/osv-scanner scan source --recursive .", new: "osv-scanner scan source --recursive ."}}},
		{name: "security gate removed from PR events", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/go-cli.security.woodpecker.yaml", old: "  - event: pull_request\n  - event: push\n    branch: main", new: "  - event: push\n    branch: main"}}},
		{name: "security gate step filtered away from PRs", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/go-cli.security.woodpecker.yaml", old: scaWhen, new: "${1}      event: push", regex: true}}},
		{name: "security gate step only runs after a failure", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/go-cli.security.woodpecker.yaml", old: scaWhen, new: "${1}      status: [failure]", regex: true}}},
		{name: "security gate step combines status with an event filter", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/go-cli.security.woodpecker.yaml", old: scaWhen, new: "${1}      status: [success, failure]\n      event: push", regex: true}}},
		{name: "security workflow image tag-pinned", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/go-cli.security.woodpecker.yaml", old: `(aquasec/trivy:[^@\s]+)@sha256:[0-9a-f]{64}`, new: `${1}`, regex: true}}},
		{name: "ordinary workflow image tag-pinned", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/node-app.woodpecker.yaml", old: `(node:[^@\s]+)@sha256:[0-9a-f]{64}`, new: `${1}`, regex: true}}},
		{name: "clone image tag-pinned", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/container-delivery.woodpecker.yaml", old: `(woodpeckerci/plugin-git:[^@\s]+)@sha256:[0-9a-f]{64}`, new: `${1}`, regex: true}}},
		{name: "security workflow missing for an ecosystem", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/node-app.security.woodpecker.yaml", old: "steps:", new: "stepz:"}}},
		{name: "dotnet workflow image tag-pinned", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/dotnet-app.woodpecker.yaml", old: `(mcr\.microsoft\.com/dotnet/sdk:[^@\s]+)@sha256:[0-9a-f]{64}`, new: `${1}`, regex: true}}},
		{name: "dotnet security workflow missing gates", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/dotnet-app.security.woodpecker.yaml", old: "steps:", new: "stepz:"}}},
		{name: "delivery not gated on the security workflow", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/container-delivery.woodpecker.yaml", old: "depends_on:\n  - security\n", new: ""}}},
		{name: "delivery no longer runs on PRs", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/container-delivery.woodpecker.yaml", old: "  - event: pull_request\n  - event: push\n    branch: main", new: "  - event: push\n    branch: main"}}},
		{name: "unsigned delivery", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/container-delivery.woodpecker.yaml", old: "cosign sign --yes --key env://COSIGN_PRIVATE_KEY --use-signing-config=false --new-bundle-format=false --tlog-upload=false \"$REF\"", new: "echo \"$REF\""}}},
		{name: "SBOM not attested", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/container-delivery.woodpecker.yaml", old: "--type cyclonedx --predicate sbom.cdx.json", new: "--type slsaprovenance --predicate sbom.cdx.json"}}},
		{name: "signature not verified in pipeline", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/container-delivery.woodpecker.yaml", old: "cosign verify --key cosign.pub", new: "echo verify --key cosign.pub"}}},
		{name: "attestation not verified in pipeline", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/container-delivery.woodpecker.yaml", old: "cosign verify-attestation --key cosign.pub", new: "echo verify-attestation --key cosign.pub"}}},
		{name: "signing key exposed to pull requests", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/container-delivery.woodpecker.yaml", old: "    - event: [push, tag]", new: "    - event: [push, tag, pull_request]"}}},
		{name: "promotion step without bot token", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/woodpecker/container-delivery.woodpecker.yaml", old: "from_secret: gitops_bot_token", new: "from_secret: forgejo_registry_token"}}},
		{name: "github action not pinned by SHA", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/github/ci.yml", old: `actions/checkout@[0-9a-f]{40}( # v\S+)?`, new: "actions/checkout@v7", regex: true}}},
		{name: "github checkout persists credentials", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/github/security.yml", old: "          persist-credentials: false\n", new: ""}}},
		{name: "github workflow permissions write-all", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/github/security.yml", old: "permissions:\n  contents: read\n\nenv:", new: "permissions: write-all\n\nenv:"}}},
		{name: "github scanner image tag-pinned", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/github/security.yml", old: `(aquasec/trivy:[^@\s]+)@sha256:[0-9a-f]{64}`, new: `${1}`, regex: true}}},
		{name: "github security gate lacks misconfig", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/github/security.yml", old: "--scanners vuln,secret,misconfig", new: "--scanners vuln,secret"}}},
		{name: "github security not run on PRs", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/github/security.yml", old: "  push:\n    branches: [main]\n    tags: [\"*\"]\n  pull_request:\n", new: "  push:\n    branches: [main]\n    tags: [\"*\"]\n"}}},
		{name: "github unsigned delivery", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/github/container-delivery.yml", old: "cosign sign --yes \"$REF\"", new: "echo \"$REF\""}}},
		{name: "github delivery pushes on pull requests", id: "sec-gitsecops-pipeline",
			edits: []edit{{file: "templates/pipelines/github/container-delivery.yml", old: "        if: github.event_name != 'pull_request'\n        env:\n          REGISTRY_PASS", new: "        env:\n          REGISTRY_PASS"}}},
		{name: "sandbox network no longer internal", id: "sec-hub-sandbox-egress",
			edits: []edit{{file: "hub/compose.yaml", old: "  sandbox-net:\n    name: aitown-sandbox-net\n    internal: true", new: "  sandbox-net:\n    name: aitown-sandbox-net\n    internal: false"}}},
		{name: "wildcard egress allowlist", id: "sec-hub-sandbox-egress",
			edits: []edit{{file: "hub/sandbox/egress-allowlist.yaml", old: "  - proxy.golang.org", new: `  - "*"`}}},
		{name: "image digest differs from lock", id: "sec-images-lock-crossref",
			edits: []edit{{file: "hub/compose.yaml", old: headscale, new: otherDigest}}},
		{name: "Dockerfile FROM digest differs from lock", id: "sec-images-lock-crossref",
			edits: []edit{{file: "hub/images/sandbox-base/Dockerfile", old: "sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e", new: otherDigest}}},
		{name: "third-party image pinned but not in lock", id: "sec-images-lock-crossref",
			edits: []edit{{file: "hub/compose.yaml", old: "  caddy:\n", new: "  extra:\n    image: docker.io/library/nginx:1.27@" + otherDigest + "\n  caddy:\n"}}},
		{name: "spoke image digest differs from lock", id: "sec-images-lock-crossref",
			edits: []edit{{file: "spoke/clusters/main/platform/cloudflare-tunnel/deployment.yaml", old: "sha256:eb5c9324efe3b8e8a48612423dd912f76fa93cf138923e7eda5d1a9805057757", new: otherDigest}}},
		{name: "lock entry unused and not indirect", id: "sec-images-lock-used",
			edits: []edit{{file: "security/images.lock.yaml", old: "blocked: []", new: "  - image: \"docker.io/library/unused:1.0\"\n    digest: \"" + otherDigest + "\"\n\nblocked: []"}}},
		{name: "indirect marker removed", id: "sec-images-lock-used",
			edits: []edit{{file: "security/images.lock.yaml", old: "    indirect: true\n", new: ""}}},
		{name: "Dockerfile ARG sha mismatch", id: "sec-artifacts-lock-crossref",
			edits: []edit{{file: "hub/images/sandbox-base/Dockerfile", old: "a476449fa9625413c54a3734eded62e9e480e49f421ff08e7f3b3879c059a033", new: strings.Repeat("2", 64)}}},
		{name: "Dockerfile ARG version mismatch", id: "sec-artifacts-lock-crossref",
			edits: []edit{{file: "hub/images/sandbox-base/Dockerfile", old: "ARG GH_VERSION=2.106.0", new: "ARG GH_VERSION=2.0.0"}}},
	}
}

// ciBuildFiles returns the manifests of a compliant `ci-build` baseline exception (ADR-0007): the
// namespace (with the knobs `tweak` may break), its default-deny policy and the hardening
// MutatingAdmissionPolicy + binding.
func ciBuildFiles(enforce, audit, warn, policyExtra string) string {
	return "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: ci-build\n  labels:\n    aitown.io/ci-pool: build\n" +
		"    pod-security.kubernetes.io/enforce: " + enforce + "\n" +
		"    pod-security.kubernetes.io/audit: " + audit + "\n" +
		"    pod-security.kubernetes.io/warn: " + warn + "\n---\n" +
		"apiVersion: networking.k8s.io/v1\nkind: NetworkPolicy\nmetadata:\n  name: default-deny-all\n  namespace: ci-build\nspec:\n  podSelector: {}\n  policyTypes:\n    - Ingress\n    - Egress\n---\n" +
		"apiVersion: admissionregistration.k8s.io/v1\nkind: MutatingAdmissionPolicyBinding\nmetadata:\n  name: aitown-ci-build-hardening\nspec:\n  policyName: aitown-ci-build-hardening\n  matchResources:\n    namespaceSelector:\n      matchLabels:\n        aitown.io/ci-pool: build\n" + policyExtra
}

const ciBuildPolicy = "---\napiVersion: admissionregistration.k8s.io/v1\nkind: MutatingAdmissionPolicy\nmetadata:\n  name: aitown-ci-build-hardening\nspec:\n  mutations:\n    - patchType: JSONPatch\n      jsonPatch:\n        expression: |\n          [JSONPatch{op: \"add\", path: \"/spec/containers/0/securityContext\", value: Object.spec.containers.securityContext{allowPrivilegeEscalation: false, privileged: false, capabilities: Object.spec.containers.securityContext.capabilities{drop: [\"ALL\"]}}}]\n    - patchType: ApplyConfiguration\n      applyConfiguration:\n        expression: |\n          Object{spec: Object.spec{securityContext: Object.spec.securityContext{seccompProfile: Object.spec.securityContext.seccompProfile{type: \"Localhost\", localhostProfile: \"aitown-buildah.json\"}}}}\n"

const woodpeckerBuildApp = "---\napiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata:\n  name: woodpecker-build\n  namespace: argocd\nspec:\n  project: forge\n  source:\n    repoURL: ghcr.io/woodpecker-ci/helm\n    chart: woodpecker\n    targetRevision: 3.7.8\n    helm:\n      valuesObject:\n        agent:\n          env:\n            WOODPECKER_BACKEND: kubernetes\n            WOODPECKER_BACKEND_K8S_NAMESPACE: %s\n            WOODPECKER_AGENT_LABELS: %s\n%s  destination:\n    server: https://kubernetes.default.svc\n    namespace: ci\n"

// ADR-0007 documented exception: only `ci-build` may enforce baseline, and only with compensating controls.
func TestAuditStaticCIBuildBaselineException(t *testing.T) {
	dir := copyFixture(t)
	writeFile(t, dir, "spoke/clusters/main/ci-build.yaml", ciBuildFiles("baseline", "restricted", "restricted", ciBuildPolicy))
	writeFile(t, dir, "spoke/clusters/main/forge/woodpecker-build.yaml", fmt.Sprintf(woodpeckerBuildApp, "ci-build", "pool=build", ""))
	rep := AuditStatic(dir)
	if ids := failedIDs(rep); len(ids) != 0 {
		for _, f := range rep.Findings {
			if f.Status == StatusFail {
				t.Errorf("%s: %s", f.ID, f.Detail)
			}
		}
		t.Fatalf("compliant ci-build baseline exception must pass, failed: %v", ids)
	}
}

// Any namespace other than ci-build that must be restricted stays restricted, even next to the exception.
func TestAuditStaticBaselineExceptionIsNarrow(t *testing.T) {
	for _, ns := range []struct{ name, anchor string }{
		{"renovate", "  name: renovate\n  labels:\n    pod-security.kubernetes.io/enforce: restricted"},
		{"products", "  name: products\n  labels:\n    pod-security.kubernetes.io/enforce: restricted"},
	} {
		t.Run(ns.name, func(t *testing.T) {
			dir := copyFixture(t)
			writeFile(t, dir, "spoke/clusters/main/ci-build.yaml", ciBuildFiles("baseline", "restricted", "restricted", ciBuildPolicy))
			applyEdit(t, dir, edit{file: "spoke/policies/namespaces.yaml", old: ns.anchor, new: strings.Replace(ns.anchor, "restricted", "baseline", 1)})
			if got := strings.Join(failedIDs(AuditStatic(dir)), ","); got != "sec-spoke-psa" {
				t.Fatalf("%s at baseline must fail sec-spoke-psa only, got %q", ns.name, got)
			}
		})
	}
}

func TestAuditStaticFixtureIsValid(t *testing.T) {
	rep := AuditStatic(copyFixture(t))
	if ids := failedIDs(rep); len(ids) != 0 {
		for _, f := range rep.Findings {
			if f.Status == StatusFail {
				t.Errorf("%s: %s", f.ID, f.Detail)
			}
		}
		t.Fatalf("fixture must pass every check, failed: %v", ids)
	}
}

func TestAuditStaticMutations(t *testing.T) {
	covered := map[string]bool{}
	for _, mu := range mutations() {
		covered[mu.id] = true
		t.Run(mu.name, func(t *testing.T) {
			dir := copyFixture(t)
			for _, e := range mu.edits {
				applyEdit(t, dir, e)
			}
			if mu.extra != nil {
				mu.extra(t, dir)
			}
			want := append([]string{mu.id}, mu.also...)
			sort.Strings(want)
			got := failedIDs(AuditStatic(dir))
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Fatalf("expected failing checks %v, got %v", want, got)
			}
		})
	}
	for _, f := range AuditStatic(copyFixture(t)).Findings {
		if !covered[f.ID] {
			t.Errorf("check %s has no mutation test", f.ID)
		}
	}
}

// Self-built Hub images may also be referenced by a literal digest (e.g. a pinned GHCR image),
// while the third-party rule stays strict.
func TestAuditStaticSelfBuiltImageForms(t *testing.T) {
	dir := copyFixture(t)
	applyEdit(t, dir, edit{file: "hub/compose.yaml",
		old: "${AITOWN_IMAGE_PREFIX:?set AITOWN_IMAGE_PREFIX}/aitown-hermes@${AITOWN_HERMES_DIGEST:?set digest}",
		new: "ghcr.io/example/aitown-hermes:1.0.0@" + otherDigest})
	if ids := failedIDs(AuditStatic(dir)); len(ids) != 0 {
		t.Fatalf("digest-pinned self-built image must pass, failed: %v", ids)
	}
}

func TestStripHuJSON(t *testing.T) {
	doc, err := parseHuJSON("{\n // c\n \"a\": \"x//y\", /* b */ \"l\": [1, 2,],\n}\n")
	if err != nil {
		t.Fatal(err)
	}
	if doc["a"] != "x//y" || len(asList(doc["l"])) != 2 {
		t.Fatalf("unexpected parse: %v", doc)
	}
}

// The bundled templates served by factory_pipeline_template must match templates/pipelines/woodpecker/ 1:1.
func TestFactoryPluginPipelineTemplatesMatchCanonical(t *testing.T) {
	canonicalDir := filepath.Join("..", "..", "templates", "pipelines", "woodpecker")
	bundledDir := filepath.Join("..", "..", "factory", "plugin", "pipeline_templates", "woodpecker")
	wantFiles := map[string][]byte{}
	entries, err := os.ReadDir(canonicalDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		data, rerr := os.ReadFile(filepath.Join(canonicalDir, e.Name()))
		if rerr != nil {
			t.Fatal(rerr)
		}
		wantFiles[e.Name()] = data
	}
	gotEntries, err := os.ReadDir(bundledDir)
	if err != nil {
		t.Fatalf("read bundled pipeline templates %s: %v", bundledDir, err)
	}
	seen := map[string]bool{}
	for _, e := range gotEntries {
		if e.IsDir() {
			t.Errorf("unexpected directory in bundled pipeline templates: %s", e.Name())
			continue
		}
		want, ok := wantFiles[e.Name()]
		if !ok {
			t.Errorf("extra bundled pipeline template %s not present in templates/pipelines/woodpecker/", e.Name())
			continue
		}
		got, rerr := os.ReadFile(filepath.Join(bundledDir, e.Name()))
		if rerr != nil || string(got) != string(want) {
			t.Errorf("bundled pipeline template %s differs from templates/pipelines/woodpecker/%s", e.Name(), e.Name())
		}
		seen[e.Name()] = true
	}
	for name := range wantFiles {
		if !seen[name] {
			t.Errorf("missing bundled pipeline template %s in factory/plugin/pipeline_templates/woodpecker/", name)
		}
	}
}

// nodeExporterFiles returns a compliant `monitoring-node` privileged exception (node-exporter, hostPath read-only):
// the knobs in `podSpec` / `labels` may be tweaked by the caller to break it.
func nodeExporterFiles(labels, podSpec string) string {
	return "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: monitoring-node\n  labels:\n" + labels + "---\n" +
		"apiVersion: networking.k8s.io/v1\nkind: NetworkPolicy\nmetadata:\n  name: default-deny-all\n  namespace: monitoring-node\nspec:\n  podSelector: {}\n  policyTypes:\n    - Ingress\n    - Egress\n---\n" +
		"apiVersion: apps/v1\nkind: DaemonSet\nmetadata:\n  name: node-exporter\n  namespace: monitoring-node\nspec:\n  template:\n    spec:\n" + podSpec
}

const nodeExporterLabels = "    aitown.io/privileged-exception: node-exporter\n    pod-security.kubernetes.io/enforce: privileged\n    pod-security.kubernetes.io/audit: baseline\n    pod-security.kubernetes.io/warn: baseline\n"

const nodeExporterPod = "      hostNetwork: false\n      securityContext:\n        runAsNonRoot: true\n      containers:\n        - name: node-exporter\n          securityContext:\n            allowPrivilegeEscalation: false\n            capabilities:\n              drop: [\"ALL\"]\n          volumeMounts:\n            - name: root\n              mountPath: /host/root\n              readOnly: true\n      volumes:\n        - name: root\n          hostPath:\n            path: /\n"

// Documented exception: only `monitoring-node` may enforce `privileged`, and only for a hardened node-exporter.
func TestAuditStaticNodeExporterPrivilegedException(t *testing.T) {
	pass := func(t *testing.T, content string) []string {
		dir := copyFixture(t)
		writeFile(t, dir, "spoke/clusters/main/monitoring-node.yaml", content)
		return failedIDs(AuditStatic(dir))
	}
	if ids := pass(t, nodeExporterFiles(nodeExporterLabels, nodeExporterPod)); len(ids) != 0 {
		t.Fatalf("compliant node-exporter exception must pass, failed: %v", ids)
	}
	cases := []struct {
		name, labels, pod, extra string
	}{
		{name: "missing exception label", labels: strings.Replace(nodeExporterLabels, "aitown.io/privileged-exception: node-exporter", "foo: bar", 1), pod: nodeExporterPod},
		{name: "audit not baseline", labels: strings.Replace(nodeExporterLabels, "audit: baseline", "audit: privileged", 1), pod: nodeExporterPod},
		{name: "hostNetwork", labels: nodeExporterLabels, pod: strings.Replace(nodeExporterPod, "hostNetwork: false", "hostNetwork: true", 1)},
		{name: "hostPID", labels: nodeExporterLabels, pod: strings.Replace(nodeExporterPod, "hostNetwork: false", "hostPID: true", 1)},
		{name: "hostPath mounted read-write", labels: nodeExporterLabels, pod: strings.Replace(nodeExporterPod, "              readOnly: true\n", "", 1)},
		{name: "docker socket hostPath", labels: nodeExporterLabels, pod: strings.Replace(nodeExporterPod, "path: /\n", "path: /var/run/docker.sock\n", 1)},
		{name: "privileged container", labels: nodeExporterLabels, pod: strings.Replace(nodeExporterPod, "allowPrivilegeEscalation: false", "allowPrivilegeEscalation: false\n            privileged: true", 1)},
		{name: "capabilities not dropped", labels: nodeExporterLabels, pod: strings.Replace(nodeExporterPod, "drop: [\"ALL\"]", "drop: [\"NET_RAW\"]", 1)},
		{name: "runs as root", labels: nodeExporterLabels, pod: strings.Replace(nodeExporterPod, "runAsNonRoot: true", "runAsNonRoot: false", 1)},
		{name: "foreign workload in the namespace", labels: nodeExporterLabels, pod: nodeExporterPod,
			extra: "---\napiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: shell\n  namespace: monitoring-node\n"},
		{name: "Argo CD application deploys into the namespace", labels: nodeExporterLabels, pod: nodeExporterPod,
			extra: "---\napiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata:\n  name: x\n  namespace: argocd\nspec:\n  project: platform\n  source:\n    repoURL: https://charts.jetstack.io\n  destination:\n    namespace: monitoring-node\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ids := pass(t, nodeExporterFiles(c.labels, c.pod)+c.extra)
			if strings.Join(ids, ",") != "sec-spoke-psa" {
				t.Fatalf("expected only sec-spoke-psa to fail, got %v", ids)
			}
		})
	}
	// No other namespace may borrow the exception, and the exception needs its default-deny policy.
	dir := copyFixture(t)
	writeFile(t, dir, "spoke/clusters/main/other.yaml", "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: other-priv\n  labels:\n    pod-security.kubernetes.io/enforce: privileged\n")
	if ids := failedIDs(AuditStatic(dir)); !strings.Contains(strings.Join(ids, ","), "sec-spoke-psa") {
		t.Fatalf("privileged outside the exception must fail sec-spoke-psa, got %v", ids)
	}
	dir = copyFixture(t)
	writeFile(t, dir, "spoke/clusters/main/monitoring-node.yaml", strings.Replace(nodeExporterFiles(nodeExporterLabels, nodeExporterPod), "    - Egress\n---\n", "    - Egress\n  ingress:\n    - {}\n---\n", 1))
	if ids := failedIDs(AuditStatic(dir)); strings.Join(ids, ",") != "sec-spoke-netpol-deny" {
		t.Fatalf("exception without default-deny must fail sec-spoke-netpol-deny, got %v", ids)
	}
}

func TestAuditStaticHousekeeperIsolationMutations(t *testing.T) {
	cases := []struct {
		name string
		edit edit
	}{
		{name: "aitown-hk joins docker group", edit: edit{file: "ansible/roles/hub_ops/tasks/housekeeper.yml", old: "groups: []", new: "groups: [docker]"}},
		{name: "aitown-hk gets bash shell", edit: edit{file: "ansible/roles/hub_ops/tasks/housekeeper.yml", old: "shell: /usr/sbin/nologin", new: "shell: /bin/bash"}},
		{name: "sudoers absence check removed", edit: edit{file: "ansible/roles/hub_ops/tasks/housekeeper.yml", old: "state: absent", new: "state: present"}},
		{name: "bot loses NoNewPrivileges", edit: edit{file: "ansible/roles/hub_ops/templates/aitown-housekeeper-bot.service.j2", old: "NoNewPrivileges=yes", new: "NoNewPrivileges=no"}},
		{name: "inspector socket world writable", edit: edit{file: "ansible/roles/hub_ops/templates/aitown-hk-inspect.socket.j2", old: "SocketMode=0660", new: "SocketMode=0666"}},
		{name: "inspector runs docker exec", edit: edit{file: "ansible/roles/hub_ops/files/aitown-hk-inspect", old: "docker ps -a", new: "docker exec aitown-hermes id #"}},
		{name: "apply socket world writable", edit: edit{file: "ansible/roles/hub_ops/templates/aitown-hk-apply.socket.j2", old: "SocketMode=0660", new: "SocketMode=0666"}},
		{name: "apply script drops fast-forward ancestry check", edit: edit{file: "ansible/roles/hub_ops/files/aitown-hk-apply", old: "merge-base --is-ancestor", new: "rev-parse --verify"}},
		{name: "apply script archives from untrusted hk repo", edit: edit{file: "ansible/roles/hub_ops/files/aitown-hk-apply", old: `-C "$DEPLOY_REPO" archive --format=tar "$TARGET_REV"`, new: `-C "$HK_REPO" archive --format=tar "$TARGET_REV"`}},
		{name: "apply drops the sudo operator gate", edit: edit{file: "ansible/roles/hub_ops/files/aitown-hk-apply", old: `-n "${SUDO_USER:-}" && `, new: ``}},
		{name: "apply lets sockets run tier D", edit: edit{file: "ansible/roles/hub_ops/files/aitown-hk-apply", old: `VIA_STDIO="true"`, new: `VIA_STDIO="false"`}},
		{name: "apply stops refusing tier D", edit: edit{file: "ansible/roles/hub_ops/files/aitown-hk-apply", old: `&& ! tier_d_allowed; then`, new: `&& false; then`}},
		{name: "apply skips pre-flight audit", edit: edit{file: "ansible/roles/hub_ops/files/aitown-hk-apply", old: `preflight_audit "$TARGET_REV"`, new: `true`}},
		{name: "apply pre-flight audit is not static audit", edit: edit{file: "ansible/roles/hub_ops/files/aitown-hk-apply", old: `aitown security audit --static --json`, new: `aitown version --json`}},
		{name: "headscale acl back in tier B", edit: edit{file: "ansible/roles/hub_ops/files/aitown-hk-apply", old: `hub/caddy/Caddyfile) add_unique`, new: "hub/headscale/acl.hujson) add_unique HUB_CONFIG_SERVICES \"headscale\"; return 0 ;;\n    hub/caddy/Caddyfile) add_unique"}},
		{name: "gateway routes back in tier B", edit: edit{file: "ansible/roles/hub_ops/files/aitown-hk-apply", old: `hub/caddy/Caddyfile) add_unique`, new: "hub/credential-gateway/routes.yaml) add_unique HUB_CONFIG_SERVICES \"credential-gateway\"; return 0 ;;\n    hub/caddy/Caddyfile) add_unique"}},
		{name: "bot loads an approval key", edit: edit{file: "ansible/roles/hub_ops/templates/aitown-housekeeper-bot.service.j2", old: `MemoryMax=`, new: `LoadCredential=apply-approval.key:/opt/aitown/hub/housekeeper/apply-approval.key
MemoryMax=`}},
		{name: "approver verb removed", edit: edit{file: "ansible/roles/hub_ops/files/aitown-hk-apply", old: `apply-with-approval)`, new: `apply-unsigned)`}},
		{name: "approver env falls back to the housekeeper env", edit: edit{file: "ansible/roles/hub_ops/files/aitown-hk-apply", old: `/hub/housekeeper/approver.env}"`, new: `/hub/housekeeper/.env}"`}},
		{name: "approver accepts the housekeeper token", edit: edit{file: "ansible/roles/hub_ops/files/aitown-hk-apply", old: `if token == env_file(hk_env).get("TELEGRAM_BOT_TOKEN"):`, new: `if False:`}},
		{name: "approver allowed users default to anyone", edit: edit{file: "ansible/roles/hub_ops/files/aitown-hk-apply", old: `cfg.get("APPROVER_TELEGRAM_ALLOWED_USERS", "")`, new: `cfg.get("APPROVER_TELEGRAM_ALLOWED_USERS", chat)`}},
		{name: "approver ignores the sender", edit: edit{file: "ansible/roles/hub_ops/files/aitown-hk-apply", old: `if sender not in allowed or where != chat`, new: `if where != chat`}},
		{name: "approval nonce compared without constant time", edit: edit{file: "ansible/roles/hub_ops/files/aitown-hk-apply", old: `hmac.compare_digest(`, new: `str.__eq__(`}},
		{name: "apply proceeds without the tap", edit: edit{file: "ansible/roles/hub_ops/files/aitown-hk-apply", old: `[[ "$APPROVER_APPROVED" == "true" ]] || return 0`, new: `true`}},
		{name: "bot loads the approver env", edit: edit{file: "ansible/roles/hub_ops/templates/aitown-housekeeper-bot.service.j2", old: "MemoryMax=", new: "LoadCredential=approver.env:/opt/aitown/hub/housekeeper/approver.env\nMemoryMax="}},
		{name: "ops socket world writable", edit: edit{file: "ansible/roles/hub_ops/templates/aitown-hk-ops.socket.j2", old: "SocketMode=0660", new: "SocketMode=0666"}},
		{name: "ops restarts headscale", edit: edit{file: "ansible/roles/hub_ops/files/aitown-hk-ops", old: "komodo-periphery) ;;", new: "komodo-periphery|headscale) ;;"}},
		{name: "ops runs a container", edit: edit{file: "ansible/roles/hub_ops/files/aitown-hk-ops", old: `/usr/bin/docker rm "${ids[@]}"`, new: `/usr/bin/docker run "${ids[@]}"`}},
		{name: "ops runs a compose container", edit: edit{file: "ansible/roles/hub_ops/files/aitown-hk-ops", old: `restart --no-deps "$svc"`, new: `run "$svc"`}},
		{name: "ops evals input", edit: edit{file: "ansible/roles/hub_ops/files/aitown-hk-ops", old: `die "service not allowed" 2`, new: `eval "$svc"`}},
		{name: "ops widens kanban actions", edit: edit{file: "ansible/roles/hub_ops/files/aitown-hk-ops", old: "promote|reopen|conclude) ;;", new: "promote|reopen|conclude|*) ;;"}},
		{name: "housekeeper installs tmux", edit: edit{file: "ansible/roles/hub_ops/tasks/housekeeper.yml", old: "name: aitown-hk\n    system: true", new: "name: aitown-hk\n    system: true\n\n- name: Terminal\n  ansible.builtin.apt:\n    name: tmux"}},
		{name: "launcher uses tmux", edit: edit{file: "ansible/roles/hub_ops/files/aitown-housekeeper-shell", old: `HC_BIN="/usr/local/bin/hc"`, new: `HC_BIN="/usr/bin/tmux"`}},
		{name: "herdr unpinned", edit: edit{file: "security/artifacts.lock.yaml", old: "14d9e8bc8b4a9e0118d77c32266f76d461f09b40342eb23752960bd89f59929d", new: "latest"}},
		{name: "herdr-core removed", edit: edit{file: "security/artifacts.lock.yaml", old: "- name: herdr-core", new: "- name: other-tool"}},
		{name: "omp env forwards telegram token", edit: edit{file: "cmd/aitown/housekeeper_ops.go", old: "env := []string{", new: "env := []string{\n\t\t\"TELEGRAM_BOT_TOKEN=x\","}},
		{name: "cli inherits os.Environ()", edit: edit{file: "cmd/aitown/housekeeper_ops.go", old: "env := []string{", new: "env := os.Environ() //"}},
		{name: "ops token reads secrets", edit: edit{file: "spoke/policies/rbac-housekeeper-ops.yaml", old: `resources: ["pods"]`, new: `resources: ["pods", "secrets"]`}},
		{name: "ops token execs into pods", edit: edit{file: "spoke/policies/rbac-housekeeper-ops.yaml", old: `resources: ["pods"]`, new: `resources: ["pods", "pods/exec"]`}},
		{name: "ops token gets a ClusterRoleBinding", edit: edit{file: "spoke/policies/rbac-housekeeper-ops.yaml", old: `kind: RoleBinding`, new: `kind: ClusterRoleBinding`}},
		{name: "ops token gets a ClusterRole", edit: edit{file: "spoke/policies/rbac-housekeeper-ops.yaml", old: "kind: Role\n", new: "kind: ClusterRole\n"}},
		{name: "ops token wildcard resource", edit: edit{file: "spoke/policies/rbac-housekeeper-ops.yaml", old: `resources: ["pods"]`, new: `resources: ["*"]`}},
		{name: "ops token wildcard verb", edit: edit{file: "spoke/policies/rbac-housekeeper-ops.yaml", old: `verbs: ["get", "list", "delete"]`, new: `verbs: ["*"]`}},
		{name: "ops token creates pods outside renovate jobs", edit: edit{file: "spoke/policies/rbac-housekeeper-ops.yaml", old: `verbs: ["get", "list", "delete"]`, new: `verbs: ["get", "list", "delete", "create"]`}},
		{name: "ops token creates outside renovate", edit: edit{file: "spoke/policies/rbac-housekeeper-ops.yaml", old: "namespace: renovate\nrules:", new: "namespace: ci\nrules:"}},
		{name: "ops token role in kube-system", edit: edit{file: "spoke/policies/rbac-housekeeper-ops.yaml", old: "namespace: forge\nrules:", new: "namespace: kube-system\nrules:"}},
		{name: "ops token bound to another subject", edit: edit{file: "spoke/policies/rbac-housekeeper-ops.yaml", old: "kind: ServiceAccount\n    name: housekeeper-ops", new: "kind: ServiceAccount\n    name: default"}},
		{name: "ops token automounted", edit: edit{file: "spoke/policies/rbac-housekeeper-ops.yaml", old: `automountServiceAccountToken: false`, new: `automountServiceAccountToken: true`}},
		{name: "ops drops a spoke namespace allowlist", edit: edit{file: "ansible/roles/hub_ops/files/aitown-hk-ops", old: "forge|ci|monitoring|products) ;;", new: "*) ;;"}},
		{name: "omp artifact removed", edit: edit{file: "security/artifacts.lock.yaml", old: "- name: omp", new: "- name: other-tool"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := copyFixture(t)
			applyEdit(t, dir, tc.edit)
			ids := failedIDs(AuditStatic(dir))
			if !strings.Contains(strings.Join(ids, ","), "sec-hub-housekeeper-isolation") {
				t.Fatalf("expected sec-hub-housekeeper-isolation to fail for %s, got %v", tc.name, ids)
			}
		})
	}
}
