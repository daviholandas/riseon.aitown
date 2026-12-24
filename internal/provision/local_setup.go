package provision

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// SetupOptions configures root-executed local VPS convergence for Hub or Spoke.
type SetupOptions struct {
	Role          string // hub | spoke
	RepoDir       string
	AdminUser     string
	GitOpsRepoURL string
	GitOpsBranch  string
	DryRun        bool
	ApprovePlan   string
	RunLocal      func(ctx context.Context, dir, name string, args ...string) error
	// LookupDockerGID discovers the host docker group id (default: LookupDockerGID). Test seam.
	LookupDockerGID func() (string, error)
	// HostHasIP reports whether an IP is configured on this host (default: HostHasIP). Test seam.
	HostHasIP func(ip string) bool
	// StateDir holds Hub convergence markers (default /var/lib/aitown). Test seam.
	StateDir string
}

// StatusAwaitingTailnet is the Hub setup status when HUB_TAILNET_IP is not on this host yet: only Headscale runs,
// because Caddy binds HUB_TAILNET_IP:443 and the tailnet only exists once Headscale is up and the nodes joined.
const StatusAwaitingTailnet = "awaiting-tailnet"

// AwaitingTailnetNext is what the operator does after a setup that ended in StatusAwaitingTailnet.
const AwaitingTailnetNext = "Join the nodes (aitown configure tailnet join --target hub, then spoke and workstation), put the " +
	"reported IPs in HUB_TAILNET_IP and SPOKE_TAILNET_IP of the hub-core profile, run aitown configure secrets apply --target hub, " +
	"then re-run the same provision or setup command"

// HostHasIP reports whether ip is assigned to one of this host's network interfaces.
func HostHasIP(ip string) bool {
	want := net.ParseIP(strings.TrimSpace(ip))
	if want == nil {
		return false
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.Equal(want) {
			return true
		}
	}
	return false
}

// PlanSetup computes the deterministic SHA-256 plan for local Hub or Spoke convergence.
// Commands use canonical repo-relative paths so the plan hash matches across workstation and VPS.
func PlanSetup(role, repoDir string) (Plan, error) {
	_ = repoDir
	role = strings.ToLower(strings.TrimSpace(role))
	if role != "hub" && role != "spoke" {
		return Plan{}, fmt.Errorf("invalid role %q (allowed: hub, spoke)", role)
	}
	p := Plan{
		Action: "setup-" + role,
		Target: role,
		Steps: []PlanStep{
			{
				ID:          "ansible-check",
				Target:      role,
				Description: "Syntax-check Ansible playbook for " + role,
				Command:     fmt.Sprintf("ansible-playbook --syntax-check -i localhost, ansible/%s.yml", role),
			},
			{
				ID:          "ansible-converge",
				Target:      role,
				Description: "Apply hardened OS, nftables, Tailscale, and " + role + " runtime roles",
				Command:     fmt.Sprintf("ansible-playbook -i localhost, -c local ansible/%s.yml", role),
			},
		},
	}
	if role == "hub" {
		p.Steps = append(p.Steps,
			PlanStep{
				ID:          "hub-env",
				Target:      "hub",
				Description: "Render hub/headscale/config.yaml and write the host docker GID (DOCKER_GID, BROKER_SOCKET_GID) into hub/.env",
				Command:     "aitown setup hub-env (discover `getent group docker`, upsert DOCKER_GID/BROKER_SOCKET_GID in hub/.env)",
			},
			PlanStep{
				ID:          "hub-images-verify-pull",
				Target:      "hub",
				Description: "Verify the cosign signature and SLSA provenance of the project Hub images, then pull them and the digest-pinned third-party images",
				Command:     "make hub-images-pull AITOWN_REPOSITORY=<owner>/<repo>",
			},
			PlanStep{
				ID:          "hub-compose",
				Target:      "hub",
				Description: "Bring up the Hub compose stack from the verified, pre-pulled images (no local builds, no registry pulls)",
				Command:     "docker compose -f hub/compose.yaml up -d --no-build --pull never",
			},
			PlanStep{
				ID:          "hub-toolchains-sync",
				Target:      "hub",
				Description: "When the sandbox base digest or hub/sandbox/mise.toml changed, refresh the /toolchains volume and reprobe the executor capabilities",
				Command:     "make hub-toolchains-sync",
			})
	} else {
		p.Steps = append(p.Steps, PlanStep{
			ID:          "spoke-policies",
			Target:      "spoke",
			Description: "Converge K3s + checksum-verified Argo CD, seed Spoke namespace PSA, NetworkPolicies, RBAC and quotas once, then apply the root Argo CD app (bootstrap project); Argo CD reconciles spoke/policies from then on",
			Command:     "k3s kubectl apply -f spoke/policies/<seed manifests> -f spoke/clusters/main/root-application.yaml",
		})
	}
	p.ComputeHash()
	return p, nil
}

