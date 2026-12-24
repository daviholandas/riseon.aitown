package housekeeper

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func startFakeApplySocket(t *testing.T, handler func(cmd string) string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "hk-apply-sock-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "apply.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				line, _ := bufio.NewReader(c).ReadString('\n')
				_, _ = io.WriteString(c, handler(strings.TrimSpace(line)))
			}(conn)
		}
	}()
	return sock
}

func TestClassifyApplyFiles(t *testing.T) {
	t.Run("tier A factory runtime", func(t *testing.T) {
		c := ClassifyApplyFiles([]string{"factory/sandbox/__init__.py", "factory/plugin/boards.py"})
		if !c.FactoryChanged || c.HubOpsChanged || len(c.BlockedFiles) != 0 || len(c.HubConfigServices) != 0 {
			t.Fatalf("unexpected classification: %+v", c)
		}
	})

	t.Run("tier 0 tests evals omp overlay and docs do not trigger restarts", func(t *testing.T) {
		c := ClassifyApplyFiles([]string{
			"factory/tests/test_docker_gvisor_sandbox.py",
			"factory/evals/live.py",
			"factory/config/housekeeper-omp.yaml",
			"docs/en/runbooks/housekeeper.md",
			"README.md",
		})
		if c.FactoryChanged || c.HubOpsChanged || len(c.BlockedFiles) != 0 || len(c.SyncOnlyFiles) != 5 {
			t.Fatalf("unexpected tier 0 classification: %+v", c)
		}
	})

	t.Run("tier B bind-mounted hub configs", func(t *testing.T) {
		c := ClassifyApplyFiles([]string{
			"hub/sandbox/egress-allowlist.yaml",
			"hub/hermes/egress-allowlist.yaml",
			"hub/caddy/Caddyfile",
		})
		want := []string{"caddy", "hermes-egress-proxy", "sandbox-egress-proxy"}
		if !slices.Equal(c.HubConfigServices, want) || len(c.BlockedFiles) != 0 || c.FactoryChanged || c.HubOpsChanged {
			t.Fatalf("unexpected tier B classification: got=%+v want=%v", c, want)
		}
	})

	t.Run("tier C hub ops cli and skills", func(t *testing.T) {
		c := ClassifyApplyFiles([]string{
			"cmd/aitown/housekeeper_ops.go",
			"internal/housekeeper/apply.go",
			"skills/housekeeper/factory-triage/SKILL.md",
			"ansible/roles/hub_ops/files/aitown-hk-apply",
		})
		if !c.HubOpsChanged || c.FactoryChanged || len(c.BlockedFiles) != 0 {
			t.Fatalf("unexpected tier C classification: %+v", c)
		}
	})

	t.Run("tier D sets its categories", func(t *testing.T) {
		c := ClassifyApplyFiles([]string{"hub/sandbox/mise.toml", "security/artifacts.lock.yaml", "spoke/policies/namespaces.yaml"})
		if !c.RequiresOperatorApproval || !c.HubImagesChanged || !c.ToolchainsChanged || !c.ComposeOrLocksChanged ||
			!c.ArtifactsLockChanged || !c.SpokeGitOpsChanged || !c.HubOpsChanged || len(c.TierDFiles) != 3 || len(c.BlockedFiles) != 0 {
			t.Fatalf("unexpected tier D classification: %+v", c)
		}
		if c := ClassifyApplyFiles([]string{"internal/egressproxy/policy.go"}); !c.HubImagesChanged || c.ToolchainsChanged {
			t.Fatalf("image source must not sync toolchains: %+v", c)
		}
	})

	t.Run("tier E mixed with tier A fails closed", func(t *testing.T) {
		files := []string{
			"secrets/hub-core.sops.yaml", ".sops.yaml", "internal/secrets/secrets.go", "cmd/aitown/secrets_init.go",
			"hub/headscale/acl.hujson", "hub/credential-gateway/routes.yaml", "spoke/policies/rbac-hermes.yaml",
			"spoke/clusters/main/root-application.yaml", "terraform/main.tf", "ansible/hub.yml", "hub/unknown/file.yaml",
			"mystery/path.txt",
		}
		c := ClassifyApplyFiles(append([]string{"factory/sandbox/__init__.py"}, files...))
		if !c.FactoryChanged || !slices.Equal(c.BlockedFiles, files) || c.RequiresOperatorApproval || len(c.HubConfigServices) != 0 {
			t.Fatalf("expected fail-closed Tier E classification, got %+v", c)
		}
	})
}

