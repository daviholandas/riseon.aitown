// Package sandboxbroker implements a restricted container lifecycle broker for AI Town Bright.
// It is the only service that accesses the Docker socket, enforcing gVisor (runsc),
// pinned allowlisted images, capability drops, read-only rootfs, and isolated networking.
package sandboxbroker

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/daviholandas/riseon.aitown/internal/fsx"
)

var (
	taskIDRegexp  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	envNameRegexp = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// Policy defines immutable security bounds enforced on all sandbox container requests.
type Policy struct {
	AllowedImages    []string
	Runtime          string
	SandboxNetwork   string
	WorkspacesVolume string
	ToolchainsVolume string
	// WorkspacesRoot is where the broker itself mounts the workspaces volume so it can create
	// the per-task subdirectory (Docker requires a volume Subpath to exist). Empty disables creation.
	WorkspacesRoot string
	EgressProxyURL string
	NoProxy        string
	MaxConcurrent  int
	MaxMemoryBytes int64
	// MaxSwapBytes caps the swap a sandbox may use above its memory. A sandbox gets a quarter of its memory as
	// swap, never more than this, so one sandbox can neither fill the host swap nor thrash it for long: without
	// an explicit limit Docker grants a container as much swap as memory, which is how a 2 GiB sandbox took
	// another 2 GiB of host swap before the kernel killed it.
	MaxSwapBytes  int64
	MaxNanoCPUs   int64
	MaxPids       int64
	MaxTTLSeconds int
	// MaxTotalMemoryBytes caps the sum of the memory limits of the open sandboxes. Any number of agents may run
	// at the same time (ADR-0016): instead of a fixed count, the broker answers 429 when one more sandbox does
	// not fit in this pool. Zero disables the check.
	MaxTotalMemoryBytes int64
	// DefaultExecSeconds applies when an exec request omits timeout_seconds.
	DefaultExecSeconds int
	// MaxExecSeconds is the exec duration ceiling (never above MaxTTLSeconds, see ExecCeiling).
	MaxExecSeconds int
	// MaxDiskBytes bounds what one sandbox keeps on the disk outside the project: caches, build temporaries and the
	// home directory. Docker named volumes on ext4 lack unprivileged per-subpath hard quotas, so the broker
	// enforces this limit by monitoring disk usage and stopping the offending sandbox.
	MaxDiskBytes int64
}

const (
	// ManagedByLabel and TaskIDLabel mark broker-managed sandboxes.
	ManagedByLabel = "aitown.io/managed-by"
	ManagedByValue = "sandbox-broker"
	TaskIDLabel    = "aitown.io/task-id"
	// MemoryMBLabel carries the memory limit of a sandbox in MiB, so the broker can bound the total memory of
	// the open sandboxes from Docker's own list, also after a restart.
	MemoryMBLabel = "aitown.io/memory-mb"

	// CacheDir mounts a private disk-backed cache directory.
	CacheDir = "/cache"
	// CacheTmpDir is the per-run temporary directory on the disk cache. Build temporaries go there instead of
	// the memory-backed /tmp, which is charged to the sandbox: a tmpfs file and an allocated byte cost the
	// same against the sandbox limit. It is created by the broker and lies inside the measured cache directory,
	// so the disk limit covers it.
	CacheTmpDir = CacheDir + "/tmp"
	// HomeDir is the home directory of the sandbox user. It is a directory of the same disk cache: many tools unpack
	// programs and keep data there and have no setting to change it, so it must have room and allow execution.
	HomeDir = "/home/agent"
	// ReadOnlyCacheRoot holds per-run disk caches for read-only workspaces outside every workspace tree.
	// The leading dot guarantees it never collides with taskIDRegexp (^[a-z0-9]).
	ReadOnlyCacheRoot = ".aitown-ro-caches"
	// ExecKillAfterSeconds is the SIGKILL grace appended after the exec timeout's SIGTERM.
	ExecKillAfterSeconds = 10
	// ExecStreamGraceSeconds is extra context time after kill-after so the stream can drain.
	ExecStreamGraceSeconds = 15
)

// DefaultPolicy returns conservative defaults that fit an 8 GB machine. Bright sets its own limits in
// nodes/bright/compose.factory.yaml.
func DefaultPolicy() Policy {
	return Policy{
		AllowedImages:    []string{"aitown/sandbox-base:1.0.0"},
		Runtime:          "runsc",
		SandboxNetwork:   "aitown-sandbox-net",
		WorkspacesVolume: "aitown-bright_hermes-workspaces",
		ToolchainsVolume: "aitown-bright_sandbox-toolchains",
		EgressProxyURL:   "http://aitown-sandbox-egress-proxy:3128",
		NoProxy:          "localhost,127.0.0.1",
		MaxConcurrent:    3,
		MaxMemoryBytes:   4096 * 1024 * 1024, // 4 GiB
		MaxSwapBytes:     1024 * 1024 * 1024, // 1 GiB above the memory limit
		MaxNanoCPUs:      1_500_000_000,      // 1.5 vCPU
		MaxPids:          512,
		MaxTTLSeconds:    3900,
		WorkspacesRoot:   "/var/lib/aitown/workspaces",

		DefaultExecSeconds: 600,
		MaxExecSeconds:     1800,
		MaxDiskBytes:       20 * 1024 * 1024 * 1024, // 20 GiB
	}
}

// CreateRequest describes a sandbox creation request from Hermes.
type CreateRequest struct {
	TaskID            string            `json:"task_id"`
	Image             string            `json:"image,omitempty"`
	MemoryMB          int64             `json:"memory_mb,omitempty"`
	CPUs              float64           `json:"cpus,omitempty"`
	TTLSeconds        int               `json:"ttl_seconds,omitempty"`
	Env               map[string]string `json:"env,omitempty"`
	Workdir           string            `json:"workdir,omitempty"`
	WorkspaceReadOnly bool              `json:"workspace_read_only,omitempty"`
}

// ExecRequest describes a command execution inside an existing sandbox.
type ExecRequest struct {
	Command        []string          `json:"command"`
	Workdir        string            `json:"workdir,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	TimeoutSeconds int               `json:"timeout_seconds,omitempty"`
}

// ValidatedSpec is the resolved, policy-hardened container specification.
type ValidatedSpec struct {
	TaskID      string
	Name        string
	Image       string
	Runtime     string
	Network     string
	MemoryBytes int64
	// MemorySwapBytes is Docker's memory+swap total (Engine API HostConfig.MemorySwap), never below MemoryBytes.
	MemorySwapBytes int64
	NanoCPUs        int64
	PidsLimit       int64
	TTLSeconds      int
	Workdir         string
	Env             []string
	Mounts          []MountSpec
	Tmpfs           map[string]string
	// ProxyHost is the egress proxy's container name when EgressProxyURL names it by hostname. gVisor sandboxes
	// cannot use Docker's embedded DNS (127.0.0.11) on a user-defined network, so the runtime pins the name to
	// the proxy's address on Network through /etc/hosts (HostConfig.ExtraHosts) when it creates the sandbox.
	ProxyHost string
}

// MountSpec is a Docker Engine API HostConfig.Mounts entry (volume with optional Subpath).
type MountSpec struct {
	Type     string
	Source   string
	Target   string
	ReadOnly bool
	// Subpath restricts a volume mount to a subdirectory of the volume (Engine API >= 1.45).
	Subpath string
}

// ValidateAndBuild validates a CreateRequest against Policy and rejects unsafe parameters.
func (p Policy) ValidateAndBuild(req CreateRequest) (ValidatedSpec, error) {
	taskID := strings.TrimSpace(req.TaskID)
	if !taskIDRegexp.MatchString(taskID) {
		return ValidatedSpec{}, fmt.Errorf("invalid task_id %q: must match ^[a-z0-9][a-z0-9_-]{0,63}$", req.TaskID)
	}

	if len(p.AllowedImages) == 0 {
		return ValidatedSpec{}, errors.New("broker policy has no allowlisted images")
	}

	image := strings.TrimSpace(req.Image)
	if image == "" {
		image = p.AllowedImages[0]
	}
	if !p.isImageAllowed(image) {
		return ValidatedSpec{}, fmt.Errorf("image %q is not in broker allowlist", image)
	}

	runtime := strings.TrimSpace(p.Runtime)
	if runtime != "runsc" {
		return ValidatedSpec{}, fmt.Errorf("unsupported or insecure runtime %q: only runsc (gVisor) is allowed", runtime)
	}

	memBytes := p.MaxMemoryBytes
	if req.MemoryMB > 0 {
		requested := req.MemoryMB * 1024 * 1024
		if requested > p.MaxMemoryBytes {
			return ValidatedSpec{}, fmt.Errorf("requested memory %d MiB exceeds policy maximum %d MiB", req.MemoryMB, p.MaxMemoryBytes/(1024*1024))
		}
		memBytes = requested
	}

	// The swap allowance grows with the memory limit (a quarter of it) up to the policy cap; zero disables swap.
	swapBytes := min(p.MaxSwapBytes, memBytes/4)
	if swapBytes < 0 {
		swapBytes = 0
	}

	nanoCPUs := p.MaxNanoCPUs
	if req.CPUs > 0 {
		requested := int64(req.CPUs * 1_000_000_000)
		if requested > p.MaxNanoCPUs {
			return ValidatedSpec{}, fmt.Errorf("requested cpus %.2f exceeds policy maximum %.2f", req.CPUs, float64(p.MaxNanoCPUs)/1_000_000_000)
		}
		nanoCPUs = requested
	}

	ttl := p.MaxTTLSeconds
	if req.TTLSeconds > 0 {
		if req.TTLSeconds > p.MaxTTLSeconds {
			return ValidatedSpec{}, fmt.Errorf("requested ttl %ds exceeds policy maximum %ds", req.TTLSeconds, p.MaxTTLSeconds)
		}
		ttl = req.TTLSeconds
	}

	workdir, err := sanitizeWorkspaceSubpath(taskID, req.Workdir)
	if err != nil {
		return ValidatedSpec{}, err
	}

	envList, err := validateEnv(req.Env)
	if err != nil {
		return ValidatedSpec{}, err
	}
	proxyURL := strings.TrimSpace(p.EgressProxyURL)
	if proxyURL != "" {
		envList = append(envList,
			"HTTP_PROXY="+proxyURL,
			"HTTPS_PROXY="+proxyURL,
			"http_proxy="+proxyURL,
			"https_proxy="+proxyURL,
		)
	}
	noProxy := strings.TrimSpace(p.NoProxy)
	if noProxy != "" {
		envList = append(envList,
			"NO_PROXY="+noProxy,
			"no_proxy="+noProxy,
		)
	}
	// The JVM ignores HTTP_PROXY: every JVM reads JAVA_TOOL_OPTIONS, so any JVM build tool (Maven, Gradle, sbt,
	// kotlin, a bare java) reaches the registries through the sandbox proxy without a wrapper of its own.
	envList = append(envList, "JAVA_TOOL_OPTIONS="+javaToolOptions(proxyURL, noProxy))

	mounts := []MountSpec{{
		Type:     "volume",
		Source:   p.WorkspacesVolume,
		Target:   "/workspaces/" + taskID,
		Subpath:  taskID,
		ReadOnly: req.WorkspaceReadOnly,
	}}
	if p.ToolchainsVolume != "" {
		// Read-only: the init profile is the only writer, so a sandbox can never poison shims for others.
		mounts = append(mounts, MountSpec{Type: "volume", Source: p.ToolchainsVolume, Target: "/toolchains", ReadOnly: true})
	}
	// Every tmpfs is noexec: the build temporaries, the home directory and the Maven repository live on the disk
	// cache, which is an executable mount like the workspace and /toolchains.
	tmpfs := map[string]string{
		"/tmp":     "rw,noexec,nosuid,nodev,size=512m",
		"/var/tmp": "rw,noexec,nosuid,nodev,size=128m",
	}
	cache := taskID + "/.aitown-cache"
	if req.WorkspaceReadOnly {
		// Per-run disk cache outside the read-only workspace tree so writes to /cache never
		// grant write access to any part of /workspaces/<taskID>, and runs never share caches.
		cache = ReadOnlyCacheRoot + "/" + taskID
	}
	// Disk-backed caches and home avoid consuming the worker's memory limit during large restores.
	mounts = append(mounts,
		MountSpec{Type: "volume", Source: p.WorkspacesVolume, Target: CacheDir, Subpath: cache},
		MountSpec{Type: "volume", Source: p.WorkspacesVolume, Target: HomeDir, Subpath: cache + "/home"})
	envList = append(envList, tempEnv()...)
	envList = append(envList, cacheEnv()...)

	return ValidatedSpec{
		TaskID:          taskID,
		Name:            "aitown-sbx-" + taskID,
		Image:           image,
		Runtime:         runtime,
		Network:         p.SandboxNetwork,
		MemoryBytes:     memBytes,
		MemorySwapBytes: memBytes + swapBytes,
		NanoCPUs:        nanoCPUs,
		PidsLimit:       p.MaxPids,
		TTLSeconds:      ttl,
		Workdir:         workdir,
		Env:             envList,
		Mounts:          mounts,
		Tmpfs:           tmpfs,
		ProxyHost:       proxyContainerHost(p.EgressProxyURL),
	}, nil
}

// proxyContainerHost returns the hostname of the egress proxy URL, or "" when it is unset or an IP literal (an IP
// needs no name resolution inside the sandbox).
func proxyContainerHost(proxyURL string) string {
	u, err := url.Parse(strings.TrimSpace(proxyURL))
	if err != nil {
		return ""
	}
	host := u.Hostname()
	if host == "" || net.ParseIP(host) != nil {
		return ""
	}
	return host
}

func (p Policy) isImageAllowed(image string) bool {
	for _, allowed := range p.AllowedImages {
		if image == allowed {
			return true
		}
	}
	return false
}

// sanitizeWorkspaceSubpath guarantees workdir resolves strictly under /workspaces/<taskID>.
func sanitizeWorkspaceSubpath(taskID, raw string) (string, error) {
	base := "/workspaces/" + taskID
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "." {
		return base, nil
	}
	if strings.Contains(trimmed, "\x00") || strings.Contains(trimmed, "..") {
		return "", fmt.Errorf("unsafe workdir %q: path traversal is forbidden", raw)
	}
	var candidate string
	if strings.HasPrefix(trimmed, "/") {
		candidate = path.Clean(trimmed)
	} else {
		candidate = path.Clean(path.Join(base, trimmed))
	}
	if candidate != base && !strings.HasPrefix(candidate, base+"/") {
		return "", fmt.Errorf("unsafe workdir %q: must remain inside %s", raw, base)
	}
	return candidate, nil
}

// secretEnvRegexp rejects credential-shaped names that only the Hermes process may hold: any *_API_KEY, lead,
// admin and GitHub App credentials, and legacy CI, Telegram and dashboard secrets. The engineer and reviewer
// role tokens (AITOWN_FORGE_TOKEN, GITHUB_TOKEN) intentionally do not match.
var secretEnvRegexp = regexp.MustCompile(`(?i)(_API_KEY$|^AITOWN_(FORGEJO|GITHUB)_LEAD_TOKEN$|ADMIN|APP_TOKEN|APP_PRIVATE|WOODPECKER|TELEGRAM|DASHBOARD_PASSWORD)`)

func validateEnv(env map[string]string) ([]string, error) {
	if len(env) == 0 {
		return nil, nil
	}
	blocked := map[string]bool{
		"DOCKER_HOST":              true,
		"LD_PRELOAD":               true,
		"LD_LIBRARY_PATH":          true,
		"CLOUDFLARE_DNS_API_TOKEN": true,
		"KOMODO_PASSKEY":           true,
		"KOMODO_JWT_SECRET":        true,
		"KOMODO_DATABASE_PASSWORD": true,
		"HTTP_PROXY":               true,
		"HTTPS_PROXY":              true,
		"NO_PROXY":                 true,
		"ALL_PROXY":                true,
		// Bright/runtime secrets that must never enter a sandbox, whatever the caller asks for.
		"OPENAI_API_KEY":            true,
		"ANTHROPIC_API_KEY":         true,
		"GOOGLE_API_KEY":            true,
		"TELEGRAM_BOT_TOKEN":        true,
		"HERMES_DASHBOARD_PASSWORD": true,
		"AITOWN_WOODPECKER_TOKEN":   true,
		"AITOWN_FORGEJO_LEAD_TOKEN": true,
		"AITOWN_FORGEJO_TOKEN":      true, // deprecated shared token; role tokens are forwarded as AITOWN_FORGE_TOKEN
	}
	out := make([]string, 0, len(env))
	for k, v := range env {
		if !envNameRegexp.MatchString(k) {
			return nil, fmt.Errorf("invalid env var name %q", k)
		}
		if blocked[strings.ToUpper(k)] || secretEnvRegexp.MatchString(k) {
			return nil, fmt.Errorf("forbidden env var %q", k)
		}
		out = append(out, k+"="+v)
	}
	return out, nil
}

// javaToolOptions builds the JVM options every sandbox gets: the heap share of the sandbox memory limit and, when
// the sandbox has an egress proxy, the proxy properties. The JVM ignores HTTP_PROXY, so without this no JVM build
// tool reaches a registry.
func javaToolOptions(proxyURL, noProxy string) string {
	options := []string{"-XX:MaxRAMPercentage=65.0", "-Djava.io.tmpdir=" + CacheTmpDir}
	if proxyURL != "" {
		if u, err := url.Parse(proxyURL); err == nil && u.Hostname() != "" {
			port := u.Port()
			if port == "" {
				port = "3128"
			}
			options = append(options,
				"-Dhttp.proxyHost="+u.Hostname(), "-Dhttp.proxyPort="+port,
				"-Dhttps.proxyHost="+u.Hostname(), "-Dhttps.proxyPort="+port)
		}
	}
	if noProxy != "" {
		options = append(options, "-Dhttp.nonProxyHosts="+strings.ReplaceAll(noProxy, ",", "|"))
	}
	return strings.Join(options, " ")
}

// tempEnv points every temporary-file setting at the per-run directory on the disk cache (CacheTmpDir, created
// by the broker). /tmp stays mounted and writable for anything that ignores these settings, but it is a tmpfs
// charged to the sandbox memory limit, so the defaults keep large temporaries off it: a build that writes
// gigabytes of intermediates to TMPDIR would otherwise be killed for "memory" while its own heap was small.
// Equivalent settings of other ecosystems follow the same variables (Python tempfile, Node os.tmpdir(), .NET
// Path.GetTempPath and mktemp all read TMPDIR; the JVM reads java.io.tmpdir only).
func tempEnv() []string {
	return []string{
		"TMPDIR=" + CacheTmpDir,
		"TMP=" + CacheTmpDir,
		"TEMP=" + CacheTmpDir,
	}
}

// cacheEnv redirects every writable build cache to the per-task disk cache at CacheDir and sets
// official opt-out switches for telemetry, update checks and online revocation that cannot succeed
// inside the closed sandbox network.
// /toolchains (mise installs, shims, rustup) is read-only inside sandboxes.
func cacheEnv() []string {
	return []string{
		"MISE_CACHE_DIR=" + CacheDir + "/mise",
		// Build temporaries belong on the disk cache too.
		"GOTMPDIR=" + CacheDir,
		"GOPATH=" + CacheDir + "/go",
		"GOCACHE=" + CacheDir + "/go-build",
		"CARGO_HOME=" + CacheDir + "/cargo",
		"NUGET_PACKAGES=" + CacheDir + "/nuget",
		"NUGET_HTTP_CACHE_PATH=" + CacheDir + "/nuget-http",
		// NuGet checks signing-certificate revocation against the local CRL cache only; signature verification and checksums stay on.
		"NUGET_CERT_REVOCATION_MODE=offline",
		"DOTNET_CLI_HOME=" + CacheDir + "/dotnet-home",
		// .NET SDK/CLI telemetry opt-out (Microsoft Learn: dotnet-environment-variables).
		"DOTNET_CLI_TELEMETRY_OPTOUT=1",
		// Disable background downloads of optional .NET workload advertising manifests.
		"DOTNET_CLI_WORKLOAD_UPDATE_NOTIFY_DISABLE=true",
		"GRADLE_USER_HOME=" + CacheDir + "/gradle",
		"UV_CACHE_DIR=" + CacheDir + "/uv",
		// Disable periodic pip version checks against PyPI (pip docs: --disable-pip-version-check).
		"PIP_DISABLE_PIP_VERSION_CHECK=1",
		"PNPM_STORE_DIR=" + CacheDir + "/pnpm",
		"NPM_CONFIG_CACHE=" + CacheDir + "/npm",
		// Stop npm and pnpm CLI update-notifier registry checks (docs.npmjs.com, pnpm.io).
		"NPM_CONFIG_UPDATE_NOTIFIER=false",
		// Suppress funding message noise after npm install; NPM_CONFIG_AUDIT is left unset so `npm audit` stays active.
		"NPM_CONFIG_FUND=false",
		"BUN_INSTALL_CACHE_DIR=" + CacheDir + "/bun",
		// Disable Bun crash-report auto-uploads and telemetry (bun.com docs).
		"DO_NOT_TRACK=1",
	}
}

// ExecCeiling returns the maximum exec duration in seconds: MaxExecSeconds, never above the sandbox TTL.
func (p Policy) ExecCeiling() int {
	ceil := p.MaxExecSeconds
	if ceil <= 0 {
		ceil = 1800
	}
	if p.MaxTTLSeconds > 0 && ceil > p.MaxTTLSeconds {
		ceil = p.MaxTTLSeconds
	}
	return ceil
}

// ResolveExecTimeout applies the default and rejects values above the ceiling.
func (p Policy) ResolveExecTimeout(requested int) (int, error) {
	if requested < 0 {
		return 0, fmt.Errorf("invalid timeout_seconds %d", requested)
	}
	ceil := p.ExecCeiling()
	if requested == 0 {
		def := p.DefaultExecSeconds
		if def <= 0 {
			def = 600
		}
		if def > ceil {
			def = ceil
		}
		return def, nil
	}
	if requested > ceil {
		return 0, fmt.Errorf("requested timeout_seconds %d exceeds policy maximum %d", requested, ceil)
	}
	return requested, nil
}

// WrapWithTimeout prefixes cmd with coreutils timeout so the process group is TERMed at the
// deadline and KILLed after ExecKillAfterSeconds (Docker has no exec-kill API).
// The `--` goes BEFORE the duration: GNU timeout stops option parsing at DURATION, so a `--` after it would be
// executed as the command (exit 127). Everything after DURATION is the command, even if it starts with `-`.
func WrapWithTimeout(cmd []string, seconds int) []string {
	out := []string{"timeout", fmt.Sprintf("--kill-after=%ds", ExecKillAfterSeconds), "--", fmt.Sprintf("%ds", seconds)}
	return append(out, cmd...)
}

// EnsureWorkspace creates the task workspace and its private disk cache if missing.
// It refuses non-directories (including symlinks). No-op when WorkspacesRoot is empty.
func (p Policy) EnsureWorkspace(taskID string) error {
	_, _, err := p.ensureWorkspace(taskID, false)
	return err
}

// removeNewWorkspace deletes WorkspacesRoot/<taskID> after a failed create. It only removes an empty directory
// (os.Remove), so a workspace that gained content or was never created by this request is never destroyed.
func (p Policy) removeNewWorkspace(taskID string) {
	if p.WorkspacesRoot == "" || !taskIDRegexp.MatchString(taskID) {
		return
	}
	// Remove only an empty cache (with the empty directories the broker made in it) and workspace; never discard
	// working data.
	cache := filepath.Join(p.WorkspacesRoot, taskID, ".aitown-cache")
	for _, dir := range cacheSubdirectories {
		_ = os.Remove(filepath.Join(cache, dir))
	}
	_ = os.Remove(cache)
	_ = os.Remove(filepath.Join(p.WorkspacesRoot, taskID))
}

func (p Policy) readOnlyCacheDir() string {
	return filepath.Join(p.WorkspacesRoot, ReadOnlyCacheRoot)
}

func (p Policy) readOnlyCachePath(taskID string) (string, bool) {
	if p.WorkspacesRoot == "" || !taskIDRegexp.MatchString(taskID) {
		return "", false
	}
	return filepath.Join(p.readOnlyCacheDir(), taskID), true
}

// removeReadOnlyCache removes the entire per-run disk cache for a read-only sandbox (including
// read-only or mode-0000 directories) once its container is gone or after a failed create.
// It checks with Lstat that the cache root is a real directory so a symlink can never redirect deletion.
func (p Policy) removeReadOnlyCache(taskID string) error {
	cachePath, ok := p.readOnlyCachePath(taskID)
	if !ok {
		return nil
	}
	root := p.readOnlyCacheDir()
	fi, err := os.Lstat(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		log.Printf("sandbox %s: read-only cache root unavailable for cleanup: %v", taskID, err)
		return err
	}
	if !fi.IsDir() {
		err := fmt.Errorf("read-only cache root %s is not a directory", root)
		log.Printf("sandbox %s: %v", taskID, err)
		return err
	}
	if err := fsx.RemoveTree(cachePath); err != nil {
		log.Printf("sandbox %s: failed to remove read-only cache: %v", taskID, err)
		return err
	}
	return nil
}

// ensureWorkspace is EnsureWorkspace that also reports whether this call created the directory
// and, for read-only runs, the per-run cache directory outside the workspace tree.
func (p Policy) ensureWorkspace(taskID string, readOnly bool) (created bool, roCacheCreated bool, err error) {
	if p.WorkspacesRoot == "" {
		return false, false, nil
	}
	if !taskIDRegexp.MatchString(taskID) {
		return false, false, fmt.Errorf("invalid task_id %q", taskID)
	}
	dir := filepath.Join(p.WorkspacesRoot, taskID)
	created, err = ensurePrivateDirectory(dir, 0o750)
	if err != nil {
		return created, false, err
	}
	if readOnly {
		if _, err := ensurePrivateDirectory(p.readOnlyCacheDir(), 0o700); err != nil {
			if created {
				p.removeNewWorkspace(taskID)
			}
			return false, false, err
		}
		roCachePath, _ := p.readOnlyCachePath(taskID)
		roCacheCreated, err = ensurePrivateDirectory(roCachePath, 0o700)
		if err != nil {
			if created {
				p.removeNewWorkspace(taskID)
			}
			return false, false, err
		}
		if err := ensureCacheSubdirectories(roCachePath); err != nil {
			if created {
				p.removeNewWorkspace(taskID)
			}
			return false, false, err
		}
		return created, roCacheCreated, nil
	}
	cache := filepath.Join(dir, ".aitown-cache")
	if _, err := ensurePrivateDirectory(cache, 0o700); err != nil {
		if created {
			p.removeNewWorkspace(taskID)
		}
		return false, false, err
	}
	if err := ensureCacheSubdirectories(cache); err != nil {
		if created {
			p.removeNewWorkspace(taskID)
		}
		return false, false, err
	}
	return created, false, nil
}

// cacheSubdirectories are the directories the broker makes in a disk cache: CacheTmpDir and the source of HomeDir.
var cacheSubdirectories = []string{"tmp", "home"}

func ensureCacheSubdirectories(cache string) error {
	for _, dir := range cacheSubdirectories {
		if err := ensureCacheSubdirectory(filepath.Join(cache, dir)); err != nil {
			return err
		}
	}
	return nil
}

// ensureCacheSubdirectory makes sure a directory of the broker exists on the disk cache. It refuses a non-directory
// (a sandbox could replace it with a symlink to elsewhere on the cache volume) and leaves a directory the sandbox
// itself created alone: the sandbox user owns it.
func ensureCacheSubdirectory(dir string) error {
	fi, err := os.Lstat(dir)
	switch {
	case err == nil:
		if !fi.IsDir() {
			return fmt.Errorf("sandbox directory %s exists and is not a directory", dir)
		}
		return nil
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("create sandbox directory: %w", err)
	}
	return nil
}

// dirSizeBytes returns disk bytes used under dir (stopping early once total exceeds limit).
// Symlinks are never followed.
func dirSizeBytes(dir string, limit int64) (int64, error) {
	var total int64
	errEarly := errors.New("limit exceeded")
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if d.Type()&fs.ModeSymlink != 0 || d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		var size int64
		if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Blocks > 0 {
			size = st.Blocks * 512
		} else {
			size = info.Size()
		}
		total += size
		if limit > 0 && total > limit {
			return errEarly
		}
		return nil
	})
	if errors.Is(err, errEarly) {
		return total, nil
	}
	return total, err
}

func ensurePrivateDirectory(dir string, mode os.FileMode) (bool, error) {
	fi, err := os.Lstat(dir)
	switch {
	case err == nil:
		if !fi.IsDir() {
			return false, fmt.Errorf("workspace path %s exists and is not a directory", dir)
		}
		return false, nil
	case !errors.Is(err, os.ErrNotExist):
		return false, err
	}
	if err := os.Mkdir(dir, mode); err != nil {
		if errors.Is(err, os.ErrExist) {
			// Validate the winner rather than accepting a raced symlink.
			return ensurePrivateDirectory(dir, mode)
		}
		return false, fmt.Errorf("create workspace directory: %w", err)
	}
	return true, os.Chmod(dir, mode)
}
