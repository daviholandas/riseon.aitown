package main

import (
	"bufio"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type service struct{ Name, Container string }

// Phase 1 and phase 2 long-running services from the shipped Compose files.
// The inventory and the report cannot change the action allowlist.
var platform = []service{
	{"headscale", "aitown-headscale"}, {"caddy", "aitown-caddy"},
	{"node-exporter", "aitown-bright-node-exporter"}, {"vmagent", "aitown-bright-vmagent"},
	{"vmauth", "aitown-bright-vmauth"}, {"victoriametrics", "aitown-bright-victoriametrics"},
}

var factory = []service{
	{"dispatcher", "aitown-bright-dispatcher-1"}, {"dispatcher-egress-proxy", "aitown-bright-dispatcher-egress-proxy-1"},
	{"notify-gateway", "aitown-notify-gateway"},
	{"metrics-query", "aitown-bright-metrics-query"}, {"sandbox-egress-proxy", "aitown-sandbox-egress-proxy"},
	{"sandbox-broker", "aitown-sandbox-broker"}, {"credential-gateway", "aitown-credential-gateway"},
	{"hermes-egress-proxy", "aitown-hermes-egress-proxy"}, {"hermes", "aitown-hermes"},
}

// The dedicated Telegram role runner (compose.telegram.yaml): checked only while its command key exists
// (bright_telegram_commands_enabled).
var telegram = []service{
	{"hermes-runner", "aitown-hermes-runner"},
}

// The agent CLIs and their runtime (compose.agents.yaml): optional like notify-gateway and checked only while the
// overlay is installed (bright_agents_enabled).
var agents = []service{
	{"agent-runtime", "aitown-agent-runtime"},
	{"agent-claude", "aitown-agent-claude"}, {"agent-claude-egress", "aitown-agent-claude-egress"},
	{"agent-codex", "aitown-agent-codex"}, {"agent-codex-egress", "aitown-agent-codex-egress"},
	{"agent-agy", "aitown-agent-agy"}, {"agent-agy-egress", "aitown-agent-agy-egress"},
	{"agent-pi", "aitown-agent-pi"}, {"agent-pi-gateway", "aitown-agent-pi-gateway"},
}

const (
	profileBright   = "bright"
	profileHandover = "handover"
)

func parseProfile(value string) (string, error) {
	switch strings.TrimSpace(value) {
	case "", profileBright:
		return profileBright, nil
	case profileHandover:
		return profileHandover, nil
	default:
		return "", fmt.Errorf("unknown watchdog profile %q", value)
	}
}

var run = runCmd

var commandEnv = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C", "HOME=/", "DOCKER_CONFIG=/nonexistent", "DOCKER_HOST=unix:///run/docker.sock"}

func runCmd(timeout time.Duration, binary string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = commandEnv
	return cmd.Output()
}

type containerState struct {
	Status                                 string
	ExitCode                               int
	Running, Restarting, Paused, OOMKilled bool
	StartedAt                              time.Time
	Health                                 *struct{ Status string }
}

func unhealthyContainer(now time.Time, info containerState, restarts int, after time.Time) (string, bool) {
	switch {
	case info.OOMKilled && !info.Running:
		return "container-oom", false
	case info.Restarting || (info.Running && restarts >= 2 && now.Sub(info.StartedAt) < 2*time.Minute):
		return "container-loop", false
	case !info.Running || info.Paused:
		return "container-stopped", false
	case info.Health != nil && info.Health.Status == "healthy":
		return "", false
	case info.Health != nil:
		// Allow Hermes' 90-second startup period and two timed probe attempts.
		return "container-unhealthy", info.Health.Status == "starting" && now.Sub(info.StartedAt) < 3*time.Minute
	case !after.IsZero() && now.Sub(info.StartedAt) < settle:
		return "", true
	default:
		return "", false
	}
}

func checkContainer(s service, now func() time.Time, lastAttempt func() time.Time) finding {
	f := finding{Target: s.Name}
	format := "{{.Name}}\t{{index .Config.Labels \"com.docker.compose.project\"}}\t{{index .Config.Labels \"com.docker.compose.service\"}}\t{{.RestartCount}}\t{{json .State}}"
	data, err := run(4*time.Second, "/usr/bin/docker", "container", "inspect", "--format", format, "--", s.Container)
	if err != nil {
		// Inspect's nonzero exit also covers unavailable Docker. Never infer absence
		// and escalate container-by-container when its list operation fails.
		data, err := run(4*time.Second, "/usr/bin/docker", "container", "ls", "-a", "--filter", "name=^/"+s.Container+"$", "--format", "{{.Names}}")
		if err != nil || len(data) > 0 {
			f.Uncertain = true
			return f
		}
		f.Bad, f.Code = true, "container-missing"
		return f
	}
	fields := strings.SplitN(strings.TrimSpace(string(data)), "\t", 5)
	if len(fields) != 5 || fields[0] != "/"+s.Container || fields[1] != "aitown-bright" || fields[2] != s.Name {
		f.Bad, f.Code = true, "container-missing"
		return f
	}
	var info containerState
	restarts, err := strconv.Atoi(fields[3])
	if err != nil || json.Unmarshal([]byte(fields[4]), &info) != nil {
		f.Uncertain = true
		return f
	}
	f.Code, f.Uncertain = unhealthyContainer(now(), info, restarts, lastAttempt())
	f.Bad = f.Code != ""
	if f.Bad && !info.Paused {
		f.Fix = func() {
			_, _ = run(25*time.Second, "/usr/bin/docker", "container", "restart", "--time", "10", "--", s.Container)
		}
	}
	return f
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func diskFull(path string, previouslyLow bool) (bool, error) {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(path, &fs); err != nil {
		return false, err
	}
	limit := uint64(15)
	if previouslyLow {
		limit = 20
	}
	return (fs.Blocks > 0 && fs.Bavail <= fs.Blocks*limit/100) || (fs.Files > 0 && fs.Ffree <= fs.Files*limit/100), nil
}

func (s *state) diskFinding(dockerRoot string) finding {
	return s.diskFindingAt("/", dockerRoot, !s.noRepair)
}

func (s *state) diskFindingAt(rootPath, dockerRoot string, allowRepair bool) finding {
	f := finding{Code: "disk"}
	rootFull, rootErr := diskFull(rootPath, s.RootDiskLow)
	dockerFull, dockerErr := diskFull(dockerRoot, s.DockerDiskLow)
	if rootErr == nil {
		s.RootDiskLow = rootFull
	}
	if dockerErr == nil {
		s.DockerDiskLow = dockerFull
	}
	f.Bad = rootFull || dockerFull
	f.Uncertain = !f.Bad && (rootErr != nil || dockerErr != nil)
	if dockerFull && allowRepair && !s.noRepair {
		f.Fix = s.diskRepair
	}
	return f
}

// diskRepair frees what can be built or pulled again: never a volume and never a pinned image.
func (s *state) diskRepair() {
	const age = "until=168h"
	// A build cache is rebuilt when needed. If the old part did not free enough, the second
	// attempt removes all of it; the disk is read again after each.
	if s.Budgets["disk"].Attempts >= 2 {
		_, _ = run(45*time.Second, "/usr/bin/docker", "builder", "prune", "--force", "--all")
	} else {
		_, _ = run(45*time.Second, "/usr/bin/docker", "builder", "prune", "--force", "--filter", age)
	}
	// Digest-pinned images are the installer's rollback inputs. Only
	// explicitly disposable images may be pruned, and the daemon
	// excludes referenced and non-dangling images atomically.
	_, _ = run(45*time.Second, "/usr/bin/docker", "image", "prune", "--force", "--filter", "dangling=true", "--filter", age, "--filter", "label=io.aitown.watchdog.disposable=true")
}

func procNumber(path, field string) (uint64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		fields := strings.Fields(scan.Text())
		if len(fields) >= 2 && fields[0] == field {
			return strconv.ParseUint(fields[1], 10, 64)
		}
	}
	return 0, errors.New("counter missing")
}

func lowMemory(available, total uint64, previouslyLow bool) bool {
	if previouslyLow {
		return available < max(total*15/100, 384*1024)
	}
	return available < max(total/10, 256*1024)
}

func (s *state) memoryFinding() finding {
	available, err := procNumber("/proc/meminfo", "MemAvailable:")
	total, totalErr := procNumber("/proc/meminfo", "MemTotal:")
	if err != nil || totalErr != nil {
		return finding{Code: "memory", Uncertain: true}
	}
	s.MemoryLow = lowMemory(available, total, s.MemoryLow)
	return finding{Code: "memory", Bad: s.MemoryLow}
}

func (s *state) recentlyOOM(now time.Time) bool {
	boot, bootErr := os.ReadFile("/proc/sys/kernel/random/boot_id")
	count, err := procNumber("/proc/vmstat", "oom_kill")
	if bootErr != nil || err != nil {
		return now.Before(s.OOMUntil)
	}
	if s.Boot != "" && s.Boot != string(boot) {
		s.interruptObservations()
	}
	if s.Boot != "" && ((s.Boot == string(boot) && s.OOM < count) || (s.Boot != string(boot) && count > 0)) {
		s.OOMUntil = now.Add(time.Hour)
	}
	s.Boot, s.OOM = string(boot), count
	return now.Before(s.OOMUntil)
}

func staleMetric(now time.Time, file, metric string, maxAge time.Duration) bool {
	value, err := procNumber(filepath.Join("/var/lib/aitown/textfile", file), metric+`{backup="bright"}`)
	if err != nil {
		return true
	}
	stamp := time.Unix(int64(value), 0)
	return stamp.After(now.Add(5*time.Minute)) || now.Sub(stamp) > maxAge
}

func tailscaleHealthy() bool {
	data, err := run(4*time.Second, "/usr/bin/tailscale", "status", "--json")
	var status struct {
		BackendState string
		Self         *struct{ Online bool }
	}
	return err == nil && json.Unmarshal(data, &status) == nil && status.BackendState == "Running" && status.Self != nil && status.Self.Online
}

func unitFailed(ignore ...string) bool {
	data, err := run(4*time.Second, "/usr/bin/systemctl", "--failed", "--plain", "--no-legend", "--no-pager")
	// Report's transient errors are represented by the Worker heartbeat and the
	// check service cannot be failed while this process is running.
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "aitown-watchdog-") {
			continue
		}
		if slices.Contains(ignore, fields[0]) {
			continue
		}
		return true
	}
	return err != nil
}