// seedPolicyDeferred lists spoke/policies manifests that must NOT be part of the first-boot seed: they need CRDs
// installed later by Argo CD (Envoy Gateway), so a first-boot `kubectl apply` would fail on them and abort the
// bootstrap before the root app is applied. The `platform-gateway-policy` Application syncs them after Envoy Gateway.
var seedPolicyDeferred = map[string]bool{"gateway-policy.yaml": true}

// seedPolicyManifests returns the spoke/policies manifests applied imperatively exactly once, at first boot, so that
// namespaces, Pod Security labels and default-deny NetworkPolicies exist before Argo CD syncs anything. From the
// first sync on, the `platform-policies` Application owns and self-heals the same files (ADR-0008). Sub-directories
// (seccomp profiles are node files, not manifests) are ignored, mirroring the Application's non-recursive include.
func seedPolicyManifests(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", dir, err)
	}
	var files []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || seedPolicyDeferred[name] || filepath.Ext(name) != ".yaml" {
			continue
		}
		files = append(files, filepath.Join(dir, name))
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no policy manifests found in %s", dir)
	}
	sort.Strings(files)
	return files, nil
}

// headscaleAppliedFile records, next to the rendered config, the SHA-256 of the config headscale was last started with.
const headscaleAppliedFile = "config.yaml.applied"

// caddyAppliedFile records, next to Caddyfile, the SHA-256 of Caddyfile that aitown-caddy was last started with.
const caddyAppliedFile = "Caddyfile.applied"

// configFileAppliedState reports whether a single-file bind-mounted config changed since its container last started
// (so `docker compose up -d` alone would keep the stale mount). markApplied records the digest only after `up` succeeds,
// so a run that stopped in between is completed by the next one.
func configFileAppliedState(configPath, markerName string) (stale bool, markApplied func() error, err error) {
	rendered, err := os.ReadFile(configPath)
	if err != nil {
		return false, nil, fmt.Errorf("read %s: %w", configPath, err)
	}
	digest := fmt.Sprintf("%x\n", sha256.Sum256(rendered))
	marker := filepath.Join(filepath.Dir(configPath), markerName)
	applied, err := os.ReadFile(marker)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, nil, fmt.Errorf("read %s: %w", marker, err)
	}
	return string(applied) != digest, func() error { return atomicWriteFile(marker, []byte(digest), 0o644) }, nil
}

func headscaleConfigState(configPath string) (stale bool, markApplied func() error, err error) {
	return configFileAppliedState(configPath, headscaleAppliedFile)
}

func caddyConfigState(configPath string) (stale bool, markApplied func() error, err error) {
	return configFileAppliedState(configPath, caddyAppliedFile)
}

// defaultStateDir is where the Hub keeps its convergence markers.
const defaultStateDir = "/var/lib/aitown"

// toolchainsAppliedFile records the SHA-256 of the sandbox base digest and hub/sandbox/mise.toml last synced into
// the /toolchains volume.
const toolchainsAppliedFile = "sandbox-toolchains.applied"

const toolchainsInitService = "sandbox-toolchains-init"

const reprobeCapabilitiesPy = "import sys; sys.path.insert(0, '/opt/aitown/factory/plugin'); " +
	"import boards, project_contract; project_contract.probe_executor_capabilities(boards.FactoryContext())"

