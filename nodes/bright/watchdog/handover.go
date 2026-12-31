package main

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/daviholandas/riseon.aitown/nodes/handover/release"
)

const (
	// aitown-deployer.service has TimeoutStartSec=30min and OnUnitInactiveSec=60s.
	// 40 minutes gives a legitimate 30-minute deployment a 10-minute margin for
	// timer scheduling jitter without flagging it as a stopped deployer.
	deployerMaxAge = 40 * time.Minute
	// Wait 5 minutes past Attempt.Next or Drift.Next for the 60s timer to fire
	// and hold the deployer lock before treating a retry as overdue.
	deployerRetryGrace = 5 * time.Minute
	// Daily backup runs at 03:00 with up to 30m randomized delay and a 2h limit.
	handoverBackupMaxAge = 36 * time.Hour
	// Standard ACME expiry warning threshold, matching Bright.
	handoverCertWarn = 14 * 24 * time.Hour
)

// Long-running platform services from nodes/handover/platform/compose.yaml.
var handoverPlatform = []service{
	{"caddy", "aitown-handover-caddy-1"},
	{"node-exporter", "aitown-handover-node-exporter-1"},
	{"vmagent", "aitown-handover-vmagent-1"},
}

type handoverEnv struct {
	TextfileDir      string
	DeployerConfig   string
	DeployerStateDir string
	CaddySitesDir    string
	RebootRequired   string
	RootPath         string
	StatusPath       string
}

func defaultHandoverEnv() handoverEnv {
	return handoverEnv{
		TextfileDir:      "/var/lib/aitown/textfile",
		DeployerConfig:   "/etc/aitown-handover/deployer.json",
		DeployerStateDir: "/var/lib/aitown/deployer",
		CaddySitesDir:    "/etc/aitown-handover/sites",
		RebootRequired:   "/run/reboot-required",
		RootPath:         "/",
		StatusPath:       filepath.Join(stateDir, "status.json"),
	}
}

type deployerRetry struct {
	Of    string
	Count int
	Next  time.Time
}

type deployerState struct {
	Key, Applied, Deploying, Status, Cause, Seen string
	Release                                      string
	Attempt, Drift                               deployerRetry
	Time                                         time.Time
}

type handoverContainer struct {
	Project, Service, OneOff string
	RestartCount             int
	State                    containerState
}

func validHandoverAppKey(key string) (env, app string, ok bool) {
	env, app, found := strings.Cut(key, "/")
	if !found || (env != "staging" && env != "production") || !release.Name.MatchString(app) {
		return "", "", false
	}
	return env, app, true
}

func readDeployerStackPrefix(cfgPath string) string {
	var cfg struct{ StackPrefix string }
	if readJSON(cfgPath, &cfg) != nil {
		return ""
	}
	return cfg.StackPrefix
}

func deployerLocked(stateDir string) bool {
	if out, err := run(4*time.Second, "/usr/bin/systemctl", "show", "-p", "ActiveState", "--value", "aitown-deployer.service"); err == nil {
		if strings.TrimSpace(string(out)) == "activating" {
			return true
		}
	}
	f, err := os.Open(filepath.Join(stateDir, "lock"))
	if err != nil {
		return false
	}
	defer f.Close()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		return true
	}
	if err == nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	}
	return false
}

func handoverDeployerTimerBad() bool {
	out, err := run(4*time.Second, "/usr/bin/systemctl", "is-active", "aitown-deployer.timer")
	return err != nil || strings.TrimSpace(string(out)) != "active"
}

func handoverBackupBad(now time.Time, textfileDir string) bool {
	path := filepath.Join(textfileDir, "aitown_backup_handover.prom")
	ts, err := procNumber(path, `aitown_backup_last_run_timestamp_seconds{backup="handover"}`)
	if err != nil {
		return true
	}
	ok, err := procNumber(path, `aitown_backup_last_run_success{backup="handover"}`)
	if err != nil || ok != 1 {
		return true
	}
	stamp := time.Unix(int64(ts), 0)
	return stamp.After(now.Add(5*time.Minute)) || now.Sub(stamp) > handoverBackupMaxAge
}

func handoverDeployerStale(now time.Time, textfileDir string, lastOK *time.Time, locked bool) bool {
	if locked && !lastOK.IsZero() && now.Sub(*lastOK) <= deployerMaxAge {
		return false
	}
	path := filepath.Join(textfileDir, "aitown_deployer.prom")
	lastRun, err := procNumber(path, "aitown_deployer_last_run_timestamp_seconds")
	if err != nil {
		return true
	}
	stamp := time.Unix(int64(lastRun), 0)
	if stamp.After(now.Add(5 * time.Minute)) {
		return true
	}
	fetchOK, fetchErr := procNumber(path, "aitown_deployer_fetch_success")
	dockerOK, dockerErr := procNumber(path, "aitown_deployer_docker_success")
	if fetchErr == nil && dockerErr == nil && fetchOK == 1 && dockerOK == 1 {
		if stamp.After(*lastOK) {
			*lastOK = stamp
		}
	} else if lastOK.IsZero() && now.Sub(stamp) <= deployerMaxAge {
		// Before the first observed success on a recent install, allow one full
		// deployer window so transient fetch failures do not page immediately.
		*lastOK = stamp
	}
	if lastOK.IsZero() {
		return true
	}
	return now.Sub(*lastOK) > deployerMaxAge
}

