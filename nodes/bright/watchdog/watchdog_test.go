package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRepairsSurviveRestartAndStopAfterTwo(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	now := time.Unix(100_000, 0)
	attempts, probes := 0, 0
	observe := func() finding {
		probes++
		return finding{Code: "container-loop", Target: "caddy", Bad: true, Fix: func() { attempts++ }}
	}
	for range 8 {
		s, err := loadState(dir)
		if err != nil {
			t.Fatal(err)
		}
		save := func() error { return writeJSON(path, s, 0600) }
		if err := s.step("container/caddy", now, observe, save); err != nil {
			t.Fatal(err)
		}
		if err := save(); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Hour)
	}
	s, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if attempts != 2 || probes != 10 || len(s.Events) != 1 || s.Events[0].Kind != "owner" || s.Events[0].Attempts != 2 {
		t.Fatalf("attempts=%d probes=%d alerts=%+v", attempts, probes, s.Events)
	}
	t.Logf("%d repairs, %d verification polls including %d after repairs, %d owner alert", attempts, probes, attempts, len(s.Events))
}

func TestSelfHealedOnceAndWindowLimitsRecurrence(t *testing.T) {
	s, err := loadState(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(100_000, 0)
	attempts := 0
	bad := true
	observe := func() finding {
		return finding{Code: "container-stopped", Target: "caddy", Bad: bad, Fix: func() { attempts++; bad = false }}
	}
	step := func() {
		t.Helper()
		if err := s.step("container/caddy", now, observe, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
	}
	for range 2 {
		bad = true
		step()
		if bad {
			t.Fatal("recovery failed")
		}
		step()
		step()
		step()
	}
	bad = true
	step()
	if attempts != 2 || len(s.Events) != 3 || s.Events[0].Kind != "resolved" || s.Events[1].Kind != "resolved" || s.Events[2].Kind != "owner" || s.Events[2].Attempts != 2 {
		t.Fatalf("attempts=%d events=%+v", attempts, s.Events)
	}
	t.Logf("one quiet recovery per successful incident, third incident escalated within %s", repairWindow)
}

func TestPassiveAlertsRequireConsecutiveReadings(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		bad        []bool
		want       int
	}{
		{"clock after reboot", "clock", []bool{true, true, false, false}, 0},
		{"isolated Docker timeout", "docker", []bool{false, true, false, true, false}, 0},
		{"persistent Tailscale fault", "tailscale", []bool{true, true, true, true, false, false}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := loadState(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			now := time.Unix(100_000, 0)
			for i, bad := range tc.bad {
				if err := s.step(tc.code, now, func() finding { return finding{Code: tc.code, Bad: bad} }, func() error { return nil }); err != nil {
					t.Fatal(err)
				}
				if i < 2 && len(s.Events) != 0 {
					t.Fatalf("alert before third reading: %+v", s.Events)
				}
				now = now.Add(time.Minute)
			}
			if len(s.Events) != tc.want || (tc.want == 2 && (s.Events[0].Kind != "owner" || s.Events[1].Kind != "resolved")) {
				t.Fatalf("events=%+v want=%d", s.Events, tc.want)
			}
			t.Logf("notices=%d", len(s.Events))
		})
	}
}

func TestOscillatingMemoryAlertsOnce(t *testing.T) {
	s, err := loadState(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(100_000, 0)
	const total = uint64(4 * 1024 * 1024)
	for minute := range 120 {
		available := total * uint64(9+2*(minute%2)) / 100
		s.MemoryLow = lowMemory(available, total, s.MemoryLow)
		if err := s.step("memory", now, func() finding { return finding{Code: "memory", Bad: s.MemoryLow} }, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
	}
	if len(s.Events) != 1 || s.Events[0].Kind != "owner" {
		t.Fatalf("events=%+v", s.Events)
	}
	if lowMemory(total*16/100, total, true) {
		t.Fatal("memory pressure should clear above the exit threshold")
	}
	t.Log("120 alternating readings around 10% free: 1 owner notice")
}

func TestRepairBudgetNeedsContinuousHealthAfterEscalation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	s, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(100_000, 0)
	var bad, uncertain bool
	repairs := 0
	observe := func() finding {
		return finding{Code: "container-stopped", Target: "caddy", Bad: bad, Uncertain: uncertain,
			Fix: func() { repairs++; bad = false }}
	}
	save := func() error { return writeJSON(path, s, 0600) }
	step := func() {
		t.Helper()
		if err := s.step("container/caddy", now, observe, save); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
	}
	for minute := range 8 * 60 {
		bad = minute%5 == 0
		step()
		if minute%60 == 0 {
			if err := save(); err != nil {
				t.Fatal(err)
			}
			s, err = loadState(dir)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if repairs != 2 || len(s.Events) != 3 || s.Events[0].Kind != "resolved" || s.Events[0].Attempts != 1 ||
		s.Events[1].Kind != "resolved" || s.Events[1].Attempts != 1 || s.Events[2].Kind != "owner" || s.Events[2].Attempts != 2 {
		t.Fatalf("repairs=%d events=%+v", repairs, s.Events)
	}
	t.Log("8 hours of 5-minute failures: 2 restarts, 2 real recoveries, 1 owner notice with 2 attempts")
	bad = false
	for range 20 {
		step()
	}
	uncertain = true
	step()
	uncertain = false
	for range 30 {
		step()
	}
	if len(s.Events) != 3 || s.Budgets["container/caddy"].Attempts != 2 {
		t.Fatalf("premature rearm after an unobserved check: %+v", s.Events)
	}
	step()
	if len(s.Events) != 4 || s.Events[3].Kind != "resolved" || s.Budgets["container/caddy"].Attempts != 0 {
		t.Fatalf("continuous health did not rearm: %+v", s.Events)
	}
	bad = true
	step()
	if repairs != 3 {
		t.Fatalf("restart after healthy window: got %d repairs, want 3", repairs)
	}
	t.Log("uncertain reading reset the healthy streak; a full healthy window rearmed repairs")
}

func TestDockerHealthStartupGrace(t *testing.T) {
	started := time.Unix(100_000, 0)
	state := containerState{Running: true, StartedAt: started, Health: &struct{ Status string }{Status: "starting"}}
	now := started.Add(150 * time.Second)
	if _, uncertain := unhealthyContainer(now, state, 0, time.Time{}); !uncertain {
		t.Fatal("starting container can still be inside Docker's startup grace")
	}
	if code, uncertain := unhealthyContainer(started.Add(3*time.Minute), state, 0, time.Time{}); code != "container-unhealthy" || uncertain {
		t.Fatalf("startup grace expired: code=%q uncertain=%v", code, uncertain)
	}
	state.Health.Status = "unhealthy"
	if code, uncertain := unhealthyContainer(now, state, 0, time.Time{}); code != "container-unhealthy" || uncertain {
		t.Fatalf("Docker finished its startup probes: code=%q uncertain=%v", code, uncertain)
	}
}

func TestChildOOMDoesNotMakeRunningContainerUnhealthy(t *testing.T) {
	now := time.Unix(100_000, 0)
	state := containerState{Running: true, OOMKilled: true, StartedAt: now.Add(-time.Hour)}
	if code, uncertain := unhealthyContainer(now, state, 0, time.Time{}); code != "" || uncertain {
		t.Fatalf("running container without a Docker healthcheck: code=%q uncertain=%v", code, uncertain)
	}
	state.Health = &struct{ Status string }{Status: "healthy"}
	if code, uncertain := unhealthyContainer(now, state, 0, time.Time{}); code != "" || uncertain {
		t.Fatalf("healthy container with a child OOM: code=%q uncertain=%v", code, uncertain)
	}
	state.Running = false
	if code, _ := unhealthyContainer(now, state, 0, time.Time{}); code != "container-oom" {
		t.Fatalf("container that exited because of an OOM: code=%q", code)
	}
}

func TestPersistenceBeforeRepairAndBoundedPause(t *testing.T) {
	s, err := loadState(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(100_000, 0)
	s.ManualPause = now.Add(time.Minute)
	s.InstallPause = now.Add(time.Second)
	if !s.paused(now.Add(time.Second)) || s.paused(now.Add(time.Minute)) {
		t.Fatal("pause leases did not expire independently")
	}
	called := false
	want := errors.New("disk write failed")
	err = s.step("disk", now, func() finding {
		return finding{Code: "disk", Bad: true, Fix: func() { called = true }}
	}, func() error { return want })
	if called || !errors.Is(err, want) {
		t.Fatalf("called=%v error=%v", called, err)
	}
	t.Log("pause expired on fake time; repair withheld when its reservation could not be stored")
}

// The Worker refuses a whole report that names a service it does not know, and the owner then hears only that the
// server went silent. Every service watched here must be in the Worker's list.
func TestWorkerKnowsEveryService(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "watchdog", "worker", "src", "protocol.js"))
	if err != nil {
		t.Fatal(err)
	}
	_, list, found := strings.Cut(string(data), "const services = new Map(Object.entries({\n")
	list, _, closed := strings.Cut(list, "\n}));")
	if !found || !closed {
		t.Fatal("the service list of the Worker was not found in protocol.js")
	}
	known := map[string]bool{}
	for line := range strings.SplitSeq(list, "\n") {
		name, _, _ := strings.Cut(strings.TrimSpace(line), ":")
		known[strings.Trim(name, `"`)] = true
	}
	for _, svc := range slices.Concat(platform, factory, telegram, agents) {
		if !known[svc.Name] {
			t.Errorf("the Worker does not know %q: add it to watchdog/worker/src/protocol.js", svc.Name)
		}
	}
}

func TestComposeServiceAllowlists(t *testing.T) {
	// agy has its own overlay (compose.agy.yaml) and is watched only while it is installed.
	baseAgents := make([]service, 0, len(agents))
	for _, svc := range agents {
		if svc.Name != "agent-agy" && svc.Name != "agent-agy-egress" {
			baseAgents = append(baseAgents, svc)
		}
	}
	for file, want := range map[string][]service{"compose.yaml": platform, "compose.factory.yaml": factory, "compose.agents.yaml": baseAgents} {
		data, err := os.ReadFile(filepath.Join("..", file))
		if err != nil {
			t.Fatal(err)
		}
		var key, container string
		got := map[string]string{}
		for line := range strings.SplitSeq(string(data[strings.Index(string(data), "\nservices:\n"):]), "\n") {
			switch {
			case strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") && strings.HasSuffix(line, ":"):
				key = strings.TrimSuffix(strings.TrimSpace(line), ":")
				container = "aitown-bright-" + key + "-1"
			case strings.HasPrefix(line, "    container_name: "):
				container = strings.TrimPrefix(line, "    container_name: ")
			case line == "    restart: unless-stopped" || line == "    restart: always":
				got[key] = container
			}
		}
		if len(got) != len(want) {
			t.Fatalf("%s: Compose has %v, watchdog has %v", file, got, want)
		}
		for _, svc := range want {
			if got[svc.Name] != svc.Container {
				t.Errorf("%s: %s resolves to %q; watchdog expects %q", file, svc.Name, got[svc.Name], svc.Container)
			}
		}
		t.Logf("%s: %d permanent services", file, len(got))
	}
	// Verify the optional Telegram and agy overlays match the watchdog allowlist.
	for file, want := range map[string][]service{
		"compose.telegram.yaml": telegram,
		"compose.agy.yaml":      {{"agent-agy", "aitown-agent-agy"}, {"agent-agy-egress", "aitown-agent-agy-egress"}},
	} {
		data, err := os.ReadFile(filepath.Join("..", file))
		if err != nil {
			t.Fatal(err)
		}
		for _, svc := range want {
			if !strings.Contains(string(data), "  "+svc.Name+":\n") || !strings.Contains(string(data), "container_name: "+svc.Container+"\n") {
				t.Fatalf("%s missing %s (%s)", file, svc.Name, svc.Container)
			}
		}
	}
}