// TestClassifyParityWithApplyScript runs classify_file from the real applier over paths of every tier.
func TestClassifyParityWithApplyScript(t *testing.T) {
	bashBin, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash unavailable")
	}
	paths := []string{
		// E
		"secrets/hub-core.sops.yaml", ".sops.yaml", "internal/secrets/secrets.go", "cmd/aitown/secrets_init.go",
		"hub/headscale/config.yaml.tmpl", "hub/headscale/acl.hujson", "hub/credential-gateway/routes.yaml",
		"spoke/admission/image-policy.yaml", "spoke/policies/rbac-hermes.yaml", "spoke/policies/psa-labels.yaml",
		"spoke/clusters/main/projects/projects.yaml", "spoke/clusters/main/root-application.yaml",
		"terraform/dns/main.tf", "bootstrap/cloud-init.yaml", "ansible/spoke.yml", "ansible/hub.yml",
		"ansible/roles/base/tasks/main.yml", "ansible/roles/nftables/tasks/main.yml", "ansible/roles/tailscale/tasks/main.yml",
		"ansible/roles/docker_gvisor/tasks/main.yml", "ansible/roles/k3s/tasks/main.yml",
		"ansible/roles/spoke_ops/tasks/main.yml", "ansible/group_vars/all.yml", "hub/compose.build.yaml", "mystery/path.txt",
		"ansible/ansible.cfg",
		// 0
		"docs/en/README.md", "factory/tests/test_x.py", "factory/evals/live.py", "factory/config/housekeeper-omp.yaml",
		"tests/x.sh", ".github/workflows/ci.yml", "scripts/validate.sh", "templates/pipelines/github/ci.yml",
		"secrets/examples/hub-core.example.yaml", "spoke/tests/policy.yaml", "README.md", "README.pt-BR.md", "AGENTS.md",
		"CONTRIBUTING.md", "CHANGELOG.md", "Makefile", ".gitignore", ".yamllint.yml", ".trivyignore.yaml", ".mise.toml",
		".sops.yaml.example", "LICENSE",
		// D
		"hub/images/hermes/Dockerfile", "hub/images/sandbox-base/Dockerfile", "cmd/sandbox-broker/main.go",
		"cmd/sandbox-egress-proxy/main.go", "cmd/credential-gateway/main.go", "internal/sandboxbroker/policy.go",
		"internal/egressproxy/policy.go", "internal/credgateway/server.go", "hub/sandbox/mise.toml", "go.mod", "go.sum",
		"hub/compose.yaml", "hub/.env.example", "security/images.lock.yaml", "security/artifacts.lock.yaml",
		"spoke/policies/namespaces.yaml", "spoke/clusters/main/platform/policies.yaml",
		// B
		"hub/sandbox/egress-allowlist.yaml", "hub/hermes/egress-allowlist.yaml", "hub/caddy/Caddyfile",
		"hub/monitoring/vmagent-scrape.yml", "hub/komodo/resources.toml",
		// A, C
		"factory/plugin/boards.py", "factory/config/execution.yaml", "cmd/aitown/main.go", "skills/x/SKILL.md",
		"ansible/roles/hub_ops/files/aitown-hk-apply", "internal/housekeeper/apply.go",
	}
	const harness = `set -e
script="$1"; shift
source "$script"
for f in "$@"; do
  reset_classification
  classify_file "$f"
  printf '%s|%s|%s|%s|%s|%s|%s|%s|%s|%s\n' "$f" "$FACTORY_CHANGED" "$HUB_OPS_CHANGED" "${HUB_CONFIG_SERVICES[*]}" \
    "${#SYNC_ONLY_FILES[@]}" "${#BLOCKED_FILES[@]}" "${#TIER_D_FILES[@]}" "$HUB_IMAGES_CHANGED $TOOLCHAINS_CHANGED" \
    "$COMPOSE_OR_LOCKS_CHANGED $SPOKE_GITOPS_CHANGED" "${BLOCKED_REASONS[*]}"
done`
	script := filepath.Join("..", "..", "ansible", "roles", "hub_ops", "files", "aitown-hk-apply")
	out, err := exec.Command(bashBin, append([]string{"-c", harness, "bash", script}, paths...)...).Output()
	if err != nil {
		t.Fatalf("classify_file harness: %v", err)
	}
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(lines) != len(paths) {
		t.Fatalf("expected %d lines, got %d", len(paths), len(lines))
	}
	for i, p := range paths {
		c := ClassifyApplyFiles([]string{p})
		want := fmt.Sprintf("%s|%t|%t|%s|%d|%d|%d|%t %t|%t %t|%s", p, c.FactoryChanged, c.HubOpsChanged,
			strings.Join(c.HubConfigServices, " "), len(c.SyncOnlyFiles), len(c.BlockedFiles), len(c.TierDFiles),
			c.HubImagesChanged, c.ToolchainsChanged, c.ComposeOrLocksChanged, c.SpokeGitOpsChanged,
			strings.Join(c.BlockedReasons, " "))
		if lines[i] != want {
			t.Errorf("Go and Bash disagree for %s:\n bash %s\n go   %s", p, lines[i], want)
		}
	}
}