func caddySiteHosts(sitesDir string) ([]string, error) {
	paths, err := filepath.Glob(filepath.Join(sitesDir, "*.caddy"))
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var hosts []string
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		depth := 0
		for line := range strings.SplitSeq(string(data), "\n") {
			line = strings.TrimSpace(line)
			if idx := strings.IndexByte(line, '#'); idx >= 0 {
				line = strings.TrimSpace(line[:idx])
			}
			if line == "" {
				continue
			}
			if depth == 0 && strings.HasSuffix(line, "{") {
				header := strings.TrimSpace(strings.TrimSuffix(line, "{"))
				for token := range strings.SplitSeq(header, ",") {
					host := strings.TrimSpace(token)
					if strings.HasPrefix(host, "http://") {
						continue
					}
					host = strings.TrimPrefix(host, "https://")
					host = strings.TrimSuffix(host, ":443")
					host = strings.ToLower(host)
					if validCertHost(host) && !seen[host] {
						seen[host] = true
						hosts = append(hosts, host)
					}
				}
			}
			depth += strings.Count(line, "{") - strings.Count(line, "}")
			if depth < 0 {
				depth = 0
			}
		}
	}
	sort.Strings(hosts)
	return hosts, nil
}

func validCertHost(host string) bool {
	if len(host) == 0 || len(host) > 253 || !strings.Contains(host, ".") {
		return false
	}
	for _, r := range host {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '.') {
			return false
		}
	}
	return !strings.HasPrefix(host, ".") && !strings.HasSuffix(host, ".") && !strings.Contains(host, "..")
}

func handoverCertValid(now time.Time, name string, paths []string) bool {
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		// Caddy's internal CA (used only by local tests/VM labs with `tls internal`)
		// issues short-lived 12h leaf certificates renewed at 2/3 lifetime.
		localCA := filepath.Base(filepath.Dir(filepath.Dir(path))) == "local"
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
			if err != nil || cert.VerifyHostname(name) != nil || now.Before(cert.NotBefore) {
				continue
			}
			warn := handoverCertWarn
			if localCA {
				if life := cert.NotAfter.Sub(cert.NotBefore); life > 0 && life/4 < warn {
					warn = life / 4
				}
			}
			if now.Add(warn).Before(cert.NotAfter) {
				return true
			}
		}
	}
	return false
}

func handoverCertsFinding(now time.Time, dockerRoot, sitesDir string, dockerErr error) finding {
	hosts, err := caddySiteHosts(sitesDir)
	if err != nil {
		return finding{Code: "certificate", Uncertain: true}
	}
	if len(hosts) == 0 {
		return finding{Code: "certificate", Bad: false}
	}
	if dockerErr != nil {
		return finding{Code: "certificate", Uncertain: true}
	}
	for _, host := range hosts {
		pattern := filepath.Join(dockerRoot, "volumes/aitown-handover_caddy-data/_data/caddy/certificates/*", host, host+".crt")
		paths, _ := filepath.Glob(pattern)
		if !handoverCertValid(now, host, paths) {
			return finding{Code: "certificate", Bad: true}
		}
	}
	return finding{Code: "certificate", Bad: false}
}

func listHandoverContainers() (map[string]map[string]handoverContainer, error) {
	idsOut, err := run(5*time.Second, "/usr/bin/docker", "container", "ls", "-aq", "--filter", "label=com.docker.compose.project")
	if err != nil {
		return nil, err
	}
	ids := strings.Fields(string(idsOut))
	byProject := map[string]map[string]handoverContainer{}
	if len(ids) == 0 {
		return byProject, nil
	}
	format := "{{index .Config.Labels \"com.docker.compose.project\"}}\t{{index .Config.Labels \"com.docker.compose.service\"}}\t{{index .Config.Labels \"com.docker.compose.oneoff\"}}\t{{.RestartCount}}\t{{json .State}}"
	args := append([]string{"container", "inspect", "--format", format, "--"}, ids...)
	out, err := run(8*time.Second, "/usr/bin/docker", args...)
	if err != nil {
		return nil, err
	}
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		fields := strings.SplitN(line, "\t", 5)
		if len(fields) != 5 {
			return nil, errors.New("unexpected docker inspect output")
		}
		restarts, err := strconv.Atoi(fields[3])
		if err != nil {
			return nil, err
		}
		var info containerState
		if err := json.Unmarshal([]byte(fields[4]), &info); err != nil {
			return nil, err
		}
		if fields[2] == "True" {
			continue
		}
		proj, svc := fields[0], fields[1]
		if byProject[proj] == nil {
			byProject[proj] = map[string]handoverContainer{}
		}
		// Prefer a running container if multiple exist for the same service.
		if prev, exists := byProject[proj][svc]; exists && prev.State.Running && !info.Running {
			continue
		}
		byProject[proj][svc] = handoverContainer{
			Project:      proj,
			Service:      svc,
			OneOff:       fields[2],
			RestartCount: restarts,
			State:        info,
		}
	}
	return byProject, nil
}

