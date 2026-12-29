package provision

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

// Output shapes captured from headscale v0.29.8 (the digest pinned in nodes/bright/compose.yaml).
const (
	hsUsersEmpty      = "null\n"
	hsUserCreated     = `{"id": 1, "name": "aitown", "created_at": {"seconds": 1796926388}}`
	hsUsersOne        = `[{"id": 1, "name": "aitown"}]`
	hsKeyCreated      = `{"user": {"id": 1, "name": "aitown"}, "id": 1, "key": "hskey-auth-test-only-not-a-real-key", "acl_tags": ["tag:handover"]}`
	testPreAuthKey    = "hskey-auth-test-only-not-a-real-key"
	prefsExpected     = `{"ControlURL":"https://headscale.corp.test/"}`
	statusUnused      = `{"BackendState":"NeedsLogin"}`
	statusWorkstation = `{"BackendState":"Running","Self":{"Online":true,"Tags":["tag:workstation"]},"TailscaleIPs":["100.64.0.3","fd7a:115c:a1e0::3"]}`
	statusHandover    = `{"BackendState":"Running","Self":{"Online":true,"Tags":["tag:handover"]},"TailscaleIPs":["100.64.0.2","fd7a:115c:a1e0::2"]}`
)

type sshCall struct {
	host  string
	cmd   string
	stdin string
}

func fakeTailnetSSH(t *testing.T, users string, calls *[]sshCall) *sshx.Client {
	t.Helper()
	cfg := config.ExampleConfig()
	cfg.Bright.Host, cfg.Handover.Host = "bright.test", "handover.test"
	client := sshx.NewClient(cfg)
	joined := false
	client.RunCmd = func(_ context.Context, _ string, args []string, stdin io.Reader) (string, string, error) {
		cmd := args[len(args)-1]
		host := args[len(args)-3]
		in := ""
		if stdin != nil {
			b, _ := io.ReadAll(stdin)
			in = string(b)
		}
		*calls = append(*calls, sshCall{host: host, cmd: cmd, stdin: in})
		switch {
		case cmd == "tailscale debug prefs":
			if joined {
				return prefsExpected, "", nil
			}
			return `{"ControlURL":""}`, "", nil
		case cmd == "tailscale status --json --peers=false":
			if joined {
				return statusHandover, "", nil
			}
			return statusUnused, "", nil
		case strings.Contains(cmd, "users list"):
			return users, "", nil
		case strings.Contains(cmd, "users create"):
			return hsUserCreated, "", nil
		case strings.Contains(cmd, "preauthkeys create"):
			return hsKeyCreated, "", nil
		case strings.Contains(cmd, "tailscale up"):
			joined = true
			return "", "", nil
		}
		return "", "unexpected", errors.New("unexpected command " + cmd)
	}
	return client
}