// existingImagesEnvPath returns the images env file when it exists, "" when it does not.
func existingImagesEnvPath() (string, error) {
	path := HubImagesEnvPath()
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", fmt.Errorf("stat %s: %w", path, err)
	}
	return path, nil
}

// composeEnvFileArgs returns the layered `--env-file` flags of every Hub compose command: hub/.env, then the verified
// image digests (the later file wins). Compose stops loading .env implicitly once any --env-file is given.
func composeEnvFileArgs(repoDir string) ([]string, error) {
	args := []string{"--env-file", filepath.Join(repoDir, "hub", ".env")}
	images, err := existingImagesEnvPath()
	if err != nil {
		return nil, err
	}
	if images != "" {
		args = append(args, "--env-file", images)
	}
	return args, nil
}

func composeDefinesService(composePath, service string) (bool, error) {
	raw, err := os.ReadFile(composePath)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", composePath, err)
	}
	var compose struct {
		Services map[string]yaml.Node `yaml:"services"`
	}
	if err := yaml.Unmarshal(raw, &compose); err != nil {
		return false, fmt.Errorf("parse %s: %w", composePath, err)
	}
	_, ok := compose.Services[service]
	return ok, nil
}

// syncHubToolchains refreshes the /toolchains volume when the sandbox base digest or mise.toml changed. A failed sync
// is an error and leaves the marker stale; the capability reprobe is best-effort and only reported in note.
func syncHubToolchains(ctx context.Context, opts SetupOptions, execFn func(context.Context, string, string, ...string) error) (note string, err error) {
	defined, err := composeDefinesService(filepath.Join(opts.RepoDir, "hub", "compose.yaml"), toolchainsInitService)
	if err != nil || !defined {
		return "", err
	}
	envPath := filepath.Join(opts.RepoDir, "hub", ".env")
	vals, err := parseDotenvFile(envPath)
	if err != nil {
		return "", err
	}
	images, err := existingImagesEnvPath()
	if err != nil {
		return "", err
	}
	digestVar := HubImageDigestVar("sandbox-base")
	digest := vals[digestVar]
	if images != "" {
		overrides, err := parseDotenvFile(images)
		if err != nil {
			return "", err
		}
		if v := overrides[digestVar]; v != "" {
			digest = v
		}
	}
	misePath := filepath.Join(opts.RepoDir, "hub", "sandbox", "mise.toml")
	mise, err := os.ReadFile(misePath)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", misePath, err)
	}
	want := fmt.Sprintf("%x\n", sha256.Sum256(append([]byte(digest+"\n"), mise...)))
	stateDir := opts.StateDir
	if stateDir == "" {
		stateDir = defaultStateDir
	}
	marker := filepath.Join(stateDir, toolchainsAppliedFile)
	applied, err := os.ReadFile(marker)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read %s: %w", marker, err)
	}
	if string(applied) == want {
		return "", nil
	}
	args := []string{"hub-toolchains-sync", "AITOWN_ENV_FILE=" + envPath}
	if images != "" {
		args = append(args, HubImagesEnvVar+"="+images)
	}
	if err := execFn(ctx, opts.RepoDir, "make", args...); err != nil {
		return "", fmt.Errorf("sync sandbox toolchains: %w", err)
	}
	if err := execFn(ctx, opts.RepoDir, "docker", "exec", "aitown-hermes", "python3", "-c", reprobeCapabilitiesPy); err != nil {
		note = "sandbox toolchains synced; executor capability reprobe skipped (Hermes not ready): " + err.Error()
	}
	if err := atomicWriteFile(marker, []byte(want), 0o644); err != nil {
		return "", fmt.Errorf("write %s: %w", marker, err)
	}
	return note, nil
}