func checkHandoverPlatformContainer(now time.Time, svc service, containers map[string]map[string]handoverContainer, dockerErr error) finding {
	f := finding{Target: svc.Name}
	if dockerErr != nil {
		f.Uncertain = true
		return f
	}
	c, ok := containers["aitown-handover"][svc.Name]
	if !ok {
		f.Bad, f.Code = true, "container-missing"
		return f
	}
	f.Code, f.Uncertain = unhealthyContainer(now, c.State, c.RestartCount, time.Time{})
	f.Bad = f.Code != ""
	return f
}

func discoverDeployerStates(stateDir string) (map[string]deployerState, error) {
	paths, err := filepath.Glob(filepath.Join(stateDir, "apps", "*", "state.json"))
	if err != nil {
		return nil, err
	}
	result := map[string]deployerState{}
	for _, p := range paths {
		var st deployerState
		if readJSON(p, &st) != nil {
			continue
		}
		if _, _, ok := validHandoverAppKey(st.Key); !ok {
			continue
		}
		result[st.Key] = st
	}
	return result, nil
}

func handoverAppReleaseFinding(now time.Time, env, app string, st deployerState, locked bool) finding {
	target := env + "/" + app
	if locked || st.Status == "deploying" || st.Deploying != "" {
		return finding{Code: "app-failed", Target: target, Uncertain: true}
	}
	switch st.Status {
	case "retrying":
		if st.Attempt.Next.IsZero() || now.Before(st.Attempt.Next.Add(deployerRetryGrace)) {
			return finding{Code: "app-failed", Target: target, Uncertain: true}
		}
		return finding{Code: "app-failed", Target: target, Bad: true}
	case "failed", "broken", "refused":
		return finding{Code: "app-failed", Target: target, Bad: true}
	case "rolled_back":
		return finding{Code: "app-rolled-back", Target: target, Bad: true}
	default:
		return finding{Code: "app-failed", Target: target, Bad: false}
	}
}

func handoverAppServiceFinding(now time.Time, env, app, svc string, oneShot bool, st deployerState, c *handoverContainer, dockerErr error, locked bool) finding {
	target := env + "/" + app + "/" + svc
	if locked || dockerErr != nil || st.Status == "deploying" || st.Deploying != "" {
		return finding{Target: target, Uncertain: true}
	}
	driftDue := !strings.HasPrefix(st.Cause, "gave up") && st.Drift.Count > 0 && !st.Drift.Next.IsZero() && now.Before(st.Drift.Next.Add(deployerRetryGrace))
	if c == nil {
		if driftDue {
			return finding{Target: target, Uncertain: true}
		}
		return finding{Code: "app-stopped", Target: target, Bad: true}
	}
	if oneShot && c.State.Status == "exited" && c.State.ExitCode == 0 && !c.State.OOMKilled {
		return finding{Target: target, Bad: false}
	}
	code, uncertain := unhealthyContainer(now, c.State, c.RestartCount, time.Time{})
	switch code {
	case "container-stopped", "container-oom":
		code = "app-stopped"
	case "container-loop":
		code = "app-loop"
	case "container-unhealthy":
		code = "app-unhealthy"
	}
	if code == "app-stopped" && driftDue {
		return finding{Target: target, Uncertain: true}
	}
	return finding{Code: code, Target: target, Bad: code != "", Uncertain: uncertain}
}

func (s *state) closeRemovedApps(active map[string]bool, keepPrefix map[string]bool) {
	for key := range s.Problems {
		if !strings.HasPrefix(key, "app-release/") && !strings.HasPrefix(key, "app-svc/") {
			continue
		}
		if active[key] {
			continue
		}
		keep := false
		for prefix := range keepPrefix {
			if strings.HasPrefix(key, prefix) {
				keep = true
				break
			}
		}
		if !keep {
			delete(s.Problems, key)
			delete(s.Budgets, key)
		}
	}
}