func TestTailnetJoinHandoverCreatesUserAndPassesKeyOnStdin(t *testing.T) {
	var calls []sshCall
	res, err := TailnetJoin(context.Background(), TailnetJoinOptions{
		Target: "handover", Domain: "corp.test", SSH: fakeTailnetSSH(t, hsUsersEmpty, &calls),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "joined" || res.TailnetIP != "100.64.0.2" || res.Tag != "tag:handover" {
		t.Fatalf("unexpected result %+v", res)
	}
	if len(calls) != 8 {
		t.Fatalf("want preflight, list, create user, create key, join, verification; got %+v", calls)
	}
	if !strings.Contains(calls[4].cmd, "preauthkeys create --user 1 --tags tag:handover --expiration 15m -o json") || !strings.Contains(calls[4].host, "bright.test") {
		t.Fatalf("key must be created on the bright with the target tag: %+v", calls[4])
	}
	join := calls[5]
	if !strings.Contains(join.host, "handover.test") || join.stdin != testPreAuthKey {
		t.Fatalf("join must run on the handover with the key on stdin: %+v", join)
	}
	for _, want := range []string{"--login-server=https://headscale.corp.test", "--auth-key=file:/dev/stdin", "--hostname=handover"} {
		if !strings.Contains(join.cmd, want) {
			t.Errorf("join command %q missing %q", join.cmd, want)
		}
	}
	for _, c := range calls {
		if strings.Contains(c.cmd, testPreAuthKey) {
			t.Fatalf("pre-auth key leaked into a command line: %q", c.cmd)
		}
	}
	for _, c := range res.Commands {
		if strings.Contains(c, testPreAuthKey) {
			t.Fatalf("pre-auth key leaked into the result: %q", c)
		}
	}
}

func TestTailnetJoinWorkstationRunsLocally(t *testing.T) {
	var calls []sshCall
	var local []string
	var localStdin string
	res, err := TailnetJoin(context.Background(), TailnetJoinOptions{
		Target: "workstation", Domain: "corp.test", Expiration: "1h", SSH: fakeTailnetSSH(t, hsUsersOne, &calls),
		RunLocal: func(_ context.Context, stdin io.Reader, name string, args ...string) (string, error) {
			local = append(local, name+" "+strings.Join(args, " "))
			if stdin != nil {
				b, _ := io.ReadAll(stdin)
				localStdin = string(b)
			}
			if name == "tailscale" {
				if args[0] == "debug" {
					if localStdin != "" {
						return prefsExpected, nil
					}
					return `{"ControlURL":"https://controlplane.tailscale.com"}`, nil
				}
				if localStdin != "" {
					return statusWorkstation, nil
				}
				return statusUnused, nil
			}
			return "", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.TailnetIP != "100.64.0.3" || len(calls) != 2 {
		t.Fatalf("existing user must be reused and no node SSH join made: res=%+v calls=%+v", res, calls)
	}
	if !strings.Contains(calls[1].cmd, "--tags tag:workstation --expiration 1h") {
		t.Fatalf("unexpected key command %q", calls[1].cmd)
	}
	if len(local) != 5 || !strings.HasPrefix(local[2], "sudo -n tailscale up ") || strings.Contains(local[2], "--reset") || strings.Contains(local[2], "--hostname") || localStdin != testPreAuthKey {
		t.Fatalf("unexpected local commands %v (stdin %q)", local, localStdin)
	}
}

func TestTailnetResumeSkipsUserAndKeyCreation(t *testing.T) {
	var calls []sshCall
	opts := TailnetJoinOptions{Target: "handover", Domain: "corp.test", SSH: fakeTailnetSSH(t, hsUsersOne, &calls)}
	if _, err := TailnetJoin(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	calls = nil
	got, err := TailnetJoin(context.Background(), opts)
	if err != nil || !got.Reused || got.Status != "joined" || got.TailnetIP != "100.64.0.2" || len(calls) != 2 {
		t.Fatalf("resume result %+v, err=%v calls=%+v", got, err, calls)
	}
	for _, c := range calls {
		if !strings.Contains(c.host, "handover.test") || c.stdin != "" || (c.cmd != "tailscale debug prefs" && c.cmd != "tailscale status --json --peers=false") {
			t.Fatal("unexpected mutating call during resume")
		}
	}
}

func TestTailnetJoinProtectsWorkstationProfile(t *testing.T) {
	for _, tc := range []struct {
		name, prefs, status string
		reuse               bool
	}{
		{"verified", prefsExpected, statusWorkstation, true},
		{"wrong server", `{"ControlURL":"https://headscale.corp.test.other"}`, statusWorkstation, false},
		{"other profile unused", `{"ControlURL":"https://private.invalid"}`, statusUnused, false},
		{"logged out identity", prefsExpected, `{"BackendState":"NeedsLogin","HaveNodeKey":true}`, false},
		{"missing server", `{}`, statusWorkstation, false},
		{"invalid preferences", "SENSITIVE", statusWorkstation, false},
		{"invalid status", prefsExpected, "SENSITIVE", false},
		{"stopped", prefsExpected, strings.Replace(statusWorkstation, "Running", "Stopped", 1), false},
		{"offline", prefsExpected, strings.Replace(statusWorkstation, "true", "false", 1), false},
		{"wrong tag", prefsExpected, statusHandover, false},
		{"public IP", prefsExpected, strings.Replace(statusWorkstation, "100.64.0.3", "203.0.113.3", 1), false},
		{"multiple addresses", prefsExpected, strings.Replace(statusWorkstation, "fd7a:115c:a1e0::3", "100.64.0.4", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []sshCall
			res, err := TailnetJoin(context.Background(), TailnetJoinOptions{
				Target: "workstation", Domain: "corp.test", SSH: fakeTailnetSSH(t, hsUsersOne, &calls),
				RunLocal: func(_ context.Context, stdin io.Reader, name string, args ...string) (string, error) {
					if name != "tailscale" || stdin != nil {
						t.Fatalf("unexpected local mutation %s", name)
					}
					switch strings.Join(args, " ") {
					case "debug prefs":
						return tc.prefs, nil
					case "status --json --peers=false":
						return tc.status, nil
					default:
						t.Fatal("unexpected local command")
						return "", nil
					}
				},
			})
			if res.Reused != tc.reuse || (err == nil) != tc.reuse || len(calls) != 0 {
				t.Fatalf("result %+v, error %v, SSH calls %v", res, err, calls)
			}
			if err != nil && strings.Contains(err.Error(), "SENSITIVE") {
				t.Fatal("probe details leaked")
			}
		})
	}
}

func TestTailnetJoinValidationAndDryRun(t *testing.T) {
	res, err := TailnetJoin(context.Background(), TailnetJoinOptions{Target: "bright", Domain: "corp.test", DryRun: true})
	if err != nil || res.Status != "planned" || len(res.Commands) != 3 {
		t.Fatalf("dry run: %+v %v", res, err)
	}
	for i, o := range []TailnetJoinOptions{
		{Target: "laptop", Domain: "corp.test"},
		{Target: "bright", Domain: "example.com"},
		{Target: "bright", Domain: "corp.test; reboot"},
		{Target: "bright", Domain: "corp.test", Expiration: "0m"},
		{Target: "bright", Domain: "corp.test", Expiration: "10d"},
	} {
		o.DryRun = true
		if _, err := TailnetJoin(context.Background(), o); err == nil {
			t.Errorf("case %d: expected rejection", i)
		}
	}
}

func TestHeadscaleID(t *testing.T) {
	for _, ok := range []any{float64(1), "7"} {
		if _, err := headscaleID(ok); err != nil {
			t.Errorf("%v: %v", ok, err)
		}
	}
	for _, bad := range []any{float64(0), 1.5, "x", nil} {
		if _, err := headscaleID(bad); err == nil {
			t.Errorf("%v: expected error", bad)
		}
	}

}

func switchConfig() config.Config {
	cfg := config.ExampleConfig()
	_ = cfg.ApplyDomain("town.example.org")
	cfg.Bright.Host, cfg.Handover.Host = "203.0.113.10", "203.0.113.20"
	cfg.Bright.TailscaleIP, cfg.Handover.TailscaleIP = "100.64.0.1", "100.64.0.2"
	return cfg
}

func fakeLookup(addrs map[string][]string) LookupFunc {
	return func(_ context.Context, host string) ([]string, error) {
		if a, ok := addrs[host]; ok {
			return a, nil
		}
		return nil, errors.New("no such host")
	}
}

func TestTailnetSwitchMovesBothHostsOnceTheyResolveToTheTailnetIPs(t *testing.T) {
	cfg := switchConfig()
	lookup := fakeLookup(map[string][]string{
		"bright.internal.town.example.org":   {"100.64.0.1"},
		"handover.internal.town.example.org": {"100.64.0.2"},
	})
	changed, err := TailnetSwitch(context.Background(), &cfg, lookup)
	if err != nil {
		t.Fatalf("TailnetSwitch: %v", err)
	}
	if cfg.Bright.Host != "bright.internal.town.example.org" || cfg.Handover.Host != "handover.internal.town.example.org" {
		t.Fatalf("hosts not switched: bright=%q handover=%q", cfg.Bright.Host, cfg.Handover.Host)
	}
	if strings.Join(changed, ",") != "bright.host,handover.host" {
		t.Fatalf("unexpected changed keys %v", changed)
	}
	if again, err := TailnetSwitch(context.Background(), &cfg, lookup); err != nil || len(again) != 0 {
		t.Fatalf("a second switch must be a no-op, got %v err=%v", again, err)
	}
}

func TestTailnetSwitchRefusesAndLeavesConfigUntouched(t *testing.T) {
	good := map[string][]string{
		"bright.internal.town.example.org":   {"100.64.0.1"},
		"handover.internal.town.example.org": {"100.64.0.2"},
	}
	cases := map[string]struct {
		mutate func(*config.Config)
		lookup LookupFunc
		want   string
	}{
		"bright never joined":         {func(c *config.Config) { c.Bright.TailscaleIP = "" }, fakeLookup(good), "tailnet join --target bright"},
		"handover never joined":       {func(c *config.Config) { c.Handover.TailscaleIP = "" }, fakeLookup(good), "tailnet join --target handover"},
		"placeholder domain":          {func(c *config.Config) { _ = c.ApplyDomain("example.com") }, fakeLookup(good), "set a real domain"},
		"workstation off the tailnet": {func(*config.Config) {}, fakeLookup(nil), "--target workstation"},
		"name points elsewhere": {func(*config.Config) {}, fakeLookup(map[string][]string{
			"bright.internal.town.example.org":   {"100.64.0.9"},
			"handover.internal.town.example.org": {"100.64.0.2"},
		}), "check `tailscale status`"},
	}
	for name, tc := range cases {
		cfg := switchConfig()
		tc.mutate(&cfg)
		bright, handover := cfg.Bright.Host, cfg.Handover.Host
		_, err := TailnetSwitch(context.Background(), &cfg, tc.lookup)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: want an error containing %q, got %v", name, tc.want, err)
		}
		if cfg.Bright.Host != bright || cfg.Handover.Host != handover {
			t.Fatalf("%s: config changed on a refused switch: bright=%q handover=%q", name, cfg.Bright.Host, cfg.Handover.Host)
		}
	}
}

func TestTailnetSwitchWithoutDNSCheckOnlyNeedsTheRecordedIPs(t *testing.T) {
	cfg := switchConfig()
	if _, err := TailnetSwitch(context.Background(), &cfg, nil); err != nil {
		t.Fatalf("nil lookup must skip the DNS check: %v", err)
	}
	if cfg.Bright.Host != "bright.internal.town.example.org" {
		t.Fatalf("bright not switched: %q", cfg.Bright.Host)
	}
}

func TestEnsureHeadscaleUserRetriesWhileStarting(t *testing.T) {
	origInterval := headscaleReadyInterval
	origAttempts := headscaleReadyAttempts
	headscaleReadyInterval = 0
	headscaleReadyAttempts = 5
	t.Cleanup(func() {
		headscaleReadyInterval = origInterval
		headscaleReadyAttempts = origAttempts
	})

	newSSH := func(fn func(attempt int) (string, error), count *int) *sshx.Client {
		cfg := config.ExampleConfig()
		cfg.Bright.Host, cfg.Handover.Host = "bright.test", "handover.test"
		c := sshx.NewClient(cfg)
		c.RunCmd = func(_ context.Context, _ string, _ []string, _ io.Reader) (string, string, error) {
			*count++
			out, err := fn(*count)
			return out, "", err
		}
		return c
	}

	t.Run("retries transient startup errors and succeeds", func(t *testing.T) {
		calls := 0
		ssh := newSSH(func(attempt int) (string, error) {
			if attempt < 3 {
				return "", errors.New("exit status 1 (connect: no such file or directory)")
			}
			return hsUsersOne, nil
		}, &calls)
		id, err := ensureHeadscaleUser(context.Background(), ssh)
		if err != nil {
			t.Fatalf("expected retry success, got %v", err)
		}
		if id != 1 || calls != 3 {
			t.Fatalf("want id=1 on 3rd attempt, got id=%d calls=%d", id, calls)
		}
	})

	t.Run("fails immediately on non-transient error", func(t *testing.T) {
		calls := 0
		ssh := newSSH(func(int) (string, error) {
			return "", errors.New("exit status 255: permission denied")
		}, &calls)
		_, err := ensureHeadscaleUser(context.Background(), ssh)
		if err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Fatalf("expected permission denied error, got %v", err)
		}
		if calls != 1 {
			t.Fatalf("expected immediate failure on attempt 1, got %d calls", calls)
		}
	})
}
