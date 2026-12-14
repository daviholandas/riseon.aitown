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
			"AITOWN_ENV_FILE="+filepath.Join(opts.RepoDir, "hub", ".env")); err != nil {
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
		up := []string{"compose", "-f", composePath, "up", "-d", "--no-build", "--pull", "never"}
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
	}, nil
}