func (s *state) checkHandover(now time.Time, env handoverEnv, save func() error) error {
	// Structurally forbid any repair when running in the Handover profile.
	s.noRepair = true

	var ack cursor
	if readJSON(filepath.Join(reportDir, "ack.json"), &ack) == nil {
		s.acknowledge(ack)
	}
	if !s.paused(now) {
		dockerInfo, dockerErr := run(5*time.Second, "/usr/bin/docker", "info", "--format", "{{.DockerRootDir}}")
		dockerRoot := strings.TrimSpace(string(dockerInfo))
		clock, clockErr := run(4*time.Second, "/usr/bin/timedatectl", "show", "-p", "NTPSynchronized", "--value")
		locked := deployerLocked(env.DeployerStateDir)

		checks := map[string]finding{
			"docker":         {Code: "docker", Bad: dockerErr != nil},
			"memory":         s.memoryFinding(),
			"oom":            {Code: "oom", Bad: s.recentlyOOM(now)},
			"backup":         {Code: "backup", Bad: handoverBackupBad(now, env.TextfileDir)},
			"units":          {Code: "units", Bad: unitFailed("aitown-deployer.service", "aitown-handover-backup.service")},
			"deployer-timer": {Code: "deployer-timer", Bad: handoverDeployerTimerBad()},
			"deployer-stale": {Code: "deployer-stale", Bad: handoverDeployerStale(now, env.TextfileDir, &s.DeployerLastOK, locked)},
			"certs":          handoverCertsFinding(now, dockerRoot, env.CaddySitesDir, dockerErr),
			"tailscale":      {Code: "tailscale", Bad: !tailscaleHealthy()},
			"clock":          {Code: "clock", Bad: clockErr != nil || strings.TrimSpace(string(clock)) != "yes"},
			"reboot":         {Code: "reboot", Bad: fileExists(env.RebootRequired)},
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
		if err := s.step("disk", now, func() finding { return s.diskFindingAt(env.RootPath, dockerRoot, false) }, save); err != nil {
			return err
		}

		var containers map[string]map[string]handoverContainer
		containersErr := dockerErr
		if dockerErr == nil {
			containers, containersErr = listHandoverContainers()
		}
		for _, svc := range handoverPlatform {
			key := "container/" + svc.Name
			if err := s.step(key, now, func() finding { return checkHandoverPlatformContainer(now, svc, containers, containersErr) }, save); err != nil {
				return err
			}
		}

		apps, appsErr := discoverDeployerStates(env.DeployerStateDir)
		if appsErr == nil {
			stackPrefix := readDeployerStackPrefix(env.DeployerConfig)
			active := map[string]bool{}
			keepPrefix := map[string]bool{}

			appKeys := make([]string, 0, len(apps))
			for k := range apps {
				appKeys = append(appKeys, k)
			}
			sort.Strings(appKeys)

			for _, appKey := range appKeys {
				st := apps[appKey]
				if st.Status == "removed" {
					continue
				}
				envName, appName, ok := validHandoverAppKey(appKey)
				if !ok {
					continue
				}
				relKey := "app-release/" + envName + "/" + appName
				active[relKey] = true
				if err := s.step(relKey, now, func() finding { return handoverAppReleaseFinding(now, envName, appName, st, locked) }, save); err != nil {
					return err
				}
				if st.Applied == "" || st.Release == "" || !filepath.IsLocal(st.Release) {
					continue
				}
				stack := stackPrefix + envName + "-" + appName
				releaseDir := filepath.Join(env.DeployerStateDir, "apps", stack, st.Release)
				want, err := release.Services(releaseDir)
				if err != nil {
					keepPrefix["app-svc/"+envName+"/"+appName+"/"] = true
					continue
				}
				svcNames := make([]string, 0, len(want))
				for svc := range want {
					if release.Name.MatchString(svc) {
						svcNames = append(svcNames, svc)
					}
				}
				sort.Strings(svcNames)
				for _, svc := range svcNames {
					svcKey := "app-svc/" + envName + "/" + appName + "/" + svc
					active[svcKey] = true
					var cPtr *handoverContainer
					if c, found := containers[stack][svc]; found {
						cCopy := c
						cPtr = &cCopy
					}
					oneShot := want[svc]
					if err := s.step(svcKey, now, func() finding {
						return handoverAppServiceFinding(now, envName, appName, svc, oneShot, st, cPtr, containersErr, locked)
					}, save); err != nil {
						return err
					}
				}
			}
			s.closeRemovedApps(active, keepPrefix)
		}
	} else {
		s.interruptObservations()
	}
	if err := save(); err != nil {
		return err
	}
	if env.StatusPath == "" {
		return nil
	}
	return writeJSON(env.StatusPath, snapshot{s.Stream, time.Now().Unix(), s.paused(time.Now()), s.Events}, 0644)
}