func defaultLocalExec(ctx context.Context, dir, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.Stdout = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s failed: %w (%s)", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// ApplySetup executes local Hub or Spoke setup after validating the explicit SHA-256 plan approval hash.
func ApplySetup(ctx context.Context, opts SetupOptions) (ExecutionReport, error) {
	plan, err := PlanSetup(opts.Role, opts.RepoDir)
	if err != nil {
		return ExecutionReport{}, err
	}
	if opts.DryRun {
		return ExecutionReport{DryRun: true, Plan: plan, Status: "planned"}, nil
	}
	if strings.TrimSpace(opts.ApprovePlan) == "" || strings.TrimSpace(opts.ApprovePlan) != plan.Hash {
		return ExecutionReport{}, fmt.Errorf("plan approval hash mismatch: re-run with --approve-plan %s", plan.Hash)
	}
	execFn := opts.RunLocal
	if execFn == nil {
		execFn = defaultLocalExec
	}
	playbook := filepath.Join(opts.RepoDir, "ansible", opts.Role+".yml")
	if _, statErr := os.Stat(playbook); statErr != nil {
		return ExecutionReport{}, fmt.Errorf("missing playbook %s: %w", playbook, statErr)
	}
	ansibleArgs := []string{"-i", "localhost,", "-c", "local"}
	if admin := strings.TrimSpace(opts.AdminUser); admin != "" {
		if err := ValidateAdminUser(admin); err != nil {
			return ExecutionReport{}, err
		}
		ansibleArgs = append(ansibleArgs, "-e", "admin_user="+admin)
	}
	ansibleArgs = append(ansibleArgs, playbook)

	if err := execFn(ctx, opts.RepoDir, "ansible-playbook", ansibleArgs...); err != nil {
		return ExecutionReport{}, err
	}
	var detail string
	if opts.Role == "hub" {
		tmplPath := filepath.Join(opts.RepoDir, "hub", "headscale", "config.yaml.tmpl")
		recreateHeadscale, markHeadscaleApplied := false, func() error { return nil }
		if _, statErr := os.Stat(tmplPath); statErr == nil {
			rendered, err := RenderHubHeadscaleConfig(opts.RepoDir)
			if err != nil {
				return ExecutionReport{}, err
			}
			if recreateHeadscale, markHeadscaleApplied, err = headscaleConfigState(rendered); err != nil {
				return ExecutionReport{}, err
			}
		}
		if _, err := EnsureHubRuntimeEnv(opts.RepoDir, opts.LookupDockerGID); err != nil {
			return ExecutionReport{}, err
		}
		imagesRepo, err := hubImagesRepository(opts.RepoDir)
		if err != nil {
			return ExecutionReport{}, err
		}
		// Fail closed: verify signatures/provenance, then pull the verified digests (and tag the sandbox
		// base) and the digest-pinned third-party images BEFORE anything starts, since `up` never pulls.
		// `make hub-images-pull` depends on `hub-images-verify`.
		if err := execFn(ctx, opts.RepoDir, "make", "hub-images-pull",
			"AITOWN_REPOSITORY="+imagesRepo,
			"AITOWN_ENV_FILE="+filepath.Join(opts.RepoDir, "hub", ".env"),
			HubImagesEnvVar+"="+HubImagesEnvPath()); err != nil {
			return ExecutionReport{}, err
		}
		composePath := filepath.Join(opts.RepoDir, "hub", "compose.yaml")
		hostHasIP := opts.HostHasIP
		if hostHasIP == nil {
			hostHasIP = HostHasIP
		}
		envVals, err := parseDotenvFile(filepath.Join(opts.RepoDir, "hub", ".env"))
		if err != nil {
			return ExecutionReport{}, err
		}
		envFileArgs, err := composeEnvFileArgs(opts.RepoDir)
		if err != nil {
			return ExecutionReport{}, err
		}
		up := append(append([]string{"compose"}, envFileArgs...), "-f", composePath, "up", "-d", "--no-build", "--pull", "never")
		startHeadscale := func() error {
			args := slices.Clone(up)
			if recreateHeadscale {
				args = append(args, "--force-recreate")
			}
			if err := execFn(ctx, opts.RepoDir, "docker", append(args, "headscale")...); err != nil {
				return err
			}
			return markHeadscaleApplied()
		}
		if tailnetIP := strings.TrimSpace(envVals["HUB_TAILNET_IP"]); tailnetIP == "" || !hostHasIP(tailnetIP) {
			// First boot: the tailnet does not exist yet. Start Headscale alone instead of failing on Caddy.
			if err := startHeadscale(); err != nil {
				return ExecutionReport{}, err
			}
			shown := tailnetIP
			if shown == "" {
				shown = "(unset)"
			}
			return ExecutionReport{
				Plan:    plan,
				Applied: []bool{true},
				Status:  StatusAwaitingTailnet,
				Detail:  fmt.Sprintf("only headscale started: HUB_TAILNET_IP %s is not on this host. %s", shown, AwaitingTailnetNext),
			}, nil
		}
		// `up` does not recreate a service whose definition is unchanged, so a re-rendered config needs its own step.
		if recreateHeadscale {
			if err := startHeadscale(); err != nil {
				return ExecutionReport{}, err
			}
		}
		caddyfilePath := filepath.Join(opts.RepoDir, "hub", "caddy", "Caddyfile")
		if _, statErr := os.Stat(caddyfilePath); statErr == nil {
			recreateCaddy, markCaddyApplied, err := caddyConfigState(caddyfilePath)
			if err != nil {
				return ExecutionReport{}, err
			}
			if recreateCaddy {
				args := append(slices.Clone(up), "--force-recreate", "caddy")
				if err := execFn(ctx, opts.RepoDir, "docker", args...); err != nil {
					return ExecutionReport{}, err
				}
				if err := markCaddyApplied(); err != nil {
					return ExecutionReport{}, err
				}
			}
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return ExecutionReport{}, fmt.Errorf("stat %s: %w", caddyfilePath, statErr)
		}
		if err := execFn(ctx, opts.RepoDir, "docker", up...); err != nil {
			return ExecutionReport{}, err
		}
		if detail, err = syncHubToolchains(ctx, opts, execFn); err != nil {
			return ExecutionReport{}, err
		}
	} else {
		policiesDir := filepath.Join(opts.RepoDir, "spoke", "policies")
		seed, err := seedPolicyManifests(policiesDir)
		if err != nil {
			return ExecutionReport{}, err
		}
		rootApp := filepath.Join(opts.RepoDir, "spoke", "clusters", "main", "root-application.yaml")
		applyArgs := []string{"kubectl", "apply"}
		for _, f := range seed {
			applyArgs = append(applyArgs, "-f", f)
		}
		if err := execFn(ctx, opts.RepoDir, "k3s", applyArgs...); err != nil {
			return ExecutionReport{}, err
		}
		if strings.TrimSpace(opts.GitOpsRepoURL) != "" || strings.TrimSpace(opts.GitOpsBranch) != "" {
			rendered, err := RenderRootApplicationYAML(opts.RepoDir, opts.GitOpsRepoURL, opts.GitOpsBranch)
			if err != nil {
				return ExecutionReport{}, err
			}
			tmp, err := os.CreateTemp("", "aitown-root-app-*.yaml")
			if err != nil {
				return ExecutionReport{}, fmt.Errorf("create temp root application: %w", err)
			}
			tmpName := tmp.Name()
			defer os.Remove(tmpName)
			if _, err := tmp.Write(rendered); err != nil {
				_ = tmp.Close()
				return ExecutionReport{}, err
			}
			if err := tmp.Close(); err != nil {
				return ExecutionReport{}, err
			}
			rootApp = tmpName
		}
		if err := execFn(ctx, opts.RepoDir, "k3s", "kubectl", "apply", "-f", rootApp); err != nil {
			return ExecutionReport{}, err
		}
	}
	if os.Geteuid() == 0 && opts.Role == "hub" {
		_ = os.MkdirAll("/var/lib/aitown", 0o750)
		_ = os.WriteFile(fmt.Sprintf("/var/lib/aitown/%s-ready", opts.Role), []byte(plan.Hash+"\n"), 0o600)
	}
	if len(plan.Steps) == 0 {
		return ExecutionReport{}, errors.New("empty setup plan")
	}
	return ExecutionReport{
		DryRun:  false,
		Plan:    plan,
		Applied: []bool{true},
		Status:  "applied",
		Detail:  detail,
	}, nil
}
