package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestParseProfile(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		wantErr  bool
	}{
		{"", "bright", false},
		{"bright", "bright", false},
		{" handover ", "handover", false},
		{"unknown", "", true},
		{"BRIGHT", "", true},
	} {
		got, err := parseProfile(tc.in)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("parseProfile(%q) = (%q, %v), want (%q, err=%v)", tc.in, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestHandoverComposeServiceAllowlist(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "handover", "platform", "compose.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var key, container string
	got := map[string]string{}
	for line := range strings.SplitSeq(string(data[strings.Index(string(data), "\nservices:\n"):]), "\n") {
		switch {
		case strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") && strings.HasSuffix(line, ":"):
			key = strings.TrimSuffix(strings.TrimSpace(line), ":")
			container = "aitown-handover-" + key + "-1"
		case strings.HasPrefix(line, "    container_name: "):
			container = strings.TrimPrefix(line, "    container_name: ")
		case line == "    restart: unless-stopped" || line == "    restart: always":
			got[key] = container
		}
	}
	if len(got) != len(handoverPlatform) {
		t.Fatalf("compose has %v, watchdog has %v", got, handoverPlatform)
	}
	for _, svc := range handoverPlatform {
		if got[svc.Name] != svc.Container {
			t.Errorf("%s resolves to %q; watchdog expects %q", svc.Name, got[svc.Name], svc.Container)
		}
	}
}

func TestHandoverNoRepairStructural(t *testing.T) {
	// Even if a caller passes a finding with Fix, state.noRepair strips it before reserving or executing.
	s, err := loadState(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.noRepair = true
	called := false
	now := time.Unix(1_800_000_000, 0)
	for range 3 {
		if err := s.step("container/caddy", now, func() finding {
			return finding{Code: "container-stopped", Target: "caddy", Bad: true, Fix: func() { called = true }}
		}, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
	}
	if called {
		t.Fatal("repair ran under noRepair")
	}
	if len(s.Events) != 1 || s.Events[0].Kind != "owner" || s.Events[0].Attempts != 0 {
		t.Fatalf("events=%+v", s.Events)
	}
	// Disk finding under noRepair never attaches Fix.
	if f := s.diskFindingAt(t.TempDir(), t.TempDir(), false); f.Fix != nil {
		t.Fatal("diskFindingAt attached a Fix when allowRepair=false")
	}
}

func TestHandoverRunsOnlyReadOnlyDockerCommands(t *testing.T) {
	origRun := run
	t.Cleanup(func() { run = origRun })

	tmp := t.TempDir()
	textfile := filepath.Join(tmp, "textfile")
	deployerDir := filepath.Join(tmp, "deployer")
	sitesDir := filepath.Join(tmp, "sites")
	appRelease := filepath.Join(deployerDir, "apps", "production-orders", "rel1")
	if err := os.MkdirAll(textfile, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(appRelease, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sitesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	_ = os.WriteFile(filepath.Join(textfile, "aitown_backup_handover.prom"),
		fmt.Appendf(nil, "aitown_backup_last_run_timestamp_seconds{backup=\"handover\"} %d\naitown_backup_last_run_success{backup=\"handover\"} 1\n", now.Unix()), 0o644)
	_ = os.WriteFile(filepath.Join(textfile, "aitown_deployer.prom"),
		fmt.Appendf(nil, "aitown_deployer_fetch_success 1\naitown_deployer_docker_success 1\naitown_deployer_last_run_timestamp_seconds %d\n", now.Unix()), 0o644)
	_ = os.WriteFile(filepath.Join(appRelease, "compose.json"), []byte(`{"services":{"web":{},"migrate":{},"worker":{"depends_on":{"migrate":{"condition":"service_completed_successfully"}}}}}`), 0o644)
	stJSON, _ := json.Marshal(deployerState{Key: "production/orders", Applied: "abc", Release: "rel1", Status: "ok"})
	_ = os.WriteFile(filepath.Join(deployerDir, "apps", "production-orders", "state.json"), stJSON, 0o600)

	var dockerCmds [][]string
	run = func(_ time.Duration, bin string, args ...string) ([]byte, error) {
		switch bin {
		case "/usr/bin/docker":
			dockerCmds = append(dockerCmds, append([]string{}, args...))
			if len(args) >= 1 && args[0] == "info" {
				return []byte(tmp), nil
			}
			if len(args) >= 2 && args[0] == "container" && args[1] == "ls" {
				return []byte("c1\nc2\nc3\nc4\n"), nil
			}
			if len(args) >= 2 && args[0] == "container" && args[1] == "inspect" {
				// caddy stopped, node-exporter & vmagent running, orders/web unhealthy, orders/migrate exited 0, orders/worker running.
				lines := []string{
					fmt.Sprintf("aitown-handover\tcaddy\tFalse\t0\t{\"Status\":\"exited\",\"Running\":false,\"ExitCode\":1,\"StartedAt\":%q}", now.Add(-time.Hour).Format(time.RFC3339)),
					fmt.Sprintf("aitown-handover\tnode-exporter\tFalse\t0\t{\"Status\":\"running\",\"Running\":true,\"StartedAt\":%q}", now.Add(-time.Hour).Format(time.RFC3339)),
					fmt.Sprintf("aitown-handover\tvmagent\tFalse\t0\t{\"Status\":\"running\",\"Running\":true,\"StartedAt\":%q}", now.Add(-time.Hour).Format(time.RFC3339)),
					fmt.Sprintf("production-orders\tweb\tFalse\t0\t{\"Status\":\"running\",\"Running\":true,\"StartedAt\":%q,\"Health\":{\"Status\":\"unhealthy\"}}", now.Add(-time.Hour).Format(time.RFC3339)),
					fmt.Sprintf("production-orders\tmigrate\tFalse\t0\t{\"Status\":\"exited\",\"Running\":false,\"ExitCode\":0,\"StartedAt\":%q}", now.Add(-time.Hour).Format(time.RFC3339)),
					fmt.Sprintf("production-orders\tworker\tFalse\t0\t{\"Status\":\"running\",\"Running\":true,\"StartedAt\":%q}", now.Add(-time.Hour).Format(time.RFC3339)),
				}
				return []byte(strings.Join(lines, "\n")), nil
			}
		case "/usr/bin/systemctl":
			if len(args) >= 1 && args[0] == "is-active" {
				return []byte("active\n"), nil
			}
			if len(args) >= 1 && args[0] == "show" {
				return []byte("inactive\n"), nil
			}
			return nil, nil
		case "/usr/bin/timedatectl":
			return []byte("yes\n"), nil
		case "/usr/bin/tailscale":
			return []byte(`{"BackendState":"Running","Self":{"Online":true}}`), nil
		}
		return nil, nil
	}

	s, err := loadState(tmp)
	if err != nil {
		t.Fatal(err)
	}
	// Pretend root and docker disks are low so any disk repair path would fire.
	s.RootDiskLow = true
	s.DockerDiskLow = true
	env := handoverEnv{
		TextfileDir:      textfile,
		DeployerConfig:   filepath.Join(tmp, "deployer.json"),
		DeployerStateDir: deployerDir,
		CaddySitesDir:    sitesDir,
		RebootRequired:   filepath.Join(tmp, "no-reboot"),
		RootPath:         tmp,
		StatusPath:       filepath.Join(tmp, "status.json"),
	}
	for range 3 {
		if err := s.checkHandover(now, env, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
	}
	if len(dockerCmds) == 0 {
		t.Fatal("expected read-only docker commands")
	}
	for _, cmd := range dockerCmds {
		allowed := (cmd[0] == "info") ||
			(len(cmd) >= 2 && cmd[0] == "container" && (cmd[1] == "ls" || cmd[1] == "inspect"))
		if !allowed {
			t.Fatalf("non-read-only docker command executed on handover: %v", cmd)
		}
	}
	var gotCodes []string
	for _, ev := range s.Events {
		if ev.Attempts != 0 {
			t.Fatalf("unexpected repair attempts in event: %+v", ev)
		}
		gotCodes = append(gotCodes, ev.Code+":"+ev.Target)
	}
	if !slices.Contains(gotCodes, "container-stopped:caddy") {
		t.Fatalf("missing caddy alert in %v", gotCodes)
	}
	if !slices.Contains(gotCodes, "app-unhealthy:production/orders/web") {
		t.Fatalf("missing app-unhealthy alert in %v", gotCodes)
	}
	if slices.Contains(gotCodes, "app-stopped:production/orders/migrate") {
		t.Fatalf("one-shot service migrate falsely alerted: %v", gotCodes)
	}
	if slices.Contains(gotCodes, "app-stopped:production/orders/worker") {
		t.Fatalf("healthy worker falsely alerted: %v", gotCodes)
	}
}

func TestHandoverWaitsForDeployer(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	// Lock held suppresses both release and service problems.
	if f := handoverAppReleaseFinding(now, "production", "orders", deployerState{Status: "failed"}, true); !f.Uncertain {
		t.Fatalf("locked release finding should be uncertain: %+v", f)
	}
	if f := handoverAppServiceFinding(now, "production", "orders", "web", false, deployerState{Status: "ok"}, nil, nil, true); !f.Uncertain {
		t.Fatalf("locked service finding should be uncertain: %+v", f)
	}
	// Deploying suppresses alerts.
	if f := handoverAppReleaseFinding(now, "production", "orders", deployerState{Status: "deploying"}, false); !f.Uncertain {
		t.Fatalf("deploying release finding should be uncertain: %+v", f)
	}
	if f := handoverAppReleaseFinding(now, "production", "orders", deployerState{Status: "ok", Deploying: "abc"}, false); !f.Uncertain {
		t.Fatalf("in-flight Deploying hash should be uncertain: %+v", f)
	}
	// Automatic retry due within grace window suppresses alerts; overdue alerts.
	retrying := deployerState{Status: "retrying", Attempt: deployerRetry{Count: 2, Next: now.Add(time.Minute)}}
	if f := handoverAppReleaseFinding(now, "production", "orders", retrying, false); !f.Uncertain {
		t.Fatalf("pending retry should be uncertain: %+v", f)
	}
	retrying.Attempt.Next = now.Add(-(deployerRetryGrace + time.Second))
	if f := handoverAppReleaseFinding(now, "production", "orders", retrying, false); !f.Bad || f.Code != "app-failed" {
		t.Fatalf("overdue retry should alert app-failed: %+v", f)
	}
	// Drift retry due suppresses app-stopped; gave up alerts immediately.
	drifting := deployerState{Status: "drifted", Drift: deployerRetry{Count: 2, Next: now.Add(time.Minute)}}
	if f := handoverAppServiceFinding(now, "production", "orders", "web", false, drifting, nil, nil, false); !f.Uncertain {
		t.Fatalf("pending drift retry should be uncertain: %+v", f)
	}
	drifting.Cause = "gave up re-applying: web is not running"
	if f := handoverAppServiceFinding(now, "production", "orders", "web", false, drifting, nil, nil, false); !f.Bad || f.Code != "app-stopped" {
		t.Fatalf("exhausted drift retry should alert app-stopped: %+v", f)
	}
	// Rolled back reports app-rolled-back with target env/app.
	if f := handoverAppReleaseFinding(now, "staging", "hello", deployerState{Status: "rolled_back"}, false); !f.Bad || f.Code != "app-rolled-back" || f.Target != "staging/hello" {
		t.Fatalf("rolled_back finding=%+v", f)
	}
}

func TestHandoverDeployerLockDetection(t *testing.T) {
	origRun := run
	t.Cleanup(func() { run = origRun })
	run = func(_ time.Duration, _ string, _ ...string) ([]byte, error) { return []byte("inactive\n"), nil }

	dir := t.TempDir()
	lockPath := filepath.Join(dir, "lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if deployerLocked(dir) {
		t.Fatal("unlocked file reported locked")
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if !deployerLocked(dir) {
		t.Fatal("locked file reported unlocked")
	}
}

func TestHandoverRemovedAppClosesSilently(t *testing.T) {
	s, err := loadState(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.Problems["app-release/staging/old"] = episode{Warned: true, Code: "app-rolled-back", Target: "staging/old"}
	s.Problems["app-svc/staging/old/web"] = episode{Warned: true, Code: "app-unhealthy", Target: "staging/old/web"}
	s.Problems["app-svc/production/keep/web"] = episode{Warned: true, Code: "app-unhealthy", Target: "production/keep/web"}
	s.Problems["app-svc/production/keep/deleted-svc"] = episode{Warned: true, Code: "app-stopped", Target: "production/keep/deleted-svc"}

	active := map[string]bool{"app-svc/production/keep/web": true}
	s.closeRemovedApps(active, nil)
	if len(s.Events) != 0 {
		t.Fatalf("removed app produced resolved event storm: %+v", s.Events)
	}
	if _, ok := s.Problems["app-release/staging/old"]; ok {
		t.Fatal("removed app release problem was not closed")
	}
	if _, ok := s.Problems["app-svc/staging/old/web"]; ok {
		t.Fatal("removed app service problem was not closed")
	}
	if _, ok := s.Problems["app-svc/production/keep/deleted-svc"]; ok {
		t.Fatal("removed service problem was not closed")
	}
	if _, ok := s.Problems["app-svc/production/keep/web"]; !ok {
		t.Fatal("active service problem was wrongly closed")
	}
}

func TestHandoverBackupAndDeployerAge(t *testing.T) {
	dir := t.TempDir()
	now := time.Unix(1_800_000_000, 0)

	// Missing backup metric is bad.
	if !handoverBackupBad(now, dir) {
		t.Fatal("missing backup file should be bad")
	}
	// Recent failed backup is bad.
	_ = os.WriteFile(filepath.Join(dir, "aitown_backup_handover.prom"),
		fmt.Appendf(nil, "aitown_backup_last_run_timestamp_seconds{backup=\"handover\"} %d\naitown_backup_last_run_success{backup=\"handover\"} 0\n", now.Unix()), 0o644)
	if !handoverBackupBad(now, dir) {
		t.Fatal("failed backup should be bad")
	}
	// Stale successful backup is bad.
	_ = os.WriteFile(filepath.Join(dir, "aitown_backup_handover.prom"),
		fmt.Appendf(nil, "aitown_backup_last_run_timestamp_seconds{backup=\"handover\"} %d\naitown_backup_last_run_success{backup=\"handover\"} 1\n", now.Add(-37*time.Hour).Unix()), 0o644)
	if !handoverBackupBad(now, dir) {
		t.Fatal("stale backup should be bad")
	}
	// Fresh successful backup is ok.
	_ = os.WriteFile(filepath.Join(dir, "aitown_backup_handover.prom"),
		fmt.Appendf(nil, "aitown_backup_last_run_timestamp_seconds{backup=\"handover\"} %d\naitown_backup_last_run_success{backup=\"handover\"} 1\n", now.Add(-time.Hour).Unix()), 0o644)
	if handoverBackupBad(now, dir) {
		t.Fatal("fresh successful backup should be ok")
	}

	// Deployer: a 30-minute legitimate deploy is NOT stale (40m limit).
	var lastOK time.Time
	_ = os.WriteFile(filepath.Join(dir, "aitown_deployer.prom"),
		fmt.Appendf(nil, "aitown_deployer_fetch_success 1\naitown_deployer_docker_success 1\naitown_deployer_last_run_timestamp_seconds %d\n", now.Add(-30*time.Minute).Unix()), 0o644)
	if handoverDeployerStale(now, dir, &lastOK, true) {
		t.Fatal("30m active deployment should not be stale")
	}
	if handoverDeployerStale(now, dir, &lastOK, false) {
		t.Fatal("30m old run should not be stale")
	}
	// 41m old run is stale.
	if !handoverDeployerStale(now.Add(11*time.Minute), dir, &lastOK, false) {
		t.Fatal("41m old run should be stale")
	}
	// Persistent fetch failure past 40m is stale even if last_run keeps advancing.
	_ = os.WriteFile(filepath.Join(dir, "aitown_deployer.prom"),
		fmt.Appendf(nil, "aitown_deployer_fetch_success 0\naitown_deployer_docker_success 1\naitown_deployer_last_run_timestamp_seconds %d\n", now.Add(11*time.Minute).Unix()), 0o644)
	if !handoverDeployerStale(now.Add(11*time.Minute), dir, &lastOK, false) {
		t.Fatal("persistent fetch failure past 40m should be stale")
	}
}

func writeSelfSignedCert(t *testing.T, path, dnsName string, notBefore, notAfter time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: dnsName},
		DNSNames:     []string{dnsName},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestHandoverCertsFollowActiveSites(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	dockerRoot := t.TempDir()
	sitesDir := t.TempDir()

	// Active site with valid 60-day ACME cert.
	_ = os.WriteFile(filepath.Join(sitesDir, "app.example.com.caddy"), []byte("# managed\napp.example.com {\n\treverse_proxy 127.0.0.1:18080\n}\n"), 0o644)
	writeSelfSignedCert(t, filepath.Join(dockerRoot, "volumes/aitown-handover_caddy-data/_data/caddy/certificates/acme-v02/app.example.com/app.example.com.crt"), "app.example.com", now.Add(-time.Hour), now.Add(60*24*time.Hour))
	// Removed site with expired cert in Caddy storage must be ignored.
	writeSelfSignedCert(t, filepath.Join(dockerRoot, "volumes/aitown-handover_caddy-data/_data/caddy/certificates/acme-v02/old.example.com/old.example.com.crt"), "old.example.com", now.Add(-90*24*time.Hour), now.Add(-time.Hour))

	if f := handoverCertsFinding(now, dockerRoot, sitesDir, nil); f.Bad || f.Uncertain {
		t.Fatalf("expected valid certs (ignoring removed site): %+v", f)
	}
	// Local CA 12h cert (VM lab) with 6h left is ok.
	_ = os.WriteFile(filepath.Join(sitesDir, "lab.example.com.caddy"), []byte("lab.example.com {\n\ttls internal\n}\n"), 0o644)
	writeSelfSignedCert(t, filepath.Join(dockerRoot, "volumes/aitown-handover_caddy-data/_data/caddy/certificates/local/lab.example.com/lab.example.com.crt"), "lab.example.com", now.Add(-6*time.Hour), now.Add(6*time.Hour))
	if f := handoverCertsFinding(now, dockerRoot, sitesDir, nil); f.Bad || f.Uncertain {
		t.Fatalf("expected valid local CA cert: %+v", f)
	}
	// ACME cert expiring in 10 days is bad (< 14 days).
	writeSelfSignedCert(t, filepath.Join(dockerRoot, "volumes/aitown-handover_caddy-data/_data/caddy/certificates/acme-v02/app.example.com/app.example.com.crt"), "app.example.com", now.Add(-80*24*time.Hour), now.Add(10*24*time.Hour))
	if f := handoverCertsFinding(now, dockerRoot, sitesDir, nil); !f.Bad || f.Code != "certificate" {
		t.Fatalf("expected expiring ACME cert to fail: %+v", f)
	}
}

func TestMarshalBoundedRespects8KiBAndOrder(t *testing.T) {
	packet := heartbeat{
		snapshot: snapshot{
			Stream:  "0123456789abcdef0123456789abcdef",
			Checked: 1_800_000_000,
			Events:  make([]event, 0, 80),
		},
	}
	for i := 1; i <= 80; i++ {
		packet.Events = append(packet.Events, event{
			Seq:    uint64(i),
			Code:   "app-unhealthy",
			Target: "production/" + strings.Repeat("a", 41) + "/" + strings.Repeat("b", 41),
			Kind:   "owner",
		})
	}
	body, err := marshalBounded(&packet)
	if err != nil {
		t.Fatal(err)
	}
	if len(body) > maxBody {
		t.Fatalf("body length %d exceeds %d", len(body), maxBody)
	}
	if len(packet.Events) == 0 || packet.Events[0].Seq != 1 || packet.Events[len(packet.Events)-1].Seq != uint64(len(packet.Events)) {
		t.Fatalf("events not contiguous from seq 1: len=%d", len(packet.Events))
	}
}