func TestApplyQuerySocketRoundTrip(t *testing.T) {
	sock := startFakeApplySocket(t, func(cmd string) string {
		switch cmd {
		case "plan":
			b, _ := json.Marshal(ApplyPlan{
				Status:          "planned",
				CurrentRevision: "479f285983cc56ebbf6e0658f7703e3afe04951d",
				TargetRevision:  "32559fce4227c4f78f3c79ad98c6ee625bb3c8b6",
				ChangedFiles:    []string{"factory/sandbox/__init__.py"},
				FactoryChanged:  true,
				ActionsPlanned:  []string{"sync /opt/aitown", "recreate hermes-bootstrap and hermes"},
				Detail:          "Ready to apply",
			})
			return string(b)
		case "apply":
			b, _ := json.Marshal(ApplyPlan{
				Status:          "applied",
				CurrentRevision: "479f285983cc56ebbf6e0658f7703e3afe04951d",
				TargetRevision:  "32559fce4227c4f78f3c79ad98c6ee625bb3c8b6",
				HealthOK:        true,
				ActionsExecuted: []string{"synced", "recreated hermes"},
				Detail:          "Applied",
			})
			return string(b)
		default:
			return "error: unsupported apply command\n"
		}
	})

	ctx := context.Background()
	if _, err := ApplyQuery(ctx, sock, "apply --force"); err == nil {
		t.Fatal("expected arbitrary args rejected client-side")
	}
	if _, err := ApplyQuery(ctx, sock, "delete"); err == nil {
		t.Fatal("expected invalid action rejected client-side")
	}
	plan, err := ApplyQuery(ctx, sock, "plan")
	if err != nil || plan.Status != "planned" || !plan.FactoryChanged {
		t.Fatalf("unexpected plan: %+v err=%v", plan, err)
	}
	applied, err := ApplyQuery(ctx, sock, "apply")
	if err != nil || applied.Status != "applied" || !applied.HealthOK {
		t.Fatalf("unexpected applied: %+v err=%v", applied, err)
	}
	text := FormatApplyReportText(applied)
	if !strings.Contains(text, "status: applied") || !strings.Contains(text, "Health OK: true") {
		t.Fatalf("unexpected formatted report:\n%s", text)
	}
}