func certValid(now time.Time, name string, paths []string) bool {
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for len(data) > 0 {
			block, rest := pem.Decode(data)
			if block == nil {
				break
			}
			data = rest
			if block.Type != "CERTIFICATE" {
				continue
			}
			cert, err := x509.ParseCertificate(block.Bytes)
			if err == nil && cert.VerifyHostname(name) == nil && !now.Before(cert.NotBefore) && now.Add(14*24*time.Hour).Before(cert.NotAfter) {
				return true
			}
		}
	}
	return false
}

func (s *state) check(now time.Time, save func() error) error {
	profile, err := parseProfile(os.Getenv("WATCHDOG_PROFILE"))
	if err != nil {
		return err
	}
	if profile == profileHandover {
		return s.checkHandover(now, defaultHandoverEnv(), save)
	}
	var ack cursor
	if readJSON(filepath.Join(reportDir, "ack.json"), &ack) == nil {
		s.acknowledge(ack)
	}
	if !s.paused(now) {
		docker, err := run(5*time.Second, "/usr/bin/docker", "info", "--format", "{{.DockerRootDir}}")
		dockerRoot := strings.TrimSpace(string(docker))
		phase2 := fileExists("/opt/aitown/nodes/bright/compose.factory.yaml")
		notifyEnabled := fileExists("/opt/aitown/nodes/bright/notify-gateway/.env")
		agentsEnabled := phase2 && fileExists("/opt/aitown/nodes/bright/compose.agents.yaml")
		// agy has its own overlay: without it (bright_agy_enabled false) its container and proxy do not exist.
		agyEnabled := agentsEnabled && fileExists("/opt/aitown/nodes/bright/compose.agy.yaml")
		telegramEnabled := fileExists("/opt/aitown/nodes/bright/telegram/caller-key")
		headscale := os.Getenv("WATCHDOG_HEADSCALE_CERT")
		factoryCert := os.Getenv("WATCHDOG_FACTORY_CERT")
		clock, clockErr := run(4*time.Second, "/usr/bin/timedatectl", "show", "-p", "NTPSynchronized", "--value")
		headscaleCertPath := filepath.Join(dockerRoot, "volumes/aitown-bright_headscale-data/_data/cache", headscale)
		caddyCertPaths, _ := filepath.Glob(filepath.Join(dockerRoot, "volumes/aitown-bright_caddy-data/_data/caddy/certificates/*", factoryCert, factoryCert+".crt"))
		checks := map[string]finding{
			"docker":         {Code: "docker", Bad: err != nil},
			"memory":         s.memoryFinding(),
			"oom":            {Code: "oom", Bad: s.recentlyOOM(now)},
			"backup":         {Code: "backup", Bad: staleMetric(now, "aitown_backup_bright.prom", "aitown_backup_last_success_timestamp_seconds", 36*time.Hour)},
			"restore":        {Code: "restore", Bad: staleMetric(now, "aitown_backup_drill_bright.prom", "aitown_backup_drill_last_success_timestamp_seconds", 40*24*time.Hour)},
			"units":          {Code: "units", Bad: unitFailed()},
			"headscale-cert": {Code: "certificate", Target: "headscale", Bad: !certValid(now, headscale, []string{headscaleCertPath, headscaleCertPath + "+rsa"}), Uncertain: err != nil},
			"tailscale":      {Code: "tailscale", Bad: !tailscaleHealthy()},
			"clock":          {Code: "clock", Bad: clockErr != nil || strings.TrimSpace(string(clock)) != "yes"},
			"reboot":         {Code: "reboot", Bad: fileExists("/run/reboot-required")},
		}
		if phase2 {
			checks["factory-cert"] = finding{Code: "certificate", Target: "dashboard", Bad: !certValid(now, factoryCert, caddyCertPaths), Uncertain: err != nil}
		} else {
			s.forget("factory-cert")
		}
		keys := make([]string, 0, len(checks))
		for key := range checks {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if err := s.step(key, now, func() finding { return checks[key] }, save); err != nil {
				return err
			}
		}
		// Keep the sampling loop bounded when several services fail at once.
		repaired := ""
		limitRepair := func(key string, f finding) finding {
			if !f.Bad || f.Uncertain || f.Fix == nil || s.Budgets[key].Attempts >= 2 {
				return f
			}
			if repaired != "" && repaired != key {
				f.Uncertain = true
				return f
			}
			fix := f.Fix
			f.Fix = func() { repaired = key; fix() }
			return f
		}
		if err := s.step("disk", now, func() finding { return limitRepair("disk", s.diskFinding(dockerRoot)) }, save); err != nil {
			return err
		}
		for i, svc := range slices.Concat(platform, factory, telegram, agents) {
			key := "container/" + svc.Name
			if svc.Name == "notify-gateway" && (!phase2 || !notifyEnabled) {
				s.forget(key)
				continue
			}
			if svc.Name == "hermes-runner" && (!phase2 || !telegramEnabled) {
				s.forget(key)
				continue
			}
			if (svc.Name == "agent-agy" || svc.Name == "agent-agy-egress") && !agyEnabled {
				s.forget(key)
				continue
			}
			if i >= len(platform)+len(factory)+len(telegram) && !agentsEnabled {
				s.forget(key)
				continue
			}
			if err := s.step(key, now, func() finding {
				if err != nil || (i >= len(platform) && !phase2) {
					return finding{Uncertain: true}
				}
				return limitRepair(key, checkContainer(svc, time.Now, func() time.Time { return s.Problems[key].LastAttempt }))
			}, save); err != nil {
				return err
			}
		}
	} else {
		// A paused check supplies no evidence that a problem stayed healthy or bad.
		s.interruptObservations()
	}
	// A paused check observed nothing: the feed is left to grow stale, which its reader takes as unknown.
	observed := !s.paused(now)
	if observed {
		s.trackHealth(now)
	}
	if err := save(); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(stateDir, "status.json"), snapshot{s.Stream, time.Now().Unix(), s.paused(time.Now()), s.Events}, 0644); err != nil {
		return err
	}
	if observed {
		s.writeHealth(time.Now(), healthPath)
	}
	return nil
}
