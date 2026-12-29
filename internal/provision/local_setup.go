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
	"strings"

	"gopkg.in/yaml.v3"
)

// SetupOptions configures root-executed local VPS convergence for the Bright.
type SetupOptions struct {
	Role        string // bright
	RepoDir     string
	AdminUser   string
	DryRun      bool
	ApprovePlan string
	RunLocal    func(ctx context.Context, dir, name string, args ...string) error
	// LookupDockerGID discovers the host docker group id (default: LookupDockerGID). Test seam.
	LookupDockerGID func() (string, error)
	// HostHasIP reports whether an IP is configured on this host (default: HostHasIP). Test seam.
	HostHasIP func(ip string) bool
	// StateDir holds Bright convergence markers (default /var/lib/aitown). Test seam.
	StateDir string
}

// StatusAwaitingTailnet is the Bright setup status when BRIGHT_TAILNET_IP is not on this host yet: only Headscale runs,
// because Caddy binds BRIGHT_TAILNET_IP:443 and the tailnet only exists once Headscale is up and the nodes joined.
const StatusAwaitingTailnet = "awaiting-tailnet"

// AwaitingTailnetNext is what the operator does after a setup that ended in StatusAwaitingTailnet.
const AwaitingTailnetNext = "Join the nodes (aitown provision tailnet join --target bright, then handover and workstation), put the " +
	"reported IPs in BRIGHT_TAILNET_IP and HANDOVER_TAILNET_IP of the bright-core profile, run aitown secrets apply --target bright, " +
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