func TestAitownHKApplyScriptEndToEnd(t *testing.T) {
	bashBin, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash unavailable")
	}
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git unavailable")
	}
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq unavailable")
	}

	tmp := t.TempDir()
	optRepo := filepath.Join(tmp, "opt-aitown")
	deployRepo := filepath.Join(tmp, "deploy-repo")
	stateDir := filepath.Join(tmp, "apply-state")
	hkRepo := filepath.Join(tmp, "hk-repo")
	origin := filepath.Join(tmp, "origin.git")
	seed := filepath.Join(tmp, "seed")
	envFile := filepath.Join(tmp, "housekeeper.env")
	inspectStub := filepath.Join(tmp, "inspect-stub")
	scriptCopy := filepath.Join(tmp, "aitown-hk-apply")

	for _, d := range []string{optRepo, stateDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(inspectStub, []byte("#!/usr/bin/env bash\nprintf 'docker-engine=true\\ngvisor-runsc=true\\ntailscale=true\\nhub-compose=true\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(filepath.Join("..", "..", "ansible", "roles", "hub_ops", "files", "aitown-hk-apply"))
	if err != nil {
		t.Fatal(err)
	}
	// Redirect only host paths and allow file:// in this scratch copy (real script keeps https:// only).
	patched := string(raw)
	for old, nw := range map[string]string{
		`OPT_REPO="/opt/aitown"`:                       `OPT_REPO="` + optRepo + `"`,
		`DEPLOY_REPO="/var/lib/aitown/deploy-repo"`:    `DEPLOY_REPO="` + deployRepo + `"`,
		`STATE_DIR="/var/lib/aitown/apply-state"`:      `STATE_DIR="` + stateDir + `"`,
		`HK_REPO="/var/lib/aitown-housekeeper/repo"`:   `HK_REPO="` + hkRepo + `"`,
		`/usr/local/sbin/aitown-hk-inspect`:            inspectStub,
		`^https://[^@[:space:]]+$`:                     `^(https|file)://[^@[:space:]]+$`,
		`install -d -m 0700 -o root -g root`:           `install -d -m 0700`,
		`/usr/bin/git`:                                 gitBin,
	} {
		if !strings.Contains(patched, old) {
			t.Fatalf("expected anchor %q in aitown-hk-apply", old)
		}
		patched = strings.ReplaceAll(patched, old, nw)
	}
	if err := os.WriteFile(scriptCopy, []byte(patched), 0o755); err != nil {
		t.Fatal(err)
	}

	runGit := func(dir string, args ...string) string {
		t.Helper()
		c := exec.Command(gitBin, args...)
		c.Dir = dir
		c.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.invalid",
		)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit(tmp, "init", "--bare", "--initial-branch=main", origin)
	runGit(tmp, "clone", origin, seed)
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(seed, "add", "README.md")
	runGit(seed, "commit", "-m", "init")
	runGit(seed, "push", "-u", "origin", "main")
	rev1 := runGit(seed, "rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(optRepo, ".aitown-revision"), []byte(rev1+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envFile, []byte("HOUSEKEEPER_REPO_URL=file://"+origin+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	sudoUser := ""
	runScript := func(stdin string, args ...string) (string, string, error) {
		c := exec.Command(bashBin, append([]string{scriptCopy}, args...)...)
		c.Env = append(os.Environ(), "AITOWN_HK_ENV_FILE="+envFile, "SUDO_USER="+sudoUser)
		if stdin != "" {
			c.Stdin = strings.NewReader(stdin)
		}
		var stdout, stderr bytes.Buffer
		c.Stdout = &stdout
		c.Stderr = &stderr
		err := c.Run()
		return stdout.String(), stderr.String(), err
	}

	// 1. up-to-date via --stdio (guards EXIT trap scope under set -u).
	stdout, stderr, err := runScript("plan\n", "--stdio")
	if err != nil || strings.Contains(stderr, "unbound variable") {
		t.Fatalf("up-to-date --stdio plan failed: err=%v stderr=%s stdout=%s", err, stderr, stdout)
	}
	p1, err := parseApplyPlanJSON(stdout)
	if err != nil || p1.Status != "up-to-date" || !p1.HealthOK {
		t.Fatalf("unexpected up-to-date response: %+v err=%v raw=%q", p1, err, stdout)
	}

	// 2. Tier A planned.
	if err := os.MkdirAll(filepath.Join(seed, "factory", "sandbox"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, "factory", "sandbox", "__init__.py"), []byte("# fix\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(seed, "add", "factory/sandbox/__init__.py")
	runGit(seed, "commit", "-m", "tier a")
	runGit(seed, "push", "origin", "main")
	stdout, stderr, err = runScript("", "plan")
	if err != nil || strings.Contains(stderr, "unbound variable") {
		t.Fatalf("tier A plan failed: err=%v stderr=%s stdout=%s", err, stderr, stdout)
	}
	p2, err := parseApplyPlanJSON(stdout)
	if err != nil || p2.Status != "planned" || !p2.FactoryChanged || len(p2.BlockedFiles) != 0 {
		t.Fatalf("unexpected tier A plan: %+v err=%v raw=%q", p2, err, stdout)
	}

	// 3. Tier D plans, but applies only for an operator (sudo, not a socket).
	if err := os.MkdirAll(filepath.Join(seed, "hub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, "hub", "compose.yaml"), []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(seed, "add", "hub/compose.yaml")
	runGit(seed, "commit", "-m", "tier d")
	runGit(seed, "push", "origin", "main")
	stdout, stderr, err = runScript("", "plan")
	if err != nil || strings.Contains(stderr, "unbound variable") {
		t.Fatalf("tier D plan failed: err=%v stderr=%s stdout=%s", err, stderr, stdout)
	}
	p3, err := parseApplyPlanJSON(stdout)
	if err != nil || p3.Status != "planned" || !p3.RequiresOperatorApproval || !slices.Contains(p3.TierDFiles, "hub/compose.yaml") {
		t.Fatalf("unexpected tier D plan: %+v err=%v raw=%q", p3, err, stdout)
	}
	// Refused: the apply socket (even if SUDO_USER leaked into its environment), and a direct root call without
	// sudo, which is how aitown-hk-ops execs the applier for omp.
	for _, tc := range []struct {
		sudo, stdin string
		args        []string
	}{
		{"operator", "apply\n", []string{"--stdio"}},
		{"", "", []string{"apply"}},
		{"aitown-hk", "", []string{"apply"}},
	} {
		sudoUser = tc.sudo
		stdout, stderr, err = runScript(tc.stdin, tc.args...)
		p, perr := parseApplyPlanJSON(stdout)
		if err != nil || perr != nil || p.Status != "approval_required" {
			t.Fatalf("sudo=%q args=%v: want approval_required, got %+v err=%v/%v stderr=%s", tc.sudo, tc.args, p, err, perr, stderr)
		}
	}
	if rev, _ := os.ReadFile(filepath.Join(optRepo, ".aitown-revision")); strings.TrimSpace(string(rev)) != rev1 {
		t.Fatalf("refused apply must not mutate the Hub, revision is %q", rev)
	}
	sudoUser = ""

	// 4. Operator Tier D rollout with stubbed aitown, make and docker.
	sudoUser = "operator"
	calls := filepath.Join(tmp, "calls.log")
	ctl := filepath.Join(tmp, "ctl")
	stubs := map[string]string{
		"aitown-stub": `echo "aitown $*" >>"$CALLS"
case "$1 $2" in
  "security audit") echo '{"status":"success","failed":0}' ;;
  "setup hub-images-sync")
    if [[ -e "$CTL/waiting" ]]; then echo '{"status":"waiting_ci","missing":["hermes"]}'; else echo '{"status":"synced"}'; fi ;;
  "gitops publish") [[ "$GH_TOKEN" == "gitops-token" ]] || exit 1; echo '{"status":"published"}' ;;
esac`,
		"make-stub":   `echo "make $*" >>"$CALLS"; [[ ! -e "$CTL/make-fails" ]]`,
		"docker-stub": `echo "docker $*" >>"$CALLS"; if [[ "$1" == "wait" ]]; then echo 0; fi`,
	}
	for name, body := range stubs {
		content := "#!/usr/bin/env bash\nCALLS=" + calls + "\nCTL=" + ctl + "\n" + body + "\n"
		if err := os.WriteFile(filepath.Join(tmp, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for old, stub := range map[string]string{
		"/usr/local/bin/aitown ": "aitown-stub ",
		"/usr/bin/make ":         "make-stub ",
		"/usr/bin/docker ":       "docker-stub ",
	} {
		patched = strings.ReplaceAll(patched, old, filepath.Join(tmp, stub))
	}
	if err := os.WriteFile(scriptCopy, []byte(patched), 0o755); err != nil {
		t.Fatal(err)
	}
	for rel, body := range map[string]string{"hub/images/sandbox-base/Dockerfile": "FROM x\n", "spoke/policies/namespaces.yaml": "a: 1\n"} {
		if err := os.MkdirAll(filepath.Join(seed, filepath.Dir(rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(seed, rel), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(seed, "add", rel)
	}
	runGit(seed, "commit", "-m", "tier d images and spoke")
	runGit(seed, "push", "origin", "main")
	head := runGit(seed, "rev-parse", "HEAD")
	for _, d := range []string{ctl, filepath.Join(optRepo, "hub", "housekeeper")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(optRepo, "hub", ".env"), []byte("AITOWN_REPOSITORY=example-owner/example-repo\nDOMAIN=apps.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	applyD := func() (ApplyPlan, string, error) {
		t.Helper()
		_ = os.Remove(calls)
		stdout, stderr, err := runScript("", "apply")
		logged, _ := os.ReadFile(calls)
		if err != nil {
			return ApplyPlan{}, string(logged), fmt.Errorf("%w: %s %s", err, stdout, stderr)
		}
		p, err := parseApplyPlanJSON(stdout)
		return p, string(logged), err
	}
	revision := func() string {
		b, _ := os.ReadFile(filepath.Join(optRepo, ".aitown-revision"))
		return strings.TrimSpace(string(b))
	}

	p, logged, err := applyD()
	if err != nil || p.Status != "blocked" || revision() != rev1 || strings.Contains(logged, "make ") {
		t.Fatalf("missing gitops.env must block before mutating: %+v err=%v calls=%s", p, err, logged)
	}
	if err := os.WriteFile(filepath.Join(optRepo, "hub", "housekeeper", "gitops.env"),
		[]byte("GITOPS_REPO_URL=\"https://github.com/example-owner/example-gitops.git\"\nGITOPS_GH_TOKEN=\"gitops-token\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ctl, "waiting"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	p, logged, err = applyD()
	if err != nil || p.Status != "waiting_ci" || !slices.Equal(p.MissingImages, []string{"hermes"}) || revision() != rev1 || strings.Contains(logged, "make ") {
		t.Fatalf("waiting_ci must not mutate: %+v err=%v calls=%s", p, err, logged)
	}
	_ = os.Remove(filepath.Join(ctl, "waiting"))
	if err := os.WriteFile(filepath.Join(ctl, "make-fails"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err = applyD(); err == nil || revision() != rev1 {
		t.Fatalf("a failed rollout must keep the old revision: err=%v revision=%s", err, revision())
	}
	_ = os.Remove(filepath.Join(ctl, "make-fails"))
	p, logged, err = applyD()
	if err != nil || p.Status != "applied" || revision() != head {
		t.Fatalf("operator tier D apply failed: %+v err=%v calls=%s", p, err, logged)
	}
	last := -1
	for _, want := range []string{"aitown security audit", "aitown setup hub-images-sync", "hub-images-pull", "up -d --no-build --pull never\n", "hub-toolchains-sync", "aitown gitops publish"} {
		at := strings.Index(logged, want)
		if at <= last {
			t.Fatalf("expected %q in order in:\n%s", want, logged)
		}
		last = at
	}
	if strings.Contains(logged, "gitops-token") {
		t.Fatalf("token leaked on argv: %s", logged)
	}
	sudoUser = ""

	// 5. Extra argument rejected.
	if _, _, err := runScript("", "plan", "extra"); err == nil {
		t.Fatal("expected extra argument rejected")
	}
}