// PlanSetup computes the deterministic SHA-256 plan for local Bright convergence.
// Commands use canonical repo-relative paths so the plan hash matches across workstation and VPS.
func PlanSetup(role, repoDir string) (Plan, error) {
	_ = repoDir
	role = strings.ToLower(strings.TrimSpace(role))
	if role != "bright" {
		return Plan{}, fmt.Errorf("invalid role %q (allowed: bright)", role)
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
	p.Steps = append(p.Steps,
		PlanStep{
			ID:          "bright-env",
			Target:      "bright",
			Description: "Render nodes/bright/headscale/config.yaml and write the host docker GID (DOCKER_GID, BROKER_SOCKET_GID) into nodes/bright/.env",
			Command:     "nodes/bright/.env (discover `getent group docker`, upsert DOCKER_GID/BROKER_SOCKET_GID in nodes/bright/.env)",
		},
		PlanStep{
			ID:          "bright-images-verify-pull",
			Target:      "bright",
			Description: "Verify the cosign signature and SLSA provenance of the project Bright images, then pull them and the digest-pinned third-party images",
			Command:     "make bright-images-pull AITOWN_REPOSITORY=<owner>/<repo>",
		},
		PlanStep{
			ID:          "bright-compose",
			Target:      "bright",
			Description: "Bring up the Bright compose stack from the verified, pre-pulled images (no local builds, no registry pulls)",
			Command:     "docker compose -f nodes/bright/compose.yaml up -d --no-build --pull never",
		},
		PlanStep{
			ID:          "bright-toolchains-sync",
			Target:      "bright",
			Description: "When the sandbox base digest or nodes/bright/sandbox/mise.toml changed, refresh the /toolchains volume",
			Command:     "make bright-toolchains-sync",
		})
	p.ComputeHash()
	return p, nil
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

// defaultStateDir is where the Bright keeps its convergence markers.
const defaultStateDir = "/var/lib/aitown"

// toolchainsAppliedFile records the SHA-256 of the sandbox base digest and nodes/bright/sandbox/mise.toml last synced into
// the /toolchains volume.
const toolchainsAppliedFile = "sandbox-toolchains.applied"

const toolchainsInitService = "sandbox-toolchains-init"

// existingImagesEnvPath returns the images env file when it exists, "" when it does not.
func existingImagesEnvPath() (string, error) {
	path := BrightImagesEnvPath()
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", fmt.Errorf("stat %s: %w", path, err)
	}
	return path, nil
}

// composeEnvFileArgs returns the layered `--env-file` flags of every Bright compose command: nodes/bright/.env, then the verified
// image digests (the later file wins). Compose stops loading .env implicitly once any --env-file is given.
func composeEnvFileArgs(repoDir string) ([]string, error) {
	args := []string{"--env-file", filepath.Join(repoDir, "nodes", "bright", ".env")}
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

// syncBrightToolchains refreshes the /toolchains volume when the sandbox base digest or mise.toml changed. A failed sync
// leaves the marker stale.
func syncBrightToolchains(ctx context.Context, opts SetupOptions, execFn func(context.Context, string, string, ...string) error) (string, error) {
	defined, err := composeDefinesService(filepath.Join(opts.RepoDir, "nodes", "bright", "compose.yaml"), toolchainsInitService)
	if err != nil || !defined {
		return "", err
	}
	envPath := filepath.Join(opts.RepoDir, "nodes", "bright", ".env")
	vals, err := parseDotenvFile(envPath)
	if err != nil {
		return "", err
	}
	images, err := existingImagesEnvPath()
	if err != nil {
		return "", err
	}
	digestVar := BrightImageDigestVar("sandbox-base")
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
	misePath := filepath.Join(opts.RepoDir, "nodes", "bright", "sandbox", "mise.toml")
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
	args := []string{"bright-toolchains-sync", "AITOWN_ENV_FILE=" + envPath}
	if images != "" {
		args = append(args, BrightImagesEnvVar+"="+images)
	}
	if err := execFn(ctx, opts.RepoDir, "make", args...); err != nil {
		return "", fmt.Errorf("sync sandbox toolchains: %w", err)
	}
	if err := atomicWriteFile(marker, []byte(want), 0o644); err != nil {
		return "", fmt.Errorf("write %s: %w", marker, err)
	}
	return "sandbox toolchains synced", nil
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

// ApplySetup executes local Bright setup after validating the explicit SHA-256 plan approval hash.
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
	tmplPath := filepath.Join(opts.RepoDir, "nodes", "bright", "headscale", "config.yaml.tmpl")
	recreateHeadscale, markHeadscaleApplied := false, func() error { return nil }
	if _, statErr := os.Stat(tmplPath); statErr == nil {
		rendered, err := RenderBrightHeadscaleConfig(opts.RepoDir)
		if err != nil {
			return ExecutionReport{}, err
		}
		if recreateHeadscale, markHeadscaleApplied, err = headscaleConfigState(rendered); err != nil {
			return ExecutionReport{}, err
		}
	}
	if _, err := EnsureBrightRuntimeEnv(opts.RepoDir, opts.LookupDockerGID); err != nil {
		return ExecutionReport{}, err
	}
	imagesRepo, err := brightImagesRepository(opts.RepoDir)
	if err != nil {
		return ExecutionReport{}, err
	}
	// Fail closed: verify signatures/provenance, then pull the verified digests (and tag the sandbox
	// base) and the digest-pinned third-party images BEFORE anything starts, since `up` never pulls.
	// `make bright-images-pull` depends on `bright-images-verify`.
	if err := execFn(ctx, opts.RepoDir, "make", "bright-images-pull",
		"AITOWN_REPOSITORY="+imagesRepo,
		"AITOWN_ENV_FILE="+filepath.Join(opts.RepoDir, "nodes", "bright", ".env"),
		BrightImagesEnvVar+"="+BrightImagesEnvPath()); err != nil {
		return ExecutionReport{}, err
	}
	composePath := filepath.Join(opts.RepoDir, "nodes", "bright", "compose.yaml")
	hostHasIP := opts.HostHasIP
	if hostHasIP == nil {
		hostHasIP = HostHasIP
	}
	envVals, err := parseDotenvFile(filepath.Join(opts.RepoDir, "nodes", "bright", ".env"))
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
	if tailnetIP := strings.TrimSpace(envVals["BRIGHT_TAILNET_IP"]); tailnetIP == "" || !hostHasIP(tailnetIP) {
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
			Detail:  fmt.Sprintf("only headscale started: BRIGHT_TAILNET_IP %s is not on this host. %s", shown, AwaitingTailnetNext),
		}, nil
	}
	// `up` does not recreate a service whose definition is unchanged, so a re-rendered config needs its own step.
	if recreateHeadscale {
		if err := startHeadscale(); err != nil {
			return ExecutionReport{}, err
		}
	}
	caddyfilePath := filepath.Join(opts.RepoDir, "nodes", "bright", "caddy", "Caddyfile")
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
	if detail, err = syncBrightToolchains(ctx, opts, execFn); err != nil {
		return ExecutionReport{}, err
	}

	if os.Geteuid() == 0 && opts.Role == "bright" {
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
